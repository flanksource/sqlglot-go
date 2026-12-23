package postgres

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/gohcl"
	"github.com/hashicorp/hcl/v2/hclsyntax"
)

// Keep modifiers in DDL. PostgreSQL discards them only when identifying an overload.
var typeModifier = regexp.MustCompile(`\(([0-9]+)(?:, *(-?[0-9]+))?\)`)
var typeSyntax = regexp.MustCompile(`^([a-z_][a-z0-9_]*\.)?([a-z_][a-z0-9_]*|double precision|character varying|bit varying)(` + typeModifier.String() + `)?( (with|without) time zone)?(\[\])*$`)

func functionType(expr hcl.Expression) (string, error) {
	typ := hcl.ExprAsKeyword(expr)
	raw := false
	if call, ok := expr.(*hclsyntax.FunctionCallExpr); ok {
		if call.Name == "sql" {
			v, err := rawSQL(call)
			if err != nil {
				return "", err
			}
			typ, raw = strings.ToLower(strings.TrimSpace(v)), true
		} else {
			var params []string
			for _, arg := range call.Args {
				var n int
				if diag := gohcl.DecodeExpression(arg, nil, &n); diag.HasErrors() {
					return "", fmt.Errorf("type parameters must be integers")
				}
				params = append(params, fmt.Sprint(n))
			}
			if call.ExpandFinal {
				return "", fmt.Errorf("unsupported type argument expansion")
			}
			typ = call.Name + "(" + strings.Join(params, ",") + ")"
		}
	}
	if typ == "double_precision" {
		typ = "double precision"
	}
	if !typeSyntax.MatchString(typ) {
		return "", fmt.Errorf("expected a PostgreSQL type or sql(\"type\"), got %q", typ)
	}
	base, array := strings.CutSuffix(identityType(typ), "[]")
	if array {
		// PostgreSQL 17 pseudo-types without a corresponding array in pg_type.
		switch base {
		case "void", "unknown", "internal", "trigger", "event_trigger", "pg_ddl_command",
			"any", "anyarray", "anyelement", "anyenum", "anymultirange", "anynonarray", "anyrange",
			"anycompatible", "anycompatiblearray", "anycompatiblemultirange", "anycompatiblenonarray", "anycompatiblerange",
			"fdw_handler", "index_am_handler", "language_handler", "table_am_handler", "tsm_handler":
			return "", fmt.Errorf("PostgreSQL has no array type for %s", base)
		}
	}
	if params := typeModifier.FindStringSubmatch(typ); params != nil {
		precision, err := strconv.Atoi(params[1])
		if err != nil || !validModifiers(base, precision, params[2]) {
			return "", fmt.Errorf("invalid type modifiers for %s", typ)
		}
	}
	switch base {
	case "numeric", "varchar", "char", "bit", "varbit", "time", "timetz", "timestamp", "timestamptz", "interval",
		"smallint", "integer", "bigint", "real", "double precision", "boolean", "text", "bytea", "uuid", "json", "jsonb",
		"date", "inet", "cidr", "macaddr", "money", "xml", "oid", "record", "void", "name", "tsvector", "tsquery":
	default:
		if !raw || strings.Contains(base, " ") {
			return "", fmt.Errorf("unsupported PostgreSQL type %q; use sql(\"type\") for custom types", typ)
		}
	}
	return typ, nil
}

func validModifiers(base string, n int, scale string) bool {
	if scale != "" {
		s, err := strconv.Atoi(scale)
		if base != "numeric" || err != nil || s < -1000 || s > 1000 {
			return false
		}
	}
	switch base {
	case "numeric":
		return n >= 1 && n <= 1000
	case "varchar", "char":
		return n >= 1 && n <= 10485760
	case "bit", "varbit":
		return n >= 1 && n <= 83886080
	case "time", "timetz", "timestamp", "timestamptz", "interval":
		return n <= 6
	}
	return false
}

func signatureType(typ string) string {
	return typeModifier.ReplaceAllString(typ, "")
}

func identityType(typ string) string {
	base, _, array := strings.Cut(signatureType(typ), "[")
	// SQL char means bpchar. The catalog's single-byte char is a distinct type.
	if base != "pg_catalog.char" {
		base = strings.TrimPrefix(base, "pg_catalog.")
	}
	switch base {
	case "int", "int4":
		base = "integer"
	case "int2":
		base = "smallint"
	case "int8":
		base = "bigint"
	case "float4":
		base = "real"
	case "float8", "float":
		base = "double precision"
	case "bool":
		base = "boolean"
	case "decimal":
		base = "numeric"
	case "character varying":
		base = "varchar"
	case "character", "bpchar":
		base = "char"
	case "bit varying":
		base = "varbit"
	case "timestamp with time zone":
		base = "timestamptz"
	case "time with time zone":
		base = "timetz"
	case "timestamp without time zone", "time without time zone":
		base = strings.TrimSuffix(base, " without time zone")
	}
	if array {
		return base + "[]"
	}
	return base
}
