package atlasdriver

import (
	"fmt"

	"ariga.io/atlas/sql/schema"
	"github.com/flanksource/sqlglot-go/migrate"
)

// DesiredHCLFile names declared HCL given as text in the errors that read it.
const DesiredHCLFile = "desired.hcl"

// SchemaFromHCL turns declared Atlas HCL into the schema the engine plans
// toward: canonical Native plus the projection of every table and enum type. A
// table's `partial = true` is read from the HCL before the Atlas evaluator sees
// it and kept on the projection (see partialAttr).
func (d *Dialect) SchemaFromHCL(hcl string) (migrate.Schema, error) {
	props := TableProperties{}
	source, partial, err := props.Split(d.Name(), DesiredHCLFile, hcl)
	if err != nil {
		return migrate.Schema{}, fmt.Errorf("%s: %w", d.Name(), err)
	}
	if d.atlas.ReadHCL != nil {
		desired, err := d.atlas.ReadHCL(d, source, partial)
		props.Attach(&desired)
		return desired, err
	}
	s, err := d.decode(source)
	if err != nil {
		return migrate.Schema{}, err
	}
	desired, err := d.SchemaFromAtlas(s)
	return WithPartial(desired, partial), err
}

// SchemaFromAtlas is SchemaFromHCL for a schema the caller already evaluated
// (with variables, remapped or projected to the dialect). It refuses what the
// engine does not manage instead of dropping it from the snapshot.
func (d *Dialect) SchemaFromAtlas(s *schema.Schema) (migrate.Schema, error) {
	if err := d.refuseUnmanaged(s); err != nil {
		return migrate.Schema{}, err
	}
	native, err := d.encode(s)
	if err != nil {
		return migrate.Schema{}, fmt.Errorf("%s: declared schema %q: %w", d.Name(), s.Name, err)
	}
	tables, enums := map[string]bool{}, map[string]bool{}
	for _, t := range s.Tables {
		tables[t.Name] = true
	}
	for _, o := range s.Objects {
		if e, ok := o.(*schema.EnumType); ok {
			enums[e.T] = true
		}
	}
	proj, err := d.project(s, tables, enums)
	if err != nil {
		return migrate.Schema{}, err
	}
	proj.Native = native
	return proj, nil
}

// refuseUnmanaged fails on a declared object the planner has no change model
// for: it would otherwise be marshalled into Native and never created.
func (d *Dialect) refuseUnmanaged(s *schema.Schema) error {
	if s == nil {
		return fmt.Errorf("%s: declared schema is nil", d.Name())
	}
	if n := len(s.Views) + len(s.Funcs) + len(s.Procs); n > 0 {
		return fmt.Errorf("%s: schema %q declares %d views, functions or procedures; declare them in SQL scripts", d.Name(), s.Name, n)
	}
	if s.Realm != nil && len(s.Realm.Objects) > 0 {
		return fmt.Errorf("%s: declared realm holds %d objects (extensions) the planner does not manage", d.Name(), len(s.Realm.Objects))
	}
	for _, o := range s.Objects {
		if _, ok := o.(*schema.EnumType); !ok {
			return fmt.Errorf("%s: schema %q declares a %T, which the planner does not manage", d.Name(), s.Name, o)
		}
	}
	return nil
}
