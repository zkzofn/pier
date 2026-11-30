package alerts

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"pier/internal/state"
	"pier/internal/tmux"
)

func TestCollectFiltersAndSortsOnlyActionable(t *testing.T) {
	panes := []tmux.Pane{
		{ID: "%1", Session: "shell-sess", Command: "zsh"},
		{ID: "%2", Session: "sidebar", Command: "pier", Sidebar: true, Role: tmux.RoleSidebar},
		{ID: "%3", Session: "working-claude", Command: "claude"},
		{ID: "%4", Session: "done-claude", Command: "claude"},
		{ID: "%5", Session: "idle-claude", Command: "claude"},
		{ID: "%6", Session: "unknown-codex", Command: "codex"},
		{ID: "%7", Session: "perm-old", Command: "claude"},
		{ID: "%8", Session: "quest-new", Command: "claude"},
		{ID: "%9", Session: "err-agy", Command: "agy"},
	}
	states := map[string]state.PaneState{
		"%3": {Pane: "%3", State: state.Working, LastPrompt: "coding", TS: 500},
		"%4": {Pane: "%4", State: state.Waiting, LastPrompt: "done", TS: 400},
		"%5": {Pane: "%5", State: state.Waiting, Fresh: true, TS: 450},
		"%7": {Pane: "%7", State: state.Permission, AlertKind: "permission", AlertTool: "Edit", Alert: "ui.go", TS: 100},
		"%8": {Pane: "%8", State: state.Permission, AlertKind: "question", Alert: "Choose environment", TS: 300},
		"%9": {Pane: "%9", State: state.Waiting, Error: true, AlertKind: "error", Alert: "rate limit", TS: 600},
	}

	got := Collect(panes, states, nil, "")
	if len(got) != 3 {
		t.Fatalf("got %d actionable items, want 3: %+v", len(got), got)
	}
	wantSessions := []string{"quest-new", "perm-old", "err-agy"}
	for i, want := range wantSessions {
		if got[i].Session != want {
			t.Errorf("got[%d].Session = %q, want %q", i, got[i].Session, want)
		}
	}
	if got[0].Kind != KindQuestion || got[0].Summary != "Choose environment" {
		t.Errorf("got[0] = %+v, want question", got[0])
	}
	if got[1].Kind != KindPermission || got[1].Tool != "Edit" || got[1].Summary != "ui.go" {
		t.Errorf("got[1] = %+v, want Edit permission", got[1])
	}
	if got[2].Kind != KindError || got[2].Summary != "rate limit" {
		t.Errorf("got[2] = %+v, want error", got[2])
	}
}

func TestCollectAgyAskQuestionFromTranscript(t *testing.T) {
	home := t.TempDir()
	sid := "conv-ask-1"
	logDir := filepath.Join(home, ".gemini", "antigravity-cli", "brain", sid, ".system_generated", "logs")
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		t.Fatal(err)
	}
	transcript := filepath.Join(logDir, "transcript.jsonl")

	// Live agy stores ask_question args.questions as a JSON string.
	stepAsk := `{"step_index":10,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-30T10:00:00Z","tool_calls":[{"name":"ask_question","args":{"questions":"[{\"question\":\"어느 배치 방식을 원하시나요?\"},{\"question\":\"알림 정렬은요?\"}]"}}]}` + "\n"
	if err := os.WriteFile(transcript, []byte(stepAsk), 0o644); err != nil {
		t.Fatal(err)
	}

	panes := []tmux.Pane{{ID: "%12", Session: "pier", Command: "agy"}}
	states := map[string]state.PaneState{
		"%12": {Pane: "%12", State: state.Working, SessionID: sid, TS: 100},
	}

	got := Collect(panes, states, nil, home)
	if len(got) != 1 {
		t.Fatalf("expected 1 ask_question alert, got %+v", got)
	}
	if got[0].Kind != KindQuestion {
		t.Errorf("Kind = %q, want question", got[0].Kind)
	}
	if !strings.Contains(got[0].Summary, "어느 배치 방식을 원하시나요?") || !strings.Contains(got[0].Summary, "(+1)") {
		t.Errorf("unexpected Summary = %q", got[0].Summary)
	}

	// Once the user answers, agy appends a GENERIC response step -> no longer actionable.
	stepAnswer := `{"step_index":11,"type":"GENERIC","status":"DONE","created_at":"2026-11-30T10:01:00Z","content":"1번 선택"}` + "\n"
	if err := os.WriteFile(transcript, []byte(stepAsk+stepAnswer), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := Collect(panes, states, nil, home); len(got) != 0 {
		t.Fatalf("answered ask_question should clear, got %+v", got)
	}

	// If args.questions is a raw JSON array (not stringified) and TranscriptPath is set directly:
	customPath := filepath.Join(t.TempDir(), "custom-transcript.jsonl")
	stepArr := `{"step_index":12,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-30T10:02:00Z","tool_calls":[{"name":"ask_question","args":{"questions":[{"question":"진행할까요?"}]}}]}` + "\n"
	if err := os.WriteFile(customPath, []byte(stepArr), 0o644); err != nil {
		t.Fatal(err)
	}
	states["%12"] = state.PaneState{Pane: "%12", State: state.Working, SessionID: sid, TranscriptPath: customPath, TS: 200}
	got = Collect(panes, states, nil, home)
	if len(got) != 1 || got[0].Summary != "진행할까요?" {
		t.Fatalf("expected raw array question from TranscriptPath, got %+v", got)
	}
}

func TestHasActionableFalseWhenEmpty(t *testing.T) {
	panes := []tmux.Pane{
		{ID: "%1", Session: "a", Command: "claude"},
		{ID: "%2", Session: "b", Command: "agy"},
	}
	states := map[string]state.PaneState{
		"%1": {Pane: "%1", State: state.Working, TS: 100},
		"%2": {Pane: "%2", State: state.Waiting, LastPrompt: "finished", TS: 200},
	}
	if HasActionable(panes, states, nil, "") {
		t.Fatal("expected HasActionable false for normal working/waiting panes")
	}
}
