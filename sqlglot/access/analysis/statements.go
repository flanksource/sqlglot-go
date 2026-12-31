package analysis

import (
	"strings"

	"github.com/flanksource/sqlglot-go/sqlglot"
)

// execute records EXEC / EXECUTE as a call to the stored procedure.
func (a *access) execute(e *sqlglot.Expression) error {
	ref, ok := tableRefOf(e.This())
	if !ok {
		return &UnsupportedSQLError{Class: e.Class}
	}
	args, err := a.c.arguments(children(e))
	if err != nil {
		return err
	}
	a.tableVars.passRows(children(e), args)
	a.call(Procedure, ref, args)
	return nil
}

// arguments renders call arguments; `@name = value` is a named argument.
func (c converter) arguments(exprs []*sqlglot.Expression) ([]*Argument, error) {
	var out []*Argument
	for _, expr := range exprs {
		value := expr
		var name *string
		if expr.Class == "EQ" && expr.This().Class == "Parameter" {
			name, value = new(expr.This().This().Name()), child(expr, "expression")
		}
		literal, err := c.literal(value)
		if err != nil {
			return nil, err
		}
		out = append(out, &Argument{Name: name, Literal: literal})
	}
	return out, nil
}

func (a *access) insert(e *sqlglot.Expression) error {
	if err := a.with(e, nil); err != nil {
		return err
	}
	target := e.This()
	var columns []*sqlglot.Expression
	if target.Class == "Schema" {
		target, columns = target.This(), children(target)
	}
	if err := a.tableVars.insert(a.c, target, columns, child(e, "expression")); err != nil {
		return err
	}
	a.targets[target] = true
	s := a.newScope(nil)
	if err := a.source(target, s); err != nil {
		return err
	}
	for _, col := range columns {
		a.writeColumn(col, s, s.order[0])
	}
	// What is inserted does not see the table it goes to.
	if err := a.walk(child(e, "expression"), nil); err != nil {
		return err
	}
	return a.walkArgs(e, s, "this", "expression", "with_")
}

func (a *access) update(e *sqlglot.Expression) error {
	if err := a.with(e, nil); err != nil {
		return err
	}
	s := a.newScope(nil)
	target, err := a.dmlTarget(e.This(), child(e, "from_").This(), s)
	if err != nil {
		return err
	}
	if from := child(e, "from_"); from != nil {
		if err := a.source(from.This(), s); err != nil {
			return err
		}
	}
	if err := a.assignments(children(e), s, s.sources[strings.ToLower(aliasOf(target))]); err != nil {
		return err
	}
	return a.walkArgs(e, s, "this", "expressions", "with_")
}

func (a *access) delete(e *sqlglot.Expression) error {
	if err := a.with(e, nil); err != nil {
		return err
	}
	s := a.newScope(nil)
	from := e.This()
	if targets := list(e, "tables"); len(targets) > 0 {
		for _, target := range targets {
			if _, err := a.dmlTarget(target, from, s); err != nil {
				return err
			}
		}
	} else {
		a.targets[from] = true
	}
	if err := a.source(from, s); err != nil {
		return err
	}
	for _, using := range list(e, "using") {
		if err := a.source(using, s); err != nil {
			return err
		}
	}
	return a.walkArgs(e, s, "tables", "with_")
}

// dmlTarget marks the table an UPDATE or DELETE writes. T-SQL's `UPDATE a …
// FROM AsPolicy a` names a FROM item by its alias, so the FROM item is the
// target; otherwise the named table is, and it is registered in s here.
func (a *access) dmlTarget(target, from *sqlglot.Expression, s *scope) (*sqlglot.Expression, error) {
	if ref, ok := tableRefOf(target); ok && ref.schema == "" && child(target, "alias") == nil {
		for _, item := range fromItems(from) {
			if item.Class == "Table" && strings.EqualFold(aliasOf(item), ref.name) {
				a.targets[item] = true
				return item, nil
			}
		}
	}
	a.targets[target] = true
	return target, a.source(target, s)
}

func fromItems(from *sqlglot.Expression) []*sqlglot.Expression {
	if from == nil {
		return nil
	}
	items := []*sqlglot.Expression{from}
	for _, join := range list(from, "joins") {
		items = append(items, join.This())
	}
	return items
}

// assignments records `col = value` pairs: the column is written, the value
// is read.
func (a *access) assignments(sets []*sqlglot.Expression, s *scope, target *source) error {
	for _, set := range sets {
		if set.Class != "EQ" || set.This().Class != "Column" {
			return &UnsupportedSQLError{Class: "assignment " + set.Class}
		}
		if target != nil {
			a.writeColumn(set.This(), s, target)
		}
		if err := a.walk(child(set, "expression"), s); err != nil {
			return err
		}
	}
	return nil
}

func (a *access) merge(e *sqlglot.Expression) error {
	if err := a.with(e, nil); err != nil {
		return err
	}
	target := e.This()
	a.targets[target] = true
	s := a.newScope(nil)
	for _, item := range []*sqlglot.Expression{target, child(e, "using")} {
		if err := a.source(item, s); err != nil {
			return err
		}
	}
	if err := a.filtering(true, child(e, "on"), s); err != nil {
		return err
	}
	for _, when := range children(child(e, "whens")) {
		if err := a.mergeWhen(when, s, s.sources[strings.ToLower(aliasOf(target))]); err != nil {
			return err
		}
	}
	return a.walk(child(e, "returning"), s)
}

func (a *access) mergeWhen(when *sqlglot.Expression, s *scope, target *source) error {
	if err := a.walk(child(when, "condition"), s); err != nil {
		return err
	}
	then := child(when, "then")
	switch then.Class {
	case "Update":
		return a.assignments(children(then), s, target)
	case "Insert":
		for _, col := range children(then.This()) {
			a.writeColumn(col, s, target)
		}
		return a.walk(child(then, "expression"), s)
	}
	return nil
}
