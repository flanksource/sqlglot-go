package main

import (
	"fmt"
	"strings"

	"github.com/flanksource/clicky"
	"github.com/flanksource/clicky/api"
	"github.com/flanksource/sqlglot-go/database/migrate/csvdata"
)

func csvPlanSummary(plan *csvdata.Artifact, acks []string) api.Text {
	heading := "CSV plan for " + plan.Database
	if plan.Phase != "" {
		heading += " (" + plan.Phase + ")"
	}
	out := clicky.Text(heading, "font-bold").Append(" · " + migrationCount(len(plan.Files), "file") + " · " + migrationCount(len(plan.Tables), "table"))
	if plan.RollbackOptions != nil {
		out = out.NewLine().Append("  Rollback scope " + plan.RollbackOptions.Scope)
	}
	filesByTable := map[string][]string{}
	for _, file := range plan.Files {
		filesByTable[file.Table] = append(filesByTable[file.Table], file.Path)
	}
	changed := false
	for _, table := range plan.Tables {
		if table.Inserts+table.Updates+table.ExplicitDeletes+table.SnapshotDeletes == 0 {
			continue
		}
		changed = true
		out = appendCSVTableSummary(out, table, filesByTable)
	}
	if !changed {
		out = out.NewLine().Append("  No row changes")
	}
	for _, ack := range acks {
		out = out.NewLine().Append("  ! Review and pass --ack "+ack, "text-red-600")
	}
	return out
}

func appendCSVTableSummary(out api.Text, table csvdata.TablePlan, filesByTable map[string][]string) api.Text {
	out = out.NewLine().Append("  " + table.Table + " · ")
	separator := ""
	for _, item := range []struct {
		count int
		label string
		style string
	}{
		{table.Inserts, "insert", "text-green-600"},
		{table.Updates, "update", "text-blue-600"},
		{table.ExplicitDeletes + table.SnapshotDeletes, "delete", "text-red-600"},
	} {
		if item.count > 0 {
			out = out.Append(separator).Append(migrationCount(item.count, item.label), item.style)
			separator = ", "
		}
	}
	files := filesByTable[table.Table]
	if len(files) == 0 {
		for name, paths := range filesByTable {
			if strings.EqualFold(name, table.Table) {
				files = append(files, paths...)
			}
		}
	}
	switch len(files) {
	case 0:
		return out
	case 1:
		return out.Append(" · "+files[0], "text-muted")
	default:
		return out.Append(" · "+migrationCount(len(files), "file"), "text-muted")
	}
}

func migrationCount(count int, noun string) string {
	if count != 1 {
		noun += "s"
	}
	return fmt.Sprintf("%d %s", count, noun)
}
