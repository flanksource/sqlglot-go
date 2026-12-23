//go:build integration

package harness_test

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/flanksource/sqlglot-go/database/migrate/dialect/postgres"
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
	// Use the pinned column-only DDL as HCL input, never the installed
	// relations. Reverse the views so consumers precede their sources.
	var hcl strings.Builder
	hcl.WriteString("schema \"public\" {}\n")
	for _, table := range strings.Split(read("schema"), "CREATE TABLE ")[1:] {
		name, body, ok := strings.Cut(table, " (\n")
		require.True(t, ok)
		fmt.Fprintf(&hcl, "table %q {\n  schema = schema.public\n", name)
		columns, _, ok := strings.Cut(body, "\n);")
		require.True(t, ok)
		for col := range strings.SplitSeq(columns, ",\n") {
			name, typ, ok := strings.Cut(strings.TrimSpace(col), " ")
			require.True(t, ok)
			fmt.Fprintf(&hcl, "  column %q { type = sql(%q) }\n", name, typ)
		}
		hcl.WriteString("}\n")
	}
	for i := len(cases) - 1; i >= 0; i-- {
		name := cases[i].name
		header, query, ok := strings.Cut(read(name), "AS\n")
		require.True(t, ok)
		fmt.Fprintf(&hcl, "view %q {\n  schema = schema.public\n", name)
		if strings.Contains(header, "security_barrier = true") {
			hcl.WriteString("  security { barrier = true }\n")
		}
		fmt.Fprintf(&hcl, "  body = <<SQL\n%s\nSQL\n}\n", query)
	}
	desired, err := postgres.SchemaFromHCL(hcl.String())
	require.NoError(t, err)
	require.Len(t, desired.Definitions, len(cases))
	catalog, err := pgview.FromSchema("public", desired, map[migrate.Name]string{
		{Schema: "public", Name: "captain_message_tool_call_count"}: "bigint",
	})
	require.NoError(t, err)
	declared := map[string]migrate.Definition{}
	for _, d := range desired.Definitions {
		declared[d.Name.Name] = d
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := declared[tc.name]
			rows, err := tx.Query(`SELECT DISTINCT n.nspname, c.relname FROM pg_rewrite r
				JOIN pg_depend p ON p.classid = 'pg_rewrite'::regclass AND p.objid = r.oid
				JOIN pg_class c ON p.refclassid = 'pg_class'::regclass AND c.oid = p.refobjid
				JOIN pg_namespace n ON n.oid = c.relnamespace
				WHERE r.ev_class = $1::regclass AND c.oid <> r.ev_class`, tc.name)
			require.NoError(t, err)
			defer rows.Close()
			var deps []migrate.Name
			for rows.Next() {
				var dep migrate.Name
				require.NoError(t, rows.Scan(&dep.Schema, &dep.Name))
				deps = append(deps, dep)
			}
			require.NoError(t, rows.Err())
			require.ElementsMatch(t, deps, d.Dependencies)
			header, query := "", d.SQL
			if d.View.SecurityBarrier {
				header = "WITH (security_barrier = true)"
			}
			live := readStoredView(t, tx, tc.name)
			var columns [][]any
			require.NoError(t, json.Unmarshal([]byte(live.columns), &columns))
			require.Len(t, catalog.Relations[d.Name], len(columns))
			for i, col := range catalog.Relations[d.Name] {
				require.Equal(t, columns[i][0], col.Name, "output column %d", i+1)
			}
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
