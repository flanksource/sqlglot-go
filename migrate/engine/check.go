package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/flanksource/sqlglot-go/migrate"
)

type UnitState string

const (
	UnitApplied UnitState = "applied"
	UnitPending UnitState = "pending"
)

// DriftError reports a unit whose objects are neither at the artifact's
// baseline nor at its desired state.
type DriftError struct {
	Unit    string
	Objects []migrate.Name
	Changes []migrate.Change
}

func (e *DriftError) Error() string {
	ids := make([]string, 0, len(e.Changes))
	for _, c := range e.Changes {
		ids = append(ids, c.ID)
	}
	return fmt.Sprintf("schema for %s has drifted from the artifact baseline: %d catalog changes since preview (%s)",
		unitObjectNames(e.Objects), len(e.Changes), strings.Join(ids, "; "))
}

// PartialError reports a unit whose own changes are in place but a dependent
// it dropped to make them is missing or differs: it is neither applied nor
// pending, and re-running it would not bring the dependent back.
type PartialError struct {
	Unit    string
	Objects []migrate.Name
	Missing []Dependent
}

func (e *PartialError) Error() string {
	lines := make([]string, len(e.Missing))
	for i, d := range e.Missing {
		lines[i] = fmt.Sprintf("%s %s dropped by this unit and not re-created", d.Kind, dependentLabel(d))
	}
	return fmt.Sprintf("schema for %s is partially applied: %s", unitObjectNames(e.Objects), strings.Join(lines, "; "))
}

func unitObjectNames(objects []migrate.Name) string {
	names := make([]string, len(objects))
	for i, object := range objects {
		names[i] = nameLabel(object)
	}
	return strings.Join(names, ", ")
}

// Check classifies every unit of a validated artifact against the database as
// applied or pending. A unit that is in neither state is a *DriftError or a
// *PartialError.
func Check(ctx context.Context, q Querier, a Artifact) (map[string]UnitState, error) {
	if err := Validate(a); err != nil {
		return nil, err
	}
	d, err := Lookup(a.Dialect)
	if err != nil {
		return nil, err
	}
	states := make(map[string]UnitState, len(a.Units))
	for _, u := range a.Units {
		if states[u.ID], err = classifyUnit(ctx, d, q, a, u); err != nil {
			return nil, err
		}
	}
	return states, nil
}

// classifyUnit inspects only the unit's objects and diffs both sides narrowed
// to them. The unit is applied when the diff to desired no longer holds any of
// its own changes and every dependent it rebuilt is back, pending when its
// objects still equal the baseline, and drifted otherwise.
func classifyUnit(ctx context.Context, d Dialect, q Querier, a Artifact, u Unit) (UnitState, error) {
	own := ownChanges(a, u)
	subject := unitObjectNames(u.Objects)
	if len(own) == 0 {
		return "", fmt.Errorf("schema for %s has no planned change", subject)
	}
	desired := narrow(a.Desired, u.Objects)
	refs := slices.DeleteFunc(tableReferences(desired.Tables, a.Scope.Objects), func(name migrate.Name) bool {
		return !slices.Contains(a.Context, name)
	})
	readScope := Scope{Mode: ScopeDeclared, Schemas: a.Scope.Schemas, Objects: withoutForeignRebuilds(u.Objects, a.Dependents, a.Scope.Schemas)}
	if len(refs) > 0 {
		readScope.Objects = canonicalNames(slices.Concat(readScope.Objects, refs))
	}
	insp, err := d.Inspect(ctx, q, readScope)
	if err != nil {
		return "", fmt.Errorf("inspect schema for %s: %w", subject, err)
	}
	if err := checkTableReferences(insp.Schema, desired.Tables, refs); err != nil {
		return "", err
	}
	actual := narrow(insp.Schema, u.Objects)
	desired, err = d.Reconcile(ctx, q, actual, desired)
	if err != nil {
		return "", fmt.Errorf("reconcile schema for %s: %w", subject, err)
	}
	toDesired, err := d.Diff(actual, desired)
	if err != nil {
		return "", fmt.Errorf("compare schema for %s to desired state: %w", subject, err)
	}
	if !slices.ContainsFunc(toDesired.Changes(), func(c migrate.Change) bool { return own[c.ID] }) {
		if err := verifyRebuilt(ctx, d, q, a, u, actual); err != nil {
			return "", err
		}
		return UnitApplied, nil
	}
	toBaseline, err := d.Diff(actual, narrow(a.Baseline, u.Objects))
	if err != nil {
		return "", fmt.Errorf("compare schema for %s to baseline: %w", subject, err)
	}
	if drifted := toBaseline.Changes(); len(drifted) > 0 {
		return "", &DriftError{Unit: u.ID, Objects: u.Objects, Changes: drifted}
	}
	return UnitPending, nil
}

// ownChanges are the unit's planned changes other than forced rebuilds, which
// no diff of the database lists.
func ownChanges(a Artifact, u Unit) map[string]bool {
	own := map[string]bool{}
	for _, id := range u.Changes {
		if !slices.ContainsFunc(a.Changes, func(c migrate.Change) bool { return c.ID == id && c.Action == actionRebuild }) {
			own[id] = true
		}
	}
	return own
}

// verifyRebuilt requires every dependent the unit rebuilt to exist again with
// the definition the artifact recorded; a diff of declared objects cannot see
// an undeclared index or foreign key that was dropped and never re-created.
func verifyRebuilt(ctx context.Context, d Dialect, q Querier, a Artifact, u Unit, actual migrate.Schema) error {
	rebuilt, err := rebuiltIn(a, u)
	if err != nil || len(rebuilt) == 0 {
		return err
	}
	var columns []ColumnRef
	for _, dep := range rebuilt {
		columns = append(columns, dep.On...)
	}
	slices.SortFunc(columns, compareColumnRef)
	live, err := d.Dependents(ctx, q, actual, slices.Compact(columns))
	if err != nil {
		return fmt.Errorf("read schema dependents of %s: %w", unitObjectNames(u.Objects), err)
	}
	var missing []Dependent
	for _, dep := range rebuilt {
		i := slices.IndexFunc(live, func(l Dependent) bool { return compareDependent(l, dep) == 0 })
		if i < 0 {
			missing = append(missing, dep)
			continue
		}
		same, err := d.SameDependent(dep, live[i])
		if err != nil {
			return err
		}
		if !same {
			missing = append(missing, dep)
		}
	}
	if len(missing) > 0 {
		return &PartialError{Unit: u.ID, Objects: u.Objects, Missing: missing}
	}
	return nil
}

// rebuiltIn matches the unit's rebuild changes to the artifact's dependents.
func rebuiltIn(a Artifact, u Unit) ([]Dependent, error) {
	var out []Dependent
	for _, c := range a.Changes {
		if c.Action != actionRebuild || !slices.Contains(u.Changes, c.ID) {
			continue
		}
		probe := Dependent{Kind: DependentKind(c.Kind), Table: c.Object, Name: c.Member}
		i := slices.IndexFunc(a.Dependents, func(dep Dependent) bool { return compareDependent(dep, probe) == 0 })
		if i < 0 {
			return nil, fmt.Errorf("%s has no recorded dependent", schemaChangeName(c))
		}
		out = append(out, a.Dependents[i])
	}
	return out, nil
}

// SameDefinition compares what two dependents re-create by canonical JSON; On
// and Refusal describe why one was found, not what it is. Dialects delegate to
// it from SameDependent when they have no looser rule.
func SameDefinition(a, b Dependent) (bool, error) {
	type definition struct {
		Index      *migrate.Index
		ForeignKey *migrate.ForeignKey
		Check      *migrate.Check
		Definition string
	}
	left, err := json.Marshal(definition{a.Index, a.ForeignKey, a.Check, a.Definition})
	if err != nil {
		return false, fmt.Errorf("engine: compare dependent %s: %w", dependentLabel(a), err)
	}
	right, err := json.Marshal(definition{b.Index, b.ForeignKey, b.Check, b.Definition})
	if err != nil {
		return false, fmt.Errorf("engine: compare dependent %s: %w", dependentLabel(b), err)
	}
	return string(left) == string(right), nil
}
