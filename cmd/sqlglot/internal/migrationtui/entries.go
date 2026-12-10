package migrationtui

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/flanksource/sqlglot-go/database/migrate/csvdata"
	"github.com/flanksource/sqlglot-go/database/migrate/workflow"
	"github.com/flanksource/sqlglot-go/migrate"
	"github.com/flanksource/sqlglot-go/migrate/engine"
	mssql "github.com/flanksource/sqlglot-go/migrate/sqlserver"
	"github.com/pmezard/go-difflib/difflib"
)

type section struct {
	language string
	text     string
}

type entry struct {
	label    string
	ack      string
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
		return t.Inserts+t.Updates+t.ExplicitDeletes+t.SnapshotDeletes > 0
	})
}

func planEntries(plan Plan) []entry {
	result := plan.Result
	entries := []entry{{label: "Overview", sections: []section{{text: overview(plan)}}}}
	artifact, err := schemaArtifact(result)
	if err != nil {
		entries = append(entries, entry{label: "Schema preview error", sections: []section{{text: err.Error()}}})
	} else if artifact != nil {
		entries = append(entries, schemaEntries(result, *artifact)...)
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
	fmt.Fprintf(&body, "Target       %s\nDialect      %s\nSchema       %s\nHash         %s\n", plan.Target, result.Dialect, result.Schema, result.Hash)
	fmt.Fprintf(&body, "\nSchema changes          %d\nSQL statements          %d\nDestructive changes     %d\n", len(result.Changes), len(result.Steps), len(result.Acks))
	if !hasWork(result) {
		body.WriteString("\nNo changes to apply.\n")
	}
	if result.ScriptPlan != nil {
		fmt.Fprintf(&body, "%d of %d scripts selected\n", len(result.ScriptPlan.Selected()), len(result.ScriptPlan.Actions))
	}
	if result.CSVPlan != nil {
		fmt.Fprintf(&body, "%d CSV tables\n", len(result.CSVPlan.Tables))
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

func schemaEntries(result workflow.PlanResult, artifact engine.Artifact) []entry {
	before, beforeErr := schemaHCL(result.Dialect, artifact.Baseline)
	after, afterErr := schemaHCL(result.Dialect, artifact.Desired)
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

func schemaHCL(dialect string, schema migrate.Schema) (string, error) {
	if dialect != "sqlserver" {
		return schema.Native, nil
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
		sections := csvTableSections(table, result.CSVPlan.RowPreviews[table.Table])
		entries = append(entries, entry{label: table.Phase + " · " + table.Table,
			ack: table.Acknowledgement(), sections: sections})
	}
	return entries
}

func csvTableSections(table csvdata.TablePlan, rows []csvdata.RowPreview) []section {
	deletes := table.ExplicitDeletes + table.SnapshotDeletes
	notes := fmt.Sprintf("%d inserts · %d updates · %d deletes · %d unchanged", table.Inserts, table.Updates, deletes, table.Unchanged)
	total := table.Inserts + table.Updates + deletes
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
