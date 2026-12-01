package ui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"pier/internal/discover"
	"pier/internal/state"
	"pier/internal/tmux"
)

func writeTranscript(t *testing.T, lines string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "session.jsonl")
	if err := os.WriteFile(path, []byte(lines), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// The keys popup is 46 wide with no truncation — every rendered line must
// fit (45 usable, matching the ambiguous-width guard used elsewhere).
func TestKeysContentFitsPopup(t *testing.T) {
	c := keysContent()
	for _, line := range strings.Split(c, "\n") {
		if w := lipgloss.Width(line); w > 45 {
			t.Errorf("line %d cols wide, over 45: %q", w, line)
		}
	}
	// The popup is 31 tall (2 for the border): the content must fit too.
	if n := strings.Count(c, "\n") + 1; n > 29 {
		t.Errorf("keys content is %d lines, over 29", n)
	}
	if !strings.Contains(c, "prefix a") {
		t.Error("cheatsheet should list prefix a for the alerts panel")
	}
}

func TestTitleFromTranscriptPrefersAITitle(t *testing.T) {
	path := writeTranscript(t, `{"type":"user","message":{"role":"user","content":"첫 질문"}}
{"type":"ai-title","aiTitle":"세션 요약 제목"}
`)
	if got := titleFromTranscript(path); got != "세션 요약 제목" {
		t.Errorf("got %q, want the ai-title", got)
	}
}

func TestTitleFromTranscriptFallsBackToFirstPrompt(t *testing.T) {
	path := writeTranscript(t, `{"type":"last-prompt","leafUuid":"x"}
{"type":"file-history-snapshot","messageId":"m"}
{"type":"user","isMeta":true,"message":{"role":"user","content":"meta noise"}}
{"type":"user","message":{"role":"user","content":"<teammate-message teammate_id=\"team-lead\">\n조사해줘: hooks 문서 확인\n</teammate-message>"}}
{"type":"user","message":{"role":"user","content":"두번째 질문"}}
`)
	if got := titleFromTranscript(path); got != "조사해줘: hooks 문서 확인" {
		t.Errorf("got %q, want the first real user message with tags stripped", got)
	}
}

func TestTitleFromTranscriptBlockContent(t *testing.T) {
	path := writeTranscript(t, `{"type":"user","message":{"role":"user","content":[{"type":"tool_result","content":"x"},{"type":"text","text":"블록 형태 질문"}]}}
`)
	if got := titleFromTranscript(path); got != "블록 형태 질문" {
		t.Errorf("got %q, want text extracted from block content", got)
	}
}

func TestTitleFromTranscriptEmptySession(t *testing.T) {
	// A freshly /clear-ed session: records exist but no user prompt yet.
	path := writeTranscript(t, `{"type":"last-prompt","leafUuid":"x"}
{"type":"mode","mode":"normal"}
`)
	if got := titleFromTranscript(path); got != "" {
		t.Errorf("got %q, want empty for a promptless session", got)
	}
}

func TestKeysContentSaysTerminal(t *testing.T) {
	c := keysContent()
	if strings.Contains(c, "shell") {
		t.Errorf("cheatsheet still says shell:\n%s", c)
	}
	if !strings.Contains(c, "terminal session") {
		t.Error("cheatsheet should describe ^S / $ as a terminal session")
	}
}

// The cheatsheet must teach the picker's mental model — keys live inside
// the popup and act on the ▸ row — and cover ^T, or nobody finds it.
func TestKeysContentTeachesRowModel(t *testing.T) {
	c := keysContent()
	if !strings.Contains(c, "keys act on the ▸ row") {
		t.Error("picker section should say keys act on the ▸ row")
	}
	if !strings.Contains(c, "^T") {
		t.Error("picker section should list ^T (telegram)")
	}
	if !strings.Contains(c, "^A") {
		t.Error("picker section should list ^A (switch agent)")
	}
}

func TestSidebarUpdateRow(t *testing.T) {
	m := Model{cursor: -1, width: 30, height: 40, states: map[string]state.PaneState{}, titles: map[string]string{}}
	m.buildRows()
	last := m.rows[len(m.rows)-1]
	if last.kind != rowHelp {
		t.Fatalf("without a known update the last row is help, got %v", last.kind)
	}

	m.latest = "1.1.0"
	m.buildRows()
	last = m.rows[len(m.rows)-1]
	if last.kind != rowUpdate || last.text != "1.1.0" {
		t.Fatalf("update row missing: %+v", last)
	}
	v := m.View()
	if !strings.Contains(v, "↑ 1.1.0 · pier upgrade") {
		t.Errorf("view should name the version and the command:\n%s", v)
	}
	for _, line := range strings.Split(v, "\n") {
		if w := lipgloss.Width(line); w > 29 {
			t.Errorf("line %d cols wide, over the sidebar's 29: %q", w, line)
		}
	}
}

func TestSidebarScrollAndMultiAgentTags(t *testing.T) {
	m := Model{
		cursor: -1,
		width:  30,
		height: 6, // header + 5 body rows
		groups: []discover.Worktree{
			{
				Path: "/dev/a", Branch: "main",
				Instances: []tmux.Pane{
					{ID: "%1", Session: "a1", Command: "claude"},
					{ID: "%2", Session: "a2", Command: "agy"},
				},
			},
			{
				Path: "/dev/b", Branch: "dev",
				Instances: []tmux.Pane{
					{ID: "%3", Session: "b1", Command: "claude"},
				},
			},
		},
		states: map[string]state.PaneState{},
		titles: map[string]string{},
	}
	m.buildRows()
	if !m.multiAgent {
		t.Fatal("expected multiAgent = true when claude and agy coexist")
	}
	v := m.View()
	if !strings.Contains(v, "claude: a1") || !strings.Contains(v, "agy: a2") {
		t.Errorf("multi-agent view should show claude:/agy: tags:\n%s", v)
	}
	if strings.Contains(v, "? help") {
		t.Errorf("with height=6, bottom help row should be clipped before scrolling:\n%s", v)
	}

	// Scroll down via mouse wheel until the bottom actions appear.
	for i := 0; i < 10; i++ {
		mm, _ := m.Update(tea.MouseMsg{Action: tea.MouseActionPress, Button: tea.MouseButtonWheelDown})
		m = mm.(Model)
	}
	if !strings.Contains(m.View(), "? help") {
		t.Errorf("after scrolling down, ? help should be visible:\n%s", m.View())
	}

	// Keyboard j scrolls to keep cursor visible.
	m.scroll = 0
	for i := 0; i < 3; i++ {
		mm, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'j'}})
		m = mm.(Model)
	}
	if m.cursor != 2 || !strings.Contains(m.View(), "b1") {
		t.Errorf("cursor=%d scroll=%d view should show b1:\n%s", m.cursor, m.scroll, m.View())
	}
}

func TestAgySessionTitle(t *testing.T) {
	path := filepath.Join(t.TempDir(), "conversation_metadata.json")
	data := `{"conversations":{"conv-1":{"summary":{"Title":"Fix login bug","Preview":"ignored"}}}}`
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := agySessionTitle(path, "conv-1"); got != "Fix login bug" {
		t.Errorf("agySessionTitle = %q, want Fix login bug", got)
	}
	if got := agySessionTitle(path, "missing"); got != "" {
		t.Errorf("missing id should return empty, got %q", got)
	}
}
