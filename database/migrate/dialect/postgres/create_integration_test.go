//go:build integration

package postgres_test

import (
	"strings"

	"github.com/flanksource/sqlglot-go/database/migrate/dialect/postgres"
	"github.com/flanksource/sqlglot-go/migrate/engine"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("offline PostgreSQL DDL", func() {
	It("preserves DateStyle and applies it inside the function", func(ctx SpecContext) {
		db := openDB(ctx)
		s := desiredOf(publicSchema + sqlFunc("date_style", `return = text
  config_params { DateStyle = "SQL, DMY" }
  body = "SELECT current_setting('DateStyle')"`))
		stmts, err := postgres.CreateStatements(s.Definitions[0])
		Expect(err).NotTo(HaveOccurred())
		Expect(stmts[0]).To(ContainSubstring(`SET DateStyle TO 'SQL, DMY'`))
		mustExec(db, stmts...)
		var style string
		Expect(db.QueryRowContext(ctx, `SELECT public.date_style()`).Scan(&style)).To(Succeed())
		Expect(style).To(Equal("SQL, DMY"))
	})

	It("uses the declared enum schema and preserves quoted type names", func(ctx SpecContext) {
		db := openDB(ctx)
		mustExec(db, `CREATE SCHEMA app`, `CREATE TYPE app.status AS ENUM ('ready', 'done')`, `CREATE DOMAIN app."OrderCode" AS text`)
		stmts, err := postgres.CreateStatements(desiredOf(customTypes).Definitions[1])
		Expect(err).NotTo(HaveOccurred())
		mustExec(db, stmts...)
		var ok bool
		Expect(db.QueryRowContext(ctx, `SELECT state = 'ready' AND code = 'ABC'
            AND pg_typeof(state) = 'app.status'::regtype AND pg_typeof(code) = 'app."OrderCode"'::regtype
            FROM app.echo('ready', 'ABC')`).Scan(&ok)).To(Succeed())
		Expect(ok).To(BeTrue())
	})

	It("plans a view using a default argument and supports table-only selection", func(ctx SpecContext) {
		db := openDB(ctx)
		desired := desiredOf(publicSchema + sqlFunc("answer", `return = integer
  arg {
    type = integer
    default = 42
  }
  body = "SELECT 42"`) + `
table "items" {
  schema = schema.public
  column "id" { type = integer }
}
view "answers" {
  schema = schema.public
  body = "SELECT public.answer() AS value"
}`)
		for _, req := range []engine.PlanLiveRequest{
			{Dialect: postgres.Name, Desired: desired, Scope: scope(engine.ScopeDeclared)},
			{Dialect: postgres.Name, Desired: desired, Scope: scope(engine.ScopeDeclared, "items"), TableOnly: true},
		} {
			plan, err := engine.PlanLive(ctx, db, req)
			Expect(err).NotTo(HaveOccurred())
			if req.TableOnly {
				Expect(plan.Changes).To(HaveLen(1))
			} else {
				Expect(plan.Changes).To(HaveLen(3))
			}
		}
	})

	It("comments on a function using the declared varchar(3) argument", func(ctx SpecContext) {
		db := openDB(ctx)
		stmts, err := postgres.CreateStatements(desiredOf(declarations).Definitions[0])
		Expect(err).NotTo(HaveOccurred())
		Expect(stmts[1]).To(ContainSubstring(`"label"(varchar(3))`))
		mustExec(db, stmts...)
		var comment string
		Expect(db.QueryRowContext(ctx, `SELECT obj_description('public.label(varchar)'::regprocedure, 'pg_proc')`).Scan(&comment)).To(Succeed())
		Expect(comment).To(Equal("owner's label"))
	})

	It("installs overloads, settings, bodies, comments and view columns", func(ctx SpecContext) {
		s := desiredOf(declarations)
		db := openDB(ctx)
		for _, d := range s.Definitions {
			stmts, err := postgres.CreateStatements(d)
			Expect(err).NotTo(HaveOccurred())
			mustExec(db, stmts...)
		}
		for _, query := range []string{
			`SELECT prorettype = 'varchar'::regtype AND proisstrict AND NOT prosecdef
                AND provolatile = 'i' AND proparallel = 's' AND pronargdefaults = 1
                AND prosrc = ' SELECT $1; '
             FROM pg_proc WHERE oid = 'public.label(varchar)'::regprocedure`,
			`SELECT proretset AND prosecdef AND NOT proisstrict AND prorettype = 'record'::regtype
                AND proargmodes = '{i,t,t}' AND proargnames = '{"",id,title}'
                AND proconfig @> ARRAY['search_path=pg_catalog, pg_temp','work_mem=8MB']
             FROM pg_proc WHERE oid = 'public.label(integer)'::regprocedure`,
			`SELECT proretset AND prorettype = 'integer'::regtype FROM pg_proc WHERE oid = 'public.numbers(integer)'::regprocedure`,
			`SELECT proargmodes = '{b,v,o}' AND provariadic = 'integer'::regtype AND obj_description(oid, 'pg_proc') = 'flags'
             FROM pg_proc WHERE oid = 'public.flags(boolean,integer[])'::regprocedure`,
			`SELECT c.relkind = 'v' AND c.reloptions @> ARRAY['security_barrier=true']
                AND obj_description(c.oid, 'pg_class') = 'owner''s view' AND a.attname = 'title' AND a.atttypid = 'text'::regtype
             FROM pg_class c JOIN pg_attribute a ON a.attrelid = c.oid WHERE c.oid = 'public.labels'::regclass AND a.attnum = 1`,
			`SELECT public.label() = 'a''b' AND (SELECT title FROM public.label(3)) = 'a$func0$b'
                AND (SELECT sum(n) FROM public.numbers() n) = 3 AND (SELECT title FROM public.labels) = 'hello'`,
		} {
			var ok bool
			Expect(db.QueryRowContext(ctx, query).Scan(&ok)).To(Succeed(), query)
			Expect(ok).To(BeTrue(), query)
		}
		var body string
		Expect(db.QueryRowContext(ctx, `SELECT prosrc FROM pg_proc WHERE oid = 'public.label(integer)'::regprocedure`).Scan(&body)).To(Succeed())
		Expect(body).To(Equal(s.Definitions[1].SQL))
	})

	It("executes generated scripts across schemas, overloads, table functions, polymorphic inputs and trailing comments", func(ctx SpecContext) {
		db := openDB(ctx)
		mustExec(db, `CREATE SCHEMA app`, `CREATE TABLE app.items AS SELECT 42 AS id`,
			`CREATE TABLE public.items AS SELECT 7 AS id, ARRAY['red','blue'] AS tags`,
			`CREATE TYPE public.status AS ENUM ('ready')`)
		custom := publicSchema +
			sqlFunc("current_status", "return = sql(\"public.status\")\n  body = \"SELECT 'ready'::public.status\"") + `
view "annotated" {
  schema = schema.public
  body = "SELECT 1 AS id -- note"
  comment = "kept"
}`
		var script strings.Builder
		for _, source := range []string{appView, unnestView, extraPublic, lateralView + rowsView, custom} {
			for _, d := range desiredOf(source).Definitions {
				stmts, err := postgres.CreateStatements(d)
				Expect(err).NotTo(HaveOccurred())
				for _, stmt := range stmts {
					script.WriteString(stmt + "\n;\n")
				}
			}
		}
		mustExec(db, script.String())
		var ok bool
		Expect(db.QueryRowContext(ctx, `SELECT (SELECT id FROM app.v) = 42
            AND ARRAY(SELECT tag FROM public.tags ORDER BY tag) = ARRAY['blue','red']
            AND (SELECT a FROM public.expanded) = 7 AND (SELECT a FROM public.result) = 42
            AND public.first_value_of(3, 4) = 3 AND public.first_compatible(5, 6::bigint) = 5
            AND public.current_status() = 'ready' AND public.payload() = '{"a":1}'::jsonb
            AND public.template() = '${name} %{if} é'
            AND obj_description('public.annotated'::regclass, 'pg_class') = 'kept'
            AND obj_description('public.code(character)'::regprocedure, 'pg_proc') = 'SQL character'
            AND obj_description('public.code(pg_catalog.char)'::regprocedure, 'pg_proc') = 'catalog character'
            AND (SELECT proconfig = ARRAY['temp_tablespaces=pg_default, pg_default'] FROM pg_proc WHERE oid = 'public.payload()'::regprocedure)
            AND proretset AND prorettype = 'pg_catalog.pg_class'::regtype
            AND EXISTS (SELECT FROM public.relations() WHERE oid = 'app.v'::regclass)
            FROM pg_proc WHERE oid = 'public.relations()'::regprocedure`).Scan(&ok)).To(Succeed())
		Expect(ok).To(BeTrue())
	})
})
