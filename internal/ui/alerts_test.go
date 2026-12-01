package ui

import (
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	reflowansi "github.com/muesli/reflow/ansi"

	"pier/internal/alerts"
	"pier/internal/state"
	"pier/internal/tmux"
)

func TestAlertsOnlyShowsActionableCardsAndWrapsSummary(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	m := AlertsModel{
		session: "current",
		cursor:  -1,
		width:   tmux.AlertsWidth,
		height:  40,
		now:     func() time.Time { return now },
		panes: []tmux.Pane{
			{ID: "%1", Session: "shell-only", Command: "zsh"},
			{ID: "%2", Session: "left-bar", Command: "pier", Sidebar: true, Role: tmux.RoleSidebar},
			{ID: "%3", Session: "done-sess", Command: "claude"},
			{ID: "%4", Session: "working-sess", Command: "agy"},
			{ID: "%5", Session: "unknown-sess", Command: "codex"},
			{ID: "%6", Session: "current", Command: "claude"},
			{ID: "%7", Session: "api", Command: "claude"},
			{ID: "%8", Session: "web", Command: "agy"},
		},
		states: map[string]state.PaneState{
			"%3": {Pane: "%3", State: state.Waiting, LastPrompt: "finish tests", TS: now.Unix() - 120},
			"%4": {Pane: "%4", State: state.Working, LastPrompt: "implement ui", TS: now.Unix() - 5},
			"%6": {
				Pane:      "%6",
				State:     state.Permission,
				AlertKind: "permission",
				AlertTool: "Bash",
				Alert:     "git push origin feature/alerts-pane --force-with-lease",
				TS:        now.Unix() - 15,
			},
			"%7": {
				Pane:      "%7",
				State:     state.Permission,
				AlertKind: "question",
				Alert:     "어떤 데이터베이스 마이그레이션 전략으로 진행할지 선택해주세요",
				TS:        now.Unix() - 60,
			},
			"%8": {
				Pane:      "%8",
				State:     state.Waiting,
				Error:     true,
				AlertKind: "error",
				Alert:     "rate limit exceeded while calling upstream model",
				TS:        now.Unix() - 30,
			},
		},
	}

	m.buildAlertRows()

	wantOrder := []string{"current", "api", "web"}
	if len(m.items) != len(wantOrder) {
		t.Fatalf("got %d actionable items, want %d: %+v", len(m.items), len(wantOrder), m.items)
	}
	for i, want := range wantOrder {
		if m.items[i].Pane.Session != want {
			t.Errorf("items[%d] = %s, want %s", i, m.items[i].Pane.Session, want)
		}
	}

	v := m.View()
	if !strings.Contains(v, "Pier — actions") || !strings.Contains(v, "!3") {
		t.Errorf("header should show !3 badge:\n%s", v)
	}
	for _, hidden := range []string{"shell-only", "left-bar", "done-sess", "working-sess", "unknown-sess"} {
		if strings.Contains(v, hidden) {
			t.Errorf("non-actionable session %q must not appear:\n%s", hidden, v)
		}
	}
	for _, want := range []string{"claude:current", "claude:api", "agy:web", "approve · Bash", "--force-with-lease", "question", "error", "15s", "1m", "30s"} {
		if !strings.Contains(v, want) {
			t.Errorf("expected %q in multi-line action cards:\n%s", want, v)
		}
	}
	if strings.Contains(v, "cl:current") || strings.Contains(v, "cl:api") {
		t.Errorf("must use claude: prefix, not cl::\n%s", v)
	}
	for _, line := range strings.Split(v, "\n") {
		if w := lipgloss.Width(line); w > 29 {
			t.Errorf("line %d cols wide (lipgloss), over 29: %q", w, line)
		}
		if w := reflowansi.PrintableRuneWidth(line); w > 29 {
			t.Errorf("line %d cols wide (reflow), over 29: %q", w, line)
		}
	}
}

func TestAlertsAutoClosesWhenZeroActionable(t *testing.T) {
	m := AlertsModel{
		paneID:  "%9",
		session: "pier",
		home:    t.TempDir(),
		width:   tmux.AlertsWidth,
		height:  20,
		states:  map[string]state.PaneState{},
	}
	_, cmd := m.Update(refreshMsg{
		panes: []tmux.Pane{
			{ID: "%1", Session: "pier", Command: "claude"},
			{ID: "%9", Session: "pier", Command: "pier", Sidebar: true, Role: tmux.RoleAlerts},
		},
		states: map[string]state.PaneState{
			"%1": {Pane: "%1", State: state.Working, LastPrompt: "running", TS: 100},
		},
	})
	if cmd == nil {
		t.Fatal("expected tea.Quit cmd when 0 actionable alerts exist")
	}
	if _, ok := cmd().(tea.QuitMsg); !ok {
		t.Fatalf("expected tea.QuitMsg, got %T", cmd())
	}
}

func TestAlertsCardClickAndScrollMapping(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	m := AlertsModel{
		cursor: -1,
		width:  tmux.AlertsWidth,
		height: 8, // header + 7 body rows
		now:    func() time.Time { return now },
		panes: []tmux.Pane{
			{ID: "%1", Session: "s1", Command: "claude"},
			{ID: "%2", Session: "s2", Command: "claude"},
		},
		states: map[string]state.PaneState{
			"%1": {
				Pane:      "%1",
				State:     state.Permission,
				AlertKind: "permission",
				AlertTool: "Bash",
				Alert:     "first very long command line that wraps across multiple lines in the card",
				TS:        now.Unix() - 10,
			},
			"%2": {
				Pane:      "%2",
				State:     state.Permission,
				AlertKind: "permission",
				AlertTool: "Edit",
				Alert:     "second_file_with_long_summary_to_scroll_cleanly.go",
				TS:        now.Unix() - 20,
			},
		},
	}
	m.buildAlertRows()

	var topCount, badgeCount, summaryCount int
	for i := 1; i < len(m.rows); i++ {
		if m.rows[i].item == 0 {
			switch m.rows[i].kind {
			case alertRowTop:
				topCount++
			case alertRowBadge:
				badgeCount++
			case alertRowSummary:
				summaryCount++
			}
		}
	}
	if topCount != 1 || badgeCount != 1 || summaryCount < 2 {
		t.Fatalf("expected multi-line card rows for item 0: top=%d badge=%d summary=%d", topCount, badgeCount, summaryCount)
	}

	// j twice selects item 1 and scrolls so its summary is visible.
	for i := 0; i < 2; i++ {
		mm, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'j'}})
		m = mm.(AlertsModel)
	}
	if m.cursor != 1 {
		t.Fatalf("cursor = %d, want 1", m.cursor)
	}
	v := m.View()
	if !strings.Contains(v, "s2") || !strings.Contains(v, "Edit") || !strings.Contains(v, "second_file") {
		t.Errorf("scrolling to second card should keep top, badge, and summary visible:\n%s", v)
	}
}

func TestAlertsAloneCheckQuitsWhenOnlySidebarsLeft(t *testing.T) {
	m := AlertsModel{
		paneID:  "%9",
		session: "pier",
		home:    t.TempDir(),
		width:   tmux.AlertsWidth,
		height:  20,
		states:  map[string]state.PaneState{},
	}
	_, cmd := m.Update(refreshMsg{
		panes: []tmux.Pane{
			{ID: "%8", Session: "pier", Command: "pier", Sidebar: true, Role: tmux.RoleSidebar},
			{ID: "%9", Session: "pier", Command: "pier", Sidebar: true, Role: tmux.RoleAlerts},
			{ID: "%10", Session: "other", Command: "claude"},
		},
		states: map[string]state.PaneState{
			"%10": {Pane: "%10", State: state.Permission, AlertKind: "permission", Alert: "approve", TS: 100},
		},
	})
	if cmd == nil {
		t.Fatal("expected tea.Quit cmd when no non-sidebar panes remain in session")
	}
	if _, ok := cmd().(tea.QuitMsg); !ok {
		t.Fatalf("expected tea.QuitMsg, got %T", cmd())
	}
}

func TestFormatAge(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	cases := []struct {
		ts   int64
		want string
	}{
		{0, ""},
		{now.Unix() - 3, "now"},
		{now.Unix() - 45, "45s"},
		{now.Unix() - 5*60, "5m"},
		{now.Unix() - 3*3600, "3h"},
		{now.Unix() - 2*86400, "2d"},
	}
	for _, tc := range cases {
		if got := formatAge(now, tc.ts); got != tc.want {
			t.Errorf("formatAge(%d) = %q, want %q", tc.ts, got, tc.want)
		}
	}
}

func TestAlertsDismissQuestionClearsAndRecordsDismissedTS(t *testing.T) {
	xdg := t.TempDir()
	t.Setenv("XDG_STATE_HOME", xdg)
	t.Setenv("TMUX_PANE", "%51")
	if err := state.Record(state.Dir(), "stop", []byte(`{"conversationId":"c-q"}`)); err != nil {
		t.Fatal(err)
	}

	home := t.TempDir()
	m := AlertsModel{
		home:   home,
		width:  tmux.AlertsWidth,
		height: 20,
		panes:  []tmux.Pane{{ID: "%51", Session: "dev-4", Command: "agy"}},
	}
	m.items = []alerts.Item{{
		Pane:    tmux.Pane{ID: "%51", Session: "dev-4", Command: "agy"},
		Session: "dev-4",
		Agent:   "agy",
		Kind:    alerts.KindQuestion,
		Summary: "push 할까요?",
		TS:      1796050418,
	}}
	m.cursor = -1

	_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'d'}})
	if cmd == nil {
		t.Fatal("expected refreshAlerts cmd after pressing d on question card")
	}
	st := state.ReadAll(state.Dir())["%51"]
	if st.DismissedTS != 1796050418 {
		t.Fatalf("DismissedTS = %d, want 1796050418", st.DismissedTS)
	}
}
