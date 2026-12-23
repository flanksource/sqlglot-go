package postgres

import (
	"bytes"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"ariga.io/atlas/sql/schema"
	"github.com/flanksource/sqlglot-go/migrate"
	"github.com/flanksource/sqlglot-go/sqlglot"
	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/gohcl"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/lib/pq"
	"github.com/zclconf/go-cty/cty"
	"golang.org/x/text/unicode/norm"
)

var (
	// A dollar-quoted JSON object looks like an HCL template escape ($${).
	// Ordinary $${name} and %%{ escapes are intentional and valid.
	dollarJSON = regexp.MustCompile(`\$\$\{(?:[^$]|\$[^$])*\}\s*\$\$`)
	paramName  = regexp.MustCompile(`^[a-z_][a-z0-9_]*$`)
	// Keep modifiers in DDL. PostgreSQL discards them only when identifying an overload.
	typeModifier   = regexp.MustCompile(`\(([0-9]+)(?:, *(-?[0-9]+))?\)`)
	typeSyntax     = regexp.MustCompile(`^([a-z_][a-z0-9_]*\.)?([a-z_][a-z0-9_]*|double precision|character varying|bit varying)(` + typeModifier.String() + `)?( (with|without) time zone)?(\[\])*$`)
	sqlTypeAliases = map[string]string{
		"int": "int4", "integer": "int4", "smallint": "int2", "bigint": "int8",
		"real": "float4", "double precision": "float8", "float": "float8",
		"boolean": "bool", "decimal": "numeric", "dec": "numeric",
		"character varying": "varchar", "character": "bpchar", "char": "bpchar", "nchar": "bpchar",
		"bit varying": "varbit", "timestamp with time zone": "timestamptz", "time with time zone": "timetz",
		"timestamp without time zone": "timestamp", "time without time zone": "time",
	}
	modifierLimits = map[string][2]int{
		"numeric": {1, 1000}, "varchar": {1, 10485760}, "bpchar": {1, 10485760}, "bit": {1, 83886080}, "varbit": {1, 83886080},
		"time": {0, 6}, "timetz": {0, 6}, "timestamp": {0, 6}, "timestamptz": {0, 6}, "interval": {0, 6},
	}
)

type functionBlock struct {
	Schema     hcl.Expression `hcl:"schema"`
	Lang       hcl.Expression `hcl:"lang"`
	As         hcl.Expression `hcl:"as"`
	Comment    *hcl.Attribute `hcl:"comment"`
	Strict     *hcl.Attribute `hcl:"strict"`
	Volatility *hcl.Attribute `hcl:"volatility"`
	Security   *hcl.Attribute `hcl:"security"`
	Parallel   *hcl.Attribute `hcl:"parallel"`
	Depends    *hcl.Attribute `hcl:"depends_on"`
	Return     *hcl.Attribute `hcl:"return"`
	Set        *hcl.Attribute `hcl:"return_set"`
	Table      *struct {
		Columns []struct {
			Name string         `hcl:"name,label"`
			Type hcl.Expression `hcl:"type"`
		} `hcl:"column,block"`
	} `hcl:"return_table,block"`
	Args []struct {
		Name    string         `hcl:"name,label"`
		Type    hcl.Expression `hcl:"type"`
		Mode    *hcl.Attribute `hcl:"mode"`
		Default *hcl.Attribute `hcl:"default"`
	} `hcl:"arg,block"`
	Config *struct {
		Params hcl.Body `hcl:",remain"`
	} `hcl:"config_params,block"`
}

// cty normalizes strings before Expr.Value. Decode quoted HCL escapes first
// so a combining character written as \u0301 is checked just like raw text.
func validateSQLSource(expr hcl.Expression, source []byte) error {
	r := expr.Range()
	raw := r.SliceBytes(source)
	if !norm.NFC.IsNormal(raw) {
		return fmt.Errorf("SQL must use NFC Unicode normalization")
	}
	if !bytes.Contains(raw, []byte(`\u`)) && !bytes.Contains(raw, []byte(`\U`)) {
		return nil
	}
	tokens, diags := hclsyntax.LexExpression(raw, r.Filename, r.Start)
	if diags.HasErrors() {
		return diags
	}
	for _, tok := range tokens {
		if tok.Type != hclsyntax.TokenQuotedLit {
			continue
		}
		literal, diags := hclsyntax.ParseStringLiteralToken(tok)
		if diags.HasErrors() {
			return diags
		}
		if !norm.NFC.IsNormalString(literal) {
			return fmt.Errorf("SQL must use NFC Unicode normalization")
		}
	}
	return nil
}

func decodeFunction(b *hclsyntax.Block, realm *schema.Realm, source []byte) (migrate.Definition, error) {
	var d migrate.Definition
	if len(b.Labels) != 1 || !validName(b.Labels[0]) {
		return d, fmt.Errorf("expected one non-empty function name of at most 63 bytes")
	}
	// gohcl requires a fixed label count. PostgreSQL allows unnamed arguments.
	for _, arg := range b.Body.Blocks {
		if arg.Type != "arg" {
			continue
		}
		if len(arg.Labels) == 0 {
			arg.Labels, arg.LabelRanges = []string{""}, []hcl.Range{arg.TypeRange}
		} else if !validName(arg.Labels[0]) {
			return d, fmt.Errorf("invalid argument name %q", arg.Labels[0])
		}
	}
	var block functionBlock
	if diag := gohcl.DecodeBody(b.Body, nil, &block); diag.HasErrors() {
		return d, diag
	}
	kind, ns := reference(block.Schema)
	if kind != "schema" || !validName(ns) {
		return d, fmt.Errorf("schema must reference a declared schema (e.g. schema.public)")
	}
	if _, ok := realm.Schema(ns); !ok {
		return d, fmt.Errorf("undeclared schema %q", ns)
	}
	if dollarJSON.Match(block.As.Range().SliceBytes(source)) {
		return d, fmt.Errorf("HCL rewrites $${ in as; separate the dollar quote from the opening brace, e.g. $j$ { ... } $j$")
	}
	body, err := stringValue(block.As)
	if err != nil || strings.TrimSpace(body) == "" {
		return d, fmt.Errorf("as must contain a non-empty function body string without NUL bytes")
	}
	f := &migrate.Function{Language: hcl.ExprAsKeyword(block.Lang)}
	if f.Language != "SQL" && f.Language != "PLpgSQL" {
		return d, fmt.Errorf("lang must be SQL or PLpgSQL")
	}
	if block.Comment != nil {
		comment, err := stringValue(block.Comment.Expr)
		if err != nil {
			return d, fmt.Errorf("comment: %w", err)
		}
		f.Comment = &comment
	}
	if block.Strict != nil {
		v, diag := block.Strict.Expr.Value(nil)
		if diag.HasErrors() || v.IsNull() || v.Type() != cty.Bool {
			return d, fmt.Errorf("strict must be a boolean")
		}
		f.Strict = new(v.True())
	}
	d = migrate.Definition{Name: migrate.Name{Schema: ns, Name: b.Labels[0]}, Kind: "function", SQL: body, Function: f}
	if f.Volatility, err = keyword(block.Volatility, "VOLATILE", "STABLE", "IMMUTABLE"); err != nil {
		return d, err
	}
	if f.Security, err = keyword(block.Security, "INVOKER", "DEFINER"); err != nil {
		return d, err
	}
	if f.Parallel, err = keyword(block.Parallel, "UNSAFE", "RESTRICTED", "SAFE"); err != nil {
		return d, err
	}
	if d.Dependencies, err = declaredDependencies(block.Depends, ns); err != nil {
		return d, err
	}
	if err := block.signature(f, source); err != nil {
		return d, err
	}
	if block.Config != nil {
		f.Config, err = configParams(block.Config.Params)
	}
	return d, err
}

func validName(s string) bool {
	return strings.TrimSpace(s) != "" && len(s) <= 63 && !strings.ContainsRune(s, 0)
}

func keyword(attr *hcl.Attribute, choices ...string) (string, error) {
	if attr == nil {
		return "", nil
	}
	v := hcl.ExprAsKeyword(attr.Expr)
	if !slices.Contains(choices, v) {
		return "", fmt.Errorf("%s must be one of %s", attr.Name, strings.Join(choices, ", "))
	}
	return v, nil
}

func (b *functionBlock) signature(f *migrate.Function, source []byte) error {
	inputs, results := map[string]bool{}, map[string]bool{}
	// PL/pgSQL puts all parameters in one namespace. SQL allows an input
	// and an output to share a name, but INOUT occupies both namespaces.
	if f.Language == "PLpgSQL" {
		results = inputs
	}
	var variadic, defaults bool
	var outputs []string
	for i, arg := range b.Args {
		mode, err := keyword(arg.Mode, "IN", "OUT", "INOUT", "VARIADIC")
		if err != nil {
			return err
		}
		input, output := mode != "OUT", mode == "OUT" || mode == "INOUT"
		if arg.Name != "" && (input && inputs[arg.Name] || output && results[arg.Name]) {
			return fmt.Errorf("duplicate argument %q", arg.Name)
		}
		typ, err := functionType(arg.Type)
		if err != nil {
			return fmt.Errorf("arg %d: %w", i+1, err)
		}
		a, id := migrate.FunctionArg{Name: arg.Name, Mode: mode, Type: typ}, identityType(typ)
		if output {
			results[arg.Name] = true
			outputs = append(outputs, id)
		}
		if !input {
			if arg.Default != nil {
				return fmt.Errorf("OUT argument cannot have a default")
			}
		} else {
			inputs[arg.Name] = true
			if variadic {
				return fmt.Errorf("VARIADIC must be the last input argument")
			}
			variadic = mode == "VARIADIC"
			if variadic && !strings.HasSuffix(typ, "[]") && id != "anyarray" && id != "anycompatiblearray" {
				return fmt.Errorf("VARIADIC requires an array type")
			}
			if arg.Default != nil {
				defaults = true
				if a.Default, err = defaultSQL(arg.Default.Expr, source); err != nil {
					return fmt.Errorf("arg %d default: %w", i+1, err)
				}
			} else if defaults {
				return fmt.Errorf("all input arguments after a default need defaults")
			}
		}
		f.Args = append(f.Args, a)
	}
	if b.Return != nil && b.Set != nil || b.Table != nil && (b.Return != nil || b.Set != nil) {
		return fmt.Errorf("return, return_set and return_table are mutually exclusive")
	}
	if b.Table != nil {
		if len(outputs) > 0 {
			return fmt.Errorf("return_table cannot be combined with OUT or INOUT")
		}
		if len(b.Table.Columns) == 0 {
			return fmt.Errorf("return_table requires columns")
		}
		for _, col := range b.Table.Columns {
			if !validName(col.Name) || results[col.Name] {
				return fmt.Errorf("invalid or duplicate output name %q", col.Name)
			}
			results[col.Name] = true
			typ, err := functionType(col.Type)
			if err != nil {
				return fmt.Errorf("column %q: %w", col.Name, err)
			}
			f.Table = append(f.Table, migrate.Column{Name: col.Name, Type: typ})
		}
		return nil
	}
	result := b.Return
	if b.Set != nil {
		result, f.SetOf = b.Set, true
	}
	if result == nil {
		if len(outputs) == 0 {
			return fmt.Errorf("expected return, return_set, return_table or OUT/INOUT arguments")
		}
		return nil
	}
	typ, err := functionType(result.Expr)
	if err != nil {
		return fmt.Errorf("%s: %w", result.Name, err)
	}
	if len(outputs) == 1 && identityType(typ) != outputs[0] || len(outputs) > 1 && identityType(typ) != "record" {
		return fmt.Errorf("return type conflicts with OUT/INOUT arguments")
	}
	f.Return = typ
	return nil
}

func configParams(body hcl.Body) (map[string][]string, error) {
	attrs, diag := body.JustAttributes()
	if diag.HasErrors() {
		return nil, diag
	}
	config := make(map[string][]string, len(attrs))
	for name, attr := range attrs {
		v, err := stringValue(attr.Expr)
		if !paramName.MatchString(name) || err != nil {
			return nil, fmt.Errorf("config_params: expected a lower-case setting name and string value for %q", name)
		}
		values := []string{v}
		if (name == "search_path" || name == "temp_tablespaces") && v != "" {
			values = strings.Split(v, ",")
			for i, item := range values {
				values[i] = strings.TrimSpace(item)
				if !validName(values[i]) || strings.Contains(values[i], `"`) {
					return nil, fmt.Errorf("invalid %s entry %q", name, item)
				}
			}
		}
		config[name] = values
	}
	return config, nil
}

func defaultSQL(expr hcl.Expression, source []byte) (string, error) {
	if err := validateSQLSource(expr, source); err != nil {
		return "", err
	}
	if call, ok := expr.(*hclsyntax.FunctionCallExpr); ok && call.Name == "sql" {
		sql, err := rawSQL(call)
		if err != nil {
			return "", err
		}
		// A list parses as a tuple rather than a single parenthesized expression.
		parsed, err := sqlglot.ParseOne("("+sql+")", "postgres")
		if err != nil || parsed == nil || parsed.Class != "Paren" || len(parsed.FindAll("Alias", "Select")) != 0 {
			return "", fmt.Errorf("expected one SQL default expression")
		}
		return sql, nil
	}
	v, diag := expr.Value(nil)
	if !diag.HasErrors() && !v.IsNull() {
		switch v.Type() {
		case cty.String:
			if !strings.ContainsRune(v.AsString(), 0) {
				return pq.QuoteLiteral(v.AsString()), nil
			}
		case cty.Number:
			return v.AsBigFloat().Text('f', -1), nil
		case cty.Bool:
			return strings.ToUpper(fmt.Sprint(v.True())), nil
		}
	}
	return "", fmt.Errorf("expected a string, number, boolean or sql(\"expression\")")
}

func stringValue(expr hcl.Expression) (string, error) {
	v, diag := expr.Value(nil)
	if diag.HasErrors() || v.IsNull() || v.Type() != cty.String || strings.ContainsRune(v.AsString(), 0) {
		return "", fmt.Errorf("expected a string without NUL bytes")
	}
	return v.AsString(), nil
}

func rawSQL(call *hclsyntax.FunctionCallExpr) (string, error) {
	if len(call.Args) == 1 && !call.ExpandFinal {
		if v, err := stringValue(call.Args[0]); err == nil && strings.TrimSpace(v) != "" {
			return v, nil
		}
	}
	return "", fmt.Errorf("sql() requires one non-empty string")
}

func functionType(expr hcl.Expression) (string, error) {
	typ := hcl.ExprAsKeyword(expr)
	if typ == "double_precision" {
		typ = "double precision"
	} else if call, ok := expr.(*hclsyntax.FunctionCallExpr); ok {
		if call.Name == "sql" {
			v, err := rawSQL(call)
			if err != nil {
				return "", err
			}
			typ = strings.ToLower(strings.TrimSpace(v))
		} else {
			if call.ExpandFinal {
				return "", fmt.Errorf("unsupported type argument expansion")
			}
			params := make([]string, len(call.Args))
			for i, arg := range call.Args {
				var n int
				if diag := gohcl.DecodeExpression(arg, nil, &n); diag.HasErrors() {
					return "", fmt.Errorf("type parameters must be integers")
				}
				params[i] = strconv.Itoa(n)
			}
			typ = call.Name + "(" + strings.Join(params, ",") + ")"
		}
	}
	if !typeSyntax.MatchString(typ) {
		return "", fmt.Errorf("expected a PostgreSQL type or sql(\"type\"), got %q", typ)
	}
	base, array := strings.CutSuffix(identityType(typ), "[]")
	if strings.HasPrefix(base[strings.LastIndexByte(base, '.')+1:], "_") {
		return "", fmt.Errorf("unsupported internal array name %q; use element_type[]", typ)
	}
	if params := typeModifier.FindStringSubmatch(typ); params != nil {
		n, err := strconv.Atoi(params[1])
		lim, ok := modifierLimits[base]
		s, serr := strconv.Atoi(params[2])
		// pg_catalog.interval(n) rejects a bare precision; only SQL INTERVAL(n) accepts it.
		if err != nil || !ok || n < lim[0] || n > lim[1] ||
			(params[2] != "" && (base != "numeric" || serr != nil || s < -1000 || s > 1000)) ||
			(base == "interval" && strings.HasPrefix(typ, "pg_catalog.")) {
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

func signatureType(typ string) string {
	return typeModifier.ReplaceAllString(typ, "")
}

func identityType(typ string) string {
	base, _, array := strings.Cut(signatureType(typ), "[")
	// SQL aliases apply only to unqualified names. In particular, char means
	// bpchar, but pg_catalog.char is the single-byte internal type.
	if catalog, ok := strings.CutPrefix(base, "pg_catalog."); ok {
		base = catalog
	} else if alias, ok := sqlTypeAliases[base]; ok {
		base = alias
	}
	if array {
		return base + "[]"
	}
	return base
}
