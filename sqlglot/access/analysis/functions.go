package analysis

import (
	"strings"

	"github.com/flanksource/sqlglot-go/sqlglot"
)

// typeMethods are the methods of SQL Server's xml type. `XMLData.value(…)`
// parses exactly like a schema-qualified call `dbo.fn(…)`; a method of a value
// is not a user-defined function.
var typeMethods = map[string]bool{"value": true, "query": true, "exist": true, "nodes": true, "modify": true}

// dotCall handles a Dot whose right side is a function call. A call
// qualified by one or two plain names (`dbo.fn(…)`, `db.dbo.fn(…)`) is a
// user-defined function; anything else is a method of a value, whose
// receiver and arguments are walked as ordinary expressions.
func (a *access) dotCall(dot, fn *sqlglot.Expression, s *scope) error {
	parts, ok := qualifierParts(dot.This())
	if ok && len(parts) <= 2 && !typeMethods[strings.ToLower(fn.Name())] {
		ref := tableRef{schema: parts[len(parts)-1], name: fn.Name()}
		if len(parts) == 2 {
			ref.catalog = parts[0]
		}
		return a.function(ref, fn, s)
	}
	if err := a.walk(dot.This(), s); err != nil {
		return err
	}
	return a.walkArgs(fn, s)
}

// unqualifiedCall handles a call by a bare name. SQL Server resolves a scalar
// user-defined function only by its schema-qualified name, so in T-SQL a bare
// name is a builtin sqlglot keeps untyped (ISNUMERIC, PATINDEX,
// QUOTENAME, CHOOSE, {fn curdate()}, …), and only its arguments are walked. A
// table-valued function in FROM, which T-SQL does allow unqualified, is
// recorded by functionSource. Other dialects resolve functions by bare name,
// so there it is a call. State-dependent builtins are recorded by walk using
// sqlglot's builtin catalog before reaching this path.
func (a *access) unqualifiedCall(fn *sqlglot.Expression, s *scope) error {
	if a.c.dialect == "tsql" {
		return a.walkArgs(fn, s)
	}
	return a.function(tableRef{name: fn.Name()}, fn, s)
}

// qualifierParts reads `a` or `a.b` as its names; ok is false for anything
// that is not a chain of plain identifiers.
func qualifierParts(e *sqlglot.Expression) ([]string, bool) {
	switch {
	case e == nil:
		return nil, false
	case e.Class == "Identifier":
		return []string{e.Name()}, e.Name() != ""
	case e.Class == "Dot":
		left, ok := qualifierParts(e.This())
		if !ok {
			return nil, false
		}
		right, ok := qualifierParts(child(e, "expression"))
		return append(left, right...), ok
	}
	return nil, false
}

// function records a function call, then walks its arguments for columns and calls.
func (a *access) function(ref tableRef, fn *sqlglot.Expression, s *scope) error {
	if ref.name == "" {
		return &UnsupportedSQLError{Class: "Anonymous(unnamed)"}
	}
	args, err := a.c.arguments(children(fn))
	if err != nil {
		return err
	}
	a.call(Function, ref, args)
	return a.walkArgs(fn, s)
}
