package migrationtui

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/flanksource/clicky/task"
	"github.com/flanksource/sqlglot-go/internal/migrationprogress"
)

func (m *model) workingStatus() string {
	pulse := []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}
	stage := "Working"
	style := "text-blue-500"
	if progress := m.progress.Load(); progress != nil {
		stage = *progress
	}
	if m.stopping {
		stage, style = "Cancelling · waiting for cleanup", "text-yellow-500"
	}
	return m.styled(pulse[m.spinner%len(pulse)], style) + " " + oneLine(stage)
}

func (m *model) renderWorking(header []string) string {
	status := m.workingStatus()
	if m.queue.Len() == 0 {
		return m.frame(append(header, "", status, "", "Ctrl+C cancel"))
	}
	help := "↑/↓ scroll  ·  End follow  ·  Ctrl+C cancel"
	if m.livePreviews != nil && m.screen == review {
		help = "Enter diff  ·  " + help
	}
	return m.renderQueue(header, status, help)
}

func (m *model) queueLayout(header int) (headerLines, rows int) {
	reserved := 2
	if m.working {
		reserved++
	}
	headerLines = min(header, max(0, m.height-reserved-1))
	return headerLines, max(0, m.height-headerLines-reserved)
}

func (m *model) navigateQueue(key string) {
	if m.queue.Len() == 0 {
		return
	}
	_, page := m.queueLayout(len(m.header()))
	if key == "end" && m.working {
		m.browseQueue = false
		return
	}
	delta := verticalDelta(key, page)
	if delta == 0 && key != "home" && key != "end" {
		return
	}
	snapshot := m.queueSnapshot()
	index := m.queuePosition(snapshot)
	first, end := groupedRange(queuePhaseRows(snapshot.Items), index, page)
	delta = verticalDelta(key, end-first)
	switch key {
	case "home":
		index = 0
	case "end":
		index = len(snapshot.Items) - 1
	default:
		index += delta
	}
	m.queueCursor = max(0, min(len(snapshot.Items)-1, index))
	m.browseQueue = true
}

func (m *model) queuePosition(snapshot migrationprogress.QueueSnapshot) int {
	if m.browseQueue {
		return max(0, min(m.queueCursor, len(snapshot.Items)-1))
	}
	return max(0, snapshot.Active)
}

func (m *model) queueSnapshot() migrationprogress.QueueSnapshot {
	snapshot := m.queue.Snapshot()
	activeID := ""
	if snapshot.Active >= 0 {
		activeID = snapshot.Items[snapshot.Active].ID
	}
	slices.SortStableFunc(snapshot.Items, func(a, b migrationprogress.QueueStatus) int { return comparePhases(a.Phase, b.Phase) })
	if snapshot.Active >= 0 {
		snapshot.Active = slices.IndexFunc(snapshot.Items, func(item migrationprogress.QueueStatus) bool { return item.ID == activeID })
	}
	return snapshot
}

func queuePhaseRows(items []migrationprogress.QueueStatus) []listRow {
	rows := make([]listRow, len(items))
	for i, item := range items {
		rows[i].phase = item.Phase
	}
	return rows
}

func (m *model) renderQueue(header []string, stage, footer string) string {
	snapshot := m.queueSnapshot()
	count, height := m.queueLayout(len(header))
	lines := header[:count]
	if stage != "" {
		lines = append(lines, stage)
	}
	position := m.queuePosition(snapshot)
	rows := queuePhaseRows(snapshot.Items)
	first, end := groupedRange(rows, position, height)
	lines = append(lines, m.styled(queueSummary(snapshot, first, end), "font-bold"))
	columns := queueWidths(snapshot.Items, m.width)
	columns.showDescription = snapshot.Title == migrationprogress.SchemaChanges
	for i, row := range snapshot.Items[first:end] {
		rows[i+first].label = m.queueRow(row, columns, i+first == position)
	}
	lines = append(lines, m.groupedRows(rows[first:end], height)...)
	return m.frame(append(lines, footer))
}

func queueSummary(snapshot migrationprogress.QueueSnapshot, first, end int) string {
	counts := map[task.Status]int{}
	lines, missing := 0, 0
	for _, item := range snapshot.Items {
		counts[item.Status]++
		lines += item.SourceLines
		if item.SourceLines == 0 {
			missing++
		}
	}
	count := migrationprogress.FormatCount
	complete := len(snapshot.Items) - counts[task.StatusPending] - counts[task.StatusRunning]
	text := fmt.Sprintf("%s %s/%s complete", snapshot.Title, count(complete), count(len(snapshot.Items)))
	if lines > 0 && missing == 0 {
		text += " · " + countWithUnit(lines, "line")
	}
	for _, status := range []task.Status{task.StatusRunning, task.StatusPending, task.StatusFailed, task.StatusCancelled} {
		if n := counts[status]; n > 0 {
			label := string(status)
			if status == task.StatusPending {
				label = "queued"
			}
			text += " · " + count(n) + " " + label
		}
	}
	if end-first < len(snapshot.Items) && end > first {
		text += " · Rows " + count(first+1) + "–" + count(end)
	}
	return text
}

type queueColumns struct {
	name, bar, count, elapsed int
	details                   tableColumns
	showDescription           bool
}

func queueWidths(items []migrationprogress.QueueStatus, width int) queueColumns {
	columns := queueColumns{bar: min(10, width/8), elapsed: 1, details: make(tableColumns, 5)}
	for _, row := range items {
		columns.name = max(columns.name, ansi.StringWidth(oneLine(row.Name)))
		columns.count = max(columns.count, len(progressCount(row)))
		columns.elapsed = max(columns.elapsed, ansi.StringWidth(elapsedLabel(row)))
		columns.details.measure(queueCells(row))
	}
	columns.count = min(columns.count, width/4)
	columns.elapsed = min(columns.elapsed, max(1, width/4))
	detailBudget := max(0, width-columns.bar-columns.count-columns.elapsed-14)
	for i := len(columns.details) - 1; i >= 3 && columns.details.width() > detailBudget; i-- {
		columns.details[i] = 0
	}
	return columns
}

func (m *model) queueRow(row migrationprogress.QueueStatus, columns queueColumns, selected bool) string {
	style, cursor := row.Status.Style(), " "
	if selected {
		style, cursor = style+" font-bold", m.styled("›", "text-cyan-400")
	}
	elapsed := m.styled(rightColumn(elapsedLabel(row), columns.elapsed), "text-gray-400")
	trailing := elapsed
	if columns.bar > 0 {
		trailing = m.queueBar(row, columns.bar) + "  " + trailing
		if columns.count > 0 {
			trailing = rightColumn(progressCount(row), columns.count) + " " + trailing
		}
	}
	available := m.width - ansi.StringWidth(trailing) - 2
	if available < 1 {
		return trailing
	}
	icon := m.styled(row.Status.Icon(), row.Status.Style())
	nameWidth := max(1, min(columns.name, available-columns.details.width()-6))
	if columns.showDescription {
		nameWidth = min(nameWidth, max(1, available*2/3))
	}
	label := pad(cursor+icon, 3) + " " + m.styled(pad(oneLine(row.Name), nameWidth), style)
	cells := queueCells(row)
	m.colorChanges(cells)
	if columns.details.width() > 0 {
		label += "  " + columns.details.render(cells)
	}
	if row.File != "" {
		label += "  " + oneLine(row.File)
	}
	if columns.showDescription && row.Description != "" {
		label += "  " + oneLine(row.Description)
	}
	return pad(label, available) + "  " + trailing
}

func queueCells(row migrationprogress.QueueStatus) []string {
	var changes migrationprogress.TableChanges
	if row.Changes != nil {
		changes = *row.Changes
	}
	return append(changeCells(changes), countWithUnit(row.Files, "file"), countWithUnit(row.SourceLines, "line"))
}

func progressCount(row migrationprogress.QueueStatus) string {
	if row.Status != task.StatusPending && row.Status != task.StatusSuccess && row.Total > 0 {
		return migrationprogress.FormatCount(row.Progress) + "/" + migrationprogress.FormatCount(row.Total)
	}
	return ""
}

func elapsedLabel(row migrationprogress.QueueStatus) string {
	if row.Status == task.StatusPending {
		return "–"
	}
	return row.Duration.Round(time.Millisecond).String()
}

func rightColumn(value string, width int) string {
	value = ansi.Truncate(value, width, "…")
	return strings.Repeat(" ", width-ansi.StringWidth(value)) + value
}

func (m *model) queueBar(row migrationprogress.QueueStatus, width int) string {
	empty := func(n int) string { return m.styled(strings.Repeat("▱", n), "text-gray-500") }
	filled := 0
	if row.Status == task.StatusSuccess {
		filled = width
	} else if row.Total > 0 {
		value := max(0, min(row.Progress, row.Total))
		filled = int(float64(value) / float64(row.Total) * float64(width))
	} else if row.Status == task.StatusRunning {
		at := m.spinner % width
		return empty(at) + m.styled("▰", row.Status.Style()) + empty(width-at-1)
	}
	return m.styled(strings.Repeat("▰", filled), row.Status.Style()) + empty(width-filled)
}
