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
	"time"

	"pier/internal/agent"
	"pier/internal/discover"
	"pier/internal/state"
	"pier/internal/tmux"
)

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

// pendingAgyQuestion checks whether an active Antigravity conversation's tail
// transcript step is an unanswered ask_question tool call.
func pendingAgyQuestion(st state.PaneState, home string) (string, int64, bool) {
	path := st.TranscriptPath
	if path == "" && home != "" && st.SessionID != "" {
		path = filepath.Join(home, ".gemini", "antigravity-cli", "brain", st.SessionID, ".system_generated", "logs", "transcript.jsonl")
	}
	if path == "" {
		return "", 0, false
	}
	line := readLastLine(path, 64*1024)
	if len(line) == 0 {
		return "", 0, false
	}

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
		ts := st.TS
		if rec.CreatedAt != "" {
			if parsed, err := time.Parse(time.RFC3339, rec.CreatedAt); err == nil {
				ts = parsed.Unix()
			}
		}
		return summary, ts, true
	}
	return "", 0, false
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

func readLastLine(path string, maxBytes int64) []byte {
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
	buf = bytes.TrimRight(buf, "\r\n")
	if len(buf) == 0 {
		return nil
	}
	if idx := bytes.LastIndexByte(buf, '\n'); idx >= 0 {
		return buf[idx+1:]
	}
	return buf
}
