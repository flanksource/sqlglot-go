package postgres

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/flanksource/sqlglot-go/database/migrate/dialect/atlasdriver"
	"github.com/flanksource/sqlglot-go/migrate"
	"github.com/flanksource/sqlglot-go/migrate/engine"
)

type definitionDiff struct {
	engine.Diff
	changes     []migrate.Change
	definitions map[string]migrate.Definition
	removals    map[string]migrate.DefinitionDrop
}

func diffViews(current, desired migrate.Schema, tables engine.Diff) (engine.Diff, error) {
	tables, err := diffProperties(current, desired, tables)
	if err != nil {
		return nil, err
	}
	p := &definitionDiff{Diff: tables, definitions: map[string]migrate.Definition{}}
	if o := desired.Ownership; o != nil {
		p.removals = make(map[string]migrate.DefinitionDrop)
		for _, drop := range o.Drops {
			id, _ := json.Marshal([]string{"drop", drop.Kind, o.Schema, drop.Name, drop.Member})
			c := migrate.Change{ID: string(id), Object: migrate.Name{Schema: o.Schema, Name: drop.Name}, Action: "drop", Kind: drop.Kind, Member: drop.Member, Destructive: true, Reason: "Removing recorded definition: " + drop.SQL}
			p.changes = append(p.changes, c)
			p.removals[c.ID] = drop
		}
	}
	for _, d := range desired.Definitions {
		action, member := "add", ""
		switch {
		case d.Trigger != nil:
			b := d.Trigger.Binding
			if b == nil {
				return nil, fmt.Errorf("trigger %s needs live PostgreSQL planning", triggerTarget(d))
			}
			if len(b.Statements) == 0 {
				continue
			}
			if b.Baseline != "" {
				action = "modify"
			}
			member = d.Trigger.Name
		case d.Function != nil:
			b := d.Function.Binding
			if b == nil {
				return nil, fmt.Errorf("function %s needs live PostgreSQL planning", functionSignature(d))
			}
			if !b.Changed && len(b.Permissions) == 0 {
				continue
			}
			if b.Baseline != "" {
				action = "modify"
			}
			member = "(" + strings.Join(d.Function.InputTypes(), ", ") + ")"
		case d.View != nil:
			if d.View.Binding == nil {
				return nil, fmt.Errorf("view %s needs live PostgreSQL planning", atlasdriver.NameString(d.Name))
			}
			if !d.View.Binding.Changed {
				continue
			}
			if slices.ContainsFunc(current.Definitions, func(old migrate.Definition) bool { return old.Name == d.Name && old.Kind == viewKind }) {
				action = "modify"
			}
		default:
			continue
		}
		id, err := json.Marshal([]string{action, d.Kind, d.Name.Schema, d.Name.Name, member})
		if err != nil {
			return nil, err
		}
		c := migrate.Change{ID: string(id), Object: d.Name, Action: action, Kind: d.Kind, Member: member}
		p.changes = append(p.changes, c)
		p.definitions[c.ID] = d
	}
	if len(p.changes) == 0 {
		return tables, nil
	}
	all := p.Changes()
	for i, c := range p.changes {
		d := p.definitions[c.ID]
		if d.Function != nil && needs(d, d, d.Name) {
			return nil, fmt.Errorf("dependency cycle at function %s", functionSignature(d))
		}
		for _, other := range all {
			if other.Action != "drop" && needs(d, p.definitions[other.ID], other.Object) &&
				(other.Kind == "function" || other.Kind == "enum" || other.Kind == viewKind || other.Kind == "table" || other.Kind == "column") {
				p.changes[i].Requires = append(p.changes[i].Requires, other.ID)
			}
		}
	}
	return p, nil
}

func (p *definitionDiff) Changes() []migrate.Change {
	return slices.Concat(p.Diff.Changes(), p.changes)
}

func needs(d, other migrate.Definition, n migrate.Name) bool {
	if other.Trigger != nil {
		return false
	}
	if other.Function != nil {
		return slices.Contains(d.Calls, functionSignature(other)) || slices.Contains(d.DependsOnFunctions, other.Name)
	}
	return slices.Contains(d.Dependencies, n)
}

func (p *definitionDiff) Forcing() []engine.Forcing {
	out := p.Diff.Forcing()
	for _, c := range p.changes {
		d := p.definitions[c.ID]
		if d.Function != nil {
			if b := d.Function.Binding; len(b.Restore) > 0 {
				out = append(out, engine.Forcing{Change: c.ID, Columns: []engine.ColumnRef{{Table: c.Object, Function: b.Identity}}})
			}
		} else if d.View != nil && len(d.View.Binding.Restore) > 0 {
			out = append(out, engine.Forcing{Change: c.ID, Columns: []engine.ColumnRef{{Table: c.Object}}})
		}
	}
	return out
}

func (p *definitionDiff) Lower(selection []string, rebuilds []engine.Rebuild) ([]engine.Op, error) {
	// A partial selection must not silently restore a declared reader from
	// its old catalog query when a selected change forces it to be rebuilt.
	for _, r := range rebuilds {
		if r.Dependent.Kind == engine.DependentView && slices.ContainsFunc(p.changes, func(c migrate.Change) bool { return c.Kind == viewKind && c.Object == r.Dependent.Table }) {
			return nil, fmt.Errorf("select the declared view %s with the change that rebuilds it", atlasdriver.NameString(r.Dependent.Table))
		}
	}
	tables := slices.DeleteFunc(slices.Clone(selection), func(id string) bool { return p.definitions[id].Kind != "" || p.removals[id].Kind != "" })
	ops, err := p.Diff.Lower(tables, rebuilds)
	if err != nil {
		return nil, err
	}
	for _, c := range p.changes {
		if c.Action == "drop" || !slices.Contains(selection, c.ID) {
			continue
		}
		d := p.definitions[c.ID]
		name := atlasdriver.NameString(d.Name)
		create := engine.Op{ID: c.ID + "#create", Change: c.ID, Object: d.Name, Phase: engine.PhaseCreate}
		if d.Trigger != nil {
			if d.Trigger.Binding.Rebuild {
				drop := engine.Op{ID: c.ID + "#drop", Change: c.ID, Object: d.Name, Phase: engine.PhaseDrop, Statements: []engine.Statement{{SQL: "DROP TRIGGER " + triggerTarget(d), Source: d.Source}}}
				ops = append(ops, drop)
				create.Requires = []string{drop.ID}
			}
			for _, stmt := range d.Trigger.Binding.Statements {
				create.Statements = append(create.Statements, engine.Statement{SQL: stmt.SQL, Source: stmt.Source})
			}
			ops = append(ops, create)
			continue
		}
		if d.Function != nil {
			if d.Function.Binding.Changed {
				stmts, err := CreateStatements(d)
				if err != nil {
					return nil, err
				}
				if restore := d.Function.Binding.Restore; len(restore) > 0 {
					drop := engine.Op{ID: c.ID + "#drop", Change: c.ID, Object: d.Name, Phase: engine.PhaseDrop, Statements: []engine.Statement{{SQL: "DROP FUNCTION " + functionSignature(d)}}}
					ops = append(ops, drop)
					create.Requires = []string{drop.ID}
					stmts = append(stmts, restore...)
				} else if c.Action == "modify" {
					stmts[0] = createVerb(stmts[0], false, true)
				}
				create.Statements = append(create.Statements, engine.Statement{SQL: "SET LOCAL check_function_bodies = on"})
				for _, sql := range stmts {
					create.Statements = append(create.Statements, engine.Statement{SQL: sql})
				}
				create.Statements = append(create.Statements, engine.Statement{SQL: "SET LOCAL check_function_bodies = off"})
			}
			for _, stmt := range d.Function.Binding.Permissions {
				create.Statements = append(create.Statements, engine.Statement{SQL: stmt.SQL, Source: stmt.Source})
			}
			ops = append(ops, create)
			continue
		}
		verb := "CREATE VIEW "
		if len(d.View.Binding.Restore) > 0 {
			drop := engine.Op{ID: c.ID + "#drop", Change: c.ID, Object: d.Name, Phase: engine.PhaseDrop, Statements: []engine.Statement{{SQL: "DROP VIEW " + name}}}
			ops = append(ops, drop)
			create.Requires = []string{drop.ID}
		} else if c.Action == "modify" {
			verb = "CREATE OR REPLACE VIEW "
		}
		create.Statements = []engine.Statement{{SQL: viewSQL(d, verb)}}
		for _, sql := range d.View.Binding.Restore {
			create.Statements = append(create.Statements, engine.Statement{SQL: sql})
		}
		if len(d.Comments) > 0 {
			for _, c := range d.Comments {
				create.Statements = append(create.Statements, engine.Statement{SQL: c.SQL})
			}
		} else if d.View.Comment != "" {
			create.Statements = append(create.Statements, engine.Statement{SQL: viewComment(d)})
		}
		ops = append(ops, create)
	}
	// Drops follow the old graph in reverse. Creates follow the new one:
	// a rewritten view can stop reading a column the table change removes.
	tableChanges := make(map[string]migrate.Change)
	for _, c := range p.Diff.Changes() {
		tableChanges[c.ID] = c
	}
	for i, op := range ops {
		d, ok := p.definitions[op.Change]
		if !ok {
			continue
		}
		for j, other := range ops {
			if op.Change == other.Change || p.definitions[other.Change].Trigger != nil {
				continue
			}
			// A trigger can switch functions or stop reading a dropped column.
			// Bracket the other DDL without relying on its new dependencies.
			if d.Trigger != nil {
				if op.Phase == engine.PhaseDrop {
					ops[j].Requires = append(ops[j].Requires, op.ID)
				} else {
					ops[i].Requires = append(ops[i].Requires, other.ID)
				}
				continue
			}
			if d.Function != nil && op.Phase == engine.PhaseCreate && other.Phase != engine.PhaseDrop && readsFunction(tableChanges[other.Change], d.Function.Binding.TableReaders) {
				ops[j].Requires = append(ops[j].Requires, op.ID)
				continue
			}
			before := d.View != nil && slices.Contains(d.View.Binding.Before, other.Object)
			if op.Phase == engine.PhaseDrop && before && (other.Phase == engine.PhaseDrop || other.Phase == engine.PhaseAlter) {
				ops[j].Requires = append(ops[j].Requires, op.ID)
			}
			if op.Phase == engine.PhaseCreate && (before && other.Phase != engine.PhaseCreate || needs(d, p.definitions[other.Change], other.Object)) {
				ops[i].Requires = append(ops[i].Requires, other.ID)
			}
		}
	}
	return p.lowerRemovals(ops, selection)
}

func readsFunction(c migrate.Change, readers []migrate.DefinitionKey) bool {
	if c.Kind == "table" && c.Action == "add" {
		return slices.ContainsFunc(readers, func(r migrate.DefinitionKey) bool { return r.Name == c.Object.Name })
	}
	return slices.Contains(readers, migrate.DefinitionKey{Kind: c.Kind, Name: c.Object.Name, Member: c.Member})
}

func viewSQL(d migrate.Definition, verb string) string {
	if d.CreateSQL != "" {
		return createVerb(d.CreateSQL, false, verb == "CREATE OR REPLACE VIEW ")
	}
	return verb + atlasdriver.NameString(d.Name) + viewHeader(d.View) + bodyMarker + strings.TrimSuffix(d.SQL, ";")
}

func viewComment(d migrate.Definition) string {
	return "COMMENT ON VIEW " + atlasdriver.NameString(d.Name) + " IS '" + strings.ReplaceAll(d.View.Comment, "'", "''") + "'"
}

func viewHeader(v *migrate.View) string {
	var cols, opts []string
	for _, c := range v.Columns {
		cols = append(cols, atlasdriver.QuoteIdent(c.Name))
	}
	if v.SecurityBarrier {
		opts = append(opts, "security_barrier=true")
	}
	if v.SecurityInvoker {
		opts = append(opts, "security_invoker=true")
	}
	if v.CheckOption != "" {
		opts = append(opts, "check_option="+strings.ToLower(v.CheckOption))
	}
	var header string
	if len(cols) > 0 {
		header = " (" + strings.Join(cols, ", ") + ")"
	}
	if len(opts) > 0 {
		header += " WITH (" + strings.Join(opts, ", ") + ")"
	}
	return header
}
