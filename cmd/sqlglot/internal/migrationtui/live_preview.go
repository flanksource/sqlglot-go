package migrationtui

import (
	"strings"
	"sync"

	"github.com/flanksource/sqlglot-go/database/migrate/csvdata"
)

type livePreviews struct {
	mu     sync.Mutex
	tables map[string]csvdata.TablePreview
}

func (p *livePreviews) record(preview csvdata.TablePreview) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.tables[preview.Route] = preview
}

func (p *livePreviews) table(route string) (csvdata.TablePreview, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	preview, ok := p.tables[route]
	return preview, ok
}

func (m *model) openLiveDiff() {
	if m.livePreviews == nil || m.screen != review {
		return
	}
	queued := m.queueSnapshot()
	index := m.queuePosition(queued)
	if index >= len(queued.Items) {
		return
	}
	preview, ok := m.livePreviews.table(queued.Items[index].ID)
	if !ok {
		return
	}
	m.liveDiff = preview.Plan.Table
	m.vertical, m.horizontal = 0, 0
	m.preview = strings.Split(strings.Join(m.renderSections(csvTableSections(preview.Plan, preview.Rows)), "\n\n"), "\n")
}

func (m *model) renderLiveDiff(header []string) string {
	height := m.liveDiffHeight(len(header))
	help := "↑/↓ scroll  ·  ←/→ pan  ·  Esc review"
	if m.working {
		header = append(header, m.workingStatus())
		help = "↑/↓ scroll  ·  ←/→ pan  ·  Esc queue  ·  Ctrl+C cancel"
	}
	body := m.renderDetail(m.liveDiff, m.width, height)
	return m.frame(append(append(header, body...), help))
}

func (m *model) liveDiffHeight(header int) int {
	reserved := header + 1
	if m.working {
		reserved++
	}
	return max(0, m.height-reserved)
}
