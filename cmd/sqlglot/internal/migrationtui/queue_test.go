package migrationtui

import (
	"context"
	"fmt"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/flanksource/clicky"
	"github.com/flanksource/clicky/task"
	"github.com/flanksource/sqlglot-go/database/migrate/csvdata"
	"github.com/flanksource/sqlglot-go/internal/migrationprogress"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("CSV migration queue", func() {
	It("shows source line totals and compact counts for a large table", func() {
		m := &model{opts: Options{NoColor: true}, width: 96, height: 10, working: true, queue: &migrationprogress.Queue{}}
		m.queue.SetItems(migrationprogress.TableTasks, []migrationprogress.QueueItem{
			{ID: "dbo.Items", Name: "dbo.Items", File: "items.csv", Files: 1, SourceLines: 12401,
				Changes: &migrationprogress.TableChanges{Inserts: 2500}},
			{ID: "dbo.Orders", Name: "dbo.Orders", File: "orders.csv", Files: 1, SourceLines: 1000},
		})
		group := clicky.StartGroup[struct{}]("CSV queue test", task.WithNoRender())
		step := group.StartStep("Compare CSV table dbo.Items")
		DeferCleanup(func() { step.Finish(nil) })
		step.Task().SetProgress(4100, 12400)
		m.queue.Track("dbo.Items", step.Task())
		Expect(m.View()).To(And(ContainSubstring("13.4K lines"), ContainSubstring("12.4K lines"), ContainSubstring("4.1K/12.4K"), ContainSubstring("+2.5K")))
	})

	It("fits the terminal and scrolls through pending tables with their reviewed changes", func() {
		m := &model{opts: Options{NoColor: true}, width: 72, height: 8, working: true, queue: &migrationprogress.Queue{}}
		var tables []migrationprogress.QueueItem
		for i := 1; i <= 12; i++ {
			name := fmt.Sprintf("dbo.Table%02d", i)
			tables = append(tables, migrationprogress.QueueItem{ID: name, Name: name, Phase: "pre-rules", Files: 2,
				Changes: &migrationprogress.TableChanges{Inserts: i, Updates: 1, Deletes: 2}})
		}
		m.queue.SetItems(migrationprogress.TableTasks, tables)
		view := m.View()
		Expect(view).To(And(ContainSubstring("0/12 complete"), ContainSubstring("Pre-rules\n"), ContainSubstring("dbo.Table01"), ContainSubstring("+1 ~1 -2"), ContainSubstring("2 files")))
		Expect(view).NotTo(ContainSubstring("dbo.Table12"))
		for range 4 {
			m.Update(tea.KeyMsg{Type: tea.KeyPgDown})
		}
		view = m.View()
		Expect(view).To(And(ContainSubstring("dbo.Table12"), ContainSubstring("+12 ~1 -2")))
		lines := strings.Split(view, "\n")
		Expect(len(lines)).To(BeNumerically("<=", m.height))
		for _, line := range lines {
			Expect(ansi.StringWidth(line)).To(BeNumerically("<=", m.width))
		}
	})

	It("uses live Clicky progress and retains the completed queue for review", func() {
		m := &model{opts: Options{NoColor: true}, width: 96, height: 10, working: true, queue: &migrationprogress.Queue{}}
		m.queue.SetItems(migrationprogress.TableTasks, []migrationprogress.QueueItem{{ID: "dbo.Items", Name: "dbo.Items", File: "items.csv", Files: 1}})
		group := clicky.StartGroup[struct{}]("CSV queue test", task.WithNoRender())
		step := group.StartStep("Compare CSV table dbo.Items")
		step.Task().SetProgress(3, 8)
		m.queue.Track("dbo.Items", step.Task())
		Expect(m.View()).To(And(ContainSubstring("1 running"), ContainSubstring("3/8"), ContainSubstring("items.csv"), ContainSubstring("▰"), ContainSubstring("▱")))
		m.queue.SetTableChanges("dbo.Items", "dbo.Items", migrationprogress.TableChanges{Updates: 2})
		step.Finish(nil)
		m.complete(finished{next: showResult})
		m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("t")})
		Expect(m.View()).To(And(ContainSubstring("1/1 complete"), ContainSubstring("~2"),
			ContainSubstring(step.Task().Duration().Round(time.Millisecond).String())))
		Expect(m.View()).NotTo(Or(ContainSubstring("+0"), ContainSubstring("-0")))
		m.Update(tea.KeyMsg{Type: tea.KeyEsc})
		Expect(m.View()).To(ContainSubstring("Apply finished"))
	})

	It("colors row deltas and keeps the timer at the right edge even when source names are long", func() {
		m := &model{width: 50}
		row := migrationprogress.QueueStatus{Status: task.StatusRunning, Progress: 4, Total: 8, Duration: 1250 * time.Millisecond,
			QueueItem: migrationprogress.QueueItem{Name: "dbo.LongTable", File: "a/very/long/directory/of/source/files/items.csv", Files: 1,
				Changes: &migrationprogress.TableChanges{Inserts: 7, Updates: 8, Deletes: 9}}}
		columns := queueWidths([]migrationprogress.QueueStatus{row}, m.width)
		line := m.queueRow(row, columns, true)
		Expect(ansi.StringWidth(line)).To(Equal(m.width))
		Expect(line).To(ContainSubstring("\x1b["))
		Expect(ansi.Strip(line)).To(And(HaveSuffix("1.25s"), ContainSubstring("4/8"), ContainSubstring("+7 ~8 -9")))
		Expect(line).To(And(ContainSubstring(clicky.Text("+7", "text-green-500").ANSI()),
			ContainSubstring(clicky.Text("-9", "text-red-500").ANSI())))
		m.opts.NoColor = true
		Expect(m.queueRow(row, columns, true)).To(Equal(ansi.Strip(line)))
	})

	It("opens a completed row diff while other tables are still queued", func() {
		m := &model{opts: Options{NoColor: true}, width: 100, height: 16, screen: review, working: true, queue: &migrationprogress.Queue{},
			livePreviews: &livePreviews{tables: map[string]csvdata.TablePreview{}}}
		m.queue.SetItems(migrationprogress.TableTasks, []migrationprogress.QueueItem{
			{ID: "dbo.Orders", Name: "dbo.Orders", Phase: "post-rules"},
			{ID: "dbo.Items", Name: "dbo.Items", Phase: "pre-rules"},
		})
		m.livePreviews.record(csvdata.TablePreview{Route: "dbo.Items", Plan: csvdata.TablePlan{Table: "dbo.Items", Updates: 1},
			Rows: []csvdata.RowPreview{{Action: "update", Key: "ID=7", Source: "items.csv record 2",
				Fields: []csvdata.FieldPreview{{Column: "Label", Before: "Old", After: "New"}}}}})
		m.Update(tea.KeyMsg{Type: tea.KeyEnter})
		Expect(m.View()).To(And(ContainSubstring("- Label: Old"), ContainSubstring("+ Label: New"), ContainSubstring("items.csv record 2")))
		Expect(m.working).To(BeTrue())
		Expect(m.key(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("a")})).To(BeNil())
		m.Update(tea.KeyMsg{Type: tea.KeyEsc})
		Expect(m.View()).To(ContainSubstring("dbo.Orders"))
		m.Update(tea.KeyMsg{Type: tea.KeyEnter})
		m.complete(finished{next: review, plan: &Plan{}})
		Expect(m.View()).To(ContainSubstring("+ Label: New"))
	})

	It("cancels the background plan from an open row diff", func(ctx SpecContext) {
		run, cancel := context.WithCancel(ctx)
		DeferCleanup(cancel)
		m := &model{opts: Options{NoColor: true}, ctx: run, cancel: cancel, width: 80, height: 12,
			screen: review, working: true, liveDiff: "dbo.Items"}
		m.Update(tea.KeyMsg{Type: tea.KeyCtrlC})
		Expect(run.Err()).To(MatchError(context.Canceled))
		Expect(m.View()).To(ContainSubstring("Cancelling · waiting for cleanup"))
		_, finish := m.Update(finished{next: review, err: context.Canceled})
		Expect(finish()).To(BeAssignableToTypeOf(tea.Quit()))
	})
})

var _ = It("shows each schema change and its progress in the apply queue", func() {
	m := &model{opts: Options{NoColor: true}, width: 110, height: 10, working: true, screen: showResult, queue: &migrationprogress.Queue{}}
	m.queue.SetItems(migrationprogress.SchemaChanges, []migrationprogress.QueueItem{
		{ID: "column", Name: "add column dbo.Items.Label"},
		{ID: "index", Name: "create index dbo.Items.ix_label"},
	})
	group := clicky.StartGroup[struct{}]("Schema apply queue", task.WithNoRender())
	step := group.StartStep("add column dbo.Items.Label")
	DeferCleanup(func() { step.Finish(nil) })
	step.Task().SetProgress(1, 2)
	step.Task().SetDescription("Executing SQL")
	m.queue.Track("column", step.Task())
	Expect(m.View()).To(And(
		ContainSubstring("Schema changes 0/2 complete"),
		ContainSubstring("add column dbo.Items.Label"),
		ContainSubstring("create index dbo.Items.ix_label"),
		ContainSubstring("Executing SQL"),
		ContainSubstring("1/2"),
	))
})
