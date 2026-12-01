// Package ui renders the right-side action-only alerts panel (`pier alerts`).
package ui

import (
	"fmt"
	"os"
	"strings"
	"time"
	"unicode"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/fsnotify/fsnotify"
	reflowansi "github.com/muesli/reflow/ansi"
	"github.com/muesli/reflow/truncate"

	"pier/internal/agent"
	"pier/internal/alerts"
	"pier/internal/onboard"
	"pier/internal/state"
	"pier/internal/tmux"
)

type alertRowKind int

const (
	alertRowBlank alertRowKind = iota
	alertRowTop
	alertRowBadge
	alertRowSummary
)

type alertRow struct {
	kind alertRowKind
	text string
	item int // index into items for all rows of a card, else -1
}

var (
	styleAlertBadge   = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("1"))
	styleAlertPerm    = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("1"))
	styleAlertQuest   = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("3"))
	styleAlertErr     = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("1"))
	styleAlertTool    = lipgloss.NewStyle().Bold(true)
	styleAlertCurrent = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("6"))
)

// AlertsModel is the bubbletea model for the right-side action-alerts panel.
type AlertsModel struct {
	paneID       string
	session      string
	home         string
	panes        []tmux.Pane
	states       map[string]state.PaneState
	customAgents []agent.Spec
	items        []alerts.Item
	rows         []alertRow
	multiAgent   bool
	cursor       int
	scroll       int
	width        int
	height       int
	now          func() time.Time
	err          error
	watcher      *fsnotify.Watcher
}

// RunAlerts starts the right-side action-alerts TUI. Must run inside a tmux pane.
func RunAlerts() error {
	if os.Getenv("TMUX") == "" {
		return fmt.Errorf("not inside tmux")
	}
	dir := state.Dir()
	_ = os.MkdirAll(dir, 0o755)
	watcher, err := fsnotify.NewWatcher()
	if err == nil {
		_ = watcher.Add(dir)
		defer watcher.Close()
	}
	home, _ := os.UserHomeDir()
	m := AlertsModel{
		paneID:  os.Getenv("TMUX_PANE"),
		session: tmux.CurrentSession(),
		home:    home,
		states:  map[string]state.PaneState{},
		cursor:  -1,
		width:   tmux.AlertsWidth,
		height:  40,
		now:     time.Now,
		watcher: watcher,
	}
	p := tea.NewProgram(m, tea.WithAltScreen(), tea.WithMouseCellMotion())
	_, err = p.Run()
	return err
}

func (m AlertsModel) Init() tea.Cmd {
	return tea.Batch(refreshAlerts, tick(), m.waitWatch())
}

func refreshAlerts() tea.Msg {
	panes, err := tmux.ListPanes()
	if err != nil {
		return refreshMsg{err: err}
	}
	cfg, _ := onboard.Load(onboard.ConfigPath())
	return refreshMsg{
		states: state.ReadAll(state.Dir()),
		panes:  panes,
		custom: cfg.Agents,
	}
}

func (m AlertsModel) waitWatch() tea.Cmd {
	if m.watcher == nil {
		return nil
	}
	w := m.watcher
	return func() tea.Msg {
		select {
		case <-w.Events:
		case <-w.Errors:
		}
		return watchMsg{}
	}
}

func (m AlertsModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		if max := m.maxScroll(); m.scroll > max {
			m.scroll = max
		}
		if pane := os.Getenv("TMUX_PANE"); pane != "" && msg.Width != tmux.AlertsWidth {
			tmux.RestoreAlertsWidth(pane)
		}
		return m, tea.ClearScreen

	case tickMsg:
		return m, tea.Batch(refreshAlerts, tick())

	case watchMsg:
		return m, tea.Batch(refreshAlerts, m.waitWatch())

	case refreshMsg:
		if msg.err != nil {
			m.err = msg.err
			return m, nil
		}
		// Never keep a session alive once all non-sidebar panes are gone.
		if m.paneID != "" && m.session != "" && len(msg.panes) > 0 {
			alone := true
			for _, p := range msg.panes {
				if p.Session == m.session && !p.Sidebar {
					alone = false
					break
				}
			}
			if alone {
				return m, tea.Quit
			}
		}
		m.err = nil
		m.panes = msg.panes
		m.states = msg.states
		m.customAgents = msg.custom
		m.buildAlertRows()
		if len(m.items) == 0 {
			return m, tea.Quit
		}
		if m.cursor >= 0 {
			m.clampScroll()
		} else if max := m.maxScroll(); m.scroll > max {
			m.scroll = max
		}
		return m, nil

	case tea.KeyMsg:
		switch msg.String() {
		case "q":
			tmux.SetAlertsEnabled(false)
			return m, tea.Quit
		case "ctrl+c":
			return m, tea.Quit
		case "j", "down":
			if m.cursor < len(m.items)-1 {
				m.cursor++
				m.clampScroll()
			}
		case "k", "up":
			if m.cursor > 0 {
				m.cursor--
				m.clampScroll()
			}
		case "g":
			if len(m.items) > 0 {
				m.cursor = 0
				m.clampScroll()
			}
		case "enter":
			m.jump(m.cursor)
		case "d":
			if m.dismissSelected() {
				return m, refreshAlerts
			}
		case "r":
			return m, refreshAlerts
		case "?":
			return m, m.openPopup(tmux.OpenKeysPopup)
		}
		return m, nil

	case tea.MouseMsg:
		if msg.Action != tea.MouseActionPress {
			return m, nil
		}
		switch msg.Button {
		case tea.MouseButtonWheelUp:
			if m.scroll > 0 {
				m.scroll--
			}
			return m, nil
		case tea.MouseButtonWheelDown:
			if max := m.maxScroll(); m.scroll < max {
				m.scroll++
			}
			return m, nil
		case tea.MouseButtonLeft:
		default:
			return m, nil
		}
		if msg.Y <= 0 {
			return m, nil
		}
		idx := 1 + m.scroll + (msg.Y - 1)
		if idx < 0 || idx >= len(m.rows) {
			return m, nil
		}
		r := m.rows[idx]
		if r.item >= 0 && r.item < len(m.items) {
			m.cursor = r.item
			m.jump(r.item)
		}
		return m, nil
	}
	return m, nil
}

func (m *AlertsModel) dismissSelected() bool {
	if len(m.items) == 0 {
		return false
	}
	idx := m.cursor
	if idx < 0 && len(m.items) == 1 {
		idx = 0
	}
	if idx < 0 || idx >= len(m.items) {
		return false
	}
	it := m.items[idx]
	if it.Kind != alerts.KindError && it.Kind != alerts.KindQuestion {
		return false
	}
	if err := state.ClearAlert(state.Dir(), it.Pane.ID, it.TS); err != nil {
		m.err = err
		return false
	}
	return true
}

func (m *AlertsModel) jump(item int) {
	if item < 0 || item >= len(m.items) {
		return
	}
	if err := tmux.Jump(m.items[item].Pane.ID); err != nil {
		m.err = err
	}
}

func (m AlertsModel) openPopup(open func(self, session string) error) tea.Cmd {
	self, err := os.Executable()
	if err != nil {
		self = "pier"
	}
	session := m.session
	return func() tea.Msg {
		_ = open(self, session)
		return refreshAlerts()
	}
}

func (m *AlertsModel) buildAlertRows() {
	home := m.home
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	m.items = alerts.Collect(m.panes, m.states, m.customAgents, home)
	m.rows = m.rows[:0]

	seenAgents := map[string]bool{}
	for _, it := range m.items {
		if it.Agent != "" {
			seenAgents[it.Agent] = true
		}
	}
	m.multiAgent = len(seenAgents) > 1

	width := m.width
	if width <= 0 || width > tmux.AlertsWidth {
		width = tmux.AlertsWidth
	}
	usable := width - 1
	if usable < 1 {
		usable = 1
	}
	summaryWidth := usable - 2
	if summaryWidth < 1 {
		summaryWidth = 1
	}

	m.rows = append(m.rows,
		alertRow{kind: alertRowBlank, item: -1},
		alertRow{kind: alertRowBlank, item: -1},
	)
	for i, it := range m.items {
		m.rows = append(m.rows,
			alertRow{kind: alertRowTop, item: i},
			alertRow{kind: alertRowBadge, item: i},
		)
		for _, line := range wrapSummary(it.Summary, summaryWidth, 4) {
			m.rows = append(m.rows, alertRow{kind: alertRowSummary, text: line, item: i})
		}
		m.rows = append(m.rows, alertRow{kind: alertRowBlank, item: -1})
	}

	if m.cursor >= len(m.items) {
		m.cursor = len(m.items) - 1
	}
}

func (m AlertsModel) visibleBodyRows() int {
	h := m.height - 1
	if m.err != nil {
		h--
	}
	if h < 1 {
		return 1
	}
	return h
}

func (m AlertsModel) maxScroll() int {
	bodyLen := len(m.rows) - 1
	vis := m.visibleBodyRows()
	if bodyLen <= vis {
		return 0
	}
	return bodyLen - vis
}

func (m *AlertsModel) clampScroll() {
	if m.scroll < 0 {
		m.scroll = 0
	}
	if max := m.maxScroll(); m.scroll > max {
		m.scroll = max
	}
	if m.cursor < 0 {
		return
	}
	firstRow, lastRow := -1, -1
	for i, r := range m.rows {
		if r.item == m.cursor && r.kind != alertRowBlank {
			if firstRow == -1 {
				firstRow = i
			}
			lastRow = i
		}
	}
	if firstRow <= 0 {
		return
	}
	topBody, botBody := firstRow-1, lastRow-1
	vis := m.visibleBodyRows()
	if topBody < m.scroll {
		m.scroll = topBody
	} else if botBody >= m.scroll+vis {
		m.scroll = botBody - vis + 1
	}
	if max := m.maxScroll(); m.scroll > max {
		m.scroll = max
	}
}

func formatAge(now time.Time, ts int64) string {
	if ts <= 0 {
		return ""
	}
	secs := now.Unix() - ts
	if secs < 10 {
		return "now"
	}
	if secs < 60 {
		return fmt.Sprintf("%ds", secs)
	}
	if mins := secs / 60; mins < 60 {
		return fmt.Sprintf("%dm", mins)
	}
	if hours := secs / 3600; hours < 24 {
		return fmt.Sprintf("%dh", hours)
	}
	return fmt.Sprintf("%dd", secs/86400)
}

func alertStyle(k alerts.Kind) (glyph string, style lipgloss.Style, label string) {
	switch k {
	case alerts.KindQuestion:
		return "?", styleAlertQuest, "question"
	case alerts.KindError:
		return "✕", styleAlertErr, "error"
	default:
		return "!", styleAlertPerm, "approve"
	}
}

func (m AlertsModel) currentNow() time.Time {
	if m.now != nil {
		return m.now()
	}
	return time.Now()
}

func maxDisplayWidth(s string) int {
	w1 := lipgloss.Width(s)
	w2 := reflowansi.PrintableRuneWidth(s)
	if w2 > w1 {
		return w2
	}
	return w1
}

func truncateIfNeeded(s string, max int) string {
	if max < 1 {
		max = 1
	}
	if maxDisplayWidth(s) <= max {
		return s
	}
	return truncate.StringWithTail(s, uint(max), "…")
}

// wrapSummary wraps plain summary text across at most maxLines lines, keeping
// every line within maxCols display cells under both lipgloss and reflow.
func wrapSummary(text string, maxCols, maxLines int) []string {
	text = strings.TrimSpace(text)
	if text == "" || maxCols < 1 || maxLines < 1 {
		return nil
	}

	runes := []rune(text)
	var lines []string
	i := 0
	for i < len(runes) && len(lines) < maxLines {
		for i < len(runes) && unicode.IsSpace(runes[i]) {
			i++
		}
		if i >= len(runes) {
			break
		}

		// Last allowed line: append "…" if the remainder does not fit cleanly.
		if len(lines) == maxLines-1 {
			rem := strings.TrimSpace(string(runes[i:]))
			if maxDisplayWidth(rem) <= maxCols {
				lines = append(lines, rem)
				break
			}
			var out []rune
			w := 0
			for _, r := range []rune(rem) {
				rw := maxDisplayWidth(string(r))
				if w+rw > maxCols-1 {
					break
				}
				out = append(out, r)
				w += rw
			}
			lines = append(lines, strings.TrimRightFunc(string(out), unicode.IsSpace)+"…")
			break
		}

		w := 0
		end := i
		lastSpace := -1
		for end < len(runes) {
			rw := maxDisplayWidth(string(runes[end]))
			if w+rw > maxCols {
				break
			}
			if unicode.IsSpace(runes[end]) {
				lastSpace = end
			}
			w += rw
			end++
		}
		if end == i {
			end = i + 1
		} else if end < len(runes) && !unicode.IsSpace(runes[end]) && lastSpace > i {
			end = lastSpace
		}
		chunk := strings.TrimSpace(string(runes[i:end]))
		if chunk != "" {
			lines = append(lines, chunk)
		}
		i = end
	}
	return lines
}

func (m AlertsModel) View() string {
	width := m.width
	if width <= 0 || width > tmux.AlertsWidth {
		width = tmux.AlertsWidth
	}
	w := uint(width - 1)
	if w < 1 {
		w = 1
	}
	var b strings.Builder
	writeLine := func(s string) {
		b.WriteString(truncateIfNeeded(s, int(w)))
		b.WriteString("\n")
	}

	header := styleHeader.Render(" Pier — actions")
	if len(m.items) > 0 {
		header += " " + styleAlertBadge.Render(fmt.Sprintf("!%d", len(m.items)))
	}
	writeLine(header)

	var body []alertRow
	if len(m.rows) > 1 {
		body = m.rows[1:]
	}
	start := m.scroll
	if start < 0 {
		start = 0
	}
	if start > len(body) {
		start = len(body)
	}
	end := start + m.visibleBodyRows()
	if end > len(body) {
		end = len(body)
	}
	now := m.currentNow()

	for _, r := range body[start:end] {
		switch r.kind {
		case alertRowBlank:
			writeLine("")

		case alertRowTop:
			it := m.items[r.item]
			glyph, gStyle, _ := alertStyle(it.Kind)
			age := formatAge(now, it.TS)
			isCurrent := m.session != "" && it.Pane.Session == m.session

			edge := " "
			if isCurrent {
				edge = styleAlertCurrent.Render("▌")
			}
			prefix := edge + gStyle.Render(glyph) + " "

			name := it.Session
			if m.multiAgent && it.Agent != "" {
				name = shortAgentTag(it.Agent) + ":" + name
			}
			if isCurrent {
				name = styleAlertCurrent.Render(name)
			}

			var line string
			if age != "" {
				rightW := maxDisplayWidth(age)
				leftMax := int(w) - rightW - 1
				if leftMax < 1 {
					leftMax = 1
				}
				left := truncateIfNeeded(prefix+name, leftMax)
				pad := int(w) - maxDisplayWidth(left) - rightW
				if pad < 1 {
					pad = 1
				}
				line = left + strings.Repeat(" ", pad) + styleDim.Render(age)
			} else {
				line = prefix + name
			}
			if r.item == m.cursor {
				line = styleCursor.Render(truncateIfNeeded(line, int(w)))
			}
			writeLine(line)

		case alertRowBadge:
			it := m.items[r.item]
			_, lStyle, label := alertStyle(it.Kind)
			line := "  " + lStyle.Render(label)
			if it.Tool != "" {
				line += styleDim.Render(" · ") + styleAlertTool.Render(it.Tool)
			}
			if r.item == m.cursor {
				line = styleCursor.Render(truncateIfNeeded(line, int(w)))
			}
			writeLine(line)

		case alertRowSummary:
			line := "  " + r.text
			if r.item == m.cursor {
				line = styleCursor.Render(truncateIfNeeded(line, int(w)))
			}
			writeLine(line)
		}
	}

	if m.err != nil {
		writeLine(styleErr.Render(truncateErr(m.err)))
	}
	return strings.TrimSuffix(b.String(), "\n")
}
