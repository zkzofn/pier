// Package alerts collects currently actionable agent alerts across tmux
// sessions (permission approvals, pending questions, and abnormal error stops).
package alerts

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"pier/internal/agent"
	"pier/internal/discover"
	"pier/internal/state"
	"pier/internal/tmux"
)

const tailReadBytes = 256 * 1024

// Kind identifies what user action an alert requires.
type Kind string

const (
	KindPermission Kind = "permission"
	KindQuestion   Kind = "question"
	KindError      Kind = "error"
)

// Item represents one active actionable alert for an agent pane.
type Item struct {
	Pane    tmux.Pane
	Session string // session name, or session:win.pane when multiple panes share a session
	Agent   string // normalized agent name ("claude", "agy", ...)
	Kind    Kind
	Tool    string // e.g. "Bash", "Edit" (optional)
	Summary string // human-readable action summary
	TS      int64  // unix seconds when the action became needed
}

// HasActionable reports whether any live agent pane currently needs user action.
func HasActionable(panes []tmux.Pane, states map[string]state.PaneState, custom []agent.Spec, home string) bool {
	return len(Collect(panes, states, custom, home)) > 0
}

// Collect returns all currently actionable alerts across live agent panes,
// ordered with approvals/questions first, then errors, newest first within each tier.
func Collect(panes []tmux.Pane, states map[string]state.PaneState, custom []agent.Spec, home string) []Item {
	sessCount := map[string]int{}
	var agentPanes []tmux.Pane
	for _, p := range panes {
		if p.Sidebar {
			continue
		}
		if discover.AgentNameWithCustom(p.Command, custom) == "" {
			continue
		}
		agentPanes = append(agentPanes, p)
		sessCount[p.Session]++
	}

	var items []Item
	for _, p := range agentPanes {
		st, ok := states[p.ID]
		if !ok {
			continue
		}
		ag := discover.AgentNameWithCustom(p.Command, custom)
		sessLabel := p.Session
		if sessCount[p.Session] > 1 {
			sessLabel += ":" + p.WindowIdx + "." + p.PaneIdx
		}

		switch {
		case st.State == state.Permission:
			kind := KindPermission
			if st.AlertKind == "question" {
				kind = KindQuestion
			}
			summary := state.AlertText(st.Alert)
			if summary == "" && st.AlertTool == "" {
				if kind == KindQuestion {
					summary = "input needed"
				} else {
					summary = "approval needed"
				}
			}
			items = append(items, Item{
				Pane:    p,
				Session: sessLabel,
				Agent:   ag,
				Kind:    kind,
				Tool:    st.AlertTool,
				Summary: summary,
				TS:      st.TS,
			})

		case st.State == state.Waiting && st.Error:
			summary := state.AlertText(st.Alert)
			if summary == "" {
				summary = "stopped with error"
			}
			items = append(items, Item{
				Pane:    p,
				Session: sessLabel,
				Agent:   ag,
				Kind:    KindError,
				Summary: summary,
				TS:      st.TS,
			})

		case st.State == state.Working && ag == "agy" && st.SessionID != "":
			if q, ts, ok := pendingAgyQuestion(st, home); ok {
				items = append(items, Item{
					Pane:    p,
					Session: sessLabel,
					Agent:   ag,
					Kind:    KindQuestion,
					Summary: q,
					TS:      ts,
				})
			}

		case st.State == state.Waiting && !st.Error && !st.Fresh && st.SessionID != "":
			if q, ts, ok := pendingWaitingQuestion(ag, st, home); ok {
				items = append(items, Item{
					Pane:    p,
					Session: sessLabel,
					Agent:   ag,
					Kind:    KindQuestion,
					Summary: q,
					TS:      ts,
				})
			}
		}
	}

	sort.SliceStable(items, func(i, j int) bool {
		ti, tj := kindTier(items[i].Kind), kindTier(items[j].Kind)
		if ti != tj {
			return ti < tj
		}
		if items[i].TS != items[j].TS {
			return items[i].TS > items[j].TS
		}
		if items[i].Pane.Session != items[j].Pane.Session {
			return items[i].Pane.Session < items[j].Pane.Session
		}
		return items[i].Pane.ID < items[j].Pane.ID
	})

	return items
}

func kindTier(k Kind) int {
	if k == KindPermission || k == KindQuestion {
		return 0
	}
	return 1
}

func resolveAgyTranscriptPath(st state.PaneState, home string) string {
	if st.TranscriptPath != "" {
		if filepath.Base(st.TranscriptPath) == "transcript_full.jsonl" {
			compact := filepath.Join(filepath.Dir(st.TranscriptPath), "transcript.jsonl")
			if _, err := os.Stat(compact); err == nil {
				return compact
			}
		}
		return st.TranscriptPath
	}
	if home != "" && st.SessionID != "" {
		return filepath.Join(home, ".gemini", "antigravity-cli", "brain", st.SessionID, ".system_generated", "logs", "transcript.jsonl")
	}
	return ""
}

func projectSlug(cwd string) string {
	return strings.Map(func(r rune) rune {
		if r == '/' || r == '.' {
			return '-'
		}
		return r
	}, cwd)
}

func resolveClaudeTranscriptPath(st state.PaneState, home string) string {
	if st.TranscriptPath != "" {
		if _, err := os.Stat(st.TranscriptPath); err == nil {
			return st.TranscriptPath
		}
	}
	if home == "" || st.SessionID == "" {
		return ""
	}
	if st.CWD != "" {
		p := filepath.Join(home, ".claude", "projects", projectSlug(st.CWD), st.SessionID+".jsonl")
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	matches, _ := filepath.Glob(filepath.Join(home, ".claude", "projects", "*", st.SessionID+".jsonl"))
	if len(matches) > 0 {
		return matches[0]
	}
	return ""
}

// pendingAgyQuestion checks whether an active Antigravity conversation's tail
// transcript step is an unanswered ask_question tool call.
func pendingAgyQuestion(st state.PaneState, home string) (string, int64, bool) {
	path := resolveAgyTranscriptPath(st, home)
	if path == "" {
		return "", 0, false
	}
	lines := readTailLines(path, tailReadBytes)
	if len(lines) == 0 {
		return "", 0, false
	}
	line := lines[len(lines)-1]

	var rec struct {
		Type      string `json:"type"`
		CreatedAt string `json:"created_at"`
		ToolCalls []struct {
			Name string         `json:"name"`
			Args map[string]any `json:"args"`
		} `json:"tool_calls"`
	}
	if json.Unmarshal(line, &rec) != nil || rec.Type != "PLANNER_RESPONSE" {
		return "", 0, false
	}
	for _, tc := range rec.ToolCalls {
		if tc.Name != "ask_question" {
			continue
		}
		summary := extractQuestionsSummary(tc.Args["questions"])
		if summary == "" {
			summary = "question waiting for answer"
		}
		ts := parseTurnTS(rec.CreatedAt, st.TS)
		if st.DismissedTS > 0 && st.DismissedTS >= ts {
			return "", 0, false
		}
		return summary, ts, true
	}
	return "", 0, false
}

func pendingWaitingQuestion(ag string, st state.PaneState, home string) (string, int64, bool) {
	switch ag {
	case "agy":
		path := resolveAgyTranscriptPath(st, home)
		if path == "" {
			return "", 0, false
		}
		lines := readTailLines(path, tailReadBytes)
		for i := len(lines) - 1; i >= 0; i-- {
			var rec struct {
				Type      string `json:"type"`
				CreatedAt string `json:"created_at"`
				Content   string `json:"content"`
				ToolCalls []struct {
					Name string `json:"name"`
				} `json:"tool_calls"`
			}
			if json.Unmarshal(lines[i], &rec) != nil {
				continue
			}
			if rec.Type == "USER_INPUT" {
				return "", 0, false
			}
			if rec.Type == "PLANNER_RESPONSE" && len(rec.ToolCalls) == 0 && strings.TrimSpace(rec.Content) != "" {
				q, ok := extractActionQuestion(rec.Content)
				if !ok {
					return "", 0, false
				}
				ts := parseTurnTS(rec.CreatedAt, st.TS)
				if st.DismissedTS > 0 && st.DismissedTS >= ts {
					return "", 0, false
				}
				return q, ts, true
			}
		}

	case "claude":
		path := resolveClaudeTranscriptPath(st, home)
		if path == "" {
			return "", 0, false
		}
		lines := readTailLines(path, tailReadBytes)
		for i := len(lines) - 1; i >= 0; i-- {
			var rec struct {
				Type        string `json:"type"`
				Timestamp   string `json:"timestamp"`
				IsMeta      bool   `json:"isMeta"`
				IsSidechain bool   `json:"isSidechain"`
				Message     struct {
					Role    string          `json:"role"`
					Content json.RawMessage `json:"content"`
				} `json:"message"`
			}
			if json.Unmarshal(lines[i], &rec) != nil {
				continue
			}
			if rec.Type == "user" && !rec.IsMeta && !rec.IsSidechain {
				if strings.TrimSpace(extractClaudeText(rec.Message.Content)) != "" {
					return "", 0, false
				}
				continue
			}
			if rec.Type == "assistant" {
				text := strings.TrimSpace(extractClaudeText(rec.Message.Content))
				if text == "" {
					continue
				}
				q, ok := extractActionQuestion(text)
				if !ok {
					return "", 0, false
				}
				ts := parseTurnTS(rec.Timestamp, st.TS)
				if st.DismissedTS > 0 && st.DismissedTS >= ts {
					return "", 0, false
				}
				return q, ts, true
			}
		}
	}
	return "", 0, false
}

func extractClaudeText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &blocks) != nil {
		return ""
	}
	var b strings.Builder
	for _, bl := range blocks {
		if bl.Type == "text" && strings.TrimSpace(bl.Text) != "" {
			if b.Len() > 0 {
				b.WriteByte('\n')
			}
			b.WriteString(bl.Text)
		}
	}
	return b.String()
}

func parseTurnTS(tsStr string, fallback int64) int64 {
	if tsStr != "" {
		for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
			if parsed, err := time.Parse(layout, tsStr); err == nil {
				return parsed.Unix()
			}
		}
	}
	return fallback
}

// extractActionQuestion inspects the final paragraph of an assistant reply
// (ignoring fenced code blocks) and returns a cleaned summary if it asks a
// question or requests confirmation/selection.
func extractActionQuestion(content string) (string, bool) {
	var plain []string
	inFence := false
	for _, raw := range strings.Split(content, "\n") {
		trimmed := strings.TrimSpace(raw)
		if strings.HasPrefix(trimmed, "```") {
			inFence = !inFence
			continue
		}
		if inFence {
			continue
		}
		plain = append(plain, trimmed)
	}

	var rev []string
	for i := len(plain) - 1; i >= 0; i-- {
		line := plain[i]
		if line == "" || isRuleLine(line) {
			if len(rev) > 0 {
				break
			}
			continue
		}
		cleaned := cleanMarkdownLine(line)
		if cleaned == "" {
			if len(rev) > 0 {
				break
			}
			continue
		}
		rev = append(rev, cleaned)
		if len(rev) >= 4 {
			break
		}
	}
	if len(rev) == 0 {
		return "", false
	}

	// rev[0] is the last line of the final paragraph.
	if !isActionPrompt(rev[0]) {
		return "", false
	}

	para := make([]string, len(rev))
	for i := range rev {
		para[i] = rev[len(rev)-1-i]
	}
	summary := state.AlertText(strings.Join(para, " "))
	if summary == "" {
		return "", false
	}
	return summary, true
}

func isRuleLine(s string) bool {
	if len([]rune(s)) < 3 {
		return false
	}
	for _, r := range s {
		if r != '-' && r != '─' && r != '*' && r != '_' && r != '=' {
			return false
		}
	}
	return true
}

func cleanMarkdownLine(s string) string {
	s = strings.TrimSpace(s)
	for {
		switch {
		case strings.HasPrefix(s, "#"):
			s = strings.TrimSpace(strings.TrimLeft(s, "#"))
		case strings.HasPrefix(s, ">"):
			s = strings.TrimSpace(strings.TrimPrefix(s, ">"))
		case strings.HasPrefix(s, "- "), strings.HasPrefix(s, "* "), strings.HasPrefix(s, "• "):
			s = strings.TrimSpace(s[2:])
		default:
			goto donePrefix
		}
	}
donePrefix:
	s = strings.ReplaceAll(s, "**", "")
	s = strings.ReplaceAll(s, "__", "")
	s = strings.ReplaceAll(s, "`", "")
	return strings.TrimSpace(s)
}

var closingActionPhrases = []string{
	"선택해 주세요", "선택해주세요",
	"승인해 주세요", "승인해주세요",
	"결정해 주세요", "결정해주세요",
	"알려 주세요", "알려주세요",
	"답변해 주세요", "답변해주세요",
	"진행할까요", "실행할까요", "적용할까요", "계속할까요",
	"배포할까요", "커밋할까요", "푸시할까요",
	"please confirm", "please choose", "please select", "please approve",
	"let me know which", "let me know if you want",
}

func isActionPrompt(line string) bool {
	s := strings.TrimRight(strings.TrimSpace(line), "\"')]}”’ ")
	if s == "" {
		return false
	}
	if strings.HasSuffix(s, "?") || strings.HasSuffix(s, "？") {
		// Avoid false positives on standalone URLs with query strings.
		if (strings.HasPrefix(s, "http://") || strings.HasPrefix(s, "https://")) && !strings.ContainsAny(s, " \t") {
			return false
		}
		return true
	}
	lower := strings.ToLower(strings.TrimRight(s, ".! "))
	for _, phrase := range closingActionPhrases {
		if strings.HasSuffix(lower, phrase) || strings.Contains(lower, phrase) {
			return true
		}
	}
	return false
}

func extractQuestionsSummary(raw any) string {
	var qs []struct {
		Question string `json:"question"`
	}
	switch v := raw.(type) {
	case string:
		_ = json.Unmarshal([]byte(v), &qs)
	case []any:
		if data, err := json.Marshal(v); err == nil {
			_ = json.Unmarshal(data, &qs)
		}
	}
	var texts []string
	for _, q := range qs {
		if t := state.AlertText(q.Question); t != "" {
			texts = append(texts, t)
		}
	}
	if len(texts) == 0 {
		return ""
	}
	if len(texts) == 1 {
		return texts[0]
	}
	return fmt.Sprintf("%s (+%d)", texts[0], len(texts)-1)
}

func readTailLines(path string, maxBytes int64) [][]byte {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil || info.Size() == 0 {
		return nil
	}
	offset := int64(0)
	if info.Size() > maxBytes {
		offset = info.Size() - maxBytes
	}
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return nil
	}
	buf, err := io.ReadAll(f)
	if err != nil {
		return nil
	}
	if offset > 0 {
		if nl := bytes.IndexByte(buf, '\n'); nl >= 0 {
			buf = buf[nl+1:]
		} else {
			return nil
		}
	}
	rawLines := bytes.Split(bytes.TrimRight(buf, "\r\n"), []byte("\n"))
	var lines [][]byte
	for _, l := range rawLines {
		l = bytes.TrimSpace(l)
		if len(l) > 0 {
			lines = append(lines, l)
		}
	}
	return lines
}
