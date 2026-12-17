Run SQL as written against a database. Pass it as the argument, with `--file`, or on standard input.

```sh
sqlglot exec --dsn connection://inventory 'SELECT TOP 5 * FROM dbo.Item ORDER BY ID'
sqlglot exec --dsn connection://inventory --file permissions.sql
sqlglot exec --dsn ./inventory.db --format json 'SELECT id, label FROM items'
```

Nothing is planned, checked or limited: the statements do whatever the connection's login allows. Use `sqlglot migrate` for changes that should be reviewed, recorded and run once.

A SQL Server script is split at `GO` lines and its batches run in order on one session, so SET options and temporary tables carry from one to the next. sqlcmd commands and `$(variables)` are refused. Other databases receive the script whole. No transaction is added: each statement commits as the script says. The first failing batch stops the run with a nonzero exit, after printing what the earlier batches returned.

Every result set is printed as a table. `--format json` returns each batch with its result sets (`columns`, and `rows` as arrays in column order), messages and row count. PRINT and RAISERROR messages also go to stderr as they arrive.

Runs are not recorded in the run history, and the command is not available through `sqlglot ui`.
