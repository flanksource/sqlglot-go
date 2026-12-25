# HCL migrations

This package owns the HCL and script migration engine extracted from commons-db. See [standalone database documentation](../README.md) for the unified CLI, read-only bundle preview and reviewed PostgreSQL/SQLite schema artifacts. commons-db retains compatible API shims.

`migrate.Apply` is the single filesystem-backed migration seam for PostgreSQL, SQLite and SQL Server. The connection string selects the target, while callers pass the same embedded Atlas HCL bundle and options. SQL Server bundles are SQL Server-shaped rather than portable; see [SQL Server](#sql-server).

```go
err := migrate.Apply(ctx, dsn, schemaFS,
    migrate.WithDir("migrations"),
    migrate.WithName("runtime"),
)
```

## Target selection

PostgreSQL accepts `postgres://`, `postgresql://`, and keyword connection strings such as `host=localhost dbname=runtime sslmode=disable`.

SQLite accepts `sqlite://` URLs and plain file paths ending in `.db`:

```go
err := migrate.Apply(ctx, "sqlite://state/runtime.sqlite", schemaFS, migrate.WithDir("migrations"))
err := migrate.Apply(ctx, "/var/lib/example/runtime.db", schemaFS, migrate.WithDir("migrations"))
```

SQL Server accepts `sqlserver://` URLs in the go-mssqldb form, e.g. `sqlserver://user:password@host:1433?database=app`. `mssql://` is rejected so that one spelling reaches the migrator. ADO connection strings (`;`-separated pairs that name the server with `server`, `data source`, `address`, `addr` or `network address`, e.g. `server=db;user id=app;password=secret;database=acme`) and `odbc:` connection strings are SQL Server too, and are passed to go-mssqldb unchanged.

### Existing connections

`WithDB` runs a SQL Server or SQLite migration on a `*sql.DB` the caller already holds, with the connection string left empty. The dialect comes from the handle's driver. Apply neither closes the handle nor changes its pool settings:

```go
err := migrate.Apply(ctx, "", bundle,
	migrate.WithDB(writeDB),
	migrate.WithRoutines("routines"),
	migrate.WithName("acme/routines"))
```

Passing both a connection string and `WithDB` is an error. A PostgreSQL (lib/pq) handle is accepted for the default schema: each schema unit sets and restores its own `lock_timeout` on a dedicated connection. A handle whose `search_path` resolves unqualified names to another schema (`current_schema()` is not `public`, e.g. `search_path=tenant,public`) is refused, naming both schemas, because its scripts and metadata tables would land there while the schema units write `public`. `WithSchema` with another schema needs a connection string, because the script phases and metadata tables resolve unqualified names through `search_path`, which only a connection the migration opens can scope.

Relative SQLite paths are resolved from the process working directory. SQLite is always file-backed; `:memory:` and `mode=memory` are rejected. The normalized connection enables foreign keys, a 5-second busy timeout, and WAL while preserving caller-supplied query parameters and unmanaged pragmas.

Unknown URI schemes written as `scheme://...` fail instead of being passed to PostgreSQL accidentally. Scheme-like strings without `://` are treated as PostgreSQL DSNs unless they are SQL Server ADO/ODBC strings or their path ends in `.db`; use one of the explicit forms above rather than relying on that ambiguity. A PostgreSQL keyword DSN remains PostgreSQL even when its `dbname` ends in `.db`.

`db.NewGorm` uses the same DSN resolver, so migration and application connections cannot disagree about the target.

## PostgreSQL table properties

Declare only the properties you want HCL to manage. Omitting any of them, even from a complete table, leaves its live value alone. SQLite and SQL Server reject these declarations.

```hcl
schema "public" {}
table "accounts" {
  schema = schema.public
  column "id" { type = integer }
  primary_key { columns = [column.id] }
}
table "staging" {
  schema   = schema.public
  unlogged = true
  storage_params {
    fillfactor                     = 80
    autovacuum_enabled             = true
    autovacuum_vacuum_scale_factor = 0.05
  }
  column "account_id" { type = integer }
  foreign_key "staging_account" {
    columns     = [column.account_id]
    ref_columns = [table.accounts.column.id]
    deferrable  = INITIALLY_DEFERRED
  }
}
```

`INITIALLY_DEFERRED` checks the key at commit by default. `INITIALLY_IMMEDIATE` checks it after each statement by default. Both allow `SET CONSTRAINTS` to change the timing. Use `NOT_DEFERRABLE` to restore PostgreSQL's default. If a script made the key deferrable, declare its timing before making a change that recreates the key.

`storage_params` accepts `fillfactor` (10–100) and PostgreSQL's per-table `autovacuum_*` parameters (`autovacuum_vacuum_max_threshold` requires PostgreSQL 18). To reset one parameter to the server default, set it to `null`, for example `fillfactor = null`. After applying, remove that line to stop managing it. Other parameters keep their values.

Use `unlogged = false` to restore logging. **Changing persistence rewrites the entire table under an ACCESS EXCLUSIVE lock**, blocking reads and writes. Unlogged tables lose their contents after a crash and do not replicate to standby servers.

## PostgreSQL SQL definitions

Use `migrate.Apply(ctx, dsn, schemaFS, migrate.WithDefinitions("definitions"))` or `sqlglot migrate plan --bundle . --definitions definitions --dsn ...` to manage ordinary views, functions, triggers and function permissions alongside HCL tables. The directory is relative to the bundle filesystem root, independent of `WithDir`. Its `.sql` files describe desired state and never run as scripts.

```sql
-- definitions/person_name.sql
CREATE OR REPLACE FUNCTION public.person_name(person_id integer)
RETURNS text LANGUAGE sql STABLE
AS $$ SELECT name FROM public.person WHERE id = person_id $$;

COMMENT ON FUNCTION public.person_name(integer) IS 'Name of a person';
REVOKE ALL ON FUNCTION public.person_name(integer) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION public.person_name(integer) TO reader;

CREATE TRIGGER normalize_name BEFORE UPDATE OF name ON public.person
FOR EACH ROW EXECUTE FUNCTION public.trim_name();
COMMENT ON TRIGGER normalize_name ON public.person IS 'Trim changed names';

CREATE FUNCTION public.trim_name() RETURNS trigger LANGUAGE plpgsql
AS $$ BEGIN NEW.name := trim(NEW.name); RETURN NEW; END $$;
```

Files can contain multiple `CREATE [OR REPLACE] FUNCTION` or `CREATE [OR REPLACE] VIEW` statements and `COMMENT ON` statements for those declarations, in any order. Qualify each target with the managed schema (`public` by default, or the exact `WithSchema` name). Declare each view or function signature once across SQL and HCL. PostgreSQL resolves dependencies and normalizes definitions in a separate shadow database of the same major version (16, 17 or 18).

Declare `CREATE [OR REPLACE] TRIGGER` or `CREATE CONSTRAINT TRIGGER` once per table and trigger name. Qualify the table or view after `ON`. You can use `INSTEAD OF` on views. The planner compares `pg_get_triggerdef()` and emits no trigger DDL for a match. It replaces regular triggers in place and rebuilds constraint triggers in the schema transaction. It preserves the firing mode and any comment you omit. A column change or function rebuild can temporarily drop a declared trigger if its replacement validates in the shadow. An undeclared trigger that blocks the change still stops the plan.

For each function overload, put all `GRANT` and `REVOKE` statements in **one file**. The function declaration can be in another SQL file. Specify `EXECUTE` or `ALL` and the input types, including `()` for no arguments. The planner starts with PostgreSQL's owner and `PUBLIC` defaults and applies the statements in order. It manages only `PUBLIC` and named roles. A grant to `reader` alone therefore allows `PUBLIC` too. Roles must already exist on the target, not in the shadow. HCL `permission` blocks cannot target PostgreSQL functions. Function creation and permission changes commit together.

Apply rejects unsupported statements, wrong schemas and duplicate views or triggers before writing anything. If any `phase: pre` scripts are due, Apply runs them before planning definitions so you can reference objects they create. If PostgreSQL then rejects a definition, completed scripts stay recorded. Correct the reported statement and rerun Apply. With no pre-scripts due, Apply checks definitions in the shadow before writing metadata or running scripts and reuses that plan.

As with HCL, preview and plan never run scripts. They use the current database and can report a missing dependency until its pre-script has run.

**Removing a function, view or trigger from a bundle drops it on the next apply.** This applies to both SQL and HCL, without `WithDrops()`. Removing only `GRANT` and `REVOKE` statements leaves existing permissions alone.

Give each bundle in a schema a stable, distinct `WithName("billing")` or `--bundle-name billing`. The default is `WithDir` or `default` at the bundle root. The first apply after upgrade records the declarations it sees, including matching live objects, without removing older definitions. Later applies drop only objects that this scope recorded and no other scope still declares. The schema transaction updates `schema_migration_definitions` alongside the DDL. Plan and preview never update it. If ownership changes after you save a plan, make a new plan.

Functions match by name and input types, triggers by relation and trigger name. Moving a declaration between files or between HCL and SQL preserves ownership. Changing input types removes the old overload. Review the live definition in the plan: manual edits do not prevent removal. Drops never use `CASCADE`. If an external object depends on a removal, update that object first.

If you omit `WithDefinitions` or `--definitions`, or the directory is missing or contains no declarations, the bundle refuses to remove previously recorded SQL objects before writing anything. To remove them intentionally, use `WithAllowEmptyDefinitions()` or `--allow-empty-definitions` for that migration. Moving all declarations into HCL needs no override.

**A bundle that has recorded tables or enums must keep at least one `.hcl` file.** Without one, plan, preview and apply stop before any pre-script runs, even with `WithAllowEmptyDefinitions()` or `WithCompleteSchema()`. To remove all your tables and enums, keep a file containing only `schema "public" {}` and enable `WithDrops()`. SQL-only bundles need no HCL file.

## PostgreSQL views

Plan, preview and apply support ordinary views. Planning uses a live PostgreSQL connection to check the query and protect dependent objects. The [bundle ownership rules](#postgresql-sql-definitions) also apply to HCL views.

```hcl
schema "public" {}
view "open_issues" {
  schema = schema.public
  column "id" { type = uuid }
  body = <<-SQL
    SELECT id FROM public.todo_issues WHERE closed_at IS NULL
  SQL
  check_option = LOCAL
  comment = "Issues still open"
}
```

Use a literal SELECT. Unqualified relations resolve in the declared schema. `depends_on = [table.users, view.active_users]` adds ordering edges to the reads found in SQL. References to another project's relations do not declare them. `check_option` accepts `LOCAL` or `CASCADED`. A `security` block can set `barrier` and `invoker`.

Omit columns to infer outputs, using `AS` aliases for expressions. Otherwise declare the full ordered output list, using simple types or `sql("numeric(12,2)")`. These types describe the catalog and do not cast the SELECT. Stars expand against complete declared sources in column order. Use explicit projections to keep the output stable as a source grows. Materialized views and top-level set operations are unsupported.

## Offline PostgreSQL DDL

Use `database/migrate/dialect/postgres` to render an ordinary view or function without a connection. `CreateStatements` returns the `CREATE` statement followed by a separate `COMMENT ON` statement when applicable. It does not sort dependencies or execute SQL.

For offline views, qualify tables and views in the query (`FROM app.items`, not `FROM items`). `CreateStatements` rejects unqualified relations because the session running the generated SQL may have a different `search_path`. CTE names stay unqualified. Live migration planning still resolves unqualified relations in the declared schema.

```go
s, err := postgres.SchemaFromHCL(source)
if err != nil {
    return err
}
for _, d := range s.Definitions {
    // Definitions also holds enums. CreateStatements handles only views and functions.
    if d.View == nil && d.Function == nil {
        continue
    }
    statements, err := postgres.CreateStatements(d)
    if err != nil {
        return err
    }
    for _, statement := range statements {
        // A trailing SQL line comment would swallow a same-line semicolon.
        fmt.Println(statement + "\n;")
    }
}
```

On PostgreSQL 16, 17 and 18, planning reads the target catalogs without creating anything on the target. It builds the desired schema under its real names in a separate **shadow database**, copying the structure of external dependencies without their rows. PostgreSQL prints both sides of the comparison for functions, views, checks, defaults and index expressions. The planner compares definitions without evaluating defaults, so `1 + 1` and `2` are different defaults.

Table-only bundles skip the shadow database when there are no differing expressions to compare. PostgreSQL often stores `CHECK` constraints and some column defaults with different text from the HCL. When the text differs, the planner starts the shadow **on every run**, even when the plan is empty. Containers running as root need `--shadow-database-url` for those tables. Functions and views always need the shadow to resolve their dependencies.

By default, the planner detects the target's major version. `embedded-postgres` downloads that version on first use and caches the binary archive. Each operation that needs a shadow uses a fresh cluster and removes it afterward. For offline use, root processes or extra extensions, pass `WithShadowDatabaseURL(url)` to `PreviewBundle` and `Apply`, set `SQLGLOT_SHADOW_DATABASE_URL`, or use `--shadow-database-url` on the CLI. Use a dedicated, empty database with the target's major version and the required extensions available. The planner rejects the target itself and rolls back the shadow transaction on success, error and cancellation.

The planner matches [functions](../../docs/guide/migrate/hcl-reference.md#postgresql-functions) by input types and preserves unrecorded overloads. Preview validates views against the desired signatures, including return type changes and argument defaults. Removing a default requires a guarded rebuild. When a bundle manages definitions, `Apply` runs tables, functions, views and triggers in one transaction. PostgreSQL schema DDL stops on the first lock timeout (2 s by default) and names the blocked change. Pre- and post-scripts remain separate phases.

## Portable canonical HCL

A cross-database bundle declares PostgreSQL-shaped Atlas HCL. PostgreSQL evaluates the declaration directly. SQLite evaluates the same declaration with the PostgreSQL evaluator, validates the resulting realm against the compatibility contract below, and then projects it to SQLite. Acceptance by the HCL parser alone does not mean an object is SQLite-compatible.

All `.hcl` files below `WithDir` are loaded recursively in lexical path order and evaluated as one realm. Every file may start with the same `schema "public" {}` block, as a tool that evaluates one file alone requires: identical `schema` blocks repeated across files are one schema, for PostgreSQL, SQLite and SQL Server alike. Two blocks of one name that differ are an error naming both files, and a bundle that declares two different schemas keeps the error of its dialect. `variable` blocks are supported on both targets when callers provide values through `WithVariables`; the resulting schema must still fit the portable set.

### Supported cross-database blocks

| HCL block | Supported portable form | SQLite behavior |
| --- | --- | --- |
| `variable` | Atlas variable declarations referenced by schema expressions | Evaluated before projection using `WithVariables` values |
| `schema` | Exactly one `schema "public" {}` | Projected to SQLite's `main` schema |
| `table` | One or more tables assigned to `schema.public`, optionally with `partial = true` | Created with their declared portable columns and constraints; a partial table keeps every member it does not name and cannot be created |
| `column` | `type`, `null`, and a literal or `sql(...)` default | Type is mapped as documented below; default SQL is preserved verbatim |
| `primary_key` | Column references only | Preserved when the table is first created or safely rebuilt |
| `unique` | Named constraint over column references | Projected to a named unique index |
| `index` | Column references, optional `unique`, and optional `where`; default or explicit B-tree method only | Projected to a SQLite index; `where` is preserved verbatim |
| `foreign_key` | Local and referenced columns plus `on_update` and `on_delete` actions | Preserved when the table is first created or safely rebuilt |
| `check` | Named check with `expr` and no dialect attributes | Preserved verbatim when the table is first created or safely rebuilt |

Index expressions, per-column index attributes such as sort direction or operator classes, foreign-key attributes, and table or check attributes outside the forms above are not in the portable set.

### Supported portable column types

The following table lists the PostgreSQL type families accepted after HCL evaluation, not every type accepted by Atlas's PostgreSQL parser. Underscored names such as `character_varying` and `double_precision` are direct HCL aliases. Space-containing SQL spellings and the less common aliases noted below are accepted through `sql("...")` and normalize to the same family.

| PostgreSQL HCL type | SQLite declaration | Compatibility notes |
| --- | --- | --- |
| `uuid` | `text` | No SQLite UUID-format constraint is added |
| `text`, `char`, `character`, `varchar`, `character_varying`, `bpchar`, `name`; SQL spelling `character varying` | `text` | Length modifiers and PostgreSQL's internal `name` limit are not preserved |
| `json`, `jsonb` | `text` plus `json_valid(column)` | The generated check is named `<table>_<column>_json` |
| `date`, `time`, `timetz`, `timestamp`, `timestamptz`; SQL spellings `time with time zone`, `time without time zone`, `timestamp with time zone`, `timestamp without time zone` | `datetime` | Precision and timezone enforcement are not preserved by SQLite |
| `int2`, `int4`, `int8`, `int`, `integer`, `smallint`, `bigint`, `xid`, `xid8` | `integer` | PostgreSQL width and transaction-ID distinctions collapse to SQLite integer affinity |
| `bool`, `boolean` | `bool` | SQLite gives the declared `bool` type NUMERIC affinity; it has no native boolean type |
| `bytea` | `blob` | Binary values remain binary |
| `numeric`, `decimal` | `numeric` | Precision and scale modifiers are not preserved |
| `real`, `float`, `float4`, `float8`, `double_precision` | `real` | Precision modifiers and PostgreSQL width distinctions are not preserved |

Use only type modifiers whose loss is acceptable to the application, or enforce the invariant with a portable named `check`. Evaluated type families outside this table fail projection; they are not coerced to text.

### Portable example

```hcl
schema "public" {}

table "projects" {
  schema = schema.public

  column "id" {
    type = uuid
    null = false
  }
  column "payload" {
    type    = jsonb
    null    = false
    default = sql("'{}'")
  }
  column "created_at" {
    type    = timestamptz
    null    = false
    default = sql("CURRENT_TIMESTAMP")
  }

  primary_key {
    columns = [column.id]
  }
}

table "events" {
  schema = schema.public

  column "id" {
    type = uuid
    null = false
  }
  column "project_id" {
    type = uuid
    null = false
  }
  column "event_key" {
    type = text
    null = false
  }
  column "active" {
    type    = bool
    null    = false
    default = false
  }

  primary_key {
    columns = [column.id]
  }
  foreign_key "events_project_id_fkey" {
    columns     = [column.project_id]
    ref_columns = [table.projects.column.id]
    on_update   = NO_ACTION
    on_delete   = CASCADE
  }
  index "events_active_key" {
    unique  = true
    columns = [column.project_id, column.event_key]
    where   = "active"
  }
  check "events_event_key_nonempty" {
    expr = "length(event_key) > 0"
  }
}
```

Defaults, checks, and partial-index predicates are SQL strings, not a portable expression language. `commons-db` does not translate them. Every expression in a cross-database bundle must be accepted with the intended meaning by both PostgreSQL and SQLite. `CURRENT_TIMESTAMP` and `sql("'{}'")` are portable examples; PostgreSQL-only casts such as `::jsonb`, functions such as `now()`, operators, and JSON expressions must not be assumed portable.

### SQLite rejection list

SQLite rejects the following before schema mutation:

| Incompatible declaration or option | Reason |
| --- | --- |
| No table declarations | The SQLite reconciler requires at least one declared table |
| More than one schema, or a schema other than `public` | A portable bundle maps exactly one canonical schema to SQLite `main` |
| Realm or schema attributes and objects, including enums, domains, extensions, sequences, views, functions, and procedures | There is no defined lossless projection |
| Table triggers | Trigger SQL is dialect-specific |
| Column types outside the supported type table | The projector never guesses an affinity |
| Column attributes such as generated or identity behavior | PostgreSQL attributes cannot be preserved by the current projection |
| Table attributes other than plain named checks and `partial` | Storage parameters, partitioning, and other PostgreSQL metadata are not portable |
| Check attributes | Only the check name and expression are portable |
| Non-B-tree index methods | SQLite cannot preserve PostgreSQL access-method behavior |
| Expression indexes or index-part attributes | Only direct column references are portable |
| Foreign-key attributes beyond columns, references, and actions | PostgreSQL-only metadata would be lost |
| A user check named `<table>_<json-column>_json` with a different expression | That name is reserved for the generated `json_valid` check |
| Any `.sql` migration file | SQL phases are PostgreSQL-only; SQLite does not skip them silently |
| `role` or `permission` blocks | Managed security is PostgreSQL-only |
| `WithExclude(...)` naming a member of a table (`table.column`) | A rebuild cannot keep a column, index or key the plan cannot see; whole tables may be excluded |
| `WithSchema(...)` with a value other than `public` | SQLite has no PostgreSQL schema namespace |

These declarations are parser-valid PostgreSQL HCL but are not SQLite-compatible: bit strings, network and MAC types, spatial types, intervals, serial and identity types, XML, money, arrays, ranges and multiranges, full-text search types, enums, domains, and other user-defined types.

### Accepted declarations with different SQLite semantics

Some declarations are accepted because their storage representation is useful on both targets, but SQLite cannot enforce every PostgreSQL semantic:

- UUIDs are stored as text without a canonical-format check.
- String length, numeric precision and scale, floating-point width, and time precision are normalized to SQLite affinities.
- `json` and `jsonb` both become validated JSON text; PostgreSQL JSONB indexing and operators are not provided.
- Date and time families become `datetime`; SQLite does not enforce PostgreSQL timezone or temporal-type distinctions.
- Integer widths collapse to SQLite integer affinity.
- Boolean declarations have NUMERIC affinity and do not restrict stored values to `0` or `1`; add a portable check when that invariant matters.
- Defaults, checks, foreign-key actions, and partial-index predicates are carried as written. Syntax or semantics that differ between engines fail at apply time or behave according to the target engine.

### SQLite migration-time limits

PostgreSQL and SQLite bundles are planned by the shared planner (`migrate/engine`): the HCL is evaluated with its variables, projected to the dialect, diffed against the live database and applied one unit (a table with its dependents) per transaction. A table rebuilt to change a column keeps its rows. Undeclared tables and types are never dropped by default, on either dialect.

`Apply` records, per bundle scope, the hash of the desired schema it brought the database to in a `schema_migration_schema` table (beside the script metadata on PostgreSQL; never planned or dropped, even under `WithDrops()`). The hash covers the evaluated HCL (variables, exclusions and partial tables applied), the dialect, the migrated schema, the drop scope, the exclusions and the path and content hash of every SQL script. When the next `Apply` computes the same hash, it skips inspecting and planning the schema; scripts still run by their own hashes, and a pre script that is not `runs: always` makes the schema plan again. The reviewed workflow (`workflow.Apply` of a PostgreSQL or SQLite schema artifact) empties the ledger of every schema the artifact covers before its first unit runs and again after it finishes, so the next `Apply` of any bundle there, including one recorded before the deploy, plans against the database and repairs what the deploy moved; `ForgetRecordedSchemas` does the same for any other writer. A change made by hand outside the bundle and the workflow is not repaired, and an undeclared column is not reported again, until the bundle changes or the ledger is forgotten. SQL Server bundles keep no ledger, and `PreviewBundle` never reads it.

A table declaration is complete unless its `table` block says `partial = true` (default `false`, a boolean; any other value, or the same table declared in two files, fails naming the file and table). A partial table never loses a member: the columns, indexes, keys, foreign keys and checks it does not name stay, even under `WithDrops()`, and a rebuild keeps them in the rebuilt table, so valid changes in the same migration still apply. A partial table the database does not have is an error, because a partial declaration cannot create a table. The attribute is a sqlglot extension: Atlas ignores it, so it is read from the parsed HCL and kept on `migrate.Table.Partial`, never in the canonical Atlas HCL.

The reviewed plan (`workflow.Plan`, `PreviewBundle` with `WithReviewedPlan()`) holds the drops of every undeclared member of a complete table as destructive changes to acknowledge. The unreviewed `Apply`, `PreviewBundle` without that option and `PendingSQLServer` have nobody to acknowledge them, so they run every planned change except the drop of a column, which holds data. Dropping an undeclared index, key, foreign key, check or default is executed. Each column left in place is reported every time the schema is planned, as a log warning from `Apply` and in `Preview.Warnings` and `SQLServerPending.Warnings`, naming the table and column and how to settle it: declare the column, mark the table `partial = true`, or apply with `WithDrops()` (SQL Server bundles do not support `WithDrops`, so only the first two are offered). If leaving a column drop out makes another change unappliable, the apply fails with the engine's message instead of running a partial plan. `Preview.Artifact` then holds only what would run, and no change when nothing is left.

**PostgreSQL `WithDrops()` / `--allow-drops` no longer treats the bundle as the complete schema.** The first apply after upgrade records the tables and enums each scope declares and drops none of them. Later, if you omit a table or enum:

- Without `WithDrops()`, the bundle warns and keeps both the object and its ownership record. You can enable drops later.
- With `WithDrops()`, the bundle releases its record and drops the object only if no other scope owns it. It warns about unrecorded objects and leaves them alone. Omitted columns of declared, non-partial tables still drop.
- `WithCompleteSchema()` / `--complete-schema` includes `WithDrops()` and restores the previous behavior. It drops every undeclared table and enum, even on the first apply and even if another bundle owns it. Use this only when one bundle manages the whole schema.

PostgreSQL automatically removes a table's triggers when it drops the table. If another bundle owns a trigger, `WithDrops()` refuses the table drop and names the trigger and its owner. `WithCompleteSchema()` warns and proceeds. Triggers owned only by this bundle and unrecorded triggers go with the table.

On SQLite, `WithDrops()` still removes all omitted user tables. The bundle's own `schema_migration_*` tables are never dropped. Atlas can represent a column rename as a drop and an add, so the old column and its data can be lost. This API does not infer rename mappings.

`WithExclude(...)` hides objects from the plan on both sides (live and declared), so they are neither created, altered nor dropped, even under `WithDrops()`.

Each unit disables foreign-key enforcement while applying changes, verifies that no new foreign-key violations appear before commit, and restores enforcement afterward. An incompatible value or constraint rolls the unit back. A rebuild that would discard an unmanaged trigger is refused. SQLite's native column-addition rules still apply, and the migrator does not backfill values. Views remain outside the table bundle; callers must assess views that depend on changed columns.

## PostgreSQL schema-scoped bundles

`WithSchema` applies one bundle inside a normalized PostgreSQL schema and leaves the default behavior on `public` unchanged:

```go
err := migrate.Apply(ctx, dsn, schemaFS,
    migrate.WithName("runtime"),
    migrate.WithSchema("agent_tenant_context"),
)
```

The schema name must be a lowercase PostgreSQL identifier no longer than 63 bytes. The migration creates the schema and scopes Atlas inspection, HCL objects, SQL migration metadata, dependent-view handling, and managed security to it. A reusable HCL bundle still declares only `schema "public" {}`; migration remaps that declaration to the selected schema. SQL inside functions and views cannot be remapped, so a bundle that declares any must name the selected schema itself: declare `schema "agent_tenant_context" {}` and qualify the SQL with it.

SQL files run with the selected schema as `search_path`. Keep objects owned by the bundle unqualified so the same bundle can target different schemas. Explicitly qualified SQL remains explicit and is not rewritten.

## PostgreSQL SQL phases and security

SQL files default to the post-Atlas phase. Directives are read from the leading comment header:

```sql
-- phase: pre
-- dependsOn: 001_extensions.sql
-- runs: always
-- transaction: false
```

- `phase` is `pre` or `post`; omitted means `post`.
- `dependsOn` uses paths relative to the migration root. Dependencies are topologically ordered and changes rerun all transitive dependents.
- Scripts are transactional by default; the SQL and its SHA-256 migration log commit atomically.
- `runs: always` re-runs a script on every apply. It is an escape hatch for reconciliation that truly must occur at every boot, not a replacement for dependency tracking.

Views that read a column the schema step retypes are dropped and re-created automatically around the change, from their live definitions, with their owner, options, comments, grants, column defaults, rules and `INSTEAD OF` triggers, whether a script owns them or not and whichever schema they are in. So are the functions PostgreSQL records as depending on the column or on such a view (`RETURNS SETOF my_view`, or a body written as `BEGIN ATOMIC` or `RETURN`), with their owner, comment and grants; it records nothing for a body written as a string. Such a body is not checked when its function is re-created, so one that no longer fits the new column type fails when it is called, not during the migration. The plan is refused when something else, such as a policy or a column default, uses one of those functions. A materialized view comes back empty: the migration never runs its query, which may need a role or session setting only the application knows. PostgreSQL refuses to read it until you run `REFRESH MATERIALIZED VIEW`, without `CONCURRENTLY` the first time. A script's recorded hash is left alone, so it does not re-run only because a column changed; edit the script when the view itself should change. Prefer small hash-gated files, such as one file per view or shared dependency, so steady-state startup remains DDL-free.

Atlas-style PostgreSQL `role` and `permission` blocks may live in the same HCL files as tables. The OSS migration layer supports roles and memberships plus schema, table, column, and sequence permissions. Managed grants are reconciled exactly within the bundle's metadata scope; unrelated roles and grants remain untouched. Different scopes must not manage the same role or grantee/object pair.

## Reusable PostgreSQL test templates

`migrate.NewProvisioner` adapts an HCL and SQL bundle to `dbtest.Options.Provisioner`:

```go
handle := dbtest.ForT(t, dbtest.Options{
    Name:    "query_sessions",
    LogName: "query-sessions-test",
    Provisioner: migrate.NewProvisioner(
        querySchema,
        migrate.WithDir("migrations"),
        migrate.WithName("query"),
    ),
})
```

The provisioner fingerprints the migration name, directory, Atlas options, variables, and every HCL and SQL file. `dbtest` prepares one sealed PostgreSQL template for that fingerprint, clones an isolated database for each call, and keeps the template for later tests. Normal hash-gated SQL is already present in the clone; `runs: always` scripts and security reconciliation still run for every instance.

This option requires database creation. `dbtest` fails before invoking the provisioner when `COMMONS_DB_CREATE=false` because that mode targets the configured database directly.

## Programmatic SQLite declarations

The `migrate/sqlite` subpackage remains the lower-level seam for callers that already own a `*sql.DB` or `*sql.Tx` and construct Atlas `*schema.Table` declarations in Go. Its `ReconcileTables` function uses the same additive-only policy but does not load or project HCL.

```go
declared, err := sqlitetable.Table{Name: "events", Columns: columns, StoredAs: stored, PrimaryKey: []string{"id"}}.Declare()
if err != nil {
    return err
}
if err := sqlitemigrate.ReconcileTables(ctx, tx, sqlitemigrate.ReconcileOptions{}, declared); err != nil {
    return err
}
```

The record store uses this lower-level API to add newly declared columns to tables that may already contain rows. New filesystem-backed migrations should call the target-aware parent `migrate.Apply` instead.

## SQL Server

### Reviewed CSV data

Plan against a saved SQL Server connection. Review the counts and selected files in `review.json`, then apply the plan file with the same source root and filters. This example assumes the review lists zero deletes.

```sh
sqlglot migrate plan --csv-root ./data --dsn connection://example \
  --layer 'country=none,BW' --layer 'env=!dev' --out ./review.json
sqlglot migrate apply --csv-root ./data --dsn connection://example \
  --layer 'country=none,BW' --layer 'env=!dev' ./review.json
```

For a plan with deletes, review the count for each table and pass each exact acknowledgement reported by the preview using repeatable `--ack` flags. The artifact contains source digests, selected files, filters, and operation counts. Source CSVs stay in the import root. The HTTP workflow accepts uploaded files with `source.kind: csv` and a `layerFilters` map. Apply takes both the artifact and the uploaded files.

#### Select files and layers

Place this `AS.csv.yaml` at the import root to map an example `AsCode.csv` and its country and environment overlays.

```yaml
version: 1
defaults:
  schema: dbo
  tablePattern: '^(.*/)?(?P<table>AsCode)(_[A-Z]{2})?\.csv$'
  delimiter: "~"
layers:
  country:
    values: [BW, KE]
    match: ["**/*_${value}.csv"]
    valuePattern: "[A-Z]{2}"
  env:
    values: [dev, qa, prod]
    match: ["overrides/${value}/**/*.csv"]
tables:
  dbo.AsCode:
    key: [CODENAME, CODEVALUE]
```

Use `tables.<schema.table>.sources` for exact paths or globs with different names. Use a sidecar such as `lookup.csv.yaml` with `version: 1` and `table: dbo.Lookup` to route a single file. Settings inherit in order from defaults, the table, and the sidecar. `--csv-phase` selects the tables with the matching YAML `phase`, which defaults to `pre-rules`. By default apply processes `pre-rules` first and `post-rules` second, committing each separately. Plan and apply each phase separately to schedule rule deployment between them.

Layer filters are independent. `none` selects untagged files, `*` selects every value, and `!value` excludes a value. Within a layer, a comma-separated filter includes the union of positive terms and subtracts exclusions. Files pass every layer. Use `--layer name=filter` for additional layers. An overlay row supersedes a less specific row when its tags include every tag of that row. Incomparable records for the same key require a more specific record or a narrower filter.

The default `lenient` dialect permits quoted spans inside fields and applies blank and NULL rules after decoding. The default NULL token is `\N`. Blank fields follow `values.blank` (`empty-string`, `sql-null`, or `error`). Set `dialect: standard` for strict quoting and to preserve quoted NULL tokens and empty strings as text. Configure NULL decoding through `values.nullTokens`, `values.nullTokenCase`, and per-column settings under `values.columns`.

The optional `$delete` column deletes the exact key on `true`. Missing, blank, and `false` mean upsert. Under the default `delete: explicit`, unmatched database rows remain. A table using `delete: snapshot` must list every untagged source in `snapshotFiles` and retain a nonempty effective dataset after filtering.

#### Bulk staging and replay

Plan and apply use SQL Server bulk copy to stream input into transaction-local staging tables. SQL Server converts the staged values to the destination column types before comparing rows. Apply revalidates the reviewed inputs and target state under its migration lock. If the source or target state changed, generate and review a fresh plan. After a successful apply, a fresh plan shows zero writes when the data matches.

In a three-table SQL Server clone with 17,900 selected CSV rows, median native apply time across three runs fell from 6.07 to 1.97 seconds when rows already matched, and from 12.73 to 2.62 seconds for 487 inserts and 475 updates. The final row hashes matched across both staging implementations. These timings cover apply with an existing reviewed artifact.

### Schema bundles

`sqlserver://` targets reconcile through the Atlas SQL Server driver in `atlas/sqlserver`, which commons-db ships because Atlas OSS has none. A bundle declares tables in SQL Server-shaped HCL and stored procedures and functions as plain `.sql` files:

The driver delegates its differ, SQL Server types and migration planner to `github.com/flanksource/sqlglot-go/migrate/atlas/sqlserver`. Commons-db owns catalog inspection, HCL loading, connections, locks, transactions and applying the resulting SQL. Consumers that need a database-independent typed plan can register sqlglot's pure `migrate/sqlserver` dialect and call `engine.Plan`; this does not expand the HCL or inspection support described below.

```go
//go:embed db
var bundle embed.FS

err := migrate.Apply(ctx, "sqlserver://app:secret@db:1433?database=acme", bundle,
    migrate.WithDir("db"),
    migrate.WithRoutines("db/routines"),
    migrate.WithName("acme/orders"),
)
```

### Routines come from `.sql` files

`WithRoutines(dir)` declares one routine per `.sql` file under `dir`. Each file holds exactly one `CREATE [OR ALTER] PROCEDURE|FUNCTION` batch, optionally followed by `GO`, and is named after the routine it creates (`acme_count_orders.sql` creates `acme_count_orders`). The file is the routine's only source: there are no procedure or function HCL blocks. It runs as written in SSMS or sqlcmd, and migrate runs the same text, with `CREATE` rewritten to `CREATE OR ALTER` and every other byte kept, as its own batch.

A routine is compared with the live `sys.sql_modules` definition through sqlglot's canonical T-SQL: comments, whitespace, keyword case, `[brackets]` and `OR ALTER` do not count as changes, while a literal or any other token does and produces one `CREATE OR ALTER`. A definition, declared or live, that sqlglot cannot parse is an error naming the routine, never a guessed change. Routine files are never hash-gated SQL scripts.

A routine that is removed from the bundle is left in the database; migrate never drops procedures or functions.

### Tables from HCL

`.hcl` files under `WithDir` are optional when the bundle has routines. They declare exactly `schema "dbo" {}` and its tables:

| Block | Supported form |
| --- | --- |
| `table` | `partial = true` (a boolean, default `false`) declares only some members: the others are never dropped, and the table must already exist |
| `column` | `type`, `null`, `default` (a number, a string, or `sql("getdate()")`), `default_name = "DF_x"` (the default constraint's name, instead of `DF_<table>_<column>`), `collate = "..."`, and an `identity { seed, increment }` block |
| `primary_key` | `columns`, optional name, `clustered = false` for a nonclustered key (clustered by default) |
| `index` | `columns` (with `desc` parts), `unique`, `constraint = true` (a UNIQUE constraint rather than a unique index; no `where` or `include`), `clustered = true` (nonclustered by default), `include = [column.x]`, `where = "..."` |
| `foreign_key` | `columns`, `ref_columns`, `on_delete`, `on_update` |
| `check` | `expr` |

Types: `bit`, `tinyint`, `smallint`, `int`, `bigint`, `decimal(p,s)`, `numeric(p,s)`, `money`, `smallmoney`, `float(n)` (stored as `real` up to 24 bits), `real`, `char(n)`, `varchar(n)`, `nchar(n)`, `nvarchar(n)`, `text`, `ntext`, `binary(n)`, `varbinary(n)`, `image`, `date`, `time(p)`, `datetime`, `datetime2(p)`, `smalldatetime`, `datetimeoffset(p)`, `uniqueidentifier`, `xml`, `sql_variant` and `rowversion` (`timestamp`). A `(max)` size is written with `sql()`: `type = sql("nvarchar(max)")`. Defaults are named `DF_<table>_<column>`; changing one drops the live default constraint, whatever its name, and adds the new one. String defaults on `nchar`/`nvarchar`/`ntext` columns are written as `N'...'`.

`sqlglot schema inspect --hcl` writes the HCL of tables a database already has, and `ExportHCL` in `migrate/sqlserver` (read from a database by `dialect/sqlserver.ExportHCL`) does the same from a `migrate.Schema`. It refuses, naming the table, the member and the attribute, what this HCL cannot declare (ROWGUIDCOL, index fill factor and the other index options, NOT FOR REPLICATION, a foreign key to a table outside the export), unless `OmitUnsupported` leaves it out with one comment line each.

### Scoped inspection

An OIPA-sized database holds thousands of objects, so migrate inspects only the tables and routines the bundle names. Undeclared objects are never read, and so never changed. Inside a declared table that does not say `partial = true`, columns, indexes, keys, foreign keys and checks are reconciled to the declaration: an undeclared index, key, foreign key or check is dropped, and an undeclared column is left in place and reported on every run (`PendingSQLServer.Warnings`), because the unreviewed apply never drops a column and SQL Server bundles do not support `WithDrops`. A table marked `partial = true` keeps everything it does not name, so tuning indexes added by a DBA survive. `sqlglot schema inspect --hcl --columns` writes the attribute for the tables it declares in part. An apply that finds nothing to change runs no DDL. Every apply holds a session `sp_getapplock` named after `WithName` (one-minute wait), so concurrent applies of one bundle serialize.

### The schema step is a reviewed artifact

The tables and routines of a bundle are planned together, in one declared-scope batch, by the shared schema engine (`migrate/engine`, dialect `sqlserver`): `PlanSchema(ctx, db, fsys, opts...)` returns that `engine.Artifact` without changing anything, and `Apply` and `PendingSQLServer` embed it as `bundle.schema` of the plan file (version 3). Dependents of a changed column are dropped and re-created around it, and the artifact lists each forced `rebuild` with its cause, the data guards (a `varchar(36)` column becoming `uniqueidentifier` is refused while a value is not a GUID) and, under `preserved`, the drops it left out because their table is `partial` or nothing declares the object. The reviewed plan (`PlanSchema`) carries the drops of a complete table's undeclared members for acknowledgement; the unreviewed apply runs the plan without the column drops and reports them. The schema step runs between the pre and post scripts, one transaction per unit, with a 15 second lock timeout (`WithSchemaLockTimeout` on `scripts/sqlserver.Apply` changes it). Pre scripts that ran before a failing unit stay committed and recorded. A database that moved since the plan, or whose capabilities changed, makes the plan file stale (`*StalePlanError`); a unit that already committed is skipped when the plan file is applied again. A version 2 plan file without a schema step still applies; one with schema statements is refused and must be planned again.

### Scripts are sqlcmd files

Every other `.sql` file under `WithDir` (outside the routine directory) is a hash-gated script with the same `-- phase:`, `-- dependsOn:`, `-- runs: always` and `-- transaction:` headers as on PostgreSQL. It is plain T-SQL that runs unchanged with `sqlcmd -i` or in SSMS: migrate splits it at `GO` on its own line (never inside a string or comment) and sends each batch in turn. sqlcmd commands (`:setvar`, `:r`, `:on error`, `!!`) and `$(var)` scripting variables, which sqlcmd substitutes even inside strings, are refused, so a file never means something different here than in sqlcmd. `pre` scripts run before the table and routine reconcile, `post` scripts after, all under the bundle's `sp_getapplock`. A transactional script runs every batch and records its SHA-256 in `dbo.sqlglot_migrations` (created on first use) in one transaction, the record appended to its last batch unless that batch defines a module or may end early, under `SET LOCK_TIMEOUT 15000`; deadlocks (1205) and lock timeouts (1222) are retried. Apply plans the bundle into a `sqlserver.PlanFile` and runs exactly that file, refusing it as stale when the target moved during the apply. `PendingSQLServer` reports what an Apply would do without executing anything: the reconcile statements, each script it would run with why (`new`, `changed`, `dependency` or `always`), and the plan file itself (`Plan`).

### Merging ledger scopes

The script ledger in `dbo.sqlglot_migrations` is kept per scope (the bundle's `WithName`, or `scripts/sqlserver.Options.Scope`), so two bundles on one database never see each other's runs. A caller that wants several scopes to count as one, for example a database that received the same scripts from different repositories under one scope each, sets `Options.AbsorbScopes` to accept those scopes. Plan then reads the newest row of each path across `Scope` and the accepted scopes (by `updated_at`, then hash), so a script whose body differs from what ran last on the database is re-run whichever scope recorded that run. The plan file lists the scopes in `absorbed`, and its stale check covers their rows. Apply, under the scope's migration lock and in one transaction, keeps the newest row of each path, re-keys it and the scopes' attempts to `Scope`, and drops the absorbed scopes' observation snapshots. Later plans find nothing left to absorb.

### Compatibility level 100

Generated DDL and the catalog queries avoid syntax newer than compatibility level 100 (no `STRING_AGG`, `OPENJSON` or `DROP ... IF EXISTS`). `CREATE OR ALTER` depends on the engine version (2016 SP1+), not the database's compatibility level.

### Refused on SQL Server

These fail with an error instead of being ignored:

- sqlcmd commands in scripts (see above);
- `WithSchema` other than `dbo` and `WithDrops`;
- `role` and `permission` blocks;
- `view`, `trigger`, `sequence`, `function` and `procedure` HCL blocks, computed columns, user-defined and alias types (including `sysname`), and any unknown column, index or table attribute;
- declared tables that the database has partitioned or carries triggers on, and IDENTITY changes on an existing column.
