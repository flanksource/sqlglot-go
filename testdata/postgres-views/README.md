# PostgreSQL view corpus

These are the final `CREATE OR REPLACE VIEW` statements from two pinned migration trees:

* [Captain](https://github.com/flanksource/captain/tree/d4a86bcf628a6f86b7e9dd131aee2903ff499e5b/migrations): scripts 61–63, 65–68, 88 and 89. The last two replace the overview definitions from 60 and 69.
* [Gavel](https://github.com/flanksource/gavel/tree/4ab3548d159619a3c937fca14da552c754ad7d0d/internal/database/schema): scripts 105, 112 and 113. Gavel's views read Captain's views in the same `public` schema.

`schema.sql` is the dependency subset exported from PostgreSQL 17 after loading both projects' HCL and post-migration SQL. It preserves every column in ordinal order on the 19 referenced tables (including the SQL-created overview row tables), their types and enum labels, and the SQL function used by the views. It omits data, indexes, defaults, triggers and constraints. Preserve even unreferenced columns when refreshing a table: the source queries contain stars.

Set `SQLGLOT_TEST_POSTGRES_URL` to a disposable PostgreSQL 17 server and run `go test -tags integration ./database/migrate/dialect/postgres -ginkgo.focus='plans Gavel alone'`. The migration test checks that changing Captain's views preserves Gavel's dependent views. Keep the original migration SQL here so the planner sees the same declarations as the projects.
