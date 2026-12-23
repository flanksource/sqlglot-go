//go:build integration

package migrate

import (
	"database/sql"
	"strings"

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
	apply := func(ctx SpecContext, hcl string) error { return Apply(ctx, dsn, hclBundle(hcl, nil), WithDir("db")) }
	preview := func(ctx SpecContext, hcl string) Preview {
		p, err := PreviewBundle(ctx, db, "postgres", hclBundle(hcl, nil), WithDir("db"))
		Expect(err).NotTo(HaveOccurred())
		return p
	}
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
	It("leaves omitted overloads alone and ignores argument and result modifiers", func(ctx SpecContext) {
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
		Expect(preview(ctx, people+overload+view).Warnings).To(BeEmpty())
		Expect(apply(ctx, people+fn+overload)).To(Succeed())
		Expect(preview(ctx, people+overload+fn).Artifact.Units).To(BeEmpty())
		Expect(apply(ctx, people+fn)).To(Succeed())
		Expect(scalarOf(ctx, db, "SELECT person_name('hello'::varchar)")).To(Equal("hello"))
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
		warnings := preview(ctx, hcl).Warnings
		for _, name := range []string{"names", "report"} {
			Expect(warnings).To(ContainElement(And(ContainSubstring(name), ContainSubstring("person_name"), ContainSubstring("replaced or rebuilt"))))
		}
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
	}, Entry("invalid function", people+strings.Replace(fn, "SELECT name", "SELECT nonexistent", 1), "nonexistent"), Entry("invalid pending view", people+fn+strings.Replace(view, "(id)", "(missing)", 1), "deferred validation"))
	It("refuses unreviewed dependent drops", func(ctx SpecContext) {
		mustExecAll(ctx, db, "CREATE VIEW names AS SELECT 1 AS label", "CREATE VIEW external_reader AS SELECT * FROM names")
		Expect(preview(ctx, people+fn+view).Warnings).NotTo(BeEmpty())
		Expect(apply(ctx, people+fn+view)).To(MatchError(ContainSubstring("not approved in preview")))
		Expect(scalarOf(ctx, db, "SELECT label FROM external_reader WHERE to_regclass('person') IS NULL")).To(Equal("1"))
	})
	It("plans on a read-only connection and leaves unrelated view checks in preview", func(ctx SpecContext) {
		db.SetMaxOpenConns(1)
		mustExecAll(ctx, db, "SET default_transaction_read_only = on")
		Expect(preview(ctx, people+fn).Artifact.Changes).To(HaveLen(2))
		Expect(preview(ctx, people+fn+view).Warnings).To(HaveLen(1))
		mustExecAll(ctx, db, "RESET default_transaction_read_only")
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
