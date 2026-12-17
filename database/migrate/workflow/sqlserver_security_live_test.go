package workflow

import (
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"testing/fstest"
	"time"

	"github.com/flanksource/sqlglot-go/database/migrate/security"
	"github.com/flanksource/sqlglot-go/migrate/engine"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("a SQL Server bundle of nothing but logins and permissions", Label("integration"), func() {
	It("plans, reviews and applies as a plan file that leaves the schema alone", func(ctx SpecContext) {
		adminURL := os.Getenv("COMMONS_DB_SQLSERVER_URL")
		if adminURL == "" {
			Skip("set COMMONS_DB_SQLSERVER_URL to a disposable SQL Server instance")
		}
		db, err := sql.Open("sqlserver", adminURL)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(db.Close)
		exec := func(ctx SpecContext, statement string) {
			GinkgoHelper()
			_, err := db.ExecContext(ctx, statement)
			Expect(err).NotTo(HaveOccurred())
		}
		suffix := time.Now().UnixNano()
		database, login := fmt.Sprintf("commons_db_test_%d", suffix), fmt.Sprintf("commons-db-test-%d", suffix)
		exec(ctx, "CREATE DATABASE ["+database+"]")
		DeferCleanup(func(ctx SpecContext) {
			exec(ctx, "ALTER DATABASE ["+database+"] SET SINGLE_USER WITH ROLLBACK IMMEDIATE; DROP DATABASE ["+database+"]")
			// The server ends a closed connection's session a moment later.
			Eventually(func(ctx SpecContext) error {
				_, err := db.ExecContext(ctx, "IF SUSER_ID('"+login+"') IS NOT NULL DROP LOGIN ["+login+"]")
				return err
			}).WithContext(ctx).WithTimeout(30 * time.Second).WithPolling(500 * time.Millisecond).Should(Succeed())
		})
		exec(ctx, "EXEC ["+database+"].sys.sp_executesql N'CREATE TABLE dbo.orders (id int)'")
		bundle := fstest.MapFS{"runner.hcl": &fstest.MapFile{Data: []byte(fmt.Sprintf(`
login %[1]q {}
role "db_datareader" { external = true }
user %[1]q {
  login     = login[%[1]q]
  member_of = [role.db_datareader]
  databases = [%[2]q]
}
`, login, database))}}
		options := Options{Dialect: "sqlserver", Schema: "dbo", Bundle: bundle}

		plan, err := Plan(ctx, db, options)
		Expect(err).NotTo(HaveOccurred())
		Expect(plan.Applicable).To(BeTrue())
		Expect(plan.Changes).To(BeEmpty())
		Expect(plan.Preserved).To(BeEmpty())
		statements := []string{}
		for _, step := range plan.Steps {
			statements = append(statements, step.SQL)
		}
		Expect(statements).To(Equal([]string{
			"CREATE LOGIN [" + login + "] WITH PASSWORD = <generated when applied>",
			"EXEC [" + database + "].sys.sp_executesql N'CREATE USER [" + login + "] FOR LOGIN [" + login + "]'",
			"EXEC [" + database + "].sys.sp_executesql N'ALTER ROLE [db_datareader] ADD MEMBER [" + login + "]'",
		}))

		apply := ApplyOptions{Dialect: "sqlserver", Schema: "dbo", Artifact: plan.Artifact, LockTimeout: 30 * time.Second, PasswordDir: GinkgoT().TempDir()}
		var files []security.PasswordFile
		apply.PasswordGenerated = func(file security.PasswordFile) { files = append(files, file) }
		result, err := Apply(ctx, db, apply)
		Expect(err).NotTo(HaveOccurred())
		Expect(result).To(Equal(ApplyResult{
			Hash: result.(ApplyResult).Hash, Outcome: engine.Applied, Steps: 3,
			Units: []engine.UnitResult{{ID: "security", Outcome: engine.Applied, Statements: 3}},
		}))

		By("applying the same plan file again")
		result, err = Apply(ctx, db, apply)
		Expect(err).NotTo(HaveOccurred())
		Expect(result).To(And(HaveField("Outcome", engine.AlreadyApplied), HaveField("Steps", 0)))

		By("connecting with the password in the file")
		Expect(files).To(HaveLen(1))
		Expect(files[0].Login).To(Equal(login))
		password, err := os.ReadFile(files[0].Path)
		Expect(err).NotTo(HaveOccurred())
		u, err := url.Parse(adminURL)
		Expect(err).NotTo(HaveOccurred())
		u.User = url.UserPassword(login, string(password))
		query := u.Query()
		query.Set("database", database)
		u.RawQuery = query.Encode()
		runner, err := sql.Open("sqlserver", u.String())
		Expect(err).NotTo(HaveOccurred())
		var orders int
		Expect(runner.QueryRowContext(ctx, "SELECT COUNT(*) FROM dbo.orders").Scan(&orders)).To(Succeed())
		Expect(runner.Close()).To(Succeed())

		again, err := Plan(ctx, db, options)
		Expect(err).NotTo(HaveOccurred())
		Expect(again.Steps).To(BeEmpty())

		By("refusing the plan file once the other database changed")
		exec(ctx, "EXEC ["+database+"].sys.sp_executesql N'ALTER ROLE db_datareader DROP MEMBER ["+login+"]'")
		_, err = Apply(ctx, db, apply)
		Expect(err).To(MatchError(ContainSubstring("re-plan")))
		Expect(files).To(HaveLen(1))
	})
})
