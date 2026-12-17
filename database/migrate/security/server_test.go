package security

import (
	"encoding/json"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var testHash = "0x0200" + strings.Repeat("AB", 68)

// runnerSpec is a login with server diagnostics, read-only in the databases it matches.
func runnerSpec(databases ...string) Spec {
	return Spec{
		Logins: []Login{{Name: "runner", PasswordHash: testHash}},
		Roles:  []Role{{Name: "db_datareader", External: true}},
		Users:  []User{{Name: "runner", Login: "runner", MemberOf: []string{"db_datareader"}, Databases: databases}},
		Permissions: []Permission{
			{Grantee: "runner", Target: "server", Privileges: []string{"VIEW SERVER STATE"}},
			{Grantee: "runner", Target: "database", Privileges: []string{"SHOWPLAN"}},
		},
	}
}

func databaseState(name string) State {
	return State{Database: name, Principals: []string{"db_datareader"}, Roles: []RoleState{{Name: "db_datareader"}}}
}

// appliedDatabase and appliedServer are a database and server that already match runnerSpec.
func appliedDatabase() State {
	state := databaseState("app_one")
	state.Principals = append(state.Principals, "runner")
	state.Roles = append(state.Roles, RoleState{Name: "runner", User: true, Login: "runner", MemberOf: []string{"db_datareader"}})
	state.Grants = []Grant{{Grantee: "runner", Target: "database", Privilege: "CONNECT"}, {Grantee: "runner", Target: "database", Privilege: "SHOWPLAN"}}
	return state
}

func appliedServer() ServerState {
	return ServerState{
		Principals: []string{"runner"},
		Logins:     []LoginState{{Name: "runner", DefaultDatabase: "master", Password: passwordMatches}},
		Roles:      []RoleState{{Name: "runner"}},
		Grants:     []Grant{{Grantee: "runner", Target: "server", Privilege: "CONNECT SQL"}, {Grantee: "runner", Target: "server", Privilege: "VIEW SERVER STATE"}},
	}
}

func serverPlan(spec Spec, server ServerState, target State, others ...State) PlanRequest {
	return PlanRequest{Dialect: "sqlserver", Schema: "dbo", Spec: spec, Baseline: target, Server: &server, Databases: others}
}

var _ = Describe("logins, users and databases on SQL Server", func() {
	It("creates the login, its server grants, and a user in each matched database", func() {
		Expect(statementsOf(serverPlan(runnerSpec("app_*"), ServerState{}, State{Database: "master"}, databaseState("app_one"), databaseState("app_o'two")))).To(Equal([]string{
			"CREATE LOGIN [runner] WITH PASSWORD = " + testHash + " HASHED",
			"EXEC [master].sys.sp_executesql N'GRANT VIEW SERVER STATE TO [runner]'",
			"EXEC [app_one].sys.sp_executesql N'CREATE USER [runner] FOR LOGIN [runner]'",
			"EXEC [app_one].sys.sp_executesql N'ALTER ROLE [db_datareader] ADD MEMBER [runner]'",
			"EXEC [app_one].sys.sp_executesql N'GRANT SHOWPLAN TO [runner]'",
			"EXEC [app_o'two].sys.sp_executesql N'CREATE USER [runner] FOR LOGIN [runner]'",
			"EXEC [app_o'two].sys.sp_executesql N'ALTER ROLE [db_datareader] ADD MEMBER [runner]'",
			"EXEC [app_o'two].sys.sp_executesql N'GRANT SHOWPLAN TO [runner]'",
		}))
	})

	It("plans nothing when everything matches, keeping the CONNECT grants SQL Server made", func() {
		Expect(statementsOf(serverPlan(runnerSpec("app_*"), appliedServer(), State{Database: "master"}, appliedDatabase()))).To(BeEmpty())
	})

	It("runs in the target database itself when it is matched, or when the user names no database", func() {
		want := []string{"CREATE USER [runner] FOR LOGIN [runner]", "ALTER ROLE [db_datareader] ADD MEMBER [runner]", "GRANT SHOWPLAN TO [runner]"}
		Expect(statementsOf(serverPlan(runnerSpec("app_*"), appliedServer(), databaseState("app_one")))).To(Equal(want))
		Expect(statementsOf(serverPlan(runnerSpec(), appliedServer(), databaseState("app_one")))).To(Equal(want))
	})

	It("brings a complete login and user back to what they declare", func() {
		server := appliedServer()
		server.Principals = append(server.Principals, "sysadmin")
		server.Logins[0] = LoginState{Name: "runner", Disabled: true, DefaultDatabase: "app_one", Password: passwordDiffers}
		server.Roles[0].MemberOf = []string{"sysadmin"}
		server.Grants = append(server.Grants, Grant{Grantee: "runner", Target: "server", Privilege: "CONTROL SERVER"})
		database := appliedDatabase()
		database.Roles[1].Login = ""
		database.Roles[1].MemberOf = []string{"db_datareader", "db_owner"}
		Expect(statementsOf(serverPlan(runnerSpec("app_*"), server, State{Database: "master"}, database))).To(Equal([]string{
			"ALTER LOGIN [runner] WITH PASSWORD = " + testHash + " HASHED",
			"ALTER LOGIN [runner] WITH DEFAULT_DATABASE = [master]",
			"ALTER LOGIN [runner] ENABLE",
			"ALTER SERVER ROLE [sysadmin] DROP MEMBER [runner]",
			"EXEC [master].sys.sp_executesql N'REVOKE CONTROL SERVER FROM [runner]'",
			"EXEC [app_one].sys.sp_executesql N'ALTER USER [runner] WITH LOGIN = [runner]'",
			"EXEC [app_one].sys.sp_executesql N'ALTER ROLE [db_owner] DROP MEMBER [runner]'",
		}))
	})

	It("warns about what it leaves out and cannot check, and validates after a JSON round trip", func() {
		server := appliedServer()
		server.Logins[0].Password = passwordUnreadable
		server.Unavailable = []DatabaseStatus{{Name: "app_old", Reason: "offline"}}
		a, err := Plan(serverPlan(runnerSpec("app_*"), server, State{Database: "master"}, databaseState("app_one")))
		Expect(err).NotTo(HaveOccurred())
		Expect(a.Warnings).To(Equal([]string{
			`database "app_old" is left out: it is offline`,
			`login "runner": the connection cannot read its password, so it is neither compared nor changed`,
		}))
		data, err := json.Marshal(a)
		Expect(err).NotTo(HaveOccurred())
		var decoded Artifact
		Expect(json.Unmarshal(data, &decoded)).To(Succeed())
		Expect(Validate(decoded)).To(Succeed())
		Expect(requestDrifted(decoded.PlanRequest, a.PlanRequest)).To(BeFalse())
	})

	It("reports drift on the server, in another database, and in which databases match", func() {
		planned := serverPlan(runnerSpec("app_*"), appliedServer(), State{Database: "master"}, appliedDatabase())
		server := appliedServer()
		server.Logins[0].Disabled = true
		Expect(requestDrifted(planned, serverPlan(runnerSpec("app_*"), server, State{Database: "master"}, appliedDatabase()))).To(BeTrue())
		Expect(requestDrifted(planned, serverPlan(runnerSpec("app_*"), appliedServer(), State{Database: "master"}, databaseState("app_one")))).To(BeTrue())
		Expect(requestDrifted(planned, serverPlan(runnerSpec("app_*"), appliedServer(), State{Database: "master"}))).To(BeTrue())
	})

	DescribeTable("refuses",
		func(dialect string, change func(*PlanRequest), message string) {
			req := serverPlan(runnerSpec("app_*"), appliedServer(), State{Database: "master"}, databaseState("app_one"))
			req.Dialect = dialect
			change(&req)
			_, err := Plan(req)
			Expect(err).To(MatchError(ContainSubstring(message)))
		},
		Entry("logins on PostgreSQL", "postgres", func(*PlanRequest) {}, "does not support logins"),
		Entry("a hash that is not one", "sqlserver", func(r *PlanRequest) { r.Spec.Logins[0].PasswordHash = "0x0200 HASHED; DROP" }, "not a SQL Server password hash"),
		Entry("a user without a login", "sqlserver", func(r *PlanRequest) { r.Spec.Users[0].Login = "" }, "requires a login"),
		Entry("a user of an unknown login", "sqlserver", func(r *PlanRequest) { r.Spec.Users[0].Login = "ghost" }, `login "ghost" of user "runner" neither exists`),
		Entry("a login that is another user", "sqlserver",
			func(r *PlanRequest) {
				r.Databases[0].Roles = append(r.Databases[0].Roles, RoleState{Name: "dbo", User: true, Login: "runner"})
			}, `database "app_one": login "runner" is already the user "dbo"`),
		Entry("ALL server permissions", "sqlserver", func(r *PlanRequest) { r.Spec.Permissions[0].Privileges = []string{"ALL"} }, "name each privilege"),
		Entry("a table one database lacks", "sqlserver", func(r *PlanRequest) {
			r.Spec.Permissions[1] = Permission{Grantee: "runner", Target: "table:dbo.orders", Privileges: []string{"SELECT"}}
		}, `database "app_one": permission target "table:dbo.orders" does not exist`),
		Entry("a role and a user of one name", "sqlserver", func(r *PlanRequest) { r.Spec.Roles = append(r.Spec.Roles, Role{Name: "runner"}) }, "or as a role as well"),
	)
})

var _ = Describe("database patterns", func() {
	DescribeTable("match",
		func(name string, patterns []string, want bool) {
			Expect(matchDatabase(name, patterns)).To(Equal(want))
		},
		Entry("everything", "app_one", []string{"*"}, true),
		Entry("a glob in the middle, ignoring case", "LAB_ZIM_QA", []string{"lab_*_qa"}, true),
		Entry("a character class", "app2", []string{"app[0-9]"}, true),
		Entry("no pattern of the list", "other", []string{"app_*", "lab_*"}, false),
		Entry("an exclusion, wherever it is listed", "app_old", []string{"!*_old", "app_*"}, false),
		Entry("exclusions alone select the rest", "app_one", []string{"!*_old"}, true),
		Entry("a system database by its name only", "msdb", []string{"*"}, false),
		Entry("a named system database", "msdb", []string{"msdb"}, true),
	)

	live := []liveDatabase{{Name: "app_old", Reason: "offline"}, {Name: "app_one"}, {Name: "app_two"}, {Name: "master"}}

	It("selects the databases besides the target, and lists the unavailable ones", func() {
		names, unavailable, err := runnerSpec("app_*").selectDatabases("app_one", live)
		Expect(err).NotTo(HaveOccurred())
		Expect(names).To(Equal([]string{"app_two"}))
		Expect(unavailable).To(Equal([]DatabaseStatus{{Name: "app_old", Reason: "offline"}}))
	})

	DescribeTable("refuse",
		func(pattern, message string) {
			_, _, err := runnerSpec(pattern).selectDatabases("master", live)
			Expect(err).To(MatchError(ContainSubstring(message)))
		},
		Entry("a list that selects nothing", "lab_*", "match no database"),
		Entry("a named database that is unavailable", "app_old", `database "app_old" is offline`),
		Entry("a malformed glob", "app[", "invalid database pattern"),
	)
})
