//go:build integration

package migrate

import (
	"database/sql"
	"testing/fstest"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("PostgreSQL function and view SQL definitions", Label("integration"), func() {
	const people = `schema "public" {}
table "person" {
  schema = schema.public
  column "id" { type = integer }
  column "name" { type = text }
}
`
	const file = "db/definitions/objects.sql"
	var db *sql.DB
	var dsn string
	var bundle fstest.MapFS
	opts := []Option{WithDir("db"), WithDefinitions("db/definitions")}
	BeforeEach(func(ctx SpecContext) {
		dsn, db = newPostgresDatabase(ctx)
		bundle = hclBundle(people, nil)
	})
	apply := func(ctx SpecContext, extra ...Option) error {
		return Apply(ctx, dsn, bundle, append(opts, extra...)...)
	}
	preview := func(ctx SpecContext, extra ...Option) Preview {
		p, err := PreviewBundle(ctx, db, "postgres", bundle, append(opts, extra...)...)
		Expect(err).NotTo(HaveOccurred())
		return p
	}

	It("orders views before their inputs in the files but after them in the database", func(ctx SpecContext) {
		bundle["db/definitions/01_report.sql"] = bundleFile(`
CREATE OR REPLACE VIEW public.report WITH (security_barrier = true) AS
  SELECT * FROM public.labels WHERE id IN (1, 2, 3);
COMMENT ON VIEW public.report IS 'Selected names';
COMMENT ON FUNCTION public.person_name(integer) IS 'Name of a person';`)
		bundle["db/definitions/02_labels.sql"] = bundleFile(`
CREATE VIEW public.labels AS SELECT id, public.person_name(id)::text AS label FROM public.person;`)
		bundle[file] = bundleFile(`
CREATE OR REPLACE FUNCTION public.person_name(person_id integer) RETURNS text LANGUAGE sql STABLE
AS $$ SELECT name FROM public.person WHERE id = person_id $$;`)
		bundle["db/seed.sql"] = bundleFile(`INSERT INTO public.person VALUES (1, 'Ada'), (4, 'Grace');`)
		Expect(preview(ctx, WithReviewedPlan()).Artifact.Units).NotTo(BeEmpty())
		Expect(scalarOf(ctx, db, `SELECT to_regclass('public.person') IS NULL`)).To(Equal("true"))
		for range 2 {
			Expect(apply(ctx)).To(Succeed())
			Expect(preview(ctx).Artifact.Units).To(BeEmpty())
		}
		Expect(scalarOf(ctx, db, `SELECT string_agg(label, ',') FROM public.report`)).To(Equal("Ada"))
		Expect(scalarOf(ctx, db, `SELECT obj_description(oid, 'pg_class') FROM pg_class
WHERE oid = 'public.report'::regclass AND 'security_barrier=true' = ANY(reloptions)`)).To(Equal("Selected names"))
		Expect(scalarOf(ctx, db, `SELECT obj_description('public.person_name(integer)'::regprocedure, 'pg_proc')`)).To(Equal("Name of a person"))
		Expect(scalarOf(ctx, db, `SELECT count(*) FROM public.schema_migration_scripts`)).To(Equal("1"))
		bundle["db/seed.sql"] = bundleFile(`INSERT INTO public.person VALUES (2, 'Lin');`)
		Expect(apply(ctx)).To(Succeed())
		Expect(scalarOf(ctx, db, `SELECT string_agg(label, ',' ORDER BY id) FROM public.report`)).To(Equal("Ada,Lin"))
	})

	It("replaces edited plain CREATE statements even when trusting the schema ledger, then repairs manual changes and drops", func(ctx SpecContext) {
		bundle[file] = bundleFile(`
CREATE FUNCTION public.answer() RETURNS integer LANGUAGE sql AS $$SELECT 1$$;
CREATE VIEW public.result AS SELECT public.answer() AS n;`)
		Expect(apply(ctx, WithDetectDrift(false))).To(Succeed())
		const query = `SELECT n FROM public.result`
		Expect(scalarOf(ctx, db, query)).To(Equal("1"))
		bundle[file] = bundleFile(`
CREATE FUNCTION public.answer() RETURNS integer LANGUAGE sql AS $$SELECT 20$$;
CREATE VIEW public.result AS SELECT public.answer() + 2 AS n;`)
		Expect(preview(ctx).Artifact.Units).NotTo(BeEmpty())
		Expect(apply(ctx, WithDetectDrift(false))).To(Succeed())
		Expect(scalarOf(ctx, db, query)).To(Equal("22"))
		for _, drift := range []string{
			`CREATE OR REPLACE FUNCTION public.answer() RETURNS integer LANGUAGE sql AS $$SELECT 0$$`,
			`CREATE OR REPLACE VIEW public.result AS SELECT -1 AS n`,
			`DROP VIEW public.result; DROP FUNCTION public.answer()`,
		} {
			mustExecAll(ctx, db, drift)
			Expect(preview(ctx).Artifact.Units).NotTo(BeEmpty(), drift)
			Expect(apply(ctx)).To(Succeed(), drift)
			Expect(scalarOf(ctx, db, query)).To(Equal("22"))
			Expect(preview(ctx).Artifact.Units).To(BeEmpty())
		}
	})

	It("waits for a new view before replacing a live overload with an atomic body", func(ctx SpecContext) {
		mustExecAll(ctx, db, `CREATE FUNCTION public.answer() RETURNS int LANGUAGE sql AS $$SELECT 1$$`, `CREATE FUNCTION public.answer(text) RETURNS text LANGUAGE sql AS $$SELECT upper($1)$$`)
		bundle[file] = bundleFile(`CREATE FUNCTION public.answer() RETURNS int LANGUAGE sql BEGIN ATOMIC SELECT n FROM public.base; END;
CREATE VIEW public.base AS SELECT 42 AS n;
CREATE VIEW public.report AS SELECT public.answer('abc'::text) AS label;`)
		Expect(apply(ctx)).To(Succeed())
		Expect(scalarOf(ctx, db, `SELECT label || public.answer() FROM public.report`)).To(Equal("ABC42"))
		Expect(preview(ctx).Artifact.Units).To(BeEmpty())
	})

	It("binds overloaded signatures, defaults and set results and preserves the exact dollar-quoted body", func(ctx SpecContext) {
		const body = `
  -- Keep this whitespace; and the literal below.
  SELECT prefix || ';' || n::text;
`
		bundle[file] = bundleFile(`
/* outside; /* inside; */ still outside; */
CREATE FUNCTION public.format_id(n integer, prefix text DEFAULT 'id') RETURNS text
LANGUAGE sql SECURITY DEFINER SET search_path = pg_catalog, public AS $body$` + body + `$body$;
CREATE FUNCTION public.format_id(n text) RETURNS text LANGUAGE sql AS $$SELECT upper(n)$$;
COMMENT ON FUNCTION public.format_id(text) IS 'Text only';
CREATE FUNCTION public.ids() RETURNS SETOF integer LANGUAGE sql
BEGIN ATOMIC
  SELECT 0;
  SELECT generate_series(1, 2);
END;
CREATE FUNCTION public.formatted() RETURNS TABLE (id integer, label text) LANGUAGE sql
AS $$ SELECT n, public.format_id(n) FROM public.ids() AS n $$;`)
		Expect(apply(ctx)).To(Succeed())
		Expect(scalarOf(ctx, db, `SELECT prosrc FROM pg_proc WHERE oid = 'public.format_id(integer,text)'::regprocedure
AND prosecdef AND 'search_path=pg_catalog, public' = ANY(proconfig) AND obj_description(oid,'pg_proc') IS NULL`)).To(Equal(body))
		Expect(scalarOf(ctx, db, `SELECT obj_description('public.format_id(text)'::regprocedure, 'pg_proc')`)).To(Equal("Text only"))
		Expect(scalarOf(ctx, db, `SELECT public.format_id('abc'::text)`)).To(Equal("ABC"))
		Expect(scalarOf(ctx, db, `SELECT string_agg(label, ',' ORDER BY id) FROM public.formatted()`)).To(Equal("id;1,id;2"))
		Expect(preview(ctx).Artifact.Units).To(BeEmpty())
	})

	It("preserves owners, grants and comments on incompatible function and view changes", func(ctx SpecContext) {
		bundle[file] = bundleFile(`
CREATE FUNCTION public.answer() RETURNS integer LANGUAGE sql AS $$SELECT 42$$;
CREATE VIEW public.result AS SELECT 1 AS n, 2 AS obsolete;`)
		Expect(apply(ctx)).To(Succeed())
		mustExecAll(ctx, db,
			`COMMENT ON FUNCTION public.answer() IS 'saved function'`,
			`REVOKE EXECUTE ON FUNCTION public.answer() FROM PUBLIC`,
			`GRANT EXECUTE ON FUNCTION public.answer() TO pg_monitor`,
			`ALTER FUNCTION public.answer() OWNER TO pg_database_owner`,
			`COMMENT ON VIEW public.result IS 'saved view'`,
			`GRANT SELECT ON public.result TO pg_monitor`,
			`ALTER VIEW public.result OWNER TO pg_database_owner`)
		bundle[file] = bundleFile(`
CREATE FUNCTION public.answer() RETURNS text LANGUAGE sql AS $$SELECT 'new'::text$$;
CREATE VIEW public.result AS SELECT 3 AS n;`)
		Expect(apply(ctx)).To(Succeed())
		Expect(scalarOf(ctx, db, `SELECT public.answer() || row_to_json(r)::text FROM public.result r`)).To(Equal(`new{"n":3}`))
		Expect(scalarOf(ctx, db, `SELECT obj_description(oid, 'pg_proc') FROM pg_proc WHERE oid = 'public.answer()'::regprocedure
AND pg_get_userbyid(proowner) = 'pg_database_owner' AND has_function_privilege('pg_monitor', oid, 'EXECUTE')
AND NOT has_function_privilege('pg_signal_backend', oid, 'EXECUTE')`)).To(Equal("saved function"))
		Expect(scalarOf(ctx, db, `SELECT obj_description(oid, 'pg_class') FROM pg_class WHERE oid = 'public.result'::regclass
AND pg_get_userbyid(relowner) = 'pg_database_owner' AND has_table_privilege('pg_monitor', oid, 'SELECT')`)).To(Equal("saved view"))
		Expect(preview(ctx).Artifact.Units).To(BeEmpty())
	})

	It("refuses a rebuild that would break an external column default", func(ctx SpecContext) {
		bundle[file] = bundleFile(`CREATE FUNCTION public.answer() RETURNS integer LANGUAGE sql AS $$SELECT 42$$;`)
		Expect(apply(ctx)).To(Succeed())
		mustExecAll(ctx, db, `CREATE TABLE public.external_use (n integer DEFAULT public.answer())`)
		bundle[file] = bundleFile(`CREATE FUNCTION public.answer() RETURNS text LANGUAGE sql AS $$SELECT 'new'::text$$;`)
		Expect(apply(ctx)).To(MatchError(ContainSubstring("answer")))
		Expect(scalarOf(ctx, db, `INSERT INTO public.external_use DEFAULT VALUES RETURNING n`)).To(Equal("42"))
	})

	It("keeps omitted objects even with drops enabled and still manages HCL views", func(ctx SpecContext) {
		bundle["db/schema.hcl"] = bundleFile(people + `view "names" {
  schema = schema.public
  body = "SELECT name FROM public.person"
}`)
		bundle[file] = bundleFile(`CREATE VIEW public.retained AS SELECT 1 AS n;
CREATE FUNCTION public.answer() RETURNS integer LANGUAGE sql AS $$SELECT 42$$;`)
		Expect(apply(ctx)).To(Succeed())
		bundle[file] = bundleFile(`CREATE VIEW public.current_names AS SELECT * FROM public.names;`)
		for _, extra := range [][]Option{nil, {WithDrops()}} {
			Expect(apply(ctx, extra...)).To(Succeed())
			Expect(scalarOf(ctx, db, `SELECT public.answer() + n + (SELECT count(*) FROM public.current_names) FROM public.retained`)).To(Equal("43"))
		}
	})

	It("tracks SQL-only bundles in the selected schema and fingerprints edits outside WithDir", func(ctx SpecContext) {
		bundle = fstest.MapFS{"db/.keep": bundleFile("")}
		const path = "definitions/report.sql"
		bundle[path] = bundleFile(`create view tenant.report as select 42 as n;`)
		options := []Option{WithDir("db"), WithDefinitions("definitions"), WithSchema("tenant")}
		provisioner := NewProvisioner(bundle, options...)
		before, err := provisioner.Fingerprint(ctx)
		Expect(err).NotTo(HaveOccurred())
		Expect(Apply(ctx, dsn, bundle, options...)).To(Succeed())
		bundle[path] = bundleFile(`create view tenant.report as select 43 as n;`)
		after, err := provisioner.Fingerprint(ctx)
		Expect(err).NotTo(HaveOccurred())
		Expect(after).NotTo(Equal(before))
		Expect(Apply(ctx, dsn, bundle, options...)).To(Succeed())
		Expect(scalarOf(ctx, db, `SELECT n FROM tenant.report`)).To(Equal("43"))
	})

	DescribeTable("binds definitions after pending pre-scripts", func(ctx SpecContext, pre, definition, query string) {
		bundle["db/01.sql"] = bundleFile("-- phase: pre\n" + pre)
		bundle[file] = bundleFile(definition)
		_, err := PreviewBundle(ctx, db, "postgres", bundle, opts...)
		Expect(err).To(MatchError(ContainSubstring(file + " statement 1")))
		Expect(apply(ctx)).To(Succeed())
		Expect(scalarOf(ctx, db, query)).To(Equal("true"))
		Expect(preview(ctx).Artifact.Units).To(BeEmpty())
		Expect(apply(ctx)).To(Succeed())
		Expect(preview(ctx).Artifact.Units).To(BeEmpty())
	},
		Entry("domain", `CREATE DOMAIN public.email AS text;`,
			`CREATE FUNCTION public.f(e public.email) RETURNS text LANGUAGE sql AS $$ SELECT e::text $$;`,
			`SELECT public.f('a@example.org') = 'a@example.org'`),
		Entry("table", `CREATE TABLE public.contacts (id int);`,
			`CREATE VIEW public.contact_ids AS SELECT id FROM public.contacts;`,
			`SELECT count(id) = 0 FROM public.contact_ids`),
		Entry("extension", `CREATE EXTENSION pg_trgm;`,
			`CREATE VIEW public.scores AS SELECT public.similarity('abc', 'abc') AS score;`,
			`SELECT score = 1 FROM public.scores`),
	)

	It("keeps a completed pre-script recorded when a definition fails and is corrected", func(ctx SpecContext) {
		bundle["db/01.sql"] = bundleFile("-- phase: pre\nCREATE TABLE public.contacts (id int);")
		bundle[file] = bundleFile(`CREATE VIEW public.valid AS SELECT 1 AS n;
CREATE VIEW public.contact_ids AS SELECT missing FROM public.contacts;`)
		Expect(apply(ctx)).To(MatchError(And(ContainSubstring(file+" statement 2"), ContainSubstring(`column "missing" does not exist`))))
		Expect(scalarOf(ctx, db, `SELECT to_regclass('public.contacts') IS NOT NULL AND to_regclass('public.valid') IS NULL`)).To(Equal("true"))
		bundle[file] = bundleFile(`CREATE VIEW public.contact_ids AS SELECT id FROM public.contacts;`)
		Expect(apply(ctx)).To(Succeed())
		Expect(preview(ctx).Artifact.Units).To(BeEmpty())
	})

	DescribeTable("rejects static errors before pending pre-scripts", func(ctx SpecContext, statement string) {
		bundle["db/01.sql"] = bundleFile("-- phase: pre\nCREATE TABLE public.contacts (id int);")
		bundle[file] = bundleFile(`CREATE VIEW public.ids AS SELECT 1 AS id;` + "\n" + statement)
		Expect(apply(ctx)).To(MatchError(ContainSubstring(file + " statement 2")))
		Expect(scalarOf(ctx, db, `SELECT to_regclass('public.contacts') IS NULL AND to_regclass('public.schema_migration_scripts') IS NULL`)).To(Equal("true"))
	},
		Entry("unsupported statement", `CREATE TABLE public.bad (id int);`),
		Entry("wrong schema", `CREATE VIEW other.bad AS SELECT 1 AS id;`),
		Entry("duplicate view", `CREATE VIEW public.ids AS SELECT 2 AS id;`),
	)

	DescribeTable("rejects invalid definitions before changing the target without pending pre-scripts", func(ctx SpecContext, statement, reason string) {
		mustExecAll(ctx, db, `CREATE TABLE public.probe (n integer)`)
		bundle["db/post.sql"] = bundleFile("INSERT INTO public.probe VALUES (2);")
		bundle[file] = bundleFile(`CREATE VIEW public.valid AS SELECT 1 AS n;` + "\n" + statement)
		bundle["db/definitions/other.sql"] = bundleFile(`CREATE FUNCTION public.answer(integer) RETURNS integer LANGUAGE sql AS $$SELECT $1$$;`)
		bundle["db/schema.hcl"] = bundleFile(people + `view "names" {
  schema = schema.public
  body = "SELECT name FROM public.person"
}`)
		Expect(apply(ctx)).To(MatchError(And(ContainSubstring("objects.sql"), MatchRegexp("(?i)"+reason))))
		Expect(scalarOf(ctx, db, `SELECT (to_regclass('public.person') IS NULL AND to_regclass('public.valid') IS NULL
AND to_regclass('public.names') IS NULL AND to_regprocedure('public.answer(integer)') IS NULL
AND to_regclass('public.schema_migration_scripts') IS NULL AND NOT EXISTS (SELECT FROM public.probe))`)).To(Equal("true"))
	},
		Entry("invalid function body", `CREATE FUNCTION public.bad() RETURNS int LANGUAGE sql AS $$SELECT 1 +$$;`, `syntax`),
		Entry("invalid SQL", `CREATE VIEW public.bad AS SELECT 1 + ;`, `syntax|parse|unexpected`),
		Entry("unknown column", `CREATE VIEW public.bad AS SELECT missing FROM public.person;`, `missing`),
		Entry("DML after a valid statement", `INSERT INTO public.probe VALUES (1);`, `insert`),
		Entry("table", `CREATE TABLE public.bad (n integer);`, `create table`),
		Entry("procedure", `CREATE PROCEDURE public.bad() LANGUAGE sql AS $$SELECT 1$$;`, `procedure`),
		Entry("materialized view", `CREATE MATERIALIZED VIEW public.bad AS SELECT 1 AS n;`, `materialized`),
		Entry("alter", `ALTER TABLE public.probe ADD COLUMN extra integer;`, `alter`),
		Entry("grant", `GRANT SELECT ON public.probe TO PUBLIC;`, `grant`),
		Entry("drop", `DROP TABLE public.probe;`, `drop`),
		Entry("unqualified view", `CREATE VIEW bad AS SELECT 1 AS n;`, `schema|qualif`),
		Entry("unqualified function", `CREATE FUNCTION bad() RETURNS int LANGUAGE sql AS $$SELECT 1$$;`, `schema|qualif`),
		Entry("unmanaged schema", `CREATE VIEW other.bad AS SELECT 1 AS n;`, `other`),
		Entry("comment outside the folder", `COMMENT ON VIEW public.names IS 'not SQL';`, `names`),
		Entry("wrong overload", `COMMENT ON FUNCTION public.answer(text) IS 'wrong';`, `answer`),
		Entry("duplicate SQL signature with a type alias", `CREATE OR REPLACE FUNCTION public.answer(x int) RETURNS int LANGUAGE sql AS $$SELECT x$$;`, `other\.sql`),
		Entry("duplicate HCL view", `CREATE VIEW public.names AS SELECT name FROM public.person;`, `schema\.hcl`),
	)
})
