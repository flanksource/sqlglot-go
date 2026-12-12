package migrationtui

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"unicode"

	"github.com/charmbracelet/x/ansi"
	"github.com/flanksource/clicky"
	"github.com/flanksource/sqlglot-go/sqlglot"
)

type previewKey struct {
	screen screen
	row    int
	filter string
	width  int
}

type viewerLayout struct {
	split                     bool
	listWidth, listHeight     int
	detailWidth, detailHeight int
}

func (m *model) layout() viewerLayout {
	height := max(2, m.height-len(m.header())-len(m.reviewHelp())-2)
	if m.width >= 96 {
		listWidth := min(60, m.width*2/5)
		return viewerLayout{true, listWidth, height, m.width - listWidth - 3, height}
	}
	listHeight := min(height/2, 8)
	return viewerLayout{false, m.width, listHeight, m.width, height - listHeight}
}

func (m *model) View() string {
	header := m.header()
	switch {
	case m.tablePicker != nil && !m.stopping:
		return m.renderTablePicker(header)
	case m.liveDiff != "":
		return m.renderLiveDiff(header)
	case m.working:
		return m.renderWorking(header)
	case m.showQueue:
		return m.renderQueue(header, "", "↑/↓ scroll  ·  t back")
	case m.screen == chooseTarget:
		return m.renderTargets(header)
	case m.screen == chooseStages:
		return m.renderStages(header)
	case m.screen == confirm:
		lines := append(header, "", "Apply the reviewed plan to this database?")
		if names := m.plan.reviewTableNames(); len(names) > 0 {
			lines = append(lines, strings.Join(names, ", "))
		}
		return m.frame(append(lines, m.plan.Result.Hash, "", "y apply  ·  Esc back"))
	case m.screen == showResult:
		return m.renderResult(header)
	default:
		return m.renderReview(header)
	}
}

func (m *model) header() []string {
	header := []string{m.styled("SQLGlot migration plan", "font-bold")}
	if summary := oneLine(m.summary()); summary != "" {
		header = append(header, strings.Split(ansi.Hardwrap(summary, m.width, true), "\n")...)
	}
	if stage := m.currentStage(); stage != "" {
		header = append(header, m.styled(fmt.Sprintf("Stage %d/%d  ·  %s", m.stageIndex+1, len(m.stageQueue), stage), "font-bold"))
	}
	return header
}

func (m *model) renderTargets(header []string) string {
	targets := m.visibleTargets()
	rows := make([]listRow, len(targets))
	for i, target := range targets {
		rows[i].label = oneLine(target.Label)
	}
	if m.err != nil {
		header = append(header, m.styled(oneLine(m.err.Error()), "text-red-500"))
	}
	list := m.renderList("Connections", rows, m.width, max(1, m.height-len(header)-2), true)
	return m.frame(append(append(header, list...), m.filterLine(), "↑/↓ choose  ·  Enter plan  ·  / filter  ·  Esc back"))
}

func (m *model) renderReview(header []string) string {
	next := m.notice
	if m.err != nil {
		next = m.err.Error()
	} else if next == "" && m.plan != nil && m.plan.Path != "" {
		next = "Plan saved to " + m.plan.Path
	}
	header = append(header, oneLine(next))
	if m.plan == nil {
		help := "r retry  ·  c connection  ·  q quit"
		if m.queue.Len() > 0 {
			help = "t tasks  ·  " + help
		}
		return m.frame(append(header, "", help))
	}
	layout := m.layout()
	left := m.renderList("Changes", m.reviewRows(), layout.listWidth, layout.listHeight, !m.detailFocused)
	title := "Preview"
	if item, ok := m.selectedEntry(); ok {
		title = item.label
	}
	right := m.renderDetail(title, layout.detailWidth, layout.detailHeight)
	if layout.split {
		for i := range left {
			left[i] = pad(left[i], layout.listWidth) + " │ " + right[i]
		}
	} else {
		left = append(left, right...)
	}
	return m.frame(append(append(append(header, left...), m.filterLine()), m.reviewHelp()...))
}

func (m *model) reviewHelp() []string {
	navigation := "↑/↓ navigate  ·  Tab pane  ·  ←/→ scroll  ·  / filter"
	actions := "a apply  ·  c connection  ·  r replan  ·  q quit"
	if m.plan != nil && len(m.plan.Result.Acks) > 0 {
		actions = "Space acknowledge  ·  " + actions
	}
	if m.queue.Len() > 0 {
		actions = "t tasks  ·  " + actions
	}
	return strings.Split(ansi.Wrap(navigation+"\n"+actions, m.width, ""), "\n")
}

func (m *model) renderResult(header []string) string {
	status := m.styled("Apply finished", "text-green-500")
	title := "Result"
	if m.err != nil {
		status = m.styled("Apply failed", "text-red-500")
		title = "Failure details"
	}
	header = append(header, status)
	height, footer := m.resultLayout(len(header))
	body := m.renderDetail(title, m.width, height)
	return m.frame(append(append(header, body...), footer...))
}

func (m *model) resultLayout(headerHeight int) (int, []string) {
	help := "↑/↓ scroll  ·  r replan  ·  c connection  ·  q quit"
	if m.queue.Len() > 0 {
		help = "t tasks  ·  " + help
	}
	footer := strings.Split(ansi.Wrap(help, m.width, ""), "\n")
	return max(1, m.height-headerHeight-len(footer)), footer
}

func (m *model) renderList(title string, rows []listRow, width, height int, focused bool) []string {
	lines := make([]string, height)
	if height == 0 {
		return lines
	}
	lines[0] = m.paneTitle(title, focused)
	start, end := groupedRange(rows, m.cursor, height-1)
	visible := make([]listRow, end-start)
	name, columns := listWidths(rows, width-2)
	for i, row := range rows[start:end] {
		label := row.label
		if len(row.cells) > 0 && columns.width() > 0 {
			label = pad(label, name) + "  " + columns.render(row.cells)
		}
		if start+i == m.cursor {
			label = m.styled("› ", "text-cyan-400 font-bold") + label
		} else {
			label = "  " + label
		}
		visible[i] = listRow{label: ansi.Truncate(label, width, "…"), phase: row.phase}
	}
	copy(lines[1:], m.groupedRows(visible, height-1))
	if len(rows) == 0 && height > 1 {
		lines[1] = "  No matching entries"
	}
	return lines
}

func listWidths(rows []listRow, width int) (int, tableColumns) {
	name, size := 0, 0
	for _, row := range rows {
		name = max(name, ansi.StringWidth(row.label))
		size = max(size, len(row.cells))
	}
	columns := make(tableColumns, size)
	for _, row := range rows {
		columns.measure(row.cells)
	}
	for i := len(columns) - 1; i >= 0 && columns.width() > width-3; i-- {
		columns[i] = 0
	}
	return max(1, min(name, width-columns.width()-2)), columns
}

func (m *model) renderDetail(title string, width, height int) []string {
	lines := make([]string, height)
	if height == 0 {
		return lines
	}
	lines[0] = m.paneTitle(oneLine(title), m.detailFocused || m.screen == showResult || m.liveDiff != "")
	start := min(m.vertical, m.maxScroll(height))
	for i, line := range m.preview[start:min(len(m.preview), start+height-1)] {
		lines[i+1] = ansi.Cut(line, m.horizontal, m.horizontal+width)
	}
	return lines
}

func (m *model) maxScroll(height int) int {
	return max(0, len(m.preview)-max(1, height-1))
}

func (m *model) frame(lines []string) string {
	lines = lines[:min(m.height, len(lines))]
	for i, line := range lines {
		lines[i] = ansi.Truncate(line, m.width, "…")
	}
	return strings.Join(lines, "\n")
}

func (m *model) reviewRows() []listRow {
	entries := m.visibleEntries()
	rows := make([]listRow, len(entries))
	for i, item := range entries {
		label := oneLine(item.label)
		if item.ack != "" {
			box := "[ ] "
			if m.acknowledged[item.ack] {
				box = "[x] "
			}
			label = box + m.styled(label, "text-yellow-500")
		}
		rows[i] = listRow{label: label, phase: item.phase}
		if hasRowChanges(item.changes) {
			rows[i].cells = changeCells(item.changes)
			m.colorChanges(rows[i].cells)
		}
	}
	return rows
}

func (m *model) filterLine() string {
	if m.filtering {
		return "Filter  " + oneLine(m.filter) + "▏"
	}
	if m.filter != "" {
		return "Filter  " + oneLine(m.filter)
	}
	return ""
}

func (m *model) updatePreview() {
	if m.liveDiff != "" || m.working || (m.screen != review && m.screen != showResult) {
		return
	}
	key := previewKey{screen: m.screen, row: m.cursor, filter: m.filter}
	if m.screen == showResult && m.err != nil {
		key.width = m.width
	}
	if m.preview != nil && key == m.previewKey {
		return
	}
	m.previewKey = key
	m.preview = strings.Split(m.previewText(), "\n")
}

func (m *model) previewText() string {
	if m.screen == showResult {
		if m.err != nil {
			return m.applyFailureText()
		}
		if m.value != nil {
			data, err := json.MarshalIndent(m.value, "", "  ")
			if err != nil {
				return fmt.Sprintf("Render apply result: %v", err)
			}
			return m.code("json", string(data))
		}
		return ""
	}
	item, ok := m.selectedEntry()
	if !ok {
		return ""
	}
	var blocks []string
	if item.ack != "" {
		blocks = append(blocks, m.styled("Destructive change · Space to acknowledge", "text-yellow-500"), oneLine(item.ack))
	}
	return strings.Join(append(blocks, m.renderSections(item.sections)...), "\n\n")
}

func (m *model) renderSections(sections []section) []string {
	var blocks []string
	for _, section := range sections {
		if strings.TrimSpace(section.text) != "" {
			blocks = append(blocks, m.code(section.language, section.text))
		}
	}
	return blocks
}

func (m *model) code(language, text string) string {
	var notice string
	if language == "sql" && m.plan != nil {
		dialect := m.plan.Result.Dialect
		if dialect == "sqlserver" {
			dialect = "tsql"
		}
		formatted, err := sqlglot.FormatScript(text, dialect)
		if err != nil {
			notice = "Showing source SQL · " + oneLine(err.Error()) + "\n\n"
		} else {
			text = formatted
		}
	}
	text = terminalText(text)
	if m.opts.NoColor || language == "" {
		return notice + text
	}
	return notice + clicky.CodeBlock(language, text).ANSI()
}

func (m *model) paneTitle(title string, focused bool) string {
	if focused {
		return m.styled(title, "text-cyan-400 font-bold")
	}
	return m.styled(title, "font-bold")
}

func (m *model) styled(value, style string) string {
	if m.opts.NoColor {
		return ansi.Strip(value)
	}
	return clicky.Text(value, style).ANSI()
}

func pad(line string, width int) string {
	line = ansi.Truncate(line, width, "…")
	return line + strings.Repeat(" ", max(0, width-ansi.StringWidth(line)))
}

func oneLine(text string) string {
	return strings.Join(strings.Fields(terminalText(text)), " ")
}

func terminalText(text string) string {
	text = strings.NewReplacer("\r\n", "\n", "\t", "    ").Replace(text)
	var out strings.Builder
	for _, r := range text {
		if unicode.IsControl(r) && r != '\n' {
			quoted := strconv.QuoteRuneToASCII(r)
			out.WriteString(quoted[1 : len(quoted)-1])
		} else {
			out.WriteRune(r)
		}
	}
	return out.String()
}
