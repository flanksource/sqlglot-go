//go:build integration

package migrate

import (
	"context"
	"database/sql"
	"os"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("PostgreSQL function bundles", Label("integration"), func() {
	const people = `schema "public" {}
table "person" {
  schema = schema.public
  column "id" { type = integer }
  column "name" { type = text }
}
`
	const fn = `function "person_name" {
  schema = schema.public
  lang = SQL
  arg "person_id" { type = integer }
  return = text
  volatility = STABLE
  body = "SELECT name FROM public.person WHERE id = person_id"
}
`
	const view = `view "names" {
  schema = schema.public
  body = "SELECT public.person_name(id) AS label FROM public.person"
}
`
	var db *sql.DB
	var dsn string
	BeforeEach(func(ctx SpecContext) { dsn, db = newPostgresDatabase(ctx) })
	apply := func(ctx SpecContext, hcl string, extra ...Option) error {
		return Apply(ctx, dsn, hclBundle(hcl, nil), append([]Option{WithDir("db")}, extra...)...)
	}
	preview := func(ctx SpecContext, hcl string, extra ...Option) Preview {
		p, err := PreviewBundle(ctx, db, "postgres", hclBundle(hcl, nil), append([]Option{WithDir("db")}, extra...)...)
		Expect(err).NotTo(HaveOccurred())
		return p
	}
	DescribeTable("copies undeclared dependencies", func(ctx SpecContext, setup, query string) {
		mustExecAll(ctx, db, setup)
		external := WithExclude("accumulate", "matches", "price*")
		hcl := people + `view "report" {
 schema = schema.public
 body = "` + query + `"
}`
		Expect(preview(ctx, hcl, external).Artifact.Units).NotTo(BeEmpty())
		Expect(apply(ctx, hcl, external)).To(Succeed())
		Expect(preview(ctx, hcl, external).Artifact.Units).To(BeEmpty())
	},
		Entry("primary keys", `CREATE TABLE source (id int, tenant int, label text, PRIMARY KEY (tenant,id))`, `SELECT id, label FROM source GROUP BY tenant,id`),
		Entry("column collations", `CREATE TABLE source (label text COLLATE "C")`, `SELECT label FROM source`),
		Entry("foreign tables without their server or wrapper", `
			CREATE FOREIGN DATA WRAPPER test_fdw NO HANDLER;
			CREATE SERVER remote FOREIGN DATA WRAPPER test_fdw;
			CREATE TYPE ticket_state AS ENUM ('open', 'closed');
			CREATE FOREIGN TABLE source (state ticket_state, label text COLLATE "C") SERVER remote`,
			`SELECT state, label FROM source`),
		Entry("aggregates", `CREATE FUNCTION accumulate(int,int) RETURNS int LANGUAGE SQL RETURN $1+$2; CREATE AGGREGATE total(int) (SFUNC=accumulate, STYPE=int, INITCOND='0')`, `SELECT total(id) AS n FROM person`),
		Entry("range types", `CREATE TYPE price AS RANGE (subtype=numeric); CREATE TABLE source (cost price)`, `SELECT cost FROM source`),
		Entry("composite types containing ranges", `CREATE TYPE price AS RANGE (subtype=numeric); CREATE TYPE offer AS (cost price); CREATE TABLE source (item offer)`, `SELECT (item).cost FROM source`),
		Entry("operators", `CREATE FUNCTION matches(int,int) RETURNS boolean LANGUAGE SQL RETURN $1=$2; CREATE OPERATOR @@ (FUNCTION=matches, LEFTARG=int, RIGHTARG=int)`, `SELECT id @@ 1 AS matched FROM person`),
	)
	It("names an unsupported transitive dependency during planning", func(ctx SpecContext) {
		mustExecAll(ctx, db, `CREATE TEXT SEARCH CONFIGURATION custom_search (COPY=english)`, `CREATE VIEW source AS SELECT to_tsvector('custom_search', 'test') AS doc`)
		hcl := people + `view "report" {
 schema = schema.public
 body = "SELECT doc FROM source"
}`
		_, err := PreviewBundle(ctx, db, "postgres", hclBundle(hcl, nil), WithDir("db"), WithExclude("source"))
		Expect(err).To(MatchError(ContainSubstring("text search configuration public.custom_search")))
	})
	It("does not start a shadow for plain tables or identical stored expressions", func(ctx SpecContext) {
		opts := []Option{WithDir("db"), WithShadowDatabaseURL("postgres://127.0.0.1:1/unreachable?sslmode=disable")}
		bundle := hclBundle(people, nil)
		Expect(Apply(ctx, dsn, bundle, opts...)).To(Succeed())
		mustExecAll(ctx, db, "ALTER TABLE person ALTER COLUMN id SET DEFAULT 42")
		bundle = hclBundle(strings.Replace(people, `{ type = integer }`, "{\n type = integer\n default = 42\n }", 1), nil)
		p, err := PreviewBundle(ctx, db, "postgres", bundle, opts...)
		Expect(err).NotTo(HaveOccurred())
		Expect(p.Artifact.Units).To(BeEmpty())
		Expect(Apply(ctx, dsn, bundle, opts...)).To(Succeed())
		_, err = PreviewBundle(ctx, db, "postgres", hclBundle(people+fn+view, nil), opts...)
		Expect(err).To(MatchError(ContainSubstring("connect to shadow")))
	})
	const defaults = `function "greet" {
  schema = schema.public
  lang = SQL
  arg "who" {
    type = text
    default = "Ada"
  }
  arg "at_time" {
    type = timestamptz
    default = sql("now()")
  }
  return = text
  body = "SELECT who"
}
`
	It("normalizes defaults, repairs drift and rebuilds only when removing a default", func(ctx SpecContext) {
		hcl := people + defaults
		Expect(apply(ctx, hcl)).To(Succeed())
		Expect(preview(ctx, hcl).Artifact.Units).To(BeEmpty())
		Expect(apply(ctx, hcl)).To(Succeed())
		const oid = `SELECT 'greet(text,timestamptz)'::regprocedure::oid`
		original := scalarOf(ctx, db, oid)
		changed := strings.Replace(hcl, "Ada", "Grace", 1)
		Expect(apply(ctx, changed)).To(Succeed())
		Expect(scalarOf(ctx, db, "SELECT greet()")).To(Equal("Grace"))
		Expect(scalarOf(ctx, db, oid)).To(Equal(original))
		mustExecAll(ctx, db, `CREATE OR REPLACE FUNCTION greet(who text DEFAULT 'manual', at_time timestamptz DEFAULT now()) RETURNS text LANGUAGE SQL AS $$SELECT who$$`, `GRANT EXECUTE ON FUNCTION greet(text,timestamptz) TO pg_monitor`, `REVOKE EXECUTE ON FUNCTION greet(text,timestamptz) FROM PUBLIC`)
		Expect(preview(ctx, changed).Artifact.Changes).To(HaveLen(1))
		Expect(apply(ctx, changed)).To(Succeed())
		Expect(scalarOf(ctx, db, "SELECT greet()")).To(Equal("Grace"))
		removed := strings.Replace(hcl, `default = "Ada"`, "", 1)
		Expect(apply(ctx, removed)).To(Succeed())
		rebuilt := scalarOf(ctx, db, oid)
		Expect(rebuilt).NotTo(Equal(original))
		Expect(scalarOf(ctx, db, `SELECT pronargdefaults FROM pg_proc WHERE oid='greet(text,timestamptz)'::regprocedure AND has_function_privilege('pg_monitor',oid,'EXECUTE') AND NOT has_function_privilege('pg_signal_backend',oid,'EXECUTE')`)).To(Equal("1"))
		Expect(apply(ctx, hcl)).To(Succeed())
		Expect(scalarOf(ctx, db, oid)).To(Equal(rebuilt))
		Expect(scalarOf(ctx, db, "SELECT greet()")).To(Equal("Ada"))
		Expect(preview(ctx, hcl).Artifact.Units).To(BeEmpty())
	})
	It("creates functions and views in a selected schema the bundle declares itself", func(ctx SpecContext) {
		hcl := strings.NewReplacer(`schema "public"`, `schema "tenant"`, "schema.public", "schema.tenant", "public.", "tenant.").Replace(people + fn + view)
		opts := []Option{WithDir("db"), WithSchema("tenant")}
		for range 2 {
			Expect(Apply(ctx, dsn, hclBundle(hcl, nil), opts...)).To(Succeed())
		}
		mustExecAll(ctx, db, "INSERT INTO tenant.person VALUES (1, 'Ada')")
		Expect(scalarOf(ctx, db, "SELECT label FROM tenant.names")).To(Equal("Ada"))
		Expect(scalarOf(ctx, db, "SELECT (to_regclass('public.person') IS NULL)::text")).To(Equal("true"))
		Expect(Apply(ctx, dsn, hclBundle(people+fn+view, nil), opts...)).To(MatchError(ContainSubstring(`declare schema "tenant"`)))
	})
	It("refuses the target as a shadow even with a different connection string", func(ctx SpecContext) {
		_, err := PreviewBundle(ctx, db, "postgres", hclBundle(people+fn+view, nil), WithDir("db"), WithShadowDatabaseURL(dsn+"&application_name=shadow"))
		Expect(err).To(MatchError(ContainSubstring("distinct from target")))
	})
	It("refuses a different shadow major version before creating objects", func(ctx SpecContext) {
		url := os.Getenv("SQLGLOT_TEST_POSTGRES_OTHER_MAJOR_URL")
		if url == "" {
			Skip("requires a second PostgreSQL major version")
		}
		_, err := PreviewBundle(ctx, db, "postgres", hclBundle(people+fn+view, nil), WithDir("db"), WithShadowDatabaseURL(url))
		Expect(err).To(MatchError(And(ContainSubstring("shadow database is PostgreSQL"), ContainSubstring("but the target is PostgreSQL"))))
	})
	It("names the required extension when the shadow cannot install it", func(ctx SpecContext) {
		url, shadow := newPostgresDatabase(ctx)
		mustExecAll(ctx, db, "CREATE EXTENSION hstore")
		mustExecAll(ctx, shadow, `CREATE FUNCTION unavailable() RETURNS event_trigger LANGUAGE plpgsql AS $$BEGIN RAISE EXCEPTION 'unavailable'; END$$`, `CREATE EVENT TRIGGER unavailable ON ddl_command_start WHEN TAG IN ('CREATE EXTENSION') EXECUTE FUNCTION unavailable()`)
		hcl := people + `view "attributes" {
 schema = schema.public
 body = "SELECT hstore('name','Ada') AS labels"
}`
		plan := func() error {
			_, err := PreviewBundle(ctx, db, "postgres", hclBundle(hcl, nil), WithDir("db"), WithShadowDatabaseURL(url))
			return err
		}
		Expect(plan()).To(MatchError(And(ContainSubstring("hstore"), ContainSubstring("--shadow-database-url"))))
		mustExecAll(ctx, shadow, "DROP EVENT TRIGGER unavailable")
		Expect(plan()).To(Succeed())
		Expect(scalarOf(ctx, shadow, `SELECT count(*) FROM pg_extension WHERE extname='hstore'`)).To(Equal("0"))
	})
	It("plans on a read-only target with transitive external dependencies and cleans up on success and error", func(ctx SpecContext) {
		shadowURL, shadow := newPostgresDatabase(ctx)
		db.SetMaxOpenConns(1)
		mustExecAll(ctx, db, "CREATE SCHEMA external",
			"CREATE TYPE external.state AS ENUM ('ready')", "CREATE DOMAIN external.label AS text",
			"CREATE TABLE external.items(name external.label, state external.state)", "INSERT INTO external.items VALUES ('Ada','ready')",
			"CREATE VIEW external.labels AS SELECT name FROM external.items WHERE state='ready'",
			"CREATE FUNCTION external.decorate(external.label) RETURNS text LANGUAGE SQL RETURN upper($1)",
			"SET ROLE pg_read_all_data", "SET default_transaction_read_only=on")
		hcl := people + fn + view + `view "summary" {
 schema = schema.public
 body = "SELECT external.decorate(name) AS decorated FROM external.labels"
}`
		for _, source := range []string{hcl, strings.Replace(hcl, "decorate(name)", "decorate(missing)", 1)} {
			_, err := PreviewBundle(ctx, db, "postgres", hclBundle(source, nil), WithDir("db"), WithShadowDatabaseURL(shadowURL))
			if source == hcl {
				Expect(err).NotTo(HaveOccurred())
			} else {
				Expect(err).To(MatchError(ContainSubstring("missing")))
			}
			Expect(scalarOf(ctx, shadow, `SELECT (to_regnamespace('external') IS NULL AND to_regclass('person') IS NULL AND to_regprocedure('person_name(integer)') IS NULL)::text`)).To(Equal("true"))
		}
		Expect(scalarOf(ctx, db, `SELECT (to_regclass('person') IS NULL AND to_regprocedure('person_name(integer)') IS NULL)::text`)).To(Equal("true"))
		mustExecAll(ctx, db, "RESET default_transaction_read_only", "RESET ROLE")
		Expect(Apply(ctx, dsn, hclBundle(hcl, nil), WithDir("db"), WithShadowDatabaseURL(shadowURL))).To(Succeed())
		Expect(scalarOf(ctx, db, "SELECT decorated FROM summary")).To(Equal("ADA"))
	})
	It("validates calls using a newly added default and rejects incompatible rebuilt results at preview", func(ctx SpecContext) {
		Expect(apply(ctx, people+strings.Replace(defaults, `default = "Ada"`, "", 1))).To(Succeed())
		hcl := people + defaults + `view "welcome" {
 schema = schema.public
 body = "SELECT upper(greet()) AS label"
}`
		Expect(preview(ctx, hcl).Warnings).To(BeEmpty())
		Expect(apply(ctx, hcl)).To(Succeed())
		bad := strings.NewReplacer("return = text", "return = integer", "SELECT who", "SELECT 1").Replace(hcl)
		_, err := PreviewBundle(ctx, db, "postgres", hclBundle(bad, nil), WithDir("db"))
		Expect(err).To(MatchError(ContainSubstring("upper(integer)")))
	})
	It("cleans up shadow objects without executing defaults or bodies, even on a view error", func(ctx SpecContext) {
		db.SetMaxOpenConns(1)
		mustExecAll(ctx, db, "CREATE SEQUENCE probe")
		hcl := people + strings.NewReplacer(`"Ada"`, `sql("nextval('probe')::text")`, "SELECT who", "SELECT nextval('probe')::text").Replace(defaults) + `view "welcome" {
  schema = schema.public
  body = "SELECT public.greet() AS label"
}`
		const clean = `SELECT (NOT is_called AND to_regclass('person') IS NULL AND to_regclass('welcome') IS NULL AND NOT EXISTS (SELECT FROM pg_proc WHERE proname='greet' OR pronamespace=pg_my_temp_schema()))::text FROM probe`
		Expect(preview(ctx, hcl).Warnings).To(BeEmpty())
		Expect(scalarOf(ctx, db, clean)).To(Equal("true"))
		_, err := PreviewBundle(ctx, db, "postgres", hclBundle(strings.Replace(hcl, "AS label", "AS label, missing", 1), nil), WithDir("db"))
		Expect(err).To(MatchError(ContainSubstring("missing")))
		Expect(scalarOf(ctx, db, clean)).To(Equal("true"))
		Expect(apply(ctx, hcl)).To(Succeed())
		Expect(preview(ctx, hcl).Artifact.Units).To(BeEmpty())
		Expect(scalarOf(ctx, db, "SELECT is_called::text FROM probe")).To(Equal("false"))
	})
	It("cleans up the shadow when binding is cancelled", func(ctx SpecContext) {
		shadowURL, shadow := newPostgresDatabase(ctx)
		holder, err := shadow.BeginTx(ctx, nil)
		Expect(err).NotTo(HaveOccurred())
		defer holder.Rollback()
		_, err = holder.ExecContext(ctx, "CREATE TABLE person (id int)")
		Expect(err).NotTo(HaveOccurred())
		planning, cancel := context.WithCancel(ctx)
		defer cancel()
		done := make(chan error, 1)
		go func() {
			hcl := people + fn + view
			_, err := PreviewBundle(planning, db, "postgres", hclBundle(hcl, nil), WithDir("db"), WithShadowDatabaseURL(shadowURL))
			done <- err
		}()
		Eventually(func() string {
			return scalarOf(ctx, shadow, `SELECT EXISTS (SELECT FROM pg_stat_activity WHERE datname=current_database() AND wait_event_type='Lock')::text`)
		}).WithTimeout(3 * time.Second).Should(Equal("true"))
		cancel()
		Expect(<-done).To(HaveOccurred())
		Expect(holder.Rollback()).To(Succeed())
		Expect(scalarOf(ctx, shadow, `SELECT (to_regclass('person') IS NULL AND to_regprocedure('person_name(integer)') IS NULL)::text`)).To(Equal("true"))
		Expect(scalarOf(ctx, db, `SELECT (to_regprocedure('person_name(integer)') IS NULL)::text`)).To(Equal("true"))
		Expect(apply(ctx, people+fn+view)).To(Succeed())
	})
	It("plans against live and new overloads while a reader and writer stay open, then bounds the view lock wait", func(ctx SpecContext) {
		Expect(apply(ctx, people+fn+view)).To(Succeed())
		tx, err := db.BeginTx(ctx, nil)
		Expect(err).NotTo(HaveOccurred())
		defer tx.Rollback()
		_, err = tx.ExecContext(ctx, `INSERT INTO person VALUES (1,'Ada'); SELECT label, person_name(1) FROM names`)
		Expect(err).NotTo(HaveOccurred())
		hcl := people + fn + `function "person_name" {
  schema = schema.public
  lang = SQL
  arg { type = text }
  return = text
  body = "SELECT $1"
}
view "names" {
  schema = schema.public
  body = "SELECT public.person_name(1) AS label, person_name(name) AS other FROM public.person"
}`
		Expect(preview(ctx, hcl).Warnings).To(BeEmpty())
		Expect(scalarOf(ctx, db, `SELECT (to_regprocedure('person_name(text)') IS NULL)::text`)).To(Equal("true"))
		start := time.Now()
		Expect(apply(ctx, hcl)).To(MatchError(And(ContainSubstring("names"), ContainSubstring("schema lock timeout"))))
		Expect(time.Since(start)).To(BeNumerically("<", 5*time.Second))
		Expect(tx.Commit()).To(Succeed())
		Expect(apply(ctx, hcl)).To(Succeed())
		Expect(scalarOf(ctx, db, "SELECT label || other FROM names")).To(Equal("AdaAda"))
	})
	It("creates, adopts aliases, replaces the body in place and repairs live drift", func(ctx SpecContext) {
		Expect(apply(ctx, people+fn)).To(Succeed())
		mustExecAll(ctx, db, "INSERT INTO person VALUES(7,'Ada')")
		Expect(scalarOf(ctx, db, "SELECT person_name(7)")).To(Equal("Ada"))
		oid := scalarOf(ctx, db, "SELECT 'person_name(integer)'::regprocedure::oid")
		Expect(preview(ctx, people+strings.Replace(fn, "integer", "int4", 1)).Artifact.Units).To(BeEmpty())
		updated := people + strings.Replace(fn, "SELECT name", "SELECT upper(name)", 1)
		Expect(apply(ctx, updated)).To(Succeed())
		Expect(scalarOf(ctx, db, "SELECT person_name(7)")).To(Equal("ADA"))
		Expect(scalarOf(ctx, db, "SELECT 'person_name(integer)'::regprocedure::oid")).To(Equal(oid))
		mustExecAll(ctx, db, `CREATE OR REPLACE FUNCTION person_name(person_id int) RETURNS text LANGUAGE SQL AS $$SELECT 'changed'$$`)
		Expect(apply(ctx, updated)).To(Succeed())
		Expect(scalarOf(ctx, db, "SELECT person_name(7)")).To(Equal("ADA"))
	})
	It("removes omitted overloads and ignores argument and result modifiers", func(ctx SpecContext) {
		overload := `function "person_name" {
  schema = schema.public
  lang = SQL
  arg { type = varchar(3) }
  return = varchar(9)
  body = "SELECT $1"
}
`
		Expect(apply(ctx, people+fn)).To(Succeed())
		Expect(preview(ctx, people+fn+overload+view).Warnings).To(BeEmpty())
		_, err := PreviewBundle(ctx, db, "postgres", hclBundle(people+overload+view, nil), WithDir("db"))
		Expect(err).To(MatchError(And(ContainSubstring("person_name"), ContainSubstring("names"))))
		Expect(apply(ctx, people+fn+overload)).To(Succeed())
		Expect(preview(ctx, people+overload+fn).Artifact.Units).To(BeEmpty())
		Expect(apply(ctx, people+fn)).To(Succeed())
		Expect(scalarOf(ctx, db, `SELECT to_regprocedure('person_name(varchar)') IS NULL AND to_regprocedure('person_name(integer)') IS NOT NULL`)).To(Equal("true"))
		Expect(apply(ctx, people)).To(Succeed())
		Expect(scalarOf(ctx, db, `SELECT to_regprocedure('person_name(integer)') IS NOT NULL`)).To(Equal("true"))
	})
	DescribeTable("orders new views, calls and SQL readers", func(ctx SpecContext, reverse bool) {
		hcl := people + fn + view
		if reverse {
			hcl = people + view + fn
		}
		hcl += `view "report" {
  schema = schema.public
  body = "SELECT label FROM names"
}
function "first_label" {
  schema = schema.public
  lang = SQL
  return = text
  body = "SELECT label FROM report LIMIT 1"
}`
		Expect(preview(ctx, hcl).Warnings).To(BeEmpty())
		Expect(apply(ctx, hcl)).To(Succeed())
		mustExecAll(ctx, db, "INSERT INTO person VALUES(7,'Ada')")
		Expect(scalarOf(ctx, db, "SELECT first_label()")).To(Equal("Ada"))
		Expect(preview(ctx, hcl).Artifact.Units).To(BeEmpty())
		Expect(preview(ctx, strings.Replace(hcl, "SELECT name", "SELECT upper(name)", 1)).Warnings).To(BeEmpty())
	}, Entry("function first", false), Entry("view first", true))
	It("restores grants, owner and calling views on return and parameter changes", func(ctx SpecContext) {
		Expect(apply(ctx, people+view+fn)).To(Succeed())
		mustExecAll(ctx, db, "INSERT INTO person VALUES(7,'Ada')", "REVOKE EXECUTE ON FUNCTION person_name(integer) FROM PUBLIC", "GRANT EXECUTE ON FUNCTION person_name(integer) TO pg_monitor", "ALTER FUNCTION person_name(integer) OWNER TO pg_database_owner")
		hcl := people + view + strings.NewReplacer("return = text", "return = integer", "SELECT name", "SELECT length(name)").Replace(fn)
		for _, desired := range []string{hcl, strings.ReplaceAll(hcl, "person_id", "pid")} {
			Expect(preview(ctx, desired).Warnings).To(BeEmpty())
			Expect(apply(ctx, desired)).To(Succeed())
			Expect(scalarOf(ctx, db, "SELECT label FROM names")).To(Equal("3"))
			Expect(scalarOf(ctx, db, `SELECT pg_get_userbyid(proowner) FROM pg_proc WHERE oid='person_name(integer)'::regprocedure AND has_function_privilege('pg_monitor',oid,'EXECUTE') AND NOT has_function_privilege('pg_signal_backend',oid,'EXECUTE')`)).To(Equal("pg_database_owner"))
			Expect(preview(ctx, desired).Artifact.Units).To(BeEmpty())
		}
	})
	It("orders new enum and row types before their signatures", func(ctx SpecContext) {
		hcl := jobsHCL(`"ready", "done"`, "") + `function "job_state" {
  schema = schema.public
  lang = SQL
  arg { type = sql("public.jobs") }
  return = enum.state
  body = "SELECT ($1).state"
}`
		Expect(apply(ctx, hcl)).To(Succeed())
		Expect(scalarOf(ctx, db, "SELECT job_state(ROW(1,'ready')::jobs)")).To(Equal("ready"))
		Expect(preview(ctx, hcl).Artifact.Units).To(BeEmpty())
	})
	DescribeTable("rolls the entire schema back", func(ctx SpecContext, hcl, why string) {
		Expect(apply(ctx, hcl)).To(MatchError(ContainSubstring(why)))
		Expect(scalarOf(ctx, db, `SELECT (to_regclass('person') IS NULL AND to_regprocedure('person_name(integer)') IS NULL AND to_regclass('names') IS NULL)::text`)).To(Equal("true"))
	}, Entry("invalid function", people+strings.Replace(fn, "SELECT name", "SELECT nonexistent", 1), "nonexistent"), Entry("invalid view", people+fn+strings.Replace(view, "(id)", "(missing)", 1), "missing"))
	It("checks dependent views against a new function before applying", func(ctx SpecContext) {
		mustExecAll(ctx, db, "CREATE VIEW names AS SELECT 1 AS label", "CREATE VIEW external_reader AS SELECT * FROM names")
		Expect(preview(ctx, people+fn+view, WithExclude("external_*")).Warnings).To(BeEmpty())
		Expect(apply(ctx, people+fn+view, WithExclude("external_*"))).To(Succeed())
		mustExecAll(ctx, db, "INSERT INTO person VALUES (1, 'Ada')")
		Expect(scalarOf(ctx, db, "SELECT label FROM external_reader")).To(Equal("Ada"))
	})
	It("checks unrelated views in preview", func(ctx SpecContext) {
		bad := `view "unrelated" {
 schema = schema.public
 depends_on = [function.person_name]
 body = "SELECT missing FROM person"
}`
		_, err := PreviewBundle(ctx, db, "postgres", hclBundle(people+fn+view+bad, nil), WithDir("db"))
		Expect(err).To(MatchError(And(ContainSubstring("unrelated"), ContainSubstring("missing"))))
	})
	It("orders nested SQL calls and explicit PL/pgSQL dependencies and rejects cycles", func(ctx SpecContext) {
		caller := `function "a_label" {
 schema = schema.public
 lang = SQL
 return = text
 body = "SELECT person_name(7)"
}
function "b_label" {
 schema = schema.public
 lang = PLpgSQL
 depends_on = [function.a_label]
 return_table {
   column "label" { type = text }
   column "n" { type = integer }
 }
 config_params { search_path = "public, pg_temp" }
 security = DEFINER
 strict = true
 parallel = RESTRICTED
 comment = "label"
 body = "BEGIN RETURN QUERY SELECT a_label(), 42; END;"
}
`
		cycle := strings.Replace(fn, "SELECT name FROM public.person WHERE id = person_id", "SELECT a_label()", 1)
		Expect(apply(ctx, people+caller+cycle)).To(MatchError(ContainSubstring("cycle")))
		Expect(apply(ctx, people+caller+fn)).To(Succeed())
		mustExecAll(ctx, db, "INSERT INTO person VALUES(7,'Ada')")
		Expect(scalarOf(ctx, db, "SELECT label FROM b_label() WHERE n=42")).To(Equal("Ada"))
		Expect(preview(ctx, people+caller+fn).Artifact.Units).To(BeEmpty())
	})
})
