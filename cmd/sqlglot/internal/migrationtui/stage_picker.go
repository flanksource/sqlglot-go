package migrationtui

import (
	"fmt"
	"slices"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/flanksource/sqlglot-go/database/migrate/scripts"
	"github.com/flanksource/sqlglot-go/database/migrate/workflow"
)

func (m *model) selectTarget(target Target) tea.Cmd {
	if len(m.opts.Stages) == 0 {
		return m.planTarget(target)
	}
	m.target, m.plan, m.err, m.value = target, nil, nil, nil
	m.screen = chooseStages
	m.stageQueue, m.stageIndex, m.lastTables = nil, 0, nil
	m.queue = nil
	m.notice = ""
	m.checkedStages = make(map[string]bool, len(m.opts.Stages))
	for _, stage := range m.opts.Stages {
		m.checkedStages[stage] = true
	}
	m.resetPosition()
	return nil
}

func (m *model) visibleStages() []string {
	return slices.DeleteFunc(slices.Clone(m.opts.Stages), func(stage string) bool { return !matchesFilter(stage, m.filter) })
}

func (m *model) stageKey(key string) tea.Cmd {
	stages := m.visibleStages()
	switch key {
	case "q":
		return tea.Quit
	case "esc":
		return m.loadTargets()
	case "/":
		m.filtering = true
	case " ":
		if m.cursor < len(stages) {
			m.setStageChecked(stages[m.cursor], !m.checkedStages[stages[m.cursor]])
		}
	case "a":
		check := slices.ContainsFunc(stages, func(stage string) bool { return !m.checkedStages[stage] })
		for _, stage := range stages {
			m.setStageChecked(stage, check)
		}
	case "enter":
		if len(m.checkedStages) == 0 {
			m.notice = "Select at least one stage"
			return nil
		}
		m.stageQueue = slices.DeleteFunc(slices.Clone(m.opts.Stages), func(stage string) bool { return !m.checkedStages[stage] })
		return m.planTarget(m.target)
	default:
		m.move(key, len(stages), m.height-6)
	}
	return nil
}

func (m *model) setStageChecked(stage string, checked bool) {
	if checked {
		m.checkedStages[stage] = true
	} else {
		delete(m.checkedStages, stage)
	}
	m.notice = ""
}

func (m *model) renderStages(header []string) string {
	if m.notice != "" {
		header = append(header, m.styled(m.notice, "text-yellow-500"))
	}
	stages := m.visibleStages()
	rows := make([]listRow, len(stages))
	for i, stage := range stages {
		box := "[ ] "
		if m.checkedStages[stage] {
			box = m.styled("[x] ", "text-green-500")
		}
		rows[i].label = box + stage
	}
	title := fmt.Sprintf("Deployment stages · %d/%d selected", len(m.checkedStages), len(m.opts.Stages))
	lines := m.renderList(title, rows, m.width, max(1, m.height-len(header)-3), true)
	return m.frame(append(append(header, lines...), m.filterLine(),
		"↑/↓ navigate  ·  Space toggle  ·  a toggle visible  ·  / filter", "Enter plan  ·  Esc connections"))
}

func (m *model) currentStage() string {
	if m.stageIndex < len(m.stageQueue) {
		return m.stageQueue[m.stageIndex]
	}
	return ""
}

func (m *model) advanceStage(msg finished) tea.Cmd {
	if msg.err != nil || m.stageIndex+1 >= len(m.stageQueue) {
		return nil
	}
	noChanges := msg.next == review && msg.plan != nil && msg.plan.Result.Applicable &&
		!hasWork(msg.plan.Result) && !hasBlockedStageScripts(msg.plan.Result)
	if msg.next != showResult && !noChanges {
		return nil
	}
	m.stageIndex++
	m.lastTables = nil
	return m.planTarget(m.target)
}

func hasBlockedStageScripts(plan workflow.PlanResult) bool {
	return plan.ScriptPlan != nil && plan.ScriptPlan.Bundle.Stage != nil &&
		slices.ContainsFunc(plan.ScriptPlan.Actions, func(action scripts.Pending) bool { return len(action.Blocked) > 0 })
}
