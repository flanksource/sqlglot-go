// Package analysis resolves statement-level SQL accesses and result expressions.
package analysis

import (
	"fmt"
	"github.com/flanksource/sqlglot-go/sqlglot"
	"strings"
)

type Reference struct{ Module, Package, Type, Field, NodeType string }
type Literal struct {
	Value     *string
	FieldType string
}
type Argument struct {
	Name    *string
	Literal *Literal
	Rows    [][]Argument
}
type Comparison struct{ Column, Parameter, Op string }
type Event struct {
	Mode       string
	Ref        Reference
	Arguments  []*Argument
	Filters    []*Argument
	Parameters []Comparison
	Where      string
}
type Statement struct {
	Events []*Event
	// Unknown are the columns no table holds, which only Columns can tell.
	Unknown    []UnknownColumn
	Properties map[string]string
	Result     *Result
}

// UnknownColumn is an unqualified column read where every table in reach is
// described and none holds it. Tables are those looked in, innermost first.
type UnknownColumn struct {
	Column string
	Tables []Reference
}
type Columns interface {
	// Holds reports whether the table holds the column, both as written;
	// known is false for a table it does not describe.
	Holds(catalog, schema, table, column string) (holds, known bool)
}

// UnsupportedSQLError reports a parsed statement with unknown access semantics.
type UnsupportedSQLError struct{ Class string }

func (e *UnsupportedSQLError) Error() string {
	return "unsupported SQL statement: " + e.Class
}

func Parse(query, dialect string, columns Columns) (*Statement, error) {
	if strings.TrimSpace(query) == "" {
		return nil, fmt.Errorf("empty SQL string")
	}
	dialect = NormalizeDialect(dialect)
	root, err := sqlglot.ParseOne(query, dialect)
	if err != nil {
		return nil, fmt.Errorf("parse SQL (%s): %w", dialect, err)
	}
	return Analyze(root, dialect, columns)
}

func Analyze(root *sqlglot.Expression, dialect string, columns Columns) (*Statement, error) {
	if root == nil {
		return nil, fmt.Errorf("SQL parser returned no statement")
	}
	if len(root.FindAll("Command")) > 0 {
		return nil, &UnsupportedSQLError{Class: "Command"}
	}
	c := converter{dialect: NormalizeDialect(dialect), columns: columns}
	a := newAccess(c, root)
	if err := a.statement(root); err != nil {
		return nil, err
	}
	props := map[string]string{"sqlStmtType": strings.ToLower(root.Class)}
	if err := c.primaryDetails(root, a.primary, props); err != nil {
		return nil, err
	}
	if err := c.recordlessExpression(root, a.primary, props); err != nil {
		return nil, err
	}
	return &Statement{Events: a.body, Unknown: a.unknown, Properties: props, Result: a.result}, nil
}

// NormalizeDialect is the sqlglot name of a dialect: postgres when none is
// named, tsql for SQL Server.
func NormalizeDialect(dialect string) string {
	dialect = strings.ToLower(dialect)
	switch dialect {
	case "", "postgresql":
		return "postgres"
	case "sqlserver", "mssql":
		return "tsql"
	}
	return dialect
}

type converter struct {
	dialect string
	columns Columns
}

func child(e *sqlglot.Expression, key string) *sqlglot.Expression {
	if e == nil {
		return nil
	}
	value, _ := e.Args[key].(*sqlglot.Expression)
	return value
}

func children(e *sqlglot.Expression) []*sqlglot.Expression {
	return list(e, "expressions")
}

func list(e *sqlglot.Expression, key string) []*sqlglot.Expression {
	if e == nil {
		return nil
	}
	value, _ := e.Args[key].([]*sqlglot.Expression)
	return value
}

func tableName(target *sqlglot.Expression) string {
	if target != nil && target.Class == "Schema" {
		target = target.This()
	}
	if name := target.Name(); name != "" {
		return name
	}
	return "unknown"
}
