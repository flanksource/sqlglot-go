package mssqlcatalog

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// RoutineType is the sys.objects type code of a routine.
type RoutineType string

const (
	Procedure           RoutineType = "P"
	ScalarFunction      RoutineType = "FN"
	InlineTableFunction RoutineType = "IF"
	TableFunction       RoutineType = "TF"
)

// IsFunction reports whether t is one of the function types.
func (t RoutineType) IsFunction() bool {
	return t == ScalarFunction || t == InlineTableFunction || t == TableFunction
}

// Routine is one stored procedure or T-SQL function. Definition is the
// sys.sql_modules text (nil when withheld or encrypted). ReturnType is the
// scalar return type for FN, "TABLE" for IF/TF, and nil for procedures.
type Routine struct {
	CreateDate                  *time.Time
	ReturnSchema                string
	UserDefined                 bool
	MaxLength, Precision, Scale int
	Schema                      string
	Name                        string
	Type                        RoutineType
	Definition                  *string
	ReturnType                  *string
}

// Routines lists the procedures and T-SQL functions in the scope ordered by
// name.
func Routines(ctx context.Context, q Queryer, scope Scope) ([]Routine, error) {
	if err := scope.validate(); err != nil {
		return nil, err
	}
	var b binds
	schema := b.add(scope.Schema)
	detail, join := "", ""
	if scope.Details {
		detail = ",o.create_date,COALESCE(SCHEMA_NAME(rt.schema_id),''),COALESCE(rt.is_user_defined,0),COALESCE(rp.max_length,0),COALESCE(rp.precision,0),COALESCE(rp.scale,0)"
		join = " LEFT JOIN sys.parameters rp ON rp.object_id=o.object_id AND rp.parameter_id=0 LEFT JOIN sys.types rt ON rt.user_type_id=rp.user_type_id "
	}
	definition := b.definition("m.definition", scope.DefinitionLimit)
	reuse := scope.PriorDefinition != nil || scope.DefinitionByDigest != nil
	if reuse {
		if scope.DefinitionLimit != 0 {
			return nil, fmt.Errorf("routine reuse requires full definitions")
		}
		definition = "CONVERT(varchar(64), HASHBYTES('SHA2_256', m.definition), 2)"
	}
	query := fmt.Sprintf(`SELECT
			s.name, o.name, RTRIM(o.type), %s,
			CASE
				WHEN o.type = 'FN' THEN (
					SELECT TOP 1 t.name
					FROM sys.parameters p
					INNER JOIN sys.types t ON p.user_type_id = t.user_type_id
					WHERE p.object_id = o.object_id AND p.parameter_id = 0
				)
				WHEN o.type IN ('IF', 'TF') THEN 'TABLE'
				ELSE NULL
			END%s
		FROM sys.objects o
		INNER JOIN sys.schemas s ON o.schema_id = s.schema_id
		LEFT JOIN sys.sql_modules m ON m.object_id = o.object_id%s
		WHERE s.name = %s AND o.type IN ('P', 'FN', 'IF', 'TF')%s
		ORDER BY o.name`, definition, detail, join, schema, b.in("o.name", scope.Names))
	rows, err := collect(ctx, q, catalogQuery{Text: query, Args: b.args}, func(rows Rows) (Routine, error) { return scanRoutine(rows, scope.Details) })
	if err != nil || !reuse {
		return rows, err
	}
	return resolveDefinitions(ctx, q, scope, rows)
}

func scanRoutine(rows Rows, details bool) (Routine, error) {
	var r Routine
	var definition, returnType sql.NullString
	dest := []any{&r.Schema, &r.Name, &r.Type, &definition, &returnType}
	if details {
		dest = append(dest, &r.CreateDate, &r.ReturnSchema, &r.UserDefined, &r.MaxLength, &r.Precision, &r.Scale)
	}
	if err := rows.Scan(dest...); err != nil {
		return r, err
	}
	if r.Type != Procedure && !r.Type.IsFunction() {
		return r, fmt.Errorf("unexpected routine type %q for %s.%s", r.Type, r.Schema, r.Name)
	}
	r.Definition, r.ReturnType = nullableString(definition), nullableString(returnType)
	return r, nil
}

// Parameter is one declared routine parameter. A scalar function's return
// value (parameter_id 0) is excluded; Routine.ReturnType carries it.
type Parameter struct {
	ReadOnly, UserDefined bool
	TypeSchema            string
	Routine               string
	Name                  string
	DataType              string
	Position              int
	MaxLength             int
	Precision             int
	Scale                 int
	Output                bool
}

// Parameters lists the parameters of every routine in the scope ordered by
// routine name then parameter id.
func Parameters(ctx context.Context, q Queryer, scope Scope) ([]Parameter, error) {
	if err := scope.validate(); err != nil {
		return nil, err
	}
	var b binds
	detail := ""
	if scope.Details {
		detail = ", p.is_readonly, t.is_user_defined, SCHEMA_NAME(t.schema_id)"
	}
	query := fmt.Sprintf(`SELECT
			o.name AS proc_name,
			p.name AS param_name,
			t.name AS data_type,
			p.parameter_id AS position,
			p.max_length,
			p.precision,
			p.scale,
			p.is_output%s
		FROM sys.parameters p
		INNER JOIN sys.types t ON p.user_type_id = t.user_type_id
		INNER JOIN sys.objects o ON p.object_id = o.object_id
		INNER JOIN sys.schemas s ON o.schema_id = s.schema_id
		WHERE s.name = %s
		AND o.type IN ('P', 'FN', 'IF', 'TF')
		AND p.parameter_id > 0%s
		ORDER BY o.name, p.parameter_id`, detail, b.add(scope.Schema), b.in("o.name", scope.Names))
	return collect(ctx, q, catalogQuery{Text: query, Args: b.args}, func(rows Rows) (Parameter, error) {
		var p Parameter
		dest := []any{&p.Routine, &p.Name, &p.DataType, &p.Position, &p.MaxLength, &p.Precision, &p.Scale, &p.Output}
		if scope.Details {
			dest = append(dest, &p.ReadOnly, &p.UserDefined, &p.TypeSchema)
		}
		return p, rows.Scan(dest...)
	})
}
