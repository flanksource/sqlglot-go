package postgres

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/flanksource/sqlglot-go/database/migrate/dialect/atlasdriver"
	"github.com/flanksource/sqlglot-go/migrate"
	"github.com/flanksource/sqlglot-go/migrate/engine"
)

// A property of a new table or replacement key belongs to the structural
// change: selecting that change must never leave the new object at defaults.
type propertyDiff struct {
	engine.Diff
	current, desired map[migrate.Name]migrate.Table
	changes          []migrate.Change
	statements       map[string][]engine.Statement
	unlogged         map[migrate.Name]bool
	warnings         []string
}

func diffProperties(current, desired migrate.Schema, base engine.Diff) (engine.Diff, error) {
	p := &propertyDiff{
		Diff: base, statements: map[string][]engine.Statement{}, unlogged: map[migrate.Name]bool{},
		current: map[migrate.Name]migrate.Table{}, desired: map[migrate.Name]migrate.Table{},
	}
	for _, t := range current.Tables {
		p.current[t.Name] = t
	}
	creates := map[migrate.Name]string{}
	keys := map[migrate.Name]map[string]string{}
	for _, c := range base.Changes() {
		switch {
		case c.Kind == "table" && c.Action == "add":
			creates[c.Object] = c.ID
		case c.Kind == "foreign-key" && c.Action != "drop":
			if keys[c.Object] == nil {
				keys[c.Object] = map[string]string{}
			}
			keys[c.Object][c.Member] = c.ID
		}
	}
	for _, t := range desired.Tables {
		p.desired[t.Name] = t
		old, create := p.current[t.Name], creates[t.Name]
		if t.Unlogged != nil {
			p.unlogged[t.Name] = *t.Unlogged
			if create == "" && (old.Unlogged != nil && *old.Unlogged) != *t.Unlogged {
				mode := "LOGGED"
				if *t.Unlogged {
					mode = "UNLOGGED"
				}
				p.alter(t.Name, "persistence", "", "", "SET "+mode)
			}
		}
		storage, err := storageClause(old.StorageParams, t.StorageParams)
		if err != nil {
			return nil, fmt.Errorf("table %s: %w", t.Name.Name, err)
		}
		if storage != "" {
			p.alter(t.Name, "storage-params", "", create, storage)
		}
		for _, fk := range t.ForeignKeys {
			if fk.Deferrable == "" {
				continue
			}
			owner := cmp.Or(keys[t.Name][fk.Name], create)
			mode := "NOT_DEFERRABLE"
			if owner == "" {
				for _, k := range old.ForeignKeys {
					if k.Name == fk.Name && k.Deferrable != "" {
						mode = k.Deferrable
					}
				}
			}
			if mode == fk.Deferrable {
				continue
			}
			clause := "NOT DEFERRABLE"
			switch fk.Deferrable {
			case "NOT_DEFERRABLE":
			case "INITIALLY_IMMEDIATE", "INITIALLY_DEFERRED":
				clause = "DEFERRABLE " + strings.ReplaceAll(fk.Deferrable, "_", " ")
			default:
				return nil, fmt.Errorf("invalid deferrable mode %q", fk.Deferrable)
			}
			p.alter(t.Name, "foreign-key", fk.Name, owner, "ALTER CONSTRAINT "+atlasdriver.QuoteIdent(fk.Name)+" "+clause)
		}
	}
	if len(p.statements) == 0 && len(p.unlogged) == 0 {
		return base, nil
	}
	return p, nil
}

func storageClause(live, desired map[string]string) (string, error) {
	var set, reset []string
	for _, key := range slices.Sorted(maps.Keys(desired)) {
		value := desired[key]
		if err := atlasdriver.ValidateStorageParam(key, value); err != nil {
			return "", err
		}
		if live[key] == value {
			continue
		}
		if value == "" {
			reset = append(reset, key)
		} else {
			set = append(set, key+" = "+value)
		}
	}
	var clauses []string
	if len(set) > 0 {
		clauses = append(clauses, "SET ("+strings.Join(set, ", ")+")")
	}
	if len(reset) > 0 {
		clauses = append(clauses, "RESET ("+strings.Join(reset, ", ")+")")
	}
	return strings.Join(clauses, ", "), nil
}

func (p *propertyDiff) alter(table migrate.Name, kind, member, owner, clause string) {
	if owner == "" {
		id, _ := json.Marshal([]string{"modify", kind, table.Schema, table.Name, member})
		owner = string(id)
		p.changes = append(p.changes, migrate.Change{ID: owner, Object: table, Action: "modify", Kind: kind, Member: member})
	}
	p.statements[owner] = append(p.statements[owner], engine.Statement{SQL: "ALTER TABLE " + atlasdriver.NameString(table) + " " + clause})
}

func (p *propertyDiff) Changes() []migrate.Change { return slices.Concat(p.Diff.Changes(), p.changes) }
func (p *propertyDiff) Warnings() []string        { return p.warnings }

func (p *propertyDiff) Lower(selection []string, rebuilds []engine.Rebuild) ([]engine.Op, error) {
	ids := slices.Clone(selection)
	properties := make([]engine.Op, 0, len(p.changes))
	rewrites := map[migrate.Name]*engine.Op{}
	p.warnings = nil
	for _, c := range p.changes {
		if i := slices.Index(ids, c.ID); i >= 0 {
			ids = slices.Delete(ids, i, i+1)
			properties = append(properties, engine.Op{ID: c.ID + "#alter", Object: c.Object, Change: c.ID, Phase: engine.PhaseAlter, Statements: p.statements[c.ID]})
			if c.Kind == "persistence" {
				rewrites[c.Object] = &properties[len(properties)-1]
				p.warnings = append(p.warnings, p.statements[c.ID][0].SQL+" rewrites the entire table under an ACCESS EXCLUSIVE lock")
			}
		}
	}
	ops, err := p.Diff.Lower(ids, rebuilds)
	if err != nil {
		return nil, err
	}
	// Atlas splits cyclic foreign keys into later ALTERs owned by the same
	// table change. Apply the properties once, after its last operation.
	last := map[string]int{}
	owners := map[string]*engine.Op{}
	for i := range ops {
		op := &ops[i]
		owners[op.ID] = op
		// For a grouped ALTER, Atlas gives each sibling an empty op
		// requiring the first op, which runs the SQL for the whole group.
		if len(op.Statements) == 0 && len(op.Requires) > 0 {
			owners[op.ID] = owners[op.Requires[0]]
		}
		if p.unlogged[op.Object] {
			for j, s := range op.Statements {
				if rest, ok := strings.CutPrefix(s.SQL, "CREATE TABLE "); ok {
					op.Statements[j].SQL = "CREATE UNLOGGED TABLE " + rest
				}
			}
		}
		if op.Phase != engine.PhaseDrop && len(p.statements[op.Change]) > 0 {
			last[op.Change] = i
		}
	}
	for change, i := range last {
		ops[i].Statements = append(ops[i].Statements, p.statements[change]...)
	}
	if len(rewrites) > 0 {
		if err := p.orderPersistence(ops, owners, rewrites); err != nil {
			return nil, err
		}
	}
	return append(ops, properties...), nil
}

// PostgreSQL forbids a logged child referencing an unlogged parent. Keep
// selected drops before the rewrites and additions after them. Only keys
// that survive the transition (including unselected drops) constrain its order.
func (p *propertyDiff) orderPersistence(ops []engine.Op, owners map[string]*engine.Op, rewrites map[migrate.Name]*engine.Op) error {
	changes := map[string]migrate.Change{}
	for _, c := range p.Diff.Changes() {
		changes[c.ID] = c
	}
	type key struct {
		table migrate.Name
		name  string
	}
	dropped := map[key]bool{}
	for i := range ops {
		op := &ops[i]
		c := changes[op.Change]
		if c.Kind != "foreign-key" && c.Kind != "table" {
			continue
		}
		drop := c.Action == "drop" || op.Phase == engine.PhaseDrop
		t := p.desired[c.Object]
		if drop {
			t = p.current[c.Object]
		}
		for _, fk := range t.ForeignKeys {
			if c.Member != "" && fk.Name != c.Member {
				continue
			}
			if drop {
				dropped[key{t.Name, fk.Name}] = true
			}
			for _, n := range []migrate.Name{t.Name, fk.References} {
				r := rewrites[n]
				if r == nil || t.Name == fk.References {
					continue
				}
				// Only a logged child and an unlogged parent are incompatible.
				// A grouped ALTER can both drop and add keys on the same table.
				incompatible := (n == fk.References) == p.unlogged[n]
				if drop && incompatible {
					r.Requires = append(r.Requires, op.ID)
				} else if !drop && !incompatible {
					owner := owners[op.ID]
					owner.Requires = append(owner.Requires, r.ID)
				}
			}
		}
	}
	// Walk child to parent in both directions: reversing all edges preserves
	// cycles. A self-reference changes persistence with its own table.
	visited := map[migrate.Name]bool{}
	var visit func(migrate.Name) error
	visit = func(name migrate.Name) error {
		if done, seen := visited[name]; seen {
			if !done {
				return fmt.Errorf("cannot change persistence of %s in a foreign key cycle: drop a key first", atlasdriver.NameString(name))
			}
			return nil
		}
		visited[name] = false
		for _, fk := range p.current[name].ForeignKeys {
			child, parent := rewrites[name], rewrites[fk.References]
			if parent == nil || child == parent || dropped[key{name, fk.Name}] {
				continue
			}
			if err := visit(fk.References); err != nil {
				return err
			}
			first, second := parent, child
			if p.unlogged[name] {
				first, second = child, parent
			}
			second.Requires = append(second.Requires, first.ID)
		}
		visited[name] = true
		return nil
	}
	for _, c := range p.changes {
		if c.Kind == "persistence" && rewrites[c.Object] != nil {
			if err := visit(c.Object); err != nil {
				return err
			}
		}
	}
	return nil
}
