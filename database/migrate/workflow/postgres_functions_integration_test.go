//go:build integration

package workflow

import (
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("PostgreSQL function plan files", func() {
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
		Expect(p.Warnings).To(ConsistOf(And(ContainSubstring(`"answer"`), ContainSubstring(`"get_answer"()`), ContainSubstring("replaced or rebuilt"))))
		execAll(ctx, db, "CREATE VIEW late_reader AS SELECT n FROM answer")
		Expect(apply(p)).To(MatchError(ContainSubstring("not approved in preview")))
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
