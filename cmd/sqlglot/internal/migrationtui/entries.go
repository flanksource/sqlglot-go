package migrationtui

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/flanksource/sqlglot-go/database/migrate/csvdata"
	"github.com/flanksource/sqlglot-go/database/migrate/workflow"
	"github.com/flanksource/sqlglot-go/internal/migrationprogress"
	"github.com/flanksource/sqlglot-go/migrate"
	"github.com/flanksource/sqlglot-go/migrate/engine"
	mssql "github.com/flanksource/sqlglot-go/migrate/sqlserver"
	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclwrite"
	"github.com/pmezard/go-difflib/difflib"
)

type section struct {
	language string
	text     string
}

type entry struct {
	label    string
	ack      string
	phase    string
	changes  migrationprogress.TableChanges
	sections []section
}

func hasWork(result workflow.PlanResult) bool {
	if len(result.Steps) > 0 {
		return true
	}
	if result.ScriptPlan != nil && len(result.ScriptPlan.Selected()) > 0 {
		return true
	}
	return result.CSVPlan != nil && slices.ContainsFunc(result.CSVPlan.Tables, func(t csvdata.TablePlan) bool {
		return hasRowChanges(csvChanges(t))
	})
}

func planEntries(plan Plan) []entry {
	result := plan.Result
	entries := []entry{{label: "Overview", sections: []section{{text: overview(plan)}}}}
	artifact, err := schemaArtifact(result)
	if err != nil {
		entries = append(entries, entry{label: "Schema preview error", sections: []section{{text: err.Error()}}})
	} else if artifact != nil {
		entries = append(entries, schemaEntries(result.Dialect, *artifact, plan.tables)...)
	}
	if strings.TrimSpace(result.SQL) != "" {
		entries = append(entries, entry{label: "Schema SQL in execution order", sections: []section{{"sql", result.SQL}}})
	}
	entries = append(entries, changeEntries(result, artifact)...)
	entries = append(entries, scriptEntries(result)...)
	entries = append(entries, csvEntries(result)...)
	return reviewAcknowledgements(entries, result.Acks)
}

func overview(plan Plan) string {
	var body strings.Builder
	result := plan.Result
	if result.CSVPlan != nil {
		totals := migrationprogress.TableChanges{}
		for _, table := range result.CSVPlan.Tables {
			changes := csvChanges(table)
			totals.Inserts += changes.Inserts
			totals.Updates += changes.Updates
			totals.Deletes += changes.Deletes
		}
		if summary := changeSummary(totals); summary != "" {
			fmt.Fprintln(&body, summary)
			body.WriteByte('\n')
		}
	} else if len(plan.tables) > 0 {
		body.WriteString("Selected tables\n")
		for _, name := range plan.tables {
			fmt.Fprintln(&body, tableLabel(name))
		}
		body.WriteString("\n")
	}
	fmt.Fprintf(&body, "Target       %s\nDialect      %s\nSchema       %s\nHash         %s\n", plan.Target, result.Dialect, result.Schema, result.Hash)
	for _, stat := range []struct {
		label string
		count int
	}{{"Schema changes", len(result.Changes)}, {"SQL statements", len(result.Steps)}, {"Destructive changes", len(result.Acks)}} {
		if stat.count > 0 {
			fmt.Fprintf(&body, "%-24s%s\n", stat.label, migrationprogress.FormatCount(stat.count))
		}
	}
	if !hasWork(result) {
		body.WriteString("\nNo changes to apply.\n")
	}
	if result.ScriptPlan != nil {
		fmt.Fprintf(&body, "%d of %d scripts selected\n", len(result.ScriptPlan.Selected()), len(result.ScriptPlan.Actions))
	}
	for _, warning := range result.Warnings {
		fmt.Fprintf(&body, "\nWarning  %s\n", warning)
	}
	for _, item := range result.Preserved {
		fmt.Fprintf(&body, "\nPreserved  %s\n", item.ID)
	}
	if !result.Applicable {
		body.WriteString("\nAdvisory plan\n")
	}
	return body.String()
}

func (plan Plan) reviewTableNames() []string {
	var names []string
	if plan.Result.CSVPlan != nil {
		for _, table := range plan.Result.CSVPlan.Tables {
			if hasRowChanges(csvChanges(table)) {
				names = append(names, oneLine(table.Table))
			}
		}
		return names
	}
	for _, table := range plan.tables {
		names = append(names, tableLabel(table))
	}
	return names
}

func schemaArtifact(result workflow.PlanResult) (*engine.Artifact, error) {
	if result.ScriptPlan != nil {
		return result.ScriptPlan.Bundle.Schema, nil
	}
	if result.CSVPlan != nil {
		return nil, nil
	}
	var artifact engine.Artifact
	if err := json.Unmarshal(result.Artifact, &artifact); err != nil {
		return nil, fmt.Errorf("read schema artifact: %w", err)
	}
	return &artifact, nil
}

func schemaEntries(dialect string, artifact engine.Artifact, tables []migrate.Name) []entry {
	before, beforeErr := schemaHCL(dialect, artifact.Baseline, tables)
	after, afterErr := schemaHCL(dialect, artifact.Desired, tables)
	if beforeErr != nil || afterErr != nil {
		return []entry{{label: "Schema HCL", sections: []section{{text: fmt.Sprintf("Baseline export  %v\nDesired export   %v", beforeErr, afterErr)}}}}
	}
	diff := unifiedDiff("baseline.hcl", "desired.hcl", before, after)
	return []entry{
		{label: "HCL snapshot diff", sections: []section{{text: "Baseline and desired snapshots · See the change list for what apply runs"}, {"diff", diff}}},
		{label: "Baseline HCL", sections: []section{{"hcl", cmpText(before, "# No tables in the baseline")}}},
		{label: "Desired HCL", sections: []section{{"hcl", cmpText(after, "# No tables in the desired snapshot")}}},
	}
}

func cmpText(value, empty string) string {
	if value == "" {
		return empty
	}
	return value
}

func schemaHCL(dialect string, schema migrate.Schema, tables []migrate.Name) (string, error) {
	if dialect != "sqlserver" {
		if len(tables) > 0 && schema.Native != "" {
			file, diagnostics := hclwrite.ParseConfig([]byte(schema.Native), "snapshot.hcl", hcl.InitialPos)
			if diagnostics.HasErrors() {
				return "", diagnostics
			}
			for _, block := range file.Body().Blocks() {
				if block.Type() == "table" && !slices.ContainsFunc(tables, func(name migrate.Name) bool {
					return slices.Contains(block.Labels(), name.Name)
				}) {
					file.Body().RemoveBlock(block)
				}
			}
			return strings.TrimSpace(string(file.Bytes())), nil
		}
		return schema.Native, nil
	}
	if len(tables) > 0 {
		schema.Tables = slices.DeleteFunc(slices.Clone(schema.Tables), func(table migrate.Table) bool {
			return !slices.Contains(tables, table.Name)
		})
	}
	if len(schema.Tables) == 0 {
		return "", nil
	}
	files, err := mssql.ExportHCL(schema, mssql.HCLOptions{Layout: mssql.HCLDocument, OmitUnsupported: true})
	if err != nil {
		return "", err
	}
	var content strings.Builder
	for _, file := range files {
		content.WriteString(file.Content)
	}
	return content.String(), nil
}

func unifiedDiff(oldName, newName, before, after string) string {
	if before == after {
		return "No changes in the HCL snapshots"
	}
	diff, err := difflib.GetUnifiedDiffString(difflib.UnifiedDiff{
		A: difflib.SplitLines(before), B: difflib.SplitLines(after),
		FromFile: oldName, ToFile: newName, Context: 3,
	})
	if err != nil {
		return "Render schema diff: " + err.Error()
	}
	return diff
}

func changeEntries(result workflow.PlanResult, artifact *engine.Artifact) []entry {
	causes := make(map[string]string, len(result.Changes))
	for _, change := range result.Changes {
		for _, rebuild := range change.Rebuilds {
			causes[rebuild.ID] = change.ID
		}
	}
	statements := map[string][]string{}
	for _, step := range result.Steps {
		id := step.Change
		if parent, ok := causes[id]; ok {
			id = parent
		}
		statements[id] = append(statements[id], step.SQL)
	}
	entries := make([]entry, 0, len(result.Changes))
	var previous, desired map[migrate.Name]string
	if artifact != nil {
		previous, desired = definitions(artifact.Baseline), definitions(artifact.Desired)
	}
	for _, change := range result.Changes {
		object := change.Object.Name
		if change.Object.Schema != "" {
			object = change.Object.Schema + "." + object
		}
		if change.Member != "" {
			object += "." + change.Member
		}
		label := change.Action + " " + change.Kind + " " + object
		notes := strings.TrimSpace(change.Reason)
		for _, rebuild := range change.Rebuilds {
			notes += "\nRebuild  " + rebuild.ID + "\n" + rebuild.Reason
		}
		for _, required := range change.Requires {
			notes += "\nRequires  " + required
		}
		item := entry{label: label, sections: []section{{text: notes}, {"sql", strings.Join(statements[change.ID], "\n\n")}}}
		if before, after := previous[change.Object], desired[change.Object]; before != after {
			item.sections = append(item.sections, section{"diff", unifiedDiff("baseline.sql", "desired.sql", before, after)})
		}
		if change.Destructive {
			item.ack = change.ID
		}
		entries = append(entries, item)
	}
	return entries
}

func definitions(schema migrate.Schema) map[migrate.Name]string {
	result := make(map[migrate.Name]string, len(schema.Definitions))
	for _, def := range schema.Definitions {
		result[def.Name] = def.SQL
	}
	return result
}

func scriptEntries(result workflow.PlanResult) []entry {
	if result.ScriptPlan == nil {
		return nil
	}
	var entries []entry
	for _, action := range result.ScriptPlan.Actions {
		script := action.Script
		state := "skip"
		switch {
		case len(action.Blocked) != 0:
			state = "blocked"
		case action.Selected:
			state = "run"
		}
		name := cmpText(script.Name, cmpText(script.Path, script.ID))
		notes := strings.Join(slices.Concat(action.Reasons, action.Blocked, action.EffectsUnknown), "\n")
		label := fmt.Sprintf("%s %s · %s", script.Phase, state, name)
		entries = append(entries, entry{label: label, sections: []section{{text: notes}, {"sql", script.SQL}}})
	}
	return entries
}

func csvEntries(result workflow.PlanResult) []entry {
	if result.CSVPlan == nil {
		return nil
	}
	var entries []entry
	for _, table := range result.CSVPlan.Tables {
		changes := csvChanges(table)
		if hasRowChanges(changes) {
			entries = append(entries, entry{label: table.Table, phase: table.Phase, changes: changes,
				ack: table.Acknowledgement(), sections: csvTableSections(table, result.CSVPlan.RowPreviews[table.Table])})
		}
	}
	slices.SortStableFunc(entries, func(a, b entry) int { return comparePhases(a.phase, b.phase) })
	return entries
}

func csvChanges(table csvdata.TablePlan) migrationprogress.TableChanges {
	return migrationprogress.TableChanges{Inserts: table.Inserts, Updates: table.Updates, Deletes: table.ExplicitDeletes + table.SnapshotDeletes}
}

func hasRowChanges(changes migrationprogress.TableChanges) bool {
	return changes.Inserts+changes.Updates+changes.Deletes > 0
}

func changeSummary(changes migrationprogress.TableChanges) string {
	counts := []string{countWithUnit(changes.Inserts, "insert"), countWithUnit(changes.Updates, "update"), countWithUnit(changes.Deletes, "delete")}
	return strings.Join(slices.DeleteFunc(counts, func(count string) bool { return count == "" }), " · ")
}

func csvTableSections(table csvdata.TablePlan, rows []csvdata.RowPreview) []section {
	changes := csvChanges(table)
	notes := cmpText(changeSummary(changes), "No row changes")
	total := changes.Inserts + changes.Updates + changes.Deletes
	if len(rows) == 0 {
		if total > 0 {
			notes += "\nRow details are available when planning against a live target."
		}
		return []section{{text: notes}}
	}
	if len(rows) < total {
		notes += fmt.Sprintf("\nShowing %d of %d row changes", len(rows), total)
	}
	var diff strings.Builder
	for _, row := range rows {
		fmt.Fprintf(&diff, "@@ %s %s @@\n", row.Action, row.Key)
		if row.Source != "" {
			fmt.Fprintln(&diff, row.Source)
		} else if row.Action == "delete" {
			fmt.Fprintln(&diff, "Target row omitted from the snapshot")
		}
		for _, field := range row.Fields {
			if row.Action != "insert" {
				fmt.Fprintf(&diff, "- %s: %s\n", field.Column, field.Before)
			}
			if row.Action != "delete" {
				fmt.Fprintf(&diff, "+ %s: %s\n", field.Column, field.After)
			}
		}
		diff.WriteByte('\n')
	}
	return []section{{text: notes}, {language: "diff", text: diff.String()}}
}

func reviewAcknowledgements(entries []entry, acks []string) []entry {
	required := map[string]bool{}
	for _, ack := range acks {
		required[ack] = true
	}
	used := map[string]bool{}
	for i, item := range entries {
		if !required[item.ack] {
			entries[i].ack = ""
			continue
		}
		used[item.ack] = true
	}
	for _, ack := range acks {
		if !used[ack] {
			entries = append(entries, entry{label: ack, ack: ack})
		}
	}
	return entries
}
