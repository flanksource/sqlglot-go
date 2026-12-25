package migrate

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/flanksource/commons/logger"
	"github.com/flanksource/sqlglot-go/database/migrate/dialect/atlasdriver"
	"github.com/flanksource/sqlglot-go/database/migrate/dialect/postgres"
	native "github.com/flanksource/sqlglot-go/migrate"
	"github.com/flanksource/sqlglot-go/migrate/engine"
)

// schemaStep is the schema part of a PostgreSQL or SQLite bundle: the desired
// schema the bundle's HCL declares, planned against the live database and
// applied unit by unit through the engine.
type schemaStep struct {
	Dialect string
	// Schema is the one schema the step manages in the database.
	Schema          string
	Desired         native.Schema
	DefinitionHash  string
	DefinitionScope string
	MissingHCL      bool
	GuardEmpty      bool
	// AllowDrops inspects the whole schema to report unowned objects.
	AllowDrops     bool
	CompleteSchema bool
	// Exclude hides objects from inspection (Atlas glob patterns); the desired
	// schema has already had them removed.
	Exclude []string
}

// scope is declared by default, so an undeclared table is never dropped, and
// complete under WithDrops.
func (s schemaStep) scope() engine.Scope {
	if s.AllowDrops {
		return engine.Scope{Mode: engine.ScopeComplete, Schemas: []string{s.Schema}}
	}
	return engine.Scope{Mode: engine.ScopeDeclared, Schemas: []string{s.Schema}}
}

func (s schemaStep) loadOwnership(ctx context.Context, db engine.Querier) (*native.DefinitionOwnership, error) {
	o, err := postgres.BundleOwnership(ctx, db, s.Schema, s.DefinitionScope, s.Desired, s.GuardEmpty, s.AllowDrops, s.CompleteSchema)
	if err != nil || o == nil || !s.MissingHCL {
		return o, err
	}
	// The synthetic schema for SQL-only bundles is not a removal request.
	for _, key := range o.Previous {
		if key.Kind == "table" || key.Kind == "enum" {
			return nil, fmt.Errorf("no .hcl files found: scope %q owns %s %q; to remove all tables and enums, keep an .hcl file with the schema block", o.Scope, key.Kind, key.Name)
		}
	}
	return o, nil
}

// plan reads the live schema and the dependents the planned changes force, and
// plans the changes the scope allows, limited to the selection.
func (s schemaStep) plan(ctx context.Context, db engine.Querier, selection changeSelection) (engine.Artifact, error) {
	if s.DefinitionScope != "" {
		ownership, err := s.loadOwnership(ctx, db)
		if err != nil {
			return engine.Artifact{}, err
		}
		s.Desired.Ownership = ownership
	}
	artifact, err := engine.PlanLive(atlasdriver.WithExclude(ctx, s.Exclude), db, engine.PlanLiveRequest{
		Dialect: s.Dialect, Scope: s.scope(), Desired: s.Desired, Selection: selection.IDs, SelectNone: selection.None,
	})
	if err != nil {
		return artifact, fmt.Errorf("plan %s schema changes: %w", s.Dialect, err)
	}
	// A trigger can target an existing table outside the HCL. Complete scope
	// must not silently remove that table and its declared trigger together.
	for _, change := range artifact.Changes {
		if change.Action != "drop" || change.Kind != "table" {
			continue
		}
		for _, d := range s.Desired.Definitions {
			if d.Trigger != nil && change.Object == d.Name {
				return engine.Artifact{}, fmt.Errorf("%s: trigger %s targets table %s which the plan drops", d.Source, d.Trigger.Name, atlasdriver.NameString(d.Name))
			}
		}
	}
	return artifact, nil
}

// planUnreviewed is the plan an unreviewed apply runs: every planned change, but
// for the column drops of declared tables, which WithDrops alone allows.
func (s schemaStep) planUnreviewed(ctx context.Context, db engine.Querier) (unreviewedSelection, error) {
	full, err := s.plan(ctx, db, changeSelection{})
	if err != nil || s.AllowDrops {
		return unreviewedSelection{Artifact: &full}, err
	}
	return selectUnreviewed(full, true, func(selection changeSelection) (engine.Artifact, error) { return s.plan(ctx, db, selection) })
}

// run plans and applies the step. It is the unreviewed path: it acknowledges
// every destructive change of its own plan, so the scope and the declaration are
// the only bounds on what it may destroy. Lock contention is retried; units that
// committed stay committed and a retry skips them, because each unit is
// classified against the database before it runs.
func (s schemaStep) run(ctx context.Context, db *sql.DB) error {
	selected, err := s.planUnreviewed(ctx, db)
	if err != nil {
		return err
	}
	return s.applySelection(ctx, db, selected)
}

func (s schemaStep) applySelection(ctx context.Context, db *sql.DB, selected unreviewedSelection) error {
	log := logger.GetLogger("migrate")
	for _, warning := range selected.Warnings {
		log.Warnf("%s", warning)
	}
	artifact := *selected.Artifact
	for _, warning := range artifact.Warnings {
		log.Warnf("%s", warning)
	}
	if len(artifact.Units) == 0 && (artifact.Desired.Ownership == nil || !artifact.Desired.Ownership.Changed()) {
		log.Debugf("No schema changes detected")
		return nil
	}
	request := engine.ApplyRequest{
		Artifact: artifact, Hash: artifact.Hash, Acknowledgements: engine.Acknowledgements(artifact), LockTimeout: lockTimeout,
	}
	if s.Dialect == "postgres" {
		request.LockTimeout = postgresSchemaLockTimeout
	}
	err := retryOnLockContention(ctx, "apply schema changes", func() error {
		_, err := engine.Apply(atlasdriver.WithExclude(ctx, s.Exclude), db, request)
		return err
	})
	if err != nil {
		return fmt.Errorf("apply %d schema changes in %d units: %w", len(artifact.Changes), len(artifact.Units), err)
	}
	log.V(1).Infof("Applied %d schema changes in %d units", len(artifact.Changes), len(artifact.Units))
	return nil
}

// Zero uses the PostgreSQL dialect default. Tests can shorten the wait.
var postgresSchemaLockTimeout time.Duration

var lockTimeout = func() time.Duration {
	timeout, err := time.ParseDuration(migrationLockTimeout)
	if err != nil {
		panic(fmt.Sprintf("migrationLockTimeout %q is not a duration: %v", migrationLockTimeout, err))
	}
	return timeout
}()
