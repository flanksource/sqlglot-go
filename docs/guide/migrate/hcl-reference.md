---
title: Supported HCL reference
description: Supported Atlas HCL blocks, types, and restrictions for PostgreSQL, SQLite, and SQL Server.
---

# Supported HCL reference

sqlglot uses Atlas HCL for desired schemas. The bundle format depends on the target. PostgreSQL and SQLite share a portable PostgreSQL-shaped subset. SQL Server uses its own table and column declarations.

| Target | `--bundle DIR` | `--desired FILE` |
| --- | --- | --- |
| PostgreSQL | Declare `schema "public" {}`. Use `--schema` to remap the declaration onto an existing schema. | Use PostgreSQL Atlas HCL declaring the target schema, or a matching inspected snapshot. |
| SQLite | Declare PostgreSQL-shaped `schema "public" {}`. sqlglot projects supported tables and types onto `main`. | Use native SQLite Atlas HCL declaring `main`, or a matching inspected snapshot. |
| SQL Server | Declare `schema "dbo" {}` with SQL Server HCL types. | Use an inspected SQL Server JSON snapshot. To supply HCL, use a bundle. |

A bundle loads `.hcl` files recursively and evaluates them together. Cross-file references such as `table.accounts.column.id` are allowed. Bundles preserve omitted tables by default. With `--allow-drops`, PostgreSQL drops all omitted tables and enums, and SQLite drops all omitted user tables. SQL Server bundles reject that switch. A `--desired` file represents the complete desired scope, so omissions can produce drops. Always review the resulting plan.

## Variables and expressions

Declare a variable once in a bundle and reference it with `var.NAME`. The CLI accepts repeatable `--var 'NAME=HCL_LITERAL'` values. Use HCL syntax for each literal, including inner quotes for strings, for example `--var 'label="Inventory"'`. Defaults can be declared in HCL.

```hcl
variable "label" {
  type    = string
  default = "Pending"
}

schema "public" {}

table "items" {
  schema = schema.public

  column "id" {
    type = integer
    null = false
  }

  column "label" {
    type    = text
    null    = false
    default = var.label
  }

  primary_key {
    columns = [column.id]
  }
}
```

`sql("…")` supplies a raw SQL expression where the dialect permits it. Default expressions, check expressions, and index predicates must work on the target engine. For cross-database bundles, choose expressions with the same meaning on both targets. sqlglot preserves their SQL text.

## PostgreSQL

Use the PostgreSQL Atlas table syntax for columns, defaults, keys, indexes, and checks. PostgreSQL-specific attributes are available when they round-trip through the supported catalog snapshot and schema differ. Materialized views, foreign tables, partitions, row-level security, standalone sequences, routines, user triggers, domains, table inheritance, and exclusion, deferrable, or unvalidated constraints fall outside the reviewed snapshot. Use `schema inspect --snapshot` to check whether the catalog fits that contract.

An unmanaged trigger or an exclusion, deferrable, or unvalidated constraint does not stop a plan for its table unless a change would break it: a retype or drop of a column that a trigger's `UPDATE OF` list or `WHEN` clause reads, or a change to the constraint itself. The error names the trigger with its definition, or names the constraint.

| Table block | PostgreSQL syntax |
| --- | --- |
| `column "NAME"` | `type`, `null`, and `default`. PostgreSQL also has `identity` and stored generated `as` blocks. |
| `primary_key` | Primary key columns, usually `columns = [column.id]`. |
| `unique "NAME"` | Unique constraint over column references. |
| `index "NAME"` | `columns` or `on` parts, optional `unique`, `where`, `include`, and `type`, such as `BTREE` or `GIN`. |
| `foreign_key "NAME"` | `columns`, `ref_columns`, `on_update`, and `on_delete`. |
| `check "NAME"` | SQL predicate in `expr`. |

Common column types include `uuid`, `boolean`, `bytea`, `text`, `varchar(n)`, `integer`, `bigint`, `numeric(p,s)`, `double_precision`, `jsonb`, `date`, and `timestamptz(p)`. The Atlas references define the complete PostgreSQL syntax. Check availability against sqlglot's bundled Atlas version and reviewed table scope before using newer features. [Atlas PostgreSQL HCL reference](https://atlasgo.io/hcl/postgres) · [Atlas type syntax](https://atlasgo.io/atlas-schema/hcl-types) · [Bundled PostgreSQL type registry](https://github.com/ariga/atlas/blob/v0.38.0/sql/postgres/sqlspec_oss.go#L976)

### PostgreSQL definitions

**Even the first apply can drop existing definitions.** Pass `--definitions DIR` to load SQL declarations from a bundle directory, or declare at least one HCL `function` or `view`. Either makes the bundle the complete list of ordinary functions, views and triggers in the managed schema. Declare triggers in SQL. Declaring just one view plans drops for all other ordinary views, functions and triggers, even without `--allow-drops`.

The planner checks the live schema, including objects created by hand or by run-once scripts. Combine declarations from all apps sharing that schema in one bundle. If you remove the last such HCL block and omit `--definitions`, the bundle leaves all three kinds alone.

Drops never use `CASCADE` or target another schema. The planner skips extension members, `schema_migration_*` objects, unsupported kinds, excluded objects and triggers on excluded or `partial = true` tables.

- If the specified `--definitions` directory is missing or empty and the plan would drop definitions, migration stops before any writes unless you pass `--allow-empty-definitions`.
- If `--allow-drops` would drop tables or enums and the bundle has no `.hcl` file, migration stops even with `--allow-empty-definitions`. To remove them all intentionally, keep a file containing only `schema "public" {}` and use `--allow-drops`.

### PostgreSQL views

```hcl
view "item_labels" {
  schema = schema.public
  body   = "SELECT id, label FROM public.items"
  security { invoker = true }
}
```

Use one read-only `SELECT` in `body`. Give computed columns aliases. Optional `column` blocks set output names in order and check their types. You can also set `comment`, `check_option` (`LOCAL` or `CASCADED`), `security.barrier` and `security.invoker`. The planner reads dependencies from the query. Use `depends_on = [view.other]` for additional ordering requirements.

For offline generation with `postgres.CreateStatements`, qualify table and view names, for example `FROM public.items`. Otherwise the database session's `search_path` could select the wrong table. CTE names can remain unqualified. Offline generation leaves output names and types for PostgreSQL to validate during live planning.

Use a **bundle without `--allow-drops`** when another project manages tables in the same schema. External tables, views and functions must already exist on the target. Planning uses read-only catalog queries on the target and copies the structure of external dependencies into a separate shadow database running the target's PostgreSQL major version. It does not copy rows or run the view queries.

A matching view needs no migration. PostgreSQL can replace a view in place if its existing columns keep their names, order, types and collations. Otherwise the planner discovers live readers across schemas and rebuilds them in dependency order, without `CASCADE`. A declared view uses its HCL query even when a column change forces the rebuild. Other readers keep their live definitions. If a reader's query no longer compiles, planning stops and names it. PostgreSQL cannot track references hidden in dynamic SQL or string function bodies.

### PostgreSQL functions

On **PostgreSQL 16, 17 and 18**, declare functions alongside tables and views in any order. Plan and preview use catalog queries to match each overload. Apply creates missing functions and uses `CREATE OR REPLACE FUNCTION` for compatible edits. Changing a function's input types drops the old overload unless you still declare it. Extension-owned functions are outside the migration's control.

```hcl
schema "public" {}

function "find_items" {
  schema = schema.public
  lang   = SQL
  arg "prefix" {
    type    = text
    default = ""
  }
  return_table {
    column "id"    { type = integer }
    column "label" { type = text }
  }
  volatility = STABLE
  strict     = true
  security   = INVOKER
  parallel   = SAFE
  config_params {
    search_path = "pg_catalog, pg_temp"
    work_mem    = "8MB"
  }
  comment    = "Items matching a label prefix"
  body = <<-SQL
    SELECT i.id, i.label FROM public.items AS i WHERE i.label LIKE prefix || $$%$$;
  SQL
}
```

Use `lang = SQL` or `lang = PLpgSQL`. Write the SQL in `body` without outer SQL quotes. The generator preserves the decoded string, including whitespace, and chooses a dollar delimiter that does not conflict with the body. PostgreSQL checks the body when you install or call the function.

The planner compares the body byte for byte, including whitespace. It checks the arguments, result, language, options, settings and any declared comment. Renaming an input or changing the result can require dropping and re-creating the function. The planner preserves ownership and execution grants, orders dependent view rebuilds, and refuses changes it cannot restore safely. It never uses `DROP ... CASCADE`.

SQL bodies and view queries supply ordering dependencies automatically. A signature can use an enum or a table's row type created in the same migration. Use `depends_on = [table.items, view.item_labels, function.format_label]` on a function or view for additional ordering, especially for PL/pgSQL bodies, which the planner does not parse. Cycles stop planning.

Plan and preview create functions under their real names in the shadow database. PostgreSQL resolves view calls there, including calls that rely on a newly added default or a changed return type. Adding or editing a default keeps the overload in place. Removing a default requires a drop and rebuild with the same ownership, grant and dependency checks as a return type change.

The planner detects the target's major version. The default embedded server downloads that version once and caches only the binaries. For offline use, running as root or extensions missing from the embedded distribution, supply `--shadow-database-url` or set `SQLGLOT_SHADOW_DATABASE_URL` for both plan and apply. Use a dedicated empty database with permission to create schemas and install the required extensions, or preinstall them in the same schemas as the target. The target and shadow must be distinct databases with the same major version. A different connection string for the same database is not sufficient.

The planner compares PostgreSQL's stored definitions for functions, views, checks, defaults and index expressions. It does not call functions to test their defaults or compare the values of expressions. The shadow transaction rolls back even on errors or cancellation. The embedded server shuts down and its data directory is removed when the operation ends.

Use NFC Unicode in function bodies, view queries and argument defaults, including quoted Unicode escapes. Write `$${name}` for literal `${name}` and `%%{` for literal `%{`. HCL also treats the start of `$${...}$$` as an escape. To avoid that ambiguity in a function body, separate the dollar quote from the opening brace, for example `SELECT $j$ {"a":1} $j$::jsonb` in a heredoc.

PostgreSQL checks type names, modifiers and signature rules when you run `CREATE FUNCTION`. Offline generation does not require the types or extensions to be installed.

- List `arg` blocks in order. Names are optional. `mode` accepts `IN` (default), `OUT`, `INOUT` or `VARIADIC`. Defaults accept strings, numbers, booleans and SQL expressions such as `default = sql("now()")`. After the first default, every following input argument needs a default.
- Choose one of `return = integer`, `return_set = integer` for `SETOF`, or `return_table` with named columns. `OUT` and `INOUT` arguments can supply the result instead.
- Use types such as `text`, `varchar(3)` and `numeric(12,2)`. If the HCL declares an enum named `status` in the function's schema, `enum.status` generates its schema-qualified name.
- `sql("public.vector(3)")` and `sql("app.\"OrderCode\"")` preserve the type spelling and case. Unqualified custom types are allowed. Prefer schema-qualified names so resolution does not depend on `search_path`.
- PostgreSQL identifies overloads by schema, name and ordered input types, including `INOUT` and `VARIADIC`. Argument names, `OUT` arguments, return types and length or precision modifiers do not distinguish overloads.
- Optional settings are `volatility` (`VOLATILE`, `STABLE`, `IMMUTABLE`), `strict` (boolean), `security` (`INVOKER`, `DEFINER`) and `parallel` (`UNSAFE`, `RESTRICTED`, `SAFE`). `config_params` maps setting names to strings. Use comma-separated names without SQL quotes for `search_path` and `temp_tablespaces`.
- `comment` generates a separate `COMMENT ON FUNCTION` for the overload. Omit it to preserve an existing comment or set it to `""` to clear it.

## Portable bundles for SQLite

Use one `schema "public" {}` and at least one table. SQLite accepts the following PostgreSQL-shaped declarations in a bundle.

| Block | Supported form |
| --- | --- |
| `variable` | Values and defaults evaluated before projection. |
| `table "NAME"` | Declare `schema = schema.public`. Supported table attributes are named checks. |
| `column "NAME"` | `type`, `null`, and a literal or `sql(...)` default. |
| `primary_key` | Column references. |
| `unique "NAME"` | Column references. Becomes a named unique index in SQLite. |
| `index "NAME"` | Column references, optional `unique` and `where`, and default or explicit B-tree method. |
| `foreign_key "NAME"` | `columns`, `ref_columns`, `on_update`, and `on_delete`. Actions include `NO_ACTION`, `RESTRICT`, `CASCADE`, `SET_NULL`, and `SET_DEFAULT`. |
| `check "NAME"` | `expr`, preserved as SQL. |

| PostgreSQL HCL family | SQLite projection |
| --- | --- |
| `uuid` | `text` without UUID-format enforcement |
| `text`, `char`, `character`, `varchar`, `character_varying`, `bpchar`, `name` | `text`, without length enforcement |
| `json`, `jsonb` | `text` with a `json_valid` check named `<table>_<column>_json` |
| `date`, `time`, `timetz`, `timestamp`, `timestamptz` | `datetime`, without precision or timezone enforcement |
| `int2`, `int4`, `int8`, `int`, `integer`, `smallint`, `bigint`, `xid`, `xid8` | `integer` |
| `bool`, `boolean` | `bool` with SQLite numeric affinity |
| `bytea` | `blob` |
| `numeric`, `decimal` | `numeric`, without precision or scale enforcement |
| `real`, `float`, `float4`, `float8`, `double_precision` | `real` |

SQL spellings containing spaces can use `sql()`, for example `sql("timestamp with time zone")` or `sql("character varying(100)")`. SQLite rejects other type families, including arrays, enums, domains, ranges, serial types, and user-defined types. It also rejects generated and identity columns, expression indexes, per-index-column attributes, foreign-key attributes beyond the portable fields, triggers, schema objects such as views, `role` and `permission` blocks, and bundled `.sql` scripts. A check with a generated JSON-check name must use the matching JSON validation expression.

The projection rules above apply to `--bundle`. With `--desired`, use the native SQLite table syntax for `schema "main" {}` and ensure the plan can round-trip the target catalog. [Atlas SQLite HCL reference](https://atlasgo.io/hcl/sqlite)

## SQL Server bundles

Declare one `schema "dbo" {}`. SQL Server schema bundles manage declared tables and routines in `dbo`. Omitted tables, columns, routines, and extra indexes are preserved. Review any planned constraint changes.

| Block | Supported form |
| --- | --- |
| `table "NAME"` | `schema = schema.dbo`, with columns, keys, indexes, foreign keys, and checks. |
| `column "NAME"` | `type`, `null`, `default`, and optional `identity { seed, increment }`. Both identity attributes are integers. Defaults can use a literal or `sql("getdate()")`. |
| `primary_key` | Column references, optional name, and `clustered`. The key is clustered by default. |
| `index "NAME"` | `columns` or column `on` parts with optional `desc`, plus `unique`, `clustered`, `include = [column.x]`, and `where`. Indexes default to nonclustered. |
| `foreign_key "NAME"` | `columns`, `ref_columns`, `on_delete`, and `on_update`. Use SQL Server's supported actions `NO_ACTION`, `CASCADE`, `SET_NULL`, and `SET_DEFAULT`. |
| `check "NAME"` | `expr`. |

| Family | Types |
| --- | --- |
| Integers and bit | `bit`, `tinyint`, `smallint`, `int`, `bigint` |
| Exact numeric | `decimal(p,s)`, `numeric(p,s)`, `money`, `smallmoney` |
| Approximate numeric | `real`, `float(n)` |
| Character | `char(n)`, `varchar(n)`, `nchar(n)`, `nvarchar(n)`, `text`, `ntext` |
| Binary | `binary(n)`, `varbinary(n)`, `image`, `rowversion` |
| Temporal | `date`, `time(p)`, `datetime`, `datetime2(p)`, `smalldatetime`, `datetimeoffset(p)` |
| Other | `uniqueidentifier`, `xml`, `sql_variant` |

Use `sql("nvarchar(max)")`, `sql("varchar(max)")`, or `sql("varbinary(max)")` for `(max)`. `sql("timestamp")` is an alias for `rowversion`. `float` precision up to 24 bits uses `real` storage.

SQL Server rejects computed columns, user-defined and alias types such as `sysname`, and unsupported table or column attributes. It also rejects declared tables with unsupported partitioning or triggers and changes to an existing column's identity. HCL blocks for views, triggers, sequences, functions, and procedures are not supported. Use `--routines DIR` for one `CREATE [OR ALTER] PROCEDURE` or `FUNCTION` batch per `.sql` file named after the routine. Use [SQL deployment scripts](./sql-headers) for ordered executable statements, such as creating a view.

## Roles and permissions

PostgreSQL and SQL Server bundles can declare roles and the privileges granted to them. SQLite rejects both blocks. `migrate plan` reads the live roles and grants and lists the security statements as the plan's last steps, in the `security` unit. Applying the plan runs them after the schema step and post scripts, in one transaction. A plan file whose security statements were edited fails its hash check. A plan file made before someone else changed the same roles or grants is refused: plan it again. Applying a plan twice changes nothing the second time.

```hcl
schema "public" {}

table "orders" {
  schema = schema.public
  column "id" { type = integer }
}

role "inventory_base" { external = true }

role "inventory_reader" {
  comment   = "Reads every inventory table"
  member_of = [role.inventory_base]
}

role "inventory_writer" { partial = true }

permission {
  for        = table["*"]
  to         = role.inventory_reader
  privileges = [SELECT]
  default    = true
}

permission {
  for        = database
  to         = role.inventory_reader
  privileges = [CONNECT]
}

permission {
  for        = table.orders
  to         = role.inventory_writer
  privileges = [INSERT, UPDATE]
  partial    = true
}
```

### Logins, users and databases on SQL Server

A SQL Server bundle can also declare server logins, the users they map to, and server permissions. Such a bundle needs no `schema` block and no tables.

```hcl
variable "reporter_hash" { type = string }

login "inventory-reporter" {
  password_hash = var.reporter_hash
}

permission {
  for        = server
  to         = login["inventory-reporter"]
  privileges = ["VIEW SERVER STATE"]
}

role "db_datareader" { external = true }

user "inventory-reporter" {
  login     = login["inventory-reporter"]
  member_of = [role.db_datareader]
  databases = ["inventory_*", "!*_archive"]
}

permission {
  for        = database
  to         = user["inventory-reporter"]
  privileges = [SHOWPLAN]
}
```

`databases` on a `user`, `role` or `permission` selects the databases of the server it applies to, whichever one the connection opens. Each entry is a glob (`*`, `?`, `[a-z]`), compared without case; an entry starting with `!` excludes and wins over the others, and a list of exclusions alone selects everything else. The system databases (`master`, `model`, `msdb`, `tempdb`, `rdsadmin`) are selected only by their exact name. Without `databases`, a block applies to the connection's database, except that a permission follows its declared user or role, and an `external` role is looked up wherever a block names it.

The plan lists the statements for every selected database. A database a glob selects that is offline, read-only or not accessible is left out with a warning; naming one exactly fails the plan, as does a list that selects nothing. If a database that matches appears or goes before the plan is applied, the plan file is refused: plan it again.

A login without `password_hash` gets a generated password when the plan is applied. Apply writes it to its own file, readable only by you, under `$XDG_DATA_HOME/sqlglot-go/passwords` (default `~/.local/share/sqlglot-go/passwords`), and prints the path; the plan shows `<generated when applied>`. Move the password to your secret store and delete the file. An existing login keeps its password. Through `sqlglot ui` the file is on the machine running the ui.

To set the password yourself, declare its hash: the plan file holds the statements, so a plain `password` is refused. `SELECT CONVERT(varchar(512), PWDENCRYPT(N'...'), 1)` gives the hash. Treat the plan file and the HCL as you would the hash. Changing the hash changes the password only when the connection can read the live one (`CONTROL SERVER`); otherwise the plan warns that it was not compared.

### Complete and partial declarations

A `login`, `user`, `role` or `permission` block without `partial` is complete: anything it does not declare is removed.

| Block | Complete (default) | `partial = true` |
| --- | --- | --- |
| `role` | Creates the role if it is missing. Sets the attributes and comment it declares and resets the others to their defaults. Drops memberships it does not list. Revokes the role's grants on the database, the schema and its objects that no `permission` block declares. | Creates the role if it is missing. Sets only the attributes and comment it declares. Adds the memberships it lists and keeps the rest. Leaves undeclared grants alone. |
| `login` | Creates the login if it is missing. Sets the password, `disabled` (default `false`) and `default_database` (default `master`). Drops server roles it does not list and revokes undeclared server permissions, except `CONNECT SQL`. | Sets only what it declares and revokes nothing. |
| `user` | Creates the user, or maps it to its login again after a restore. Memberships and grants as for a `role`, except that `CONNECT` is never revoked. | Creates or maps the user, adds the memberships it lists and keeps the rest. |
| `permission` | Grants the declared privileges and revokes the grantee's other privileges on the same target, including a grant option it does not declare. | Grants the declared privileges and revokes nothing. |

An `external` login, user or role must already exist and is never changed. It accepts no other attribute, except `databases` on a user or role. Logins, users and roles are never dropped. Removing a `permission` block revokes its grants only when its grantee is a complete role. The owner's own privileges on its objects are never revoked.

### Fields

| Block or field | Accepted form |
| --- | --- |
| `role "NAME"` | One role name. |
| `role.external` | The role exists and is managed elsewhere. |
| `role.partial` | Only add what the block declares. |
| `role.member_of` | List of declared role references, for example `[role.inventory_base]`. |
| `login "NAME"` | SQL Server. `password_hash` (generated when empty and the login is created), `disabled`, `default_database`, `member_of` (list of server role names), `external`, `partial`. |
| `user "NAME"` | SQL Server. `login` (required: a login reference or name), `member_of`, `databases`, `external`, `partial`. |
| `databases` | SQL Server. On `user`, `role` and `permission`: nonempty list of database globs, `!` to exclude. |
| PostgreSQL role attributes | Booleans `login`, `inherit`, `superuser`, `create_db`, `create_role`, `replication`, `bypass_rls`; integer `conn_limit`; string `comment`. A complete role defaults `inherit` to `true`, `conn_limit` to `-1`, the other booleans to `false`, and has no comment. SQL Server rejects them. |
| `permission.to` | Required grantee: a role or user reference, a login reference for `server`, the name of an existing principal, or `PUBLIC` (SQL Server's `public` role). |
| `permission.for` | Required target: `server` (SQL Server), `database`, `schema.NAME`, `table.NAME`, `table.NAME.column.COLUMN`, `sequence.NAME` (PostgreSQL), or a star target `table["*"]` or `sequence["*"]` (PostgreSQL). |
| `permission.privileges` | Required nonempty list. Use privileges valid for the target, or `ALL` or `"*"` for every privilege of the target in the table below. Privileges containing a space are strings, for example `"CREATE TABLE"`. |
| `permission.default` | Only on a star target: also cover the tables or sequences created later. |
| `permission.grantable` | Grant `WITH GRANT OPTION`. Default `false`. |
| `permission.partial` | Only add the declared privileges. |
| `permission.for_each` | Optional collection. Use `each.value` in the body to expand one grant per entry. |

A star target covers every table (views included) or sequence of the migrated schema when the plan is made, plus the tables the bundle declares, which the schema step may create first. `default = true` also covers the objects created later. On PostgreSQL that is `ALTER DEFAULT PRIVILEGES IN SCHEMA` for the objects the migrating role creates. On SQL Server the whole permission becomes one grant on `SCHEMA::dbo`.

### Privileges

| Target | PostgreSQL | SQL Server (ALL in bold) |
| --- | --- | --- |
| Server | Not supported | The permissions of class `SERVER`, such as `VIEW SERVER STATE`, `VIEW ANY DEFINITION` and `ALTER ANY EVENT SESSION`; `ALL` is refused |
| Database | `CONNECT`, `CREATE`, `TEMPORARY` | `ALTER`, **`BACKUP DATABASE`**, **`BACKUP LOG`**, `CONNECT`, `CONTROL`, **`CREATE DEFAULT`**, **`CREATE FUNCTION`**, **`CREATE PROCEDURE`**, **`CREATE RULE`**, `CREATE SCHEMA`, **`CREATE TABLE`**, `CREATE TYPE`, **`CREATE VIEW`**, `DELETE`, `EXECUTE`, `INSERT`, `REFERENCES`, `SELECT`, `SHOWPLAN`, `UPDATE`, `VIEW DATABASE STATE`, `VIEW DEFINITION` |
| Schema | `USAGE`, `CREATE` | `ALTER`, `CONTROL`, **`DELETE`**, **`EXECUTE`**, **`INSERT`**, **`REFERENCES`**, **`SELECT`**, **`UPDATE`**, `VIEW DEFINITION` |
| Table | `SELECT`, `INSERT`, `UPDATE`, `DELETE`, `TRUNCATE`, `REFERENCES`, `TRIGGER`, `MAINTAIN` (PostgreSQL 17 and later) | `ALTER`, `CONTROL`, **`DELETE`**, **`INSERT`**, **`REFERENCES`**, **`SELECT`**, **`UPDATE`**, `VIEW DEFINITION` |
| Column | `SELECT`, `INSERT`, `UPDATE`, `REFERENCES` | `SELECT`, `UPDATE`, `REFERENCES` |
| Sequence | `USAGE`, `SELECT`, `UPDATE` | Not supported |

On PostgreSQL, `ALL` is every privilege in the row. A PostgreSQL bundle migrated with `--schema` grants on that schema.

For a runnable schema migration, see [HCL schema migrations](./hcl).
