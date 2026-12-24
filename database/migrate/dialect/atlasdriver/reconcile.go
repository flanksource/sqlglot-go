package atlasdriver

import (
	"context"
	"fmt"
	"slices"

	"github.com/flanksource/sqlglot-go/migrate"
	"github.com/flanksource/sqlglot-go/migrate/engine"
)

// Reconcile spells the desired schema's attributes like the live ones where the
// database considers them equal (the backend decides which attributes, and how
// it asks). Native and the projection are rewritten together; a schema nothing
// changes in is returned as it is, so a second call is a no-op.
func (d *Dialect) Reconcile(ctx context.Context, q engine.Querier, current, desired migrate.Schema) (migrate.Schema, error) {
	if d.atlas.Reconcile == nil {
		return desired, nil
	}
	var tables engine.Diff
	var err error
	if slices.ContainsFunc(desired.Definitions, func(v migrate.Definition) bool { return v.View != nil || v.Function != nil || v.Trigger != nil }) {
		tables, err = d.tableDiff(current, desired)
		if err != nil {
			return migrate.Schema{}, err
		}
	}
	cur, err := d.load(current)
	if err != nil {
		return migrate.Schema{}, fmt.Errorf("current: %w", err)
	}
	des, err := d.decode(desired.Native)
	if err != nil {
		return migrate.Schema{}, fmt.Errorf("desired: %w", err)
	}
	keep := map[string]bool{}
	enums := map[string]bool{}
	for _, t := range desired.Tables {
		keep[t.Name.Name] = true
	}
	for _, def := range desired.Definitions {
		enums[def.Name.Name] = def.Kind == enumKind
	}
	desired.Definitions = slices.Clone(desired.Definitions)
	changed, err := d.atlas.Reconcile(ctx, q, cur, des, &desired, tables)
	if err != nil || !changed {
		return desired, err
	}
	native, err := d.encode(des)
	if err != nil {
		return migrate.Schema{}, fmt.Errorf("%s: reconcile desired schema: %w", d.Name(), err)
	}
	projected, err := d.project(des, keep, enums)
	if err != nil {
		return migrate.Schema{}, err
	}
	out := desired
	out.Native, out.Tables = native, projected.Tables
	for i := range out.Tables {
		j := slices.IndexFunc(desired.Tables, func(t migrate.Table) bool { return t.Name == out.Tables[i].Name })
		copyTableProperties(&out.Tables[i], desired.Tables[j])
	}
	return out, nil
}

// Atlas reprojects the structural members, so match extra properties by name.
func copyTableProperties(dst *migrate.Table, src migrate.Table) {
	dst.Partial, dst.Unlogged, dst.StorageParams = src.Partial, src.Unlogged, src.StorageParams
	for i, fk := range dst.ForeignKeys {
		if j := slices.IndexFunc(src.ForeignKeys, func(k migrate.ForeignKey) bool { return k.Name == fk.Name }); j >= 0 {
			dst.ForeignKeys[i].Deferrable = src.ForeignKeys[j].Deferrable
		}
	}
}
