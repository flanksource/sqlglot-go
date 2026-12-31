package analysis

import (
	"strings"

	"github.com/flanksource/sqlglot-go/sqlglot"
)

// walk visits an expression in scope s. A SELECT or set operation opens a
// scope of its own; a Column is resolved in the scope it appears in; a Table
// that is not a registered FROM item is a read on its own.
func (a *access) walk(e *sqlglot.Expression, s *scope) error {
	if e == nil {
		return nil
	}
	if builtin, ok := e.Builtin(a.c.dialect); ok {
		return a.function(tableRef{name: builtin.Name}, e, s)
	}
	switch e.Class {
	case "Select", "Union", "Intersect", "Except":
		_, err := a.query(e, s)
		return err
	case "Column":
		a.readColumn(e, s)
		return nil
	case "NextValueFor":
		return a.walkArgs(e, s, "this")
	case "Command":
		return &UnsupportedSQLError{Class: e.Class}
	case "Join":
		return a.join(e, s)
	case "Lateral":
		return a.walkArgs(e, s, "this")
	case "Where":
		return a.filteringArgs(true, e, s)
	case "Not":
		if err := a.negatedFilter(e, s); err != nil {
			return err
		}
		return a.filteringArgs(false, e, s)
	case "Case", "If":
		return a.filteringArgs(false, e, s)
	case "EQ", "In":
		if err := a.conditionFilter(e, s); err != nil {
			return err
		}
	case "Anonymous":
		return a.unqualifiedCall(e, s)
	case "Dot":
		if fn := child(e, "expression"); fn != nil && fn.Class == "Anonymous" {
			return a.dotCall(e, fn, s)
		}
	case "Subquery":
		if a.sourced[e] {
			return nil
		}
	case "Table":
		if a.sourced[e] {
			return a.walkArgs(e, s, "this", "alias", "db", "catalog", "pivots", "hints")
		}
		return a.source(e, a.newScope(s))
	case "Into":
		if table := e.This(); table != nil && table.Class == "Table" {
			a.targets[table] = true
			return a.source(table, a.newScope(s))
		}
	}
	return a.walkArgs(e, s)
}

func (a *access) walkArgs(e *sqlglot.Expression, s *scope, skip ...string) error {
	for _, key := range e.Keys {
		if contains(skip, key) {
			continue
		}
		if err := a.walkKey(e, key, s); err != nil {
			return err
		}
	}
	return nil
}

func (a *access) walkKey(e *sqlglot.Expression, key string, s *scope) error {
	switch v := e.Args[key].(type) {
	case *sqlglot.Expression:
		return a.walk(v, s)
	case []*sqlglot.Expression:
		for _, item := range v {
			if err := a.walk(item, s); err != nil {
				return err
			}
		}
	}
	return nil
}

func contains(keys []string, key string) bool {
	for _, k := range keys {
		if k == key {
			return true
		}
	}
	return false
}

// query walks a SELECT or set operation and returns the scope a derived
// table over it resolves columns through: the SELECT's own, or nil for a set
// operation, whose output columns are not attributed to any one arm.
func (a *access) query(e *sqlglot.Expression, parent *scope) (*scope, error) {
	// A nested query is filtered only by its own conditions.
	previous := a.inFilter
	a.inFilter = false
	defer func() { a.inFilter = previous }()
	switch e.Class {
	case "Select":
		return a.selectQuery(e, parent)
	case "Subquery":
		return a.query(e.This(), parent)
	case "Union", "Intersect", "Except":
		if err := a.with(e, parent); err != nil {
			return nil, err
		}
		// T-SQL keeps the ORDER BY of the operation on its last arm.
		last := child(e, "expression")
		var order *sqlglot.Expression
		if last.Class == "Select" {
			if order = child(last, "order"); order != nil {
				a.operationOrder[order] = true
			}
		}
		for _, arm := range []string{"this", "expression"} {
			if _, err := a.query(child(e, arm), parent); err != nil {
				return nil, err
			}
		}
		// ORDER BY names what the arms select, which no one table holds.
		s := a.newScope(parent)
		s.add("", &source{})
		if err := a.walk(order, s); err != nil {
			return nil, err
		}
		return nil, a.walkArgs(e, s, "this", "expression", "with_")
	}
	return nil, a.walk(e, parent)
}

func (a *access) selectQuery(e *sqlglot.Expression, parent *scope) (*scope, error) {
	s := a.newScope(parent)
	if err := a.with(e, parent); err != nil {
		return nil, err
	}
	if from := child(e, "from_"); from != nil {
		if err := a.source(from.This(), s); err != nil {
			return nil, err
		}
	}
	for _, join := range list(e, "joins") {
		if err := a.source(join.This(), s); err != nil {
			return nil, err
		}
	}
	for _, item := range children(e) {
		if item.Class == "Alias" {
			s.outputs[strings.ToLower(child(item, "alias").Name())] = true
		}
	}
	for _, key := range e.Keys {
		if key == "with_" || key == "order" && a.operationOrder[child(e, key)] {
			continue
		}
		s.inOrder = key == "order"
		if err := a.walkKey(e, key, s); err != nil {
			return nil, err
		}
	}
	s.inOrder = false
	if e == a.root {
		a.result = a.c.result(e)
		for i, item := range children(e) {
			if item.Class == "Alias" {
				item = item.This()
			}
			if item.Class != "Column" {
				continue
			}
			if ref, name, ok := s.resolve(item); ok {
				a.result.Projections[i].Table = ref.name
				a.result.Projections[i].Column = name
			}
		}
	}
	return s, nil
}

// with registers each CTE of a statement by name, after walking its query,
// so a later FROM of that name resolves to the CTE and never to a table.
func (a *access) with(e *sqlglot.Expression, s *scope) error {
	for _, cte := range children(child(e, "with_")) {
		inner, err := a.query(cte.This(), s)
		if err != nil {
			return err
		}
		a.ctes[strings.ToLower(child(cte, "alias").Name())] = &derivedQuery{query: cte.This(), scope: inner}
	}
	return nil
}
