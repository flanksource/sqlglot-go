package engine

import (
	"context"
	"strings"

	"github.com/flanksource/clicky/task"
	"github.com/flanksource/sqlglot-go/internal/migrationprogress"
	"github.com/flanksource/sqlglot-go/migrate"
)

type schemaApplyProgress struct {
	queue   *migrationprogress.Queue
	tasks   map[string]*schemaChangeTask
	ordered []*schemaChangeTask
}

type schemaChangeTask struct {
	id, name         string
	step             *task.Step
	started, done    bool
	completed, total int
}

func trackSchemaApply(ctx context.Context, artifact Artifact) schemaApplyProgress {
	names := make(map[string]string, len(artifact.Changes))
	for _, change := range artifact.Changes {
		names[change.ID] = schemaChangeName(change)
	}
	p := schemaApplyProgress{
		queue: migrationprogress.QueueFromContext(ctx),
		tasks: make(map[string]*schemaChangeTask, len(artifact.Changes)),
	}
	var items []migrationprogress.QueueItem
	for _, unit := range artifact.Units {
		for _, op := range unit.Ops {
			current := p.tasks[op.Change]
			if current == nil {
				current = &schemaChangeTask{id: op.Change, name: names[op.Change]}
				p.tasks[op.Change] = current
				p.ordered = append(p.ordered, current)
				items = append(items, migrationprogress.QueueItem{ID: current.id, Name: current.name})
			}
			current.total += len(op.Statements)
		}
	}
	p.queue.SetItems(migrationprogress.SchemaChanges, items)
	if group := task.GroupFromContext(ctx); group != nil {
		for _, current := range p.ordered {
			current.step = group.PlanStep(current.name, task.WithContext(ctx), task.WithCancellationDrain())
			p.queue.Track(current.id, current.step.Task())
		}
	}
	return p
}

func schemaChangeName(change migrate.Change) string {
	object := nameLabel(change.Object)
	if change.Member != "" {
		object += "." + change.Member
	}
	return strings.TrimSpace(change.Action + " " + change.Kind + " " + object)
}

func (p schemaApplyProgress) start(ctx context.Context, id string) (context.Context, error) {
	current := p.tasks[id]
	if current.step != nil {
		if !current.started {
			if err := current.step.Start(); err != nil {
				return ctx, err
			}
		}
		p.queue.Track(id, current.step.Task())
		ctx = current.step.Task().Context()
	}
	current.started = true
	return migrationprogress.WithSubject(ctx, current.name), nil
}

func (t *schemaChangeTask) describe(label string) {
	if t.step != nil {
		t.step.Task().SetDescription(label)
	}
}

func (t *schemaChangeTask) finish(label string, err error) {
	t.done = true
	t.describe(label)
	if t.step != nil {
		t.step.Finish(err)
	}
}

func (p schemaApplyProgress) finishUnit(unit Unit, result UnitResult, err error) {
	for _, id := range unit.Changes {
		change := p.tasks[id]
		switch {
		case result.Outcome == Applied:
			change.finish("Applied", nil)
		case result.Outcome == AlreadyApplied:
			change.finish("Already applied", nil)
		case !change.started:
			change.finish("Not run", context.Canceled)
		case result.Outcome == CommitUnknown:
			change.finish("Commit outcome unknown", err)
		default:
			change.finish("Unit failed", err)
		}
	}
}

func (p schemaApplyProgress) cancelPending() {
	for _, change := range p.ordered {
		if !change.done {
			change.finish("Not run", context.Canceled)
		}
	}
}
