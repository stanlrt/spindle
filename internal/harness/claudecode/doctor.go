package claudecode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/stanlrt/spindle/internal/doctor"
	"github.com/stanlrt/spindle/internal/gitx"
	"github.com/stanlrt/spindle/internal/statusline"
)

// DoctorChecks is the Claude Code adapter's doctor check for the repo at
// repoRoot: legacy plugins still enabled, the spindle plugin, the installed
// plugin's hooks (pluginHookFindings), the statusline command and the
// statusline refresh interval. exe is resolved through filepath.EvalSymlinks,
// as install does, before the statusline is compared. hasWrapped reports
// whether the user file stores a wrapped statusline for a settings path; nil
// skips that check. embedded reports whether the user's own statusline command
// embeds the spindle segment; nil means false. An error from embedded is a
// warning and counts as not embedded. cmd/spindle supplies both, so this
// package does not read spindle's config layout.
func DoctorChecks(getenv func(string) string, home, exe string, hasWrapped func(settings string) bool, embedded func() (bool, error)) doctor.Check {
	return func(repoRoot string) []doctor.Finding {
		var out []doctor.Finding
		files := SettingsFiles(getenv, home, repoRoot)
		userOK := filepath.IsAbs(files[0])
		if !userOK {
			out = append(out, doctor.Finding{Warn: true, Text: "cannot locate user settings (HOME unset); user settings not checked"})
		}
		loaded := make([]*Settings, len(files))
		for i, path := range files {
			if i == 0 && !userOK {
				continue
			}
			s, err := Load(path)
			if err != nil {
				out = append(out, doctor.Finding{Warn: true, Text: err.Error()})
				continue
			}
			loaded[i] = s
		}
		pluginOn := false
		for _, s := range loaded {
			if s == nil {
				continue
			}
			if s.EnabledPlugins()[PluginKey] {
				pluginOn = true
			}
		}
		for _, lf := range effectiveLegacyEnabledFrom(loaded) {
			out = append(out, doctor.Finding{Warn: true, Text: lf.Key + " is enabled in " + lf.Path +
				"; spindle replaces it. Disable it: spindle doctor --fix legacy-plugins (or " + DisableHint(lf.Key) + ")"})
		}
		repoHooksPath := ""
		for i := 1; i < len(loaded); i++ {
			if loaded[i] != nil && loaded[i].HasRepoSpindleHooks() {
				repoHooksPath = loaded[i].Path
				break
			}
		}
		repoHooksConfigured := repoHooksPath != ""
		if pluginOn {
			out = append(out, doctor.Finding{Text: "plugin " + PluginKey + " enabled"})
			if userOK {
				for _, f := range pluginHookFindings(filepath.Dir(files[0])) {
					if repoHooksConfigured && f.Warn {
						f.Warn = false
						f.Info = true
					}
					out = append(out, f)
				}
			}
		} else if repoHooksConfigured {
			out = append(out, doctor.Finding{Info: true, Text: "repo-level spindle hooks configured in " + repoHooksPath + "; global plugin " + PluginKey + " is optional"})
		} else {
			out = append(out, doctor.Finding{Warn: true, Text: "plugin " + PluginKey + " is not enabled; run spindle install"})
		}

		out = append(out, hookDisableFindings(loaded)...)
		out = append(out, autoBackgroundFindings(getenv, loaded)...)
		if repoRoot != "" && userOK {
			out = append(out, trustFindings(getenv, home, repoRoot)...)
		}

		// The user settings file is files[0]; a load error was reported above.
		user := loaded[0]
		if user == nil {
			return out
		}
		return append(out, statuslineFindings(user, exe, hasWrapped, embedded)...)
	}
}

func statuslineFindings(user *Settings, exe string, hasWrapped func(string) bool, embedded func() (bool, error)) []doctor.Finding {
	var out []doctor.Finding
	self := exe
	if resolved, err := filepath.EvalSymlinks(self); err == nil && self != "" {
		self = resolved
	}
	if self == "" {
		return []doctor.Finding{{Warn: true, Text: "cannot resolve the spindle executable; statusline not checked"}}
	}
	bin, rest, ok := user.SpindleStatusline(self)
	if !ok {
		found, isEmbedded := embeddedFindings(user, embedded)
		out = append(out, found...)
		if !isEmbedded {
			return append(out, doctor.Finding{Warn: true, Text: "the statusline does not show spindle; run spindle install"})
		}
		out = append(out, doctor.Finding{Text: "statusline shows spindle (embedded in your own statusline command)"})
	} else {
		if w := statuslineBinaryWarning(bin, self); w != "" {
			return append(out, doctor.Finding{Warn: true, Text: w})
		}
		if settings, ok := wrappedSettings(rest); ok && hasWrapped != nil && !hasWrapped(settings) {
			return append(out, doctor.Finding{Warn: true, Text: "the statusline wraps a stored command for " + settings +
				", but the spindle user config has no [[statusline.wrapped]] entry for it; your own statusline is not shown"})
		}
		out = append(out, doctor.Finding{Text: "statusline shows spindle"})
	}
	if n, ok := user.StatusLineRefresh(); ok && n == DefaultRefreshSeconds {
		out = append(out, doctor.Finding{Text: fmt.Sprintf(
			"statusline re-runs every %d s (set by spindle install; undo: spindle doctor --fix statusline-refresh)", n)})
	}
	return out
}

func hookDisableFindings(loaded []*Settings) []doctor.Finding {
	var out []doctor.Finding
	for _, s := range loaded {
		if s == nil {
			continue
		}
		if b, ok := s.Bool("disableAllHooks"); ok && b {
			out = append(out, doctor.Finding{Warn: true, Text: "disableAllHooks is true in " + s.Path + "; spindle hooks will not run"})
		}
		if b, ok := s.Bool("allowManagedHooksOnly"); ok && b {
			out = append(out, doctor.Finding{Warn: true, Text: "allowManagedHooksOnly is true in " + s.Path + "; spindle plugin hooks will not run"})
		}
	}
	return out
}

func autoBackgroundFindings(getenv func(string) string, loaded []*Settings) []doctor.Finding {
	var out []doctor.Finding
	var disableVal, disableSrc string
	var timeoutVal, timeoutSrc, timeoutNonStr string
	hasTimeout := false
	for _, s := range loaded {
		if s == nil {
			continue
		}
		if v, ok := s.Env(DisableBackgroundEnv); ok {
			disableVal, disableSrc = v, s.Path
		}
		if v, ok := s.Env(AutoBackgroundEnv); ok {
			timeoutVal, timeoutSrc, timeoutNonStr, hasTimeout = v, s.Path, "", true
		} else if raw, has := s.EnvRaw(AutoBackgroundEnv); has {
			timeoutVal, timeoutSrc, timeoutNonStr, hasTimeout = "", s.Path, string(raw), true
		}
	}
	if getenv != nil {
		if v := getenv(DisableBackgroundEnv); v != "" {
			disableVal, disableSrc = v, "environment"
		}
		if v := getenv(AutoBackgroundEnv); v != "" {
			timeoutVal, timeoutSrc, timeoutNonStr, hasTimeout = v, "environment", "", true
		}
	}
	switch strings.ToLower(strings.TrimSpace(disableVal)) {
	case "1", "true":
		out = append(out, doctor.Finding{Warn: true, Text: fmt.Sprintf(
			"%s=%s (in %s); background commands and the five-second rule are switched off", DisableBackgroundEnv, disableVal, disableSrc)})
	}
	if !hasTimeout {
		return append(out, doctor.Finding{Warn: true, Text: AutoBackgroundEnv + " is not set; run spindle install"})
	}
	if timeoutNonStr != "" {
		return append(out, doctor.Finding{Warn: true, Text: fmt.Sprintf(
			"%s in %s must be a JSON string (got %s); set it to a string such as %q",
			AutoBackgroundEnv, timeoutSrc, timeoutNonStr, AutoBackgroundTimeoutMS)})
	}
	ms, err := strconv.Atoi(strings.TrimSpace(timeoutVal))
	if err != nil || ms <= 0 {
		return append(out, doctor.Finding{Warn: true, Text: fmt.Sprintf(
			"%s=%q (in %s) disables the five-second rule; set a positive value in milliseconds", AutoBackgroundEnv, timeoutVal, timeoutSrc)})
	}
	return append(out, doctor.Finding{Text: fmt.Sprintf("%s=%s", AutoBackgroundEnv, strings.TrimSpace(timeoutVal))})
}

func trustFindings(getenv func(string) string, home, repoRoot string) []doctor.Finding {
	path := TrustConfigPath(getenv, home)
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return []doctor.Finding{{Warn: true, Text: "cannot read Claude Code trust config " + path + ": " + err.Error()}}
	}
	var cfg struct {
		Projects map[string]struct {
			Trusted bool `json:"hasTrustDialogAccepted"`
		} `json:"projects"`
	}
	if err == nil {
		if uerr := json.Unmarshal(data, &cfg); uerr != nil {
			return []doctor.Finding{{Warn: true, Text: "cannot parse Claude Code trust config " + path + ": " + uerr.Error()}}
		}
	}
	mainRoot := mainCheckoutDir(repoRoot)
	resolvedHome := resolvePath(home)
	for _, from := range []string{resolvePath(mainRoot), resolvePath(repoRoot)} {
		for at := from; ; at = filepath.Dir(at) {
			if at != resolvedHome && cfg.Projects[at].Trusted {
				return []doctor.Finding{{Text: "Claude Code trusts " + mainRoot}}
			}
			if at == filepath.Dir(at) {
				break
			}
		}
	}
	fix := fmt.Sprintf("run claude once in %s and accept the trust prompt", mainRoot)
	if getenv != nil {
		if dir := getenv("CLAUDE_CONFIG_DIR"); dir != "" {
			fix += ", with CLAUDE_CONFIG_DIR=" + dir
		}
	}
	return []doctor.Finding{{Warn: true, Text: "Claude Code does not trust " + mainRoot + "; " + fix}}
}

// mainCheckoutDir returns the main checkout of repoRoot's git repository (so
// linked worktrees inherit main-checkout trust), or repoRoot outside a git repo.
func mainCheckoutDir(repoRoot string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := (&gitx.Repo{Root: repoRoot}).Git(ctx, "worktree", "list", "--porcelain")
	first, _, _ := strings.Cut(out, "\n")
	if root, ok := strings.CutPrefix(first, "worktree "); err == nil && ok {
		return filepath.FromSlash(root)
	}
	return repoRoot
}

func resolvePath(dir string) string {
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		return real
	}
	return filepath.Clean(dir)
}

// embeddedFindings reports whether the user's own command statusline embeds the
// spindle segment, with the findings that go with that answer. It reads the
// config only for a command statusline, so a config error is reported only when
// it can change the result. nil embedded means false.
func embeddedFindings(user *Settings, embedded func() (bool, error)) ([]doctor.Finding, bool) {
	if _, cmdOK := user.CommandStatusline(); !cmdOK || embedded == nil {
		return nil, false
	}
	e, err := embedded()
	if err != nil {
		return []doctor.Finding{{Warn: true, Text: "cannot read the spindle user config: " + err.Error()}}, false
	}
	return nil, e
}

// statuslineBinaryWarning is the warning for a statusline binary that is
// missing or is not self, or "". A bare name (the plugin shim on PATH) is
// not checked.
func statuslineBinaryWarning(bin, self string) string {
	if !filepath.IsAbs(bin) {
		return ""
	}
	resolved, err := filepath.EvalSymlinks(bin)
	if err != nil {
		return "the statusline runs " + bin + ", which is missing; run spindle install"
	}
	if resolved != self {
		return "the statusline runs " + bin + ", not this binary " + self + "; run spindle install"
	}
	return ""
}

// wrappedSettings returns the --settings value of a wrapped statusline
// command's arguments, as install writes them (the value may be single-quoted).
func wrappedSettings(rest string) (string, bool) {
	if !strings.Contains(rest, " --wrapped") {
		return "", false
	}
	_, v, ok := strings.Cut(rest, " --settings ")
	if !ok {
		return "", false
	}
	w, _, ok := statusline.SplitWord(v)
	return w, ok
}

// RefreshFix is the fix "statusline-refresh": it removes statusLine.refreshInterval
// from the user settings only when it equals DefaultRefreshSeconds. It refuses
// a settings path that is not absolute (HOME unset), so it never edits a
// project file by mistake.
func RefreshFix(getenv func(string) string, home string) doctor.Fix {
	return doctor.Fix{
		Name:    "statusline-refresh",
		Summary: "remove the statusLine.refreshInterval that spindle install set",
		Run: func(w io.Writer) error {
			path := SettingsPath(getenv, home)
			if !filepath.IsAbs(path) {
				return fmt.Errorf("claudecode: user settings path %q is not absolute (HOME unset?)", path)
			}
			s, err := Load(path)
			if err != nil {
				return err
			}
			if !s.UnsetStatusLineRefresh(DefaultRefreshSeconds) {
				fmt.Fprintln(w, "nothing to undo")
				return nil
			}
			if err := s.Save(); err != nil {
				return err
			}
			fmt.Fprintf(w, "removed statusLine.refreshInterval from %s; a later spindle install sets it again\n", path)
			return nil
		},
	}
}

// LegacyPluginsFix is the fix "legacy-plugins": it disables all enabled legacy
// plugins (superpowers@* and superpowers-custom@*) in user settings and, when
// run inside a git repository, in <repoRoot>/.claude/settings.local.json.
func LegacyPluginsFix(getenv func(string) string, home string) doctor.Fix {
	return doctor.Fix{
		Name:    "legacy-plugins",
		Summary: "disable conflicting legacy superpowers plugins in Claude Code settings",
		Run: func(w io.Writer) error {
			userPath := SettingsPath(getenv, home)
			if !filepath.IsAbs(userPath) {
				return fmt.Errorf("claudecode: user settings path %q is not absolute (HOME unset?)", userPath)
			}
			var repoRoot string
			if repo, err := gitx.Open("."); err == nil {
				repoRoot = repo.Root
			}
			userDisabled, err := DisableLegacyPlugins(userPath)
			if err != nil {
				return err
			}
			var repoDisabled []string
			if repoRoot != "" {
				repoDisabled, err = DisableLegacyPluginsForRepo(repoRoot, userPath)
				if err != nil {
					return err
				}
			}
			if len(userDisabled) == 0 && len(repoDisabled) == 0 {
				fmt.Fprintln(w, "no legacy plugins enabled")
				return nil
			}
			if len(userDisabled) > 0 {
				fmt.Fprintf(w, "disabled %s in %s\n", strings.Join(userDisabled, ", "), userPath)
			}
			if len(repoDisabled) > 0 {
				fmt.Fprintf(w, "disabled %s in %s\n", strings.Join(repoDisabled, ", "), filepath.Join(repoRoot, ".claude", "settings.local.json"))
			}
			return nil
		},
	}
}

// UpdateHint is the command that refreshes the installed spindle plugin from
// its marketplace. Claude Code applies it after a restart.
const UpdateHint = CLI + " plugin marketplace update spindle && " + CLI + " plugin update " + PluginKey

// requiredPluginHooks lists the Claude Code hook events shipped in
// hooks/hooks.json that the installed spindle plugin must define.
var requiredPluginHooks = []string{
	"SessionStart",
	"PreToolUse",
	"PostToolUse",
	"UserPromptSubmit",
	"Stop",
}

// pluginHookFindings checks each installed copy of the spindle plugin under
// configDir (plugins/installed_plugins.json) for the required Spindle hooks.
// A copy missing any of them predates the current hook set. No install record
// gives no finding; the enabled check above covers that case.
func pluginHookFindings(configDir string) []doctor.Finding {
	b, err := os.ReadFile(filepath.Join(configDir, "plugins", "installed_plugins.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return []doctor.Finding{{Warn: true, Text: "cannot read the installed plugins: " + err.Error()}}
	}
	var installed struct {
		Plugins map[string][]struct {
			InstallPath string `json:"installPath"`
			Version     string `json:"version"`
		} `json:"plugins"`
	}
	if err := json.Unmarshal(b, &installed); err != nil {
		return []doctor.Finding{{Warn: true, Text: "cannot parse the installed plugins: " + err.Error()}}
	}
	var out []doctor.Finding
	for _, inst := range installed.Plugins[PluginKey] {
		if inst.InstallPath == "" {
			continue
		}
		hooksPath := filepath.Join(inst.InstallPath, "hooks", "hooks.json")
		hb, err := os.ReadFile(hooksPath)
		if err != nil {
			out = append(out, doctor.Finding{Warn: true, Text: "cannot read the installed plugin hooks " + hooksPath + ": " + err.Error() + "; update the plugin: " + UpdateHint})
			continue
		}
		var hooks struct {
			Hooks map[string]json.RawMessage `json:"hooks"`
		}
		if err := json.Unmarshal(hb, &hooks); err != nil {
			out = append(out, doctor.Finding{Warn: true, Text: "cannot parse the installed plugin hooks " + hooksPath + ": " + err.Error() + "; update the plugin: " + UpdateHint})
			continue
		}
		var missing []string
		for _, event := range requiredPluginHooks {
			if _, ok := hooks.Hooks[event]; !ok {
				missing = append(missing, event)
			}
		}
		if len(missing) > 0 {
			out = append(out, doctor.Finding{Warn: true, Text: "the installed plugin " + PluginKey + " " + inst.Version + " (" + inst.InstallPath +
				") is missing hooks (" + strings.Join(missing, ", ") + "); update it, then restart Claude Code: " + UpdateHint})
			continue
		}
		out = append(out, doctor.Finding{Text: "plugin hooks configured (" + inst.InstallPath + ")"})
	}
	return out
}
