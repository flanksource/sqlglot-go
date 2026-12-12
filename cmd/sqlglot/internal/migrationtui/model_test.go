package migrationtui

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/flanksource/sqlglot-go/database/migrate/csvdata"
	"github.com/flanksource/sqlglot-go/database/migrate/workflow"
	"github.com/flanksource/sqlglot-go/migrate"
	"github.com/flanksource/sqlglot-go/migrate/engine"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestMigrationViewer(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Migration viewer")
}

var _ = Describe("Reviewed migration", func() {
	const ack = "drop:table:main.items"
	var result workflow.PlanResult
	BeforeEach(func() {
		change := migrate.Change{ID: ack, Action: "drop", Kind: "table", Object: migrate.Name{Schema: "main", Name: "items"}, Destructive: true}
		baseline := "table \"items\" {\n  schema = schema.main\n}\n"
		encoded, err := json.Marshal(engine.Artifact{Baseline: migrate.Schema{Native: baseline}})
		Expect(err).NotTo(HaveOccurred())
		result = workflow.PlanResult{
			Dialect: "sqlite", Schema: "main", Applicable: true, Artifact: encoded, Hash: "reviewed-hash",
			Changes: []workflow.Change{{Change: change}}, Steps: []workflow.Step{{Change: ack, SQL: "DROP TABLE items;"}},
			SQL: "DROP TABLE items;", Acks: []string{ack},
		}
	})

	It("shows a bounded change list beside the HCL diff and SQL", func() {
		m := &model{opts: Options{NoColor: true}, width: 112, height: 24}
		plan := Plan{Result: result, Target: "connection://inventory"}
		m.complete(finished{next: review, plan: &plan, entries: planEntries(plan)})
		m.cursor = 1
		m.updatePreview()
		view := m.View()
		Expect(view).To(ContainSubstring("-table \"items\""))
		Expect(view).To(ContainSubstring("│"))
		m.cursor = 4
		m.updatePreview()
		Expect(m.View()).To(ContainSubstring("DROP TABLE items;"))
		m.width, m.height = 55, 13
		for _, line := range strings.Split(m.View(), "\n") {
			Expect(ansi.StringWidth(line)).To(BeNumerically("<=", m.width))
		}
	})

	It("shows the actual before and after values for a changed CSV row", func() {
		const table = "dbo.Items"
		plan := Plan{Result: workflow.PlanResult{CSVPlan: &csvdata.Artifact{
			Tables: []csvdata.TablePlan{{Table: table, Phase: "pre-rules", Updates: 2}},
			RowPreviews: map[string][]csvdata.RowPreview{table: {{Action: "update", Key: "ID=7", Source: "Items.csv record 2",
				Fields: []csvdata.FieldPreview{{Column: "Label", Before: `"Old"`, After: `"New"`}}}}},
		}}}
		m := &model{opts: Options{NoColor: true}, width: 112, height: 24}
		m.complete(finished{next: review, plan: &plan, entries: planEntries(plan)})
		m.cursor = 1
		m.updatePreview()
		Expect(m.View()).To(And(ContainSubstring("ID=7"), ContainSubstring(`- Label: "Old"`), ContainSubstring(`+ Label: "New"`), ContainSubstring("Showing 1 of 2")))
	})

	It("starts apply only after destructive acknowledgement and confirmation", func(ctx SpecContext) {
		var applied []string
		workCtx, cancel := context.WithCancel(ctx)
		DeferCleanup(cancel)
		m := &model{ctx: workCtx, cancel: cancel, width: 110, height: 24}
		plan := Plan{Result: result, Target: "connection://inventory", Apply: func(_ context.Context, acks []string, progress func(string)) (any, error) {
			progress("Running reviewed drop")
			applied = acks
			return "applied", nil
		}}
		m.complete(finished{next: review, plan: &plan, entries: planEntries(plan)})
		m.reviewKey("a")
		Expect(m.screen).To(Equal(review))
		m.cursor = len(m.entries) - 1
		m.reviewKey(" ")
		m.reviewKey("a")
		Expect(m.screen).To(Equal(confirm))
		m.key(tea.KeyMsg{Type: tea.KeyEsc})
		Expect(applied).To(BeEmpty())
		m.reviewKey("a")
		batch := m.key(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("y")})().(tea.BatchMsg)
		m.Update(batch[1]())
		Expect(applied).To(Equal([]string{ack}))
		Expect(*m.progress.Load()).To(Equal("Running reviewed drop"))
		Expect(m.screen).To(Equal(showResult))
		Expect(m.View()).To(ContainSubstring("Apply finished"))
	})

	It("clears acknowledgements and the previous executable plan when switching targets", func(ctx SpecContext) {
		m := &model{ctx: ctx, acknowledged: map[string]bool{ack: true}, plan: &Plan{Result: result}}
		m.planTarget(Target{Label: "connection://other"})
		Expect(m.plan).To(BeNil())
		Expect(m.acknowledged).To(BeEmpty())
		Expect(m.working).To(BeTrue())
	})

	It("shows a readable apply error and names the schema objects that already applied", func() {
		const committed, rejected = "internal-commit-id", "internal-failure-id"
		m := &model{opts: Options{NoColor: true}, width: 54, height: 20, plan: &Plan{Result: workflow.PlanResult{
			Units: []workflow.Unit{{ID: committed, Objects: []migrate.Name{{Schema: "main", Name: "items"}}}},
		}}}
		m.complete(finished{next: showResult, err: errors.New("add column main.orders.customer: statement 1: the new column requires a default value"),
			value: workflow.ApplyResult{Hash: "reviewed-hash", Outcome: engine.Failed, Units: []engine.UnitResult{
				{ID: committed, Outcome: engine.Applied}, {ID: rejected, Outcome: engine.Failed},
			}},
		})
		Expect(m.View()).To(And(
			ContainSubstring("main.orders.customer"),
			ContainSubstring("default value"),
			ContainSubstring("Applied before failure"),
			ContainSubstring("main.items"),
			Not(ContainSubstring(committed)),
			Not(ContainSubstring(rejected)),
			Not(ContainSubstring("reviewed-hash")),
		))
	})

	It("prints embedded control characters as visible data", func() {
		Expect(terminalText("SELECT '\x1b]52;x\x07';\r\n")).To(Equal("SELECT '\\x1b]52;x\\a';\n"))
	})
})
