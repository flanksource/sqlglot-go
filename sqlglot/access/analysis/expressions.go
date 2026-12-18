package analysis

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/flanksource/sqlglot-go/sqlglot"
)

func (c converter) columnName(e *sqlglot.Expression) (string, error) {
	if e.Class == "Alias" {
		return child(e, "alias").Name(), nil
	}
	if name := e.Name(); name != "" {
		return name, nil
	}
	return sqlglot.Generate(e, c.dialect)
}

func (c converter) literal(e *sqlglot.Expression) (*Literal, error) {
	if e == nil {
		return nil, fmt.Errorf("missing SQL value expression")
	}
	value, kind := e.Name(), "string"
	switch e.Class {
	case "Literal":
		if isString, _ := e.Args["is_string"].(bool); !isString {
			kind = "float"
			if _, err := strconv.ParseInt(value, 10, 64); err == nil {
				kind = "int"
			}
		}
	case "Boolean":
		value, kind = strings.ToLower(fmt.Sprint(e.Args["this"])), "boolean"
	case "Cast":
		inner, err := c.literal(e.This())
		if err != nil {
			return nil, err
		}
		value, kind = *inner.Value, mapSQLType(child(e, "to"))
	default:
		var err error
		value, err = sqlglot.Generate(e, c.dialect)
		if err != nil {
			return nil, fmt.Errorf("render SQL value: %w", err)
		}
	}
	return &Literal{Value: new(value), FieldType: kind}, nil
}

func (c converter) argument(name string, value *sqlglot.Expression) (*Argument, error) {
	literal, err := c.literal(value)
	if err != nil {
		return nil, err
	}
	return &Argument{Name: new(name), Literal: literal}, nil
}

func (c converter) where(e *sqlglot.Expression) (string, []*Argument, error) {
	where := child(e, "where")
	if where == nil {
		return "", nil, nil
	}
	text, err := sqlglot.Generate(where.This(), c.dialect)
	if err != nil {
		return "", nil, fmt.Errorf("render WHERE: %w", err)
	}
	var arguments []*Argument
	for _, class := range []string{"EQ", "Like", "ILike"} {
		for _, condition := range where.This().FindAll(class) {
			if name := condition.This().Name(); name != "" {
				arg, err := c.argument(name, child(condition, "expression"))
				if err != nil {
					return "", nil, err
				}
				arguments = append(arguments, arg)
			}
		}
	}
	return text, arguments, nil
}

func mapSQLType(e *sqlglot.Expression) string {
	if e == nil {
		return "string"
	}
	typeName := strings.ToUpper(fmt.Sprint(e.Args["this"]))
	for _, rule := range []struct {
		names []string
		kind  string
	}{
		{[]string{"INT", "SERIAL"}, "int"}, {[]string{"VARCHAR", "TEXT", "CHAR"}, "string"},
		{[]string{"BOOL"}, "boolean"}, {[]string{"FLOAT", "DOUBLE", "REAL", "DECIMAL", "NUMERIC"}, "float"},
		{[]string{"DATE", "TIMESTAMP", "TIME"}, "date"}, {[]string{"JSON"}, "json"},
		{[]string{"ARRAY"}, "array"}, {[]string{"UUID"}, "uuid"},
	} {
		for _, name := range rule.names {
			if strings.Contains(typeName, name) {
				return rule.kind
			}
		}
	}
	return "string"
}
