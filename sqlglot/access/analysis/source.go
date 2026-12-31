package analysis

import (
	"strings"

	"github.com/flanksource/sqlglot-go/sqlglot"
)

// source registers a FROM item (and the joins sqlglot hangs off it) in scope
// s, recording the read -- or the write, for a DML target -- of a real table.
// Its ON conditions are walked later, with the rest of the statement, once
// every source of the scope is known.
func (a *access) source(item *sqlglot.Expression, s *scope) error {
	if item == nil {
		return nil
	}
	a.sourced[item] = true
	switch item.Class {
	case "Table":
		if err := a.tableSource(item, s); err != nil {
			return err
		}
		if err := a.pivoted(item, s); err != nil {
			return err
		}
		for _, join := range list(item, "joins") {
			if err := a.source(join.This(), s); err != nil {
				return err
			}
		}
		return nil
	case "Subquery", "Lateral":
		// Only a LATERAL or APPLY sees the sources before it.
		parent := s
		if item.Class == "Subquery" {
			parent = s.parent
		}
		inner, err := a.query(item.This(), parent)
		if err != nil {
			return err
		}
		s.add(aliasOf(item), &source{derived: &derivedQuery{query: queryOf(item.This()), scope: inner}})
		return a.pivoted(item, s)
	case "Values", "Unnest":
		s.add(aliasOf(item), &source{})
		return a.walkArgs(item, s, "alias")
	}
	return &UnsupportedSQLError{Class: item.Class}
}

func queryOf(e *sqlglot.Expression) *sqlglot.Expression {
	for e != nil && e.Class == "Subquery" {
		e = e.This()
	}
	return e
}

// tableSource handles a Table FROM item: a CTE reference, a local table
// (table variable or #temp table), a table-valued function call, or a real
// table, which is the only one that is data access.
func (a *access) tableSource(item *sqlglot.Expression, s *scope) error {
	this := item.This()
	switch {
	case this == nil:
		return &UnsupportedSQLError{Class: "Table"}
	case this.Class == "Parameter", isTemporary(this):
		s.add(aliasOf(item), &source{})
		return nil
	case this.Class == "Anonymous":
		return a.functionSource(item, s)
	}
	ref, ok := tableRefOf(item)
	if !ok {
		return &UnsupportedSQLError{Class: "Table(" + this.Class + ")"}
	}
	if cte, isCTE := a.ctes[strings.ToLower(ref.name)]; isCTE && ref.schema == "" && ref.catalog == "" {
		s.add(aliasOf(item), &source{derived: cte})
		return nil
	}
	mode := ModeRead
	if a.targets[item] {
		mode = ModeWrite
	}
	a.table(mode, ref, item)
	ref.mode = mode
	s.add(aliasOf(item), &source{table: &ref})
	return nil
}

func isTemporary(name *sqlglot.Expression) bool {
	temporary, _ := name.Args["temporary"].(bool)
	return temporary || strings.HasPrefix(name.Name(), "#")
}

// functionSource records a table-valued function in FROM as a call; its
// output columns are not table columns and resolve to nothing.
func (a *access) functionSource(item *sqlglot.Expression, s *scope) error {
	fn := item.This()
	ref := tableRef{catalog: child(item, "catalog").Name(), schema: child(item, "db").Name(), name: fn.Name()}
	args, err := a.c.arguments(children(fn))
	if err != nil {
		return err
	}
	a.call(Function, ref, args)
	s.add(aliasOf(item), &source{})
	return a.walkArgs(fn, s)
}
