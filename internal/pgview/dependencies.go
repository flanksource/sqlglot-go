// Package pgview extracts PostgreSQL migration dependencies from SQL.
package pgview

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/flanksource/sqlglot-go/migrate"
	"github.com/flanksource/sqlglot-go/sqlglot"
)

type expr = sqlglot.Expression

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

// PostgreSQL folds unquoted ASCII letters only.
func foldIdentifiers(root *expr) {
	for _, id := range root.FindAll("Identifier") {
		if id.Args["quoted"] != true {
			id.Set("this", strings.Map(func(r rune) rune {
				if r >= 'A' && r <= 'Z' {
					return r + ('a' - 'A')
				}
				return r
			}, id.Name()))
		}
	}
}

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

// SQLReferences walks all parsed statements, including DML in SQL functions.
// Leave syntax and body validation to PostgreSQL at installation time.
func SQLReferences(schema, body string, tables []migrate.Table, relation func(migrate.Name), call func(migrate.Name, []string)) {
	script, _ := sqlglot.ParseMigrationScript(body, "postgres")
	for _, root := range script.Statements {
		foldIdentifiers(root)
		sources := map[string][]migrate.Column{}
		for _, t := range root.FindAll("Table") {
			for _, table := range tables {
				if table.Name.Name == t.Name() && table.Name.Schema == cmp.Or(child(t, "db").Name(), schema) {
					sources[cmp.Or(child(t, "alias").Name(), t.Name())] = table.Columns
				}
			}
		}
		root.Walk(func(e *expr) bool {
			n := migrate.Name{Schema: schema}
			if e.Class == "Table" && e.This() != nil && e.This().Class == "Identifier" {
				if db := child(e, "db"); db != nil {
					n.Schema = db.Name()
				} else if isCTE(e) {
					return true
				}
				n.Name = e.Name()
				relation(n)
			}
			name, ok := e.SourceFunction()
			if e.Class == "Anonymous" {
				name = e.Name()
			} else if !ok {
				return true
			}
			n.Name = strings.ToLower(name)
			if e.This() != nil && e.This().Args["quoted"] == true {
				n.Name = name
			}
			if p := e.Parent; p != nil {
				if p.Class == "Dot" {
					n.Schema = p.This().Name()
				} else if p.Class == "Table" && child(p, "db") != nil {
					n.Schema = child(p, "db").Name()
				}
			}
			var types []string
			if e.Class == "Anonymous" {
				types = make([]string, len(expressions(e)))
				for i, arg := range expressions(e) {
					types[i] = argumentType(arg, sources)
				}
			}
			call(n, types)
			return true
		})
	}
}

// Only narrow overload dependencies for simple, known arguments. Otherwise
// keep all candidates and let PostgreSQL bind the call.
func argumentType(arg *expr, sources map[string][]migrate.Column) string {
	switch arg.Class {
	case "Cast":
		typ, _ := sqlglot.Generate(child(arg, "to"), "postgres")
		return typ
	case "Literal":
		if arg.Args["is_string"] == false {
			if _, err := strconv.ParseInt(arg.Name(), 10, 32); err == nil {
				return "integer"
			}
		}
	case "Column":
		qualifier := child(arg, "table").Name()
		var typ string
		for name, cols := range sources {
			if qualifier != "" && qualifier != name {
				continue
			}
			for _, col := range cols {
				if col.Name == arg.Name() {
					if typ != "" {
						return ""
					}
					typ = col.Type
				}
			}
		}
		return typ
	}
	return ""
}
