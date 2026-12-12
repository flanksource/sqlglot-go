package migrationtui

import (
	"context"
	"fmt"
	"slices"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/flanksource/sqlglot-go/internal/tablescope"
	"github.com/flanksource/sqlglot-go/migrate"
)

type tableRequest struct {
	tablescope.Prompt
	answer chan tablescope.Choice
}

func requestTables(ctx context.Context, requests chan<- tableRequest, prompt tablescope.Prompt) (tablescope.Choice, error) {
	request := tableRequest{Prompt: prompt, answer: make(chan tablescope.Choice, 1)}
	select {
	case requests <- request:
	case <-ctx.Done():
		return tablescope.Choice{}, ctx.Err()
	}
	select {
	case choice := <-request.answer:
		return choice, ctx.Err()
	case <-ctx.Done():
		return tablescope.Choice{}, ctx.Err()
	}
}

func (m *model) receiveTableRequest() {
	if m.stopping {
		return
	}
	select {
	case request := <-m.tableRequests:
		m.tablePicker = &request
		m.checkedTables = make(map[migrate.Name]bool)
		for _, candidate := range request.Tables {
			if m.lastTables == nil || slices.Contains(m.lastTables, candidate.Name) {
				m.checkedTables[candidate.Name] = true
			}
		}
		m.resetPosition()
		m.notice = ""
	default:
	}
}

func (m *model) tableKey(msg tea.KeyMsg) {
	if m.filtering {
		m.editFilter(msg)
		return
	}
	tables := m.visibleTables()
	switch key := msg.String(); key {
	case "/":
		m.filtering = true
	case " ":
		if m.cursor < len(tables) {
			m.setTableChecked(tables[m.cursor].Name, !m.checkedTables[tables[m.cursor].Name])
		}
	case "a":
		check := slices.ContainsFunc(tables, func(table tablescope.Candidate) bool { return !m.checkedTables[table.Name] })
		for _, table := range tables {
			m.setTableChecked(table.Name, check)
		}
	case "enter":
		m.submitTables(false)
	case "f":
		m.submitTables(true)
	default:
		m.move(key, len(tables), m.tablePickerHeight())
	}
}

func (m *model) setTableChecked(name migrate.Name, checked bool) {
	if checked {
		m.checkedTables[name] = true
	} else {
		delete(m.checkedTables, name)
	}
	m.notice = ""
}

func (m *model) submitTables(full bool) {
	choice := tablescope.Choice{Full: full}
	if !full {
		if len(m.checkedTables) == 0 {
			m.notice = "Select at least one table"
			return
		}
		for _, candidate := range m.tablePicker.Tables {
			if m.checkedTables[candidate.Name] {
				choice.Tables = append(choice.Tables, candidate.Name)
			}
		}
	}
	m.lastTables = slices.Clone(choice.Tables)
	m.tablePicker.answer <- choice
	m.tablePicker = nil
	m.resetPosition()
	m.notice = ""
	m.setProgress("Planning migration")
}

func (m *model) visibleTables() []tablescope.Candidate {
	visible := slices.DeleteFunc(slices.Clone(m.tablePicker.Tables), func(table tablescope.Candidate) bool {
		return !matchesFilter(tableLabel(table.Name)+" "+table.Phase, m.filter)
	})
	slices.SortStableFunc(visible, func(a, b tablescope.Candidate) int { return comparePhases(a.Phase, b.Phase) })
	return visible
}

func (m *model) tablePickerHeight() int {
	return max(0, m.height-len(m.tablePickerHeader(m.header()))-len(m.tablePickerHelp())-1)
}

func (m *model) renderTablePicker(header []string) string {
	tables := m.visibleTables()
	rows := make([]listRow, len(tables))
	for i, table := range tables {
		check := "[ ] "
		if m.checkedTables[table.Name] {
			check = m.styled("[x] ", "text-green-500")
		}
		rows[i] = listRow{label: check + tableLabel(table.Name), phase: table.Phase,
			cells: []string{countWithUnit(table.Files, "file"), countWithUnit(table.Lines, "line")}}
	}
	title := fmt.Sprintf("Tables · %d/%d selected", len(m.checkedTables), len(m.tablePicker.Tables))
	lines := append(m.tablePickerHeader(header), m.renderList(title, rows, m.width, m.tablePickerHeight(), true)...)
	return m.frame(append(append(lines, m.filterLine()), m.tablePickerHelp()...))
}

func (m *model) tablePickerHeader(header []string) []string {
	message := m.notice
	if message == "" {
		message = m.tablePicker.Problem
	}
	if message != "" {
		header = append(header, m.styled(oneLine(message), "text-yellow-500"))
	}
	return header
}

func (m *model) tablePickerHelp() []string {
	action := "Enter plan data"
	if m.tablePicker.Schema {
		action = "Enter plan table schema"
	}
	help := "↑/↓ navigate  ·  Space select  ·  a toggle visible  ·  / filter\n" + action + "  ·  f full migration  ·  Ctrl+C cancel"
	return strings.Split(ansi.Wrap(help, m.width, ""), "\n")
}

func tableLabel(name migrate.Name) string {
	return oneLine(name.Schema + "." + name.Name)
}
