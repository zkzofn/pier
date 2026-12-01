// pier — a sidebar for AI coding sessions (claude, agy, codex, grok), inside tmux.
package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"pier/internal/agent"
	"pier/internal/alerts"
	"pier/internal/discover"
	"pier/internal/launch"
	"pier/internal/onboard"
	"pier/internal/prompt"
	"pier/internal/resume"
	"pier/internal/setup"
	"pier/internal/state"
	"pier/internal/tmux"
	"pier/internal/ui"
	"pier/internal/usage"
)

const version = "1.5.1"

const usageText = `pier %s — a sidebar for AI coding sessions (claude, agy, codex, grok), inside tmux

usage:
  pier                      start: outside tmux, pick an open session or a
                              directory and attach; inside tmux, run the
                              default agent in this pane. The first run offers
                              setup and default agent selection
  pier <agent flags...>     pass straight through to the default agent
  pier setup                wire pier into ~/.tmux.conf and agent hooks
  pier agent [name]         show or set the default agent (claude, agy, codex, grok)
  pier alias [name]         show or set an optional shell alias for pier
  pier upgrade              check the Homebrew tap now and upgrade
  pier run                  run the sidebar TUI (inside a tmux pane)
  pier alerts               run the right-side alerts TUI (inside a tmux pane)
  pier new                  new-session picker (sidebar "+" / prefix+N /
                              standalone outside tmux — attaches on create)
  pier keys                 keybinding cheatsheet (sidebar "?")
  pier ensure [-t session]  create the sidebar (and alerts panel) if missing
  pier toggle [--alerts] [-t session]
                              toggle the sidebar or alerts pane
  pier done                 kill the current session and jump to the next
                              one in sidebar order (or just exit if alone)
  pier reap                 kill sessions left with only sidebar/alerts panes
                              (tmux pane-exited hook)
  pier hook <event>         agent hook endpoint (reads stdin JSON)
                              events: user-prompt-submit | pre-tool-use |
                                      post-tool-use | stop | permission-request |
                                      notification | session-start | session-end
  pier statusline <agent> [--wrap <cmd>]
                              cache agent statusLine quota JSON from stdin
                              (optionally wrapping an existing script)
  pier status --left <path> [session] [pane] [width]
                              print "path ⎇ branch" for tmux status-left
  pier status --right [session] [pane] [width]
                              print active agent usage for tmux status-right
  pier status <path> [session] [pane] [width]
                              legacy combined status-right output
  pier version              print version
`

func printUsage() {
	fmt.Fprintf(os.Stderr, usageText, version)
}

func main() {
	args := os.Args[1:]
	var err error
	switch launch.Classify(args) {
	case launch.KindLaunch:
		err = launch.Run(version, self())
	case launch.KindPassthrough:
		err = launch.Passthrough(args)
	case launch.KindHelp:
		printUsage()
		return
	case launch.KindVersion:
		fmt.Println(version)
		return
	case launch.KindUnknown:
		printUsage()
		os.Exit(2)
	case launch.KindSubcommand:
		err = subcommand(args)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "pier:", err)
		os.Exit(1)
	}
}

func subcommand(args []string) error {
	switch args[0] {
	case "setup":
		return setup.Run(self())
	case "agent":
		env := onboard.DefaultEnv(self())
		if len(args) < 2 {
			onboard.ShowAgent(os.Stdout, env)
			return nil
		}
		return onboard.SetAgent(os.Stdout, env, args[1])
	case "alias":
		env := onboard.DefaultEnv(self())
		if len(args) < 2 {
			onboard.ShowAlias(os.Stdout, env)
			return nil
		}
		return onboard.SetAlias(prompt.Std(), env, args[1])
	case "upgrade":
		return launch.Upgrade(version, self())
	case "run":
		ui.Version = version
		return ui.Run()
	case "alerts":
		return ui.RunAlerts()
	case "new":
		attach, err := ui.RunNew()
		if err != nil || attach == "" {
			return err
		}
		return tmux.Attach(attach)
	case "keys":
		return ui.RunKeys()
	case "ensure":
		// The attach / session-change hook is the one thing that runs no
		// matter how someone uses pier, so it is where an upgraded binary
		// gets its tmux block refreshed — people who never type bare `pier`
		// would otherwise keep the old block forever. Silent: run-shell
		// shows any output in view mode.
		refreshTmuxBlockQuietly(self())
		sess := targetSession()
		if err := tmux.EnsureSidebar(sess, self()); err != nil {
			return err
		}
		if hasActionableAlerts() {
			_ = tmux.EnsureAlerts(sess, self())
		}
		return nil
	case "toggle":
		if hasFlag(args[1:], "--alerts") {
			return tmux.ToggleAlerts(targetSession(), self(), hasActionableAlerts())
		}
		return tmux.ToggleSidebar(targetSession(), self())
	case "done":
		return doneCmd()
	case "reap":
		reapCmd()
		return nil
	case "hook":
		if len(args) < 2 {
			printUsage()
			os.Exit(2)
		}
		payload, _ := io.ReadAll(os.Stdin)
		switch {
		case state.IsAgyPreToolUse(payload):
			// PreToolUse requires an explicit decision; never silently allow
			// arbitrary tools, and never emit {} which hard-denies all calls.
			fmt.Println(`{"decision":"ask"}`)
		case state.IsAgyPayload(payload):
			fmt.Println("{}")
		}
		// Liveness bookkeeping is best-effort: a failed write must never
		// surface as a hook error inside Claude Code.
		switch args[1] {
		case "user-prompt-submit":
			_ = resume.RecordPrompt(resume.Dir(), payload)
		case "session-end":
			_ = resume.RecordEnd(resume.Dir(), payload)
		}
		return state.Record(state.Dir(), args[1], payload)
	case "statusline":
		if len(args) < 2 {
			printUsage()
			os.Exit(2)
		}
		agentName := args[1]
		wrapCmd := ""
		for i := 2; i < len(args); i++ {
			if args[i] == "--wrap" && i+1 < len(args) {
				wrapCmd = args[i+1]
				i++
			}
		}
		return usage.RunStatusLine(agentName, wrapCmd, usage.Dir(), os.Stdin, os.Stdout, os.Stderr)
	case "status":
		if len(args) < 2 {
			printUsage()
			os.Exit(2)
		}
		switch args[1] {
		case "--left":
			if len(args) < 3 {
				printUsage()
				os.Exit(2)
			}
			var session, paneID string
			width := 120
			if len(args) >= 4 {
				session = args[3]
			}
			if len(args) >= 5 {
				paneID = args[4]
			}
			if len(args) >= 6 {
				if w, err := strconv.Atoi(args[5]); err == nil && w > 0 {
					width = w
				}
			}
			fmt.Print(statusLeftLine(args[2], session, paneID, width))
		case "--right":
			var session, paneID string
			width := 120
			if len(args) >= 3 {
				session = args[2]
			}
			if len(args) >= 4 {
				paneID = args[3]
			}
			if len(args) >= 5 {
				if w, err := strconv.Atoi(args[4]); err == nil && w > 0 {
					width = w
				}
			}
			fmt.Print(statusRightUsageLine(session, paneID, width))
		default:
			var session, paneID string
			width := 120
			if len(args) >= 3 {
				session = args[2]
			}
			if len(args) >= 4 {
				paneID = args[3]
			}
			if len(args) >= 5 {
				if w, err := strconv.Atoi(args[4]); err == nil && w > 0 {
					width = w
				}
			}
			fmt.Print(statusLine(args[1], session, paneID, width))
		}
	}
	return nil
}

// refreshTmuxBlockQuietly brings pier's managed ~/.tmux.conf block up to
// date (keeping the binary path it already records) and reloads the server
// when it changed. Every failure is ignored: this runs from a hook.
func refreshTmuxBlockQuietly(self string) {
	home, err := os.UserHomeDir()
	if err != nil {
		return
	}
	conf := filepath.Join(home, ".tmux.conf")
	if msg, err := setup.RefreshTmuxBlock(conf, self); err == nil && msg != "" {
		setup.ReloadTmux(conf)
	}
}

func targetSession() string {
	for i := 2; i+1 < len(os.Args); i++ {
		if os.Args[i] == "-t" {
			return os.Args[i+1]
		}
	}
	return tmux.CurrentSession()
}

func hasFlag(args []string, flag string) bool {
	for _, a := range args {
		if a == flag {
			return true
		}
	}
	return false
}

func hasActionableAlerts() bool {
	panes, err := tmux.ListPanes()
	if err != nil {
		return false
	}
	cfg, _ := onboard.Load(onboard.ConfigPath())
	home, _ := os.UserHomeDir()
	return alerts.HasActionable(panes, state.ReadAll(state.Dir()), cfg.Agents, home)
}

func self() string {
	exe, err := os.Executable()
	if err != nil {
		return "pier"
	}
	return setup.StableSelf(exe)
}

// doneCmd kills the current session after switching the client to the next
// session in sidebar order. With no other session it just kills — the client
// leaves tmux, matching "close the last one".
func doneCmd() error {
	cur := tmux.CurrentSession()
	if cur == "" {
		return fmt.Errorf("not inside tmux")
	}
	panes, err := tmux.ListPanes()
	if err != nil {
		return err
	}
	// Ordering only — skip branch resolution (one git call per worktree).
	groups := discover.Group(panes, func(string) string { return "" })
	next := discover.NextSession(discover.SessionOrder(groups), tmux.AllSessions(), cur)
	if next != "" {
		// Don't kill if the switch failed: that would strand the client.
		if err := tmux.SwitchTo(next); err != nil {
			return err
		}
	}
	return tmux.KillSession(cur)
}

// statusLeftLine renders a colored "path ⎇ branch" fragment for tmux status-left.
func statusLeftLine(path, session, paneID string, width int) string {
	effPath := path
	if session != "" && paneID != "" {
		if panes, err := tmux.ListPanes(); err == nil {
			cfg, _ := onboard.Load(onboard.ConfigPath())
			effPath = effectivePath(panes, path, session, paneID, cfg.Agents)
		}
	}
	short := discover.ShortPath(effPath)
	if width > 0 && width < 80 {
		home, _ := os.UserHomeDir()
		if effPath != home {
			base := filepath.Base(effPath)
			if base != "" && base != "." {
				short = base
			}
		}
	}
	branch := discover.GitBranch(effPath)
	return formatStatusLeft(short, branch, tmux.IsGreenBg(tmux.StatusBg()))
}

// statusRightUsageLine renders active agent usage for tmux status-right.
func statusRightUsageLine(session, paneID string, width int) string {
	now := time.Now()
	compact := width > 0 && width < 100
	var usageFrag string

	if session != "" {
		if panes, err := tmux.ListPanes(); err == nil {
			cfg, _ := onboard.Load(onboard.ConfigPath())
			ag := activeSessionAgent(panes, session, paneID, cfg.Agents)
			if ag != "" {
				home, _ := os.UserHomeDir()
				if snap, ok := usage.Load(usage.Dir(), home, ag, now); ok {
					usageFrag = usage.FormatTmux(snap, now, compact)
				}
			}
		}
	}
	return formatStatusUsage(usageFrag, tmux.IsGreenBg(tmux.StatusBg()))
}

// statusLine renders active agent usage (when an agent runs in session) plus
// a colored "path ⎇ branch" fragment for legacy single-arg tmux status-right.
func statusLine(path, session, paneID string, width int) string {
	now := time.Now()
	compact := width > 0 && width < 100
	var usageFrag string

	if session != "" {
		if panes, err := tmux.ListPanes(); err == nil {
			cfg, _ := onboard.Load(onboard.ConfigPath())
			ag := activeSessionAgent(panes, session, paneID, cfg.Agents)
			if ag != "" {
				home, _ := os.UserHomeDir()
				if snap, ok := usage.Load(usage.Dir(), home, ag, now); ok {
					usageFrag = usage.FormatTmux(snap, now, compact)
				}
			}
		}
	}

	short := discover.ShortPath(path)
	if usageFrag != "" && width > 0 && width < 110 {
		home, _ := os.UserHomeDir()
		if path != home {
			base := filepath.Base(path)
			if base != "" && base != "." {
				short = base
			}
		}
	}
	branch := discover.GitBranch(path)
	return formatStatusRight(usageFrag, short, branch, tmux.IsGreenBg(tmux.StatusBg()))
}

func formatLocation(short, branch string) string {
	if branch != "-" && branch != "" {
		return fmt.Sprintf("#[fg=cyan]%s #[fg=green]⎇ %s#[default]", short, branch)
	}
	return fmt.Sprintf("#[fg=cyan]%s#[default]", short)
}

func wrapDarkPill(out string, darkPill bool) string {
	if out == "" || !darkPill {
		return out
	}
	inner := strings.TrimSuffix(out, "#[default]")
	inner = strings.ReplaceAll(inner, "#[default]", "#[fg=default,nobold]")
	return "#[bg=colour235] " + inner + " #[default]"
}

func formatStatusLeft(short, branch string, darkPill bool) string {
	return wrapDarkPill(formatLocation(short, branch), darkPill)
}

func formatStatusUsage(usageFrag string, darkPill bool) string {
	if usageFrag == "" {
		return ""
	}
	return wrapDarkPill(usageFrag, darkPill)
}

func formatStatusRight(usageFrag, short, branch string, darkPill bool) string {
	loc := formatLocation(short, branch)
	out := loc
	if usageFrag != "" {
		out = usageFrag + " #[fg=colour244]│#[default] " + loc
	}
	return wrapDarkPill(out, darkPill)
}

// effectivePath returns the representative pane's path when paneID belongs to a
// sidebar/alerts panel so status-left keeps showing the workspace path while
// a pier panel is focused.
func effectivePath(panes []tmux.Pane, path, session, paneID string, custom []agent.Spec) string {
	if session != "" && paneID != "" {
		for _, p := range panes {
			if p.ID == paneID && p.Sidebar {
				if rep, ok := discover.RepresentativeWithCustom(panes, session, custom); ok && rep.Path != "" {
					return rep.Path
				}
				break
			}
		}
	}
	return path
}

func activeSessionAgent(panes []tmux.Pane, session, paneID string, custom []agent.Spec) string {
	if paneID != "" {
		for _, p := range panes {
			if p.ID == paneID && !p.Sidebar {
				if ag := discover.AgentNameWithCustom(p.Command, custom); ag != "" {
					return ag
				}
				break
			}
		}
	}
	if rep, ok := discover.RepresentativeWithCustom(panes, session, custom); ok {
		return discover.AgentNameWithCustom(rep.Command, custom)
	}
	return ""
}

// reapCmd kills every session left with only a sidebar pane. It runs from
// the pane-exited hook, so it is context-free — the hook's formats don't
// reliably name the dead pane's session — and never fails: fire-and-forget.
func reapCmd() {
	panes, err := tmux.ListPanes()
	if err != nil {
		return
	}
	for _, s := range tmux.SidebarOnlySessions(panes) {
		_ = tmux.KillSession(s)
	}
}
