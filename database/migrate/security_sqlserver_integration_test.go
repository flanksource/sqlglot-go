package migrate

import (
	"context"
	"database/sql"
	"testing/fstest"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// sqlServerSecurityHCL declares a complete reader role in db_datareader that
// selects every table, and a partial writer role with schema-wide (current and
// future) data permissions and the right to create tables.
const sqlServerSecurityHCL = `schema "dbo" {}
table "acme_orders" {
  schema = schema.dbo
  column "id" {
    type = int
  }
  primary_key {
    columns = [column.id]
  }
}
role "db_datareader" { external = true }
role "acme_reader" { member_of = [role.db_datareader] }
role "acme_writer" { partial = true }
permission {
  for        = table["*"]
  to         = role.acme_reader
  privileges = [SELECT]
}
permission {
  for        = table["*"]
  to         = role.acme_writer
  privileges = [INSERT, UPDATE]
  default    = true
  partial    = true
}
permission {
  for        = database
  to         = role.acme_writer
  privileges = ["CREATE TABLE"]
}
`

// sqlServerPermissions lists a principal's permissions as class:object:permission.
func sqlServerPermissions(ctx context.Context, db *sql.DB, principal string) []string {
	rows, err := db.QueryContext(ctx, `
SELECT p.class_desc + ':' + COALESCE(CASE p.class WHEN 1 THEN OBJECT_NAME(p.major_id) WHEN 3 THEN SCHEMA_NAME(p.major_id) END, '') + ':' + p.permission_name
FROM sys.database_permissions p JOIN sys.database_principals pr ON pr.principal_id = p.grantee_principal_id
WHERE pr.name = @p1 AND p.state IN ('G', 'W') ORDER BY 1`, principal)
	Expect(err).NotTo(HaveOccurred())
	defer rows.Close() //nolint:errcheck
	out := []string{}
	for rows.Next() {
		var permission string
		Expect(rows.Scan(&permission)).To(Succeed())
		out = append(out, permission)
	}
	Expect(rows.Err()).NotTo(HaveOccurred())
	return out
}

var _ = Describe("SQL Server roles and permissions", Label("integration"), func() {
	It("reconciles complete and partial roles, star, schema and database grants", func(ctx SpecContext) {
		dsn, db := sqlServerDatabase(ctx, sqlServerAdminURL(ctx), 100)
		bundle := fstest.MapFS{"db/schema.hcl": file(sqlServerSecurityHCL)}
		options := []Option{WithDir("db"), WithName("acme/security")}

		pending, err := PendingSQLServer(ctx, db, bundle, options...)
		Expect(err).NotTo(HaveOccurred())
		Expect(pending.Security).NotTo(BeNil())
		Expect(pending.Security.Statements).To(ContainElement(HaveField("SQL", "GRANT SELECT ON OBJECT::[dbo].[acme_orders] TO [acme_reader]")),
			"the star covers the declared table before the schema step creates it")

		Expect(Apply(ctx, dsn, bundle, options...)).To(Succeed())
		Expect(sqlServerPermissions(ctx, db, "acme_reader")).To(Equal([]string{"OBJECT_OR_COLUMN:acme_orders:SELECT"}))
		Expect(sqlServerPermissions(ctx, db, "acme_writer")).To(Equal([]string{"DATABASE::CREATE TABLE", "SCHEMA:dbo:INSERT", "SCHEMA:dbo:UPDATE"}))
		Expect(scalarOfSQLServer(ctx, db, `SELECT CAST(IS_ROLEMEMBER('db_datareader', 'acme_reader') AS nvarchar(4))`)).To(Equal("1"))

		By("drifting: extra grants to both roles")
		_, err = db.ExecContext(ctx, `GRANT DELETE ON OBJECT::dbo.acme_orders TO acme_reader; GRANT SELECT ON OBJECT::dbo.acme_orders TO acme_writer`)
		Expect(err).NotTo(HaveOccurred())

		Expect(Apply(ctx, dsn, bundle, options...)).To(Succeed())
		Expect(sqlServerPermissions(ctx, db, "acme_reader")).To(Equal([]string{"OBJECT_OR_COLUMN:acme_orders:SELECT"}), "the complete role loses the undeclared DELETE")
		Expect(sqlServerPermissions(ctx, db, "acme_writer")).To(ContainElement("OBJECT_OR_COLUMN:acme_orders:SELECT"), "the partial role keeps the undeclared SELECT")

		pending, err = PendingSQLServer(ctx, db, bundle, options...)
		Expect(err).NotTo(HaveOccurred())
		Expect(pending.Security.Statements).To(BeEmpty())
	})
})

func scalarOfSQLServer(ctx context.Context, db *sql.DB, query string) string {
	var value string
	Expect(db.QueryRowContext(ctx, query).Scan(&value)).To(Succeed(), query)
	return value
}
