---
title: Project YAML reference
description: Configure migration sources, transforms, labels, and target aliases in .sqlglot-go.yaml.
---

# Project YAML reference

Place `.sqlglot-go.yaml` in a migration project. Use it to select HCL and SQL sources and give your database targets stable names. Use [CSV mapping YAML](./csv-yaml) for CSV imports.

## Complete example

```yaml
version: 1
connections:
  dev: 'connection://inventory/inventory-sqlserver'
  local: './inventory.db'
mappings:
  - match: 'schema/**/*.hcl'
  - match: 'scripts/**/*.sql'
    labels:
      component: [inventory]
  - match: 'descriptors/**/*.xml'
    kind: sql
    transform: >-
      {"sqlRef": xmlpath(file.content, "/migration/@script"),
       "id": xmlpath(file.content, "/migration/@id").trim().lower(),
       "phase": "post"}
ignore:
  - 'scripts/archive/**'
```

The descriptor rule reads a file such as `descriptors/labels.xml` containing `<migration id="seed-labels" script="labels.sql"/>`. Keep `labels.sql` beside the XML file and outside the direct `scripts/**/*.sql` match. Its ledger ID is `seed-labels`. `dev` uses a [saved SQL Server connection](../connections); `local` is an example alias for projects with SQLite-compatible sources.

```sh
sqlglot migrate plan --target dev --out ./reviewed.json
sqlglot migrate review ./reviewed.json
sqlglot migrate apply --target dev ./reviewed.json
```

## Root fields

| Field | Type | Rule |
| --- | --- | --- |
| `version` | Integer | Required. Must be `1`. |
| `connections` | Map of alias to string | Each value is a nonempty DSN, SQLite `.db` path, or `connection://` reference. Alias names start with an ASCII letter or digit and may continue with letters, digits, `_`, `.`, or `-`. |
| `mappings` | List of mapping rules | Selects the HCL and SQL sources. With mappings configured, only matched files enter the bundle. |
| `csvRoot` | Directory path | Locates CSV files relative to `.sqlglot-go.yaml`. Supports `.` for the project directory. |
| `ignore` | List of globs | Excludes matching files and directories, including companion files read by transforms. |

Use one YAML document. Unknown keys fail validation. Set at least one mapping, connection, or CSV root. `--target` is mutually exclusive with `--dsn`. Relative SQLite `.db` paths in an alias are resolved beside this YAML file. `connection://` aliases use the normal saved connection layers.

Without a source argument, `migrate plan` searches the working directory first and the Git root second. `migrate plan DIR` and `migrate plan --bundle DIR` look for the file in `DIR`. An explicit `--desired` or `--csv-root` selects its own source, and can use `--target` for the database.

With `csvRoot`, a CSV-only project or a project with named stages can run `sqlglot migrate apply -y --target dev` to apply CSV. `--stage NAME` selects a named SQL and HCL stage. A project with SQL or HCL mappings and no named stages uses those mappings by default and accepts `--csv-phase` or `--layer` to select CSV. `--csv-root` overrides the YAML directory. Keep `AS.csv.yaml` and any per-file mappings inside the CSV root.

On SQL Server, define each deployment stage under `stages` and select it with `migrate plan --stage NAME`. Each stage accepts `select` label selectors and `schema: true` to reconcile its selected HCL after running its scripts. Stages share the configured `ledger` scope. Optional named `groups` list stages in the order a deployment caller runs them. An explicit `--label '?country=MW'` adds a filter that keeps shared sources and sources labelled `MW`.

Set `history` to import exact source matches from an existing SQL Server checksum table. Supply its schema-qualified `table`, checksum `column`, `algorithm` (`sha1` or `sha256`), and optional `select` labels. SQLGlot uses a matching checksum only when it has no native record of the script.

Set `always: true` on a SQL mapping to run it every time its stage applies. A mapping with `template: true` takes values from repeatable `--param NAME=VALUE` arguments. Use `{{.NAME}}` as a SQL expression. SQLGlot renders each value as a quoted string literal in the reviewed artifact. Supply values for mapped templates when planning a stage. The optional `requireMapped` globs name source files a mapping or transform must account for, and `rejectHeaders` lists unsupported leading SQL comment prefixes.

The [OIPA example](https://github.com/flanksource/sqlglot-go/tree/main/examples/oipa-deployment) defines the native stages, legacy mappings, and deployment metadata SQL. Carry the checkout's existing `ignore` entries, including ignored companion files, when adopting it.

## Mapping fields

| Field | Type | Rule |
| --- | --- | --- |
| `match` | Glob | Required. Match a case-sensitive, project-relative path using `/`; `**` spans directories. |
| `kind` | `hcl` or `sql` | Optional. Defaults to the `.hcl` or `.sql` extension, or to the transform result for another extension. |
| `labels` | Map of name to string list | Optional metadata shown in the structured plan and script review. Label names and list entries must be nonempty. |
| `transform` | CEL expression | Optional source conversion and metadata projection. It receives `file.path` and `file.content`. |

Hidden files and directories are skipped during discovery. A file can match at most one mapping, and every selected source needs a unique ID and bundle path. By default the ID is the matched path normalized to the source extension. Planning fails if configured mappings select no sources.

## Transform result

Version 6 SQL Server execution plans store each script once in `bundle.scripts`. The planning preview shows the dependency queries and results. The saved file records the order and selection, fingerprints of the reads and answers, and changed results by query key. Use `sqlglot migrate review plan.json` to inspect those decisions offline. Apply rebuilds the analysis from verified SQL and checks the decisions and fingerprints under the migration lock before writing.

Return a map with exactly one content field, `sqlRef`, `sql` or `hcl`. Its kind must agree with any explicit or inferred kind.

SQL Server plans store a project-relative path and SHA-256 for direct SQL files and `sqlRef` companions. Apply reads every referenced file and verifies its exact bytes before executing any script. Run `sqlglot migrate apply plan.json --target dev` from the project or pass `--sql-root ./checkout` with a saved plan. A missing or changed file requires restoring the reviewed bytes or planning again. Generated SQL and rendered templates stay inline.

| Key | Type | Rule |
| --- | --- | --- |
| `sql` | String | SQL text to plan. |
| `sqlRef` | String | Path to a SQL body relative to the descriptor directory. The project ignore rules apply. |
| `hcl` | String | HCL declaration to plan. |
| `id` | String | Optional stable source ID. For HCL it must be a project-relative `.hcl` path. For SQL it is the ledger ID and the name other scripts use in `dependsOn`. |
| `name` | String | Optional SQL display name. Defaults to the ID and determines the order of ready scripts within a phase. |
| `phase` | `pre` or `post` | Optional SQL phase. If the SQL also declares `-- phase:`, the two values must agree. |
| `labels` | Map of name to string list | Overrides individual mapping labels. An empty list removes the label. |

`read(path)` reads a regular file relative to the matched source's directory. Use a relative path within the project. If that companion matches an ignore rule, the mapping is skipped. `xmlpath(xml, selector)` returns the text or attribute value from exactly one XPath match. Zero or multiple matches fail the plan.
