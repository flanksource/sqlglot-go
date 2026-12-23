//go:build integration

package postgres_test

import (
	"strings"

	"github.com/flanksource/sqlglot-go/database/migrate/dialect/postgres"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("offline PostgreSQL DDL", func() {
	It("uses the intended schema, expands unnest and preserves catalog rows and literal templates", func(ctx SpecContext) {
		db := openDB(ctx)
		mustExec(db, `CREATE SCHEMA app`, `CREATE TABLE app.items AS SELECT 42 AS id`,
			`CREATE TABLE public.items AS SELECT 7 AS id, ARRAY['red','blue'] AS tags`)
		for _, source := range []string{appView, unnestView, catalogFunction, escapedFunction} {
			for _, d := range desiredOf(source).Definitions {
				stmts, err := postgres.CreateStatements(d)
				Expect(err).NotTo(HaveOccurred())
				mustExec(db, stmts...)
			}
		}
		var ok bool
		Expect(db.QueryRowContext(ctx, `SELECT (SELECT id FROM app.v) = 42
            AND ARRAY(SELECT tag FROM public.tags ORDER BY tag) = ARRAY['blue','red']
            AND public.template() = '${name} %{if} é'
            AND proretset AND prorettype = 'pg_catalog.pg_class'::regtype
            AND EXISTS (SELECT FROM public.relations() WHERE oid = 'app.v'::regclass)
            FROM pg_proc WHERE oid = 'public.relations()'::regprocedure`).Scan(&ok)).To(Succeed())
		Expect(ok).To(BeTrue())
	})

	It("executes generated scripts with lateral calls, polymorphic inputs and trailing comments", func(ctx SpecContext) {
		db := openDB(ctx)
		mustExec(db, `CREATE TABLE public.items (id integer)`, `INSERT INTO public.items VALUES (42)`, `CREATE TYPE public.status AS ENUM ('ready')`)
		const custom = `schema "public" {}
function "current_status" {
  schema = schema.public
  lang = SQL
  return = sql("public.status")
  as = "SELECT 'ready'::public.status"
}
view "annotated" {
  schema = schema.public
  as = "SELECT 1 AS id -- note"
  comment = "kept"
}`
		var script strings.Builder
		for _, source := range []string{lateralView, polymorphic, compatible, jsonBody, custom} {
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
		Expect(db.QueryRowContext(ctx, `SELECT (SELECT a FROM public.expanded) = 42
            AND public.first_value_of(3, 4) = 3 AND public.first_compatible(5, 6::bigint) = 5
            AND public.current_status() = 'ready' AND public.payload() = '{"a":1}'::jsonb
            AND obj_description('public.annotated'::regclass, 'pg_class') = 'kept'
            AND proconfig = ARRAY['temp_tablespaces=pg_default, pg_default']
            FROM pg_proc WHERE oid = 'public.payload()'::regprocedure`).Scan(&ok)).To(Succeed())
		Expect(ok).To(BeTrue())
	})

	It("targets the right character overload and reads a table function through a view", func(ctx SpecContext) {
		db := openDB(ctx)
		for _, source := range []string{charOverloads, rowsFunction + rowsView} {
			for _, d := range desiredOf(source).Definitions {
				stmts, err := postgres.CreateStatements(d)
				Expect(err).NotTo(HaveOccurred())
				mustExec(db, stmts...)
			}
		}
		var ordinary, internal string
		var value int
		Expect(db.QueryRowContext(ctx, `SELECT obj_description('public.code(character)'::regprocedure, 'pg_proc'),
            obj_description('public.code(pg_catalog.char)'::regprocedure, 'pg_proc'), a FROM public.result`).Scan(&ordinary, &internal, &value)).To(Succeed())
		Expect(ordinary).To(Equal("SQL character"))
		Expect(internal).To(Equal("catalog character"))
		Expect(value).To(Equal(42))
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
                AND prosrc = ' SELECT $1; ' AND obj_description(oid, 'pg_proc') = 'owner''s label'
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
})
