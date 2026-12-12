package csvdata

import (
	"cmp"
	"context"
	"errors"
	"slices"

	"github.com/flanksource/clicky/task"
	"github.com/flanksource/sqlglot-go/internal/migrationprogress"
)

type tableTask struct {
	ctx    context.Context
	finish func(error)
}

type tableTasks map[string]tableTask

func (tasks tableTasks) inspect(ctx context.Context, name string, inspect func(context.Context) (tableWork, error)) (tableWork, error) {
	label := "Apply CSV table "
	if tasks == nil {
		label = "Compare CSV table "
	}
	ctx, finish := migrationprogress.Start(ctx, label+name)
	ctx = migrationprogress.WithSubject(ctx, name)
	queue := migrationprogress.QueueFromContext(ctx)
	queue.Track(name, task.TaskFromContext(ctx))
	work, err := inspect(ctx)
	if err == nil && tasks == nil {
		queue.SetTableChanges(name, work.plan.Table, tableChanges(work.plan))
		if report, ok := ctx.Value(tablePreviewKey{}).(func(TablePreview)); ok && report != nil {
			report(TablePreview{Route: name, Plan: work.plan, Rows: work.previews})
		}
	}
	if tasks == nil || err != nil {
		finish(err)
		return work, err
	}
	tasks[work.plan.Table] = tableTask{ctx: ctx, finish: finish}
	return work, nil
}

func trackTableWork(ctx context.Context, work tableWork) {
	migrationprogress.QueueFromContext(ctx).Track(work.files[0].Table, task.TaskFromContext(ctx))
}

func tableChanges(plan TablePlan) migrationprogress.TableChanges {
	return migrationprogress.TableChanges{Inserts: plan.Inserts, Updates: plan.Updates, Deletes: plan.ExplicitDeletes + plan.SnapshotDeletes}
}

func registerTableQueue(ctx context.Context, artifact Artifact) {
	queue := migrationprogress.QueueFromContext(ctx)
	if queue == nil {
		return
	}
	byRoute := make(map[string]migrationprogress.QueueItem)
	for _, file := range artifact.Files {
		if artifact.Phase != "" && file.settings.Phase != "" && file.settings.Phase != artifact.Phase {
			continue
		}
		entry := byRoute[file.Table]
		entry.ID, entry.Name, entry.Phase = file.Table, file.Table, file.settings.Phase
		entry.Files++
		entry.SourceLines += file.sourceLines
		if entry.Files == 1 {
			entry.File = file.Path
		} else {
			entry.File = ""
		}
		byRoute[file.Table] = entry
	}
	tables := make([]migrationprogress.QueueItem, 0, len(byRoute))
	for i, route := range sortedKeys(byRoute) {
		entry := byRoute[route]
		// Artifacts list tables in route order, including when catalog casing differs.
		if len(artifact.Tables) == len(byRoute) {
			plan := artifact.Tables[i]
			changes := tableChanges(plan)
			entry.Name, entry.Phase, entry.Changes = plan.Table, plan.Phase, &changes
		}
		tables = append(tables, entry)
	}
	if len(artifact.Tables) > 0 {
		phaseOrder := map[string]int{"pre-rules": 0, "post-rules": 1}
		slices.SortStableFunc(tables, func(a, b migrationprogress.QueueItem) int {
			return cmp.Compare(phaseOrder[a.Phase], phaseOrder[b.Phase])
		})
	}
	queue.SetItems(migrationprogress.TableTasks, tables)
}

func (tasks tableTasks) finish(name string, err error) {
	tasks[name].finish(err)
	delete(tasks, name)
}

func (tasks tableTasks) finishPending(err error) {
	if err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
		err = errors.New("CSV changes did not commit")
	}
	for _, name := range sortedKeys(tasks) {
		tasks.finish(name, err)
	}
}
