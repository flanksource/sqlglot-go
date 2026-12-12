package tablescope

import (
	"context"
	"errors"
	"slices"

	"github.com/flanksource/sqlglot-go/migrate"
	"github.com/flanksource/sqlglot-go/migrate/engine"
)

// PlanSchema returns nil when the caller should continue with its full plan.
func PlanSchema(ctx context.Context, db engine.Querier, request engine.PlanLiveRequest, bookkeeping []migrate.Name) (*engine.Artifact, error) {
	if !Enabled(ctx) {
		return nil, nil
	}
	prompt := Prompt{Schema: true}
	for _, table := range request.Desired.Tables {
		if !slices.Contains(bookkeeping, table.Name) {
			prompt.Tables = append(prompt.Tables, Candidate{Name: table.Name})
		}
	}
	for {
		names, err := Pick(ctx, prompt)
		if err != nil || len(names) == 0 {
			return nil, err
		}
		request.Scope.Mode = engine.ScopeDeclared
		request.Scope.Objects = names
		request.TableOnly = true
		artifact, err := engine.PlanLive(ctx, db, request)
		var blocked *engine.TableScopeError
		if errors.As(err, &blocked) {
			prompt.Problem = blocked.Error()
			continue
		}
		return &artifact, err
	}
}
