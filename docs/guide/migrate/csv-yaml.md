---
title: CSV mapping YAML reference
description: Reference for AS.csv.yaml, per-file sidecars, row keys, value decoding, layers, and delete modes.
---

# CSV mapping YAML reference

CSV migrations target existing SQL Server tables. Pass a directory to `--csv-root`. Put the optional `AS.csv.yaml` at its root and file-specific settings in `NAME.csv.yaml` beside `NAME.csv`. Each YAML file uses a single document with `version: 1`. The loader validates these mappings before reading CSV data. Unknown keys, nested root configs, and sidecars without a corresponding CSV fail validation. Paths below are relative to the CSV root and use `/`.

In a Git checkout, discovery includes tracked and unignored files. A CSV or YAML file can be a symbolic link to a regular file within its Git checkout, or within the CSV root when there is no checkout. Discovery walks real directories and treats directory links as individual entries.

## Root config and routing

```yaml
version: 1
defaults:
  schema: dbo
  tablePattern: '^(?:.*/)?(?P<table>ItemLabel)(_[A-Z]{2})?\.csv$'
  delimiter: '~'
  values:
    blank: empty-string
    nullTokens: ['\N']
    nullTokenCase: sensitive
tables:
  dbo.ItemLabel:
    key: [ID]
    phase: post-rules
  dbo.ItemStatus:
    sources: ['status.csv']
    delimiter: ','
    ignoreColumns: [SourceNote]
    delete: disabled
    values:
      columns:
        Comment:
          blank: sql-null
layers:
  country:
    values: [ZA, KE]
    match: ['**/*_${value}.csv']
    valuePattern: '[A-Z]{2}'
  env:
    values: [dev, qa]
    match: ['overrides/${value}/**/*.csv']
```

In this example `ItemLabel.csv`, `ItemLabel_ZA.csv`, and `overrides/qa/ItemLabel_ZA.csv` all route to `dbo.ItemLabel`. Give those files the same `ID~Label` header. `status.csv` routes to `dbo.ItemStatus` and uses commas.

| Root field | Meaning |
| --- | --- |
| `version` | Required integer `1`. |
| `rollbackOptions.scope` | `phase` by default. Set `table` to use one transaction per table. |
| `defaults` | Shared [file settings](#file-settings), plus `schema` and `tablePattern` for inferred routing. |
| `defaults.schema` | Schema for inferred tables. Defaults to the selected target schema, normally `dbo`. |
| `defaults.tablePattern` | Optional Go regular expression matching the entire root-relative CSV path. It must contain exactly one named capture, `(?P<table>...)`. The captured identifier becomes the table name. |
| `tables` | Map keyed by qualified table name, such as `dbo.ItemLabel`. Each entry can set file options, `sources`, and `snapshotFiles`. |
| `tables.<schema.table>.sources` | List of explicit source paths or globs. `**` can match nested directories. A match in more than one table is an error. |
| `tables.<schema.table>.snapshotFiles` | Exact untagged base CSV paths for `delete: snapshot` and `delete: snapshot-if-base`. Both modes require these paths. Globs are rejected. |
| `layers` | Map of named [file selection layers](#layers-and-filters). |
| `transformers` | Map of named [exec transformers](#exec-transformers) that generate CSV files at plan and apply time. |

Explicit `sources` and a sidecar `table` can route the same file when they agree. The regex is used when neither gives a target. Unmapped CSV paths appear in the review's `unmatched` list. A sidecar can omit `table` if the root config already routes its CSV to a table.

## File settings

Defaults apply first, table settings next, then sidecar settings. The root config is optional when each file has its own sidecar. A sidecar accepts `version`, `table`, and every field in the table below. For example, `labels.csv.yaml` could contain:

```yaml
version: 1
table: dbo.ItemLabel
key: [ID]
delimiter: ','
```

| Setting | Default | Accepted values and behavior |
| --- | --- | --- |
| `key` | Table primary key | An ordered list of existing key columns. Each file header must include them. Key cells must be nonempty and non-NULL. A table without a primary key requires an explicit key. |
| `delimiter` | `,` | A single CSV separator character, for example `~`, `;`, or `"\t"`. |
| `dialect` | `lenient` | Allows quoted spans inside fields. Set `standard` for strict CSV quoting. Applies with the configured delimiter. |
| `ignoreColumns` | Empty list | Header names to ignore, matched case-insensitively. Key columns and `$delete` must remain usable. |
| `phase` | `pre-rules` | `pre-rules` or `post-rules`. All selected files for one table must agree. |
| `delete` | `explicit` | `disabled`, `explicit`, `snapshot`, or `snapshot-if-base`. Set snapshot policies only on a table. |
| `values` | See below | Rules for decoding blank and NULL values, with optional column overrides. |

The CSV must be UTF-8. A UTF-8 byte-order mark is accepted. The first record is a header. Headers are trimmed and matched without case. Repeated, empty, unknown, or unwritable column names fail validation unless the column is explicitly ignored where allowed. Files for a table must share its ordered key, phase, and snapshot mode. A data row may omit a field by omitting that column from the file's header. The SQL Server target handles conversion to the destination types. Use `0x`-prefixed hex for binary values, a 36-character UUID for `uniqueidentifier`, and `0`, `1`, `true`, or `false` for `bit`.

### Value decoding

| Field | Default | Meaning |
| --- | --- | --- |
| `values.blank` | `empty-string` | Decode a blank field as `empty-string` or `sql-null`, or reject it with `error`. In `standard` mode this rule applies to unquoted fields only. |
| `values.nullTokens` | `['\N']` | Tokens representing SQL `NULL`. Use `[]` to clear inherited tokens. In `standard` mode this rule applies to unquoted fields only. |
| `values.nullTokenCase` | `sensitive` | `sensitive` or `insensitive`. |
| `values.columns.<column>` | Inherited | Overrides `blank`, `nullTokens`, or `nullTokenCase` for one target column. Column settings cannot nest. |

In the default `lenient` dialect, double quotes can open or close a quoted span anywhere in a field. A doubled double quote inside that span becomes a literal double quote. The reader strips quote markers and trims leading and trailing characters through `U+0020` before applying the configured blank and NULL rules. For example, `Option "Fee waived"` decodes as `Option Fee waived`. An unterminated quoted span fails with its starting line number.

With `dialect: standard`, quoted cells keep their text. For example, `"\N"` is literal text and `""` is an empty string even when the blank rule is `sql-null`. Only character columns accept empty strings as values.

## Layers and filters

| Layer field | Meaning |
| --- | --- |
| `values` | Required nonempty list of allowed tags. `none` is reserved for paths without a match. |
| `match` | Required nonempty list of root-relative patterns. Each has one `${value}` capture. `*` and `?` match within one path segment, and `**/` matches zero or more directory levels. |
| `valuePattern` | Optional full-match Go regular expression for tag spelling. Default `[A-Za-z0-9][A-Za-z0-9_-]*`. |
| `defaultFilter` | Optional selection expression for this layer. Defaults to `*`, which selects all tags and untagged files. |

Override a filter with repeatable `--layer NAME=FILTER`. A file must pass every layer. A filter can include `none`, specific tags, or `*` for all tags and untagged files. Commas combine terms. `!TAG` excludes a tag. With only exclusions, selection starts with all values. Unknown values and conflicting tags fail planning.

For the example above, `--layer 'country=none,ZA' --layer 'env=none,qa'` includes the base files, the ZA files, and the QA overlays. For a shared key, the most specific row wins when its tags include all the other row's non-base tags and at least one additional tag. Identical tag sets and competing overlays without one most specific row are errors.

## Exec transformers

A transformer is a command that turns non-CSV source files into CSV files. Use one when a table's desired state is defined in another format, such as XML, and you want the whole table managed with snapshot deletes. The loader runs each transformer once per plan and once per apply. The generated files then join the CSV tree under the transformer's `output` directory and are routed like any other CSV file.

```yaml
version: 1
transformers:
  auth:
    command: [oipa-cli, auth, csv]
    inputs: ['rules/**/Auth*.xml']
    output: generated/auth
    timeout: 5m
    options:
      environment: qa
tables:
  dbo.AsAuthCompany:
    sources: [generated/auth/AsAuthCompany.csv]
    phase: post-rules
    delete: snapshot
    snapshotFiles: [generated/auth/AsAuthCompany.csv]
```

| Transformer field | Meaning |
| --- | --- |
| `command` | Required argument list. It runs without a shell, from the CSV root, and is resolved on the `PATH` of the process that plans or applies the migration. For a deployment that runs on a server, that is the server's `PATH`. A command that is not found fails the load. |
| `inputs` | Root-relative globs for the source files the command reads. Matches must be regular files visible to Git. Their contents are part of the plan fingerprint. |
| `output` | Required root-relative directory under which the generated files appear. It must not contain any file on disk, and it must not overlap another transformer's output. |
| `timeout` | Go duration. Defaults to `5m`. |
| `phase` | Optional `pre-rules` or `post-rules`. Planning or applying the other phase skips the transformer, so a `post-rules` transformer can read rows the rules deployment creates. Without a selected phase it always runs. |
| `options` | String map passed through unchanged. An application that embeds sqlglot-go can add run-time options, which override these, through `csvdata.Options.TransformOptions`. |

The command receives one environment variable, `SQLGLOT_OPTIONS_FILE`. It holds the absolute path of a JSON request, which is readable only by the current user because it carries the target DSN:

```json
{
  "transformer": "auth",
  "source": {"dir": "/abs/csv/root", "files": ["rules/Auth.xml", "rules/pc/Auth.qa.xml"]},
  "target": {"kind": "db", "dsn": "sqlserver://…", "driver": "sqlserver", "schema": "dbo"},
  "outputDir": "/tmp/sqlglot-transform-…/auth/output",
  "phase": "post-rules",
  "layers": {"country": ["ZA", "none"]},
  "options": {"environment": "qa"}
}
```

- **`target`** is the migration target. It is either `{"kind": "db", "dsn", "driver", "schema"}`, or `{"kind": "file", "path"}` when the embedding application supplies a file. Transformers may read the target, but must not write to it.
- **`layers`** holds the selected values of each layer.
- **`outputDir`** is an empty directory. Write only `.csv` and `.csv.yaml` files to it. Subdirectories are allowed.

A non-zero exit fails the load and reports the transformer's stderr. Go transformers can decode the request with `csvdata.ReadTransformRequest(os.Getenv(csvdata.OptionsFileEnv))`.

Transformers need a CSV root on disk, so uploaded CSV bundles in HTTP requests cannot use them. The CLI's `--csv-root` is one. An application that embeds sqlglot-go passes `csvdata.Disk(root)` (an open `*os.Root`) as `Options.Files`. Apply runs the transformer again. If the inputs, the target, or the transformer's output have changed since review, the source fingerprint differs and apply asks for a fresh plan. A transformer that reads the target must therefore produce stable output, for example deterministic identifiers and sorted rows.

## Delete policies and phase execution

| Policy | Behavior |
| --- | --- |
| `disabled` | A `$delete` value of `true` is an error. |
| `explicit` | `$delete=true` deletes the exact key. Blank or `false` means apply the row normally. |
| `snapshot` | Deletes existing keys absent from the effective selected data. Set at table scope, declare the exact untagged `snapshotFiles`, and include at least one effective insert or update row. |
| `snapshot-if-base` | Uses snapshot deletion when the exact `snapshotFiles` are selected. Rejects `$delete=true` while snapshot deletion is active. If only tagged files are selected, applies explicit deletes and preserves omitted keys. A partial or unexpected base selection fails planning. |

Plan against the intended target, then review selected files, unmatched paths, row counts, and any `explicitDeletes` or `snapshotDeletes`. For each table with planned deletes, pass one `--ack 'csv-delete:<schema.table>:<count>:<deleteHash>'`, using the sum of the two reviewed delete counts and the table's `deleteHash`.

`--csv-phase` selects one phase on both plan and apply. Without the flag, apply runs `pre-rules` before `post-rules`. Plan and apply each phase separately to deploy rules between them. Reuse `--csv-root`, all `--layer` filters, and `--csv-phase` at apply time. Changed inputs or target rows require a new plan.

The default `rollbackOptions.scope: phase` rolls back a phase if any write fails. The `table` scope keeps successful table transactions when SQL Server rejects another table's writes. It reports the partial failure, and a later phase waits for a fresh plan. Use `phase` when foreign-key dependencies require interleaving writes across tables. Review the scope and delete acknowledgements before applying either mode.

For the complete plan–review–apply example, see [CSV data migrations](./csv).
