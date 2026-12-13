package claudecode

import (
	"fmt"
	"io"
	"path/filepath"

	"github.com/stanlrt/spindle/internal/doctor"
)

// DoctorChecks is the Claude Code adapter's doctor check for the repo at
// repoRoot: legacy plugins still enabled, the spindle plugin, the statusline
// command and the statusline refresh interval. exe is resolved through
// filepath.EvalSymlinks, as install does, before the statusline is compared.
func DoctorChecks(getenv func(string) string, home, exe string) doctor.Check {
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
			enabled := s.EnabledPlugins()
			for _, key := range LegacyKeys(enabled) {
				out = append(out, doctor.Finding{Warn: true, Text: key + " is enabled in " + s.Path +
					"; spindle replaces it. Disable it: " + DisableHint(key)})
			}
			if enabled[PluginKey] {
				pluginOn = true
			}
		}
		if pluginOn {
			out = append(out, doctor.Finding{Text: "plugin " + PluginKey + " enabled"})
		} else {
			out = append(out, doctor.Finding{Warn: true, Text: "plugin " + PluginKey + " is not enabled; run spindle install"})
		}

		// The user settings file is files[0]; a load error was reported above.
		user := loaded[0]
		if user == nil {
			return out
		}
		if resolved, err := filepath.EvalSymlinks(exe); err == nil && exe != "" {
			exe = resolved
		}
		if exe == "" {
			out = append(out, doctor.Finding{Warn: true, Text: "cannot resolve the spindle executable; statusline not checked"})
			return out
		}
		if !user.ShowsSpindle(exe) {
			return append(out, doctor.Finding{Warn: true, Text: "the statusline does not show spindle; run spindle install"})
		}
		out = append(out, doctor.Finding{Text: "statusline shows spindle"})
		if n, ok := user.StatusLineRefresh(); ok && n == DefaultRefreshSeconds {
			out = append(out, doctor.Finding{Text: fmt.Sprintf(
				"statusline re-runs every %d s (set by spindle install; undo: spindle doctor --fix statusline-refresh)", n)})
		}
		return out
	}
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
			fmt.Fprintf(w, "removed statusLine.refreshInterval from %s\n", path)
			return nil
		},
	}
}
