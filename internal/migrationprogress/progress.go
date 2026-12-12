package migrationprogress

import (
	"context"
	"fmt"

	"github.com/flanksource/clicky/api"
	"github.com/flanksource/clicky/task"
)

type reporterKey struct{}

func WithReporter(ctx context.Context, report func(string)) context.Context {
	if report == nil {
		return ctx
	}
	return context.WithValue(ctx, reporterKey{}, report)
}

func WithSubject(ctx context.Context, subject string) context.Context {
	if report, ok := ctx.Value(reporterKey{}).(func(string)); ok {
		return WithReporter(ctx, func(label string) { report(subject + " · " + label) })
	}
	return ctx
}

func Start(ctx context.Context, name string) (context.Context, func(error)) {
	if report, ok := ctx.Value(reporterKey{}).(func(string)); ok {
		report(name)
	}
	if group := task.GroupFromContext(ctx); group != nil {
		step := group.StartStep(name, task.WithContext(ctx), task.WithCancellationDrain())
		return step.Task().Context(), step.Finish
	}
	return ctx, func(error) {}
}

func Run[T any](ctx context.Context, name string, run func(context.Context) (T, error)) (_ T, err error) {
	ctx, finish := Start(ctx, name)
	defer func() { finish(err) }()
	return run(ctx)
}

func FormatCount(count int) string {
	return api.HumanNumber(int64(count)).Content
}

func Update(ctx context.Context, label string, completed, total int) {
	if current := task.TaskFromContext(ctx); current != nil {
		current.SetDescription(label)
		current.SetProgress(completed, total)
	}
	if report, ok := ctx.Value(reporterKey{}).(func(string)); ok && label != "" {
		if total > 0 {
			label = fmt.Sprintf("%s (%s/%s)", label, FormatCount(completed), FormatCount(total))
		}
		report(label)
	}
}
