//go:build integration

package workflow

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing/fstest"
	"time"

	"github.com/lib/pq"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// newPostgres creates a throwaway database on the server named by
// SQLGLOT_TEST_POSTGRES_URL.
func newPostgres(ctx context.Context) *sql.DB {
	adminURL := os.Getenv("SQLGLOT_TEST_POSTGRES_URL")
	if adminURL == "" {
		Skip("set SQLGLOT_TEST_POSTGRES_URL to a disposable PostgreSQL server")
	}
	admin, err := sql.Open("postgres", adminURL)
	Expect(err).NotTo(HaveOccurred())
	DeferCleanup(admin.Close)
	name := fmt.Sprintf("sqlglot_workflow_%d", time.Now().UnixNano())
	execAll(ctx, admin, "CREATE DATABASE "+name)
	DeferCleanup(func(ctx context.Context) { execAll(ctx, admin, "DROP DATABASE "+name+" WITH (FORCE)") })
	u, err := url.Parse(adminURL)
	Expect(err).NotTo(HaveOccurred())
	u.Path = "/" + name
	db, err := sql.Open("postgres", u.String())
	Expect(err).NotTo(HaveOccurred())
	DeferCleanup(db.Close)
	return db
}

var _ = Describe("a PostgreSQL bundle with roles and permissions", func() {
	It("plans the security after the schema and applies the plan file, its security included", func(ctx SpecContext) {
		db := newPostgres(ctx)
		reader := fmt.Sprintf("acme_reader_%d", time.Now().UnixNano())
		DeferCleanup(func(ctx context.Context) {
			execAll(ctx, db, "DROP OWNED BY "+pq.QuoteIdentifier(reader), "DROP ROLE IF EXISTS "+pq.QuoteIdentifier(reader))
		})
		bundle := fstest.MapFS{"schema.hcl": &fstest.MapFile{Data: []byte(fmt.Sprintf(`
schema "public" {}
table "items" {
  schema = schema.public
  column "id" { type = integer }
}
role "%[1]s" {}
permission {
  for        = table["*"]
  to         = role.%[1]s
  privileges = [SELECT]
}
`, reader))}}
		plan, err := Plan(ctx, db, Options{Dialect: "postgres", Schema: "public", Bundle: bundle})
		Expect(err).NotTo(HaveOccurred())
		Expect(plan.Applicable).To(BeTrue())
		Expect(plan.Security).NotTo(BeNil())
		last := plan.Steps[len(plan.Steps)-2:]
		Expect(last).To(Equal([]Step{
			{ID: "security/1", SQL: fmt.Sprintf(`CREATE ROLE %q`, reader), Unit: securityUnit, Phase: securityUnit},
			{ID: "security/2", SQL: fmt.Sprintf(`GRANT SELECT ON TABLE "public"."items" TO %q`, reader), Unit: securityUnit, Phase: securityUnit},
		}), "the grant on the table the schema step creates comes last")
		Expect(plan.SQL).To(ContainSubstring("GRANT SELECT"))

		By("refusing a plan file whose security statement was edited")
		edited := json.RawMessage(strings.Replace(string(plan.Artifact), "GRANT SELECT", "GRANT DELETE", 1))
		_, err = Apply(ctx, db, ApplyOptions{Dialect: "postgres", Schema: "public", Artifact: edited, Acks: plan.Acks, LockTimeout: 5 * time.Second})
		Expect(err).To(MatchError(ContainSubstring("hash mismatch")))

		request := ApplyOptions{Dialect: "postgres", Schema: "public", Artifact: plan.Artifact, Acks: plan.Acks, LockTimeout: 5 * time.Second}
		_, err = Apply(ctx, db, request)
		Expect(err).NotTo(HaveOccurred())
		Expect(scalarString(ctx, db, fmt.Sprintf(`SELECT has_table_privilege(%s, 'public.items', 'SELECT')::text`, pq.QuoteLiteral(reader)))).To(Equal("true"))

		By("applying the same plan file again, which changes nothing")
		_, err = Apply(ctx, db, request)
		Expect(err).NotTo(HaveOccurred())

		By("refusing the old plan file once the live grants drifted from it")
		execAll(ctx, db, "REVOKE SELECT ON items FROM "+pq.QuoteIdentifier(reader), "GRANT INSERT ON items TO "+pq.QuoteIdentifier(reader))
		_, err = Apply(ctx, db, request)
		Expect(err).To(MatchError(ContainSubstring("changed since the plan was made")))

		replanned, err := Plan(ctx, db, Options{Dialect: "postgres", Schema: "public", Bundle: bundle})
		Expect(err).NotTo(HaveOccurred())
		Expect(replanned.Steps).To(Equal([]Step{
			{ID: "security/1", SQL: fmt.Sprintf(`GRANT SELECT ON TABLE "public"."items" TO %q`, reader), Unit: securityUnit, Phase: securityUnit},
			{ID: "security/2", SQL: fmt.Sprintf(`REVOKE INSERT ON TABLE "public"."items" FROM %q`, reader), Destructive: true, Unit: securityUnit, Phase: securityUnit},
		}))
	})
})
