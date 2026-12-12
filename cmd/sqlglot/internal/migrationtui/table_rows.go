package migrationtui

import (
	"cmp"
	"strings"

	"github.com/charmbracelet/x/ansi"
	"github.com/flanksource/sqlglot-go/internal/migrationprogress"
)

type listRow struct {
	label, phase string
	cells        []string
}

func comparePhases(a, b string) int {
	if a == b {
		return 0
	}
	if a == "pre-rules" || b == "post-rules" {
		return -1
	}
	if b == "pre-rules" || a == "post-rules" {
		return 1
	}
	return cmp.Compare(a, b)
}

func phaseTitle(phase string) string {
	switch phase {
	case "pre-rules":
		return "Pre-rules"
	case "post-rules":
		return "Post-rules"
	}
	return oneLine(phase)
}

func groupedRange(rows []listRow, cursor, height int) (first, end int) {
	if len(rows) == 0 || height <= 0 {
		return 0, 0
	}
	cursor = max(0, min(cursor, len(rows)-1))
	first, end = cursor, cursor+1
	remaining := height - 1
	if remaining > 0 && rows[cursor].phase != "" {
		remaining--
	}
	rowCost := func(index, neighbor int) int {
		if rows[index].phase != "" && rows[index].phase != rows[neighbor].phase {
			return 2
		}
		return 1
	}
	for first > 0 && remaining >= rowCost(first-1, first) {
		remaining -= rowCost(first-1, first)
		first--
	}
	for end < len(rows) && remaining >= rowCost(end, end-1) {
		remaining -= rowCost(end, end-1)
		end++
	}
	return first, end
}

func (m *model) groupedRows(rows []listRow, height int) []string {
	var lines []string
	phase := ""
	for _, row := range rows {
		if height > 1 && row.phase != "" && row.phase != phase {
			lines = append(lines, m.styled(phaseTitle(row.phase), "font-bold text-gray-400"))
		}
		lines = append(lines, row.label)
		phase = row.phase
	}
	return lines
}

type tableColumns []int

func (c tableColumns) measure(cells []string) {
	for i, cell := range cells {
		c[i] = max(c[i], ansi.StringWidth(cell))
	}
}

func (c tableColumns) width() int {
	width := 0
	for _, cell := range c {
		if cell > 0 {
			width += cell + 1
		}
	}
	return max(0, width-1)
}

func (c tableColumns) render(cells []string) string {
	var parts []string
	for i, width := range c {
		if width > 0 {
			parts = append(parts, rightColumn(cells[i], width))
		}
	}
	return strings.Join(parts, " ")
}

func countWithUnit(count int, unit string) string {
	if count <= 0 {
		return ""
	}
	if count != 1 {
		unit += "s"
	}
	return migrationprogress.FormatCount(count) + " " + unit
}

func changeCells(changes migrationprogress.TableChanges) []string {
	counts := []int{changes.Inserts, changes.Updates, changes.Deletes}
	signs := []string{"+", "~", "-"}
	cells := make([]string, len(counts))
	for i, count := range counts {
		if count > 0 {
			cells[i] = signs[i] + migrationprogress.FormatCount(count)
		}
	}
	return cells
}

func (m *model) colorChanges(cells []string) {
	for i, style := range []string{"text-green-500", "text-yellow-500", "text-red-500"} {
		if cells[i] != "" {
			cells[i] = m.styled(cells[i], style)
		}
	}
}
