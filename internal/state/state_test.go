package state

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestForEvent(t *testing.T) {
	cases := map[string]string{
		"user-prompt-submit": Working,
		"pre-tool-use":       Working,
		"post-tool-use":      Working,
		"stop":               Waiting,
		"permission-request": Permission,
		"session-start":      Waiting,
		"unknown":            "",
	}
	for ev, want := range cases {
		if got := ForEvent(ev); got != want {
			t.Errorf("ForEvent(%q) = %q, want %q", ev, got, want)
		}
	}
}

func TestRecordAndReadAll(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TMUX_PANE", "%42")

	payload := []byte(`{"session_id":"abc-123","cwd":"/dev/web","hook_event_name":"UserPromptSubmit","prompt":"fix the login bug"}`)
	if err := Record(dir, "user-prompt-submit", payload); err != nil {
		t.Fatal(err)
	}
	states := ReadAll(dir)
	st, ok := states["%42"]
	if !ok {
		t.Fatalf("no state for %%42: %v", states)
	}
	if st.State != Working || st.SessionID != "abc-123" || st.CWD != "/dev/web" {
		t.Errorf("wrong state: %+v", st)
	}
	if st.LastPrompt != "fix the login bug" {
		t.Errorf("LastPrompt = %q, want the submitted prompt", st.LastPrompt)
	}

	// Same state again: file should not be rewritten (mtime noise guard).
	path := filepath.Join(dir, "42.json")
	before, _ := os.Stat(path)
	if err := Record(dir, "pre-tool-use", payload); err != nil { // also maps to working
		t.Fatal(err)
	}
	after, _ := os.Stat(path)
	if !after.ModTime().Equal(before.ModTime()) {
		t.Error("unchanged state should skip the write")
	}

	// Tool use must not clobber the recorded prompt.
	if got := ReadAll(dir)["%42"].LastPrompt; got != "fix the login bug" {
		t.Errorf("LastPrompt after pre-tool-use = %q, want preserved", got)
	}

	// Transition to waiting.
	if err := Record(dir, "stop", payload); err != nil {
		t.Fatal(err)
	}
	if got := ReadAll(dir)["%42"].State; got != Waiting {
		t.Errorf("state = %q, want waiting", got)
	}
}

func TestRecordPromptUpdatesWithoutStateChange(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TMUX_PANE", "%42")

	first := []byte(`{"session_id":"abc","prompt":"first question"}`)
	if err := Record(dir, "user-prompt-submit", first); err != nil {
		t.Fatal(err)
	}
	// A queued prompt submitted mid-turn: state stays working, prompt differs.
	second := []byte(`{"session_id":"abc","prompt":"second question"}`)
	if err := Record(dir, "user-prompt-submit", second); err != nil {
		t.Fatal(err)
	}
	if got := ReadAll(dir)["%42"].LastPrompt; got != "second question" {
		t.Errorf("LastPrompt = %q, want the newer prompt", got)
	}
}

func TestRecordIgnoresTaskNotifications(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TMUX_PANE", "%42")

	if err := Record(dir, "user-prompt-submit", []byte(`{"session_id":"abc","prompt":"실제 지시"}`)); err != nil {
		t.Fatal(err)
	}
	notif := `{"session_id":"abc","prompt":"<task-notification>\nBackground task done\n</task-notification>"}`
	if err := Record(dir, "user-prompt-submit", []byte(notif)); err != nil {
		t.Fatal(err)
	}
	if got := ReadAll(dir)["%42"].LastPrompt; got != "실제 지시" {
		t.Errorf("LastPrompt = %q, want the user instruction kept", got)
	}
}

func TestRecordPromptCondensed(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TMUX_PANE", "%42")

	long := strings.Repeat("한", 200)
	payload := []byte(`{"session_id":"abc","prompt":"\n\n  fix this:  \nsecond line\n` + long + `"}`)
	if err := Record(dir, "user-prompt-submit", payload); err != nil {
		t.Fatal(err)
	}
	if got := ReadAll(dir)["%42"].LastPrompt; got != "fix this:" {
		t.Errorf("LastPrompt = %q, want first non-empty line, trimmed", got)
	}

	payload = []byte(`{"session_id":"abc","prompt":"` + long + `"}`)
	if err := Record(dir, "user-prompt-submit", payload); err != nil {
		t.Fatal(err)
	}
	if got := []rune(ReadAll(dir)["%42"].LastPrompt); len(got) != 120 {
		t.Errorf("LastPrompt length = %d runes, want capped at 120", len(got))
	}
}

func TestLabel(t *testing.T) {
	cases := map[string]string{
		"fix the login bug":                    "fix the login bug",
		"\n\n  spaced  \nsecond":               "spaced",
		"<teammate-message id=\"x\">\ndo the research task\n</teammate-message>": "do the research task",
		"<teammate-message id=\"x\"> inline task":                               "inline task",
		"<command-name>/clear</command-name>":                                   "/clear",
		"<local-command-stdout></local-command-stdout>":                         "",
		"a < b and c > d":                                                       "a < b and c > d",
		"":                                                                      "",
	}
	for in, want := range cases {
		if got := Label(in); got != want {
			t.Errorf("Label(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestRecordSessionStart(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TMUX_PANE", "%42")

	prompt := []byte(`{"session_id":"old-session","prompt":"refactor the auth flow"}`)
	if err := Record(dir, "user-prompt-submit", prompt); err != nil {
		t.Fatal(err)
	}

	// Compaction is not a session boundary: nothing changes.
	compact := []byte(`{"session_id":"old-session","source":"compact"}`)
	if err := Record(dir, "session-start", compact); err != nil {
		t.Fatal(err)
	}
	st := ReadAll(dir)["%42"]
	if st.State != Working || st.LastPrompt != "refactor the auth flow" {
		t.Errorf("compact should be ignored, got %+v", st)
	}

	// /clear starts a new session: prompt blanks, fresh set — the sidebar
	// must not resurrect a title carried into the new transcript.
	clear := []byte(`{"session_id":"new-session","source":"clear"}`)
	if err := Record(dir, "session-start", clear); err != nil {
		t.Fatal(err)
	}
	st = ReadAll(dir)["%42"]
	if st.State != Waiting || st.SessionID != "new-session" || st.LastPrompt != "" || !st.Fresh {
		t.Errorf("clear should blank the prompt and mark fresh, got %+v", st)
	}

	// A resumed conversation keeps its transcript title (not fresh).
	resume := []byte(`{"session_id":"resumed","source":"resume"}`)
	if err := Record(dir, "session-start", resume); err != nil {
		t.Fatal(err)
	}
	if st = ReadAll(dir)["%42"]; st.Fresh {
		t.Errorf("resume should not be fresh, got %+v", st)
	}

	// The next real prompt takes over from fresh.
	if err := Record(dir, "user-prompt-submit", []byte(`{"session_id":"resumed","prompt":"다음 질문"}`)); err != nil {
		t.Fatal(err)
	}
	if st = ReadAll(dir)["%42"]; st.Fresh || st.LastPrompt != "다음 질문" {
		t.Errorf("prompt should clear fresh and set the label, got %+v", st)
	}
}

func TestRecordOutsideTmux(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TMUX_PANE", "")
	if err := Record(dir, "stop", []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Error("outside tmux should write nothing")
	}
}

func TestCleanup(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TMUX_PANE", "%7")
	if err := Record(dir, "stop", []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	Cleanup(dir, map[string]bool{"%7": true})
	if len(ReadAll(dir)) != 1 {
		t.Error("live pane state should survive cleanup")
	}
	Cleanup(dir, map[string]bool{})
	if len(ReadAll(dir)) != 0 {
		t.Error("dead pane state should be removed")
	}
}

func TestDirUnderRoot(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", "/x/state")
	if got := Root(); got != "/x/state/pier" {
		t.Errorf("Root = %q", got)
	}
	if got := Dir(); got != "/x/state/pier/panes" {
		t.Errorf("Dir = %q", got)
	}
}

func TestRecordAgyPayload(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TMUX_PANE", "%55")

	payload := []byte(`{"conversationId":"conv-99","workspacePaths":["/Users/j/dev/pier"],"lastUserInput":"implement multi-agent support"}`)
	if !IsAgyPayload(payload) {
		t.Fatal("expected IsAgyPayload to be true")
	}
	if err := Record(dir, "user-prompt-submit", payload); err != nil {
		t.Fatal(err)
	}
	st, ok := ReadAll(dir)["%55"]
	if !ok {
		t.Fatal("missing state for %55")
	}
	if st.State != Working || st.SessionID != "conv-99" || st.CWD != "/Users/j/dev/pier" || st.LastPrompt != "implement multi-agent support" {
		t.Errorf("unexpected agy state: %+v", st)
	}
}

func TestIsAgyPreToolUse(t *testing.T) {
	if !IsAgyPreToolUse([]byte(`{"conversationId":"conv-1","hookEventName":"PreToolUse"}`)) {
		t.Error("expected IsAgyPreToolUse true for agy PreToolUse")
	}
	if IsAgyPreToolUse([]byte(`{"conversationId":"conv-1","hookEventName":"PostToolUse"}`)) {
		t.Error("expected IsAgyPreToolUse false for agy PostToolUse")
	}
	if IsAgyPreToolUse([]byte(`{"session_id":"s1","hook_event_name":"PreToolUse"}`)) {
		t.Error("expected IsAgyPreToolUse false for Claude payload")
	}
}

func TestRecordPermissionAndClearOnToolUse(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TMUX_PANE", "%88")

	bashReq := []byte(`{"session_id":"s1","tool_name":"Bash","tool_input":{"command":"npm test"}}`)
	if err := Record(dir, "permission-request", bashReq); err != nil {
		t.Fatal(err)
	}
	st := ReadAll(dir)["%88"]
	if st.State != Permission || st.AlertKind != "permission" || st.AlertTool != "Bash" || st.Alert != "npm test" || st.Error {
		t.Fatalf("unexpected Bash permission state: %+v", st)
	}

	editReq := []byte(`{"session_id":"s1","tool_name":"Edit","tool_input":{"file_path":"/Users/j/dev/pier/internal/ui/ui.go"}}`)
	if err := Record(dir, "permission-request", editReq); err != nil {
		t.Fatal(err)
	}
	st = ReadAll(dir)["%88"]
	if st.State != Permission || st.AlertKind != "permission" || st.AlertTool != "Edit" || st.Alert != "ui.go" {
		t.Fatalf("unexpected Edit permission state: %+v", st)
	}

	if err := Record(dir, "pre-tool-use", []byte(`{"session_id":"s1"}`)); err != nil {
		t.Fatal(err)
	}
	st = ReadAll(dir)["%88"]
	if st.State != Working || st.Alert != "" || st.AlertKind != "" || st.AlertTool != "" || st.Error {
		t.Fatalf("pre-tool-use should return to working and clear alert: %+v", st)
	}
}

func TestRecordNotification(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TMUX_PANE", "%89")

	// Ignored notification type writes nothing.
	if err := Record(dir, "notification", []byte(`{"session_id":"s1","notification_type":"auth_success","message":"ok"}`)); err != nil {
		t.Fatal(err)
	}
	if len(ReadAll(dir)) != 0 {
		t.Fatalf("auth_success should be ignored, got %v", ReadAll(dir))
	}

	// Elicitation dialog sets permission + question kind + message.
	if err := Record(dir, "notification", []byte(`{"session_id":"s1","notification_type":"elicitation_dialog","message":"Choose a database"}`)); err != nil {
		t.Fatal(err)
	}
	st := ReadAll(dir)["%89"]
	if st.State != Permission || st.AlertKind != "question" || st.Alert != "Choose a database" {
		t.Fatalf("unexpected elicitation_dialog state: %+v", st)
	}

	// Richer PermissionRequest tool+alert must not be overwritten by a generic permission_prompt notification.
	if err := Record(dir, "permission-request", []byte(`{"session_id":"s1","tool_name":"Bash","tool_input":{"command":"rm -rf tmp"}}`)); err != nil {
		t.Fatal(err)
	}
	if err := Record(dir, "notification", []byte(`{"session_id":"s1","notification_type":"permission_prompt","message":"Claude needs your permission to use Bash"}`)); err != nil {
		t.Fatal(err)
	}
	st = ReadAll(dir)["%89"]
	if st.State != Permission || st.AlertKind != "permission" || st.AlertTool != "Bash" || st.Alert != "rm -rf tmp" {
		t.Fatalf("generic notification should not clobber tool alert, got %+v", st)
	}
}

func TestRecordStopErrorAndRecoveryAndClearAlert(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TMUX_PANE", "%90")

	errStop := []byte(`{"conversationId":"c1","transcriptPath":"/tmp/t.jsonl","terminationReason":"ERROR","error":"rate limit exceeded"}`)
	if err := Record(dir, "stop", errStop); err != nil {
		t.Fatal(err)
	}
	st := ReadAll(dir)["%90"]
	if st.State != Waiting || !st.Error || st.AlertKind != "error" || st.Alert != "rate limit exceeded" || st.TranscriptPath != "/tmp/t.jsonl" {
		t.Fatalf("unexpected error stop state: %+v", st)
	}

	// MAX_INVOCATIONS without error string still marks abnormal error stop.
	if err := Record(dir, "stop", []byte(`{"conversationId":"c1","terminationReason":"MAX_INVOCATIONS"}`)); err != nil {
		t.Fatal(err)
	}
	st = ReadAll(dir)["%90"]
	if !st.Error || st.AlertKind != "error" || st.Alert != "max invocations reached" {
		t.Fatalf("MAX_INVOCATIONS should mark error: %+v", st)
	}

	// ClearAlert dismisses the error card and records DismissedTS without needing a new prompt.
	if err := ClearAlert(dir, "%90", 5000); err != nil {
		t.Fatal(err)
	}
	st = ReadAll(dir)["%90"]
	if st.Error || st.Alert != "" || st.AlertKind != "" || st.DismissedTS != 5000 {
		t.Fatalf("ClearAlert should clear error alert and record dismissedTs: %+v", st)
	}

	// USER_CANCELED and NO_TOOL_CALL are normal stops, not errors, and reset DismissedTS for the new turn.
	if err := Record(dir, "stop", []byte(`{"conversationId":"c1","terminationReason":"USER_CANCELED"}`)); err != nil {
		t.Fatal(err)
	}
	st = ReadAll(dir)["%90"]
	if st.Error || st.AlertKind != "" || st.Alert != "" || st.DismissedTS != 0 {
		t.Fatalf("USER_CANCELED should not mark error and should reset DismissedTS: %+v", st)
	}

	// Dismissing a transcript question (with no Alert fields set) still stores DismissedTS,
	// and a subsequent user-prompt-submit resets it.
	if err := ClearAlert(dir, "%90", 6000); err != nil {
		t.Fatal(err)
	}
	if st = ReadAll(dir)["%90"]; st.DismissedTS != 6000 {
		t.Fatalf("expected DismissedTS=6000, got %+v", st)
	}
	if err := Record(dir, "user-prompt-submit", []byte(`{"conversationId":"c1","lastUserInput":"네"}`)); err != nil {
		t.Fatal(err)
	}
	if st = ReadAll(dir)["%90"]; st.DismissedTS != 0 {
		t.Fatalf("user-prompt-submit should reset DismissedTS, got %+v", st)
	}
}
