package csvdata

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/flanksource/sqlglot-go/internal/tablescope"
	"github.com/flanksource/sqlglot-go/migrate"
)

func pickTables(ctx context.Context, input Bundle, phase string) (Bundle, error) {
	if !tablescope.Enabled(ctx) {
		return input, nil
	}
	byTable := map[string]tablescope.Candidate{}
	for _, file := range input.Files {
		if phase != "" && file.settings.Phase != phase {
			continue
		}
		table := byTable[file.Table]
		schema, name, _ := strings.Cut(file.Table, ".")
		table.Name = migrate.Name{Schema: schema, Name: name}
		table.Phase = file.settings.Phase
		table.Files++
		table.Lines += file.sourceLines
		byTable[file.Table] = table
	}
	names, err := tablescope.Pick(ctx, tablescope.Prompt{Tables: slices.Collect(maps.Values(byTable))})
	if err != nil || len(names) == 0 {
		return input, err
	}
	tables := make([]string, len(names))
	for i, name := range names {
		tables[i] = name.Schema + "." + name.Name
	}
	slices.Sort(tables)
	return input.selectTables(tables, phase)
}

func (b Bundle) selectTables(tables []string, phase string) (Bundle, error) {
	if len(tables) == 0 {
		return b, nil
	}
	seen := make(map[string]bool, len(tables))
	var files []File
	for _, file := range b.Files {
		if !slices.Contains(tables, file.Table) {
			continue
		}
		files = append(files, file)
		if phase == "" || file.settings.Phase == phase {
			seen[file.Table] = true
		}
	}
	for _, table := range tables {
		if !seen[table] {
			return Bundle{}, fmt.Errorf("reviewed CSV table %s is outside the current source selection", table)
		}
	}
	b.Files, b.selectedTables = files, slices.Clone(tables)
	return b, nil
}

func (a Artifact) validateTables() error {
	if len(a.SelectedTables) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(a.SelectedTables))
	for _, file := range a.Files {
		seen[file.Table] = true
	}
	if len(a.Tables) != len(a.SelectedTables) || !slices.Equal(a.SelectedTables, slices.Sorted(maps.Keys(seen))) {
		return fmt.Errorf("CSV plan files do not match the reviewed table selection")
	}
	return nil
}
