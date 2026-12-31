// Package install implements `spindle install`: it plans every change to the
// user's harness settings, prints each one, and applies them only with consent.
package install

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/stanlrt/spindle/internal/cli"
	"github.com/stanlrt/spindle/internal/config"
	"github.com/stanlrt/spindle/internal/gitx"
	agyplugins "github.com/stanlrt/spindle/internal/harness/agy"
	"github.com/stanlrt/spindle/internal/harness/claudecode"
	codexharness "github.com/stanlrt/spindle/internal/harness/codex"
	"github.com/stanlrt/spindle/skills"
)

// Env is everything Run reads from the outside world.
type Env struct {
	Getenv   func(string) string
	Home     string
	Exe      string // absolute path of this binary
	RepoRoot string // optional git repo root; when set, repo-local legacy plugins are also disabled
	TTY      bool   // stdin is a terminal
	// StatuslineEmbedded: the user's statusline already embeds the spindle
	// segment (statusline.embedded), so install leaves a foreign command alone.
	StatuslineEmbedded bool
	In                 io.Reader
	Out                io.Writer
	Claude             func(args ...string) error   // runs the harness CLI; nil when it is not on PATH
	Agy                agyplugins.Runner            // runs the agy CLI; nil when it is not on PATH
	LookPath           func(string) (string, error) // optional binary lookup for agy/codex statuslines; nil skips PATH lookup
}

// Options are the install flags.
type Options struct {
	DryRun, Yes bool
	PluginDir   string
}

const defaultPluginSource = "stanlrt/spindle"

// quote wraps s in single quotes; a single quote inside s is an error.
func quote(s string) (string, error) {
	if strings.Contains(s, "'") {
		return "", fmt.Errorf("install: path %q contains a single quote", s)
	}
	return "'" + s + "'", nil
}

// tomlString renders s as a TOML basic string.
func tomlString(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch {
		case r == '\\':
			b.WriteString(`\\`)
		case r == '"':
			b.WriteString(`\"`)
		case r < 0x20 || r == 0x7f:
			fmt.Fprintf(&b, `\u%04X`, r)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

// Run plans the changes, prints them and, with consent, applies them.
func Run(e Env, o Options) error {
	settingsPath := claudecode.SettingsPath(e.Getenv, e.Home)
	s, err := claudecode.Load(settingsPath)
	if err != nil {
		return err
	}
	qExe, err := quote(e.Exe)
	if err != nil {
		return err
	}

	var (
		changes       []string
		notes         []string
		settingsW     bool // user settings need a write
		localSettings *claudecode.Settings
		localW        bool    // repo .claude/settings.local.json needs a write
		wrapOld       *string // old statusline command to record in the user file
		runClaude     [][]string
		disableAgy    []string
		agyStatus     *agyplugins.StatuslinePlan
		codexStatus   *codexharness.StatuslinePlan
		skillsPlan    *skills.InstallPlan
	)

	var allow []string
	for _, rule := range claudecode.AllowRules {
		if !s.HasAllow(rule) {
			s.AddAllow(rule)
			allow = append(allow, rule)
		}
	}
	if len(allow) > 0 {
		settingsW = true
		changes = append(changes, allowLine(allow, settingsPath))
	}

	typ, old, has := s.StatusLine()
	commandLine := !has || claudecode.IsCommandType(typ)
	wrapped := func() (string, error) {
		qSettings, err := quote(settingsPath)
		if err != nil {
			return "", err
		}
		return qExe + " statusline --wrapped --settings " + qSettings, nil
	}
	switch {
	case !commandLine:
		notes = append(notes, fmt.Sprintf("statusline type %s is not a command; left as is", typ))
	case !has || old == "":
		s.SetStatusLineCommand(qExe + " statusline")
		settingsW = true
		changes = append(changes, "statusline: "+qExe+" statusline")
	case s.ShowsSpindle(e.Exe):
		// Already spindle's: re-point it at this binary and keep its
		// arguments, so a wrapped command keeps the --settings path its
		// stored [[statusline.wrapped]] entry is keyed by.
		_, rest, _ := s.SpindleStatusline(e.Exe)
		want := qExe + rest
		if old != want {
			s.SetStatusLineCommand(want)
			settingsW = true
			changes = append(changes, "statusline: repoint to "+qExe)
		}
	case e.StatuslineEmbedded:
		// The user's own command already shows spindle: keep it, wrap nothing.
		notes = append(notes, "statusline embeds spindle (statusline.embedded); left as is")
	default:
		want, err := wrapped()
		if err != nil {
			return err
		}
		o := old
		wrapOld = &o
		s.SetStatusLineCommand(want)
		settingsW = true
		changes = append(changes, "wrap statusline "+old)
	}

	if commandLine && s.SetStatusLineRefresh(claudecode.DefaultRefreshSeconds) {
		settingsW = true
		n := claudecode.DefaultRefreshSeconds
		changes = append(changes, fmt.Sprintf("statusline refreshInterval %d s: the statusline re-runs every %d s, so an idle alert shows in a quiet session (undo: spindle doctor --fix statusline-refresh; a later spindle install sets it again)", n, n))
	}

	if s.SetEnvDefault(claudecode.AutoBackgroundEnv, claudecode.AutoBackgroundTimeoutMS) {
		settingsW = true
		changes = append(changes, fmt.Sprintf("env %s=%s in %s: moves main-agent shell commands longer than 5 s to the background",
			claudecode.AutoBackgroundEnv, claudecode.AutoBackgroundTimeoutMS, settingsPath))
	} else if _, isStr := s.Env(claudecode.AutoBackgroundEnv); !isStr && s.HasEnv(claudecode.AutoBackgroundEnv) {
		notes = append(notes, fmt.Sprintf("env %s in %s is not a JSON string; left as is",
			claudecode.AutoBackgroundEnv, settingsPath))
	}

	var marketplace []string // the marketplace add, whose failure is only a note
	switch on, set := s.EnabledPlugins()[claudecode.PluginKey]; {
	case on:
	case set:
		// Installed but disabled in the user settings: enable it.
		runClaude = [][]string{claudecode.EnableArgs()}
	default:
		src := o.PluginDir
		if src == "" {
			src = defaultPluginSource
		}
		marketplace = claudecode.MarketplaceAddArgs(src)
		runClaude = [][]string{marketplace, claudecode.InstallArgs()}
	}
	for _, args := range runClaude {
		line := claudeLine(args)
		if e.Claude != nil {
			changes = append(changes, line)
		} else {
			notes = append(notes, "run: "+line)
		}
	}

	legacyUser := s.LegacyEnabled()
	for _, key := range legacyUser {
		s.SetEnabledPlugin(key, false)
		settingsW = true
		changes = append(changes, fmt.Sprintf("disable legacy plugin %s in %s (spindle replaces it)", key, settingsPath))
	}
	if e.RepoRoot != "" {
		localPath := filepath.Join(e.RepoRoot, ".claude", "settings.local.json")
		ls, lerr := claudecode.Load(localPath)
		if lerr != nil {
			return lerr
		}
		repoFindings := claudecode.EffectiveLegacyEnabledWithUser(e.RepoRoot, s)
		for _, lf := range repoFindings {
			ls.SetEnabledPlugin(lf.Key, false)
			localSettings = ls
			localW = true
			changes = append(changes, fmt.Sprintf("disable legacy plugin %s in %s (spindle replaces it)", lf.Key, localPath))
		}
	}
	if e.Agy != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		agyLegacy, aerr := agyplugins.ListLegacyEnabled(ctx, e.Agy)
		cancel()
		if aerr != nil {
			notes = append(notes, fmt.Sprintf("cannot list agy plugins (%v); skipping agy legacy plugin check", aerr))
		} else {
			for _, name := range agyLegacy {
				disableAgy = append(disableAgy, name)
				changes = append(changes, fmt.Sprintf("%s plugin disable %s (spindle replaces it)", agyplugins.CLI, name))
			}
		}
	}

	agyLookPath := func(name string) (string, error) {
		if e.LookPath != nil {
			return e.LookPath(name)
		}
		if e.Agy != nil && name == agyplugins.CLI {
			return agyplugins.CLI, nil
		}
		return "", exec.ErrNotFound
	}
	codexLookPath := func(name string) (string, error) {
		if e.LookPath != nil {
			return e.LookPath(name)
		}
		return "", exec.ErrNotFound
	}

	agyStatus, err = agyplugins.PlanStatusline(agyplugins.StatuslineOptions{
		Getenv:   e.Getenv,
		Home:     e.Home,
		LookPath: agyLookPath,
	})
	if err != nil {
		return err
	}
	if agyStatus.NeedsChange {
		changes = append(changes, agyStatus.Summary...)
	}

	codexStatus, err = codexharness.PlanStatusline(codexharness.StatuslineOptions{
		Getenv:   e.Getenv,
		Home:     e.Home,
		LookPath: codexLookPath,
	})
	if err != nil {
		return err
	}
	if codexStatus.NeedsChange {
		changes = append(changes, codexStatus.Summary...)
	}

	skillsPlan, err = skills.PlanInstall(e.Home)
	if err != nil {
		return err
	}
	if skillsPlan.NeedsChange {
		changes = append(changes, skillsPlan.Summary...)
	}
	notes = append(notes, skillsPlan.Notes...)

	for _, c := range changes {
		fmt.Fprintln(e.Out, "+ "+c)
	}
	for _, n := range notes {
		fmt.Fprintln(e.Out, "! "+n)
	}
	if len(changes) == 0 {
		if hasRun(notes) {
			fmt.Fprintln(e.Out, "spindle install: nothing to apply; run the commands above")
		} else {
			fmt.Fprintln(e.Out, "spindle install: nothing to do")
		}
		return nil
	}

	if o.DryRun || !consent(e, o) {
		fmt.Fprintln(e.Out, "nothing changed; re-run with --yes to apply")
		return nil
	}

	if wrapOld != nil {
		if err := appendWrapped(settingsPath, *wrapOld); err != nil {
			return err
		}
	}
	if settingsW {
		if err := backup(settingsPath); err != nil {
			return err
		}
		if err := s.Save(); err != nil {
			return err
		}
	}
	if localW && localSettings != nil {
		if err := localSettings.Save(); err != nil {
			return err
		}
	}
	if e.Claude != nil {
		for _, args := range runClaude {
			err := e.Claude(args...)
			switch {
			case err == nil:
			case slices.Equal(args, marketplace):
				// The marketplace may already be added; the install
				// that follows says whether the plugin is reachable.
				fmt.Fprintf(e.Out, "! %s failed (%v); continuing\n", claudeLine(args), err)
			default:
				return fmt.Errorf("install: %s: %w", claudeLine(args), err)
			}
		}
	}
	if e.Agy != nil {
		for _, name := range disableAgy {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			_, aerr := e.Agy(ctx, "plugin", "disable", name)
			cancel()
			if aerr != nil {
				return fmt.Errorf("install: %s plugin disable %s: %w", agyplugins.CLI, name, aerr)
			}
		}
	}
	if agyStatus != nil && agyStatus.NeedsChange {
		if err := agyStatus.Apply(); err != nil {
			return fmt.Errorf("install: %w", err)
		}
	}
	if codexStatus != nil && codexStatus.NeedsChange {
		if err := codexStatus.Apply(); err != nil {
			return fmt.Errorf("install: %w", err)
		}
	}
	if skillsPlan != nil && skillsPlan.NeedsChange {
		if err := skillsPlan.Apply(); err != nil {
			return fmt.Errorf("install: %w", err)
		}
	}
	fmt.Fprintln(e.Out, "spindle install: done")
	return nil
}

// allowLine is the consent line for the allow rules install adds. It names
// every rule and what it lets agents do, so consent is informed.
func allowLine(rules []string, settingsPath string) string {
	return fmt.Sprintf("allow %s in %s: agents run these spindle commands without a prompt; "+
		"spindle run, spindle install and spindle doctor --fix still prompt", strings.Join(rules, ", "), settingsPath)
}

// claudeLine is the harness CLI command line for args.
func claudeLine(args []string) string {
	return claudecode.CLI + " " + strings.Join(args, " ")
}

func hasRun(notes []string) bool {
	for _, n := range notes {
		if strings.HasPrefix(n, "run: ") {
			return true
		}
	}
	return false
}

// consent reports whether the user agreed to apply the changes.
func consent(e Env, o Options) bool {
	if o.Yes {
		return true
	}
	if !e.TTY {
		return false
	}
	fmt.Fprint(e.Out, "apply these changes? [y/N] ")
	line, _ := bufio.NewReader(e.In).ReadString('\n')
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes":
		return true
	}
	return false
}

// backup copies path to path+".spindle-backup" unless that copy exists or
// path does not exist yet.
func backup(path string) error {
	dst := path + ".spindle-backup"
	if _, err := os.Lstat(dst); err == nil {
		return nil
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("install: back up %s: %w", path, err)
	}
	if err := os.WriteFile(dst, data, 0o600); err != nil {
		return fmt.Errorf("install: back up %s: %w", path, err)
	}
	return nil
}

// appendWrapped appends a [[statusline.wrapped]] block to the user config
// file. It never rewrites the file; readers take the last matching entry.
func appendWrapped(settings, old string) error {
	path, err := config.UserFile()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("install: %w", err)
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("install: %w", err)
	}
	block := "\n[[statusline.wrapped]]\nsettings = " + tomlString(settings) + "\ncommand = " + tomlString(old) + "\n"
	if _, err := f.WriteString(block); err != nil {
		f.Close()
		return fmt.Errorf("install: write %s: %w", path, err)
	}
	return f.Close()
}

// InstallCommand takes claude, which builds Env.Claude and returns nil when
// the harness CLI is not available; cmd/spindle supplies it.
func InstallCommand(claude func(ctx context.Context, stdout, stderr io.Writer) func(args ...string) error) cli.Command {
	return cli.Command{
		Name:    "install",
		Summary: "wire spindle into the harness settings (shows every change first)",
		Run: func(ctx context.Context, args []string, stdout, stderr io.Writer) int {
			fs := flag.NewFlagSet("install", flag.ContinueOnError)
			fs.SetOutput(stderr)
			var o Options
			fs.BoolVar(&o.DryRun, "dry-run", false, "print the changes, change nothing")
			fs.BoolVar(&o.Yes, "yes", false, "apply without asking")
			fs.StringVar(&o.PluginDir, "plugin-dir", "", "plugin source directory (default "+defaultPluginSource+")")
			if err := fs.Parse(args); err != nil {
				return 2
			}
			home, err := os.UserHomeDir()
			if err != nil {
				fmt.Fprintln(stderr, "spindle install:", err)
				return 1
			}
			exe, err := os.Executable()
			if err == nil {
				exe, err = filepath.EvalSymlinks(exe)
			}
			if err != nil {
				fmt.Fprintln(stderr, "spindle install:", err)
				return 1
			}
			embedded, err := config.StatuslineEmbedded()
			if err != nil {
				fmt.Fprintln(stderr, "spindle install:", err)
				return 1
			}
			var repoRoot string
			if repo, err := gitx.Open("."); err == nil {
				repoRoot = repo.Root
			}
			env := Env{Getenv: os.Getenv, Home: home, Exe: exe, RepoRoot: repoRoot, StatuslineEmbedded: embedded, In: os.Stdin, Out: stdout, Agy: agyplugins.DefaultRunner(nil), LookPath: exec.LookPath}
			if fi, err := os.Stdin.Stat(); err == nil {
				env.TTY = fi.Mode()&os.ModeCharDevice != 0
			}
			if claude != nil {
				env.Claude = claude(ctx, stdout, stderr)
			}
			if err := Run(env, o); err != nil {
				fmt.Fprintln(stderr, err)
				return 1
			}
			return 0
		},
	}
}
