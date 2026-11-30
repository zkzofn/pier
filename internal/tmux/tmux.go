// Package tmux wraps the tmux CLI commands pier needs.
package tmux

import (
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
)

// Pane is one tmux pane as reported by list-panes.
type Pane struct {
	Session      string
	WindowIdx    string
	PaneIdx      string
	ID           string // e.g. "%23"
	Command      string // pane_current_command
	Path         string // pane_current_path
	WindowActive bool   // its window is the session's current window
	PaneActive   bool   // it is its window's active pane
	Sidebar      bool   // any pier panel (@pier=1 or @pier=alerts)
	Role         string // @pier value: "1" (left sessions), "alerts" (right alerts), or ""
}

const (
	// SidebarWidth is the fixed left sidebar pane width in columns.
	SidebarWidth = 30
	// AlertsWidth is the fixed right alerts pane width in columns.
	AlertsWidth = 30
	// MinWindowWidthForAlerts skips auto-creating the right alerts pane when a
	// terminal window is too narrow for a 3-column layout.
	MinWindowWidthForAlerts = 100

	RoleSidebar = "1"
	RoleAlerts  = "alerts"
)

const paneFormat = "#{session_name}\t#{window_index}\t#{pane_index}\t#{pane_id}\t#{pane_current_command}\t#{pane_current_path}\t#{window_active}\t#{pane_active}\t#{@pier}"

func run(args ...string) (string, error) {
	out, err := exec.Command("tmux", args...).Output()
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok && len(ee.Stderr) > 0 {
			return "", fmt.Errorf("tmux %s: %s", args[0], strings.TrimSpace(string(ee.Stderr)))
		}
		return "", fmt.Errorf("tmux %s: %w", args[0], err)
	}
	// Trim newlines ONLY: a trailing empty tab-separated field (e.g. unset
	// @pier on the last pane line) must survive, or that pane vanishes.
	return strings.Trim(string(out), "\n"), nil
}

// ParsePanes parses list-panes output lines in paneFormat.
func ParsePanes(out string) []Pane {
	var panes []Pane
	for _, line := range strings.Split(out, "\n") {
		if line == "" {
			continue
		}
		f := strings.Split(line, "\t")
		// The trailing @pier field is empty for normal panes and may get
		// stripped along the way; require only the 8 guaranteed fields.
		if len(f) < 8 {
			continue
		}
		role := ""
		if len(f) >= 9 {
			role = f[8]
		}
		panes = append(panes, Pane{
			Session:      f[0],
			WindowIdx:    f[1],
			PaneIdx:      f[2],
			ID:           f[3],
			Command:      f[4],
			Path:         f[5],
			WindowActive: f[6] == "1",
			PaneActive:   f[7] == "1",
			Sidebar:      role == RoleSidebar || role == RoleAlerts,
			Role:         role,
		})
	}
	return panes
}

// ListPanes returns every pane on the tmux server.
func ListPanes() ([]Pane, error) {
	out, err := run("list-panes", "-a", "-F", paneFormat)
	if err != nil {
		return nil, err
	}
	return ParsePanes(out), nil
}

// CurrentSession returns the session this process belongs to (via $TMUX_PANE),
// falling back to the current client's session.
func CurrentSession() string {
	if pane := os.Getenv("TMUX_PANE"); pane != "" {
		if out, err := run("display-message", "-t", pane, "-p", "#{session_name}"); err == nil {
			return out
		}
	}
	out, _ := run("display-message", "-p", "#{client_session}")
	return out
}

// Jump focuses the given pane: selects it inside its window/session and
// switches every client viewing our session over to the target session.
func Jump(paneID string) error {
	if _, err := run("select-pane", "-t", paneID); err != nil {
		return err
	}
	if _, err := run("select-window", "-t", paneID); err != nil {
		return err
	}
	target, err := run("display-message", "-t", paneID, "-p", "#{session_name}")
	if err != nil {
		return err
	}
	cur := CurrentSession()
	if cur == target {
		return nil
	}
	// A pane-bound TUI cannot tell which client a click came from, but the
	// click itself just bumped that client's activity — so among clients
	// viewing OUR session, the most recently active one is the clicker.
	// Switch only that one; the others keep their screens. No fallback to
	// arbitrary clients: that would yank someone else's screen.
	out, _ := run("list-clients", "-F", "#{client_name}\t#{client_session}\t#{client_activity}")
	if best := PickMostRecentClient(out, cur); best != "" {
		_, err := run("switch-client", "-c", best, "-t", target)
		return err
	}
	return nil
}

// PickMostRecentClient returns the most recently active client attached to
// the given session, parsing "name\tsession\tactivity" lines.
func PickMostRecentClient(listClientsOut, session string) string {
	var best string
	var bestAct int64 = -1
	for _, line := range strings.Split(listClientsOut, "\n") {
		f := strings.Split(line, "\t")
		if len(f) != 3 || f[1] != session {
			continue
		}
		act, err := strconv.ParseInt(f[2], 10, 64)
		if err != nil {
			continue
		}
		if act > bestAct {
			bestAct, best = act, f[0]
		}
	}
	return best
}

// SessionNames returns the set of existing tmux session names.
func SessionNames() map[string]bool {
	names := map[string]bool{}
	out, _ := run("list-sessions", "-F", "#{session_name}")
	for _, s := range strings.Split(out, "\n") {
		if s != "" {
			names[s] = true
		}
	}
	return names
}

// SidebarOnlySessions returns, sorted, the sessions whose every pane is a
// sidebar — what is left after a session's real panes exited. `pier reap`
// kills them from the pane-exited hook; the sidebar's own alone-check is only
// the fallback for servers without the hook.
func SidebarOnlySessions(panes []Pane) []string {
	real := map[string]bool{}
	seen := map[string]bool{}
	for _, p := range panes {
		seen[p.Session] = true
		if !p.Sidebar {
			real[p.Session] = true
		}
	}
	var out []string
	for s := range seen {
		if !real[s] {
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out
}

// StatusBg queries tmux for the effective status-right background color.
// Returns "" on error or outside tmux.
func StatusBg() string {
	out, err := run("display-message", "-p", "#{status-style}\t#{status-right-style}")
	if err != nil {
		return ""
	}
	parts := strings.SplitN(out, "\t", 2)
	if len(parts) < 2 {
		return ParseStatusBg(parts[0], "")
	}
	return ParseStatusBg(parts[0], parts[1])
}

// ParseStatusBg extracts the effective status-right background from tmux's
// status-style and status-right-style strings.
func ParseStatusBg(statusStyle, statusRightStyle string) string {
	if bg := extractStyleBg(statusRightStyle); bg != "" && !strings.EqualFold(bg, "default") {
		return bg
	}
	return extractStyleBg(statusStyle)
}

func extractStyleBg(style string) string {
	var bg string
	for _, tok := range strings.FieldsFunc(style, func(r rune) bool {
		return r == ',' || r == ' ' || r == '\t'
	}) {
		if len(tok) > 3 && strings.EqualFold(tok[:3], "bg=") {
			bg = strings.TrimSpace(tok[3:])
		}
	}
	return bg
}

// IsGreenBg reports whether bg names tmux's default green status background
// (or a green 16-color variant) where green foreground text becomes unreadable.
func IsGreenBg(bg string) bool {
	switch strings.ToLower(strings.TrimSpace(bg)) {
	case "green", "brightgreen", "colour2", "color2", "colour10", "color10":
		return true
	default:
		return false
	}
}

// NewSessionDetached creates a detached session at path running command
// (empty: tmux's default shell) without touching any client. Starts the
// server if none is running.
func NewSessionDetached(name, path, command string) error {
	args := []string{"new-session", "-d", "-s", name, "-c", path}
	if command != "" {
		args = append(args, command)
	}
	_, err := run(args...)
	return err
}

// NewSessionAndSwitch creates a detached session at path running command
// (empty: tmux's default shell) and switches the current client to it.
// Inside a popup the current client is the one hosting the popup — exactly
// who asked. A failed switch (headless contexts have no client) is not an
// error: the session exists either way.
func NewSessionAndSwitch(name, path, command string) error {
	if err := NewSessionDetached(name, path, command); err != nil {
		return err
	}
	_, _ = run("switch-client", "-t", name)
	return nil
}

// SwitchTo focuses an existing session from the current client.
func SwitchTo(session string) error {
	_, err := run("switch-client", "-t", session)
	return err
}

// Attach runs `tmux attach-session` as a child with our terminal and returns
// when the client exits — for standalone (outside-tmux) contexts where there
// is no client to switch. When the client left cleanly because the server is
// gone (the last session was closed), the "[exited]" line tmux just printed
// is erased so the terminal looks as it did before pier ran; a deliberate
// detach (server still up) keeps tmux's "[detached …]" message, and a
// non-zero client exit keeps whatever tmux said.
func Attach(session string) error {
	cmd := exec.Command("tmux", "attach-session", "-t", "="+session)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	// The client owns the tty in raw mode, so these normally never arrive;
	// ignoring them covers the mode-switch instants, when a stray ^C must
	// not kill us and leave the client orphaned under a shell that thinks
	// the job is done. SIGTSTP keeps its default so ^Z stops the whole job.
	signal.Ignore(syscall.SIGINT, syscall.SIGQUIT)
	defer signal.Reset(syscall.SIGINT, syscall.SIGQUIT)
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("tmux attach %s: %w", session, err)
	}
	if ServerAlive() {
		return nil
	}
	_, _ = os.Stdout.WriteString("\x1b[1A\x1b[2K")
	return nil
}

// ServerAlive reports whether a tmux server with at least one session is up.
func ServerAlive() bool {
	return exec.Command("tmux", "has-session").Run() == nil
}

// KillSession kills a session by exact name ("=" disables prefix matching —
// this one is destructive, "web" must never match "web2").
func KillSession(session string) error {
	_, err := run("kill-session", "-t", "="+session)
	return err
}

// AllSessions returns session names in tmux list order.
func AllSessions() []string {
	out, _ := run("list-sessions", "-F", "#{session_name}")
	var names []string
	for _, s := range strings.Split(out, "\n") {
		if s != "" {
			names = append(names, s)
		}
	}
	return names
}

// openPopup opens a centered popup running cmd on the client that just
// interacted with our session.
func openPopup(session string, w, h int, title, cmd string) error {
	args := []string{"display-popup", "-E", "-w", strconv.Itoa(w), "-h", strconv.Itoa(h), "-T", title}
	out, _ := run("list-clients", "-F", "#{client_name}\t#{client_session}\t#{client_activity}")
	if client := PickMostRecentClient(out, session); client != "" {
		args = append(args, "-c", client)
	}
	args = append(args, cmd)
	_, err := run(args...)
	return err
}

// OpenNewPopup opens the new-session picker popup. Keep the geometry and
// title in sync with the prefix+N binding in setup.tmuxBlock.
func OpenNewPopup(self, session string) error {
	return openPopup(session, 46, 22, " New session ", self+" new")
}

// OpenKeysPopup opens the keybinding cheatsheet popup. Keep the geometry in
// sync with ui.keysContent.
func OpenKeysPopup(self, session string) error {
	return openPopup(session, 46, 31, " Pier keys ", self+" keys")
}

// paneByRoleIn returns the pane id of an existing pier panel in the session.
func paneByRoleIn(session, role string) string {
	out, _ := run("list-panes", "-s", "-t", session, "-F", "#{pane_id}\t#{@pier}")
	for _, line := range strings.Split(out, "\n") {
		f := strings.Split(line, "\t")
		if len(f) == 2 && f[1] == role {
			return f[0]
		}
	}
	return ""
}

func sidebarPaneIn(session string) string {
	return paneByRoleIn(session, RoleSidebar)
}

func alertsPaneIn(session string) string {
	return paneByRoleIn(session, RoleAlerts)
}

// EnsureSidebar creates a left sidebar pane running `self run` in the
// session's active window unless the session already has one. Idempotent.
func EnsureSidebar(session, self string) error {
	if session == "" {
		return fmt.Errorf("no target session (not inside tmux?)")
	}
	if unlock := lockEnsure(session); unlock != nil {
		defer unlock()
	}
	if sidebarPaneIn(session) != "" {
		return nil
	}
	paneID, err := run("split-window", "-hbf", "-l", fmt.Sprint(SidebarWidth), "-d", "-P", "-F", "#{pane_id}",
		"-t", session+":.", "exec "+self+" run")
	if err != nil {
		return err
	}
	_, err = run("set-option", "-p", "-t", paneID, "@pier", RoleSidebar)
	return err
}

// AlertsEnabled reports whether the global alerts panel toggle (@pier_alerts)
// is on (default true when unset).
func AlertsEnabled() bool {
	out, err := run("show-option", "-gqv", "@pier_alerts")
	if err != nil {
		return true
	}
	return strings.TrimSpace(out) != "0"
}

// SetAlertsEnabled updates the global @pier_alerts tmux server option.
func SetAlertsEnabled(on bool) {
	val := "1"
	if !on {
		val = "0"
	}
	_, _ = run("set-option", "-gq", "@pier_alerts", val)
}

func createAlertsPane(session, self string, checkWidth bool) error {
	if unlock := lockEnsure(session + "-alerts"); unlock != nil {
		defer unlock()
	}
	if alertsPaneIn(session) != "" {
		return nil
	}
	if checkWidth {
		if out, err := run("display-message", "-t", session+":.", "-p", "#{window_width}"); err == nil {
			if w, err := strconv.Atoi(strings.TrimSpace(out)); err == nil && w > 0 && w < MinWindowWidthForAlerts {
				return nil
			}
		}
	}
	paneID, err := run("split-window", "-hf", "-l", fmt.Sprint(AlertsWidth), "-d", "-P", "-F", "#{pane_id}",
		"-t", session+":.", "exec "+self+" alerts")
	if err != nil {
		return err
	}
	_, err = run("set-option", "-p", "-t", paneID, "@pier", RoleAlerts)
	return err
}

// EnsureAlerts creates the right-side alerts pane running `self alerts` in the
// session's active window when globally enabled and the window is wide enough.
func EnsureAlerts(session, self string) error {
	if session == "" {
		return fmt.Errorf("no target session (not inside tmux?)")
	}
	if !AlertsEnabled() {
		return nil
	}
	return createAlertsPane(session, self, true)
}

// IsSessionAttached reports whether any tmux client is currently viewing session.
func IsSessionAttached(session string) bool {
	if session == "" {
		return false
	}
	out, err := run("list-clients", "-F", "#{client_session}")
	if err != nil {
		return false
	}
	for _, line := range strings.Split(out, "\n") {
		if strings.TrimSpace(line) == session {
			return true
		}
	}
	return false
}

// DisplayMessage shows a transient status message on the active tmux client.
func DisplayMessage(msg string) {
	if msg == "" {
		return
	}
	_, _ = run("display-message", msg)
}

// KillAllAlertsPanes kills every right-side alerts pane across the tmux server.
func KillAllAlertsPanes() error {
	panes, err := ListPanes()
	if err != nil {
		return err
	}
	var firstErr error
	for _, p := range panes {
		if p.Role == RoleAlerts {
			if _, kerr := run("kill-pane", "-t", p.ID); kerr != nil && firstErr == nil {
				firstErr = kerr
			}
		}
	}
	return firstErr
}

// ToggleAlerts toggles the action-alerts panel:
// - If currently open in session: mute globally (@pier_alerts=0) and close all alerts panes.
// - If currently muted: unmute (@pier_alerts=1) and open if there are actionable alerts.
// - If enabled but closed: open if actionable alerts exist, else mute.
func ToggleAlerts(session, self string, hasActionable bool) error {
	if session == "" {
		return fmt.Errorf("no target session (not inside tmux?)")
	}
	if id := alertsPaneIn(session); id != "" {
		SetAlertsEnabled(false)
		if err := KillAllAlertsPanes(); err != nil {
			_, _ = run("kill-pane", "-t", id)
		}
		DisplayMessage("pier: alerts muted (prefix+a to resume)")
		return nil
	}
	if !AlertsEnabled() {
		SetAlertsEnabled(true)
		if hasActionable {
			return createAlertsPane(session, self, false)
		}
		DisplayMessage("pier: alerts auto-show enabled (no pending actions)")
		return nil
	}
	if hasActionable {
		return createAlertsPane(session, self, false)
	}
	SetAlertsEnabled(false)
	DisplayMessage("pier: alerts muted (prefix+a to enable)")
	return nil
}

func lockEnsure(session string) func() {
	safe := strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			return r
		}
		return '_'
	}, session)
	if safe == "" {
		safe = "default"
	}
	f, err := os.OpenFile(filepath.Join(os.TempDir(), "pier-ensure-"+safe+".lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		_ = f.Close()
		return nil
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}
}

// RestoreWidth resizes a pane back to the fixed sidebar width. Multi-client
// layout reflows can squeeze the sidebar; the TUI calls this to self-heal.
func RestoreWidth(paneID string) {
	_, _ = run("resize-pane", "-t", paneID, "-x", fmt.Sprint(SidebarWidth))
}

// RestoreAlertsWidth resizes an alerts pane back to the fixed alerts width.
func RestoreAlertsWidth(paneID string) {
	_, _ = run("resize-pane", "-t", paneID, "-x", fmt.Sprint(AlertsWidth))
}

// ToggleSidebar kills the session's sidebar pane if present, else creates one.
func ToggleSidebar(session, self string) error {
	if id := sidebarPaneIn(session); id != "" {
		_, err := run("kill-pane", "-t", id)
		return err
	}
	return EnsureSidebar(session, self)
}
