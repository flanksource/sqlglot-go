Inspect a target and write a plan file without changing the database. Choose source paths, `--desired FILE`, `--bundle DIR`, or `--csv-root DIR`. The plan file goes to `--out FILE`, `.sqlglot-go/plan.json` by default, a summary of what will change goes to stderr, and the structured plan to stdout.

A single directory source or `--bundle DIR` reads `.sqlglot-go.yaml` at its root when present. With no explicit source, plan uses the configuration in the current directory or at the Git root, in that order. Use `--target dev` to resolve an alias from `connections` in the same configuration. See `sqlglot migrate --help` for examples.

Source paths are files and directories whose content decides how they are read: a file that parses as an HCL body is schema, a file whose first statement past comments is SQL is a script, and `.sql` / `.hcl` names are taken at their word. A directory contributes every such file under it (hidden entries skipped), named relative to it, and lists on stderr the files it skips because they hold neither. A file argument that holds neither is an error. A script found under another extension is named by its kind, so `PostDeployment_Seed/SQLData.xml` plans as the script `PostDeployment_Seed/SQLData.sql`.

`--label SELECTOR` (repeatable) replaces the `select` list of `.sqlglot-go.yaml`. Use `key=pattern` to require a matching value, `!key=pattern` to exclude one, or `?key=pattern` to keep sources with a matching or absent label. Patterns may start or end with `*`. Includes for one key are alternatives, and every exclude applies. Planning fails when nothing is selected or the project configuration is missing.

For SQL Server, `--stage NAME` selects a deployment stage defined in `.sqlglot-go.yaml`. Its configuration selects scripts and determines whether to reconcile HCL. The saved plan carries the selected stage through apply.

With `-i`, a staged project opens a stage picker unless you pass `--stage` or choose an explicit source such as `--csv-root`. Stages with sources matching the project selection start checked. They run by ascending `order`, with stage names breaking ties. Each stage is planned and reviewed against the database after the preceding stage completes. For multiple stages, `--out plan.json` saves each review as `plan.<stage>.json`.

`-i` or `--tui` opens an interactive viewer. With no `--dsn` or `--target`, choose a project target or a named connection. Browse syntax-highlighted SQL, HCL, schema diffs, and before-and-after row values for CSV changes. Large tables show a preview of up to 20 rows per change type. Use Tab to focus and scroll the preview, and `/` to filter the list. Press Space on each destructive change to acknowledge it, then press `a` and confirm with `y` to apply the reviewed plan. The viewer saves the plan to the usual path and reports the current planning or apply step. Use `r` to plan again or `c` to choose a connection.

The CSV queue shows status, source files and line totals, row changes (`+` inserts, `~` updates, `-` deletes), and a progress bar with elapsed time at the right. Line totals include headers and line breaks inside quoted fields. Use the arrow keys or Page Up and Page Down to scroll, End to follow the active table, and Enter to review a compared table while planning continues. Press Esc to return and `t` to reopen the queue from the review or apply result.

During schema apply, the queue shows one task per change, with progress through its SQL statements. A task is marked applied after its migration unit commits. If apply stops, the viewer wraps the error and shows earlier applied schema objects or script files when available.

For CSV sources and sources with table schema, the table picker starts with every table selected. Use `/` to filter, Space to toggle a table, and `a` to toggle all visible tables. Enter plans the selection and saves its scope for apply. The CSV review groups tables with changes by phase and shows their insert, update, and delete counts. From a schema bundle, the selection plans table schema only. Press `f` for a full migration, including any scripts and other objects in the configured scope.

```sh
sqlglot migrate plan -i --bundle ./db
sqlglot migrate plan --dsn connection://inventory --bundle ./db
sqlglot migrate plan --dsn connection://inventory ./scripts ./schema.hcl
sqlglot migrate plan --dsn connection://inventory --bundle ./db --label '!scope=vendor' --label 'country=ZW'
```

See `sqlglot migrate --help` for source formats, HCL and SQL examples, and script invalidation.
