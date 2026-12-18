package analysis

import (
	"fmt"
	"strings"

	"github.com/flanksource/sqlglot-go/sqlglot"
)

// tableVariables tracks the rows a script inserts into its table variables, so
// an EXEC passing one as a table-valued parameter passes those rows. A
// variable is tracked from a DECLARE of a table or user-defined (table) type;
// rows come from INSERT … (columns) VALUES …. A variable filled any other way
// (INSERT … SELECT, no column list) has rows the script cannot state, and is
// dropped: an EXEC then passes it as the variable, as it always did.
type tableVariables map[string][][]Argument

func tableVariableName(e *sqlglot.Expression) (string, bool) {
	if e == nil || e.Class != "Parameter" || e.This() == nil {
		return "", false
	}
	return strings.ToLower(e.This().Name()), true
}

// declare tracks each table variable a DECLARE introduces.
func (v tableVariables) declare(e *sqlglot.Expression) {
	for _, item := range children(e) {
		if !declaresTable(child(item, "kind")) {
			continue
		}
		// DECLARE @a, @b T holds every name it declares in a list.
		for _, variable := range list(item, "this") {
			if name, ok := tableVariableName(variable); ok {
				v[name] = nil
			}
		}
	}
}

// declaresTable reports whether a DECLARE kind is a table: TABLE (…) or a
// user-defined table type.
func declaresTable(kind *sqlglot.Expression) bool {
	switch {
	case kind == nil:
		return false
	case kind.Class != "DataType":
		return true
	}
	switch strings.ToUpper(fmt.Sprint(kind.Args["this"])) {
	case "USER-DEFINED", "TABLE":
		return true
	}
	return false
}

// insert records the rows an INSERT into a tracked table variable adds.
func (v tableVariables) insert(c converter, target *sqlglot.Expression, columns []*sqlglot.Expression, values *sqlglot.Expression) error {
	name, ok := tableVariableName(target.This())
	if !ok {
		return nil
	}
	if _, tracked := v[name]; !tracked {
		return nil
	}
	if len(columns) == 0 || values == nil || values.Class != "Values" {
		delete(v, name)
		return nil
	}
	for _, tuple := range children(values) {
		cells := children(tuple)
		if len(cells) != len(columns) {
			return &UnsupportedSQLError{Class: fmt.Sprintf("INSERT @%s row of %d values into %d columns", name, len(cells), len(columns))}
		}
		var row []Argument
		for i, cell := range cells {
			literal, err := c.cellLiteral(cell)
			if err != nil {
				return err
			}
			row = append(row, Argument{Name: new(columns[i].Name()), Literal: literal})
		}
		v[name] = append(v[name], row)
	}
	return nil
}

// cellLiteral is literal with SQL NULL kept as no value rather than its text.
func (c converter) cellLiteral(e *sqlglot.Expression) (*Literal, error) {
	if e != nil && e.Class == "Null" {
		return &Literal{FieldType: "null"}, nil
	}
	return c.literal(e)
}

// passRows replaces each argument that passes a tracked table variable with
// the rows inserted into it.
func (v tableVariables) passRows(exprs []*sqlglot.Expression, args []*Argument) {
	for i, expr := range exprs {
		value := expr
		if expr.Class == "EQ" && expr.This().Class == "Parameter" {
			value = child(expr, "expression")
		}
		name, ok := tableVariableName(value)
		if !ok {
			continue
		}
		if rows, tracked := v[name]; tracked {
			args[i].Literal = nil
			args[i].Rows = rows
		}
	}
}
