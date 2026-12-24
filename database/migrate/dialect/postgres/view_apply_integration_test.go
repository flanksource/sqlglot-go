//go:build integration

package postgres_test

import (
	"database/sql"
	"fmt"
	"os"
	"strings"

	"github.com/flanksource/sqlglot-go/migrate/engine"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func viewHCL(name, body string) string {
	return fmt.Sprintf("\nview %q {\n schema = schema.public\n body = <<SQL\n%s\nSQL\n}\n", name, body)
}

var _ = Describe("declared PostgreSQL views", func() {
	var db *sql.DB
	BeforeEach(func(ctx SpecContext) { db = openDB(ctx) })
	sc := scope(engine.ScopeDeclared)
	const schema = `schema "public" {}`
	It("binds a view against a new enum before installing its table", func(ctx SpecContext) {
		hcl := enumHCL + viewHCL("new_jobs", "SELECT state FROM jobs WHERE state = 'new'")
		a := mustPlan(ctx, db, sc, hcl)
		var absent bool
		Expect(db.QueryRow("SELECT to_regtype('public.state') IS NULL").Scan(&absent)).To(Succeed())
		Expect(absent).To(BeTrue())
		mustApply(ctx, db, a)
		Expect(mustPlan(ctx, db, sc, hcl).Units).To(BeEmpty())
	})
	It("refuses to turn a delegated grant into an owner grant during rebuild", func(ctx SpecContext) {
		reader, outsider := newRole(db, "reader"), newRole(db, "outsider")
		mustExec(db, "CREATE TABLE items(id integer NOT NULL, label varchar(8) NOT NULL)",
			"CREATE VIEW source AS SELECT id, label FROM items", "CREATE VIEW report AS SELECT label FROM source",
			"GRANT SELECT ON report TO "+reader+" WITH GRANT OPTION",
			"SET ROLE "+reader+"; GRANT SELECT ON report TO "+outsider+"; RESET ROLE")
		for _, hcl := range []string{itemsHCL, schema + viewHCL("source", "SELECT label, id FROM items")} {
			_, err := planLive(ctx, db, sc, hcl)
			Expect(err).To(MatchError(And(ContainSubstring("report"), ContainSubstring(reader), ContainSubstring(outsider))))
		}
		mustExec(db, "REVOKE SELECT ON report FROM "+reader+" CASCADE")
		var allowed bool
		Expect(db.QueryRow("SELECT has_table_privilege($1, 'report', 'SELECT')", outsider).Scan(&allowed)).To(Succeed())
		Expect(allowed).To(BeFalse())
	})
	It("creates sources before readers, adopts matches and replaces compatible edits in place", func(ctx SpecContext) {
		hcl := itemsHCL + viewHCL("a", "SELECT * FROM public.z") + viewHCL("z", "SELECT id FROM items")
		a := mustPlan(ctx, db, sc, hcl)
		Expect(statements(a)).To(HaveLen(3))
		mustApply(ctx, db, a)
		Expect(mustApply(ctx, db, a).Outcome).To(Equal(engine.AlreadyApplied))
		mustExec(db, "CREATE VIEW external AS SELECT id FROM z")
		hcl = itemsHCL + viewHCL("external", "SELECT id FROM public.z") + viewHCL("z", "SELECT id + 1 AS id, label FROM items")
		a = mustPlan(ctx, db, sc, hcl)
		Expect(statements(a)).To(ConsistOf(HavePrefix(`CREATE OR REPLACE VIEW "public"."z"`)))
		mustApply(ctx, db, a)
		Expect(mustPlan(ctx, db, scope(engine.ScopeComplete), itemsHCL).Units).To(BeEmpty())
	})
	It("checks column names and types, view options and comments when adopting an existing view", func(ctx SpecContext) {
		mustExec(db, "CREATE TABLE items(id integer)", "CREATE VIEW active AS SELECT id AS item FROM items")
		_, err := planLive(ctx, db, sc, schema+viewHCL("active", "SELECT 1 AS x, 2 AS x"))
		Expect(err).To(MatchError(ContainSubstring(`column "x" specified more than once`)))
		hcl := schema + `
view "active" {
  schema = schema.public
  column "item" { type = integer }
  security { invoker = true }
  check_option = LOCAL
  comment = "owner's view"
  body = "SELECT id FROM items WHERE id > 0"
}`
		_, err = planLive(ctx, db, sc, strings.Replace(hcl, "integer", "text", 1))
		Expect(err).To(MatchError(ContainSubstring("declared text but SELECT returns integer")))
		a := mustPlan(ctx, db, sc, hcl)
		Expect(statements(a)[0]).To(HavePrefix("CREATE OR REPLACE VIEW"))
		mustApply(ctx, db, a)
		Expect(mustPlan(ctx, db, sc, hcl).Units).To(BeEmpty())
		mustExec(db, "CREATE OR REPLACE VIEW active AS SELECT id AS item FROM items WHERE id > 10")
		_, err = apply(ctx, db, a, 0)
		Expect(err).To(MatchError(ContainSubstring("changed since preview")))
	})
	It("uses the declaration across a retype, addition and drop, preserving the outside reader", func(ctx SpecContext) {
		mustExec(db, "CREATE TABLE items(id int NOT NULL, old text, label varchar(5) NOT NULL)", "INSERT INTO items VALUES(1,'old','new')", "CREATE VIEW v AS SELECT old AS value, label FROM items", "CREATE SCHEMA other", "CREATE VIEW other.reader AS SELECT value FROM v")
		mustExec(db, "CREATE VIEW public.reader AS SELECT label FROM v")
		_, err := planLive(ctx, db, sc, itemsHCL+viewHCL("v", "SELECT old AS value, label FROM public.items"))
		Expect(err).To(MatchError(ContainSubstring(`column "old" does not exist`)))
		hcl := itemsHCL + viewHCL("v", "SELECT upper(label) AS value, label FROM public.items")
		a := mustPlan(ctx, db, sc, hcl)
		mustApply(ctx, db, a)
		var value string
		Expect(db.QueryRow("SELECT value FROM other.reader").Scan(&value)).To(Succeed())
		Expect(value).To(Equal("NEW"))
		Expect(db.QueryRow("SELECT label FROM public.reader").Scan(&value)).To(Succeed())
		Expect(value).To(Equal("new"))
		Expect(mustPlan(ctx, db, sc, hcl).Units).To(BeEmpty())
		hcl = strings.Replace(itemsHCL, "\n}", "\n column \"added\" { type = text }\n}", 1) + viewHCL("v", "SELECT added AS value, label FROM items")
		mustExec(db, "DELETE FROM items")
		mustApply(ctx, db, mustPlan(ctx, db, sc, hcl))
		Expect(mustPlan(ctx, db, sc, hcl).Units).To(BeEmpty())
	})
	It("refuses an incompatible live reader before changing anything", func(ctx SpecContext) {
		mustExec(db, "CREATE VIEW v AS SELECT 3 AS id", "CREATE SCHEMA other", "CREATE VIEW other.reader AS SELECT id + 1 AS n FROM v")
		_, err := planLive(ctx, db, sc, schema+viewHCL("v", "SELECT 'hello'::text AS id"))
		Expect(err).To(MatchError(ContainSubstring("other.reader")))
		var n int
		Expect(db.QueryRow("SELECT n FROM other.reader").Scan(&n)).To(Succeed())
		Expect(n).To(Equal(4))
	})
	It("checks live SQL functions, owner and grants before and after a rebuild", func(ctx SpecContext) {
		role := newRole(db, "view_owner")
		mustExec(db, "CREATE VIEW scores AS SELECT 1 AS id, 2 AS score",
			"ALTER VIEW scores OWNER TO "+role, "GRANT SELECT ON scores TO PUBLIC",
			"CREATE FUNCTION total() RETURNS bigint LANGUAGE SQL RETURN (SELECT sum(score) FROM scores)",
			"CREATE VIEW report AS SELECT total() AS n")
		DeferCleanup(func() { mustExec(db, "DROP VIEW report", "DROP FUNCTION total()") })
		_, err := planLive(ctx, db, sc, schema+viewHCL("scores", "SELECT 1 AS id"))
		Expect(err).To(MatchError(ContainSubstring("public.total")))
		hcl := schema + viewHCL("scores", "SELECT 5 AS score, 1 AS id")
		a := mustPlan(ctx, db, sc, hcl)
		mustExec(db, "REVOKE SELECT ON scores FROM PUBLIC")
		_, err = apply(ctx, db, a, 0)
		Expect(err).To(MatchError(ContainSubstring("grants")))
		mustExec(db, "GRANT SELECT ON scores TO PUBLIC")
		mustApply(ctx, db, a)
		var ok bool
		Expect(db.QueryRow("SELECT n=5 AND pg_get_userbyid(relowner)=$1 FROM report, pg_class WHERE oid='scores'::regclass", role).Scan(&ok)).To(Succeed())
		Expect(ok).To(BeTrue())
		Expect(mustPlan(ctx, db, sc, hcl).Units).To(BeEmpty())
		// The HCL catalog has no return type for total(). Resolve it live.
		report := schema + viewHCL("report", "SELECT total() + 1 AS n")
		change := mustPlan(ctx, db, sc, report)
		Expect(statements(change)).To(ConsistOf(HavePrefix(`CREATE OR REPLACE VIEW "public"."report"`)))
		mustApply(ctx, db, change)
		Expect(mustPlan(ctx, db, sc, report).Units).To(BeEmpty())
	})
	It("orders forced declarations by the old graph on drop and the new graph on create", func(ctx SpecContext) {
		mustExec(db, "CREATE TABLE items(id int NOT NULL,label varchar(8) NOT NULL)",
			"CREATE VIEW a AS SELECT label::text AS label FROM items", "CREATE VIEW z AS SELECT label FROM a")
		hcl := itemsHCL + viewHCL("a", "SELECT label FROM z") + viewHCL("z", "SELECT upper(label) AS label FROM items")
		a := mustPlan(ctx, db, sc, hcl)
		Expect(statements(a)[:2]).To(Equal([]string{`DROP VIEW "public"."z"`, `DROP VIEW "public"."a"`}))
		mustApply(ctx, db, a)
		Expect(mustPlan(ctx, db, sc, hcl).Units).To(BeEmpty())
	})
	It("plans Gavel alone and keeps its live overview through Captain's incompatible edit", func(ctx SpecContext) {
		read := func(name string) string {
			b, err := os.ReadFile("../../../../testdata/postgres-views/" + name + ".sql") //nolint:gosec // pinned fixtures
			Expect(err).NotTo(HaveOccurred())
			return string(b)
		}
		mustExec(db, read("schema"))
		captain, gavel := schema, schema
		for _, name := range []string{
			"captain_session_transcript", "captain_session_turns", "captain_session_agents", "captain_session_plans",
			"captain_session_approvals", "captain_session_costs", "captain_session_events", "captain_session_overview_selections",
			"captain_session_overview_compute", "captain_session_overview", "captain_prompt_run_overview",
			"todo_issue_plan_revision_details", "todo_issue_runtime", "todo_issue_overview",
		} {
			source := read(name)
			header, body, ok := strings.Cut(source, "AS\n")
			Expect(ok).To(BeTrue())
			block := viewHCL(name, body)
			if strings.Contains(header, "security_barrier = true") {
				block = strings.Replace(block, " body =", " security { barrier = true }\n body =", 1)
			}
			if strings.HasPrefix(name, "todo_") {
				gavel += block
			} else {
				mustExec(db, source)
				captain += block
			}
		}
		mustApply(ctx, db, mustPlan(ctx, db, sc, gavel))
		Expect(mustPlan(ctx, db, sc, gavel).Units).To(BeEmpty())
		Expect(mustPlan(ctx, db, sc, captain).Units).To(BeEmpty())
		mustExec(db, "GRANT SELECT ON captain_session_overview TO PUBLIC", "COMMENT ON VIEW todo_issue_overview IS 'Gavel'")
		_, err := planLive(ctx, db, sc, strings.Replace(captain, "o.path, o.history_file, o.source_kind", "o.path, o.source_kind", 1))
		Expect(err).To(MatchError(ContainSubstring("public.todo_issue_overview")))
		edited := strings.Replace(captain, "o.source, o.provider", "o.provider, o.source", 1)
		a := mustPlan(ctx, db, sc, edited)
		Expect(a.Units).To(HaveLen(1))
		Expect(a.Units[0].Transactional).To(BeTrue())
		Expect(a.Units[0].Ops).To(HaveLen(4))
		Expect(a.Units[0].Ops[2].Object.Name).To(Equal("captain_session_overview"))
		Expect(a.Units[0].Ops[3].Object.Name).To(Equal("todo_issue_overview"))
		Expect(statements(a)[:2]).To(Equal([]string{`DROP VIEW "public"."todo_issue_overview"`, `DROP VIEW "public"."captain_session_overview"`}))
		Expect(strings.Join(statements(a), "\n")).NotTo(ContainSubstring("CASCADE"))
		mustApply(ctx, db, a)
		Expect(mustPlan(ctx, db, sc, edited).Units).To(BeEmpty())
		Expect(mustPlan(ctx, db, sc, gavel).Units).To(BeEmpty())
		var kept bool
		Expect(db.QueryRow(`SELECT obj_description('todo_issue_overview'::regclass)='Gavel' AND EXISTS (SELECT FROM information_schema.table_privileges WHERE table_name='captain_session_overview' AND grantee='PUBLIC' AND privilege_type='SELECT')`).Scan(&kept)).To(Succeed())
		Expect(kept).To(BeTrue())
		mustExec(db, "SELECT * FROM todo_issue_overview LIMIT 0")
	})
})
