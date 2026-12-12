package migrationtui

import (
	"context"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/flanksource/sqlglot-go/database/migrate/csvdata"
	"github.com/flanksource/sqlglot-go/database/migrate/workflow"
	"github.com/flanksource/sqlglot-go/internal/tablescope"
	"github.com/flanksource/sqlglot-go/migrate"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Migration table picker", func() {
	items := migrate.Name{Schema: "dbo", Name: "Items"}
	orders := migrate.Name{Schema: "dbo", Name: "Orders"}
	catalog := []tablescope.Candidate{{Name: items, Phase: "pre-rules", Files: 2, Lines: 2500}, {Name: orders, Phase: "post-rules", Files: 12, Lines: 83}}
	key := func(m *model, runes string) { m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(runes)}) }

	It("selects all tables initially and only toggles visible tables while filtering", func(ctx SpecContext) {
		m := &model{ctx: ctx, width: 84, height: 16, opts: Options{NoColor: true}}
		choices := make(chan []migrate.Name, 1)
		m.opts.Plan = func(ctx context.Context, _ PlanRequest) (Plan, error) {
			selected, err := tablescope.Pick(ctx, tablescope.Prompt{Tables: catalog})
			choices <- selected
			return Plan{}, err
		}
		batch := m.planTarget(Target{Label: "connection://inventory"})().(tea.BatchMsg)
		done := make(chan tea.Msg, 1)
		go func() { done <- batch[1]() }()
		Eventually(func() *tableRequest {
			m.receiveTableRequest()
			return m.tablePicker
		}, time.Second).ShouldNot(BeNil())
		view := m.View()
		Expect(view).To(And(ContainSubstring("2/2 selected"), ContainSubstring("2.5K lines"),
			ContainSubstring("Pre-rules\n"), ContainSubstring("Post-rules\n")))
		var filePositions []int
		for _, line := range strings.Split(view, "\n") {
			if strings.Contains(line, "[x] dbo.") {
				before, _, _ := strings.Cut(line, " files")
				filePositions = append(filePositions, ansi.StringWidth(before))
			}
		}
		Expect(filePositions).To(HaveLen(2))
		Expect(filePositions[0]).To(BeNumerically(">", 0))
		Expect(filePositions[0]).To(Equal(filePositions[1]))
		key(m, "a")
		m.Update(tea.KeyMsg{Type: tea.KeyEnter})
		Expect(m.View()).To(ContainSubstring("Select at least one table"))
		Expect(choices).To(BeEmpty())
		key(m, "a")
		key(m, "/")
		key(m, "Orders")
		m.Update(tea.KeyMsg{Type: tea.KeyEnter})
		key(m, "a")
		key(m, "/")
		m.Update(tea.KeyMsg{Type: tea.KeyEsc})
		Expect(m.View()).To(And(ContainSubstring("1/2 selected"), ContainSubstring("[x] dbo.Items"), ContainSubstring("[ ] dbo.Orders")))
		m.Update(tea.KeyMsg{Type: tea.KeyEnter})
		Eventually(choices, time.Second).Should(Receive(Equal([]migrate.Name{items})))
		var result tea.Msg
		Eventually(done, time.Second).Should(Receive(&result))
		m.Update(result)
		Expect(m.plan.tables).To(Equal([]migrate.Name{items}))
		Expect(m.View()).To(ContainSubstring("dbo.Items"))
	})

	It("remembers a subset on the same target and selects all on a new target", func(ctx SpecContext) {
		m := &model{ctx: ctx, target: Target{Label: "first"}, lastTables: []migrate.Name{orders}}
		for _, target := range []Target{{Label: "first"}, {Label: "second"}} {
			m.planTarget(target)
			requests := make(chan tableRequest, 1)
			requests <- tableRequest{Prompt: tablescope.Prompt{Tables: catalog}}
			m.tableRequests = requests
			m.receiveTableRequest()
			Expect(m.checkedTables[orders]).To(BeTrue())
			Expect(m.checkedTables[items]).To(Equal(target.Label == "second"))
		}
	})

	It("groups the changed CSV tables in review and displays only nonzero deltas", func() {
		m := &model{width: 84, height: 25, screen: review, opts: Options{NoColor: true}, plan: &Plan{
			tables: []migrate.Name{items, orders, {Schema: "dbo", Name: "Unchanged"}},
			Result: workflow.PlanResult{Applicable: true, CSVPlan: &csvdata.Artifact{Tables: []csvdata.TablePlan{
				{Table: "dbo.Orders", Phase: "post-rules", Updates: 23},
				{Table: "dbo.Unchanged", Phase: "pre-rules", Unchanged: 100},
				{Table: "dbo.Items", Phase: "pre-rules", Inserts: 14},
			}}},
		}}
		m.entries = planEntries(*m.plan)
		m.updatePreview()
		view := m.View()
		Expect(view).To(And(ContainSubstring("Pre-rules\n"), ContainSubstring("Post-rules\n"),
			ContainSubstring("dbo.Items"), ContainSubstring("dbo.Orders"), ContainSubstring("+14"), ContainSubstring("~23")))
		Expect(strings.Index(view, "Pre-rules")).To(BeNumerically("<", strings.Index(view, "Post-rules")))
		Expect(view).NotTo(Or(ContainSubstring("dbo.Unchanged"), ContainSubstring("+0"), ContainSubstring("~0"), ContainSubstring("-0")))
	})

	It("shows the selected schema tables in HCL and in the apply confirmation", func() {
		native := "schema \"main\" {}\ntable \"items\" { schema = schema.main }\ntable \"orders\" { schema = schema.main }\n"
		selected := []migrate.Name{{Schema: "main", Name: "items"}}
		hcl, err := schemaHCL("sqlite", migrate.Schema{Native: native}, selected)
		Expect(err).NotTo(HaveOccurred())
		Expect(hcl).To(ContainSubstring("table \"items\""))
		Expect(hcl).NotTo(ContainSubstring("table \"orders\""))
		m := &model{width: 84, height: 16, plan: &Plan{
			tables: selected,
			Result: workflow.PlanResult{Applicable: true, Steps: []workflow.Step{{SQL: "CREATE TABLE items (id integer)"}}},
		}}
		m.confirmApply()
		Expect(m.View()).To(And(ContainSubstring("main.items"), ContainSubstring("y apply")))
	})

	It("cancels a planner waiting for the table picker", func(ctx SpecContext) {
		work, cancel := context.WithCancel(ctx)
		DeferCleanup(cancel)
		requests := make(chan tableRequest, 1)
		done := make(chan error, 1)
		go func() {
			_, err := requestTables(work, requests, tablescope.Prompt{Tables: catalog})
			done <- err
		}()
		Eventually(requests, time.Second).Should(Receive())
		cancel()
		Eventually(done, time.Second).Should(Receive(MatchError(context.Canceled)))
	})
})
