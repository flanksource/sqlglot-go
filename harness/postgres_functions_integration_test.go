//go:build integration

package harness_test

import (
	"database/sql"
	"net"
	"path/filepath"
	"strings"
	"testing"

	embeddedpostgres "github.com/fergusstrange/embedded-postgres"
	"github.com/flanksource/sqlglot-go/internal/pgfunction"
	"github.com/stretchr/testify/require"
)

func TestPostgresFunctionOracle(t *testing.T) {
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	require.NoError(t, err)
	port := listener.Addr().(*net.TCPAddr).AddrPort().Port()
	require.NoError(t, listener.Close())
	config := embeddedpostgres.DefaultConfig().Version(embeddedpostgres.V17).
		RuntimePath(t.TempDir()).Port(uint32(port)).Locale("C").Encoding("UTF8")
	server := embeddedpostgres.NewDatabase(config)
	require.NoError(t, server.Start())
	t.Cleanup(func() { require.NoError(t, server.Stop()) })
	db, err := sql.Open("postgres", config.GetConnectionURL()+"?sslmode=disable")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	var version int
	require.NoError(t, db.QueryRow(`SHOW server_version_num`).Scan(&version))
	require.Equal(t, 17, version/10000)

	tx, err := db.Begin()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, tx.Rollback()) })
	schema, err := readCorpusFile("../testdata/postgres-functions/schema.sql")
	require.NoError(t, err)
	_, err = tx.Exec(`SET LOCAL search_path = public, pg_catalog;
		CREATE UNLOGGED TABLE captain_overview_pending (txid xid8, kind text, id uuid, PRIMARY KEY(txid,kind,id));
	` + string(schema))
	require.NoError(t, err)
	t.Run("real", func(t *testing.T) { realFunctions(t, tx) })

	base := `CREATE FUNCTION f(x int) RETURNS int LANGUAGE sql AS $$SELECT 1$$`
	for _, tc := range []struct {
		name, live, desired string
		changed             bool
	}{
		{"defaults", base, `CREATE OR REPLACE FUNCTION public.f(IN x int4) RETURNS integer AS $fn$SELECT 1$fn$ LANGUAGE SQL VOLATILE SECURITY INVOKER PARALLEL UNSAFE CALLED ON NULL INPUT COST 100;`, false},
		{"options", `CREATE FUNCTION f(x integer) RETURNS integer LANGUAGE sql IMMUTABLE STRICT SECURITY DEFINER PARALLEL SAFE AS $$SELECT 1$$`, `CREATE FUNCTION f(x int) RETURNS int RETURNS NULL ON NULL INPUT PARALLEL SAFE SECURITY DEFINER IMMUTABLE LANGUAGE sql AS 'SELECT 1'`, false},
		{"string", `CREATE FUNCTION f() RETURNS text LANGUAGE sql AS $$SELECT 'a  b'$$`, `CREATE FUNCTION f() RETURNS text LANGUAGE sql AS 'SELECT ''a  b'''`, false},
		{"array-default", `CREATE FUNCTION f(x uuid[] DEFAULT NULL) RETURNS int LANGUAGE sql AS $$SELECT 1$$`, `CREATE FUNCTION f(x uuid[] = NULL) RETURNS int LANGUAGE sql AS $$SELECT 1$$`, false},
		{"text-default", `CREATE FUNCTION f(x text DEFAULT 'A') RETURNS text LANGUAGE sql AS $$SELECT x$$`, `CREATE FUNCTION f(x text = 'A'::text) RETURNS text LANGUAGE sql AS $$SELECT x$$`, false},
		{"quoted-name", base, `CREATE FUNCTION "public"."f"("x" integer) RETURNS int LANGUAGE sql AS $$SELECT 1$$`, false},
		{"table", `CREATE FUNCTION f() RETURNS TABLE(id integer, v text) LANGUAGE sql AS $$SELECT 1, 'x'::text$$`, `CREATE FUNCTION f() RETURNS TABLE(id int, v text) LANGUAGE sql AS $$SELECT 1, 'x'::text$$`, false},
		{"argument-name", base, strings.Replace(base, "x int", "y int", 1), true},
		{"overload", base, strings.Replace(base, "x int", "x bigint", 1), true},
		{"return-type", base, strings.Replace(base, "RETURNS int", "RETURNS bigint", 1), true},
		{"setof", base, strings.Replace(base, "RETURNS int", "RETURNS SETOF int", 1), true},
		{"default-value", strings.Replace(base, "x int", "x int DEFAULT 1", 1), strings.Replace(base, "x int", "x int DEFAULT 2", 1), true},
		{"body", base, strings.Replace(base, "SELECT 1", "SELECT 2", 1), true},
		{"literal-space", `CREATE FUNCTION f() RETURNS text LANGUAGE sql AS $$SELECT 'a  b'$$`, `CREATE FUNCTION f() RETURNS text LANGUAGE sql AS $$SELECT 'a b'$$`, true},
		{"plpgsql", `CREATE FUNCTION f() RETURNS int LANGUAGE plpgsql AS $$BEGIN RETURN 1; END;$$`, `CREATE FUNCTION f() RETURNS int LANGUAGE plpgsql AS $$BEGIN RETURN 2; END;$$`, true},
		{"volatility", base, base + " STABLE", true},
		{"strict", base, base + " STRICT", true},
		{"security", base, base + " SECURITY DEFINER", true},
		{"parallel", base, base + " PARALLEL RESTRICTED", true},
		{"cost", base, base + " COST 101", true},
		{"rows", `CREATE FUNCTION f() RETURNS SETOF int LANGUAGE sql AS $$SELECT 1$$`, `CREATE FUNCTION f() RETURNS SETOF int LANGUAGE sql ROWS 50 AS $$SELECT 1$$`, true},
		{"path-order", base + " SET search_path = public, pg_catalog", base + " SET search_path = pg_catalog, public", true},
	} {
		t.Run(tc.name, func(t *testing.T) { compareFunctions(t, tx, "f", tc.live, tc.desired, tc.changed) })
	}
}

// Use the same name twice so the comparison cannot succeed on a name change.
// The savepoint also allows changes CREATE OR REPLACE would reject.
func compareFunctions(t *testing.T, tx *sql.Tx, name, live, desired string, changed bool) {
	t.Helper()
	install := func(ddl string) string {
		t.Helper()
		_, err := tx.Exec("SAVEPOINT install")
		require.NoError(t, err)
		defer func() {
			_, err := tx.Exec("ROLLBACK TO install; RELEASE install")
			require.NoError(t, err)
		}()
		_, err = tx.Exec(ddl)
		require.NoError(t, err)
		var stored string
		require.NoError(t, tx.QueryRow(`SELECT pg_get_functiondef($1::regproc)`, "public."+name).Scan(&stored))
		return stored
	}
	key := func(ddl string) string {
		t.Helper()
		k, err := pgfunction.Canonical(ddl, "public")
		require.NoError(t, err)
		return k
	}
	a, b := install(live), install(desired)
	require.Equal(t, changed, a != b, "unexpected PostgreSQL result")
	current, candidate := key(a), key(desired)
	require.Equal(t, current, key(live), "original failed to round-trip")
	require.Equal(t, key(b), candidate, "candidate failed to round-trip")
	require.Equal(t, a != b, current != candidate, "Go disagrees with PostgreSQL")
}

func realFunctions(t *testing.T, tx *sql.Tx) {
	edits := map[string][2]string{
		"captain_message_tool_call_count":     {"'dynamic-tool'", "'other-tool'"},
		"captain_notify_row_identity":         {"'captain_row_change'", "'changed'"},
		"captain_overview_enqueue":            {"IS NOT NULL", "IS NULL"},
		"captain_prompt_run_overview_rebuild": {"'pending'", "'approved'"},
		"captain_row_hook_name":               {"'%I.%I(%s)'", "'%I:%I(%s)'"},
		"captain_row_hook_tables":             {"'captain_sessions'", "'other_sessions'"},
		"captain_session_overview_lineage":    {"IS NOT NULL", "IS NULL"},
		"gavel_resync_todo_activity":          {"LEFT JOIN", "JOIN"},
		"gavel_todo_issue_execution_state":    {"'codex'", "'api'"},
	}
	files, err := filepath.Glob("../testdata/postgres-functions/*_*.sql")
	require.NoError(t, err)
	require.Len(t, files, 56)
	for _, file := range files {
		name := strings.TrimSuffix(filepath.Base(file), ".sql")
		t.Run(name, func(t *testing.T) {
			raw, err := readCorpusFile(file)
			require.NoError(t, err)
			ddl := string(raw)
			edit, ok := edits[name]
			if !ok {
				require.Contains(t, ddl, "LANGUAGE plpgsql")
				edit = [2]string{"\nBEGIN\n", "\nBEGIN\n  RAISE NOTICE 'changed';\n"}
			}
			candidate := strings.Replace(ddl, edit[0], edit[1], 1)
			require.NotEqual(t, ddl, candidate)
			compareFunctions(t, tx, name, ddl, candidate, true)
		})
	}
}
