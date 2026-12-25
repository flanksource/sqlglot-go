//go:build integration

package workflow

import (
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("PostgreSQL function plan files", func() {
	DescribeTable("plans against the current database without running pre-scripts", func(ctx SpecContext, definitions string, source File) {
		db := newPostgres(ctx)
		_, err := Plan(ctx, db, Options{Dialect: "postgres", Schema: "public", Definitions: definitions, Source: Source{Kind: "bundle", Files: []File{
			{Path: "01.sql", Content: "-- phase: pre\nCREATE TABLE public.contacts (id int);"}, source,
		}}})
		Expect(err).To(MatchError(ContainSubstring(`relation "public.contacts" does not exist`)))
		Expect(scalarString(ctx, db, `SELECT (to_regclass('public.contacts') IS NULL)::text`)).To(Equal("true"))
	},
		Entry("SQL", "definitions", File{Path: "definitions/a.sql", Content: `CREATE VIEW public.ids AS SELECT id FROM public.contacts;`}),
		Entry("HCL", "", File{Path: "schema.hcl", Content: `schema "public" {}
view "ids" {
  schema = schema.public
  body = "SELECT id FROM public.contacts"
}`}),
	)

	It("refuses missing HCL with drops enabled even when empty definitions are allowed", func(ctx SpecContext) {
		db := newPostgres(ctx)
		execAll(ctx, db, `CREATE TABLE person (id integer)`)
		_, err := Plan(ctx, db, Options{Dialect: "postgres", Schema: "public", Definitions: "defs", AllowDrops: true, AllowEmptyDefinitions: true, Source: Source{Kind: "bundle", Files: []File{
			{Path: "defs/report.sql", Content: `CREATE VIEW public.report AS SELECT 42 AS n;`},
		}}})
		Expect(err).To(MatchError(ContainSubstring("no .hcl files")))
	})

	It("reviews and applies a SQL-only bundle without reopening the source", func(ctx SpecContext) {
		db := newPostgres(ctx)
		opts := Options{Dialect: "postgres", Schema: "public", Definitions: "definitions", Source: Source{Kind: "bundle", Files: []File{{
			Path: "definitions/report.sql", Content: `CREATE VIEW public.report AS SELECT public.answer(6) AS n;
CREATE FUNCTION public.answer(n integer) RETURNS integer LANGUAGE SQL BEGIN ATOMIC SELECT n * 7; END;
COMMENT ON FUNCTION public.answer(int) IS 'reviewed';
CREATE FUNCTION public.redirect() RETURNS trigger LANGUAGE plpgsql AS $$BEGIN RETURN NEW; END$$;`,
		}, {
			Path: "definitions/access.sql", Content: `REVOKE ALL ON FUNCTION public.answer(int) FROM PUBLIC;
COMMENT ON TRIGGER redirect ON public.report IS 'reviewed';
CREATE TRIGGER redirect INSTEAD OF INSERT ON public.report FOR EACH ROW EXECUTE FUNCTION public.redirect();`,
		}}}}
		p, err := Plan(ctx, db, opts)
		Expect(err).NotTo(HaveOccurred())
		reviewed, err := Review(p.Artifact, opts.Dialect, opts.Schema)
		Expect(err).NotTo(HaveOccurred())
		_, err = Apply(ctx, db, ApplyOptions{Dialect: opts.Dialect, Schema: opts.Schema, Artifact: reviewed.Artifact, Acks: reviewed.Acks})
		Expect(err).NotTo(HaveOccurred())
		Expect(scalarString(ctx, db, `SELECT n::text FROM public.report WHERE obj_description('public.answer(int)'::regprocedure,'pg_proc') = 'reviewed'`)).To(Equal("42"))
		Expect(scalarString(ctx, db, `SELECT obj_description(oid,'pg_trigger') FROM pg_trigger WHERE tgrelid='public.report'::regclass AND tgname='redirect'
AND NOT has_function_privilege('pg_monitor','public.answer(int)','EXECUTE')`)).To(Equal("reviewed"))
	})

	It("refuses a reviewed drop if the live view changed or gained a trigger", func(ctx SpecContext) {
		db := newPostgres(ctx)
		execAll(ctx, db, `CREATE VIEW public.report AS SELECT 1 AS n`)
		plan := func() PlanResult {
			p, err := Plan(ctx, db, Options{Dialect: "postgres", Schema: "public", Definitions: "defs", AllowEmptyDefinitions: true,
				Source: Source{Kind: "bundle", Files: []File{{Path: "defs/report.sql", Content: "-- removed"}}}})
			Expect(err).NotTo(HaveOccurred())
			return p
		}
		apply := func(p PlanResult) error {
			_, err := Apply(ctx, db, ApplyOptions{Dialect: "postgres", Schema: "public", Artifact: p.Artifact, Acks: p.Acks})
			return err
		}
		stale := plan()
		Expect(stale.SQL).To(ContainSubstring(`DROP VIEW "public"."report"`))
		execAll(ctx, db, `CREATE OR REPLACE VIEW public.report AS SELECT 2 AS n`)
		Expect(apply(stale)).To(MatchError(ContainSubstring("changed since preview")))
		Expect(scalarString(ctx, db, `SELECT n::text FROM report`)).To(Equal("2"))
		last := plan()
		execAll(ctx, db, `CREATE FUNCTION redirect() RETURNS trigger LANGUAGE plpgsql AS $$BEGIN RETURN NEW; END$$`,
			`CREATE TRIGGER external_write INSTEAD OF INSERT ON report FOR EACH ROW EXECUTE FUNCTION redirect()`)
		Expect(apply(last)).To(MatchError(And(ContainSubstring("report"), ContainSubstring("external_write"))))
		Expect(apply(plan())).To(Succeed())
		Expect(scalarString(ctx, db, `SELECT (to_regclass('report') IS NULL)::text`)).To(Equal("true"))
		Expect(plan().Changes).To(BeEmpty())
	})

	It("checks the reviewed overload and refuses new dependents before committing", func(ctx SpecContext) {
		db := newPostgres(ctx)
		const hcl = `schema "public" {}
view "answer" {
 schema = schema.public
 body = "SELECT public.get_answer() AS n"
}
function "get_answer" {
 schema = schema.public
 lang = SQL
 return = text
 body = "SELECT 'yes'::text"
}`
		plan := func(source string) PlanResult {
			p, err := Plan(ctx, db, Options{Dialect: "postgres", Schema: "public", Source: Source{Kind: "hcl", Content: source}})
			Expect(err).NotTo(HaveOccurred())
			return p
		}
		apply := func(p PlanResult) error {
			_, err := Apply(ctx, db, ApplyOptions{Dialect: "postgres", Schema: "public", Artifact: p.Artifact, Acks: p.Acks})
			return err
		}
		execAll(ctx, db, "CREATE VIEW answer AS SELECT 42 AS n")
		p := plan(hcl)
		Expect(p.Warnings).To(BeEmpty())
		execAll(ctx, db, "CREATE VIEW late_reader AS SELECT n FROM answer")
		Expect(apply(p)).To(MatchError(ContainSubstring("cannot drop view answer because other objects depend on it")))
		Expect(scalarString(ctx, db, `SELECT n::text FROM late_reader WHERE to_regprocedure('get_answer()') IS NULL`)).To(Equal("42"))
		execAll(ctx, db, "DROP VIEW late_reader")
		Expect(apply(p)).To(Succeed())
		Expect(apply(p)).To(Succeed())
		Expect(scalarString(ctx, db, "SELECT n FROM answer")).To(Equal("yes"))
		edit := plan(strings.Replace(hcl, "'yes'", "'no'", 1))
		Expect(edit.Warnings).To(BeEmpty())
		execAll(ctx, db, "CREATE OR REPLACE FUNCTION get_answer() RETURNS text LANGUAGE SQL AS $$SELECT 'manual'::text$$")
		Expect(apply(edit)).To(MatchError(ContainSubstring("changed since preview")))
	})
})
