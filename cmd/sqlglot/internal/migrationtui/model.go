// Package migrationtui presents a reviewed migration in an interactive terminal.
package migrationtui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/flanksource/sqlglot-go/database/migrate/workflow"
)

type Target struct {
	Alias string
	DSN   string
	Label string
}

type Plan struct {
	Result workflow.PlanResult
	Target string
	Apply  func(context.Context, []string, func(string)) (any, error)
}

type Options struct {
	Input    io.Reader
	Output   io.Writer
	NoColor  bool
	PlanPath string
	Target   Target
	Targets  func() ([]Target, error)
	Plan     func(context.Context, Target, func(string)) (Plan, error)
}

func Run(ctx context.Context, opts Options) error {
	workCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	m := &model{opts: opts, ctx: workCtx, cancel: cancel, target: opts.Target, width: 80, height: 24}
	_, err := tea.NewProgram(m, tea.WithContext(ctx), tea.WithInput(opts.Input), tea.WithOutput(opts.Output), tea.WithAltScreen()).Run()
	cancel()
	m.running.Lock()
	defer m.running.Unlock()
	if err != nil {
		return errors.Join(err, m.workErr)
	}
	return m.err
}

type screen uint8

const (
	chooseTarget screen = iota
	review
	confirm
	showResult
)

type model struct {
	opts          Options
	ctx           context.Context
	cancel        context.CancelFunc
	running       sync.Mutex
	workErr       error
	progress      atomic.Pointer[string]
	working       bool
	stopping      bool
	screen        screen
	returnScreen  screen
	plan          *Plan
	target        Target
	targets       []Target
	entries       []entry
	acknowledged  map[string]bool
	cursor        int
	vertical      int
	horizontal    int
	detailFocused bool
	filtering     bool
	filter        string
	width, height int
	notice        string
	preview       []string
	previewKey    previewKey
	spinner       int
	value         any
	err           error
}

type finished struct {
	next    screen
	plan    *Plan
	entries []entry
	targets []Target
	value   any
	err     error
}

type tick struct{}

func heartbeat() tea.Msg {
	time.Sleep(120 * time.Millisecond)
	return tick{}
}

func (m *model) Init() tea.Cmd {
	if m.target.Label == "" {
		return m.loadTargets()
	}
	return m.planTarget(m.target)
}

func (m *model) work(label string, fn func(context.Context) finished) tea.Cmd {
	m.working, m.notice = true, ""
	m.setProgress(label)
	return tea.Batch(heartbeat, func() tea.Msg {
		m.running.Lock()
		defer m.running.Unlock()
		if err := m.ctx.Err(); err != nil {
			return finished{err: err}
		}
		result := fn(m.ctx)
		m.workErr = result.err
		return result
	})
}

func (m *model) setProgress(label string) { m.progress.Store(&label) }

func (m *model) loadTargets() tea.Cmd {
	m.returnScreen = m.screen
	return m.work("Loading connection catalog", func(context.Context) finished {
		targets, err := m.opts.Targets()
		return finished{next: chooseTarget, targets: targets, err: err}
	})
}

func (m *model) planTarget(target Target) tea.Cmd {
	m.target, m.plan, m.value, m.err = target, nil, nil, nil
	m.screen = review
	m.entries, m.acknowledged = nil, nil
	m.resetPosition()
	return m.work("Planning migration", func(ctx context.Context) finished {
		plan, err := m.opts.Plan(ctx, target, m.setProgress)
		if err != nil {
			return finished{next: review, err: err}
		}
		m.setProgress("Preparing the review")
		return finished{next: review, plan: &plan, entries: planEntries(plan), err: nil}
	})
}

func (m *model) applyPlan() tea.Cmd {
	plan := m.plan
	acks := slices.Clone(plan.Result.Acks)
	m.screen = showResult
	m.resetPosition()
	return m.work("Applying reviewed migration", func(ctx context.Context) finished {
		value, err := plan.Apply(ctx, acks, m.setProgress)
		return finished{next: showResult, value: value, err: err}
	})
}

func (m *model) Update(message tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := message.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = max(1, msg.Width), max(1, msg.Height)
	case tick:
		if m.working {
			m.spinner++
			return m, heartbeat
		}
	case finished:
		m.complete(msg)
		if m.stopping {
			return m, tea.Quit
		}
	case tea.KeyMsg:
		cmd := m.key(msg)
		m.updatePreview()
		return m, cmd
	}
	return m, nil
}

func (m *model) complete(msg finished) {
	m.working = false
	if m.stopping && msg.err == nil {
		m.notice = "Operation finished"
	}
	if msg.next == chooseTarget && m.plan != nil {
		if msg.err != nil {
			m.notice = msg.err.Error()
			return
		}
		m.screen, m.targets = chooseTarget, msg.targets
		m.resetPosition()
		return
	}
	m.screen, m.err, m.value = msg.next, msg.err, msg.value
	m.targets = msg.targets
	if msg.plan != nil && msg.err == nil {
		m.plan = msg.plan
		m.entries = msg.entries
		m.acknowledged = make(map[string]bool, len(msg.plan.Result.Acks))
	}
	m.resetPosition()
	m.updatePreview()
}

func (m *model) resetPosition() {
	m.cursor, m.vertical, m.horizontal = 0, 0, 0
	m.filter, m.filtering, m.detailFocused = "", false, false
	m.preview = nil
}

func (m *model) key(msg tea.KeyMsg) tea.Cmd {
	key := msg.String()
	if key == "ctrl+c" {
		if !m.working {
			return tea.Quit
		}
		m.stopping = true
		m.cancel()
		return nil
	}
	if m.working {
		return nil
	}
	if m.filtering {
		m.editFilter(msg)
		return nil
	}
	switch m.screen {
	case confirm:
		switch key {
		case "y":
			return m.applyPlan()
		case "esc", "n":
			m.screen = review
		case "q":
			return tea.Quit
		}
	case showResult:
		switch key {
		case "q", "esc":
			return tea.Quit
		case "r":
			return m.planTarget(m.target)
		case "c":
			return m.loadTargets()
		default:
			m.scroll(key, m.height-6)
		}
	case chooseTarget:
		return m.targetKey(key)
	case review:
		return m.reviewKey(key)
	}
	return nil
}

func (m *model) targetKey(key string) tea.Cmd {
	targets := m.visibleTargets()
	switch key {
	case "q":
		return tea.Quit
	case "esc":
		if m.plan == nil {
			return tea.Quit
		}
		m.screen = m.returnScreen
		m.resetPosition()
	case "enter":
		if m.cursor < len(targets) {
			return m.planTarget(targets[m.cursor])
		}
	case "/":
		m.filtering = true
	default:
		m.move(key, len(targets), m.height-5)
	}
	return nil
}

func (m *model) reviewKey(key string) tea.Cmd {
	switch key {
	case "q", "esc":
		return tea.Quit
	case "c":
		return m.loadTargets()
	case "r":
		return m.planTarget(m.target)
	case "a":
		m.confirmApply()
	case "/":
		m.filtering = true
	case "tab", "enter":
		m.detailFocused = !m.detailFocused
	case " ":
		if selected, ok := m.selectedEntry(); ok && selected.ack != "" {
			m.acknowledged[selected.ack] = !m.acknowledged[selected.ack]
			m.notice = ""
		}
	default:
		m.navigateReview(key)
	}
	return nil
}

func (m *model) navigateReview(key string) {
	layout := m.layout()
	if m.detailFocused || key == "left" || key == "right" {
		m.scroll(key, layout.detailHeight)
		return
	}
	if m.move(key, len(m.visibleEntries()), layout.listHeight) {
		m.vertical, m.horizontal = 0, 0
	}
}

func (m *model) confirmApply() {
	switch {
	case m.plan == nil:
		return
	case !m.plan.Result.Applicable:
		m.notice = "This plan is advisory"
	case !hasWork(m.plan.Result):
		m.notice = "The plan has no changes to apply"
	case len(m.plan.Result.Acks) != m.ackCount():
		m.notice = "Use Space to acknowledge each destructive change first"
	default:
		m.notice = ""
		m.screen = confirm
	}
}

func (m *model) ackCount() int {
	count := 0
	for _, ok := range m.acknowledged {
		if ok {
			count++
		}
	}
	return count
}

func (m *model) editFilter(msg tea.KeyMsg) {
	switch msg.String() {
	case "enter":
		m.filtering = false
	case "esc":
		m.filter, m.filtering = "", false
	case "backspace":
		chars := []rune(m.filter)
		if len(chars) != 0 {
			m.filter = string(chars[:len(chars)-1])
		}
	default:
		if msg.Type == tea.KeyRunes {
			m.filter += string(msg.Runes)
		}
	}
	m.cursor, m.vertical, m.horizontal = 0, 0, 0
}

func (m *model) move(key string, count, page int) bool {
	delta := verticalDelta(key, page)
	if delta == 0 {
		return false
	}
	m.cursor = max(0, min(count-1, m.cursor+delta))
	return true
}

func (m *model) scroll(key string, page int) {
	m.vertical = max(0, min(m.maxScroll(page), m.vertical+verticalDelta(key, page)))
	switch key {
	case "left":
		m.horizontal = max(0, m.horizontal-8)
	case "right":
		m.horizontal += 8
	}
}

func verticalDelta(key string, page int) int {
	switch key {
	case "up", "k":
		return -1
	case "down", "j":
		return 1
	case "pgup":
		return -max(1, page)
	case "pgdown":
		return max(1, page)
	default:
		return 0
	}
}

func (m *model) visibleTargets() []Target {
	if m.filter == "" {
		return m.targets
	}
	var visible []Target
	for _, target := range m.targets {
		if matchesFilter(target.Label, m.filter) {
			visible = append(visible, target)
		}
	}
	return visible
}

func (m *model) visibleEntries() []entry {
	if m.filter == "" {
		return m.entries
	}
	var visible []entry
	for _, item := range m.entries {
		if matchesFilter(item.label+" "+item.ack, m.filter) {
			visible = append(visible, item)
		}
	}
	return visible
}

func (m *model) selectedEntry() (entry, bool) {
	visible := m.visibleEntries()
	if m.cursor < len(visible) {
		return visible[m.cursor], true
	}
	return entry{}, false
}

func matchesFilter(text, filter string) bool {
	return strings.Contains(strings.ToLower(text), strings.ToLower(filter))
}

func (m *model) summary() string {
	if m.plan == nil {
		return m.target.Label
	}
	line := m.plan.Target + "  ·  " + m.plan.Result.Schema
	if count := len(m.plan.Result.Acks); count != 0 {
		line += fmt.Sprintf("  ·  destructive acknowledgements %d/%d", m.ackCount(), count)
	}
	return line
}
