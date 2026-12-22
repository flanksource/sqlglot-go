package pgview

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/flanksource/sqlglot-go/migrate"
	"github.com/flanksource/sqlglot-go/sqlglot"
)

// A non-recursive WITH item sees preceding items, but not itself or later
// items. In particular WITH t AS (SELECT * FROM t) reads a real relation.
func isCTE(table *expr) bool {
	var item *expr
	for p := table.Parent; p != nil; p = p.Parent {
		if p.Class == "CTE" {
			item = p
		}
		with := child(p, "with_")
		for _, cte := range expressions(with) {
			if cte == item && with.Args["recursive"] != true {
				break
			}
			if child(cte, "alias").Name() == table.Name() {
				return true
			}
		}
	}
	return false
}

// Dependencies merges explicit edges with direct reads, including reads in
// subqueries. A name need not be managed by this project.
func Dependencies(schema, query string, extra []migrate.Name) ([]migrate.Name, error) {
	root, err := sqlglot.ParseOne(query, "postgres")
	if err != nil {
		return nil, err
	}
	if root != nil && root.Class == "Union" {
		return nil, fmt.Errorf("top-level UNION is not supported in view declarations")
	}
	if root == nil || root.Class != "Select" || len(expressions(root)) == 0 || len(root.FindAll("Into", "Insert", "Update", "Delete", "Merge", "Lock")) != 0 {
		return nil, fmt.Errorf("expected one read-only SELECT")
	}
	foldIdentifiers(root)
	deps := slices.Clone(extra)
	for _, t := range root.FindAll("Table") {
		if t.Args["catalog"] != nil {
			return nil, fmt.Errorf("cross-database relation %q is not supported", t.Name())
		}
		if t.This() == nil || t.This().Class != "Identifier" {
			continue // table-valued function
		}
		ns := child(t, "db").Name()
		if ns == "" {
			if isCTE(t) {
				continue
			}
			ns = schema
		}
		deps = append(deps, migrate.Name{Schema: ns, Name: t.Name()})
	}
	slices.SortFunc(deps, func(a, b migrate.Name) int {
		return cmp.Or(strings.Compare(a.Schema, b.Schema), strings.Compare(a.Name, b.Name))
	})
	return slices.Compact(deps), nil
}

// FromSchema resolves view outputs in dependency order. Functions are supplied
// separately until they have declarations. Unknown expression types stay unknown.
func FromSchema(schema string, s migrate.Schema, functions map[migrate.Name]string) (Catalog, error) {
	c := Catalog{DefaultSchema: schema, Relations: make(map[migrate.Name][]migrate.Column), Functions: functions}
	for _, t := range s.Tables {
		if !t.Partial {
			c.Relations[t.Name] = t.Columns
		}
	}
	views := make(map[migrate.Name]migrate.Definition)
	for _, d := range s.Definitions {
		if d.View != nil {
			views[d.Name] = d
		}
	}
	visiting := map[migrate.Name]bool{}
	var resolve func(migrate.Name) error
	resolve = func(name migrate.Name) error {
		d, ok := views[name]
		if !ok {
			return nil
		}
		if visiting[name] {
			return fmt.Errorf("cyclic view dependency at %s.%s", name.Schema, name.Name)
		}
		visiting[name] = true
		for _, dep := range d.Dependencies {
			if err := resolve(dep); err != nil {
				return err
			}
		}
		cols, err := c.viewColumns(d)
		if err != nil {
			return fmt.Errorf("view %s.%s: %w", name.Schema, name.Name, err)
		}
		c.Relations[name] = cols
		delete(views, name)
		return nil
	}
	for _, d := range s.Definitions {
		if err := resolve(d.Name); err != nil {
			return Catalog{}, err
		}
	}
	return c, nil
}

func (c Catalog) viewColumns(d migrate.Definition) ([]migrate.Column, error) {
	root, err := sqlglot.ParseOne(d.SQL, "postgres")
	if err != nil {
		return nil, err
	}
	foldIdentifiers(root)
	cols, err := c.outputs(root)
	if err != nil {
		return nil, err
	}
	if declared := d.View.Columns; len(declared) > 0 {
		if len(declared) != len(cols) {
			return nil, fmt.Errorf("declared %d columns but SELECT returns %d", len(declared), len(cols))
		}
		return declared, nil
	}
	seen := map[string]bool{}
	for _, col := range cols {
		if col.Name == "" || seen[col.Name] {
			return nil, fmt.Errorf("ambiguous output %q: use distinct AS aliases or declare columns", col.Name)
		}
		seen[col.Name] = true
	}
	return cols, nil
}
