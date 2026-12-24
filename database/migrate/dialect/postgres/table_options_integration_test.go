//go:build integration

package postgres_test

import (
	"encoding/json"
	"strings"

	"github.com/flanksource/sqlglot-go/database/migrate/dialect"
	"github.com/flanksource/sqlglot-go/database/migrate/dialect/postgres"
	"github.com/flanksource/sqlglot-go/migrate/engine"
	"github.com/lib/pq"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("PostgreSQL table properties", func() {
	const storage = `unlogged = true
  storage_params {
    fillfactor = 75
    autovacuum_enabled = false
    autovacuum_vacuum_scale_factor = 0.05
  }`
	const timing = `deferrable = INITIALLY_DEFERRED`
	const family = `schema "public" {}
table "parent" {
  schema = schema.public
  column "id" { type = integer }
  primary_key { columns = [column.id] }
}
table "child" {
  schema = schema.public
  ` + storage + `
  column "parent_id" { type = integer }
  foreign_key "child_parent_fk" {
    columns = [column.parent_id]
    ref_columns = [table.parent.column.id]
    ` + timing + `
  }
}`

	It("creates, repairs and resets declared settings without losing rows or script settings", func(ctx SpecContext) {
		db := openDB(ctx)
		plan := func(hcl string) engine.Artifact { return mustPlan(ctx, db, scope(engine.ScopeComplete), hcl) }
		check := func(hcl, persistence string, deferrable, deferred bool, options ...string) {
			GinkgoHelper()
			var p string
			var d, initially bool
			var opts pq.StringArray
			Expect(db.QueryRowContext(ctx, `SELECT relpersistence, reloptions, condeferrable, condeferred
                FROM pg_class JOIN pg_constraint ON conrelid = pg_class.oid
                WHERE conrelid = 'child'::regclass AND conname = 'child_parent_fk'`).Scan(&p, &opts, &d, &initially)).To(Succeed())
			Expect(p).To(Equal(persistence))
			Expect(opts).To(ConsistOf(options))
			Expect(d).To(Equal(deferrable))
			Expect(initially).To(Equal(deferred))
			Expect(plan(hcl).Units).To(BeEmpty())
		}
		mustApply(ctx, db, plan(family))
		opts := []string{"fillfactor=75", "autovacuum_enabled=false", "autovacuum_vacuum_scale_factor=0.05"}
		check(family, "u", true, true, opts...)
		mustExec(db, "INSERT INTO parent VALUES (42)", "INSERT INTO child VALUES (42)",
			"ALTER TABLE child SET LOGGED",
			"ALTER TABLE child SET (fillfactor=90, autovacuum_enabled=true, autovacuum_vacuum_threshold=123)",
			"ALTER TABLE child ALTER CONSTRAINT child_parent_fk NOT DEFERRABLE")
		repair := plan(family)
		Expect(repair.Warnings).To(ContainElement(MatchRegexp(`(?i)rewrit`)))
		mustApply(ctx, db, repair)
		const script = "autovacuum_vacuum_threshold=123"
		opts = append(opts, script)
		check(family, "u", true, true, opts...)

		// A script owns the omitted settings. The planner may still add a column.
		omitted := strings.NewReplacer(storage, "column \"note\" {\n    type = text\n    null = true\n  }", timing, "").Replace(family)
		mustApply(ctx, db, plan(omitted))
		check(omitted, "u", true, true, opts...)

		// Changing the action forces Atlas to recreate the key during the retype.
		wide := strings.NewReplacer(`"parent_id" { type = integer`, `"parent_id" { type = bigint`, timing, "on_delete = CASCADE\n    "+timing).Replace(family)
		retyped := plan(wide)
		Expect(strings.Join(statements(retyped), " ")).To(ContainSubstring(`ADD CONSTRAINT "child_parent_fk"`))
		mustApply(ctx, db, retyped)
		check(wide, "u", true, true, opts...)
		var typ string
		Expect(db.QueryRowContext(ctx, "SELECT pg_typeof(parent_id)::text FROM child").Scan(&typ)).To(Succeed())
		Expect(typ).To(Equal("bigint"))

		reset := strings.NewReplacer("unlogged = true", "unlogged = false", "75", "null", "enabled = false", "enabled = null",
			"0.05", "null", "INITIALLY_DEFERRED", "INITIALLY_IMMEDIATE").Replace(wide)
		data, err := json.Marshal(plan(reset))
		Expect(err).NotTo(HaveOccurred())
		var saved engine.Artifact
		Expect(json.Unmarshal(data, &saved)).To(Succeed())
		Expect(engine.Validate(saved)).To(Succeed())
		mustApply(ctx, db, saved)
		check(reset, "p", true, false, script)
		fixed := strings.Replace(reset, "INITIALLY_IMMEDIATE", "NOT_DEFERRABLE", 1)
		mustApply(ctx, db, plan(fixed))
		check(fixed, "p", false, false, script)
		var id int
		Expect(db.QueryRowContext(ctx, "SELECT parent_id FROM child").Scan(&id)).To(Succeed())
		Expect(id).To(Equal(42))
	})

	It("checks saved plans against managed options including an absent baseline", func(ctx SpecContext) {
		db := openDB(ctx)
		plan := func(hcl string) engine.Artifact { return mustPlan(ctx, db, scope(engine.ScopeComplete), hcl) }
		mustApply(ctx, db, plan(strings.Replace(family, storage, "", 1)))
		a := plan(family)
		mustExec(db, "ALTER TABLE child SET (autovacuum_analyze_threshold=21)")
		states, err := engine.Check(ctx, db, a)
		Expect(err).NotTo(HaveOccurred())
		Expect(states[a.Units[0].ID]).To(Equal(engine.UnitPending))
		mustExec(db, "ALTER TABLE child SET (fillfactor=80)")
		_, err = engine.Check(ctx, db, a)
		Expect(err).To(BeAssignableToTypeOf(&engine.DriftError{}))
	})

	It("rejects each PostgreSQL property on SQLite and SQL Server", func() {
		for _, name := range []string{"sqlite", "sqlserver"} {
			for _, attr := range []string{"unlogged = false", "storage_params { fillfactor = 80 }", "foreign_key \"fk\" { deferrable = INITIALLY_DEFERRED }"} {
				_, err := dialect.DesiredFromHCL(name, "table \"t\" {\n"+attr+"\n}")
				Expect(err).To(MatchError(ContainSubstring("only supported by postgres")))
			}
		}
	})

	DescribeTable("rejects invalid HCL", func(from, to string) {
		_, err := postgres.SchemaFromHCL(strings.Replace(family, from, to, 1))
		Expect(err).To(HaveOccurred())
	},
		Entry("non-boolean persistence", "unlogged = true", "unlogged = 2"),
		Entry("out-of-range fillfactor", "75", "101"),
		Entry("unsupported parameter", "fillfactor", "unknown_param"),
		Entry("invalid autovacuum value", "enabled = false", `enabled = "sometimes"`),
		Entry("unknown timing", timing, "deferrable = SOMETIMES"),
	)
})
