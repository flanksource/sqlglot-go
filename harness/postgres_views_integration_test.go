//go:build integration

package harness_test

import (
	"database/sql"
	"net"
	"testing"

	embeddedpostgres "github.com/fergusstrange/embedded-postgres"
	"github.com/flanksource/sqlglot-go/internal/pgview"
	"github.com/flanksource/sqlglot-go/migrate"
	"github.com/stretchr/testify/require"
)

func startPostgres17(t *testing.T) *sql.DB {
	t.Helper()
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
	return db
}

type viewDeclaration struct {
	header string // Optional column list or WITH clause, outside the SELECT.
	query  string
}

type storedView struct {
	query, columns, options string
}

// Compare catalog identities within one database. pg_get_viewdef alone omits
// options such as security_barrier, and column order is part of the contract.
func inspectView(t *testing.T, tx *sql.Tx, name string, v viewDeclaration) storedView {
	t.Helper()
	_, err := tx.Exec("CREATE VIEW " + name + " " + v.header + " AS " + v.query)
	require.NoError(t, err, "%s: %s", name, v.query)
	return readStoredView(t, tx, name)
}

func readStoredView(t *testing.T, tx *sql.Tx, name string) storedView {
	t.Helper()
	var got storedView
	err := tx.QueryRow(`SELECT pg_get_viewdef(c.oid, false),
		(SELECT json_agg(json_build_array(attname, atttypid, atttypmod, attcollation) ORDER BY attnum)
		 FROM pg_attribute WHERE attrelid = c.oid AND attnum > 0 AND NOT attisdropped),
		COALESCE('WITH (' || (SELECT string_agg(opt, ', ' ORDER BY opt) FROM unnest(c.reloptions) opt) || ')', '')
		FROM pg_class c WHERE c.oid = $1::regclass`, name).Scan(&got.query, &got.columns, &got.options)
	require.NoError(t, err)
	return got
}

func TestPostgresViewOracle(t *testing.T) {
	db := startPostgres17(t)
	t.Run("real", func(t *testing.T) { realViews(t, db) })
	_, err := db.Exec(`
		CREATE TABLE items (id integer, code varchar(12), other integer, "Mixed" integer, mixed integer);
		CREATE TABLE labels (id integer, title text);
		CREATE VIEW item_codes AS SELECT code::text AS label FROM items;`)
	require.NoError(t, err)
	catalog := pgview.Catalog{DefaultSchema: "public", Relations: map[migrate.Name][]migrate.Column{
		{Schema: "public", Name: "items"}: {
			{Name: "id", Type: "integer"}, {Name: "code", Type: "varchar(12)"},
			{Name: "other", Type: "integer"}, {Name: "Mixed", Type: "integer"}, {Name: "mixed", Type: "integer"},
		},
		{Schema: "public", Name: "labels"}:     {{Name: "id", Type: "integer"}, {Name: "title", Type: "text"}},
		{Schema: "public", Name: "item_codes"}: {{Name: "label", Type: "text"}},
	}}

	// The oracle decides equality from the two installed views. The Go side
	// sees only the live definition and the original candidate, never the
	// candidate's deparsed SQL.
	selectSQL := func(query string) viewDeclaration { return viewDeclaration{query: query} }
	cast := selectSQL("SELECT code::text AS label FROM items WHERE code = 'new'")
	cte := selectSQL("WITH z AS (SELECT id FROM items WHERE id > 1) SELECT id FROM z")
	nested := selectSQL("SELECT label FROM item_codes")
	id := selectSQL("SELECT id FROM items")
	// Use the deparsed spelling for the edit controls so unrelated formatting
	// differences cannot make a dropped predicate or join type look detected.
	filter := selectSQL("SELECT id FROM items WHERE (id > 41)")
	join := selectSQL("SELECT i.id FROM (items i LEFT JOIN labels l ON ((l.id = i.id)))")
	for _, tc := range []struct {
		name          string
		live, desired viewDeclaration
		changed       bool
	}{
		{"formatting", id, selectSQL("select /* note */ id from items"), false},
		{"nested", nested, nested, false},
		{"star", selectSQL(`SELECT id, code, other, "Mixed", mixed FROM items`), selectSQL("SELECT * FROM items"), false},
		{"qualified", id, selectSQL("SELECT id FROM public.items"), false},
		{"cast", cast, cast, false},
		{"cte", cte, cte, false},
		{"column-list", selectSQL("SELECT id AS first_id FROM items"), viewDeclaration{"(first_id)", "SELECT id FROM items"}, false},
		{"filter", filter, filter, false},
		{"literal", filter, selectSQL("SELECT id FROM items WHERE (id > 42)"), true},
		{"join", join, join, false},
		{"join-type", join, selectSQL("SELECT i.id FROM (items i JOIN labels l ON ((l.id = i.id)))"), true},
		{"order", selectSQL("SELECT id, other FROM items"), selectSQL("SELECT other, id FROM items"), true},
		{"type", selectSQL("SELECT 1 AS val"), selectSQL("SELECT 1::bigint AS val"), true},
		{"division-type", selectSQL("SELECT 1::numeric / 2::numeric AS val"), selectSQL("SELECT 1 / 2 AS val"), true},
		{"grouping", selectSQL("SELECT id - (other - 1) AS val FROM items"), selectSQL("SELECT (id - other) - 1 AS val FROM items"), true},
		{"quoted", selectSQL(`SELECT "Mixed" AS val FROM items`), selectSQL("SELECT Mixed AS val FROM items"), true},
		{"rename", id, viewDeclaration{"(renamed)", "SELECT id FROM items"}, true},
		{"barrier", viewDeclaration{"WITH (security_barrier=true)", "SELECT id FROM items"}, id, true},
		{"option-order", viewDeclaration{"WITH (security_barrier=true, security_invoker=true)", id.query}, viewDeclaration{"WITH (security_invoker=true, security_barrier=true)", id.query}, false},
		{"join-spelling", join, selectSQL("SELECT i.id FROM public.items i LEFT JOIN labels l ON l.id = i.id"), false},
		{"integer-cast", selectSQL("SELECT 1 AS val"), selectSQL("SELECT 1::integer AS val"), false},
		{"projection-cast", selectSQL("SELECT code AS val FROM items"), selectSQL("SELECT code::text AS val FROM items"), true},
		{"cast-literal", cast, selectSQL("SELECT code::text AS label FROM items WHERE code = 'old'"), true},
		{"star-order", selectSQL(`SELECT other, code, id, "Mixed", mixed FROM items`), selectSQL("SELECT * FROM items"), true},
		{"qualified-star", nested, selectSQL("SELECT item_codes.* FROM item_codes"), false},
		{"quoted-same", id, selectSQL(`SELECT "id" FROM ITEMS`), false},
		{"cte-shadow", selectSQL("WITH items AS (SELECT 1 AS id) SELECT id FROM items"), selectSQL("WITH items AS (SELECT 1 AS id) SELECT id FROM public.items"), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tx, err := db.Begin()
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, tx.Rollback()) })
			_, err = tx.Exec(`SET LOCAL search_path = public, pg_catalog`)
			require.NoError(t, err)
			live := inspectView(t, tx, "live_view", tc.live)
			desired := inspectView(t, tx, "desired_view", tc.desired)
			changed := live != desired
			require.Equal(t, tc.changed, changed, "invalid oracle pair: live=%+v desired=%+v", live, desired)

			current, err := catalog.Canonical(live.options, live.query)
			require.NoError(t, err, "%s", live.query)
			candidate, err := catalog.Canonical(tc.desired.header, tc.desired.query)
			require.NoError(t, err, "%s", tc.desired.query)
			require.Equal(t, changed, current != candidate, "live=%s; candidate=%s", current, candidate)
		})
	}
}
