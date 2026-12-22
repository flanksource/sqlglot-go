//go:build integration

package harness_test

import (
	"database/sql"
	"strings"
	"testing"

	"github.com/flanksource/sqlglot-go/internal/pgview"
	"github.com/flanksource/sqlglot-go/migrate"
	"github.com/stretchr/testify/require"
)

func realViews(t *testing.T, db *sql.DB) {
	read := func(name string) string {
		t.Helper()
		b, err := readCorpusFile("../testdata/postgres-views/" + name + ".sql")
		require.NoError(t, err)
		return string(b)
	}
	tx, err := db.Begin()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, tx.Rollback()) })
	_, err = tx.Exec("SET LOCAL search_path = public, pg_catalog;\n" + read("schema"))
	require.NoError(t, err)

	// Install dependencies before consumers, even when -run selects a single view.
	cases := []struct{ name, before, after string }{
		{"captain_session_transcript", "LEFT JOIN", "JOIN"},
		{"captain_session_turns", "LIMIT 1", "LIMIT 2"},
		{"captain_session_agents", "IS NULL", "IS NOT NULL"},
		{"captain_session_plans", "p.title,\n  p.slug", "p.slug,\n  p.title"},
		{"captain_session_approvals", "'plan_exit_approval'", "'question'"},
		{"captain_session_costs", "'default'", "'unknown'"},
		{"captain_session_events", "e.session_id,\n  e.turn_id", "e.turn_id,\n  e.session_id"},
		{"captain_session_overview_selections", "p.id DESC", "p.id ASC"},
		{"captain_session_overview_compute", "'pending'", "'approved'"},
		{"captain_session_overview", "o.source, o.provider", "o.provider, o.source"},
		{"captain_prompt_run_overview", "o.phase,\n  o.state", "o.state,\n  o.phase"},
		{"todo_issue_plan_revision_details", "false", "true"},
		{"todo_issue_runtime", "'codex'", "'api'"},
		{"todo_issue_overview", "'api'", "'web'"},
	}
	for _, tc := range cases {
		_, err := tx.Exec(read(tc.name))
		require.NoError(t, err, "%s", tc.name)
	}
	catalog := pgview.Catalog{DefaultSchema: "public", Relations: make(map[migrate.Name][]migrate.Column), Functions: make(map[migrate.Name]string)}
	funcs, err := tx.Query(`SELECT proname, format_type(prorettype, NULL) FROM pg_proc WHERE pronamespace = 'public'::regnamespace`)
	require.NoError(t, err)
	defer funcs.Close()
	for funcs.Next() {
		name := migrate.Name{Schema: "public"}
		var result string
		require.NoError(t, funcs.Scan(&name.Name, &result))
		catalog.Functions[name] = result
	}
	require.NoError(t, funcs.Err())
	rows, err := tx.Query(`SELECT c.relname, a.attname, format_type(a.atttypid, a.atttypmod)
		FROM pg_class c JOIN pg_attribute a ON c.oid = a.attrelid
		WHERE c.relnamespace = 'public'::regnamespace AND c.relkind IN ('r','v')
		AND a.attnum > 0 AND NOT a.attisdropped ORDER BY c.relname, a.attnum`)
	require.NoError(t, err)
	defer rows.Close()
	for rows.Next() {
		name := migrate.Name{Schema: "public"}
		var col migrate.Column
		require.NoError(t, rows.Scan(&name.Name, &col.Name, &col.Type))
		catalog.Relations[name] = append(catalog.Relations[name], col)
	}
	require.NoError(t, rows.Err())
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			header, query, ok := strings.Cut(read(tc.name), "AS\n")
			require.True(t, ok)
			header = strings.TrimSpace(strings.TrimPrefix(header, "CREATE OR REPLACE VIEW public."+tc.name))
			live := readStoredView(t, tx, tc.name)
			edit := strings.Replace(query, tc.before, tc.after, 1)
			require.NotEqual(t, query, edit)
			edited := inspectView(t, tx, "edited_"+tc.name, viewDeclaration{header, edit})
			require.NotEqual(t, live, edited, "edit must change PostgreSQL's definition")

			canonical := func(header, query string) string {
				t.Helper()
				key, err := catalog.Canonical(header, query)
				require.NoError(t, err)
				return key
			}
			original := canonical(header, query)
			changed := canonical(header, edit)
			require.NotEqual(t, original, changed, "Go missed the source edit")
			require.Equal(t, canonical(live.options, live.query), original)
			require.Equal(t, canonical(edited.options, edited.query), changed)
		})
	}
}
