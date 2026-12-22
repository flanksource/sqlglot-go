//go:build integration

package postgres_test

import (
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/flanksource/sqlglot-go/database/migrate/dialect/postgres"
	"github.com/flanksource/sqlglot-go/migrate"
	"github.com/flanksource/sqlglot-go/migrate/engine"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

const itemsHCL = `schema "public" {}
table "items" {
  schema = schema.public
  column "id" { type = integer }
  column "label" { type = text }
}`

const enumHCL = `schema "public" {}
enum "state" {
  schema = schema.public
  values = ["new", "done"]
}
table "jobs" {
  schema = schema.public
  column "id" { type = integer }
  column "state" { type = enum.state }
}`

var _ = Describe("PostgreSQL plans through the engine", func() {
	var db *sql.DB
	BeforeEach(func(ctx SpecContext) { db = openDB(ctx) })

	It("creates a table, adds a column, and re-plans to nothing", func(ctx SpecContext) {
		a := mustPlan(ctx, db, scope(engine.ScopeComplete), itemsHCL)
		Expect(statements(a)).To(Equal([]string{`CREATE TABLE "public"."items" ("id" integer NOT NULL, "label" text NOT NULL)`}))
		Expect(engine.Validate(a)).To(Succeed())
		Expect(mustApply(ctx, db, a).Outcome).To(Equal(engine.Applied))
		Expect(mustApply(ctx, db, a).Outcome).To(Equal(engine.AlreadyApplied))
		Expect(mustPlan(ctx, db, scope(engine.ScopeComplete), itemsHCL).Units).To(BeEmpty())

		mustExec(db, "INSERT INTO items VALUES (1, 'kept')")
		withNote := strings.Replace(itemsHCL, `  column "label" { type = text }`, "  column \"label\" { type = text }\n  column \"note\" {\n    type = text\n    null = true\n  }", 1)
		b := mustPlan(ctx, db, scope(engine.ScopeComplete), withNote)
		Expect(statements(b)).To(Equal([]string{`ALTER TABLE "public"."items" ADD COLUMN "note" text NULL`}))
		mustApply(ctx, db, b)
		var label string
		Expect(db.QueryRow("SELECT label FROM items").Scan(&label)).To(Succeed())
		Expect(label).To(Equal("kept"))
	})

	It("creates an enum before the table that uses it", func(ctx SpecContext) {
		a := mustPlan(ctx, db, scope(engine.ScopeComplete), enumHCL)
		Expect(statements(a)[0]).To(HavePrefix("CREATE TYPE"))
		mustApply(ctx, db, a)
		Expect(mustPlan(ctx, db, scope(engine.ScopeComplete), enumHCL).Units).To(BeEmpty())
	})

	DescribeTable("retypes a column under a dependent view and a view on that view",
		func(ctx SpecContext, mode engine.ScopeMode) {
			mustExec(db,
				"CREATE TABLE items (id integer NOT NULL, label varchar(20) NOT NULL)", "INSERT INTO items VALUES (1, 'one'), (2, 'two')",
				"CREATE VIEW item_labels AS SELECT id, label FROM items",
				"CREATE VIEW label_count AS SELECT count(*) AS n, count(label) AS labelled FROM item_labels",
				"GRANT SELECT ON item_labels TO PUBLIC", "COMMENT ON VIEW item_labels IS 'labels'")
			sc := scope(mode, "items")
			a := mustPlan(ctx, db, sc, itemsHCL)

			modify := changeID("modify", "column", "items", "label")
			rebuilds := map[string]string{}
			for _, c := range a.Changes {
				if c.Action == "rebuild" {
					Expect(c.Kind).To(Equal("view"))
					rebuilds[c.Object.Name] = c.Cause
				}
			}
			Expect(rebuilds).To(Equal(map[string]string{"item_labels": modify, "label_count": modify}))
			Expect(a.Dependents).To(HaveLen(2))
			Expect(a.Units).To(HaveLen(1))

			stmts := statements(a)
			at := func(prefix string) int {
				return slices.IndexFunc(stmts, func(s string) bool { return strings.HasPrefix(s, prefix) })
			}
			Expect(at(`DROP VIEW "public"."label_count"`)).To(BeNumerically("<", at(`DROP VIEW "public"."item_labels"`)))
			Expect(at(`DROP VIEW "public"."item_labels"`)).To(BeNumerically("<", at(`ALTER TABLE "public"."items"`)))
			Expect(at(`ALTER TABLE "public"."items"`)).To(BeNumerically("<", at(`CREATE VIEW "public"."item_labels"`)))
			Expect(at(`CREATE VIEW "public"."item_labels"`)).To(BeNumerically("<", at(`CREATE VIEW "public"."label_count"`)))

			Expect(mustApply(ctx, db, a).Outcome).To(Equal(engine.Applied))
			var n int
			var labelled int
			var typ string
			Expect(db.QueryRow("SELECT n, labelled FROM label_count").Scan(&n, &labelled)).To(Succeed())
			Expect([]int{n, labelled}).To(Equal([]int{2, 2}))
			Expect(db.QueryRow("SELECT data_type FROM information_schema.columns WHERE table_name = 'items' AND column_name = 'label'").Scan(&typ)).To(Succeed())
			Expect(typ).To(Equal("text"))
			var comment string
			var granted bool
			Expect(db.QueryRow("SELECT obj_description('item_labels'::regclass, 'pg_class'), has_table_privilege('public', 'item_labels', 'SELECT')").Scan(&comment, &granted)).To(Succeed())
			Expect(comment).To(Equal("labels"))
			Expect(granted).To(BeTrue())
			Expect(mustPlan(ctx, db, sc, itemsHCL).Units).To(BeEmpty())
		},
		Entry("complete scope", engine.ScopeComplete),
		Entry("declared scope, views outside it", engine.ScopeDeclared),
	)

	It("honours the lock timeout while another migration holds the lock", func(ctx SpecContext) {
		a := mustPlan(ctx, db, scope(engine.ScopeComplete), itemsHCL)
		tx, err := db.BeginTx(ctx, nil)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { _ = tx.Rollback() })
		_, err = tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(7561364747649)")
		Expect(err).NotTo(HaveOccurred())
		started := time.Now()
		_, err = apply(ctx, db, a, 100*time.Millisecond)
		Expect(err).To(MatchError(ContainSubstring("acquire migration lock")))
		Expect(time.Since(started)).To(BeNumerically("<", 5*time.Second))
		Expect(tx.Rollback()).To(Succeed())
		Expect(mustApply(ctx, db, a).Outcome).To(Equal(engine.Applied))
	})

	It("refuses objects one by one so an untouched function or view never blocks a plan, and keeps a table with a trigger", func(ctx SpecContext) {
		mustExec(db,
			"CREATE TABLE items (id integer NOT NULL, label text NOT NULL)", "CREATE TABLE audited (id integer NOT NULL)",
			"CREATE FUNCTION one() RETURNS integer LANGUAGE sql AS 'SELECT 1'",
			"CREATE FUNCTION audit() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NEW; END $$",
			"CREATE TRIGGER audited_log BEFORE INSERT ON audited FOR EACH ROW EXECUTE FUNCTION audit()",
			"CREATE VIEW item_ids AS SELECT id FROM items")
		insp, err := postgres.Dialect.Inspect(ctx, db, scope(engine.ScopeComplete))
		Expect(err).NotTo(HaveOccurred())
		refused := []string{}
		for _, r := range insp.Refusals {
			refused = append(refused, r.Object.Name)
		}
		Expect(refused).To(ConsistOf("one", "audit"))
		Expect(insp.Schema.Tables).To(HaveLen(2))
		Expect(insp.Schema.Definitions).To(ConsistOf(HaveField("Name", migrate.Name{Schema: "public", Name: "item_ids"})))

		withNote := strings.Replace(itemsHCL, `  column "label" { type = text }`, "  column \"label\" { type = text }\n  column \"note\" {\n    type = text\n    null = true\n  }", 1)
		a := mustPlan(ctx, db, scope(engine.ScopeDeclared, "items"), withNote)
		Expect(statements(a)).To(Equal([]string{`ALTER TABLE "public"."items" ADD COLUMN "note" text NULL`}))
	})

	It("creates tables with a foreign key, then changes the child alone while its parent is outside the declared scope", func(ctx SpecContext) {
		const family = `schema "public" {}
table "child" {
  schema = schema.public
  column "id" { type = integer }
  column "parent_id" { type = integer }
  primary_key {
    columns = [column.id]
  }
  foreign_key "child_parent_fk" {
    columns = [column.parent_id]
    ref_columns = [table.parent.column.id]
  }
}
table "parent" {
  schema = schema.public
  column "id" { type = integer }
  primary_key {
    columns = [column.id]
  }
}`
		mustApply(ctx, db, mustPlan(ctx, db, scope(engine.ScopeComplete), family))
		Expect(mustPlan(ctx, db, scope(engine.ScopeComplete), family).Units).To(BeEmpty())
		// The desired schema declares the whole family; the plan narrows it to the declared scope
		// while its native snapshot keeps the parent the foreign key names.
		withNote := desiredOf(strings.Replace(family, `  column "parent_id" { type = integer }`, "  column \"parent_id\" { type = integer }\n  column \"note\" {\n    type = text\n    null = true\n  }", 1))
		a, err := engine.PlanLive(ctx, db, engine.PlanLiveRequest{Dialect: postgres.Name, Scope: scope(engine.ScopeDeclared, "child"), Desired: withNote})
		Expect(err).NotTo(HaveOccurred())
		Expect(statements(a)).To(Equal([]string{`ALTER TABLE "public"."child" ADD COLUMN "note" text NULL`}))
		Expect(mustApply(ctx, db, a).Outcome).To(Equal(engine.Applied))
	})

	It("creates a parent before the foreign key that references it when a cycle elsewhere splits every foreign key out", func(ctx SpecContext) {
		const cyclic = `schema "public" {}
table "plans" {
  schema = schema.public
  column "id" { type = integer }
  column "revision_id" {
    type = integer
    null = true
  }
  primary_key { columns = [column.id] }
  foreign_key "plans_revision_id_fkey" {
    columns = [column.revision_id]
    ref_columns = [table.revisions.column.id]
  }
}
table "revisions" {
  schema = schema.public
  column "id" { type = integer }
  column "plan_id" { type = integer }
  primary_key { columns = [column.id] }
  foreign_key "revisions_plan_id_fkey" {
    columns = [column.plan_id]
    ref_columns = [table.plans.column.id]
  }
}
table "children" {
  schema = schema.public
  column "id" { type = integer }
  column "owner_id" { type = integer }
  primary_key { columns = [column.id] }
  foreign_key "children_owner_id_fkey" {
    columns = [column.owner_id]
    ref_columns = [table.owners.column.id]
  }
}
table "owners" {
  schema = schema.public
  column "id" { type = integer }
  primary_key { columns = [column.id] }
}`
		a := mustPlan(ctx, db, scope(engine.ScopeComplete), cyclic)
		Expect(mustApply(ctx, db, a).Outcome).To(Equal(engine.Applied))
		Expect(mustPlan(ctx, db, scope(engine.ScopeComplete), cyclic).Units).To(BeEmpty())
	})

	It("blocks a NOT NULL change while NULL values exist", func(ctx SpecContext) {
		mustExec(db, "CREATE TABLE items (id integer NOT NULL, label text)", "INSERT INTO items VALUES (1, NULL)")
		a := mustPlan(ctx, db, scope(engine.ScopeComplete), itemsHCL)
		var pre *engine.PreconditionError
		_, err := apply(ctx, db, a, 0)
		Expect(errors.As(err, &pre)).To(BeTrue(), "got %v", err)
		Expect(pre.Message).To(ContainSubstring("NULL"))
	})

	It("reports drift on a declared table that changed after the preview", func(ctx SpecContext) {
		mustExec(db, "CREATE TABLE items (id integer NOT NULL)")
		a := mustPlan(ctx, db, scope(engine.ScopeDeclared, "items"), itemsHCL)
		mustExec(db, "ALTER TABLE items ADD COLUMN intervening text")
		_, err := apply(ctx, db, a, 0)
		var drift *engine.DriftError
		Expect(errors.As(err, &drift)).To(BeTrue(), "got %v", err)
	})

	// Every run of the view's query leaves a row in runs.
	It("retypes under a materialized view without running its query, and leaves it empty", func(ctx SpecContext) {
		db := openDB(ctx)
		mustExec(db,
			"CREATE TABLE items (id integer NOT NULL, label varchar(20) NOT NULL)",
			"INSERT INTO items VALUES (1, 'one')",
			"CREATE TABLE runs (by text)",
			"CREATE FUNCTION ran() RETURNS boolean LANGUAGE sql VOLATILE AS 'INSERT INTO public.runs VALUES (current_user) RETURNING true'",
			"CREATE MATERIALIZED VIEW labels AS SELECT id, label FROM items WHERE (SELECT ran())",
			"CREATE UNIQUE INDEX labels_id ON labels (id)",
			"GRANT SELECT ON labels TO PUBLIC")
		mustApply(ctx, db, mustPlan(ctx, db, scope(engine.ScopeDeclared, "items"), itemsHCL))

		var runs, indexes int
		var populated, readable bool
		var labelType string
		Expect(db.QueryRow(`SELECT (SELECT count(*) FROM runs), (SELECT count(*) FROM pg_index WHERE indrelid = c.oid), c.relispopulated,
			has_table_privilege('public', c.oid, 'SELECT'), (SELECT format_type(atttypid, atttypmod) FROM pg_attribute WHERE attrelid = 'items'::regclass AND attname = 'label')
			FROM pg_class c WHERE c.oid = 'labels'::regclass`).Scan(&runs, &indexes, &populated, &readable, &labelType)).To(Succeed())
		Expect(labelType).To(Equal("text"))
		Expect(runs).To(Equal(1), "only the setup filled the view")
		Expect(populated).To(BeFalse())
		Expect(indexes).To(Equal(1))
		Expect(readable).To(BeTrue())
	})

	It("retypes under a view and brings back what is attached to it", func(ctx SpecContext) {
		db := openDB(ctx)
		mustExec(db,
			"CREATE TABLE items (id integer NOT NULL, label varchar(20) NOT NULL)",
			"CREATE VIEW labels AS SELECT id, label FROM items",
			`GRANT SELECT (label), UPDATE (label) ON labels TO PUBLIC`,
			"COMMENT ON COLUMN labels.label IS 'what''s shown'",
			"ALTER VIEW labels ALTER COLUMN label SET DEFAULT 'none'",
			"CREATE RULE no_delete AS ON DELETE TO labels DO INSTEAD NOTHING",
			"COMMENT ON RULE no_delete ON labels IS 'kept'",
			"CREATE FUNCTION add_label() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN INSERT INTO items VALUES (NEW.id, NEW.label); RETURN NEW; END $$",
			"CREATE TRIGGER add_label INSTEAD OF INSERT ON labels FOR EACH ROW EXECUTE FUNCTION add_label()")
		mustApply(ctx, db, mustPlan(ctx, db, scope(engine.ScopeDeclared, "items"), itemsHCL))

		mustExec(db, "INSERT INTO labels (id) VALUES (1)", "DELETE FROM labels")
		var label, comment, ruleComment string
		var selects, updates bool
		Expect(db.QueryRow("SELECT label FROM items").Scan(&label)).To(Succeed(), "the trigger inserted the row and the rule kept it")
		Expect(label).To(Equal("none"))
		Expect(db.QueryRow(`SELECT col_description('labels'::regclass, 2), (SELECT obj_description(oid, 'pg_rewrite') FROM pg_rewrite WHERE rulename = 'no_delete'),
			has_column_privilege('public', 'labels', 'label', 'SELECT'), has_column_privilege('public', 'labels', 'label', 'UPDATE')`).Scan(&comment, &ruleComment, &selects, &updates)).To(Succeed())
		Expect(comment).To(Equal("what's shown"))
		Expect(ruleComment).To(Equal("kept"))
		Expect([]bool{selects, updates}).To(Equal([]bool{true, true}))
	})

	It("retypes under a view whose rule compares the column, because the cast it printed became redundant", func(ctx SpecContext) {
		db := openDB(ctx)
		mustExec(db,
			"CREATE TABLE items (id integer NOT NULL, label varchar(20) NOT NULL)", "INSERT INTO items VALUES (1, 'one'), (2, 'two')",
			"CREATE VIEW labels AS SELECT id, label FROM items",
			"CREATE RULE rename AS ON UPDATE TO labels DO INSTEAD (UPDATE items SET id = NEW.id WHERE items.label = OLD.label; UPDATE items SET label = 'é;\n(' WHERE items.label = 'two')",
			"COMMENT ON RULE rename ON labels IS 'kept; too'")
		rule := func() (text string) {
			Expect(db.QueryRow("SELECT pg_get_ruledef(oid) FROM pg_rewrite WHERE rulename = 'rename'").Scan(&text)).To(Succeed())
			return text
		}
		before := rule()
		Expect(before).To(ContainSubstring("(items.label)::text"))

		a := mustPlan(ctx, db, scope(engine.ScopeDeclared, "items"), itemsHCL)
		Expect(mustApply(ctx, db, a).Outcome).To(Equal(engine.Applied))
		Expect(rule()).NotTo(Equal(before), "the stored text really changed")
		mustExec(db, "UPDATE labels SET id = 10 WHERE id = 1")
		var id int
		Expect(db.QueryRow("SELECT id FROM items WHERE label = 'one'").Scan(&id)).To(Succeed())
		Expect(id).To(Equal(10), "the rule still rewrites the update")

		mustExec(db, "DROP RULE rename ON labels")
		_, err := apply(ctx, db, a, 0)
		var partial *engine.PartialError
		Expect(errors.As(err, &partial)).To(BeTrue(), "a missing rule is still reported, got %v", err)
	})

	// The two views share a name, so only their schemas tell which reads which.
	It("retypes under views of other schemas", func(ctx SpecContext) {
		db := openDB(ctx)
		mustExec(db,
			"CREATE TABLE items (id integer NOT NULL, label varchar(20) NOT NULL)", "INSERT INTO items VALUES (1, 'one')",
			"CREATE SCHEMA host",
			"CREATE VIEW labels AS SELECT id, label FROM items",
			"CREATE VIEW host.labels AS SELECT label FROM public.labels",
			"CREATE VIEW host.top AS SELECT max(label) AS top FROM host.labels")
		a := mustPlan(ctx, db, scope(engine.ScopeDeclared, "items"), itemsHCL)
		Expect(statements(a)).To(ContainElement(`DROP VIEW "host"."labels"`))
		mustApply(ctx, db, a)

		var top, labelType string
		Expect(db.QueryRow(`SELECT top, (SELECT format_type(atttypid, atttypmod) FROM pg_attribute WHERE attrelid = 'host.labels'::regclass AND attname = 'label') FROM host.top`).Scan(&top, &labelType)).To(Succeed())
		Expect([]string{top, labelType}).To(Equal([]string{"one", "text"}))
	})

	It("retypes under functions and brings back who may execute them", func(ctx SpecContext) {
		db := openDB(ctx)
		mustExec(db,
			"CREATE TABLE items (id integer NOT NULL, label varchar(20) NOT NULL)", "INSERT INTO items VALUES (1, 'one')",
			"CREATE SCHEMA host",
			"CREATE VIEW labels AS SELECT id, label FROM items",
			"CREATE FUNCTION host.find(wanted integer) RETURNS SETOF public.labels LANGUAGE sql AS 'SELECT * FROM public.labels WHERE id = wanted'",
			"COMMENT ON FUNCTION host.find(integer) IS 'what''s found'",
			// Retyping makes the casts PostgreSQL stored in these two bodies redundant.
			"CREATE FUNCTION label_of(item integer) RETURNS text LANGUAGE sql BEGIN ATOMIC SELECT label || '?' FROM items WHERE id = item; END",
			"CREATE FUNCTION first_label() RETURNS text LANGUAGE sql RETURN (SELECT label || '!' FROM items ORDER BY id LIMIT 1)",
			"REVOKE EXECUTE ON FUNCTION label_of(integer) FROM PUBLIC",
			"CREATE VIEW host.top AS SELECT f.label, public.label_of(f.id) AS again, public.first_label() AS first FROM host.find(1) f",
			// From here everyone may execute a new function in public, and not in host: the reverse of these.
			"ALTER DEFAULT PRIVILEGES REVOKE EXECUTE ON FUNCTIONS FROM PUBLIC",
			"ALTER DEFAULT PRIVILEGES IN SCHEMA public GRANT EXECUTE ON FUNCTIONS TO PUBLIC")
		mustApply(ctx, db, mustPlan(ctx, db, scope(engine.ScopeDeclared, "items"), itemsHCL))

		var label, again, first, comment string
		Expect(db.QueryRow("SELECT label, again, first, obj_description('host.find(integer)'::regprocedure, 'pg_proc') FROM host.top").Scan(&label, &again, &first, &comment)).To(Succeed())
		Expect([]string{label, again, first, comment}).To(Equal([]string{"one", "one?", "one!", "what's found"}))
		var find, labelOf bool
		Expect(db.QueryRow("SELECT has_function_privilege('public', 'host.find(integer)', 'EXECUTE'), has_function_privilege('public', 'label_of(integer)', 'EXECUTE')").Scan(&find, &labelOf)).To(Succeed())
		Expect([]bool{find, labelOf}).To(Equal([]bool{true, false}))
	})

	const labelOf = "CREATE OR REPLACE FUNCTION label_of(item integer) RETURNS text LANGUAGE sql BEGIN ATOMIC SELECT label || '%s' FROM items WHERE id = item; END"

	DescribeTable("refuses a plan whose views or functions changed after it was made", func(ctx SpecContext, change, named string) {
		db := openDB(ctx)
		mustExec(db,
			"CREATE TABLE items (id integer NOT NULL, label varchar(20) NOT NULL)",
			"CREATE SCHEMA host",
			"CREATE VIEW labels AS SELECT id, label FROM items",
			"CREATE VIEW host.top AS SELECT label FROM public.labels",
			fmt.Sprintf(labelOf, "?"),
			"CREATE FUNCTION title(l labels) RETURNS text LANGUAGE sql AS 'SELECT ''old'''")
		a := mustPlan(ctx, db, scope(engine.ScopeDeclared, "items"), itemsHCL)
		mustExec(db, change)
		_, err := apply(ctx, db, a, 0)
		var drift *engine.DriftError
		Expect(errors.As(err, &drift)).To(BeTrue(), "got %v", err)
		Expect(drift.Dependents).To(HaveLen(1))
		Expect(err).To(MatchError(ContainSubstring("changed or dropped since preview: " + named + "; plan again")))
		mustApply(ctx, db, mustPlan(ctx, db, scope(engine.ScopeDeclared, "items"), itemsHCL))
	},
		Entry("parsed function body", fmt.Sprintf(labelOf, "!"), "function public.label_of(item integer)"),
		Entry("string function body", "CREATE OR REPLACE FUNCTION title(l labels) RETURNS text LANGUAGE sql AS 'SELECT ''new'''", "function public.title(l public.labels)"),
		Entry("function grant", "REVOKE EXECUTE ON FUNCTION label_of(integer) FROM PUBLIC", "function public.label_of(item integer)"),
		Entry("dropped function", "DROP FUNCTION title(labels)", "function public.title(l public.labels)"),
		Entry("view query", "CREATE OR REPLACE VIEW labels AS SELECT id, label FROM items WHERE id > 0", "view public.labels"),
		Entry("view of another schema", "CREATE OR REPLACE VIEW host.top AS SELECT label FROM public.labels WHERE id > 0", "view host.top"),
	)

	It("retypes under functions whose string bodies do not resolve while they are re-created", func(ctx SpecContext) {
		db := openDB(ctx)
		db.SetMaxOpenConns(1)
		mustExec(db,
			"CREATE TABLE items (id integer NOT NULL, label varchar(20) NOT NULL)", "INSERT INTO items VALUES (1, 'one')",
			"CREATE SCHEMA host", "CREATE TABLE host.prefs (id integer)", "INSERT INTO host.prefs VALUES (1)",
			"CREATE VIEW labels AS SELECT id, label FROM items",
			"CREATE VIEW zz AS SELECT label FROM items",
			"SET search_path = host, public",
			"CREATE FUNCTION host.preferred() RETURNS SETOF labels LANGUAGE sql AS 'SELECT l.* FROM labels l JOIN prefs USING (id)'",
			"CREATE FUNCTION host.twice() RETURNS SETOF labels LANGUAGE sql AS 'SELECT l.* FROM labels l JOIN zz USING (label)'",
			"SET search_path = public")
		mustApply(ctx, db, mustPlan(ctx, db, scope(engine.ScopeDeclared, "items"), itemsHCL))

		var path, bodies string
		Expect(db.QueryRow("SELECT current_setting('search_path'), current_setting('check_function_bodies')").Scan(&path, &bodies)).To(Succeed())
		Expect([]string{path, bodies}).To(Equal([]string{"public", "on"}), "the session keeps its own settings")
		mustExec(db, "SET search_path = host, public")
		var preferred, twice string
		Expect(db.QueryRow("SELECT (SELECT label FROM preferred()), (SELECT label FROM twice())").Scan(&preferred, &twice)).To(Succeed())
		Expect([]string{preferred, twice}).To(Equal([]string{"one", "one"}))
	})

	It("still reports a retype as applied from another search_path and with other default privileges", func(ctx SpecContext) {
		db := openDB(ctx)
		db.SetMaxOpenConns(1)
		reader := newRole(db, "reader")
		mustExec(db,
			"CREATE TABLE items (id integer NOT NULL, label varchar(20) NOT NULL)",
			"CREATE SCHEMA host",
			"CREATE VIEW labels AS SELECT id, label FROM items",
			fmt.Sprintf(labelOf, "?"),
			"CREATE FUNCTION title(l labels) RETURNS text LANGUAGE sql AS 'SELECT ''x'''")
		a := mustPlan(ctx, db, scope(engine.ScopeDeclared, "items"), itemsHCL)
		mustExec(db, "SET search_path = host")
		states, err := engine.Check(ctx, db, a)
		Expect(err).NotTo(HaveOccurred())
		Expect(states).To(HaveKeyWithValue(a.Units[0].ID, engine.UnitPending))
		Expect(mustApply(ctx, db, a).Outcome).To(Equal(engine.Applied))

		mustExec(db, "SET search_path = public", "ALTER DEFAULT PRIVILEGES GRANT EXECUTE ON FUNCTIONS TO "+reader)
		Expect(mustApply(ctx, db, a).Outcome).To(Equal(engine.AlreadyApplied))
		mustExec(db, "GRANT EXECUTE ON FUNCTION title(labels) TO "+reader)
		_, err = engine.Check(ctx, db, a)
		var partial *engine.PartialError
		Expect(errors.As(err, &partial)).To(BeTrue(), "a changed grant is still reported, got %v", err)
	})

	It("retypes under functions the owner may not execute or that two roles granted", func(ctx SpecContext) {
		db := openDB(ctx)
		db.SetMaxOpenConns(1)
		granter, reader, owner := newRole(db, "granter"), newRole(db, "reader"), newRole(db, "owner")
		mustExec(db,
			"CREATE TABLE items (id integer NOT NULL, label varchar(20) NOT NULL)",
			"CREATE VIEW labels AS SELECT id, label FROM items",
			fmt.Sprintf(labelOf, "?"),
			"GRANT EXECUTE ON FUNCTION label_of(integer) TO "+granter+" WITH GRANT OPTION",
			"GRANT EXECUTE ON FUNCTION label_of(integer) TO "+reader,
			"SET ROLE "+granter, "GRANT EXECUTE ON FUNCTION label_of(integer) TO "+reader, "RESET ROLE",
			"CREATE FUNCTION title(l labels) RETURNS text LANGUAGE sql AS 'SELECT ''x'''",
			"ALTER FUNCTION title(labels) OWNER TO "+owner,
			"REVOKE ALL ON FUNCTION title(labels) FROM PUBLIC, "+owner)
		mustApply(ctx, db, mustPlan(ctx, db, scope(engine.ScopeDeclared, "items"), itemsHCL))

		var reads, grants, owns bool
		Expect(db.QueryRow(`SELECT has_function_privilege($1, 'label_of(integer)', 'EXECUTE'), has_function_privilege($2, 'label_of(integer)', 'EXECUTE WITH GRANT OPTION'),
			has_function_privilege($3, 'title(labels)', 'EXECUTE')`, reader, granter, owner).Scan(&reads, &grants, &owns)).To(Succeed())
		Expect([]bool{reads, grants, owns}).To(Equal([]bool{true, true, false}))
	})

	It("refuses to retype under a function that something it cannot re-create uses", func(ctx SpecContext) {
		db := openDB(ctx)
		mustExec(db,
			"CREATE TABLE items (id integer NOT NULL, label varchar(20) NOT NULL)",
			"CREATE FUNCTION label_of(item integer) RETURNS text LANGUAGE sql BEGIN ATOMIC SELECT label FROM items WHERE id = item; END",
			"CREATE TABLE picks (item integer, CONSTRAINT labelled CHECK (label_of(item) <> ''))")
		_, err := planLive(ctx, db, scope(engine.ScopeDeclared, "items"), itemsHCL)
		Expect(err).To(MatchError(ContainSubstring("constraint labelled on table public.picks uses function public.label_of(item integer)")))
	})

	It("retypes under a view whose stored text changes with the type, because the cast it printed became redundant", func(ctx SpecContext) {
		mustExec(db,
			"CREATE TABLE items (id integer NOT NULL, label varchar(20) NOT NULL)", "INSERT INTO items VALUES (1, 'one'), (2, 'two')",
			"CREATE VIEW item_labels AS SELECT id, label FROM items",
			"CREATE VIEW label_top AS SELECT max(label) AS top FROM item_labels")
		var before string
		Expect(db.QueryRow("SELECT pg_get_viewdef('label_top'::regclass, true)").Scan(&before)).To(Succeed())
		Expect(before).To(ContainSubstring("label::text"))

		a := mustPlan(ctx, db, scope(engine.ScopeComplete), itemsHCL)
		Expect(mustApply(ctx, db, a).Outcome).To(Equal(engine.Applied))

		var after, top string
		Expect(db.QueryRow("SELECT pg_get_viewdef('label_top'::regclass, true)").Scan(&after)).To(Succeed())
		Expect(after).NotTo(Equal(before), "the stored text really changed")
		Expect(db.QueryRow("SELECT top FROM label_top").Scan(&top)).To(Succeed())
		Expect(top).To(Equal("two"))
		Expect(mustPlan(ctx, db, scope(engine.ScopeComplete), itemsHCL).Units).To(BeEmpty())
	})
})
