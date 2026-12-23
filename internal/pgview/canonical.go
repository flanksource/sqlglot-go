// Package pgview compares PostgreSQL view declarations without executing SQL.
package pgview

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/flanksource/sqlglot-go/migrate"
	"github.com/flanksource/sqlglot-go/sqlglot"
)

type expr = sqlglot.Expression

// Catalog contains the ordered columns of tables and views visible to a query.
// DefaultSchema is the schema used to resolve unqualified relation names.
type Catalog struct {
	DefaultSchema string
	Relations     map[migrate.Name][]migrate.Column
	// Functions lists unambiguous visible functions and their return types.
	Functions map[migrate.Name]string
}

// Canonical returns a comparison key, not DDL to execute. Header is the optional
// column list and WITH clause between the view name and AS. For an inspected
// view the SELECT already carries the output names, but not its reloptions.
func (c Catalog) Canonical(header, query string) (string, error) {
	view, err := sqlglot.ParseOne("CREATE VIEW v "+header+" AS "+query, "postgres")
	if err != nil {
		return "", err
	}
	root := child(view, "expression")
	if root == nil || root.Class != "Select" {
		return "", fmt.Errorf("expected a SELECT view")
	}
	// PostgreSQL folds unquoted ASCII letters only. Quote the resolved names
	// on both sides, including names introduced by star expansion.
	for _, id := range view.FindAll("Identifier") {
		if id.Args["quoted"] != true {
			id.Set("this", strings.Map(func(r rune) rune {
				if r >= 'A' && r <= 'Z' {
					return r + ('a' - 'A')
				}
				return r
			}, id.Name()))
			id.Set("quoted", true)
		}
	}
	props := expressions(child(view, "properties"))
	slices.SortFunc(props, func(a, b *expr) int { return strings.Compare(a.This().Name(), b.This().Name()) })
	for _, table := range root.FindAll("Table") {
		c.qualify(table)
	}
	if _, err := c.normalizeSelect(root, scope{}, scope{}); err != nil {
		return "", err
	}
	if target := view.This(); target.Class == "Schema" {
		names := expressions(target)
		out := expressions(root)
		if len(names) > len(out) {
			return "", fmt.Errorf("more view column names than projections")
		}
		for i, name := range names {
			value := out[i]
			if value.Class == "Alias" {
				value = value.This()
			}
			out[i] = sqlglot.New("Alias", sqlglot.Arg{Key: "this", Value: value}, sqlglot.Arg{Key: "alias", Value: name})
		}
		root.Set("expressions", out)
		view.Set("this", target.This())
	}
	out := expressions(root)
	for i, e := range out {
		if e.Class == "Alias" && e.This().Class == "Column" && e.This().Name() == child(e, "alias").Name() {
			out[i] = e.This()
		}
	}
	root.Set("expressions", out)
	return sqlglot.Generate(view, "postgres")
}

func child(e *expr, key string) *expr {
	if e == nil {
		return nil
	}
	v, _ := e.Args[key].(*expr)
	return v
}

func expressions(e *expr) []*expr {
	if e == nil {
		return nil
	}
	list, _ := e.Args["expressions"].([]*expr)
	return list
}

// A CTE can hide a catalog table of the same name. Never substitute the
// table's columns for the output of a derived relation.
func (c Catalog) qualify(table *expr) {
	if table.Args["db"] != nil || table.Args["catalog"] != nil || table.Name() == "" || c.DefaultSchema == "" {
		return
	}
	for scope := table.Parent; scope != nil; scope = scope.Parent {
		for _, cte := range expressions(child(scope, "with_")) {
			if child(cte, "alias").Name() == table.Name() {
				return
			}
		}
	}
	if _, ok := c.Relations[migrate.Name{Schema: c.DefaultSchema, Name: table.Name()}]; ok {
		table.Set("db", identifier(c.DefaultSchema))
	}
}

func identifier(name string) *expr {
	return sqlglot.New("Identifier", sqlglot.Arg{Key: "this", Value: name}, sqlglot.Arg{Key: "quoted", Value: true})
}

type scope map[string][]migrate.Column

// pg_get_viewdef nests the left side of a join chain in parentheses. Never
// flatten a right operand or a join with its own alias.
func sources(sel *expr) []*expr {
	from := child(sel, "from_")
	base := from.This()
	if base == nil {
		return nil
	}
	joins, _ := sel.Args["joins"].([]*expr)
	for {
		if more, ok := base.Args["joins"].([]*expr); ok {
			joins = append(more, joins...)
			base.Set("joins", nil)
		}
		if base.Class != "Subquery" || base.Args["alias"] != nil || (base.This().Class != "Table" && base.This().Class != "Subquery") {
			break
		}
		base = base.This()
	}
	from.Set("this", base)
	sel.Set("joins", joins)
	result := []*expr{base}
	for _, join := range joins {
		result = append(result, join.This())
	}
	return result
}

func (c Catalog) normalizeSelect(sel *expr, ctes, outer scope) ([]migrate.Column, error) {
	if with := child(sel, "with_"); with != nil {
		ctes = maps.Clone(ctes)
		for _, cte := range expressions(with) {
			cols, err := c.normalizeSelect(cte.This(), ctes, outer)
			if err != nil {
				return nil, err
			}
			ctes[child(cte, "alias").Name()] = cols
		}
	}
	if sel.Class == "Union" {
		cols, err := c.normalizeSelect(sel.This(), ctes, outer)
		if err != nil {
			return nil, err
		}
		_, err = c.normalizeSelect(child(sel, "expression"), ctes, outer)
		return cols, err
	}
	if sel.Class != "Select" {
		return nil, fmt.Errorf("unsupported query: %s", sel.Class)
	}
	tables := sources(sel)
	visible := maps.Clone(outer)
	for _, t := range tables {
		name := t.Name()
		if a := child(t, "alias"); a != nil {
			name = a.Name()
		}
		visible[name] = c.Relations[migrate.Name{Schema: child(t, "db").Name(), Name: t.Name()}]
	}
	// Resolve inner queries first so derived columns (including lateral stars)
	// are available to the containing SELECT.
	derived := map[*expr][]migrate.Column{}
	var err error
	sel.Walk(func(e *expr) bool {
		if e.Class == "With" || err != nil {
			return false
		}
		if e != sel && (e.Class == "Select" || e.Class == "Union") {
			derived[e], err = c.normalizeSelect(e, ctes, visible)
			return false
		}
		return true
	})
	if err != nil {
		return nil, err
	}
	local := scope{}
	renames := map[string]string{}
	for _, t := range tables {
		name, schema := t.Name(), child(t, "db").Name()
		cols := ctes[name]
		if schema != "" {
			cols = c.Relations[migrate.Name{Schema: schema, Name: name}]
		}
		switch t.Class {
		case "Lateral":
			cols = derived[t.This().This()]
		case "Subquery":
			cols = derived[t.This()]
		}
		if a := child(t, "alias"); a != nil {
			if a.Args["columns"] != nil {
				cols = nil
			}
			// PostgreSQL adds suffixes to avoid collisions with outer CTE names.
			if schema == "" && ctes[name] != nil && a.Name() == name+"_1" && len(derived) == 0 && a.Args["columns"] == nil && !hasOtherSource(tables, t, name) {
				renames[a.Name()] = name
				t.Set("alias", nil)
			} else {
				name = a.Name()
			}
		}
		local[name] = cols
	}
	var projections []*expr
	for _, e := range expressions(sel) {
		qualifiedStar := e.Class == "Column" && e.This().Class == "Star"
		if e.Class != "Star" && !qualifiedStar {
			projections = append(projections, e)
			continue
		}
		name := child(e, "table").Name()
		if name == "" && len(local) == 1 {
			for n := range local {
				name = n
			}
		}
		columns := local[name]
		if len(columns) == 0 {
			return nil, fmt.Errorf("cannot resolve star for %q", name)
		}
		for _, col := range columns {
			if col.Name == "" {
				return nil, fmt.Errorf("unnamed column in %q.*", name)
			}
			projections = append(projections, sqlglot.New("Column", sqlglot.Arg{Key: "this", Value: identifier(col.Name)}, sqlglot.Arg{Key: "table", Value: identifier(name)}))
		}
	}
	sel.Set("expressions", projections)
	n := normalizer{catalog: c, local: local, outer: outer, renames: renames}
	n.rewrite(sel)
	var output []migrate.Column
	for _, e := range expressions(sel) {
		name := e.Name()
		if e.Class == "Alias" {
			name = child(e, "alias").Name()
		}
		output = append(output, migrate.Column{Name: name, Type: n.typ(e)})
	}
	return output, nil
}

func hasOtherSource(tables []*expr, self *expr, name string) bool {
	for _, t := range tables {
		if t != self && (t.Name() == name || child(t, "alias").Name() == name) {
			return true
		}
	}
	return false
}
