package csvdata

import (
	"context"
	"errors"

	"github.com/flanksource/clicky"
	"github.com/flanksource/clicky/task"
	"github.com/flanksource/sqlglot-go/internal/migrationprogress"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("CSV table progress", func() {
	It("publishes the completed table and row preview during comparison", func(ctx SpecContext) {
		const route = "dbo.items"
		plan := TablePlan{Table: "dbo.Items", Updates: 1}
		rows := []RowPreview{{Action: "update", Key: "ID=7", Fields: []FieldPreview{{Column: "Label", Before: "Old", After: "New"}}}}
		var preview TablePreview
		previewCtx := WithTablePreview(ctx, func(value TablePreview) { preview = value })
		_, err := tableTasks(nil).inspect(previewCtx, route, func(context.Context) (tableWork, error) {
			return tableWork{plan: plan, previews: rows}, nil
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(preview).To(Equal(TablePreview{Route: route, Plan: plan, Rows: rows}))
	})

	It("queues the reviewed scope in phase order with source totals for the selected phase", func(ctx SpecContext) {
		queue := &migrationprogress.Queue{}
		ctxWithQueue := migrationprogress.WithQueue(ctx, queue)
		files := []File{
			{Table: "dbo.zearly", Path: "early.csv", sourceLines: 4, settings: Settings{Phase: "pre-rules"}},
			{Table: "dbo.alate", Path: "late.csv", sourceLines: 8, settings: Settings{Phase: "post-rules"}},
			{Table: "dbo.zearly", Path: "early-overlay.csv", sourceLines: 3, settings: Settings{Phase: "pre-rules"}},
		}
		reviewed := []TablePlan{
			{Table: "dbo.ALate", Phase: "post-rules", Updates: 7},
			{Table: "dbo.ZEarly", Phase: "pre-rules", Inserts: 2, ExplicitDeletes: 1, SnapshotDeletes: 3},
		}
		registerTableQueue(ctxWithQueue, Artifact{Files: files, Tables: reviewed})
		expected := []migrationprogress.QueueStatus{
			{Status: task.StatusPending, QueueItem: migrationprogress.QueueItem{ID: "dbo.zearly", Name: "dbo.ZEarly", Phase: "pre-rules", Files: 2, SourceLines: 7,
				Changes: &migrationprogress.TableChanges{Inserts: 2, Deletes: 4}}},
			{Status: task.StatusPending, QueueItem: migrationprogress.QueueItem{ID: "dbo.alate", Name: "dbo.ALate", Phase: "post-rules", File: "late.csv", Files: 1, SourceLines: 8,
				Changes: &migrationprogress.TableChanges{Updates: 7}}},
		}
		Expect(queue.Snapshot().Items).To(Equal(expected))
		registerTableQueue(ctxWithQueue, Artifact{Files: files, Tables: reviewed[1:], Phase: "pre-rules"})
		Expect(queue.Snapshot().Items).To(Equal(expected[:1]))
	})

	DescribeTable("keeps one Clicky task running from review through row changes until the phase ends", func(outcome error, status task.Status) {
		group := clicky.StartGroup[struct{}]("CSV apply", task.WithNoRender())
		tasks := tableTasks{}
		const table = "dbo.AsCode"
		var messages []string
		ctx := migrationprogress.WithReporter(group.Context(), func(message string) { messages = append(messages, message) })
		var current *task.Task
		work, err := tasks.inspect(ctx, table, func(ctx context.Context) (tableWork, error) {
			current = task.TaskFromContext(ctx)
			return tableWork{plan: TablePlan{Table: table}}, nil
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(current.Name()).To(Equal("Apply CSV table " + table))
		Expect(current.Status()).To(Equal(task.StatusRunning))
		Expect(tasks[work.plan.Table].ctx.Err()).NotTo(HaveOccurred())
		migrationprogress.Update(tasks[work.plan.Table].ctx, "Write rows", 2, 2)
		migrationprogress.Update(tasks[work.plan.Table].ctx, "Delete rows", 1, 1)
		Expect(current.Description()).To(Equal("Delete rows"))
		Expect(messages).To(Equal([]string{"Apply CSV table " + table, table + " · Write rows (2/2)", table + " · Delete rows (1/1)"}))
		Expect(group.GetTasks()).To(HaveLen(1))
		tasks.finishPending(outcome)
		Expect(current.Status()).To(Equal(status))
		Expect(tasks).To(BeEmpty())
	},
		Entry("commit", nil, task.StatusSuccess),
		Entry("rollback", errors.New("delete rejected"), task.StatusFailed),
		Entry("cancellation", context.Canceled, task.StatusCancelled),
	)
})
