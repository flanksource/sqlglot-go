package analysis

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/flanksource/sqlglot-go/sqlglot"
)

// ExpressionProperty is the inline function property holding, in the
// dialect's generated (canonical) form, a statement no record carries the
// meaning of: a SET or DECLARE, whose assigned variables no access records,
// or a SELECT with no FROM — a script's IF or WHILE condition, a PRINT's
// arguments, `SELECT @v = 1` — whose WHERE and projections no record read
// keeps. Comparing two statements' UIR then sees a changed condition or
// assigned value; formatting and comments never change it.
const ExpressionProperty = "expression"

func (c converter) recordlessExpression(root *sqlglot.Expression, primary *Event, props map[string]string) error {
	switch {
	case root.Class == "Set", root.Class == "Declare":
	case root.Class == "Select" && primary == nil:
	default:
		return nil
	}
	text, err := sqlglot.Generate(root, c.dialect)
	if err != nil {
		return fmt.Errorf("render %s: %w", root.Class, err)
	}
	props[ExpressionProperty] = text
	return nil
}

func (c converter) primaryDetails(root *sqlglot.Expression, primary *Event, props map[string]string) error {
	switch root.Class {
	case "Select":
		if err := c.selectMetadata(root, props); err != nil {
			return err
		}
		if read := primary; read != nil {
			var err error
			read.Where, read.Arguments, err = c.where(root)
			return err
		}
	case "Insert", "Update", "Delete", "Merge":
		props["operation"] = strings.ToUpper(root.Class)
		if write := primary; write != nil {
			return c.writeDetails(root, write)
		}
	}
	return nil
}

func (c converter) selectMetadata(root *sqlglot.Expression, props map[string]string) error {
	var fields []string
	for _, col := range children(root) {
		name, err := c.columnName(col)
		if err != nil {
			return err
		}
		fields = append(fields, name)
	}
	if len(fields) > 0 {
		encoded, err := json.Marshal(fields)
		if err != nil {
			return err
		}
		props["selectFields"] = string(encoded)
	}
	joins, err := c.joins(root)
	if err != nil {
		return err
	}
	if len(joins) > 0 {
		encoded, err := json.Marshal(joins)
		if err != nil {
			return err
		}
		props["joins"] = string(encoded)
	}
	return nil
}

func (c converter) joins(root *sqlglot.Expression) ([]map[string]string, error) {
	var joins []map[string]string
	for _, join := range root.FindAll("Join") {
		side, _ := join.Args["side"].(string)
		if side == "" {
			side = "INNER"
		}
		condition := ""
		if on := child(join, "on"); on != nil {
			var err error
			condition, err = sqlglot.Generate(on, c.dialect)
			if err != nil {
				return nil, fmt.Errorf("render JOIN: %w", err)
			}
		}
		joins = append(joins, map[string]string{"table": tableName(join.This()), "type": side, "condition": condition})
	}
	return joins, nil
}

func (c converter) writeDetails(root *sqlglot.Expression, write *Event) error {
	var err error
	switch root.Class {
	case "Insert":
		write.Arguments, err = c.insertArguments(root)
	case "Update":
		for _, set := range children(root) {
			arg, err := c.argument(set.This().Name(), child(set, "expression"))
			if err != nil {
				return err
			}
			write.Arguments = append(write.Arguments, arg)
		}
		write.Where, _, err = c.where(root)
	case "Delete":
		write.Where, write.Arguments, err = c.where(root)
	}
	return err
}

func (c converter) insertArguments(root *sqlglot.Expression) ([]*Argument, error) {
	values := child(root, "expression")
	if values == nil || values.Class != "Values" || len(children(values)) == 0 {
		return nil, nil
	}
	columns := children(root.This())
	var arguments []*Argument
	for i, value := range children(children(values)[0]) {
		name := fmt.Sprintf("col_%d", i)
		if i < len(columns) {
			name = columns[i].Name()
		}
		arg, err := c.argument(name, value)
		if err != nil {
			return nil, err
		}
		arguments = append(arguments, arg)
	}
	return arguments, nil
}
