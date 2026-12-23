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
	// PostgreSQL 17 composite types: SELECT typname FROM pg_type WHERE
	// typnamespace = 'pg_catalog'::regnamespace AND typtype = 'c' ORDER BY 1.
	case "pg_aggregate", "pg_am", "pg_amop", "pg_amproc", "pg_attrdef", "pg_attribute", "pg_auth_members", "pg_authid",
		"pg_available_extension_versions", "pg_available_extensions", "pg_backend_memory_contexts", "pg_cast", "pg_class",
		"pg_collation", "pg_config", "pg_constraint", "pg_conversion", "pg_cursors", "pg_database", "pg_db_role_setting",
		"pg_default_acl", "pg_depend", "pg_description", "pg_enum", "pg_event_trigger", "pg_extension", "pg_file_settings",
		"pg_foreign_data_wrapper", "pg_foreign_server", "pg_foreign_table", "pg_group", "pg_hba_file_rules", "pg_ident_file_mappings",
		"pg_index", "pg_indexes", "pg_inherits", "pg_init_privs", "pg_language", "pg_largeobject", "pg_largeobject_metadata",
		"pg_locks", "pg_matviews", "pg_namespace", "pg_opclass", "pg_operator", "pg_opfamily", "pg_parameter_acl",
		"pg_partitioned_table", "pg_policies", "pg_policy", "pg_prepared_statements", "pg_prepared_xacts", "pg_proc",
		"pg_publication", "pg_publication_namespace", "pg_publication_rel", "pg_publication_tables", "pg_range",
		"pg_replication_origin", "pg_replication_origin_status", "pg_replication_slots", "pg_rewrite", "pg_roles", "pg_rules",
		"pg_seclabel", "pg_seclabels", "pg_sequence", "pg_sequences", "pg_settings", "pg_shadow", "pg_shdepend",
		"pg_shdescription", "pg_shmem_allocations", "pg_shseclabel", "pg_stat_activity", "pg_stat_all_indexes", "pg_stat_all_tables",
		"pg_stat_archiver", "pg_stat_bgwriter", "pg_stat_checkpointer", "pg_stat_database", "pg_stat_database_conflicts",
		"pg_stat_gssapi", "pg_stat_io", "pg_stat_progress_analyze", "pg_stat_progress_basebackup", "pg_stat_progress_cluster",
		"pg_stat_progress_copy", "pg_stat_progress_create_index", "pg_stat_progress_vacuum", "pg_stat_recovery_prefetch",
		"pg_stat_replication", "pg_stat_replication_slots", "pg_stat_slru", "pg_stat_ssl", "pg_stat_subscription",
		"pg_stat_subscription_stats", "pg_stat_sys_indexes", "pg_stat_sys_tables", "pg_stat_user_functions", "pg_stat_user_indexes",
		"pg_stat_user_tables", "pg_stat_wal", "pg_stat_wal_receiver", "pg_stat_xact_all_tables", "pg_stat_xact_sys_tables",
		"pg_stat_xact_user_functions", "pg_stat_xact_user_tables", "pg_statio_all_indexes", "pg_statio_all_sequences",
		"pg_statio_all_tables", "pg_statio_sys_indexes", "pg_statio_sys_sequences", "pg_statio_sys_tables", "pg_statio_user_indexes",
		"pg_statio_user_sequences", "pg_statio_user_tables", "pg_statistic", "pg_statistic_ext", "pg_statistic_ext_data",
		"pg_stats", "pg_stats_ext", "pg_stats_ext_exprs", "pg_subscription", "pg_subscription_rel", "pg_tables", "pg_tablespace",
		"pg_timezone_abbrevs", "pg_timezone_names", "pg_transform", "pg_trigger", "pg_ts_config", "pg_ts_config_map", "pg_ts_dict",
		"pg_ts_parser", "pg_ts_template", "pg_type", "pg_user", "pg_user_mapping", "pg_user_mappings", "pg_views", "pg_wait_events":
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
