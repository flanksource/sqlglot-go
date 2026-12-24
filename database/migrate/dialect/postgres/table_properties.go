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
	changes    []migrate.Change
	statements map[string][]engine.Statement
	unlogged   map[migrate.Name]bool
	warnings   []string
}

func diffProperties(current, desired migrate.Schema, base engine.Diff) (engine.Diff, error) {
	p := &propertyDiff{Diff: base, statements: map[string][]engine.Statement{}, unlogged: map[migrate.Name]bool{}}
	live := map[migrate.Name]migrate.Table{}
	for _, t := range current.Tables {
		live[t.Name] = t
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
		old, create := live[t.Name], creates[t.Name]
		if t.Unlogged != nil {
			if create != "" {
				p.unlogged[t.Name] = *t.Unlogged
			} else if (old.Unlogged != nil && *old.Unlogged) != *t.Unlogged {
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
	var properties []engine.Op
	p.warnings = nil
	for _, c := range p.changes {
		if i := slices.Index(ids, c.ID); i >= 0 {
			ids = slices.Delete(ids, i, i+1)
			properties = append(properties, engine.Op{ID: c.ID + "#alter", Object: c.Object, Change: c.ID, Phase: engine.PhaseAlter, Statements: p.statements[c.ID]})
			if c.Kind == "persistence" {
				p.warnings = append(p.warnings, p.statements[c.ID][0].SQL+" rewrites the entire table under an ACCESS EXCLUSIVE lock")
			}
		}
	}
	ops, err := p.Diff.Lower(ids, rebuilds)
	if err != nil {
		return nil, err
	}
	for i := range ops {
		op := &ops[i]
		if p.unlogged[op.Object] {
			for j, s := range op.Statements {
				if rest, ok := strings.CutPrefix(s.SQL, "CREATE TABLE "); ok {
					op.Statements[j].SQL = "CREATE UNLOGGED TABLE " + rest
				}
			}
		}
		if op.Phase != engine.PhaseDrop {
			op.Statements = append(op.Statements, p.statements[op.Change]...)
		}
	}
	return append(ops, properties...), nil
}
