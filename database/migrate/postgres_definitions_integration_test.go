//go:build integration

package migrate

import (
	"database/sql"
	"strings"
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

	const stamp = `CREATE FUNCTION public.stamp() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN NEW.name := NEW.name || TG_ARGV[0]; RETURN NEW; END $$;`
	const changed = `CREATE TRIGGER changed BEFORE UPDATE OF name ON public.person FOR EACH ROW
WHEN (OLD.name IS DISTINCT FROM NEW.name) EXECUTE FUNCTION public.stamp('!');
COMMENT ON TRIGGER changed ON public.person IS 'Mark edits';`
	const triggerRow = ` FROM pg_trigger WHERE tgrelid = 'public.person'::regclass AND tgname = 'changed'`
	const nameType = `SELECT format_type(atttypid, atttypmod) FROM pg_attribute WHERE attrelid = 'public.person'::regclass AND attname = 'name'`

	It("creates a trigger with its table and function, updates it and repairs drift", func(ctx SpecContext) {
		bundle[file] = bundleFile(changed + stamp)
		Expect(apply(ctx)).To(Succeed())
		mustExecAll(ctx, db, `INSERT INTO public.person VALUES (1, 'Ada')`)
		Expect(scalarOf(ctx, db, `UPDATE public.person SET name = name RETURNING name`)).To(Equal("Ada"))
		const update = `UPDATE public.person SET name = 'Grace' RETURNING name`
		Expect(scalarOf(ctx, db, update)).To(Equal("Grace!"))
		Expect(preview(ctx).Artifact.Units).To(BeEmpty())
		bundle[file] = bundleFile(strings.Replace(changed, "!", "?", 1) + stamp)
		for _, drift := range []string{"", `COMMENT ON TRIGGER changed ON public.person IS 'wrong'`,
			`DROP TRIGGER changed ON public.person; ` + changed, `DROP TRIGGER changed ON public.person`} {
			if drift != "" {
				mustExecAll(ctx, db, drift)
			}
			Expect(preview(ctx).Artifact.Units).NotTo(BeEmpty(), drift)
			Expect(apply(ctx)).To(Succeed(), drift)
			Expect(scalarOf(ctx, db, update)).To(Equal("Grace?"))
			Expect(scalarOf(ctx, db, `SELECT obj_description(oid, 'pg_trigger')`+triggerRow)).To(Equal("Mark edits"))
			Expect(preview(ctx).Artifact.Units).To(BeEmpty())
		}
	})

	It("distinguishes a deferred constraint trigger and a same-named INSTEAD OF view trigger", func(ctx SpecContext) {
		bundle[file] = bundleFile(`CREATE CONSTRAINT TRIGGER changed AFTER INSERT ON public.person
DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION public.stamp('!');
CREATE TRIGGER changed INSTEAD OF INSERT ON public.names FOR EACH ROW EXECUTE FUNCTION public.stamp('?');
CREATE VIEW public.names AS SELECT name FROM public.person;` + stamp)
		Expect(apply(ctx)).To(Succeed())
		Expect(scalarOf(ctx, db, `SELECT tgconstraint <> 0 AND tgdeferrable AND tginitdeferred`+triggerRow)).To(Equal("true"))
		Expect(scalarOf(ctx, db, `INSERT INTO public.names VALUES ('Ada') RETURNING name`)).To(Equal("Ada?"))
		Expect(preview(ctx).Artifact.Units).To(BeEmpty())
		mustExecAll(ctx, db, `ALTER TABLE public.person ENABLE REPLICA TRIGGER changed`)
		bundle[file] = bundleFile(strings.NewReplacer("INITIALLY DEFERRED", "INITIALLY IMMEDIATE", "'?'", "'!'").Replace(string(bundle[file].Data)))
		for _, drift := range []string{"", `DROP TRIGGER changed ON public.names`, `DROP TRIGGER changed ON public.person`} {
			if drift != "" {
				mustExecAll(ctx, db, drift)
			}
			Expect(apply(ctx)).To(Succeed())
			Expect(scalarOf(ctx, db, `SELECT tgconstraint <> 0 AND NOT tginitdeferred`+triggerRow)).To(Equal("true"))
			Expect(scalarOf(ctx, db, `INSERT INTO public.names VALUES ('Ada') RETURNING name`)).To(Equal("Ada!"))
			if drift == "" {
				Expect(scalarOf(ctx, db, `SELECT tgenabled`+triggerRow)).To(Equal("R"))
			}
			Expect(preview(ctx).Artifact.Units).To(BeEmpty())
		}
	})

	It("refuses a retype under another bundle's trigger but rebuilds a declared one still disabled", func(ctx SpecContext) {
		bundle[file] = bundleFile(stamp + changed)
		Expect(apply(ctx)).To(Succeed())
		mustExecAll(ctx, db, `ALTER TABLE public.person DISABLE TRIGGER changed`)
		bundle[file] = bundleFile(stamp + strings.Replace(changed, "CREATE TRIGGER", "CREATE OR REPLACE TRIGGER", 1))
		Expect(preview(ctx).Artifact.Units).To(BeEmpty())
		bundle[file] = bundleFile(stamp + strings.Replace(changed, "!", "?", 1))
		Expect(apply(ctx)).To(Succeed())
		Expect(scalarOf(ctx, db, `SELECT tgenabled`+triggerRow)).To(Equal("D"))
		bundle["db/schema.hcl"] = bundleFile(strings.Replace(people, "type = text", "type = varchar(40)", 1))
		bundle[file] = bundleFile(stamp)
		Expect(apply(ctx, WithName("other"))).To(MatchError(ContainSubstring("changed")))
		bundle[file] = bundleFile(stamp + changed)
		Expect(apply(ctx)).To(Succeed())
		Expect(scalarOf(ctx, db, nameType)).To(Equal("character varying(40)"))
		Expect(scalarOf(ctx, db, `SELECT tgenabled`+triggerRow)).To(Equal("D"))
		Expect(preview(ctx).Artifact.Units).To(BeEmpty())
	})

	It("manages a trigger alone on an existing table and function", func(ctx SpecContext) {
		mustExecAll(ctx, db, `CREATE TABLE public.person (id integer, name text)`, stamp)
		delete(bundle, "db/schema.hcl")
		bundle[file] = bundleFile(changed)
		Expect(apply(ctx)).To(Succeed())
		Expect(preview(ctx).Artifact.Units).To(BeEmpty())
		Expect(apply(ctx, WithDrops())).To(Succeed())
		Expect(apply(ctx, WithCompleteSchema())).To(MatchError(ContainSubstring("which the plan drops")))
	})

	It("rebuilds a trigger that stops reading a dropped column", func(ctx SpecContext) {
		bundle[file] = bundleFile(stamp + changed)
		Expect(apply(ctx)).To(Succeed())
		bundle["db/schema.hcl"] = bundleFile(strings.Replace(people, `  column "name" { type = text }`, "", 1))
		bundle[file] = bundleFile(`CREATE FUNCTION public.stamp() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NEW; END $$;
CREATE TRIGGER changed BEFORE UPDATE OF id ON public.person FOR EACH ROW EXECUTE FUNCTION public.stamp();`)
		Expect(apply(ctx, WithDrops())).To(Succeed())
		Expect(scalarOf(ctx, db, `SELECT obj_description(oid,'pg_trigger')`+triggerRow)).To(Equal("Mark edits"))
		Expect(preview(ctx, WithDrops()).Artifact.Units).To(BeEmpty())
	})

	It("moves a trigger off a function being recreated with an incompatible return type", func(ctx SpecContext) {
		bundle[file] = bundleFile(stamp + changed)
		Expect(apply(ctx)).To(Succeed())
		bundle[file] = bundleFile(`CREATE FUNCTION public.stamp() RETURNS int LANGUAGE sql AS $$SELECT 42$$;`)
		Expect(apply(ctx, WithName("other"))).To(MatchError(ContainSubstring("changed")))
		bundle[file] = bundleFile(`CREATE FUNCTION public.stamp() RETURNS int LANGUAGE sql AS $$SELECT 42$$;` +
			strings.ReplaceAll(stamp+changed, "public.stamp", "public.mark"))
		Expect(apply(ctx)).To(Succeed())
		Expect(scalarOf(ctx, db, `SELECT public.stamp()`+triggerRow+` AND tgfoid = 'public.mark()'::regprocedure`)).To(Equal("42"))
		Expect(preview(ctx).Artifact.Units).To(BeEmpty())
	})

	It("rolls back the retype and trigger drop if live trigger creation fails", func(ctx SpecContext) {
		bundle[file] = bundleFile(stamp + changed)
		Expect(apply(ctx)).To(Succeed())
		mustExecAll(ctx, db, `CREATE FUNCTION public.reject_trigger() RETURNS event_trigger LANGUAGE plpgsql AS $$
BEGIN RAISE EXCEPTION 'trigger creation blocked'; END $$`,
			`CREATE EVENT TRIGGER reject_trigger ON ddl_command_start WHEN TAG IN ('CREATE TRIGGER') EXECUTE FUNCTION public.reject_trigger()`)
		bundle["db/schema.hcl"] = bundleFile(strings.Replace(people, "type = text", "type = varchar(40)", 1))
		Expect(apply(ctx)).To(MatchError(And(ContainSubstring("trigger creation blocked"), ContainSubstring(file+" statement 2"))))
		Expect(scalarOf(ctx, db, nameType)).To(Equal("text"))
		Expect(scalarOf(ctx, db, `SELECT obj_description(oid, 'pg_trigger')`+triggerRow)).To(Equal("Mark edits"))
	})

	It("revokes PUBLIC on new and existing functions and grants a live-only role without replacing other grants", func(ctx SpecContext) {
		role := disposableRoles(db, "caller")[0]
		const existing = `CREATE FUNCTION public.answer() RETURNS int LANGUAGE sql AS $$SELECT 42$$;`
		mustExecAll(ctx, db, `CREATE ROLE `+role, existing, `GRANT EXECUTE ON FUNCTION public.answer() TO pg_monitor`)
		bundle[file] = bundleFile(existing + `
REVOKE ALL ON FUNCTION public.answer() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION public.answer() TO ` + role + `;
CREATE FUNCTION public.answer(integer) RETURNS int LANGUAGE sql AS $$SELECT $1$$;
REVOKE ALL ON FUNCTION public.answer(integer) FROM PUBLIC;`)
		for i := range 2 {
			if i == 1 {
				mustExecAll(ctx, db, `GRANT EXECUTE ON FUNCTION public.answer() TO PUBLIC`, `REVOKE EXECUTE ON FUNCTION public.answer() FROM `+role)
			}
			Expect(apply(ctx)).To(Succeed())
			Expect(scalarOf(ctx, db, `SELECT NOT has_function_privilege('pg_signal_backend', 'public.answer()', 'EXECUTE')
AND NOT has_function_privilege('pg_signal_backend', 'public.answer(integer)', 'EXECUTE')
AND has_function_privilege('`+role+`', 'public.answer()', 'EXECUTE')
AND has_function_privilege('pg_monitor', 'public.answer()', 'EXECUTE')`)).To(Equal("true"))
			Expect(preview(ctx).Artifact.Units).To(BeEmpty())
		}
	})

	It("uses the last instruction per grantee and leaves an omitted ACL alone", func(ctx SpecContext) {
		mustExecAll(ctx, db, `ALTER DEFAULT PRIVILEGES REVOKE EXECUTE ON FUNCTIONS FROM PUBLIC`)
		const fn = `CREATE FUNCTION public.answer(int) RETURNS int LANGUAGE sql AS $$SELECT $1$$;`
		const acl = `GRANT ALL PRIVILEGES ON FUNCTION public.answer(int) TO pg_monitor, pg_signal_backend;
REVOKE EXECUTE ON FUNCTION public.answer(integer) FROM pg_monitor;`
		const grants = `SELECT string_agg(CASE WHEN grantee=0 THEN 'PUBLIC' ELSE pg_get_userbyid(grantee) END, ',' ORDER BY grantee)
FROM pg_proc p, aclexplode(coalesce(p.proacl,acldefault('f',p.proowner))) WHERE p.oid='public.answer(integer)'::regprocedure AND grantee<>proowner`
		bundle[file] = bundleFile(acl + fn)
		Expect(apply(ctx, WithDetectDrift(false))).To(Succeed())
		Expect(scalarOf(ctx, db, grants)).To(Equal("PUBLIC,pg_signal_backend"))
		bundle[file] = bundleFile(acl + `REVOKE ALL ON FUNCTION public.answer(int) FROM PUBLIC;` + fn)
		Expect(apply(ctx, WithDetectDrift(false))).To(Succeed())
		Expect(scalarOf(ctx, db, grants)).To(Equal("pg_signal_backend"))
		bundle[file] = bundleFile(fn)
		Expect(apply(ctx, WithDrops())).To(Succeed())
		Expect(scalarOf(ctx, db, grants)).To(Equal("pg_signal_backend"))
	})

	It("rejects HCL function permission targets before the schema step", func(ctx SpecContext) {
		bundle["db/schema.hcl"] = bundleFile(people + `permission {
  for = "function:public.answer()"
  to = "pg_monitor"
  privileges = [EXECUTE]
}`)
		bundle[file] = bundleFile(`CREATE FUNCTION public.answer() RETURNS int LANGUAGE sql AS $$SELECT 1$$;
REVOKE EXECUTE ON FUNCTION public.answer() FROM pg_monitor;`)
		Expect(apply(ctx)).To(MatchError(ContainSubstring("unsupported permission target kind")))
		Expect(scalarOf(ctx, db, `SELECT to_regprocedure('public.answer()') IS NULL`)).To(Equal("true"))
	})

	It("refuses a rebuild that would break an external column default", func(ctx SpecContext) {
		bundle[file] = bundleFile(`CREATE FUNCTION public.answer() RETURNS integer LANGUAGE sql AS $$SELECT 42$$;`)
		Expect(apply(ctx)).To(Succeed())
		mustExecAll(ctx, db, `CREATE TABLE public.external_use (n integer DEFAULT public.answer())`)
		bundle[file] = bundleFile(`CREATE FUNCTION public.answer() RETURNS text LANGUAGE sql AS $$SELECT 'new'::text$$;`)
		Expect(apply(ctx)).To(MatchError(ContainSubstring("answer")))
		Expect(scalarOf(ctx, db, `INSERT INTO public.external_use DEFAULT VALUES RETURNING n`)).To(Equal("42"))
	})

	It("drops recorded definitions by default, leaving undeclared objects alone even with drops enabled", func(ctx SpecContext) {
		bundle["db/schema.hcl"] = bundleFile(people + `view "names" {
  schema = schema.public
  body = "SELECT name FROM public.person"
}`)
		mustExecAll(ctx, db, `CREATE VIEW public.retained AS SELECT 1 AS n`)
		bundle[file] = bundleFile(stamp + changed + `CREATE VIEW public.old AS SELECT public.answer() AS n;
CREATE FUNCTION public.answer() RETURNS integer LANGUAGE sql AS $$SELECT 42$$;
REVOKE EXECUTE ON FUNCTION public.answer() FROM PUBLIC;`)
		Expect(apply(ctx, WithDetectDrift(false))).To(Succeed())
		mustExecAll(ctx, db, `CREATE OR REPLACE FUNCTION public.answer() RETURNS integer LANGUAGE sql AS $$SELECT 73$$`)
		bundle[file] = bundleFile(`CREATE VIEW public.current_names AS SELECT * FROM public.names;`)
		p := preview(ctx)
		Expect(p.Artifact.Desired.Ownership.Drops).To(HaveLen(4))
		Expect(p.Artifact.Desired.Ownership.Drops[0].SQL).To(ContainSubstring("SELECT 73"))
		Expect(scalarOf(ctx, db, `SELECT n FROM public.old`)).To(Equal("73"))
		for _, extra := range [][]Option{{WithDetectDrift(false)}, {WithDrops()}} {
			Expect(apply(ctx, extra...)).To(Succeed())
			Expect(scalarOf(ctx, db, `SELECT n + (SELECT count(*) FROM public.current_names) FROM public.retained`)).To(Equal("1"))
			Expect(scalarOf(ctx, db, `SELECT to_regclass('public.old') IS NULL AND to_regprocedure('public.answer()') IS NULL
AND to_regprocedure('public.stamp()') IS NULL AND NOT EXISTS (SELECT 1`+triggerRow+`)`)).To(Equal("true"))
			Expect(preview(ctx, extra...).Artifact.Changes).To(BeEmpty())
		}
	})

	It("keeps the same overload and view when moving between SQL files and HCL", func(ctx SpecContext) {
		const sql = `CREATE FUNCTION public.echo(int) RETURNS integer LANGUAGE sql AS $$SELECT $1$$;
CREATE VIEW public.report AS SELECT public.echo(1) AS n;`
		bundle[file] = bundleFile(sql)
		Expect(apply(ctx)).To(Succeed())
		const ids = `SELECT 'echo(int)'::regprocedure::oid || ':' || 'report'::regclass::oid`
		original := scalarOf(ctx, db, ids)
		delete(bundle, file)
		bundle["db/schema.hcl"] = bundleFile(people + `function "echo" {
  schema = schema.public
  lang = SQL
  arg { type = integer }
  return = integer
  body = "SELECT $1"
}
view "report" {
  schema = schema.public
  body = "SELECT public.echo(1) AS n"
}`)
		Expect(preview(ctx).Artifact.Desired.Ownership.Drops).To(BeEmpty())
		Expect(Apply(ctx, dsn, bundle, WithDir("db"))).To(Succeed())
		Expect(scalarOf(ctx, db, ids)).To(Equal(original))
		bundle["db/schema.hcl"] = bundleFile(people)
		bundle["db/definitions/moved.sql"] = bundleFile(sql)
		Expect(apply(ctx)).To(Succeed())
		Expect(scalarOf(ctx, db, ids)).To(Equal(original))
		Expect(preview(ctx).Artifact.Units).To(BeEmpty())
	})

	It("guards empty or missing definitions before scripts and rolls back a failed removal", func(ctx SpecContext) {
		bundle[file] = bundleFile(`CREATE FUNCTION public.answer() RETURNS int LANGUAGE sql AS $$SELECT 42$$;
CREATE VIEW public.report AS SELECT public.answer() AS n;`)
		Expect(apply(ctx)).To(Succeed())
		bundle["db/pre.sql"] = bundleFile("-- phase: pre\nCREATE TABLE ran_pre(id int);")
		bundle[file] = bundleFile("-- no declarations")
		Expect(apply(ctx, WithDrops())).To(MatchError(ContainSubstring("WithAllowEmptyDefinitions")))
		delete(bundle, file)
		Expect(apply(ctx)).To(MatchError(ContainSubstring("WithAllowEmptyDefinitions")))
		Expect(Apply(ctx, dsn, bundle, WithDir("db"))).To(MatchError(ContainSubstring("WithAllowEmptyDefinitions")))
		_, err := PreviewBundle(ctx, db, "postgres", bundle, WithDir("db"))
		Expect(err).To(MatchError(ContainSubstring("--allow-empty-definitions")))
		Expect(scalarOf(ctx, db, `SELECT to_regclass('ran_pre') IS NULL`)).To(Equal("true"))
		delete(bundle, "db/pre.sql")
		mustExecAll(ctx, db, `CREATE FUNCTION stop_drop() RETURNS event_trigger LANGUAGE plpgsql AS $$
BEGIN RAISE EXCEPTION 'blocked removal'; END $$`,
			`CREATE EVENT TRIGGER stop_drop ON ddl_command_start WHEN TAG IN ('DROP FUNCTION') EXECUTE FUNCTION stop_drop()`)
		Expect(apply(ctx, WithAllowEmptyDefinitions())).To(MatchError(ContainSubstring("blocked removal")))
		Expect(scalarOf(ctx, db, `SELECT n FROM report`)).To(Equal("42"))
		Expect(scalarOf(ctx, db, `SELECT count(*) FROM schema_migration_definitions`)).To(Equal("3"))
		mustExecAll(ctx, db, `DROP EVENT TRIGGER stop_drop`, `DROP VIEW public.report`)
		Expect(Apply(ctx, dsn, bundle, WithDir("db"), WithAllowEmptyDefinitions())).To(Succeed())
		Expect(scalarOf(ctx, db, `SELECT kind FROM schema_migration_definitions`)).To(Equal("table"))
		Expect(preview(ctx).Artifact.Units).To(BeEmpty())
	})

	DescribeTable("refuses missing HCL before running pre-scripts", func(ctx SpecContext, hcl, object string) {
		bundle["db/schema.hcl"] = bundleFile(hcl)
		bundle[file] = bundleFile(`CREATE VIEW public.report AS SELECT 42 AS n;`)
		Expect(apply(ctx)).To(Succeed())
		delete(bundle, "db/schema.hcl")
		bundle["db/pre.sql"] = bundleFile("-- phase: pre\nCREATE TABLE ran_pre(id int);")
		for _, options := range [][]Option{
			{WithDir("db"), WithDefinitions("db/definitions"), WithDrops()},
			{WithDir("db"), WithDefinitions("db/definitions"), WithAllowEmptyDefinitions(), WithCompleteSchema()},
			{WithDir("db"), WithAllowEmptyDefinitions(), WithDrops()},
		} {
			missing := MatchError(And(ContainSubstring("no .hcl files"), ContainSubstring(object)))
			_, err := PreviewBundle(ctx, db, "postgres", bundle, options...)
			Expect(err).To(missing)
			Expect(Apply(ctx, dsn, bundle, options...)).To(missing)
		}
		Expect(scalarOf(ctx, db, `SELECT to_regclass('ran_pre') IS NULL AND to_regtype('`+object+`') IS NOT NULL AND n=42 FROM report`)).To(Equal("true"))
		delete(bundle, "db/pre.sql")
		bundle["db/schema.hcl"] = bundleFile(`schema "public" {}`)
		Expect(apply(ctx, WithDrops())).To(Succeed())
		Expect(scalarOf(ctx, db, `SELECT to_regtype('`+object+`') IS NULL AND n=42 FROM report`)).To(Equal("true"))
	}, Entry("table", people, "person"), Entry("enum only", `schema "public" {}
enum "mood" {
  schema = schema.public
  values = ["ok", "good"]
}`, "mood"))

	It("blocks a table drop under another bundle's trigger unless the schema is complete", func(ctx SpecContext) {
		Expect(apply(ctx, WithName("cap"))).To(Succeed())
		delete(bundle, "db/schema.hcl")
		bundle[file] = bundleFile(stamp + changed)
		Expect(apply(ctx, WithName("gav"))).To(Succeed())
		delete(bundle, file)
		bundle["db/schema.hcl"] = bundleFile(`schema "public" {}`)
		conflict := And(ContainSubstring("person"), ContainSubstring("changed"), ContainSubstring("gav"))
		_, err := PreviewBundle(ctx, db, "postgres", bundle, WithDir("db"), WithName("cap"), WithDrops())
		Expect(err).To(MatchError(conflict))
		Expect(apply(ctx, WithName("cap"), WithDrops())).To(MatchError(conflict))
		Expect(scalarOf(ctx, db, `SELECT count(*)`+triggerRow)).To(Equal("1"))
		Expect(preview(ctx, WithName("cap"), WithCompleteSchema()).Warnings).To(ContainElement(conflict))
		Expect(apply(ctx, WithName("cap"), WithCompleteSchema())).To(Succeed())
		Expect(scalarOf(ctx, db, `SELECT to_regclass('person') IS NULL AND NOT EXISTS (SELECT FROM schema_migration_definitions WHERE kind='trigger')`)).To(Equal("true"))
	})

	It("rejects an unmanaged reader, then switches the declared readers off removed functions", func(ctx SpecContext) {
		const answer = `CREATE FUNCTION public.answer() RETURNS int LANGUAGE sql AS $$SELECT 42$$;`
		bundle[file] = bundleFile(answer + stamp + changed + `CREATE VIEW public.report AS SELECT public.answer() AS n;`)
		Expect(apply(ctx)).To(Succeed())
		mustExecAll(ctx, db, `CREATE VIEW public.external AS SELECT public.answer() AS n`,
			`ALTER TABLE person ALTER COLUMN id SET DEFAULT answer(), ADD CONSTRAINT positive CHECK (id >= answer())`)
		bundle[file] = bundleFile(strings.ReplaceAll(stamp+changed, "public.stamp", "public.mark") + `
CREATE FUNCTION public.replacement() RETURNS int LANGUAGE sql AS $$SELECT 5$$;
CREATE VIEW public.report AS SELECT 9 AS n;`)
		bundle["db/schema.hcl"] = bundleFile(strings.Replace(people, `column "id" { type = integer }`, `column "id" {
    type = integer
    default = sql("public.replacement()")
  }
  check "positive" { expr = "id >= public.replacement()" }`, 1))
		_, err := PreviewBundle(ctx, db, "postgres", bundle, opts...)
		Expect(err).To(MatchError(And(ContainSubstring("answer"), ContainSubstring("external"))))
		mustExecAll(ctx, db, `DROP VIEW public.external`)
		Expect(apply(ctx)).To(Succeed())
		Expect(scalarOf(ctx, db, `INSERT INTO person(name) VALUES ('Ada') RETURNING id`)).To(Equal("5"))
		Expect(scalarOf(ctx, db, `SELECT n FROM report WHERE to_regprocedure('answer()') IS NULL AND to_regprocedure('stamp()') IS NULL`)).To(Equal("9"))
		Expect(preview(ctx).Artifact.Units).To(BeEmpty())
	})

	Describe("simultaneous removal", func() {
		const names = `CREATE VIEW public.names AS SELECT name FROM public.person;`
		DescribeTable("does not rebuild a removed reader when retyping a column", func(ctx SpecContext, reader string) {
			bundle[file] = bundleFile(stamp + reader)
			Expect(apply(ctx)).To(Succeed())
			bundle[file] = bundleFile(stamp)
			bundle["db/schema.hcl"] = bundleFile(strings.Replace(people, "type = text", "type = varchar(40)", 1))
			Expect(apply(ctx)).To(Succeed())
			Expect(scalarOf(ctx, db, nameType)).To(Equal("character varying(40)"))
			Expect(scalarOf(ctx, db, `SELECT to_regclass('names') IS NULL AND NOT EXISTS (SELECT 1`+triggerRow+`)`)).To(Equal("true"))
			Expect(preview(ctx).Artifact.Units).To(BeEmpty())
		}, Entry("view", names), Entry("trigger", changed))

		It("drops a table with its view, row type functions and trigger", func(ctx SpecContext) {
			bundle[file] = bundleFile(stamp + changed + names + `
CREATE FUNCTION public.everyone() RETURNS SETOF public.person LANGUAGE sql AS $$SELECT * FROM public.person$$;
CREATE FUNCTION public.label(p public.person) RETURNS text LANGUAGE sql AS $$SELECT $1.name$$;`)
			Expect(apply(ctx)).To(Succeed())
			bundle["db/schema.hcl"] = bundleFile(`schema "public" {}`)
			bundle[file] = bundleFile("-- removed")
			Expect(apply(ctx, WithDrops(), WithAllowEmptyDefinitions())).To(Succeed())
			Expect(scalarOf(ctx, db, `SELECT to_regclass('names') IS NULL AND to_regclass('person') IS NULL
AND to_regproc('everyone') IS NULL AND to_regproc('label') IS NULL AND to_regproc('stamp') IS NULL
AND NOT EXISTS (SELECT FROM schema_migration_definitions)`)).To(Equal("true"))
			Expect(preview(ctx, WithDrops()).Artifact.Units).To(BeEmpty())
		})

		It("drops an enum with a view and a function using it", func(ctx SpecContext) {
			bundle["db/schema.hcl"] = bundleFile(people + `enum "mood" {
  schema = schema.public
  values = ["ok", "good"]
}`)
			bundle[file] = bundleFile(`CREATE FUNCTION public.label(public.mood) RETURNS text LANGUAGE sql AS $$SELECT $1::text$$;
CREATE VIEW public.moods AS SELECT 'good'::public.mood AS mood;`)
			Expect(apply(ctx)).To(Succeed())
			bundle["db/schema.hcl"] = bundleFile(people)
			bundle[file] = bundleFile("-- removed")
			Expect(apply(ctx, WithDrops(), WithAllowEmptyDefinitions())).To(Succeed())
			Expect(scalarOf(ctx, db, `SELECT to_regtype('mood') IS NULL AND to_regclass('moods') IS NULL AND to_regproc('label') IS NULL`)).To(Equal("true"))
			Expect(preview(ctx, WithDrops()).Artifact.Units).To(BeEmpty())
		})

		It("drops a column with the view reading it", func(ctx SpecContext) {
			bundle[file] = bundleFile(names)
			Expect(apply(ctx)).To(Succeed())
			bundle["db/schema.hcl"] = bundleFile(strings.Replace(people, `column "name" { type = text }`, "", 1))
			bundle[file] = bundleFile("-- removed")
			Expect(apply(ctx, WithDrops(), WithAllowEmptyDefinitions())).To(Succeed())
			Expect(scalarOf(ctx, db, `SELECT to_regclass('names') IS NULL AND NOT EXISTS (SELECT FROM pg_attribute WHERE attrelid='person'::regclass AND attname='name')`)).To(Equal("true"))
			Expect(preview(ctx, WithDrops()).Artifact.Units).To(BeEmpty())
		})

		It("blocks a function drop when the omitted column keeps its default", func(ctx SpecContext) {
			bundle[file] = bundleFile(`CREATE FUNCTION public.label() RETURNS text LANGUAGE sql AS $$SELECT 'Ada'::text$$;`)
			Expect(apply(ctx)).To(Succeed())
			mustExecAll(ctx, db, `ALTER TABLE person ALTER COLUMN name SET DEFAULT label()`)
			bundle["db/schema.hcl"] = bundleFile(strings.Replace(people, `column "name" { type = text }`, "", 1))
			bundle[file] = bundleFile(stamp)
			_, err := PreviewBundle(ctx, db, "postgres", bundle, opts...)
			Expect(err).To(MatchError(And(ContainSubstring("label"), ContainSubstring("person"), ContainSubstring("name"))))
		})
	})

	It("drops only the old overload and forgets triggers with their dropped table", func(ctx SpecContext) {
		const fn = `CREATE FUNCTION public.echo(int) RETURNS text LANGUAGE sql AS $$SELECT $1::text$$;`
		bundle[file] = bundleFile(stamp + changed + fn)
		Expect(apply(ctx)).To(Succeed())
		mustExecAll(ctx, db, `CREATE FUNCTION public.echo(boolean) RETURNS text LANGUAGE sql AS $$SELECT $1::text$$`)
		bundle[file] = bundleFile(strings.Replace(fn, "echo(int)", "echo(text)", 1))
		bundle["db/schema.hcl"] = bundleFile(`schema "public" {}`)
		Expect(apply(ctx, WithDrops())).To(Succeed())
		Expect(scalarOf(ctx, db, `SELECT to_regclass('person') IS NULL AND to_regprocedure('echo(int)') IS NULL
AND to_regprocedure('echo(boolean)') IS NOT NULL AND to_regprocedure('echo(text)') IS NOT NULL`)).To(Equal("true"))
		Expect(scalarOf(ctx, db, `SELECT count(*) FROM schema_migration_definitions WHERE kind='trigger'`)).To(Equal("0"))
		Expect(preview(ctx, WithDrops()).Artifact.Units).To(BeEmpty())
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
		mustExecAll(ctx, db, `CREATE VIEW public.report AS SELECT 8 AS n`)
		bundle[path] = bundleFile(`CREATE VIEW tenant.replacement AS SELECT 5 AS n;`)
		Expect(Apply(ctx, dsn, bundle, options...)).To(Succeed())
		Expect(scalarOf(ctx, db, `SELECT n FROM public.report WHERE to_regclass('tenant.report') IS NULL`)).To(Equal("8"))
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
		bundle["db/definitions/other.sql"] = bundleFile(`CREATE FUNCTION public.answer(integer) RETURNS integer LANGUAGE sql AS $$SELECT $1$$;
REVOKE ALL ON FUNCTION public.answer(int) FROM PUBLIC;`)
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
		Entry("unqualified trigger target", `CREATE TRIGGER bad BEFORE INSERT ON person FOR EACH ROW EXECUTE FUNCTION public.stamp();`+stamp, `schema|qualif`),
		Entry("duplicate trigger", stamp+changed+changed, `changed`),
		Entry("missing trigger column", stamp+strings.Replace(changed, "UPDATE OF name", "UPDATE OF missing", 1), `missing`),
		Entry("undeclared trigger comment", `COMMENT ON TRIGGER absent ON public.person IS 'wrong';`, `absent`),
		Entry("undeclared function ACL", `REVOKE ALL ON FUNCTION public.absent() FROM PUBLIC;`, `absent`),
		Entry("split-file function ACL", `GRANT EXECUTE ON FUNCTION public.answer(integer) TO pg_monitor;`, `answer|same file`),
		Entry("missing role", `GRANT EXECUTE ON FUNCTION public.f() TO missing_role_1234; CREATE FUNCTION public.f() RETURNS int LANGUAGE sql AS $$SELECT 1$$;`, `missing_role_1234`),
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
