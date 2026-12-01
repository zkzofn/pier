package main

import (
	"strings"
	"testing"

	"pier/internal/tmux"
)

func TestFormatStatusRight(t *testing.T) {
	usageFrag := "#[fg=magenta]agy #[fg=green]5h:73%#[fg=colour244](2h34m)#[default]"

	// Non-green tmux theme: keep exact original output without dark pill.
	gotPlain := formatStatusRight(usageFrag, "~/dev/pier", "main", false)
	wantPlain := usageFrag + " #[fg=colour244]│#[default] #[fg=cyan]~/dev/pier #[fg=green]⎇ main#[default]"
	if gotPlain != wantPlain {
		t.Errorf("darkPill=false:\ngot:  %q\nwant: %q", gotPlain, wantPlain)
	}
	if strings.Contains(gotPlain, "#[bg=colour235]") {
		t.Errorf("darkPill=false must not wrap in bg pill: %q", gotPlain)
	}

	// Green tmux theme with usage + branch: dark pill, no inner #[default].
	gotPill := formatStatusRight(usageFrag, "~/dev/pier", "main", true)
	if !strings.HasPrefix(gotPill, "#[bg=colour235] ") || !strings.HasSuffix(gotPill, " #[default]") {
		t.Errorf("darkPill=true missing pill wrapper: %q", gotPill)
	}
	for _, want := range []string{"5h:73%", "⎇ main", "#[fg=default,nobold]"} {
		if !strings.Contains(gotPill, want) {
			t.Errorf("darkPill=true missing %q in %q", want, gotPill)
		}
	}
	if count := strings.Count(gotPill, "#[default]"); count != 1 {
		t.Errorf("darkPill=true has %d #[default] tags, want exactly 1 at end: %q", count, gotPill)
	}

	// Green tmux theme without usage (shell pane): with and without branch.
	gotNoBranch := formatStatusRight("", "~/dev/pier", "-", true)
	wantNoBranch := "#[bg=colour235] #[fg=cyan]~/dev/pier #[default]"
	if gotNoBranch != wantNoBranch {
		t.Errorf("darkPill=true no usage no branch:\ngot:  %q\nwant: %q", gotNoBranch, wantNoBranch)
	}

	gotWithBranch := formatStatusRight("", "~/dev/pier", "main", true)
	wantWithBranch := "#[bg=colour235] #[fg=cyan]~/dev/pier #[fg=green]⎇ main #[default]"
	if gotWithBranch != wantWithBranch {
		t.Errorf("darkPill=true no usage with branch:\ngot:  %q\nwant: %q", gotWithBranch, wantWithBranch)
	}
}

func TestFormatStatusLeft(t *testing.T) {
	if got, want := formatStatusLeft("~/dev/pier", "main", false), "#[fg=cyan]~/dev/pier #[fg=green]⎇ main#[default]"; got != want {
		t.Errorf("plain with branch:\ngot:  %q\nwant: %q", got, want)
	}
	if got, want := formatStatusLeft("~/dev/pier", "-", false), "#[fg=cyan]~/dev/pier#[default]"; got != want {
		t.Errorf("plain without branch:\ngot:  %q\nwant: %q", got, want)
	}
	gotPill := formatStatusLeft("~/dev/pier", "main", true)
	wantPill := "#[bg=colour235] #[fg=cyan]~/dev/pier #[fg=green]⎇ main #[default]"
	if gotPill != wantPill {
		t.Errorf("darkPill=true with branch:\ngot:  %q\nwant: %q", gotPill, wantPill)
	}
	if count := strings.Count(gotPill, "#[default]"); count != 1 {
		t.Errorf("darkPill=true should end with exactly 1 #[default], got %d in %q", count, gotPill)
	}
}

func TestFormatStatusUsage(t *testing.T) {
	if got := formatStatusUsage("", true); got != "" {
		t.Errorf("empty usage with darkPill=true = %q, want empty", got)
	}
	if got := formatStatusUsage("", false); got != "" {
		t.Errorf("empty usage with darkPill=false = %q, want empty", got)
	}
	usageFrag := "#[fg=magenta]claude #[fg=green]5h:95%#[fg=colour244](4h41m)#[default]"
	if got := formatStatusUsage(usageFrag, false); got != usageFrag {
		t.Errorf("plain usage = %q, want %q", got, usageFrag)
	}
	gotPill := formatStatusUsage(usageFrag, true)
	if !strings.HasPrefix(gotPill, "#[bg=colour235] ") || !strings.HasSuffix(gotPill, " #[default]") {
		t.Errorf("darkPill=true missing pill wrapper: %q", gotPill)
	}
	if count := strings.Count(gotPill, "#[default]"); count != 1 {
		t.Errorf("darkPill=true should have 1 #[default] at end, got %d in %q", count, gotPill)
	}
}

func TestEffectivePathSidebarFallback(t *testing.T) {
	panes := []tmux.Pane{
		{ID: "%17", Session: "pier", Command: "pier", Path: "/Users/j", Sidebar: true, Role: tmux.RoleSidebar},
		{ID: "%18", Session: "pier", Command: "agy", Path: "/Users/j/dev/pier", WindowActive: true, PaneActive: true},
		{ID: "%19", Session: "other", Command: "claude", Path: "/Users/j/dev/api", WindowActive: true, PaneActive: true},
	}
	if got := effectivePath(panes, "/Users/j", "pier", "%17", nil); got != "/Users/j/dev/pier" {
		t.Errorf("sidebar pane should resolve representative path, got %q", got)
	}
	if got := effectivePath(panes, "/Users/j/dev/pier", "pier", "%18", nil); got != "/Users/j/dev/pier" {
		t.Errorf("normal pane should keep its own path, got %q", got)
	}
}
