package postgres_test

import (
	"strings"
	"testing"

	"github.com/flanksource/sqlglot-go/database/migrate/dialect/postgres"
	"github.com/flanksource/sqlglot-go/migrate"
	"github.com/stretchr/testify/require"
)

const declarations = `schema "public" {}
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
  as = " SELECT $1; "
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
  as = <<SQL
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
  as = "SELECT 'hello'::text AS title;"
}
function "numbers" {
  schema = schema.public
  lang = SQL
  arg "n" {
    type = integer
    default = 2
  }
  return_set = integer
  as = "SELECT generate_series(1, n)"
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
  as = "SELECT enabled, cardinality(vals)"
}`

func TestCreateStatements(t *testing.T) {
	s, err := postgres.SchemaFromHCL(declarations)
	require.NoError(t, err)
	require.Len(t, s.Definitions, 5)
	require.Equal(t, []migrate.Name{{Schema: "public", Name: "items"}, {Schema: "public", Name: "labels"}}, s.Definitions[1].Dependencies)
	var got []string
	for _, d := range s.Definitions {
		stmts, err := postgres.CreateStatements(d)
		require.NoError(t, err)
		got = append(got, stmts...)
	}
	require.Equal(t, []string{
		`CREATE FUNCTION "public"."label"(IN "value" varchar(3) DEFAULT 'a''b')
RETURNS varchar(3)
LANGUAGE SQL
IMMUTABLE
STRICT
SECURITY INVOKER
PARALLEL SAFE
AS $$ SELECT $1; $$`,
		`COMMENT ON FUNCTION "public"."label"(varchar) IS 'owner''s label'`,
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
	}, got)
	current, err := postgres.SchemaFromHCL(`schema "public" {}`)
	require.NoError(t, err)
	_, err = postgres.Dialect.Diff(current, s)
	require.ErrorContains(t, err, "DDL generation only")
}

const charOverloads = `schema "public" {}
function "code" {
  schema = schema.public
  lang = SQL
  arg { type = char }
  return = integer
  as = "SELECT 1"
  comment = "SQL character"
}
function "code" {
  schema = schema.public
  lang = SQL
  arg { type = sql("pg_catalog.char") }
  return = integer
  as = "SELECT 2"
  comment = "catalog character"
}`

const rowsFunction = `schema "public" {}
function "rows_of_data" {
  schema = schema.public
  lang = SQL
  arg "a" { type = integer }
  return_table {
    column "a" { type = integer }
  }
  as = "SELECT $1"
}`

const rowsView = `
view "result" {
  schema = schema.public
  as = "SELECT r.* FROM public.rows_of_data(42) AS r"
}`

func TestQualifiedOverloadComments(t *testing.T) {
	s, err := postgres.SchemaFromHCL(charOverloads)
	require.NoError(t, err)
	require.Len(t, s.Definitions, 2)
	stmts, err := postgres.CreateStatements(s.Definitions[1])
	require.NoError(t, err)
	require.Equal(t, `COMMENT ON FUNCTION "public"."code"(pg_catalog.char) IS 'catalog character'`, stmts[1])
}

func TestViewOfTableFunction(t *testing.T) {
	for _, projection := range []string{"*", "r.*"} {
		s, err := postgres.SchemaFromHCL(rowsFunction + strings.Replace(rowsView, "r.*", projection, 1))
		require.NoError(t, err)
		stmts, err := postgres.CreateStatements(s.Definitions[1])
		require.NoError(t, err)
		require.Equal(t, []string{`CREATE VIEW "public"."result" AS
SELECT ` + projection + ` FROM public.rows_of_data(42) AS r`}, stmts)
	}
	_, err := postgres.SchemaFromHCL(rowsFunction + rowsView + `
view "bad" {
  schema = schema.public
  as = "SELECT 1 AS x, 2 AS x"
}`)
	require.ErrorContains(t, err, "ambiguous output")
}

func TestFunctionOutputNames(t *testing.T) {
	for _, source := range []string{rowsFunction, strings.Replace(rowsFunction, `return_table {
    column "a" { type = integer }`, `arg "a" {
    mode = OUT
    type = integer`, 1)} {
		_, err := postgres.SchemaFromHCL(source)
		require.NoError(t, err)
		_, err = postgres.SchemaFromHCL(strings.Replace(source, "lang = SQL", "lang = PLpgSQL", 1))
		require.ErrorContains(t, err, "duplicate")
	}
	_, err := postgres.SchemaFromHCL(strings.Replace(rowsFunction, `column "a"`, "column \"b\" { type = text }\n    column \"b\"", 1))
	require.ErrorContains(t, err, "duplicate output")
}

func TestFunctionBodyEndingInDollar(t *testing.T) {
	s, err := postgres.SchemaFromHCL(`schema "public" {}
function "say\"hi" {
  schema = schema.public
  lang = SQL
  return = text
  as = "SELECT $msg$hi$msg$"
}`)
	require.NoError(t, err)
	stmts, err := postgres.CreateStatements(s.Definitions[0])
	require.NoError(t, err)
	require.Equal(t, []string{`CREATE FUNCTION "public"."say""hi"()
RETURNS text
LANGUAGE SQL
AS $func0$SELECT $msg$hi$msg$$func0$`}, stmts)
}

const lateralView = rowsFunction + `
table "items" {
  schema = schema.public
  column "id" { type = integer }
}
view "expanded" {
  schema = schema.public
  as = "SELECT r.* FROM public.items i CROSS JOIN LATERAL public.rows_of_data(i.id) r"
}`

const polymorphic = `schema "public" {}
function "first_value_of" {
  schema = schema.public
  lang = SQL
  arg "vals" {
    mode = VARIADIC
    type = sql("anyarray")
  }
  return = sql("anyelement")
  as = "SELECT vals[1]"
}`

const jsonBody = `schema "public" {}
function "payload" {
  schema = schema.public
  lang = SQL
  return = jsonb
  config_params { temp_tablespaces = "pg_default, pg_default" }
  as = <<SQL
SELECT $j$ {"a":1} $j$::jsonb
SQL
}`

func TestLateralView(t *testing.T) {
	s, err := postgres.SchemaFromHCL(lateralView)
	require.NoError(t, err)
	stmts, err := postgres.CreateStatements(s.Definitions[1])
	require.NoError(t, err)
	require.Equal(t, []string{`CREATE VIEW "public"."expanded" AS
SELECT r.* FROM public.items i CROSS JOIN LATERAL public.rows_of_data(i.id) r`}, stmts)
}

var compatible = strings.NewReplacer("first_value_of", "first_compatible", "anyarray", "anycompatiblearray", "anyelement", "anycompatible").Replace(polymorphic)

func TestPolymorphicVariadic(t *testing.T) {
	for _, tc := range []struct{ source, name, arg, result string }{
		{polymorphic, "first_value_of", "anyarray", "anyelement"},
		{compatible, "first_compatible", "anycompatiblearray", "anycompatible"},
	} {
		s, err := postgres.SchemaFromHCL(tc.source)
		require.NoError(t, err)
		stmts, err := postgres.CreateStatements(s.Definitions[0])
		require.NoError(t, err)
		require.Equal(t, []string{`CREATE FUNCTION "public"."` + tc.name + `"(VARIADIC "vals" ` + tc.arg + ")\nRETURNS " + tc.result + "\nLANGUAGE SQL\nAS $$SELECT vals[1]$$"}, stmts)
	}
}

func TestFunctionSettingsAndBody(t *testing.T) {
	s, err := postgres.SchemaFromHCL(strings.Replace(jsonBody, "pg_default, pg_default", "fast1, fast2", 1))
	require.NoError(t, err)
	stmts, err := postgres.CreateStatements(s.Definitions[0])
	require.NoError(t, err)
	require.Equal(t, []string{`CREATE FUNCTION "public"."payload"()
RETURNS jsonb
LANGUAGE SQL
SET temp_tablespaces TO 'fast1', 'fast2'
AS $$SELECT $j$ {"a":1} $j$::jsonb
$$`}, stmts)
}

const unnestView = `schema "public" {}
table "items" {
  schema = schema.public
  column "tags" { type = sql("text[]") }
}
view "tags" {
  schema = schema.public
  as = "SELECT u.* FROM public.items i, unnest(i.tags) AS u(tag)"
}`

func TestUnnestView(t *testing.T) {
	for _, extra := range []string{"", strings.TrimPrefix(rowsFunction, `schema "public" {}`)} {
		s, err := postgres.SchemaFromHCL(unnestView + extra)
		require.NoError(t, err)
		stmts, err := postgres.CreateStatements(s.Definitions[0])
		require.NoError(t, err)
		require.Equal(t, []string{`CREATE VIEW "public"."tags" AS
SELECT u.* FROM public.items i, unnest(i.tags) AS u(tag)`}, stmts)
	}
}

const appView = `schema "app" {}
view "v" {
  schema = schema.app
  as = "SELECT id FROM app.items"
}`

func TestOfflineViewRequiresQualifiedRelations(t *testing.T) {
	for _, query := range []string{"SELECT id FROM items", "WITH items AS (SELECT id FROM items) SELECT id FROM items"} {
		s, err := postgres.SchemaFromHCL(strings.Replace(appView, "SELECT id FROM app.items", query, 1))
		require.NoError(t, err)
		_, err = postgres.CreateStatements(s.Definitions[0])
		require.ErrorContains(t, err, `"app"."items"`)
	}
	query := "WITH items AS (SELECT id FROM app.items) SELECT id FROM items"
	s, err := postgres.SchemaFromHCL(strings.Replace(appView, "SELECT id FROM app.items", query, 1))
	require.NoError(t, err)
	stmts, err := postgres.CreateStatements(s.Definitions[0])
	require.NoError(t, err)
	require.Equal(t, []string{"CREATE VIEW \"app\".\"v\" AS\n" + query}, stmts)
}

const catalogFunction = `schema "public" {}
function "relations" {
  schema = schema.public
  lang = SQL
  return_set = sql("pg_catalog.pg_class")
  as = "SELECT * FROM pg_catalog.pg_class"
}`

const escapedFunction = `schema "public" {}
function "template" {
  schema = schema.public
  lang = SQL
  return = text
  as = "SELECT '$${name} %%{if} \u00e9'"
}`

func TestCatalogRowAndTemplateSQL(t *testing.T) {
	for _, tc := range []struct{ source, want string }{
		{catalogFunction, `CREATE FUNCTION "public"."relations"()
RETURNS SETOF pg_catalog.pg_class
LANGUAGE SQL
AS $$SELECT * FROM pg_catalog.pg_class$$`},
		{escapedFunction, `CREATE FUNCTION "public"."template"()
RETURNS text
LANGUAGE SQL
AS $$SELECT '${name} %{if} é'$$`},
	} {
		s, err := postgres.SchemaFromHCL(tc.source)
		require.NoError(t, err)
		stmts, err := postgres.CreateStatements(s.Definitions[0])
		require.NoError(t, err)
		require.Equal(t, []string{tc.want}, stmts)
	}
}

func TestSQLUnicodeSource(t *testing.T) {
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
}

func TestFunctionBodySource(t *testing.T) {
	s, err := postgres.SchemaFromHCL(strings.Replace(jsonBody, `$j$ {"a":1} $j$::jsonb`, `'e\u0301 $${name} %%{'`, 1))
	require.NoError(t, err)
	require.Equal(t, "SELECT 'e\\u0301 ${name} %{'\n", s.Definitions[0].SQL)

	for _, tc := range []struct{ body, want string }{
		{`$${"a":1}$$`, "$${"}, {"'e\u0301'", "NFC"},
	} {
		_, err := postgres.SchemaFromHCL(strings.Replace(jsonBody, `$j$ {"a":1} $j$`, tc.body, 1))
		require.ErrorContains(t, err, tc.want)
	}
}

func TestInvalidFunction(t *testing.T) {
	const block = `
function "f" {
  schema = schema.public
  lang = SQL
  as = "SELECT 1"
  arg "n" { type = integer }
  return = integer
}`
	for _, tc := range []struct{ from, to, want string }{
		{"schema.public", "schema.missing", "undeclared schema"},
		{"lang = SQL", "lang = C", "lang must"},
		{"SELECT 1", "  ", "function body"},
		{"return = integer", "", "expected return"},
		{"return = integer", "return = text\n return_set = integer", "mutually exclusive"},
		{"return = integer", "return_table {}", "requires columns"},
		{"return = integer", "return = text\n leakproof = true", "Unsupported argument"},
		{"return = integer", "return = text\n parallel = ALWAYS", "parallel must"},
		{"return = integer", "return = text\n strict = null", "strict must"},
		{"return = integer", "return = text\n depends_on = [function.other]", "depends_on"},
		{"return = integer", `return = sql("text; SELECT 1")`, "PostgreSQL type"},
		{"return = integer", `return = sql("pg_catalog.integer")`, "pg_catalog"},
		{"return = integer", `return = sql("pg_catalog.boolean")`, "pg_catalog"},
		{"return = integer", `return = sql("pg_catalog.double precision")`, "pg_catalog"},
		{"return = integer", `return = sql("status")`, "schema-qualified"},
		{"return = integer", `return = sql("_int4")`, "array"},
		{"return = integer", `return = sql("pg_catalog._int4")`, "array"},
		{"return = integer", "return = text\n config_params { temp_tablespaces = \"fast1,,fast2\" }", "temp_tablespaces"},
		{"return = integer", `return = sql("void[]")`, "array"},
		{"return = integer", `return = sql("anyelement[]")`, "array"},
		{"type = integer }", `type = sql("pg_catalog.void[][]") }`, "array"},
		{"return = integer", "return = varchar(0)", "invalid type modifiers"},
		{"return = integer", "return = numeric(1001,2)", "invalid type modifiers"},
		{"return = integer", "return = numeric(12,1001)", "invalid type modifiers"},
		{"return = integer", "return = text\n config_params { search_path = \"public,,a\" }", "search_path"},
		{"type = integer }", "\ntype = integer\n mode = VARIADIC\n}", "array type"},
		{"type = integer }", "\ntype = integer\n mode = OUT\n default = 1\n}", "OUT argument"},
		{"type = integer }", "\ntype = integer\n default = 1\n}\narg { type = text }", "need defaults"},
		{"type = integer }", "\ntype = integer\n default = []\n}", "default"},
		{"type = integer }", "\ntype = integer\n default = sql(\"1, 2\")\n}", "one SQL default"},
		{"type = integer }", "\ntype = integer\n default = sql(\"1 AS x\")\n}", "one SQL default"},
		{"type = integer }", "\ntype = integer\n default = sql(\"(1 AS x)\")\n}", "one SQL default"},
		{"type = integer }", "\ntype = integer\n default = sql(\"1; SELECT 2\")\n}", "one SQL default"},
		{"type = integer }", "type = integer }\narg \"n\" { type = text }", "duplicate argument"},
	} {
		t.Run(tc.want, func(t *testing.T) {
			_, err := postgres.SchemaFromHCL(`schema "public" {}` + strings.Replace(block, tc.from, tc.to, 1))
			require.ErrorContains(t, err, tc.want)
		})
	}
	for _, pair := range [][2]string{
		{"integer", "int4"}, {"integer", `sql("pg_catalog.int4")`}, {"varchar(3)", "varchar(10)"},
		{`sql("int[]")`, `sql("integer[][]")`}, {"numeric", `sql("dec")`}, {"char", `sql("nchar")`},
	} {
		_, err := postgres.SchemaFromHCL(`schema "public" {}` + strings.Replace(block, "integer", pair[0], 1) + strings.Replace(block, "integer", pair[1], 1))
		require.ErrorContains(t, err, "duplicate function")
	}
}
