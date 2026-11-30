// Package launch is the bare `pier` entry point — what the shell alias
// (e.g. `cl`) runs: first-run wizard, daily update check, tmux block
// refresh, then the picker (outside tmux) or claude in place (inside).
package launch

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"pier/internal/agent"
	"pier/internal/onboard"
	"pier/internal/prompt"
	"pier/internal/setup"
	"pier/internal/tmux"
	"pier/internal/ui"
	"pier/internal/update"
)

// Kind is how main should treat the command line.
type Kind int

const (
	KindLaunch      Kind = iota // no args: the launcher
	KindPassthrough             // leading -flag: straight to the default agent
	KindHelp
	KindVersion
	KindSubcommand // a known pier subcommand
	KindUnknown    // a bare word pier doesn't know — usage, not an agent launch
)

// subcommands are pier's own verbs; keep in sync with main.go's switch.
var subcommands = map[string]bool{
	"setup": true, "agent": true, "alias": true, "run": true, "alerts": true,
	"new": true, "keys": true, "ensure": true, "toggle": true, "done": true,
	"reap": true, "hook": true, "status": true, "statusline": true, "upgrade": true,
}

// Classify decides what the arguments mean. Flags go to the default agent so
// `pier -r` or `pier -c` works directly, except pier's own -v/-h; unknown
// bare words are a usage error rather than an agent launch, so typos don't
// start a session.
func Classify(args []string) Kind {
	if len(args) == 0 {
		return KindLaunch
	}
	switch args[0] {
	case "-h", "--help", "help":
		return KindHelp
	case "-v", "--version", "version":
		return KindVersion
	}
	if strings.HasPrefix(args[0], "-") {
		return KindPassthrough
	}
	if subcommands[args[0]] {
		return KindSubcommand
	}
	return KindUnknown
}

// Passthrough replaces this process with the configured default agent + args.
func Passthrough(args []string) error {
	cfg, _ := onboard.Load(onboard.ConfigPath())
	avail := agent.Available(cfg.Agents, exec.LookPath)
	spec := avail[agent.Resolve(cfg.Agent, avail)]
	cmdArgs := strings.Fields(spec.Command())
	if len(cmdArgs) == 0 {
		cmdArgs = []string{spec.Name}
	}
	bin := cmdArgs[0]
	path, err := exec.LookPath(bin)
	if err != nil {
		return fmt.Errorf("%s not found in PATH", bin)
	}
	return syscall.Exec(path, append(cmdArgs, args...), os.Environ())
}

// Run is bare `pier`: wizard (once) → update check (daily) → tmux block
// refresh → outside tmux, the picker and an attach; inside, claude in this
// pane. version is pier's own, self its executable path.
func Run(version, self string) error {
	if _, err := exec.LookPath("tmux"); err != nil {
		return fmt.Errorf("tmux not found in PATH — install it first (e.g. `brew install tmux`), then re-run `pier`")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	if prompt.IsTerminal() {
		p := prompt.Std()
		cfg, ok := onboard.Load(onboard.ConfigPath())
		if !ok {
			if err := onboard.Wizard(p, onboard.DefaultEnv(self)); err != nil {
				fmt.Fprintln(os.Stderr, "pier: first-run wizard:", err)
			}
		} else if cfg.Agent == "" {
			if err := onboard.EnsureAgent(p, onboard.DefaultEnv(self)); err != nil {
				fmt.Fprintln(os.Stderr, "pier: default agent setup:", err)
			}
		}
		if checkUpdate(p, version, self) {
			return reexec()
		}
	}
	tmuxConf := filepath.Join(home, ".tmux.conf")
	if msg, err := setup.RefreshTmuxBlock(tmuxConf, self); err == nil && msg != "" {
		fmt.Println(msg)
		if reloaded := setup.ReloadTmux(tmuxConf); reloaded != "" {
			fmt.Println(reloaded)
		}
	}
	if os.Getenv("TMUX") != "" {
		return Passthrough(nil)
	}
	attach, err := ui.RunNew()
	if err != nil || attach == "" {
		return err
	}
	return tmux.Attach(attach)
}

// formulaURL is the tap formula the version check reads; PIER_UPDATE_URL
// overrides it (e2e).
func formulaURL() string {
	if u := os.Getenv("PIER_UPDATE_URL"); u != "" {
		return u
	}
	return update.FormulaURL
}

// Upgrade is `pier upgrade`: ask the tap right now — no daily cache, the
// user asked — and run the Homebrew upgrade when there is one. Source
// installs get the git instructions instead.
func Upgrade(version, self string) error {
	latest, err := update.Refresh(update.CachePath(), formulaURL(), time.Now(), func(u string) (string, error) {
		return update.Fetch(u, 5*time.Second)
	})
	if err != nil {
		return fmt.Errorf("checking the Homebrew tap: %w", err)
	}
	if !update.Newer(latest, version) {
		fmt.Printf("pier %s is up to date (Homebrew tap has %s)\n", version, latest)
		return nil
	}
	if !update.IsBrewInstall(self) {
		fmt.Printf("pier %s is available (you have %s).\nThis is a source install — update it with:\n  cd <your pier checkout> && git pull && make setup\n", latest, version)
		return nil
	}
	fmt.Printf("upgrading pier %s → %s\n", version, latest)
	if err := update.Upgrade(os.Stdout); err != nil {
		return err
	}
	fmt.Println("done — `pier` from here on runs the new version")
	return nil
}

// checkUpdate runs the daily tap check and, for brew installs, offers the
// upgrade. Returns true when the binary was replaced and must be re-exec'd.
func checkUpdate(p *prompt.Prompter, version, self string) bool {
	if os.Getenv("PIER_NO_UPDATE_CHECK") != "" {
		return false
	}
	now := time.Now()
	latest, notify := update.Check(update.CachePath(), formulaURL(), version, now, func(u string) (string, error) {
		return update.Fetch(u, 2*time.Second)
	})
	if !notify {
		return false
	}
	update.MarkNotified(update.CachePath(), now)
	if !update.IsBrewInstall(self) {
		fmt.Fprintf(p.Out, "pier %s is available (you have %s) — run `pier upgrade` for how to update\n", latest, version)
		return false
	}
	if !p.YesNo(fmt.Sprintf("pier %s is available (you have %s). Upgrade with Homebrew now?", latest, version), false) {
		return false
	}
	if err := update.Upgrade(p.Out); err != nil {
		fmt.Fprintln(p.Out, "upgrade failed:", err)
		return false
	}
	fmt.Fprintf(p.Out, "upgraded to %s — restarting\n", latest)
	return true
}

// reexec restarts pier through PATH so the freshly installed binary runs.
func reexec() error {
	exe, err := exec.LookPath("pier")
	if err != nil {
		exe = os.Args[0]
	}
	return syscall.Exec(exe, os.Args, os.Environ())
}
