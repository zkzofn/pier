// Package state records and reads per-pane Claude Code activity, written by
// `pier hook` (wired into Claude Code hooks) and read by the sidebar TUI.
// tmux pane listing is the source of truth; this state only decorates it.
package state

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Pane activity states.
const (
	Working    = "working"    // agent is running a turn
	Waiting    = "waiting"    // turn finished, waiting for user input
	Permission = "permission" // waiting for a permission approval
)

// PaneState is one pane's recorded activity.
type PaneState struct {
	Pane      string `json:"pane"`
	State     string `json:"state"`
	SessionID string `json:"sessionId,omitempty"`
	CWD       string `json:"cwd,omitempty"`
	// LastPrompt is the most recent prompt submitted in this pane, condensed
	// to one line. Cleared on session-start (startup, /clear, resume).
	LastPrompt string `json:"lastPrompt,omitempty"`
	// Fresh marks a conversation with no content yet (startup or /clear):
	// the sidebar shows it blank instead of a transcript-derived title —
	// /clear carries the old ai-title into the new transcript, so falling
	// back would resurrect the previous conversation's label.
	Fresh bool `json:"fresh,omitempty"`
	// Alert holds a short summary of the active permission prompt,
	// question, or error stop reason for the action alerts panel.
	Alert string `json:"alert,omitempty"`
	// AlertKind classifies the active alert: "permission", "question", or "error".
	AlertKind string `json:"alertKind,omitempty"`
	// AlertTool holds the tool name from PermissionRequest (e.g. "Bash", "Edit").
	AlertTool string `json:"alertTool,omitempty"`
	// Error reports whether the latest stop event terminated abnormally.
	Error bool `json:"error,omitempty"`
	// TranscriptPath records the transcript path seen in hook payloads so
	// agy ask_question inspection can locate the exact log file.
	TranscriptPath string `json:"transcriptPath,omitempty"`
	// DismissedTS suppresses transcript-based question alerts at or before
	// this unix timestamp until a newer turn arrives.
	DismissedTS int64 `json:"dismissedTs,omitempty"`
	TS          int64 `json:"ts"`
}

// Root returns pier's state directory (~/.local/state/pier, honoring
// XDG_STATE_HOME). Dir — the pane-state files the sidebar prunes — lives
// under it; anything that must survive that pruning (the update cache) goes
// directly in Root.
func Root() string {
	base := os.Getenv("XDG_STATE_HOME")
	if base == "" {
		home, _ := os.UserHomeDir()
		base = filepath.Join(home, ".local", "state")
	}
	return filepath.Join(base, "pier")
}

// Dir returns the pane-state directory.
func Dir() string {
	return filepath.Join(Root(), "panes")
}

// ForEvent maps a pier hook event name to a pane state ("" = ignore).
func ForEvent(event string) string {
	switch event {
	case "user-prompt-submit", "pre-tool-use", "post-tool-use":
		return Working
	case "stop":
		return Waiting
	case "permission-request":
		return Permission
	case "session-start":
		return Waiting // fresh conversation, idle at the input box
	}
	return ""
}

type hookPayload struct {
	SessionID           string         `json:"session_id"`
	CWD                 string         `json:"cwd"`
	Prompt              string         `json:"prompt"`            // UserPromptSubmit only
	Source              string         `json:"source"`            // SessionStart only: startup|resume|clear|compact
	ToolName            string         `json:"tool_name"`         // PermissionRequest / tool hooks
	ToolInput           map[string]any `json:"tool_input"`        // PermissionRequest / tool hooks
	Message             string         `json:"message"`           // Notification / PermissionRequest
	Title               string         `json:"title"`             // Notification
	NotificationType    string         `json:"notification_type"` // Notification
	TranscriptPathSnake string         `json:"transcript_path"`   // Claude Code transcript path

	// Antigravity (agy) camelCase fields:
	ConversationID    string   `json:"conversationId"`
	WorkspacePaths    []string `json:"workspacePaths"`
	LastUserInput     string   `json:"lastUserInput"`
	TranscriptPath    string   `json:"transcriptPath"`
	TerminationReason string   `json:"terminationReason"`
	Error             string   `json:"error"`
}

func stateFor(event string, p hookPayload) string {
	if event == "notification" {
		switch p.NotificationType {
		case "permission_prompt", "elicitation_dialog":
			return Permission
		case "idle_prompt":
			return Waiting
		default:
			return ""
		}
	}
	return ForEvent(event)
}

func formatToolAlert(toolName string, toolInput map[string]any) (tool, detail string) {
	tool = strings.TrimSpace(toolName)
	for _, key := range []string{"command", "file_path", "path", "pattern", "url", "query", "description"} {
		raw, ok := toolInput[key]
		if !ok {
			continue
		}
		s, ok := raw.(string)
		if !ok {
			continue
		}
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if key == "file_path" || key == "path" {
			s = filepath.Base(s)
		}
		detail = AlertText(s)
		break
	}
	return tool, detail
}

func (p *hookPayload) normalize() {
	if p.SessionID == "" && p.ConversationID != "" {
		p.SessionID = p.ConversationID
	}
	if p.CWD == "" && len(p.WorkspacePaths) > 0 {
		p.CWD = p.WorkspacePaths[0]
	}
	if p.Prompt == "" && p.LastUserInput != "" {
		p.Prompt = p.LastUserInput
	}
	if p.TranscriptPath == "" && p.TranscriptPathSnake != "" {
		p.TranscriptPath = p.TranscriptPathSnake
	}
}

// IsAgyPayload reports whether raw stdin JSON came from Antigravity CLI
// (which expects a JSON object "{}" on stdout).
func IsAgyPayload(payload []byte) bool {
	var m struct {
		ConversationID string `json:"conversationId"`
	}
	return json.Unmarshal(payload, &m) == nil && m.ConversationID != ""
}

// IsAgyPreToolUse reports whether raw stdin JSON is an Antigravity PreToolUse
// hook event, which requires an explicit decision field on stdout.
func IsAgyPreToolUse(payload []byte) bool {
	var m struct {
		ConversationID string `json:"conversationId"`
		HookEventName  string `json:"hookEventName"`
	}
	return json.Unmarshal(payload, &m) == nil && m.ConversationID != "" && m.HookEventName == "PreToolUse"
}

func fileFor(dir, paneID string) string {
	return filepath.Join(dir, strings.TrimPrefix(paneID, "%")+".json")
}

// Label condenses prompt-like text to a sidebar-sized label: the first line
// that survives tag stripping, capped at 120 runes. Wrapper tags such as
// <teammate-message ...> or <command-name>…</command-name> (as seen in hook
// payloads and transcript user records) are peeled off the line's edges.
func Label(s string) string {
	for _, line := range strings.Split(s, "\n") {
		line = cleanLine(line)
		if line == "" {
			continue
		}
		if r := []rune(line); len(r) > 120 {
			line = string(r[:120])
		}
		return line
	}
	return ""
}

// cleanLine strips leading <...> and trailing </...> wrapper tags.
func cleanLine(line string) string {
	line = strings.TrimSpace(line)
	for strings.HasPrefix(line, "<") {
		i := strings.Index(line, ">")
		if i < 0 {
			break
		}
		line = strings.TrimSpace(line[i+1:])
	}
	for strings.HasSuffix(line, ">") {
		i := strings.LastIndex(line, "</")
		if i < 0 {
			break
		}
		line = strings.TrimSpace(line[:i])
	}
	return line
}

// AlertText cleans multi-line alert text into a single space-joined summary
// capped at 240 runes for wrapped card rendering.
func AlertText(s string) string {
	var parts []string
	for _, line := range strings.Split(s, "\n") {
		line = cleanLine(line)
		if line == "" {
			continue
		}
		parts = append(parts, strings.Join(strings.Fields(line), " "))
	}
	out := strings.Join(parts, " ")
	if r := []rune(out); len(r) > 240 {
		out = string(r[:240])
	}
	return out
}

func stopErrorSummary(reason, errMsg string) (isErr bool, summary string) {
	if summary = AlertText(errMsg); summary != "" {
		return true, summary
	}
	switch reason {
	case "ERROR":
		return true, "stopped with error"
	case "MAX_INVOCATIONS", "MAX_FORCED_INVOCATIONS":
		return true, "max invocations reached"
	case "MAX_TOKEN_BUDGET_EXCEEDED":
		return true, "token budget exceeded"
	}
	return false, ""
}

// Record writes the state for $TMUX_PANE derived from a Claude Code hook
// event. Outside tmux it is a silent no-op. Skips the write when nothing
// changed so watchers aren't spammed on every tool call.
func Record(dir, event string, payload []byte) error {
	pane := os.Getenv("TMUX_PANE")
	if pane == "" {
		return nil
	}
	var p hookPayload
	_ = json.Unmarshal(payload, &p)
	p.normalize()
	st := stateFor(event, p)
	if st == "" {
		return nil
	}
	// Compaction rewrites the transcript mid-conversation; it is not a
	// session boundary, so leave the recorded state and prompt alone.
	if event == "session-start" && p.Source == "compact" {
		return nil
	}

	path := fileFor(dir, pane)
	var prev PaneState
	if data, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(data, &prev)
	}
	prompt, fresh := prev.LastPrompt, prev.Fresh
	alert, alertKind, alertTool, isErr := prev.Alert, prev.AlertKind, prev.AlertTool, prev.Error
	dismissedTS := prev.DismissedTS
	transcriptPath := prev.TranscriptPath
	if p.TranscriptPath != "" {
		transcriptPath = p.TranscriptPath
	}

	switch event {
	case "user-prompt-submit":
		// Injected task-completion notifications also fire this hook; they
		// are not user instructions, so they don't replace the label.
		if !strings.HasPrefix(strings.TrimSpace(p.Prompt), "<task-notification") {
			prompt, fresh = Label(p.Prompt), false
		}
		alert, alertKind, alertTool, isErr, dismissedTS = "", "", "", false, 0
	case "pre-tool-use", "post-tool-use":
		alert, alertKind, alertTool, isErr = "", "", "", false
	case "permission-request":
		isErr = false
		dismissedTS = 0
		alertKind = "permission"
		tool, detail := formatToolAlert(p.ToolName, p.ToolInput)
		alertTool = tool
		switch {
		case detail != "":
			alert = detail
		case AlertText(p.Message) != "":
			alert = AlertText(p.Message)
		case tool == "":
			alert = "approval needed"
		default:
			alert = ""
		}
	case "notification":
		switch p.NotificationType {
		case "permission_prompt":
			isErr = false
			dismissedTS = 0
			alertKind = "permission"
			if prev.State != Permission || (prev.Alert == "" && prev.AlertTool == "") {
				alertTool = ""
				switch {
				case AlertText(p.Message) != "":
					alert = AlertText(p.Message)
				case AlertText(p.Title) != "":
					alert = AlertText(p.Title)
				default:
					alert = "approval needed"
				}
			}
		case "elicitation_dialog":
			isErr = false
			dismissedTS = 0
			alertKind = "question"
			if prev.State != Permission || (prev.Alert == "" && prev.AlertTool == "") {
				alertTool = ""
				switch {
				case AlertText(p.Message) != "":
					alert = AlertText(p.Message)
				case AlertText(p.Title) != "":
					alert = AlertText(p.Title)
				default:
					alert = "input needed"
				}
			}
		case "idle_prompt":
			isErr = false
			alertKind, alertTool, alert = "", "", ""
		}
	case "stop":
		dismissedTS = 0
		if errStop, summary := stopErrorSummary(p.TerminationReason, p.Error); errStop {
			isErr = true
			alertKind = "error"
			alertTool = ""
			alert = summary
		} else {
			isErr = false
			alertKind, alertTool, alert = "", "", ""
		}
	case "session-start":
		prompt = "" // no current question yet
		// resume/fork continue an existing conversation, so a transcript
		// title still applies; startup and /clear start with nothing.
		fresh = p.Source != "resume" && p.Source != "fork"
		alert, alertKind, alertTool, isErr, dismissedTS = "", "", "", false, 0
	}
	if prev.State == st && prev.SessionID == p.SessionID &&
		prev.LastPrompt == prompt && prev.Fresh == fresh &&
		prev.Alert == alert && prev.AlertKind == alertKind &&
		prev.AlertTool == alertTool && prev.Error == isErr &&
		prev.DismissedTS == dismissedTS &&
		prev.TranscriptPath == transcriptPath {
		return nil
	}
	return writePaneState(dir, path, PaneState{
		Pane: pane, State: st, SessionID: p.SessionID, CWD: p.CWD,
		LastPrompt: prompt, Fresh: fresh,
		Alert: alert, AlertKind: alertKind, AlertTool: alertTool,
		Error: isErr, TranscriptPath: transcriptPath, DismissedTS: dismissedTS,
		TS: time.Now().Unix(),
	})
}

func writePaneState(dir, path string, ps PaneState) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	data, err := json.Marshal(ps)
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// ClearAlert clears any active error/alert metadata recorded for paneID and
// records dismissedTS so transcript-derived alerts for the same turn stay hidden.
func ClearAlert(dir, paneID string, dismissedTS int64) error {
	if paneID == "" {
		return nil
	}
	path := fileFor(dir, paneID)
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	var ps PaneState
	if err := json.Unmarshal(data, &ps); err != nil {
		return err
	}
	if dismissedTS <= 0 {
		dismissedTS = ps.TS
	}
	if ps.Alert == "" && ps.AlertKind == "" && ps.AlertTool == "" && !ps.Error && ps.DismissedTS >= dismissedTS {
		return nil
	}
	ps.Alert = ""
	ps.AlertKind = ""
	ps.AlertTool = ""
	ps.Error = false
	if dismissedTS > ps.DismissedTS {
		ps.DismissedTS = dismissedTS
	}
	return writePaneState(dir, path, ps)
}

// ReadAll loads every recorded pane state, keyed by pane id (e.g. "%23").
func ReadAll(dir string) map[string]PaneState {
	states := map[string]PaneState{}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return states
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			continue
		}
		var ps PaneState
		if json.Unmarshal(data, &ps) != nil || ps.Pane == "" {
			continue
		}
		states[ps.Pane] = ps
	}
	return states
}

// Cleanup removes state files for panes not in the live set.
func Cleanup(dir string, livePanes map[string]bool) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		name := strings.TrimSuffix(e.Name(), ".json")
		if name == e.Name() {
			continue
		}
		if !livePanes["%"+name] {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}
