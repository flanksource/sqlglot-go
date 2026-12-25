Plan, review, and apply a database migration, terraform-style. `plan` compares the desired state with the target, writes a plan file and prints what will change. `review` reads a plan file offline. `apply` runs a plan file, refusing it when the target changed since the plan.

## Plan, review, and apply a schema bundle

```sh
sqlglot migrate plan --dsn connection://inventory --bundle ./db
sqlglot migrate review .sqlglot-go/plan.json
sqlglot migrate apply --dsn connection://inventory .sqlglot-go/plan.json
```

`plan` writes the plan file to `--out`, `.sqlglot-go/plan.json` by default, prints a summary of what will change to stderr and the structured plan to stdout. Review the SQL, any destructive changes, the checks that run first, and warnings. Every dialect writes the same schema artifact (version 2). Bundle plans wrap it under `artifact`, beside the `sources` and `warnings` they were planned from, and SQL Server bundles with scripts put their plan file under `scriptPlan`. Plans from `--desired` and `--csv-root` put the artifact at the top level.

A schema artifact lists its `changes`, with each forced rebuild (an index, key, check, default, statistic or view dropped and re-created around a change that touches its columns) named by its own change whose `cause` is the change that forced it. It lists the `units` it runs, one transaction each, with the `preconditions` each checks against the data before it changes anything: a query that must return no row, such as a text column that holds a value which is not a GUID before it becomes `uniqueidentifier`. Its `scope` is `complete`, where everything the desired state omits is dropped, or `declared`, where only the declared objects are managed and the drops of the rest are listed under `preserved` and never run. In either scope a table declaration is complete unless its block says `partial = true`: a complete table loses the columns, indexes, keys and checks it omits (each drop destructive and acknowledged), and a partial table keeps them, listing the drops under `preserved`.

The plan file carries its own hash, which guards only its integrity: there is no separate approval. Repeat `--ack` once per destructive change of a schema or CSV plan, quoting each complete ID as a single shell argument. The IDs are listed in the plan's `acks`: for a schema plan each is a change ID, the JSON array `["drop","column","main","items","omitted"]` of action, kind, schema, name and member. A forced rebuild is never acknowledged by itself, its cause is. A SQL Server script plan shows its destructive schema statements in the summary, and applying the file is their acknowledgement.

`--lock-timeout` accepts positive durations and defaults to `5s`. Apply runs the units in order, each in its own transaction where the database has transactional DDL. A unit whose changes are already present is skipped and reported `already-applied`, so an apply that stopped halfway resumes where it stopped. A failed precondition names the check and rolls back its unit. If the target changed since the plan, `apply` fails naming what moved (`drifted from the artifact baseline`, or `plan is stale` for a script plan) and runs nothing: run `migrate plan` again.

Apply errors identify the affected schema object or SQL script file and show the database error or failed check.

A plan file written by an older version of sqlglot (a SQL Server artifact of version 1, or a PostgreSQL or SQLite artifact with HCL snapshots) is refused by `review` and `apply` with an error that says it must be re-planned. Plans are never converted: plan again against the live schema.

## Plan and apply in one command

Run `migrate apply -y` (`--yes`) with the source and target arguments you would pass to `migrate plan`. SQLGlot plans in memory and applies the result immediately, acknowledging all planned destructive changes. Apply still checks the observed inputs and target state before executing the plan. Use the saved-plan flow above when you want to inspect or retain the plan before applying it.

```sh
sqlglot migrate apply -y --dsn connection://inventory --bundle ./db
```

## Migration sources

Set `--dsn` to a connection string, SQLite file path, or `connection://NAME`. The default schemas are `public` on PostgreSQL, `main` on SQLite, and `dbo` on SQL Server. Choose one source.

- `--desired FILE` takes Atlas HCL in the target dialect or a complete schema snapshot. This input plans in complete scope, so every omission becomes a drop that must be acknowledged. SQL Server HCL declares tables only; a snapshot also carries its modules, sequences and table types.
- `--bundle DIR` loads HCL recursively as one declaration. Bundles preserve omitted tables by default. Omitted columns, indexes, keys and checks of a complete table are destructive drops to acknowledge. A table marked `partial = true` keeps every member it omits. On PostgreSQL, `--allow-drops` now drops only omitted tables and enums last owned by this bundle. Use `--complete-schema` for the previous behavior, which drops even unrecorded tables and enums and those owned by other bundles. On SQLite, `--allow-drops` still removes all omitted user tables.
- `--csv-root DIR` plans a SQL Server import from CSV files and `*.csv.yaml` mappings.

To derive the desired schema from another database of the same dialect, export a complete snapshot and plan against the target. Objects the inspector cannot read faithfully are left out of the snapshot and listed under `refusals`; planning fails when a change would touch one.

```sh
sqlglot schema inspect --dsn connection://warehouse-reference --snapshot > ./desired.json
sqlglot migrate plan --dsn connection://warehouse-target --desired ./desired.json --out ./reviewed.json
```

## Project source mappings

Place `.sqlglot-go.yaml` in the project directory. With no explicit source, `migrate plan` checks the current directory first and then the Git root. `migrate plan DIR` and `migrate plan --bundle DIR` use the configuration in that directory.

```yaml
version: 1
connections:
  dev: 'connection://inventory-dev'
  local: './inventory.db'
mappings:
  - match: 'schema/**/*.hcl'
  - match: 'migrations/**/*.sql'
    labels: {component: [billing]}
  - match: 'legacy/baseline.txt'
    transform: '{"hcl": file.content, "id": "schema/baseline.hcl"}'
ignore:
  - 'migrations/archive/**'
```

Run `sqlglot migrate plan --target dev` to use the configured sources and the `dev` connection. `--target` accepts an alias and is mutually exclusive with `--dsn`. Aliases can use existing `connection://` references or database DSNs. Relative SQLite paths such as `./inventory.db` resolve beside the project configuration.

Only matched files enter the bundle. Globs use case-sensitive, project-relative paths. An explicit `kind` overrides `.hcl` or `.sql` extension inference. For other extensions, the transform can determine the kind from its `sql` or `hcl` result key.

A `transform` is a gomplate CEL expression with `file.path` and `file.content`. It returns `sqlRef`, `sql` or `hcl` and can also set `id`, `labels`, and the SQL `name` and `phase`. An HCL ID is its logical `.hcl` path. A SQL ID is its migration key. Labels are named lists of strings included in structured plan output. A transform can replace a rule's label, and an empty list removes it.

For XML descriptors, `xmlpath(xml, selector)` requires one matching node and returns its text or attribute value. Use `{"sqlRef": xmlpath(file.content, "/root/entry[@name='SQLDATA']/@file"), "id": xmlpath(file.content, "/root/entry[@name='SQLSCRIPTGUID']").trim().lower()}` to reference a companion file relative to the descriptor. Ignore rules apply to both files. Apply verifies the SHA-256 of every referenced file in the project. Use `--sql-root` to resolve a saved plan against another checkout.

## HCL bundles

PostgreSQL bundles declare `public` and remap it to the existing schema selected with `--schema`. SQLite projects supported PostgreSQL-shaped HCL to `main`. SQL Server uses its own HCL types and declares `dbo`.

Save this example as `db/schema.hcl` for PostgreSQL or SQLite.

```hcl
schema "public" {}

table "items" {
  schema = schema.public
  column "id" {
    type = integer
    null = false
  }
  primary_key {
    columns = [column.id]
  }
}
```

Pass values for declared HCL variables with repeatable `--var 'NAME=HCL_LITERAL'` flags. For SQL Server, `--routines routines` loads one procedure or function per file from the bundle's `routines` directory. Name each file after its routine. The planner compares parsed definitions with the live definitions. Declared routines can be part of an executable schema artifact.

For PostgreSQL, `--bundle ./db --definitions definitions` treats `.sql` files under `db/definitions` as desired state. Use `CREATE [OR REPLACE] FUNCTION`, `VIEW` or `TRIGGER`, `CREATE CONSTRAINT TRIGGER`, and `COMMENT ON` for those objects. Qualify functions, views and trigger targets with the managed schema. Keep all `GRANT` and `REVOKE` statements for each declared function signature in one file, in order (for example, `REVOKE ALL ON FUNCTION public.lookup(integer) FROM PUBLIC;`). Only `EXECUTE` or `ALL` is supported. Removing only permission statements leaves existing grants alone. SQL files elsewhere remain scripts.

Give each bundle sharing a PostgreSQL schema a distinct, stable `--bundle-name` (default `default`). The first apply records the bundle's SQL and HCL definitions, tables and enums. Removing a view, function overload or trigger then plans a drop without `--allow-drops`, unless another bundle still owns it. Review the live definition before acknowledging the drop. If you omit `--definitions` or the directory is missing or empty, removing recorded SQL definitions requires `--allow-empty-definitions`. Moving them to HCL needs no override. If ownership changes after planning, run `migrate plan` again.

If the bundle has recorded tables or enums, it must include an `.hcl` file even with `--allow-empty-definitions` or `--complete-schema`. To remove them all, keep a file containing only `schema "public" {}` and use `--allow-drops`. If another bundle owns a trigger on a table, `--allow-drops` blocks the table drop. `--complete-schema` warns and allows it.

## SQL script headers

Put directives in leading `--` comment lines. PostgreSQL and SQL Server can preview script bundles. SQL Server scripts accept `GO` batch separators and reject SQLCMD commands and variables. A SQL Server script with no executable statements appears as skipped with a planning warning.

For a PostgreSQL example, save `db/010_items_view.sql` alongside the HCL file.

```sql
CREATE OR REPLACE VIEW item_labels AS
SELECT id FROM items;
```

Save its dependent view as `db/020_item_report.sql`.

```sql
-- phase: post
-- dependsOn: 010_items_view.sql
-- transaction: true
CREATE OR REPLACE VIEW item_report AS
SELECT id FROM item_labels;
```

- `phase` marks the script as `pre` or `post` schema reconciliation. The default is `post`.
- `dependsOn` accepts comma-separated paths relative to the bundle. A changed prerequisite makes its dependents pending, including indirect dependents. A `pre` script cannot depend on a `post` script.
- `runs: always` marks the script as pending every time. An unchanged prerequisite marked `always` leaves declared dependents up to date on that basis alone.
- `transaction` declares whether the script should run in a transaction. The default is `true`.

## Parsed dependency invalidation

The CLI preview reports each script's phase, classification (`ddl`, `dml`, `mixed`, or `unknown`), and parse diagnostics. Planning uses the current target state and skips execution of script bodies. A `pre` script classified as `ddl`, `mixed`, or `unknown` produces a warning.

A SQL Server bundle records its pre scripts, schema changes and post scripts under `scriptPlan`. The summary lists `+ run` for new scripts, `~ re-run` with the reason, `! blocked` with the blocker and `? effects unknown` when analysis is incomplete. For `read-changed`, planning shows the query and both answers. Version 6 saves the changed results by query key and fingerprints all dependency reads. Offline review shows those keys and results. Apply rebuilds script analysis from the verified source and checks ledger rows, observed inputs, read results and execution decisions before writing. After a script with unknown effects it re-plans and stops if another script becomes blocked. A write during apply cannot select another script.

PostgreSQL phased SQL scripts and `role` or `permission` declarations produce advisory previews. `migrate apply` requires an executable schema, CSV or script plan.

For SQL Server deployments with an application step between migration stages, define the named stages in `.sqlglot-go.yaml`. Each stage selects sources by label and can reconcile its selected HCL after its scripts run. Plan a later stage against the resulting database. It requires its declared prerequisites from other stages to be current. Review and acknowledge destructive HCL changes with `--ack`.

```sh
sqlglot migrate plan --dsn connection://inventory --bundle ./db --stage prepare-release --out prepare.json
sqlglot migrate apply --dsn connection://inventory prepare.json
# Deploy the application.
sqlglot migrate plan --dsn connection://inventory --bundle ./db --stage finalize-release --out finalize.json
sqlglot migrate apply --dsn connection://inventory finalize.json
```

For a pipeline, run `sqlglot migrate apply -y --target dev --stage prepare-release` from the project directory. The project can also define a shared ledger, import checksums from an existing history table, and render mapped SQL templates. Supply template values as repeatable `--param NAME=VALUE` arguments. Named stage plans apply explicit label selectors in addition to the project's default selection.

## SQL Server CSV imports

Set `csvRoot` in `.sqlglot-go.yaml` to locate CSV files relative to the project configuration.

```yaml
version: 1
connections:
  dev: 'connection://inventory-dev'
csvRoot: data
```

```sh
sqlglot migrate apply -y --target dev
```

In a project with named stages, this command selects CSV and `--stage NAME` selects the SQL and HCL for that stage. A project with SQL or HCL mappings and no named stages uses those mappings by default. Use `--csv-phase` or `--layer` to select CSV there. `--csv-root` overrides the configured directory. Applying a saved CSV plan can also use `csvRoot`.

### Map CSV files with YAML

Place `AS.csv.yaml` at the CSV root. This example maps `ItemLabel.csv`, `ItemLabel_ZA.csv`, and overlays such as `overrides/qa/ItemLabel_ZA.csv` to the existing `dbo.ItemLabel` table. Use UTF-8 CSV with a header such as `ID~Label` and data rows such as `1~Notebook`.

```yaml
version: 1
defaults:
  schema: dbo
  tablePattern: '^(?:.*/)?(?P<table>ItemLabel)(_[A-Z]{2})?\.csv$'
  delimiter: '~'
layers:
  country:
    values: [ZA, KE]
    match: ['**/*_${value}.csv']
    valuePattern: '[A-Z]{2}'
  env:
    values: [dev, qa]
    match: ['overrides/${value}/**/*.csv']
tables:
  dbo.ItemLabel:
    key: [ID]
    phase: post-rules
```

- `defaults.tablePattern` matches paths relative to the CSV root and must have one named capture, `table`. `defaults.schema` supplies the inferred table's schema and defaults to the target schema. `tables.<schema.table>.sources` can list relative paths or globs for explicit routing. Plans report unmapped paths in `unmatched`.
- Use a sidecar such as `status.csv.yaml` beside `status.csv` with `version: 1` and `table: dbo.ItemStatus` to map a single file. File settings override table settings, which override `defaults`.
- `key` lists the columns used to match existing rows and defaults to the target table's primary key. Include those columns in every CSV header. `delimiter` defaults to `,`. `ignoreColumns` skips named CSV columns.
- The default `lenient` dialect permits quoted spans inside fields and applies blank and NULL rules after decoding. Set `dialect: standard` for strict quoting and to preserve quoted empty strings and NULL tokens as text.
- `values.blank` accepts `empty-string` (the default), `sql-null`, or `error`. The default NULL token is `\N`. Use `values.nullTokens`, `values.nullTokenCase` (`sensitive` or `insensitive`), and `values.columns.<column>` to customize decoding.
- `delete: explicit` is the default. Set `$delete` to `true` on a row to delete its exact key. `delete: disabled` rejects delete rows. Table-level `delete: snapshot` deletes target keys absent from the selected dataset. List exactly the untagged base CSVs in `snapshotFiles` and retain at least one effective row to insert or update.
- Table-level `delete: snapshot-if-base` uses snapshot deletion when the declared base files are selected. A selection containing only tagged overlays uses explicit deletes and preserves omitted keys. A partial or unexpected base selection fails planning.
- Table-level `filter` is a T-SQL predicate over unqualified target columns. Comparisons, updates, and deletions use that row scope, including snapshot deletions. CSV upserts must supply the referenced columns and satisfy the predicate. A table's `export` settings describe how it is exported and can share this mapping with migrations.

### Layer and phase selection

Use repeatable `--layer NAME=FILTER` with a name declared under `layers`. Each `match` pattern captures `${value}` from a relative path. `values` lists permitted tags and `valuePattern` constrains their spelling. With neither a CLI filter nor a configured `defaultFilter`, a layer includes every value and untagged files. A file must pass every layer. `none` selects untagged files, `*` selects all values, and `!value` excludes a value. Commas combine selections in a layer. For the same key, an overlay supersedes a row when it matches all of that row's tags and adds at least one more. Duplicate rows with identical tags or competing overlays without a single most specific row fail planning.

`--csv-phase pre-rules` or `--csv-phase post-rules` selects CSV tables assigned to that phase in YAML. A table's selected files must agree on `phase`, which defaults to `pre-rules`. Omit the flag to include both phases in order, `pre-rules` then `post-rules`. To run rule deployment between them, plan and apply each phase separately around your rule deployment step. Pass the same phase to `apply` that you used for `plan`.

Set `rollbackOptions.scope` in the root `AS.csv.yaml`. The default `phase` commits each phase in one transaction. Use `table` to roll back a table when SQL Server rejects its writes and still commit successful tables in the same phase. A partial failure reports the committed tables and exits nonzero. Review a new plan before retrying. Both modes require the same review of any deletes.

### Review and apply

Review which files were selected, the per-table counts, and any planned deletes.

```sh
sqlglot migrate plan --dsn connection://warehouse-target --csv-root ./data \
  --layer 'country=none,ZA' --layer 'env=!dev' --csv-phase post-rules --out ./csv-review.json
sqlglot migrate review ./csv-review.json
```

Apply with the same CSV root, filters, and phase. Apply revalidates the sources and target data. For each table with deletes, acknowledge `csv-delete:<schema.table>:<count>:<deleteHash>` using the sum of `explicitDeletes` and `snapshotDeletes` and the table's `deleteHash`.

For the example above, after confirming the review shows zero deletes, run the following command.

```sh
sqlglot migrate apply --dsn connection://warehouse-target --csv-root ./data \
  --layer 'country=none,ZA' --layer 'env=!dev' --csv-phase post-rules ./csv-review.json
```

To deploy CSV data directly, including any deletes allowed by the mapping, use the same selection with `-y`.

```sh
sqlglot migrate apply -y --dsn connection://warehouse-target --csv-root ./data \
  --layer 'country=none,ZA' --layer 'env=!dev' --csv-phase post-rules
```
