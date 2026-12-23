package workflow

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/flanksource/clicky"
	"github.com/flanksource/clicky/task"
	"github.com/flanksource/sqlglot-go/database/migrate/dialect"
	"github.com/flanksource/sqlglot-go/internal/tablescope"
	"github.com/flanksource/sqlglot-go/migrate"
	"github.com/flanksource/sqlglot-go/migrate/engine"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	_ "modernc.org/sqlite"
)

func TestWorkflow(t *testing.T) { RegisterFailHandler(Fail); RunSpecs(t, "Migration workflow") }

const itemsHCL = "schema \"main\" {}\ntable \"items\" {\n schema = schema.main\n column \"id\" { type = integer }\n}"

const parentChildHCL = `schema "main" {}
table "parents" {
  schema = schema.main
  column "id" { type = integer }
  primary_key { columns = [column.id] }
}
table "children" {
  schema = schema.main
  column "id" { type = integer }
  column "parent_id" { type = integer }
  foreign_key "fk_parent" {
    columns = [column.parent_id]
    ref_columns = [table.parents.column.id]
  }
}
`

func openSQLite(path string) *sql.DB {
	GinkgoHelper()
	db, err := sql.Open("sqlite", path)
	Expect(err).NotTo(HaveOccurred())
	Expect(db.Ping()).To(Succeed())
	DeferCleanup(db.Close)
	return db
}

var _ = Describe("content-backed migration workflow", func() {
	var db *sql.DB
	BeforeEach(func() { db = openSQLite(filepath.Join(GinkgoT().TempDir(), "target.db")) })

	It("refuses PostgreSQL argument defaults before selecting tables or inspecting a desired schema", func() {
		hcl := strings.ReplaceAll(itemsHCL, "main", "public") + `
function "answer" {
  schema = schema.public
  lang = SQL
  arg {
    type = integer
    default = 42
  }
  return = integer
  body = "SELECT 42"
}
view "answers" {
  schema = schema.public
  body = "SELECT public.answer() AS value"
}`
		s, err := dialect.DesiredFromHCL("postgres", hcl)
		Expect(err).NotTo(HaveOccurred())
		data, err := json.Marshal(dialect.Snapshot{Dialect: "postgres", Schemas: []string{"public"}, Schema: s})
		Expect(err).NotTo(HaveOccurred())
		picker := tablescope.WithPicker(context.Background(), func(context.Context, tablescope.Prompt) (tablescope.Choice, error) {
			Fail("the table picker must not open for a function declaration")
			return tablescope.Choice{}, nil
		})
		for _, source := range []Source{{Kind: "hcl", Content: hcl}, {Kind: "snapshot", Content: string(data)}} {
			for _, ctx := range []context.Context{picker, context.Background()} {
				_, err := Plan(ctx, nil, Options{Dialect: "postgres", Schema: "public", Source: source})
				Expect(err).To(MatchError(ContainSubstring("argument defaults")))
			}
		}
	})

	It("applies a saved table selection without dropping other tables", func() {
		_, err := db.Exec("CREATE TABLE excluded (id INTEGER PRIMARY KEY); INSERT INTO excluded VALUES (1);")
		Expect(err).NotTo(HaveOccurred())
		selected := migrate.Name{Schema: "main", Name: "items"}
		var candidates []tablescope.Candidate
		ctx := tablescope.WithPicker(context.Background(), func(_ context.Context, prompt tablescope.Prompt) (tablescope.Choice, error) {
			candidates = prompt.Tables
			return tablescope.Choice{Tables: []migrate.Name{selected}}, nil
		})
		plan, err := Plan(ctx, db, Options{Dialect: "sqlite", Schema: "main", Source: Source{Kind: "hcl", Content: itemsHCL}})
		Expect(err).NotTo(HaveOccurred())
		Expect(candidates).To(Equal([]tablescope.Candidate{{Name: selected}}))
		Expect(plan.Scope).To(Equal(&engine.Scope{Mode: engine.ScopeDeclared, Schemas: []string{"main"}, Objects: []migrate.Name{selected}}))
		_, err = Apply(context.Background(), db, ApplyOptions{Dialect: "sqlite", Schema: "main", Artifact: plan.Original, Acks: plan.Acks, LockTimeout: time.Second})
		Expect(err).NotTo(HaveOccurred())
		var rows int
		Expect(db.QueryRow("SELECT count(*) FROM excluded").Scan(&rows)).To(Succeed())
		Expect(rows).To(Equal(1))
	})

	It("uses an existing parent as read-only context for a selected child", func() {
		_, err := db.Exec("CREATE TABLE parents (id integer PRIMARY KEY, live_only text); INSERT INTO parents VALUES (1, 'keep');")
		Expect(err).NotTo(HaveOccurred())
		child := migrate.Name{Schema: "main", Name: "children"}
		parent := migrate.Name{Schema: "main", Name: "parents"}
		ctx := tablescope.WithPicker(context.Background(), func(_ context.Context, prompt tablescope.Prompt) (tablescope.Choice, error) {
			Expect(prompt.Problem).To(BeEmpty())
			return tablescope.Choice{Tables: []migrate.Name{child}}, nil
		})
		plan, err := Plan(ctx, db, Options{Dialect: "sqlite", Schema: "main", Source: Source{Kind: "hcl", Content: parentChildHCL}})
		Expect(err).NotTo(HaveOccurred())
		Expect(plan.Scope.Objects).To(Equal([]migrate.Name{child}))
		var artifact engine.Artifact
		Expect(json.Unmarshal(plan.Artifact, &artifact)).To(Succeed())
		Expect(artifact.Context).To(Equal([]migrate.Name{parent}))
		Expect(plan.SQL).To(ContainSubstring("REFERENCES `parents`"))
		_, err = Apply(context.Background(), db, ApplyOptions{Dialect: "sqlite", Schema: "main", Artifact: plan.Original, Acks: plan.Acks, LockTimeout: time.Second})
		Expect(err).NotTo(HaveOccurred())
		var liveValue string
		Expect(db.QueryRow("SELECT live_only FROM parents WHERE id = 1").Scan(&liveValue)).To(Succeed())
		Expect(liveValue).To(Equal("keep"))
	})

	It("refuses a saved child plan if its excluded parent disappeared after review", func() {
		_, err := db.Exec("CREATE TABLE parents (id integer PRIMARY KEY)")
		Expect(err).NotTo(HaveOccurred())
		child := migrate.Name{Schema: "main", Name: "children"}
		ctx := tablescope.WithPicker(context.Background(), func(context.Context, tablescope.Prompt) (tablescope.Choice, error) {
			return tablescope.Choice{Tables: []migrate.Name{child}}, nil
		})
		plan, err := Plan(ctx, db, Options{Dialect: "sqlite", Schema: "main", Source: Source{Kind: "hcl", Content: parentChildHCL}})
		Expect(err).NotTo(HaveOccurred())
		_, err = db.Exec("DROP TABLE parents")
		Expect(err).NotTo(HaveOccurred())
		_, err = Apply(context.Background(), db, ApplyOptions{Dialect: "sqlite", Schema: "main", Artifact: plan.Original, Acks: plan.Acks, LockTimeout: time.Second})
		Expect(err).To(MatchError(ContainSubstring("main.parents: the referenced table is missing on the target")))
		var count int
		Expect(db.QueryRow("SELECT count(*) FROM sqlite_schema WHERE name = 'children'").Scan(&count)).To(Succeed())
		Expect(count).To(BeZero())
	})

	DescribeTable("returns to the table picker when the selected child's foreign key lacks a dependency",
		func(createParent, problem string) {
			if createParent != "" {
				_, err := db.Exec(createParent)
				Expect(err).NotTo(HaveOccurred())
			}
			child := migrate.Name{Schema: "main", Name: "children"}
			parent := migrate.Name{Schema: "main", Name: "parents"}
			var problems []string
			ctx := tablescope.WithPicker(context.Background(), func(_ context.Context, prompt tablescope.Prompt) (tablescope.Choice, error) {
				problems = append(problems, prompt.Problem)
				if len(problems) == 1 {
					return tablescope.Choice{Tables: []migrate.Name{child}}, nil
				}
				Expect(problems).To(HaveLen(2))
				return tablescope.Choice{Tables: []migrate.Name{child, parent}}, nil
			})
			plan, err := Plan(ctx, db, Options{Dialect: "sqlite", Schema: "main", Source: Source{Kind: "hcl", Content: parentChildHCL}})
			Expect(err).NotTo(HaveOccurred())
			Expect(problems).To(HaveLen(2))
			Expect(problems[1]).To(And(ContainSubstring("main.parents"), ContainSubstring(problem)))
			Expect(plan.Scope.Objects).To(Equal([]migrate.Name{child, parent}))
		},
		Entry("missing table", "", "missing on the target"),
		Entry("missing unique key", "CREATE TABLE parents (id integer)", "requires a unique key"),
	)

	It("plans a selected bundle table without deployment scripts", func() {
		selected := migrate.Name{Schema: "main", Name: "items"}
		source := Source{Kind: "bundle", Files: []File{
			{Path: "schema.hcl", Content: strings.ReplaceAll(itemsHCL, "main", "public")},
			{Path: "pre.sql", Content: "-- phase: pre\nCREATE TABLE script_created (id integer)"},
		}}
		opts := Options{Dialect: "sqlite", Schema: "main", Source: source}
		ctx := tablescope.WithPicker(context.Background(), func(_ context.Context, prompt tablescope.Prompt) (tablescope.Choice, error) {
			Expect(prompt.Tables).To(Equal([]tablescope.Candidate{{Name: selected}}))
			return tablescope.Choice{Tables: []migrate.Name{selected}}, nil
		})
		plan, err := Plan(ctx, db, opts)
		Expect(err).NotTo(HaveOccurred())
		Expect(plan.Applicable).To(BeTrue())
		Expect(plan.Scope.Objects).To(Equal([]migrate.Name{selected}))
		Expect(plan.SQL).To(ContainSubstring("items"))
		Expect(plan.SQL).NotTo(ContainSubstring("script_created"))
		full := tablescope.WithPicker(context.Background(), func(context.Context, tablescope.Prompt) (tablescope.Choice, error) {
			return tablescope.Choice{Full: true}, nil
		})
		plan, err = Plan(full, db, opts)
		Expect(err).NotTo(HaveOccurred())
		Expect(plan.Applicable).To(BeFalse())
		Expect(plan.Advisory).To(ContainElement("SQL scripts require phased reviewed artifacts"))
	})

	It("tracks schema planning and apply as Clicky steps", func() {
		group := clicky.StartGroup[struct{}]("Migration progress test", task.WithNoRender())
		ctx := group.Context()
		plan, err := Plan(ctx, db, Options{Dialect: "sqlite", Schema: "main", Source: Source{Kind: "hcl", Content: itemsHCL}})
		Expect(err).NotTo(HaveOccurred())
		_, err = Apply(ctx, db, ApplyOptions{Dialect: "sqlite", Schema: "main", Artifact: plan.Artifact, Acks: plan.Acks, LockTimeout: time.Second})
		Expect(err).NotTo(HaveOccurred())
		var steps []string
		for _, child := range group.GetTasks() {
			current := child.GetTask()
			steps = append(steps, current.Name()+"="+string(current.Status()))
		}
		Expect(steps).To(Equal([]string{
			"Read desired schema=" + string(task.StatusSuccess),
			"Plan live schema=" + string(task.StatusSuccess),
			"Validate reviewed migration=" + string(task.StatusSuccess),
			"Apply schema units=" + string(task.StatusSuccess),
			"add table main.items=" + string(task.StatusSuccess),
		}))
	})

	It("plans pasted HCL and applies the exact downloaded artifact idempotently", func() {
		ctx := context.Background()
		plan, err := Plan(ctx, db, Options{Dialect: "sqlite", Schema: "main", Source: Source{Kind: "hcl", Content: itemsHCL}})
		Expect(err).NotTo(HaveOccurred())
		Expect(plan.Applicable).To(BeTrue())
		Expect(plan.SQL).To(ContainSubstring("CREATE TABLE"))
		var original engine.Artifact
		Expect(json.Unmarshal(plan.Artifact, &original)).To(Succeed())
		Expect(plan.Hash).To(Equal(original.Hash))
		Expect(plan.Original).To(MatchJSON(plan.Artifact), "a plan file written from a pasted source is the bare artifact")
		request := ApplyOptions{Dialect: "sqlite", Schema: "main", Artifact: plan.Artifact, Acks: plan.Acks, LockTimeout: time.Second}
		value, err := Apply(ctx, db, request)
		Expect(err).NotTo(HaveOccurred())
		Expect(value).To(Equal(ApplyResult{Hash: plan.Hash, Outcome: engine.Applied, Steps: len(plan.Steps), Units: []engine.UnitResult{{ID: original.Units[0].ID, Outcome: engine.Applied, Statements: 1}}}))
		value, err = Apply(ctx, db, request)
		Expect(err).NotTo(HaveOccurred())
		Expect(value).To(Equal(ApplyResult{Hash: plan.Hash, Outcome: engine.AlreadyApplied, Units: []engine.UnitResult{{ID: original.Units[0].ID, Outcome: engine.AlreadyApplied}}}))
		request.Artifact = json.RawMessage(strings.Replace(string(plan.Artifact), "CREATE TABLE", "CREATE TABLE IF NOT EXISTS", 1))
		_, err = Apply(ctx, db, request)
		Expect(err).To(MatchError(ContainSubstring("hash mismatch")), "an edited artifact fails its own integrity hash")
	})

	It("produces identical plans from uploaded and on-disk bundle contents", func() {
		content := "schema \"public\" {}\ntable \"items\" {\n schema = schema.public\n column \"id\" { type = int }\n}"
		dir := GinkgoT().TempDir()
		Expect(os.WriteFile(filepath.Join(dir, "schema.hcl"), []byte(content), 0600)).To(Succeed())
		local, err := Plan(context.Background(), db, Options{Dialect: "sqlite", Schema: "main", Bundle: os.DirFS(dir)})
		Expect(err).NotTo(HaveOccurred())
		uploaded, err := Plan(context.Background(), db, Options{Dialect: "sqlite", Schema: "main", Source: Source{Kind: "bundle", Files: []File{{Path: "schema.hcl", Content: content}}}})
		Expect(err).NotTo(HaveOccurred())
		Expect(uploaded.Artifact).To(MatchJSON(local.Artifact))
		Expect(uploaded.Hash).To(Equal(local.Hash))
	})

	DescribeTable("rejects ambiguous bundle paths before planning", func(files []File) {
		_, err := Plan(context.Background(), db, Options{Dialect: "sqlite", Schema: "main", Source: Source{Kind: "bundle", Files: files}})
		Expect(err).To(MatchError(ContainSubstring("bundle path")))
	},
		Entry("parent traversal", []File{{Path: "../schema.hcl"}}),
		Entry("absolute paths", []File{{Path: "/schema.hcl"}}),
		Entry("duplicate paths", []File{{Path: "schema.hcl"}, {Path: "schema.hcl"}}),
	)

	It("plans toward an inspected snapshot and refuses a snapshot that is not for the target", func() {
		ctx := context.Background()
		reference := openSQLite(filepath.Join(GinkgoT().TempDir(), "reference.db"))
		_, err := reference.Exec("CREATE TABLE items (id integer NOT NULL, label text)")
		Expect(err).NotTo(HaveOccurred())
		snapshot, err := dialect.Inspect(ctx, reference, "sqlite", []string{"main"})
		Expect(err).NotTo(HaveOccurred())
		content, err := json.Marshal(snapshot)
		Expect(err).NotTo(HaveOccurred())
		plan, err := Plan(ctx, db, Options{Dialect: "sqlite", Schema: "main", Source: Source{Kind: "snapshot", Content: string(content)}})
		Expect(err).NotTo(HaveOccurred())
		Expect(changeIDs(plan)).To(Equal([]string{changeID("add", "table", "items", "")}))
		Expect(plan.Scope.Mode).To(Equal(engine.ScopeComplete))

		other := snapshot
		other.Dialect = "postgres"
		wrong, err := json.Marshal(other)
		Expect(err).NotTo(HaveOccurred())
		_, err = Plan(ctx, db, Options{Dialect: "sqlite", Schema: "main", Source: Source{Kind: "snapshot", Content: string(wrong)}})
		Expect(err).To(MatchError(ContainSubstring("the desired snapshot is for postgres, not the target's sqlite")))
		_, err = Plan(ctx, db, Options{Dialect: "sqlite", Schema: "main", Source: Source{Kind: "snapshot", Content: `{"dialect":"sqlite","schema":"main","hcl":"schema \"main\" {}"}`}})
		Expect(err).To(MatchError(ContainSubstring("not one that `sqlglot schema inspect --snapshot` writes")))
	})

	It("refuses desired HCL that declares another schema than the target's", func() {
		_, err := Plan(context.Background(), db, Options{Dialect: "sqlite", Schema: "main", Source: Source{Kind: "hcl", Content: strings.ReplaceAll(itemsHCL, "main", "public")}})
		Expect(err).To(MatchError(ContainSubstring("desired object public.items is outside the schemas [main]")))
	})

	It("shows an advisory preview's plan without making it applicable, and refuses to apply it", func() {
		ctx := context.Background()
		plan, err := Plan(ctx, db, Options{Dialect: "sqlite", Schema: "main", Source: Source{Kind: "hcl", Content: itemsHCL}})
		Expect(err).NotTo(HaveOccurred())
		preview, err := json.Marshal(map[string]any{
			"artifact": plan.Artifact, "warnings": []string{"pre-script seed.sql is ddl"}, "advisory": []string{"SQL scripts require phased reviewed artifacts"},
		})
		Expect(err).NotTo(HaveOccurred())

		reviewed, err := Review(preview, "sqlite", "main")
		Expect(err).NotTo(HaveOccurred())
		Expect(reviewed.Applicable).To(BeFalse())
		Expect(reviewed.Steps).To(HaveLen(1))
		Expect(reviewed.Warnings).To(Equal([]string{"pre-script seed.sql is ddl", "SQL scripts require phased reviewed artifacts"}))
		Expect(reviewed.Advisory).To(Equal([]string{"SQL scripts require phased reviewed artifacts"}))
		Expect(reviewed.Artifact).To(MatchJSON(plan.Artifact))
		Expect(reviewed.Original).To(MatchJSON(preview))

		_, err = Apply(ctx, db, ApplyOptions{Dialect: "sqlite", Schema: "main", Artifact: preview})
		Expect(err).To(MatchError(ContainSubstring("advisory preview cannot be applied")))
	})
})
