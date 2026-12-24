package atlasdriver

import (
	"fmt"
	"maps"
	"slices"

	"github.com/flanksource/sqlglot-go/migrate"
	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
)

// TableProperties holds PostgreSQL properties that Atlas cannot round-trip.
// Like partial, they follow table names across bundle schema remapping.
type TableProperties map[string]TableProperty

// TableProperty describes one table, with deferrability keyed by foreign key name.
type TableProperty struct {
	Unlogged      *bool
	StorageParams map[string]string
	Deferrable    map[string]string
}

// Attach annotates a freshly projected schema, skipping excluded objects.
func (props TableProperties) Attach(s *migrate.Schema) {
	for i := range s.Tables {
		t := &s.Tables[i]
		p, ok := props[t.Name.Name]
		if !ok {
			continue
		}
		t.Unlogged, t.StorageParams = p.Unlogged, p.StorageParams
		for j := range t.ForeignKeys {
			fk := &t.ForeignKeys[j]
			fk.Deferrable = p.Deferrable[fk.Name]
		}
	}
}

// Read extracts one file's properties and blanks their source in place before
// Atlas evaluation, preserving all remaining source locations.
func (props TableProperties) Read(dialect string, body *hclsyntax.Body, ctx *hcl.EvalContext, source []byte) error {
	enums := ctx.NewChild()
	enums.Variables = map[string]cty.Value{}
	for _, mode := range []string{"INITIALLY_IMMEDIATE", "INITIALLY_DEFERRED", "NOT_DEFERRABLE"} {
		enums.Variables[mode] = cty.StringVal(mode)
	}
	for _, table := range body.Blocks {
		if table.Type != "table" || len(table.Labels) == 0 {
			continue
		}
		name := table.Labels[len(table.Labels)-1]
		p := props[name]
		where := func(r hcl.Range) string {
			return fmt.Sprintf("%s:%d: table %q", r.Filename, r.Start.Line, name)
		}
		if a := table.Body.Attributes["storage_params"]; a != nil {
			return fmt.Errorf("%s: storage_params must be a PostgreSQL block", where(a.Range()))
		}
		if a := table.Body.Attributes["unlogged"]; a != nil {
			if dialect != "postgres" {
				return fmt.Errorf("%s: unlogged is only supported by postgres", where(a.Range()))
			}
			v, diag := a.Expr.Value(ctx)
			if diag.HasErrors() || !v.IsKnown() || v.IsNull() || v.Type() != cty.Bool {
				return fmt.Errorf("%s: unlogged must be true or false", where(a.Range()))
			}
			p.Unlogged = new(v.True())
			blankRange(source, a.Range())
		}
		for _, b := range table.Body.Blocks {
			switch b.Type {
			case "storage_params":
				if dialect != "postgres" {
					return fmt.Errorf("%s: storage_params is only supported by postgres", where(b.Range()))
				}
				if p.StorageParams != nil || len(b.Labels) != 0 || len(b.Body.Blocks) != 0 {
					return fmt.Errorf("%s: expected a single unlabeled storage_params block containing only attributes", where(b.Range()))
				}
				p.StorageParams = map[string]string{}
				for _, key := range slices.Sorted(maps.Keys(b.Body.Attributes)) {
					a := b.Body.Attributes[key]
					v, diag := a.Expr.Value(ctx)
					if diag.HasErrors() {
						return fmt.Errorf("%s: storage_params.%s: %s", where(a.Range()), key, diag.Error())
					}
					value, err := storageValue(key, v)
					if err != nil {
						return fmt.Errorf("%s: storage_params: %w", where(a.Range()), err)
					}
					p.StorageParams[key] = value
				}
				blankRange(source, b.Range())
			case "foreign_key":
				a := b.Body.Attributes["deferrable"]
				if a == nil {
					continue
				}
				if dialect != "postgres" {
					return fmt.Errorf("%s: deferrable is only supported by postgres", where(a.Range()))
				}
				if len(b.Labels) != 1 || b.Labels[0] == "" {
					return fmt.Errorf("%s: deferrable requires a named foreign_key", where(a.Range()))
				}
				v, diag := a.Expr.Value(enums)
				if diag.HasErrors() || !v.IsKnown() || v.IsNull() || v.Type() != cty.String || enums.Variables[v.AsString()] == cty.NilVal {
					return fmt.Errorf("%s: foreign_key %q: deferrable must be INITIALLY_IMMEDIATE, INITIALLY_DEFERRED or NOT_DEFERRABLE", where(a.Range()), b.Labels[0])
				}
				if p.Deferrable == nil {
					p.Deferrable = map[string]string{}
				}
				p.Deferrable[b.Labels[0]] = v.AsString()
				blankRange(source, a.Range())
			}
		}
		if p.Unlogged != nil || p.StorageParams != nil || p.Deferrable != nil {
			props[name] = p
		}
	}
	return nil
}
