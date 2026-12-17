package migrate

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"testing/fstest"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/zclconf/go-cty/cty"
)

func databaseName(ctx context.Context, db *sql.DB) string {
	return scalarOfSQLServer(ctx, db, `SELECT DB_NAME()`)
}

var _ = Describe("SQL Server logins and users", Label("integration"), func() {
	It("gives a login read-only access to every matched database and server permissions", func(ctx SpecContext) {
		adminURL := sqlServerAdminURL(ctx)
		target, targetDB := sqlServerDatabase(ctx, adminURL, 0)
		_, otherDB := sqlServerDatabase(ctx, adminURL, 0)
		_, excludedDB := sqlServerDatabase(ctx, adminURL, 0)
		for _, db := range []*sql.DB{targetDB, otherDB, excludedDB} {
			_, err := db.ExecContext(ctx, `CREATE TABLE dbo.orders (id int); GRANT INSERT ON dbo.orders TO public`)
			Expect(err).NotTo(HaveOccurred())
		}
		login := fmt.Sprintf("commons-db-test-%d", time.Now().UnixNano())
		password := "Pw1!" + login
		DeferCleanup(func(ctx SpecContext) {
			// The server ends a closed connection's session a moment later.
			Eventually(func(ctx context.Context) error {
				_, err := targetDB.ExecContext(ctx, `IF SUSER_ID('`+login+`') IS NOT NULL DROP LOGIN [`+login+`]`)
				return err
			}).WithContext(ctx).WithTimeout(30 * time.Second).WithPolling(500 * time.Millisecond).Should(Succeed())
		})
		var hash string
		Expect(targetDB.QueryRowContext(ctx, `SELECT CONVERT(varchar(512), PWDENCRYPT(@p1), 1)`, password).Scan(&hash)).To(Succeed())
		excluded := databaseName(ctx, excludedDB)
		// The names share a prefix with other runs' databases, so the glob stops one digit short.
		other := databaseName(ctx, otherDB)
		source := fmt.Sprintf(`
variable "hash" { type = string }
login %[1]q { password_hash = var.hash }
permission {
  for        = server
  to         = login[%[1]q]
  privileges = ["VIEW SERVER STATE"]
}
role "db_datareader" { external = true }
role "db_denydatawriter" { external = true }
user %[1]q {
  login     = login[%[1]q]
  member_of = [role.db_datareader, role.db_denydatawriter]
  databases = [%[2]q, %[3]q, %[4]q, %[5]q]
}
permission {
  for        = database
  to         = user[%[1]q]
  privileges = [SHOWPLAN]
}
`, login, databaseName(ctx, targetDB), other[:len(other)-1]+"?", excluded[:len(excluded)-1]+"?", "!"+excluded)
		bundle := fstest.MapFS{"db/runner.hcl": file(source)}
		options := []Option{WithDir("db"), WithName("acme/runner"), WithVariables(map[string]cty.Value{"hash": cty.StringVal(hash)})}

		Expect(Apply(ctx, target, bundle, options...)).To(Succeed())

		By("connecting as the login")
		connect := func(database string) *sql.DB {
			u, err := url.Parse(target)
			Expect(err).NotTo(HaveOccurred())
			u.User = url.UserPassword(login, password)
			query := u.Query()
			query.Set("database", database)
			u.RawQuery = query.Encode()
			db, err := sql.Open("sqlserver", u.String())
			Expect(err).NotTo(HaveOccurred())
			DeferCleanup(db.Close)
			return db
		}
		for _, database := range []string{databaseName(ctx, targetDB), other} {
			db := connect(database)
			Expect(scalarOfSQLServer(ctx, db, `SELECT CAST(COUNT(*) AS varchar(9)) FROM dbo.orders`)).To(Equal("0"), database)
			Expect(scalarOfSQLServer(ctx, db, `SELECT CAST(HAS_PERMS_BY_NAME(NULL, NULL, 'VIEW SERVER STATE') + HAS_PERMS_BY_NAME(DB_NAME(), 'DATABASE', 'SHOWPLAN') AS varchar(9))`)).To(Equal("2"), database)
			_, err := db.ExecContext(ctx, `INSERT INTO dbo.orders VALUES (1)`)
			Expect(err).To(MatchError(ContainSubstring("permission was denied")), "denied although public may insert")
		}
		Expect(connect(excluded).PingContext(ctx)).To(MatchError(ContainSubstring("Cannot open database")))

		By("planning nothing more")
		pending, err := PendingSQLServer(ctx, targetDB, bundle, options...)
		Expect(err).NotTo(HaveOccurred())
		Expect(pending.Security.Statements).To(BeEmpty())
		Expect(pending.Security.Warnings).To(BeEmpty())

		By("drifting in the other database and on the server")
		_, err = otherDB.ExecContext(ctx, `ALTER ROLE db_owner ADD MEMBER [`+login+`]; ALTER LOGIN [`+login+`] DISABLE`)
		Expect(err).NotTo(HaveOccurred())
		pending, err = PendingSQLServer(ctx, targetDB, bundle, options...)
		Expect(err).NotTo(HaveOccurred())
		Expect(pending.Security.Statements).To(HaveExactElements(
			HaveField("SQL", "ALTER LOGIN ["+login+"] ENABLE"),
			HaveField("SQL", "EXEC ["+other+"].sys.sp_executesql N'ALTER ROLE [db_owner] DROP MEMBER ["+login+"]'"),
		))
		Expect(Apply(ctx, target, bundle, options...)).To(Succeed())
		Expect(connect(other).PingContext(ctx)).To(Succeed())
	})
})
