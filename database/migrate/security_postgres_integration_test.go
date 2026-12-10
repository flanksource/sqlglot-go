//go:build integration

package migrate

import (
	"context"
	"database/sql"
	"fmt"
	"testing/fstest"
	"time"

	"github.com/lib/pq"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// securityBundleHCL declares a complete reader role that reads every table,
// now and later, and a partial writer role that may insert orders.
const securityBundleHCL = `
schema "public" {}
table "items" {
  schema = schema.public
  column "id" { type = integer }
}
table "orders" {
  schema = schema.public
  column "id" { type = integer }
}
role "%[1]s" { comment = "Reads everything" }
role "%[2]s" { partial = true }
permission {
  for        = schema.public
  to         = role.%[1]s
  privileges = [USAGE]
}
permission {
  for        = table["*"]
  to         = role.%[1]s
  privileges = [SELECT]
  default    = true
}
permission {
  for        = database
  to         = role.%[1]s
  privileges = [CONNECT]
}
permission {
  for        = table.orders
  to         = role.%[2]s
  privileges = [INSERT]
  partial    = true
}
`

// disposableRoles names roles unique to the spec and drops them, with every
// privilege they hold in db, when it ends.
func disposableRoles(db *sql.DB, prefixes ...string) []string {
	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	names := make([]string, len(prefixes))
	for i, prefix := range prefixes {
		names[i] = prefix + "_" + suffix
		name := pq.QuoteIdentifier(names[i])
		DeferCleanup(func(ctx context.Context) {
			mustExecAll(ctx, db, "DROP OWNED BY "+name, "DROP ROLE IF EXISTS "+name)
		})
	}
	return names
}

func tablePrivileges(ctx context.Context, db *sql.DB, role, table string) []string {
	rows, err := db.QueryContext(ctx, `SELECT privilege_type FROM information_schema.role_table_grants WHERE grantee = $1 AND table_schema = 'public' AND table_name = $2 ORDER BY 1`, role, table)
	Expect(err).NotTo(HaveOccurred())
	defer rows.Close() //nolint:errcheck
	out := []string{}
	for rows.Next() {
		var privilege string
		Expect(rows.Scan(&privilege)).To(Succeed())
		out = append(out, privilege)
	}
	Expect(rows.Err()).NotTo(HaveOccurred())
	return out
}

var _ = Describe("PostgreSQL roles and permissions", func() {
	It("reconciles complete and partial declarations, star targets and default privileges", func(ctx SpecContext) {
		dsn, db := newPostgresDatabase(ctx)
		roles := disposableRoles(db, "acme_reader", "acme_writer")
		reader, writer := roles[0], roles[1]
		bundle := fstest.MapFS{"db/schema.hcl": bundleFile(fmt.Sprintf(securityBundleHCL, reader, writer))}
		apply := func() error { return Apply(ctx, dsn, bundle, WithDir("db"), WithName("acme/security")) }

		By("planning the grants on the declared tables before they exist")
		preview, err := PreviewBundle(ctx, db, "postgres", bundle, WithDir("db"))
		Expect(err).NotTo(HaveOccurred())
		Expect(preview.Advisory).To(BeEmpty())
		Expect(preview.Security).NotTo(BeNil())
		Expect(preview.Security.Statements).To(ContainElements(
			HaveField("SQL", fmt.Sprintf(`GRANT SELECT ON TABLE "public"."items" TO %q`, reader)),
			HaveField("SQL", fmt.Sprintf(`ALTER DEFAULT PRIVILEGES IN SCHEMA "public" GRANT SELECT ON TABLES TO %q`, reader)),
		))

		Expect(apply()).To(Succeed())
		Expect(tablePrivileges(ctx, db, reader, "items")).To(Equal([]string{"SELECT"}))
		Expect(tablePrivileges(ctx, db, reader, "orders")).To(Equal([]string{"SELECT"}))
		Expect(tablePrivileges(ctx, db, writer, "orders")).To(Equal([]string{"INSERT"}))
		Expect(scalarOf(ctx, db, fmt.Sprintf(`SELECT shobj_description(oid, 'pg_authid') FROM pg_roles WHERE rolname = %s`, pq.QuoteLiteral(reader)))).To(Equal("Reads everything"))
		Expect(scalarOf(ctx, db, fmt.Sprintf(`SELECT count(*) FROM pg_database d CROSS JOIN LATERAL aclexplode(d.datacl) x JOIN pg_roles r ON r.oid = x.grantee WHERE d.datname = current_database() AND r.rolname = %s AND x.privilege_type = 'CONNECT'`, pq.QuoteLiteral(reader)))).To(Equal("1"))

		By("drifting: extra grants to both roles, and a table created later")
		mustExecAll(ctx, db,
			fmt.Sprintf("GRANT DELETE ON items TO %s", pq.QuoteIdentifier(reader)),
			fmt.Sprintf("GRANT UPDATE ON orders TO %s", pq.QuoteIdentifier(writer)),
			"CREATE TABLE extras (id integer)",
		)
		Expect(tablePrivileges(ctx, db, reader, "extras")).To(Equal([]string{"SELECT"}), "default privileges cover a table created later")

		Expect(apply()).To(Succeed())
		Expect(tablePrivileges(ctx, db, reader, "items")).To(Equal([]string{"SELECT"}), "the complete role loses the undeclared DELETE")
		Expect(tablePrivileges(ctx, db, writer, "orders")).To(Equal([]string{"INSERT", "UPDATE"}), "the partial role keeps the undeclared UPDATE")

		By("planning nothing once the database matches")
		preview, err = PreviewBundle(ctx, db, "postgres", bundle, WithDir("db"))
		Expect(err).NotTo(HaveOccurred())
		Expect(preview.Security.Statements).To(BeEmpty())
	})
})
