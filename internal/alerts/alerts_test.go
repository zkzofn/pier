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

func TestCollectAgyAskQuestionFromTranscriptAndSiblingResolution(t *testing.T) {
	home := t.TempDir()
	sid := "conv-ask-1"
	logDir := filepath.Join(home, ".gemini", "antigravity-cli", "brain", sid, ".system_generated", "logs")
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		t.Fatal(err)
	}
	transcript := filepath.Join(logDir, "transcript.jsonl")
	fullTranscript := filepath.Join(logDir, "transcript_full.jsonl")

	// Live agy stores ask_question args.questions as a JSON string, and hook may point at transcript_full.jsonl.
	stepAsk := `{"step_index":10,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-30T10:00:00Z","tool_calls":[{"name":"ask_question","args":{"questions":"[{\"question\":\"어느 배치 방식을 원하시나요?\"},{\"question\":\"알림 정렬은요?\"}]"}}]}` + "\n"
	if err := os.WriteFile(transcript, []byte(stepAsk), 0o644); err != nil {
		t.Fatal(err)
	}
	// Put an unrelated old line in transcript_full.jsonl to prove compact transcript.jsonl is preferred.
	if err := os.WriteFile(fullTranscript, []byte(`{"step_index":1,"type":"GENERIC"}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	panes := []tmux.Pane{{ID: "%12", Session: "pier", Command: "agy"}}
	states := map[string]state.PaneState{
		"%12": {Pane: "%12", State: state.Working, SessionID: sid, TranscriptPath: fullTranscript, TS: 100},
	}

	got := Collect(panes, states, nil, home)
	if len(got) != 1 {
		t.Fatalf("expected 1 ask_question alert via sibling transcript.jsonl, got %+v", got)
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

func TestCollectWaitingQuestionAgyAndDismiss(t *testing.T) {
	home := t.TempDir()
	logDir := filepath.Join(home, ".gemini", "antigravity-cli", "brain", "conv-w1", ".system_generated", "logs")
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		t.Fatal(err)
	}
	transcript := filepath.Join(logDir, "transcript.jsonl")
	fullTranscript := filepath.Join(logDir, "transcript_full.jsonl")
	if err := os.WriteFile(fullTranscript, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Confirmation question after horizontal rule with markdown formatting.
	content := `{"step_index":196,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-30T14:53:32Z","content":"3. 검증 완료\n\n---\n\n이 상태에서 **` + "`git -C ~/.claude push origin main`" + `** 까지 실행할까요?"}` + "\n"
	if err := os.WriteFile(transcript, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}

	panes := []tmux.Pane{{ID: "%20", Session: "dev-4", Command: "agy"}}
	states := map[string]state.PaneState{
		"%20": {Pane: "%20", State: state.Waiting, SessionID: "conv-w1", TranscriptPath: fullTranscript, TS: 100},
	}

	got := Collect(panes, states, nil, home)
	if len(got) != 1 {
		t.Fatalf("expected 1 waiting question alert, got %+v", got)
	}
	wantSummary := "이 상태에서 git -C ~/.claude push origin main 까지 실행할까요?"
	if got[0].Kind != KindQuestion || got[0].Summary != wantSummary {
		t.Fatalf("got = %+v, want Kind=question Summary=%q", got[0], wantSummary)
	}

	// Dismissing this turn suppresses it when DismissedTS >= got[0].TS.
	states["%20"] = state.PaneState{
		Pane: "%20", State: state.Waiting, SessionID: "conv-w1",
		TranscriptPath: fullTranscript, DismissedTS: got[0].TS, TS: 100,
	}
	if suppressed := Collect(panes, states, nil, home); len(suppressed) != 0 {
		t.Fatalf("expected dismissed turn to stay hidden, got %+v", suppressed)
	}

	// A newer question turn (later timestamp) appears again even if DismissedTS was older.
	newerContent := `{"step_index":198,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-30T14:55:00Z","content":"지금 바로 배포할까요?"}` + "\n"
	if err := os.WriteFile(transcript, []byte(content+newerContent), 0o644); err != nil {
		t.Fatal(err)
	}
	got = Collect(panes, states, nil, home)
	if len(got) != 1 || got[0].Summary != "지금 바로 배포할까요?" {
		t.Fatalf("newer question turn should re-surface, got %+v", got)
	}
}

func TestCollectWaitingIgnoresNonQuestionsAndCodeBlocks(t *testing.T) {
	home := t.TempDir()
	logDir := filepath.Join(home, ".gemini", "antigravity-cli", "brain", "conv-done", ".system_generated", "logs")
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		t.Fatal(err)
	}
	transcript := filepath.Join(logDir, "transcript.jsonl")

	// Trailing code block with '?' inside, followed by declarative closing sentence.
	content := `{"step_index":10,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-30T15:00:00Z","content":"수정 완료했습니다.\n` + "```sh\ncurl \"https://example.com?foo=bar\"\n```" + `\n원하시면 나중에 정리하시면 됩니다."}` + "\n"
	if err := os.WriteFile(transcript, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}

	panes := []tmux.Pane{{ID: "%21", Session: "dev-3", Command: "agy"}}
	states := map[string]state.PaneState{
		"%21": {Pane: "%21", State: state.Waiting, SessionID: "conv-done", TranscriptPath: transcript, TS: 100},
	}
	if got := Collect(panes, states, nil, home); len(got) != 0 {
		t.Fatalf("declarative completion should not trigger question alert, got %+v", got)
	}

	// Code block alone containing '?' at the very end should also NOT trigger.
	codeOnly := `{"step_index":11,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-30T15:01:00Z","content":"확인 결과입니다.\n` + "```go\nif ok {\n  // why?\n}\n```" + `"}` + "\n"
	if err := os.WriteFile(transcript, []byte(codeOnly), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := Collect(panes, states, nil, home); len(got) != 0 {
		t.Fatalf("question inside fenced code block must not trigger, got %+v", got)
	}
}

func TestCollectWaitingQuestionClaude(t *testing.T) {
	home := t.TempDir()
	cwd := "/Users/j/dev/api"
	projDir := filepath.Join(home, ".claude", "projects", "-Users-j-dev-api")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sid := "claude-s1"
	transcript := filepath.Join(projDir, sid+".jsonl")
	lines := strings.Join([]string{
		`{"type":"user","timestamp":"2026-11-30T15:00:00Z","message":{"role":"user","content":"Check tests"}}`,
		`{"type":"assistant","timestamp":"2026-11-30T15:00:05Z","message":{"role":"assistant","content":[{"type":"thinking","text":"..."},{"type":"text","text":"Tests passed.\n\nShould I push the branch?"}]}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(transcript, []byte(lines), 0o644); err != nil {
		t.Fatal(err)
	}

	panes := []tmux.Pane{{ID: "%30", Session: "api", Command: "2.1.332"}}
	states := map[string]state.PaneState{
		"%30": {Pane: "%30", State: state.Waiting, SessionID: sid, CWD: cwd, TS: 100},
	}
	got := Collect(panes, states, nil, home)
	if len(got) != 1 || got[0].Kind != KindQuestion || got[0].Summary != "Should I push the branch?" {
		t.Fatalf("expected Claude waiting question, got %+v", got)
	}

	// After a non-question assistant reply following user answer, no alert fires.
	lines += `{"type":"user","timestamp":"2026-11-30T15:01:00Z","message":{"role":"user","content":"Yes"}}` + "\n"
	lines += `{"type":"assistant","timestamp":"2026-11-30T15:01:10Z","message":{"role":"assistant","content":[{"type":"text","text":"Pushed to origin."}]}}` + "\n"
	if err := os.WriteFile(transcript, []byte(lines), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := Collect(panes, states, nil, home); len(got) != 0 {
		t.Fatalf("declarative Claude reply should not trigger, got %+v", got)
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
