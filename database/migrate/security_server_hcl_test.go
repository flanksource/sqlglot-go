package migrate

import (
	"strings"
	"testing/fstest"

	"github.com/flanksource/sqlglot-go/database/migrate/security"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/zclconf/go-cty/cty"
)

const runnerHCL = `
variable "runner_hash" { type = string }

login "app-runner" {
  password_hash = var.runner_hash
  member_of     = ["##MS_ServerStateReader##"]
}
permission {
  for        = server
  to         = login["app-runner"]
  privileges = ["VIEW ANY DEFINITION"]
}
role "db_datareader" { external = true }
user "app-runner" {
  login     = login["app-runner"]
  member_of = [role.db_datareader]
  databases = ["App_*", "!*_old"]
}
permission {
  for        = database
  to         = user["app-runner"]
  privileges = [SHOWPLAN]
}
`

var runnerHash = "0x0200" + strings.Repeat("ab", 68)

var _ = Describe("SQL Server login and user HCL", func() {
	It("decodes a bundle of nothing but security, with no schema block", func() {
		realm, request, err := sqlServerTables(fstest.MapFS{"db/runner.hcl": file(runnerHCL)}, options{dir: "db", input: map[string]cty.Value{"runner_hash": cty.StringVal(runnerHash)}})
		Expect(err).NotTo(HaveOccurred())
		Expect(realm.Schemas).To(HaveLen(1))
		Expect(request.Spec).To(Equal(security.Spec{
			Logins: []security.Login{{Name: "app-runner", PasswordHash: runnerHash, MemberOf: []string{"##MS_ServerStateReader##"}}},
			Users:  []security.User{{Name: "app-runner", Login: "app-runner", MemberOf: []string{"db_datareader"}, Databases: []string{"App_*", "!*_old"}}},
			Roles:  []security.Role{{Name: "db_datareader", External: true}},
			Permissions: []security.Permission{
				{Grantee: "app-runner", Target: "server", Privileges: []string{"VIEW ANY DEFINITION"}},
				{Grantee: "app-runner", Target: "database", Privileges: []string{"SHOWPLAN"}},
			},
		}))
	})

	DescribeTable("refuses",
		func(source, message string) {
			_, err := loadHCL(hclSource{FS: fstest.MapFS{"db/a.hcl": file(source)}, Dir: "db"})
			Expect(err).To(MatchError(ContainSubstring(message)))
		},
		Entry("a plain password", `login "a" { password = "secret" }`, "declare password_hash"),
		Entry("a server grant to a user", "user \"a\" { login = \"a\" }\npermission {\n for = server\n to = user.a\n privileges = [CONTROL]\n}", "the grantee is a login"),
		Entry("a database grant to a login", "login \"a\" { external = true }\npermission {\n for = database\n to = login.a\n privileges = [CONTROL]\n}", "the grantee is a role or user"),
		Entry("databases on a server grant", "login \"a\" { external = true }\npermission {\n for = server\n to = login.a\n privileges = [\"VIEW SERVER STATE\"]\n databases = [\"*\"]\n}", "accepts no databases"),
		Entry("databases that are no list", `role "a" { databases = "*" }`, "expected a list of strings"),
		Entry("an empty databases list", `role "a" { databases = [] }`, "at least one database pattern"),
	)
})
