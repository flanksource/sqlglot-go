package analysis

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/flanksource/sqlglot-go/sqlglot"
)

// The comparisons a parameter filter is made by. A `NOT IN` gives no literal
// filter (it names the rows a query leaves out) but still compares its column
// with each parameter, which is what types the parameter.
const (
	ParameterOpEq    = "eq"
	ParameterOpIn    = "in"
	ParameterOpNotIn = "notIn"
)

// filtering walks e with the filter context set to on, restoring it after.
func (a *access) filtering(on bool, e *sqlglot.Expression, s *scope) error {
	previous := a.inFilter
	a.inFilter = on
	defer func() { a.inFilter = previous }()
	return a.walk(e, s)
}

// filteringArgs is filtering over the arguments of e.
func (a *access) filteringArgs(on bool, e *sqlglot.Expression, s *scope) error {
	previous := a.inFilter
	a.inFilter = on
	defer func() { a.inFilter = previous }()
	return a.walkArgs(e, s)
}

// join walks a JOIN's arguments other than its table, with its ON condition
// as a filter.
func (a *access) join(e *sqlglot.Expression, s *scope) error {
	for _, key := range e.Keys {
		if key == "this" {
			continue
		}
		if key == "on" {
			if err := a.filtering(true, child(e, key), s); err != nil {
				return err
			}
			continue
		}
		if err := a.walkKey(e, key, s); err != nil {
			return err
		}
	}
	return nil
}

// conditionFilter records the filters of an `=` or `IN` met inside a filter
// condition; elsewhere (a select list, a SET) it is not a filter.
func (a *access) conditionFilter(e *sqlglot.Expression, s *scope) error {
	switch {
	case !a.inFilter:
		return nil
	case e.Class == "EQ":
		return a.equalityFilter(e, s)
	}
	return a.inListFilter(e, s)
}

// equalityFilter records `column = literal` or `literal = column`.
func (a *access) equalityFilter(e *sqlglot.Expression, s *scope) error {
	left, right := e.This(), child(e, "expression")
	if left == nil || right == nil {
		return nil
	}
	if left.Class != "Column" {
		left, right = right, left
	}
	if left.Class != "Column" {
		return nil
	}
	return a.filter(left, right, ParameterOpEq, s)
}

// inListFilter records one filter per literal or parameter of `column IN (…)`.
func (a *access) inListFilter(e *sqlglot.Expression, s *scope) error {
	return a.inList(e, ParameterOpIn, s)
}

// negatedFilter records the parameters of a `column NOT IN (…)` met inside a
// filter condition, by ParameterOpNotIn.
func (a *access) negatedFilter(e *sqlglot.Expression, s *scope) error {
	if inner := e.This(); a.inFilter && inner != nil && inner.Class == "In" {
		return a.inList(inner, ParameterOpNotIn, s)
	}
	return nil
}

func (a *access) inList(e *sqlglot.Expression, op string, s *scope) error {
	col := e.This()
	if col == nil || col.Class != "Column" {
		return nil
	}
	for _, value := range children(e) {
		if err := a.filter(col, value, op, s); err != nil {
			return err
		}
	}
	return nil
}

// filter records col compared with value by op: a literal filter, or a
// parameter filter when value is a parameter; anything else is neither. A
// ParameterOpNotIn comparison gives no literal filter.
func (a *access) filter(col, value *sqlglot.Expression, op string, s *scope) error {
	literal := filterLiteral(value)
	if op == ParameterOpNotIn {
		literal = nil
	}
	parameter, err := a.filterParameter(value)
	if err != nil || (literal == nil && parameter == "") {
		return err
	}
	ref, name, ok := s.resolve(col)
	if !ok {
		return nil
	}
	stmt := a.tables[factKey(ref.mode, "table", ref.tableNode())]
	if stmt == nil {
		return fmt.Errorf("filter %s.%s: no %q record of the table it resolves to", ref.name, name, ref.mode)
	}
	if literal != nil {
		if a.firstFilter(stmt, "literal", name, *literal.Value) {
			stmt.Filters = append(stmt.Filters, &Argument{Name: new(name), Literal: literal})
		}
		return nil
	}
	if a.firstFilter(stmt, op, name, parameter) {
		stmt.Parameters = append(stmt.Parameters, Comparison{Column: name, Parameter: parameter, Op: op})
	}
	return nil
}

// firstFilter reports whether stmt meets the filter of column by value of
// kind for the first time.
func (a *access) firstFilter(stmt *Event, kind, column, value string) bool {
	key := fmt.Sprintf("%p\x00%s\x00%s\x00%s", stmt, kind, strings.ToLower(column), value)
	if a.filterSeen[key] {
		return false
	}
	a.filterSeen[key] = true
	return true
}

// filterParameter is the parameter e is, as written (@p1, or ? for a
// positional one), or "" when e is not a parameter.
func (a *access) filterParameter(e *sqlglot.Expression) (string, error) {
	if e.Class != "Parameter" && e.Class != "Placeholder" {
		return "", nil
	}
	text, err := sqlglot.Generate(e, a.c.dialect)
	if err != nil {
		return "", fmt.Errorf("render filter parameter: %w", err)
	}
	return text, nil
}

// filterLiteral is the literal value of e, or nil when e is not a literal: a
// string (plain or N'…'), a number, or a negated number.
func filterLiteral(e *sqlglot.Expression) *Literal {
	switch e.Class {
	case "National":
		return &Literal{Value: new(e.Name()), FieldType: "string"}
	case "Literal":
		if isString, _ := e.Args["is_string"].(bool); isString {
			return &Literal{Value: new(e.Name()), FieldType: "string"}
		}
		return numberLiteral(e.Name())
	case "Neg":
		if inner := e.This(); inner != nil && inner.Class == "Literal" {
			if isString, _ := inner.Args["is_string"].(bool); !isString {
				return numberLiteral("-" + inner.Name())
			}
		}
	}
	return nil
}

func numberLiteral(value string) *Literal {
	kind := "float"
	if _, err := strconv.ParseInt(value, 10, 64); err == nil {
		kind = "int"
	}
	return &Literal{Value: new(value), FieldType: kind}
}
