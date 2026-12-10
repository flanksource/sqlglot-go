//go:build integration

// Tests that an apply adds a foreign key only after the unique key it references, when the same
// apply adds both: the key on an existing table, the foreign key with a new column of another.
package migrate

import (
	"database/sql"
	"fmt"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// acmeReposHCL gives existing acme_connections a unique key over (org_id, id), declared by key,
// and acme_repos a connection_id whose foreign key refers to that key.
const acmeReposHCL = `schema "public" {}
table "acme_connections" {
  schema = schema.public
  column "id" { type = uuid }
  column "org_id" { type = uuid }
  primary_key { columns = [column.id] }
  %s
}
table "acme_repos" {
  schema = schema.public
  column "id" { type = uuid }
  column "org_id" { type = uuid }
  column "connection_id" {
    type = uuid
    null = true
  }
  primary_key { columns = [column.id] }
  foreign_key "acme_repos_org_connection_fkey" {
    columns = [column.org_id, column.connection_id]
    ref_columns = [table.acme_connections.column.org_id, table.acme_connections.column.id]
  }
}
`

var _ = Describe("PostgreSQL apply of a foreign key to a unique key the same apply adds", Label("integration"), func() {
	var (
		dsn string
		db  *sql.DB
	)
	BeforeEach(func(ctx SpecContext) {
		dsn, db = newPostgresDatabase(ctx)
		mustExecAll(ctx, db,
			"CREATE TABLE acme_connections (id uuid NOT NULL PRIMARY KEY, org_id uuid NOT NULL)",
			"CREATE TABLE acme_repos (id uuid NOT NULL PRIMARY KEY, org_id uuid NOT NULL)",
		)
	})

	DescribeTable("creates the key, then the column and its foreign key",
		func(ctx SpecContext, key string) {
			bundle := hclBundle(fmt.Sprintf(acmeReposHCL, key), nil)
			Expect(Apply(ctx, dsn, bundle, WithDir("db"), WithName("acme/planner"))).To(Succeed())

			Expect(scalarOf(ctx, db, "SELECT count(*) FROM pg_constraint WHERE conname = 'acme_repos_org_connection_fkey'")).To(Equal("1"))
			again, err := PreviewBundle(ctx, db, "postgres", bundle, WithDir("db"), WithName("acme/planner"))
			Expect(err).NotTo(HaveOccurred())
			Expect(again.Artifact.Units).To(BeEmpty())
		},
		Entry("a unique index", `index "acme_connections_org_id_id_key" {
    unique = true
    columns = [column.org_id, column.id]
  }`),
		Entry("a unique constraint", `unique "acme_connections_org_id_id_key" { columns = [column.org_id, column.id] }`),
	)
})
