package tmux

import (
	"strings"
	"testing"
)

func TestPickMostRecentClient(t *testing.T) {
	out := "/dev/ttys002\tterminal\t1784176097\n" +
		"/dev/ttys035\tterminal\t1784179999\n" + // clicked just now
		"/dev/ttys011\tweb\t1784180500\n" + // other session, ignore
		"bad\tline\n"

	if got := PickMostRecentClient(out, "terminal"); got != "/dev/ttys035" {
		t.Errorf("want most recent terminal client, got %q", got)
	}
	if got := PickMostRecentClient(out, "web"); got != "/dev/ttys011" {
		t.Errorf("want web client, got %q", got)
	}
	if got := PickMostRecentClient(out, "nosuch"); got != "" {
		t.Errorf("want empty for unattached session, got %q", got)
	}
	if got := PickMostRecentClient("", "terminal"); got != "" {
		t.Errorf("want empty for no clients, got %q", got)
	}
}

func TestSidebarOnlySessions(t *testing.T) {
	panes := []Pane{
		{Session: "gone", ID: "%1", Sidebar: true},
		{Session: "alive", ID: "%2", Sidebar: true},
		{Session: "alive", ID: "%3", Command: "zsh"},
		{Session: "bare", ID: "%4", Command: "claude"},
		{Session: "also-gone", ID: "%5", Sidebar: true},
	}
	got := SidebarOnlySessions(panes)
	if len(got) != 2 || got[0] != "also-gone" || got[1] != "gone" {
		t.Errorf("want [also-gone gone] (sorted), got %v", got)
	}
	if got := SidebarOnlySessions(nil); len(got) != 0 {
		t.Errorf("no panes -> nothing to reap, got %v", got)
	}
}

func TestParseStatusBg(t *testing.T) {
	cases := []struct {
		statusStyle      string
		statusRightStyle string
		want             string
	}{
		{"bg=green,fg=black", "default", "green"},
		{"bg=colour235,fg=white", "default", "colour235"},
		{"bg=green,fg=black", "bg=black", "black"},
		{"", "", ""},
	}
	for _, tc := range cases {
		if got := ParseStatusBg(tc.statusStyle, tc.statusRightStyle); got != tc.want {
			t.Errorf("ParseStatusBg(%q, %q) = %q, want %q", tc.statusStyle, tc.statusRightStyle, got, tc.want)
		}
	}
}

func TestIsGreenBg(t *testing.T) {
	for _, bg := range []string{"green", "colour2", "color2", "brightgreen", "colour10", "color10", " GREEN "} {
		if !IsGreenBg(bg) {
			t.Errorf("IsGreenBg(%q) = false, want true", bg)
		}
	}
	for _, bg := range []string{"black", "colour235", "default", "", "#1e1e2e"} {
		if IsGreenBg(bg) {
			t.Errorf("IsGreenBg(%q) = true, want false", bg)
		}
	}
}

func TestParsePanesRoles(t *testing.T) {
	out := strings.Join([]string{
		"s1\t0\t0\t%1\tpier\t/dev/a\t1\t0\t1",
		"s1\t0\t1\t%2\tclaude\t/dev/a\t1\t1\t",
		"s1\t0\t2\t%3\tpier\t/dev/a\t1\t0\talerts",
	}, "\n")
	panes := ParsePanes(out)
	if len(panes) != 3 {
		t.Fatalf("got %d panes, want 3", len(panes))
	}
	if !panes[0].Sidebar || panes[0].Role != RoleSidebar {
		t.Errorf("pane 0 = %+v, want Sidebar=true Role=1", panes[0])
	}
	if panes[1].Sidebar || panes[1].Role != "" {
		t.Errorf("pane 1 = %+v, want Sidebar=false Role=\"\"", panes[1])
	}
	if !panes[2].Sidebar || panes[2].Role != RoleAlerts {
		t.Errorf("pane 2 = %+v, want Sidebar=true Role=alerts", panes[2])
	}
}

func TestSidebarOnlySessionsIncludesAlertsPane(t *testing.T) {
	panes := ParsePanes(strings.Join([]string{
		"dead\t0\t0\t%1\tpier\t/dev/a\t1\t0\t1",
		"dead\t0\t1\t%2\tpier\t/dev/a\t1\t0\talerts",
		"alive\t0\t0\t%3\tpier\t/dev/b\t1\t0\t1",
		"alive\t0\t1\t%4\tclaude\t/dev/b\t1\t1\t",
		"alive\t0\t2\t%5\tpier\t/dev/b\t1\t0\talerts",
	}, "\n"))
	got := SidebarOnlySessions(panes)
	if len(got) != 1 || got[0] != "dead" {
		t.Errorf("SidebarOnlySessions = %v, want [dead]", got)
	}
}
