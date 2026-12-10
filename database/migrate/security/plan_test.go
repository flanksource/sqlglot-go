package security

import (
	"encoding/json"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

const (
	pg17 = 170000
	pg16 = 160000
)

func existingRole(name string, memberOf ...string) RoleState {
	return RoleState{Name: name, Attributes: defaultAttributes(), ConnLimit: -1, MemberOf: memberOf}
}

func postgresBaseline(grants ...Grant) State {
	return State{
		Database: "acme", Version: pg17, Tables: []string{"orders"},
		Principals: []string{"admin", "reader"}, Roles: []RoleState{existingRole("admin"), existingRole("reader")}, Grants: grants,
	}
}

func sqlServerBaseline(grants ...Grant) State {
	return State{Database: "acme", Tables: []string{"orders"}, Principals: []string{"reader"}, Roles: []RoleState{{Name: "reader"}}, Grants: grants}
}

func statementsOf(req PlanRequest) []string {
	a, err := Plan(req)
	Expect(err).NotTo(HaveOccurred())
	out := []string{}
	for _, s := range a.Statements {
		out = append(out, s.SQL)
	}
	return out
}

var partialReader = Role{Name: "reader", Partial: true}

var _ = Describe("Plan", func() {
	DescribeTable("permissions on PostgreSQL",
		func(baseline State, spec Spec, want []string) {
			Expect(statementsOf(PlanRequest{Dialect: "postgres", Schema: "public", Spec: spec, Baseline: baseline, Declared: Objects{Tables: []string{"items", "orders"}}})).To(Equal(want))
		},
		Entry("a complete permission revokes the privileges on its target it does not declare",
			postgresBaseline(Grant{Grantee: "reader", Target: "table:public.orders", Privilege: "INSERT"}, Grant{Grantee: "reader", Target: "table:public.orders", Privilege: "SELECT"}),
			Spec{Roles: []Role{partialReader}, Permissions: []Permission{{Grantee: "reader", Target: "table:public.orders", Privileges: []string{"SELECT"}}}},
			[]string{`REVOKE INSERT ON TABLE "public"."orders" FROM "reader"`}),
		Entry("a partial permission keeps the privileges it does not declare",
			postgresBaseline(Grant{Grantee: "reader", Target: "table:public.orders", Privilege: "INSERT"}),
			Spec{Roles: []Role{partialReader}, Permissions: []Permission{{Grantee: "reader", Target: "table:public.orders", Privileges: []string{"SELECT"}, Partial: true}}},
			[]string{`GRANT SELECT ON TABLE "public"."orders" TO "reader"`}),
		Entry("a star target covers the live and the declared tables, and default adds default privileges",
			postgresBaseline(),
			Spec{Roles: []Role{partialReader}, Permissions: []Permission{{Grantee: "reader", Target: "table:public.*", Privileges: []string{"SELECT"}, Default: true}}},
			[]string{
				`ALTER DEFAULT PRIVILEGES IN SCHEMA "public" GRANT SELECT ON TABLES TO "reader"`,
				`GRANT SELECT ON TABLE "public"."items" TO "reader"`,
				`GRANT SELECT ON TABLE "public"."orders" TO "reader"`,
			}),
		Entry("a complete default permission revokes the default privileges it does not declare",
			postgresBaseline(Grant{Grantee: "reader", Target: "default-tables:public", Privilege: "DELETE"}, Grant{Grantee: "reader", Target: "default-tables:public", Privilege: "SELECT"}, Grant{Grantee: "reader", Target: "table:public.orders", Privilege: "SELECT"}),
			Spec{Roles: []Role{partialReader}, Permissions: []Permission{{Grantee: "reader", Target: "table:public.*", Privileges: []string{"SELECT"}, Default: true}}},
			[]string{
				`GRANT SELECT ON TABLE "public"."items" TO "reader"`,
				`ALTER DEFAULT PRIVILEGES IN SCHEMA "public" REVOKE DELETE ON TABLES FROM "reader"`,
			}),
		Entry("the database is a target, and PUBLIC a grantee",
			postgresBaseline(),
			Spec{Permissions: []Permission{{Grantee: Public, Target: "database", Privileges: []string{"CONNECT"}, Partial: true}}},
			[]string{`GRANT CONNECT ON DATABASE "acme" TO PUBLIC`}),
		Entry("a grantable permission adds the grant option to a held privilege",
			postgresBaseline(Grant{Grantee: "reader", Target: "sequence:public.order_seq", Privilege: "USAGE"}),
			Spec{Roles: []Role{partialReader}, Permissions: []Permission{{Grantee: "reader", Target: "sequence:public.order_seq", Privileges: []string{"USAGE"}, Grantable: true}}},
			[]string{`GRANT USAGE ON SEQUENCE "public"."order_seq" TO "reader" WITH GRANT OPTION`}),
		Entry("a column grant names its column after each privilege",
			postgresBaseline(),
			Spec{Roles: []Role{partialReader}, Permissions: []Permission{{Grantee: "reader", Target: "column:public.orders.total", Privileges: []string{"select", "update"}}}},
			[]string{`GRANT SELECT ("total"), UPDATE ("total") ON TABLE "public"."orders" TO "reader"`}),
		Entry("nothing is planned when the grants already match",
			postgresBaseline(Grant{Grantee: "reader", Target: "schema:public", Privilege: "USAGE"}),
			Spec{Roles: []Role{partialReader}, Permissions: []Permission{{Grantee: "reader", Target: "schema:public", Privileges: []string{"USAGE"}}}},
			[]string{}),
	)

	DescribeTable("roles on PostgreSQL",
		func(baseline State, roles []Role, want []string) {
			Expect(statementsOf(PlanRequest{Dialect: "postgres", Schema: "public", Spec: Spec{Roles: roles}, Baseline: baseline})).To(Equal(want))
		},
		Entry("a new role is created with the attributes and comment it sets",
			postgresBaseline(),
			[]Role{{Name: "app", Attributes: map[string]bool{"login": true}, Comment: ptr("Application")}},
			[]string{`CREATE ROLE "app"`, `ALTER ROLE "app" WITH LOGIN`, `COMMENT ON ROLE "app" IS 'Application'`}),
		Entry("a complete role resets the attributes it does not set",
			State{Principals: []string{"app"}, Roles: []RoleState{{Name: "app", Attributes: withAttribute("login", true), ConnLimit: 5}}},
			[]Role{{Name: "app"}},
			[]string{`ALTER ROLE "app" WITH NOLOGIN CONNECTION LIMIT -1`}),
		Entry("a partial role changes only the attributes it sets",
			State{Principals: []string{"app"}, Roles: []RoleState{{Name: "app", Attributes: withAttribute("login", true), ConnLimit: 5, Comment: ptr("kept")}}},
			[]Role{{Name: "app", Partial: true, Attributes: map[string]bool{"inherit": false}}},
			[]string{`ALTER ROLE "app" WITH NOINHERIT`}),
		Entry("a complete role drops the memberships it does not declare",
			State{Principals: []string{"admin", "app"}, Roles: []RoleState{existingRole("admin"), existingRole("app", "admin")}},
			[]Role{{Name: "admin", Partial: true}, {Name: "app"}},
			[]string{`REVOKE "admin" FROM "app"`}),
		Entry("a partial role keeps its undeclared memberships and adds the declared ones",
			State{Principals: []string{"admin", "app", "base"}, Roles: []RoleState{existingRole("admin"), existingRole("base"), existingRole("app", "admin")}},
			[]Role{{Name: "admin", Partial: true}, {Name: "base", Partial: true}, {Name: "app", Partial: true, MemberOf: []string{"base"}}},
			[]string{`GRANT "base" TO "app"`}),
		Entry("an external role is never changed",
			State{Principals: []string{"ops"}, Roles: []RoleState{{Name: "ops", Attributes: withAttribute("superuser", true)}}},
			[]Role{{Name: "ops", External: true}},
			[]string{}),
	)

	It("revokes the grants of a complete role on targets it does not declare", func() {
		baseline := postgresBaseline(
			Grant{Grantee: "reader", Target: "schema:public", Privilege: "USAGE"},
			Grant{Grantee: "reader", Target: "table:public.orders", Privilege: "SELECT", Grantable: true},
		)
		spec := Spec{
			Roles:       []Role{{Name: "reader"}},
			Permissions: []Permission{{Grantee: "reader", Target: "schema:public", Privileges: []string{"USAGE"}}},
		}
		Expect(statementsOf(PlanRequest{Dialect: "postgres", Schema: "public", Spec: spec, Baseline: baseline})).To(Equal([]string{
			`REVOKE SELECT ON TABLE "public"."orders" FROM "reader"`,
		}))
		spec.Roles[0].Partial = true
		Expect(statementsOf(PlanRequest{Dialect: "postgres", Schema: "public", Spec: spec, Baseline: baseline})).To(BeEmpty())
	})

	It("expands ALL and * to the privileges the server version has", func() {
		spec := Spec{Roles: []Role{partialReader}, Permissions: []Permission{{Grantee: "reader", Target: "table:public.orders", Privileges: []string{"*"}}}}
		baseline := postgresBaseline()
		baseline.Version = pg16
		Expect(statementsOf(PlanRequest{Dialect: "postgres", Schema: "public", Spec: spec, Baseline: baseline})).To(Equal([]string{
			`GRANT DELETE, INSERT, REFERENCES, SELECT, TRIGGER, TRUNCATE, UPDATE ON TABLE "public"."orders" TO "reader"`,
		}))
		baseline.Version = pg17
		Expect(statementsOf(PlanRequest{Dialect: "postgres", Schema: "public", Spec: spec, Baseline: baseline})).To(Equal([]string{
			`GRANT DELETE, INSERT, MAINTAIN, REFERENCES, SELECT, TRIGGER, TRUNCATE, UPDATE ON TABLE "public"."orders" TO "reader"`,
		}))
	})

	DescribeTable("on SQL Server",
		func(baseline State, spec Spec, want []string) {
			Expect(statementsOf(PlanRequest{Dialect: "sqlserver", Schema: "dbo", Spec: spec, Baseline: baseline, Declared: Objects{Tables: []string{"orders"}}})).To(Equal(want))
		},
		Entry("a star target is a grant on each table",
			sqlServerBaseline(),
			Spec{Roles: []Role{{Name: "reader"}}, Permissions: []Permission{{Grantee: "reader", Target: "table:dbo.*", Privileges: []string{"SELECT"}}}},
			[]string{`GRANT SELECT ON OBJECT::[dbo].[orders] TO [reader]`}),
		Entry("a default star target is one grant on the schema",
			sqlServerBaseline(),
			Spec{Roles: []Role{{Name: "reader"}}, Permissions: []Permission{{Grantee: "reader", Target: "table:dbo.*", Privileges: []string{"SELECT", "INSERT"}, Default: true}}},
			[]string{`GRANT INSERT, SELECT ON SCHEMA::[dbo] TO [reader]`}),
		Entry("a new role is created and added to its parents",
			State{Principals: []string{"db_datareader"}},
			Spec{Roles: []Role{{Name: "db_datareader", External: true}, {Name: "app", MemberOf: []string{"db_datareader"}}}},
			[]string{`CREATE ROLE [app]`, `ALTER ROLE [db_datareader] ADD MEMBER [app]`}),
		Entry("a database permission names no object, and PUBLIC is the public role",
			sqlServerBaseline(),
			Spec{Permissions: []Permission{{Grantee: Public, Target: "database", Privileges: []string{"create  table"}, Partial: true}}},
			[]string{`GRANT CREATE TABLE TO public`}),
		Entry("a grant held WITH GRANT OPTION is revoked with CASCADE",
			sqlServerBaseline(Grant{Grantee: "reader", Target: "table:dbo.orders", Privilege: "SELECT", Grantable: true}, Grant{Grantee: "reader", Target: "table:dbo.orders", Privilege: "INSERT", Grantable: true}),
			Spec{Roles: []Role{{Name: "reader"}}, Permissions: []Permission{{Grantee: "reader", Target: "table:dbo.orders", Privileges: []string{"SELECT"}}}},
			[]string{
				`REVOKE GRANT OPTION FOR SELECT ON OBJECT::[dbo].[orders] FROM [reader] CASCADE`,
				`REVOKE INSERT ON OBJECT::[dbo].[orders] FROM [reader] CASCADE`,
			}),
		Entry("a complete role drops the memberships it does not declare",
			State{Principals: []string{"admin", "reader"}, Roles: []RoleState{{Name: "admin"}, {Name: "reader", MemberOf: []string{"admin"}}}},
			Spec{Roles: []Role{{Name: "admin", Partial: true}, {Name: "reader"}}},
			[]string{`ALTER ROLE [admin] DROP MEMBER [reader]`}),
	)

	DescribeTable("refuses",
		func(dialect string, baseline State, spec Spec, message string) {
			schema := map[string]string{"postgres": "public", "sqlserver": "dbo"}[dialect]
			_, err := Plan(PlanRequest{Dialect: dialect, Schema: schema, Spec: spec, Baseline: baseline})
			Expect(err).To(MatchError(ContainSubstring(message)))
		},
		Entry("default on a single object", "postgres", postgresBaseline(),
			Spec{Permissions: []Permission{{Grantee: "reader", Target: "table:public.orders", Privileges: []string{"SELECT"}, Default: true}}},
			"`default` requires"),
		Entry("a target outside the migrated schema", "postgres", postgresBaseline(),
			Spec{Permissions: []Permission{{Grantee: "reader", Target: "table:audit.log", Privileges: []string{"SELECT"}}}},
			"outside the migrated schema"),
		Entry("a privilege the target kind has not", "postgres", postgresBaseline(),
			Spec{Permissions: []Permission{{Grantee: "reader", Target: "schema:public", Privileges: []string{"SELECT"}}}},
			`privilege "SELECT" is not valid`),
		Entry("MAINTAIN before PostgreSQL 17", "postgres", State{Version: pg16, Principals: []string{"reader"}},
			Spec{Permissions: []Permission{{Grantee: "reader", Target: "table:public.orders", Privileges: []string{"MAINTAIN"}}}},
			`privilege "MAINTAIN" is not valid`),
		Entry("a missing external role", "postgres", State{},
			Spec{Roles: []Role{{Name: "ops", External: true}}},
			`external role "ops" does not exist`),
		Entry("a grantee that neither exists nor is declared", "postgres", State{},
			Spec{Permissions: []Permission{{Grantee: "ghost", Target: "schema:public", Privileges: []string{"USAGE"}}}},
			`grantee "ghost" of schema:public neither exists`),
		Entry("a membership in an undeclared role", "postgres", State{},
			Spec{Roles: []Role{{Name: "app", MemberOf: []string{"admin"}}}},
			`"admin", which is not a declared role`),
		Entry("PostgreSQL attributes on a SQL Server role", "sqlserver", State{},
			Spec{Roles: []Role{{Name: "app", Attributes: map[string]bool{"login": true}}}},
			"SQL Server roles accept only"),
		Entry("a sequence target on SQL Server", "sqlserver", sqlServerBaseline(),
			Spec{Permissions: []Permission{{Grantee: "reader", Target: "sequence:dbo.*", Privileges: []string{"SELECT"}}}},
			"cannot grant on sequence"),
	)
})

var _ = Describe("Artifact", func() {
	request := PlanRequest{
		Dialect: "postgres", Schema: "public", Baseline: postgresBaseline(),
		Spec: Spec{Roles: []Role{partialReader}, Permissions: []Permission{{Grantee: "reader", Target: "table:public.*", Privileges: []string{"SELECT"}}}},
	}

	It("validates after a JSON round trip", func() {
		a, err := Plan(request)
		Expect(err).NotTo(HaveOccurred())
		data, err := json.Marshal(a)
		Expect(err).NotTo(HaveOccurred())
		var decoded Artifact
		Expect(json.Unmarshal(data, &decoded)).To(Succeed())
		Expect(Validate(decoded)).To(Succeed())
	})

	It("refuses an edited statement", func() {
		a, err := Plan(request)
		Expect(err).NotTo(HaveOccurred())
		a.Statements[0].SQL = `GRANT ALL ON TABLE "public"."orders" TO "reader"`
		Expect(Validate(a)).To(MatchError(ContainSubstring("hash mismatch")))
	})

	It("marks revokes destructive", func() {
		req := request
		req.Baseline = postgresBaseline(Grant{Grantee: "reader", Target: "table:public.orders", Privilege: "DELETE"})
		a, err := Plan(req)
		Expect(err).NotTo(HaveOccurred())
		Expect(a.Statements).To(Equal([]Statement{
			{SQL: `GRANT SELECT ON TABLE "public"."orders" TO "reader"`},
			{SQL: `REVOKE DELETE ON TABLE "public"."orders" FROM "reader"`, Destructive: true},
		}))
	})
})

var _ = Describe("Spec.WithSchema", func() {
	It("moves every target of the default schema, star and default targets included", func() {
		spec := Spec{Permissions: []Permission{
			{Target: "database"},
			{Target: "schema:public"},
			{Target: "table:public.threads"},
			{Target: "table:public.*", Default: true},
			{Target: "column:public.threads.id"},
			{Target: "sequence:public.thread_seq"},
			{Target: "table:other.threads"},
		}}
		got := spec.WithSchema("public", "tenant")
		targets := []string{}
		for _, p := range got.Permissions {
			targets = append(targets, p.Target)
		}
		Expect(targets).To(Equal([]string{
			"database", "schema:tenant", "table:tenant.threads", "table:tenant.*",
			"column:tenant.threads.id", "sequence:tenant.thread_seq", "table:other.threads",
		}))
	})
})

var _ = Describe("drifted", func() {
	baseline := State{Tables: []string{"orders"}, Grants: []Grant{{Grantee: "reader", Target: "table:public.orders", Privilege: "SELECT"}}}

	It("ignores grants on objects created after the baseline was read", func() {
		fresh := baseline
		fresh.Tables = []string{"items", "orders"}
		fresh.Grants = append([]Grant{{Grantee: "reader", Target: "table:public.items", Privilege: "SELECT"}}, baseline.Grants...)
		Expect(drifted(baseline, fresh)).To(BeFalse())
	})

	It("reports a grant changed on a known object", func() {
		fresh := baseline
		fresh.Grants = []Grant{{Grantee: "reader", Target: "table:public.orders", Privilege: "INSERT"}}
		Expect(drifted(baseline, fresh)).To(BeTrue())
	})
})

func ptr(s string) *string { return &s }

func withAttribute(name string, value bool) map[string]bool {
	attributes := defaultAttributes()
	attributes[name] = value
	return attributes
}
