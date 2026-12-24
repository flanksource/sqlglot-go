package postgres_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/flanksource/sqlglot-go/database/migrate/dialect/postgres"
	"github.com/flanksource/sqlglot-go/migrate"
	"github.com/stretchr/testify/require"
)

const publicSchema = `schema "public" {}`

func sqlFunc(name, body string) string {
	return fmt.Sprintf("\nfunction %q {\n  schema = schema.public\n  lang = SQL\n  %s\n}", name, body)
}

const declarations = publicSchema + `
function "label" {
  schema = schema.public
  lang = SQL
  arg "value" {
    mode = IN
    type = varchar(3)
    default = "a'b"
  }
  return = sql("varchar(3)")
  volatility = IMMUTABLE
  strict = true
  security = INVOKER
  parallel = SAFE
  comment = "owner's label"
  body = " SELECT $1; "
}
function "label" {
  schema = schema.public
  lang = PLpgSQL
  arg { type = integer }
  return_table {
    column "id" { type = integer }
    column "title" { type = text }
  }
  depends_on = [table.items, view.labels]
  config_params {
    work_mem = "8MB"
    search_path = "pg_catalog, pg_temp"
  }
  security = DEFINER
  strict = false
  body = <<SQL
BEGIN
  RETURN QUERY SELECT $1, $$a$func0$b$$;
END;
SQL
}
view "labels" {
  schema = schema.public
  column "title" { type = text }
  security { barrier = true }
  comment = "owner's view"
  body = "SELECT 'hello'::text AS title;"
}
function "numbers" {
  schema = schema.public
  lang = SQL
  arg "n" {
    type = integer
    default = 2
  }
  return_set = integer
  body = "SELECT generate_series(1, n)"
}
function "flags" {
  schema = schema.public
  lang = SQL
  arg "enabled" {
    mode = INOUT
    type = boolean
    default = true
  }
  arg "vals" {
    mode = VARIADIC
    type = sql("integer[]")
    default = sql("ARRAY[1,2]")
  }
  arg "total" {
    mode = OUT
    type = integer
  }
  comment = "flags"
  body = "SELECT enabled, cardinality(vals)"
}`

const (
	appView = `schema "app" {}
view "v" {
  schema = schema.app
  body = "SELECT id FROM app.items"
}`
	rowsView = `
view "result" {
  schema = schema.public
  body = "SELECT r.* FROM public.rows_of_data(42) AS r"
}`
	unnestView = publicSchema + `
table "items" {
  schema = schema.public
  column "tags" { type = sql("text[]") }
}
view "tags" {
  schema = schema.public
  body = "SELECT u.* FROM public.items i, unnest(i.tags) AS u(tag)"
}`
)

var (
	rowsFunction = publicSchema + sqlFunc("rows_of_data", "arg \"a\" { type = integer }\n  return_table {\n    column \"a\" { type = integer }\n  }\n  body = \"SELECT $1\"")
	lateralView  = rowsFunction + `
table "items" {
  schema = schema.public
  column "id" { type = integer }
}
view "expanded" {
  schema = schema.public
  body = "SELECT r.* FROM public.items i CROSS JOIN LATERAL public.rows_of_data(i.id) r"
}`
	extraPublic = publicSchema +
		sqlFunc("code", "arg { type = char }\n  return = integer\n  comment = \"SQL character\"\n  body = \"SELECT 1\"") +
		sqlFunc("code", "arg { type = sql(\"pg_catalog.char\") }\n  return = integer\n  comment = \"catalog character\"\n  body = \"SELECT 2\"") +
		sqlFunc("first_value_of", "arg \"vals\" {\n    mode = VARIADIC\n    type = sql(\"anyarray\")\n  }\n  return = sql(\"anyelement\")\n  body = \"SELECT vals[1]\"") +
		sqlFunc("first_compatible", "arg \"vals\" {\n    mode = VARIADIC\n    type = sql(\"anycompatiblearray\")\n  }\n  return = sql(\"anycompatible\")\n  body = \"SELECT vals[1]\"") +
		sqlFunc("relations", "return_set = sql(\"pg_catalog.pg_class\")\n  body = \"SELECT * FROM pg_catalog.pg_class\"") +
		sqlFunc("template", "return = text\n  body = \"SELECT '$${name} %%{if} \\u00e9'\"") +
		sqlFunc("payload", "return = jsonb\n  config_params { temp_tablespaces = \"pg_default, pg_default\" }\n  body = <<SQL\nSELECT $j$ {\"a\":1} $j$::jsonb\nSQL")
)

func renderAll(t *testing.T, source string) []string {
	t.Helper()
	s, err := postgres.SchemaFromHCL(source)
	require.NoError(t, err)
	var out []string
	for _, d := range s.Definitions {
		stmts, err := postgres.CreateStatements(d)
		require.NoError(t, err)
		out = append(out, stmts...)
	}
	return out
}

func TestCreateStatements(t *testing.T) {
	s, err := postgres.SchemaFromHCL(declarations)
	require.NoError(t, err)
	require.Len(t, s.Definitions, 5)
	require.Equal(t, []migrate.Name{{Schema: "public", Name: "items"}, {Schema: "public", Name: "labels"}}, s.Definitions[1].Dependencies)
	require.Equal(t, []string{
		`CREATE FUNCTION "public"."label"(IN "value" varchar(3) DEFAULT 'a''b')
RETURNS varchar(3)
LANGUAGE SQL
IMMUTABLE
STRICT
SECURITY INVOKER
PARALLEL SAFE
AS $$ SELECT $1; $$`,
		`COMMENT ON FUNCTION "public"."label"(varchar(3)) IS 'owner''s label'`,
		`CREATE FUNCTION "public"."label"(integer)
RETURNS TABLE ("id" integer, "title" text)
LANGUAGE PLpgSQL
CALLED ON NULL INPUT
SECURITY DEFINER
SET search_path TO 'pg_catalog', 'pg_temp'
SET work_mem TO '8MB'
AS $func1$BEGIN
  RETURN QUERY SELECT $1, $$a$func0$b$$;
END;
$func1$`,
		`CREATE VIEW "public"."labels" ("title") WITH (security_barrier=true) AS
SELECT 'hello'::text AS title`,
		`COMMENT ON VIEW "public"."labels" IS 'owner''s view'`,
		`CREATE FUNCTION "public"."numbers"("n" integer DEFAULT 2)
RETURNS SETOF integer
LANGUAGE SQL
AS $$SELECT generate_series(1, n)$$`,
		`CREATE FUNCTION "public"."flags"(INOUT "enabled" boolean DEFAULT TRUE, VARIADIC "vals" integer[] DEFAULT ARRAY[1,2], OUT "total" integer)
LANGUAGE SQL
AS $$SELECT enabled, cardinality(vals)$$`,
		`COMMENT ON FUNCTION "public"."flags"(boolean, integer[]) IS 'flags'`,
	}, renderAll(t, declarations))

	current, err := postgres.SchemaFromHCL(publicSchema)
	require.NoError(t, err)
	_, err = postgres.Dialect.Diff(current, s)
	require.ErrorContains(t, err, `"public"."label"(varchar(3)) needs live PostgreSQL planning`)
}

func TestEdgeCaseStatements(t *testing.T) {
	require.Equal(t, []string{
		"CREATE FUNCTION \"public\".\"code\"(char)\nRETURNS integer\nLANGUAGE SQL\nAS $$SELECT 1$$",
		`COMMENT ON FUNCTION "public"."code"(char) IS 'SQL character'`,
		"CREATE FUNCTION \"public\".\"code\"(pg_catalog.char)\nRETURNS integer\nLANGUAGE SQL\nAS $$SELECT 2$$",
		`COMMENT ON FUNCTION "public"."code"(pg_catalog.char) IS 'catalog character'`,
		"CREATE FUNCTION \"public\".\"first_value_of\"(VARIADIC \"vals\" anyarray)\nRETURNS anyelement\nLANGUAGE SQL\nAS $$SELECT vals[1]$$",
		"CREATE FUNCTION \"public\".\"first_compatible\"(VARIADIC \"vals\" anycompatiblearray)\nRETURNS anycompatible\nLANGUAGE SQL\nAS $$SELECT vals[1]$$",
		"CREATE FUNCTION \"public\".\"relations\"()\nRETURNS SETOF pg_catalog.pg_class\nLANGUAGE SQL\nAS $$SELECT * FROM pg_catalog.pg_class$$",
		"CREATE FUNCTION \"public\".\"template\"()\nRETURNS text\nLANGUAGE SQL\nAS $$SELECT '${name} %{if} é'$$",
		"CREATE FUNCTION \"public\".\"payload\"()\nRETURNS jsonb\nLANGUAGE SQL\nSET temp_tablespaces TO 'fast1', 'fast2'\nAS $$SELECT $j$ {\"a\":1} $j$::jsonb\n$$",
	}, renderAll(t, strings.Replace(extraPublic, "pg_default, pg_default", "fast1, fast2", 1)))

	// Quoted identifier and body ending in '$' force a tagged dollar delimiter.
	require.Equal(t, []string{"CREATE FUNCTION \"public\".\"say\"\"hi\"()\nRETURNS text\nLANGUAGE SQL\nAS $func0$SELECT $msg$hi$msg$$func0$"},
		renderAll(t, publicSchema+sqlFunc(`say"hi`, "return = text\n  body = \"SELECT $msg$hi$msg$\"")))
}

func TestOfflineViews(t *testing.T) {
	for _, projection := range []string{"*", "r.*"} {
		stmts := renderAll(t, rowsFunction+strings.Replace(rowsView, "r.*", projection, 1))
		require.Equal(t, "CREATE VIEW \"public\".\"result\" AS\nSELECT "+projection+" FROM public.rows_of_data(42) AS r", stmts[1])
	}
	_, err := postgres.SchemaFromHCL(rowsFunction + rowsView + "\nview \"bad\" {\n  schema = schema.public\n  body = \"SELECT 1 AS x, 2 AS x\"\n}")
	require.ErrorContains(t, err, "ambiguous output")
	_, err = postgres.SchemaFromHCL(strings.Replace(unnestView, "u.*", "1 * 2 AS x, 3 AS x", 1))
	require.ErrorContains(t, err, "ambiguous output")

	require.Equal(t, "CREATE VIEW \"public\".\"expanded\" AS\nSELECT r.* FROM public.items i CROSS JOIN LATERAL public.rows_of_data(i.id) r", renderAll(t, lateralView)[1])
	for _, extra := range []string{"", strings.TrimPrefix(rowsFunction, publicSchema)} {
		require.Equal(t, "CREATE VIEW \"public\".\"tags\" AS\nSELECT u.* FROM public.items i, unnest(i.tags) AS u(tag)", renderAll(t, unnestView+extra)[0])
	}

	for _, query := range []string{"SELECT id FROM items", "WITH items AS (SELECT id FROM items) SELECT id FROM items"} {
		s, err := postgres.SchemaFromHCL(strings.Replace(appView, "SELECT id FROM app.items", query, 1))
		require.NoError(t, err)
		_, err = postgres.CreateStatements(s.Definitions[0])
		require.ErrorContains(t, err, `"app"."items"`)
	}
	cte := "WITH items AS (SELECT id FROM app.items) SELECT id FROM items"
	require.Equal(t, []string{"CREATE VIEW \"app\".\"v\" AS\n" + cte}, renderAll(t, strings.Replace(appView, "SELECT id FROM app.items", cte, 1)))
}

const customTypes = `schema "app" {}
enum "status" {
  schema = schema.app
  values = ["ready", "done"]
}
function "echo" {
  schema = schema.app
  lang = SQL
  arg { type = enum.status }
  arg { type = sql("app.\"OrderCode\"") }
  return_table {
    column "state" { type = enum.status }
    column "code" { type = sql("app.\"OrderCode\"") }
  }
  body = "SELECT $1, $2"
}`

func TestFunctionTypes(t *testing.T) {
	s, err := postgres.SchemaFromHCL(customTypes)
	require.NoError(t, err)
	stmts, err := postgres.CreateStatements(s.Definitions[1])
	require.NoError(t, err)
	require.Equal(t, []string{`CREATE FUNCTION "app"."echo"("app"."status", app."OrderCode")
RETURNS TABLE ("state" "app"."status", "code" app."OrderCode")
LANGUAGE SQL
AS $$SELECT $1, $2$$`}, stmts)
	require.Equal(t, []string{`CREATE FUNCTION "public"."embedding"(vector)
RETURNS public.vector(3)
LANGUAGE SQL
AS $$SELECT $1$$`}, renderAll(t, publicSchema+sqlFunc("embedding", `arg { type = vector }
  return = sql("public.vector(3)")
  body = "SELECT $1"`)))
}

func TestFunctionListSettings(t *testing.T) {
	stmts := renderAll(t, publicSchema+sqlFunc("settings", `return = integer
  config_params {
    Search_Path = "pg_catalog, public"
    Temp_Tablespaces = "fast1, fast2"
  }
  body = "SELECT 1"`))
	require.Contains(t, stmts[0], "SET Search_Path TO 'pg_catalog', 'public'")
	require.Contains(t, stmts[0], "SET Temp_Tablespaces TO 'fast1', 'fast2'")
}

func TestFunctionSQLDefault(t *testing.T) {
	stmts := renderAll(t, publicSchema+sqlFunc("network", `arg {
    type = cidr
    default = sql("cidr '10.0.0.0/8'")
  }
  return = cidr
  body = "SELECT $1"`))
	require.Contains(t, stmts[0], "(cidr DEFAULT cidr '10.0.0.0/8')")
}

func TestFunctionSource(t *testing.T) {
	for _, literal := range []string{"e\u0301", `e\u0301`, `e\U00000301`} {
		for _, source := range []string{
			strings.Replace(rowsFunction, "SELECT $1", "SELECT '"+literal+"'", 1),
			strings.Replace(appView, "SELECT id FROM app.items", "SELECT '"+literal+"' AS id", 1),
			strings.Replace(declarations, "a'b", literal, 1),
			strings.Replace(declarations, `"a'b"`, `sql("'`+literal+`'")`, 1),
		} {
			_, err := postgres.SchemaFromHCL(source)
			require.ErrorContains(t, err, "NFC", source)
		}
	}

	s, err := postgres.SchemaFromHCL(strings.Replace(extraPublic, `$j$ {"a":1} $j$::jsonb`, `'e\u0301 $${name} %%{'`, 1))
	require.NoError(t, err)
	require.Equal(t, "SELECT 'e\\u0301 ${name} %{'\n", s.Definitions[len(s.Definitions)-1].SQL)
	_, err = postgres.SchemaFromHCL(strings.Replace(extraPublic, `$j$ {"a":1} $j$`, "'e\u0301'", 1))
	require.ErrorContains(t, err, "NFC")
}

func TestPostgresBodyRejectsAs(t *testing.T) {
	for _, source := range []string{appView, rowsFunction} {
		_, err := postgres.SchemaFromHCL(strings.Replace(source, "body =", "as =", 1))
		require.ErrorContains(t, err, `use "body" instead of "as"`)
	}
}

func TestInvalidFunction(t *testing.T) {
	block := sqlFunc("f", "body = \"SELECT 1\"\n  arg \"n\" { type = integer }\n  return = integer")
	for _, tc := range []struct{ from, to, want string }{
		{"schema.public", "schema.missing", "undeclared schema"},
		{"lang = SQL", "lang = C", "lang must"},
		{"SELECT 1", "  ", "function body"},
		{"SELECT 1", "SELECT ${var.x}", "variables are not supported in function bodies; use $${ to write a literal ${"},
		{"return = integer", "return = enum.status", "undeclared enum"},
		{"return = integer", "return = text\n return_set = integer", "mutually exclusive"},
		{"return = integer", "return_table {}", "requires columns"},
		{"return = integer", "return = text\n leakproof = true", "Unsupported argument"},
		{"return = integer", "return = text\n parallel = ALWAYS", "parallel must"},
		{"return = integer", "return = text\n strict = null", "strict must"},
		{"return = integer", "return = text\n depends_on = [trigger.other]", "depends_on"},
		{"return = integer", "return = 42", "expected a PostgreSQL type"},
		{"type = integer", "type = []", "expected a PostgreSQL type"},
		{"return = integer", "return = text\n config_params { temp_tablespaces = \"fast1,,fast2\" }", "temp_tablespaces"},
		{"return = integer", "return = text\n config_params { search_path = \"public,,a\" }", "search_path"},
		{"type = integer }", "\ntype = integer\n default = []\n}", "default"},
	} {
		t.Run(tc.want, func(t *testing.T) {
			_, err := postgres.SchemaFromHCL(publicSchema + strings.Replace(block, tc.from, tc.to, 1))
			require.ErrorContains(t, err, tc.want)
		})
	}
}
