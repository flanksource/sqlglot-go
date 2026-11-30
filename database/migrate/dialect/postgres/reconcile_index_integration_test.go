//go:build integration

package postgres_test

import (
	"database/sql"

	"github.com/flanksource/sqlglot-go/database/migrate/dialect/postgres"
	"github.com/flanksource/sqlglot-go/migrate"
	"github.com/flanksource/sqlglot-go/migrate/engine"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// kindIndexHCL declares one expression index. PostgreSQL stores
// (body ->> 'kind') as (body ->> 'kind'::text): the literal gains the cast the
// operator resolved it to, so the declared spelling never reads back verbatim.
func kindIndexHCL(expression string) string {
	return `schema "public" {}
table "docs" {
  schema = schema.public
  column "id" { type = integer }
  column "body" { type = jsonb }
  index "docs_kind_idx" {
    on {
      expr = "` + expression + `"
    }
  }
}`
}

var _ = Describe("PostgreSQL reconciling index expressions", func() {
	var (
		db      *sql.DB
		current migrate.Schema
	)
	BeforeEach(func(ctx SpecContext) {
		db = openDB(ctx)
		mustExec(db,
			"CREATE TABLE docs (id integer NOT NULL, body jsonb NOT NULL)",
			"CREATE INDEX docs_kind_idx ON docs ((body ->> 'kind'))")
		insp, err := postgres.Dialect.Inspect(ctx, db, scope(engine.ScopeComplete))
		Expect(err).NotTo(HaveOccurred())
		current = insp.Schema
	})

	diffOf := func(desired migrate.Schema) []string {
		d, err := postgres.Dialect.Diff(current, desired)
		Expect(err).NotTo(HaveOccurred())
		return changeIDsOf(d)
	}
	modifyKindIndex := changeID("modify", "index", "docs", "docs_kind_idx")

	It("spells an equal but differently written expression like the live one", func(ctx SpecContext) {
		desired := desiredOf(kindIndexHCL("(body ->> 'kind')"))
		Expect(diffOf(desired)).To(Equal([]string{modifyKindIndex}), "offline, the spelling alone is a change")

		reconciled, err := postgres.Dialect.Reconcile(ctx, db, current, desired)
		Expect(err).NotTo(HaveOccurred())
		Expect(diffOf(reconciled)).To(BeEmpty())
		Expect(mustPlan(ctx, db, scope(engine.ScopeComplete), kindIndexHCL("(body ->> 'kind')")).Units).To(BeEmpty())
	})

	It("leaves a genuinely different expression as a change", func(ctx SpecContext) {
		desired := desiredOf(kindIndexHCL("(body ->> 'type')"))
		reconciled, err := postgres.Dialect.Reconcile(ctx, db, current, desired)
		Expect(err).NotTo(HaveOccurred())
		Expect(reconciled).To(Equal(desired))
		Expect(diffOf(reconciled)).To(Equal([]string{modifyKindIndex}))
	})

	It("is idempotent", func(ctx SpecContext) {
		once, err := postgres.Dialect.Reconcile(ctx, db, current, desiredOf(kindIndexHCL("(body ->> 'kind')")))
		Expect(err).NotTo(HaveOccurred())
		twice, err := postgres.Dialect.Reconcile(ctx, db, current, once)
		Expect(err).NotTo(HaveOccurred())
		Expect(twice).To(Equal(once))
	})

	// The failure this guards: the index is rebuilt from the declared spelling,
	// reads back with the cast again, and the unit's postcondition refuses it.
	It("plans nothing once the index it created is in place", func(ctx SpecContext) {
		mustExec(db, "DROP INDEX docs_kind_idx")
		created := mustPlan(ctx, db, scope(engine.ScopeComplete), kindIndexHCL("(body ->> 'kind')"))
		Expect(changeIDs(created)).To(Equal([]string{changeID("add", "index", "docs", "docs_kind_idx")}))
		mustApply(ctx, db, created)

		Expect(mustPlan(ctx, db, scope(engine.ScopeComplete), kindIndexHCL("(body ->> 'kind')")).Units).To(BeEmpty())
	})
})
