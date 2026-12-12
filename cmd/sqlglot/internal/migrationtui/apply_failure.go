package migrationtui

import (
	"strings"

	"github.com/charmbracelet/x/ansi"
	scriptplan "github.com/flanksource/sqlglot-go/database/migrate/scripts/sqlserver"
	"github.com/flanksource/sqlglot-go/database/migrate/workflow"
	"github.com/flanksource/sqlglot-go/migrate/engine"
)

func (m *model) applyFailureText() string {
	body := ansi.Wrap(terminalText(m.err.Error()), m.width, "")
	if m.plan == nil {
		return body
	}
	applied := appliedBeforeFailure(m.plan.Result, m.value)
	if len(applied) != 0 {
		body += "\n\n" + m.styled("Applied before failure", "font-bold")
		for _, subject := range applied {
			body += "\n" + ansi.Wrap("  "+terminalText(subject), m.width, "")
		}
	}
	return body
}

func appliedBeforeFailure(plan workflow.PlanResult, result any) []string {
	var applied []string
	switch value := result.(type) {
	case workflow.ApplyResult:
		units := make(map[string]workflow.Unit, len(plan.Units))
		for _, unit := range plan.Units {
			units[unit.ID] = unit
		}
		for _, unit := range value.Units {
			if unit.Outcome != engine.Applied {
				continue
			}
			var objects []string
			for _, object := range units[unit.ID].Objects {
				objects = append(objects, tableLabel(object))
			}
			if len(objects) > 0 {
				applied = append(applied, strings.Join(objects, ", "))
			}
		}
	case scriptplan.Result:
		if value.Schema == "applied" || value.Schema == "partial" {
			applied = append(applied, "Schema changes ("+value.Schema+")")
		}
		if plan.ScriptPlan != nil {
			paths := make(map[string]string, len(plan.ScriptPlan.Actions))
			for _, action := range plan.ScriptPlan.Actions {
				paths[action.Script.ID] = action.Script.SourceName()
			}
			for _, id := range value.Applied {
				if path := paths[id]; path != "" {
					applied = append(applied, path)
				}
			}
		}
	}
	return applied
}
