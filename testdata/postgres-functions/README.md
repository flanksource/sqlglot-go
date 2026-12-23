# PostgreSQL 17 function corpus

These are the final `CREATE OR REPLACE FUNCTION` statements from two pinned migration trees:

* [Captain](https://github.com/flanksource/captain/tree/d4a86bcf628a6f86b7e9dd131aee2903ff499e5b/migrations): 39 functions from scripts 51, 70, 83–86 and 88–91.
* [Gavel](https://github.com/flanksource/gavel/tree/4ab3548d159619a3c937fca14da552c754ad7d0d/internal/database/schema): 17 functions from scripts 110, 170, 171 and 181.

Keep one declaration per file, named after the function. Use the original migration text, not the output of `pg_get_functiondef`. Exclude helpers dropped by later migrations. The oracle loads the tables and enums from `schema.sql` and creates Captain's pending queue table. It creates each original and edited function in separate savepoints under the same name. It never calls the functions or fires triggers, so it does not test runtime dependencies of PL/pgSQL statements.

Run `make postgres` and export the `PGDSN` it prints, then run `go test -tags integration ./harness -run '^TestPostgresFunctionOracle$' -count=1 -v`. The comparison targets quoted SQL and PL/pgSQL bodies, simple parameter defaults and `SET search_path`. SQL-standard unquoted bodies, other languages, arbitrary default expressions, ownership and grants are outside this comparison.
