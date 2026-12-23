package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/flanksource/sqlglot-go/internal/migrationprogress"
	"github.com/flanksource/sqlglot-go/migrate"
)

type PlanLiveRequest struct {
	Dialect   string
	Scope     Scope
	Desired   migrate.Schema
	Selection []string
	// SelectNone plans no change at all (see PlanRequest.SelectNone).
	SelectNone bool
	Atomic     bool
	// TableOnly disallows changes and dependent rebuilds outside Scope.Objects.
	TableOnly bool
}

// PlanLive reads capabilities, the current schema and the live dependents of
// the columns the selected changes force, then plans. Dependents that sit on
// objects outside the scope are inspected again and carried as context, so the
// baseline holds everything a unit will touch. Inspection refusals go to Plan,
// which fails only when a planned change or rebuild touches one.
func PlanLive(ctx context.Context, q Querier, req PlanLiveRequest) (_ Artifact, returnErr error) {
	ctx, finish := migrationprogress.Start(ctx, "Plan live schema")
	defer func() { finish(returnErr) }()
	if err := CheckFunctionDefaults(req.Desired); err != nil {
		return Artifact{}, err
	}
	// A failed function or deferred view must roll back the tables too.
	functions := !req.TableOnly && slices.ContainsFunc(req.Desired.Definitions, func(d migrate.Definition) bool { return d.Function != nil })
	if functions {
		req.Atomic = true
	}
	if req.TableOnly {
		if req.Scope.Mode != ScopeDeclared || len(req.Scope.Objects) == 0 {
			return Artifact{}, fmt.Errorf("table-only planning requires a declared table selection")
		}
		req.Scope.Objects = canonicalNames(req.Scope.Objects)
		req.Desired = migrate.Schema{Tables: narrow(req.Desired, req.Scope.Objects).Tables, Native: req.Desired.Native}
		if len(req.Desired.Tables) != len(req.Scope.Objects) {
			return Artifact{}, fmt.Errorf("table-only planning requires each selected table to be declared in the desired schema")
		}
	}
	d, err := Lookup(req.Dialect)
	if err != nil {
		return Artifact{}, err
	}
	caps, err := d.Capabilities(ctx, q)
	if err != nil {
		return Artifact{}, fmt.Errorf("engine: %s capabilities: %w", req.Dialect, err)
	}
	scope := req.Scope
	if scope.Mode == ScopeDeclared && len(scope.Objects) == 0 {
		scope.Objects = canonicalNames(schemaObjects(req.Desired))
	}
	readScope := scope
	var references []migrate.Name
	if req.TableOnly {
		references = tableReferences(req.Desired.Tables, scope.Objects)
		for _, reference := range references {
			if !slices.Contains(scope.Schemas, reference.Schema) {
				return Artifact{}, &TableScopeError{Object: reference, Reason: "foreign key references a table outside the target schema"}
			}
		}
		readScope.Objects = canonicalNames(slices.Concat(scope.Objects, references))
	}
	var insp Inspection
	// A declared scope preserves what is not declared, so with nothing declared
	// there is nothing to compare.
	if scope.Mode != ScopeDeclared || len(scope.Objects) > 0 {
		migrationprogress.Update(ctx, "Inspecting target schema", 0, 0)
		if insp, err = d.Inspect(ctx, q, readScope); err != nil {
			return Artifact{}, fmt.Errorf("engine: %s inspect: %w", req.Dialect, err)
		}
	}
	if err := checkTableReferences(insp.Schema, req.Desired.Tables, references); err != nil {
		return Artifact{}, err
	}
	desired, err := d.Reconcile(ctx, q, insp.Schema, req.Desired)
	if err != nil {
		return Artifact{}, fmt.Errorf("engine: %s reconcile: %w", req.Dialect, err)
	}
	plan := PlanRequest{
		Dialect: req.Dialect, Scope: scope, Context: references, Current: insp.Schema, Desired: desired,
		Selection: req.Selection, SelectNone: req.SelectNone, Refusals: insp.Refusals, Capabilities: caps, Atomic: req.Atomic,
	}
	columns, err := selectedForcingColumns(d, plan)
	if err != nil {
		return Artifact{}, err
	}
	if len(columns) > 0 {
		migrationprogress.Update(ctx, "Resolving schema dependencies", 0, 0)
		if err = readDependents(ctx, d, q, &plan, columns, req.TableOnly); err != nil {
			return Artifact{}, err
		}
		if len(plan.Context) > 0 {
			if plan.Desired, err = d.Reconcile(ctx, q, plan.Current, req.Desired); err != nil {
				return Artifact{}, fmt.Errorf("engine: %s reconcile: %w", req.Dialect, err)
			}
		}
	}
	migrationprogress.Update(ctx, "Building schema changes", 0, 0)
	artifact, err := Plan(plan)
	if functions && slices.ContainsFunc(artifact.Units, func(u Unit) bool { return !u.Transactional }) {
		return Artifact{}, fmt.Errorf("cannot apply functions atomically with non-transactional statements; split the migration")
	}
	if req.TableOnly {
		var partner *foreignKeyPartnerError
		switch {
		case err == nil:
			err = checkTableChanges(artifact)
		case errors.As(err, &partner) && !slices.Contains(scope.Objects, partner.partner.Table):
			err = &TableScopeError{Object: partner.partner.Table, Reason: partner.Error()}
		}
	}
	return artifact, err
}

func readDependents(ctx context.Context, d Dialect, q Querier, plan *PlanRequest, columns []ColumnRef, tableOnly bool) error {
	var err error
	if plan.Dependents, err = d.Dependents(ctx, q, plan.Current, columns); err != nil {
		return fmt.Errorf("engine: %s dependents: %w", plan.Dialect, err)
	}
	if tableOnly {
		for _, dependent := range plan.Dependents {
			if !slices.Contains(plan.Scope.Objects, dependent.Table) {
				return &TableScopeError{Object: dependent.Table, Reason: "a dependency must be rebuilt on an excluded object"}
			}
		}
	}
	return addContext(ctx, d, q, plan)
}

// CheckFunctionDefaults runs before a selection can discard declarations.
func CheckFunctionDefaults(s migrate.Schema) error {
	for _, d := range s.Definitions {
		if d.Function != nil && slices.ContainsFunc(d.Function.Args, func(a migrate.FunctionArg) bool { return a.Default != "" }) {
			return fmt.Errorf("postgres: function %q.%q(%s): argument defaults are supported only for offline SQL generation", d.Name.Schema, d.Name.Name, strings.Join(d.Function.InputTypes(), ", "))
		}
	}
	return nil
}

// addContext inspects the tables and views the live dependents sit on (and the
// tables their foreign keys reference) when the scope's inspection did not
// return them, and merges what it finds into plan.Current as context.
func addContext(ctx context.Context, d Dialect, q Querier, plan *PlanRequest) error {
	have := schemaObjects(plan.Current)
	var missing []migrate.Name
	for _, dep := range plan.Dependents {
		names := []migrate.Name{dep.Table}
		if dep.ForeignKey != nil {
			names = append(names, dep.ForeignKey.References)
		}
		for _, n := range names {
			if !slices.Contains(have, n) && !slices.Contains(missing, n) {
				missing = append(missing, n)
			}
		}
	}
	if missing = withoutForeignRebuilds(missing, plan.Dependents, plan.Scope.Schemas); len(missing) == 0 {
		return nil
	}
	insp, err := d.Inspect(ctx, q, Scope{Mode: ScopeDeclared, Schemas: plan.Scope.Schemas, Objects: missing})
	if err != nil {
		return fmt.Errorf("engine: %s inspect dependent objects: %w", plan.Dialect, err)
	}
	found := narrow(insp.Schema, missing)
	plan.Current.Tables = append(plan.Current.Tables, found.Tables...)
	plan.Current.Definitions = append(plan.Current.Definitions, found.Definitions...)
	plan.Current.Sequences = append(plan.Current.Sequences, found.Sequences...)
	plan.Current.TableTypes = append(plan.Current.TableTypes, found.TableTypes...)
	plan.Context = canonicalNames(slices.Concat(plan.Context, schemaObjects(found)))
	plan.Refusals = append(plan.Refusals, insp.Refusals...)
	return nil
}

func selectedForcingColumns(d Dialect, req PlanRequest) ([]ColumnRef, error) {
	req, err := canonicalRequest(req)
	if err != nil {
		return nil, err
	}
	diff, err := d.Diff(req.Current, req.Desired)
	if err != nil {
		return nil, fmt.Errorf("engine: %s diff: %w", req.Dialect, err)
	}
	res, err := resolveChanges(diff, req)
	if err != nil {
		return nil, err
	}
	forcings, err := selectedForcings(diff, res.selected)
	if err != nil {
		return nil, err
	}
	return forcingColumns(forcings), nil
}

func forcingColumns(forcings []Forcing) []ColumnRef {
	var columns []ColumnRef
	for _, f := range forcings {
		columns = append(columns, f.Columns...)
	}
	slices.SortFunc(columns, compareColumnRef)
	return slices.Compact(columns)
}
