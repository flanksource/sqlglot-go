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
	if call, ok := expr.(*hclsyntax.FunctionCallExpr); ok {
		if call.Name == "sql" {
			v, err := rawSQL(call)
			if err != nil {
				return "", err
			}
			typ = strings.ToLower(strings.TrimSpace(v))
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
	if typ == "double_precision" && hcl.ExprAsKeyword(expr) != "" {
		typ = "double precision"
	}
	if !typeSyntax.MatchString(typ) {
		return "", fmt.Errorf("expected a PostgreSQL type or sql(\"type\"), got %q", typ)
	}
	base, array := strings.CutSuffix(identityType(typ), "[]")
	if strings.HasPrefix(base[strings.LastIndexByte(base, '.')+1:], "_") {
		return "", fmt.Errorf("unsupported internal array name %q; use element_type[]", typ)
	}
	if params := typeModifier.FindStringSubmatch(typ); params != nil {
		precision, err := strconv.Atoi(params[1])
		if err != nil || !validModifiers(base, precision, params[2]) {
			return "", fmt.Errorf("invalid type modifiers for %s", typ)
		}
	}
	// PostgreSQL 17 pg_type names, not SQL aliases. Custom types must be
	// qualified because offline overload detection cannot resolve search_path.
	switch base {
	case "void", "unknown", "internal", "trigger", "event_trigger", "pg_ddl_command",
		"any", "anyarray", "anyelement", "anyenum", "anymultirange", "anynonarray", "anyrange",
		"anycompatible", "anycompatiblearray", "anycompatiblemultirange", "anycompatiblenonarray", "anycompatiblerange",
		"fdw_handler", "index_am_handler", "language_handler", "table_am_handler", "tsm_handler",
		"pg_brin_bloom_summary", "pg_brin_minmax_multi_summary", "pg_dependencies", "pg_mcv_list", "pg_ndistinct", "pg_node_tree":
		if array {
			return "", fmt.Errorf("PostgreSQL has no array type for %s", base)
		}
	case "numeric", "varchar", "char", "bpchar", "bit", "varbit", "time", "timetz", "timestamp", "timestamptz", "interval",
		"int2", "int4", "int8", "float4", "float8", "bool", "text", "bytea", "uuid", "json", "jsonb", "jsonpath",
		"date", "inet", "cidr", "macaddr", "macaddr8", "money", "xml", "oid", "record", "name", "tsvector", "tsquery",
		"int4range", "int8range", "numrange", "daterange", "tsrange", "tstzrange", "int4multirange", "int8multirange",
		"nummultirange", "datemultirange", "tsmultirange", "tstzmultirange", "point", "line", "lseg", "box", "path", "polygon", "circle",
		"regclass", "regcollation", "regconfig", "regdictionary", "regnamespace", "regoper", "regoperator", "regproc", "regprocedure", "regrole", "regtype",
		"aclitem", "cid", "cstring", "gtsvector", "int2vector", "oidvector", "pg_lsn", "pg_snapshot", "refcursor", "tid", "txid_snapshot", "xid", "xid8":
	default:
		if strings.HasPrefix(typ, "pg_catalog.") {
			return "", fmt.Errorf("unsupported pg_catalog type %q; use its catalog name", typ)
		}
		if !strings.Contains(base, ".") || strings.Contains(base, " ") {
			return "", fmt.Errorf("unsupported PostgreSQL type %q; use a schema-qualified custom type such as sql(\"public.status\")", typ)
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
	case "varchar", "bpchar":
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
	// SQL aliases apply only to unqualified names. In particular, char means
	// bpchar, but pg_catalog.char is the single-byte internal type.
	if catalog, ok := strings.CutPrefix(base, "pg_catalog."); ok {
		base = catalog
	} else {
		base = catalogName(base)
	}
	if array {
		return base + "[]"
	}
	return base
}

func catalogName(base string) string {
	switch base {
	case "int", "integer":
		return "int4"
	case "smallint":
		return "int2"
	case "bigint":
		return "int8"
	case "real":
		return "float4"
	case "double precision", "float":
		return "float8"
	case "boolean":
		return "bool"
	case "decimal", "dec":
		return "numeric"
	case "character varying":
		return "varchar"
	case "character", "char", "nchar":
		return "bpchar"
	case "bit varying":
		return "varbit"
	case "timestamp with time zone":
		return "timestamptz"
	case "time with time zone":
		return "timetz"
	case "timestamp without time zone", "time without time zone":
		return strings.TrimSuffix(base, " without time zone")
	}
	return base
}
