package claudecode

import (
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"github.com/stanlrt/spindle/internal/doctor"
	"github.com/stanlrt/spindle/internal/statusline"
)

// DoctorChecks is the Claude Code adapter's doctor check for the repo at
// repoRoot: legacy plugins still enabled, the spindle plugin, the statusline
// command and the statusline refresh interval. exe is resolved through
// filepath.EvalSymlinks, as install does, before the statusline is compared.
// hasWrapped reports whether the user file stores a wrapped statusline for a
// settings path; nil skips that check. embedded reports whether the user's own
// statusline command embeds the spindle segment; nil means false. An error from
// embedded is a warning and counts as not embedded. cmd/spindle supplies both,
// so this package does not read spindle's config layout.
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
		self := exe
		if resolved, err := filepath.EvalSymlinks(self); err == nil && self != "" {
			self = resolved
		}
		if self == "" {
			out = append(out, doctor.Finding{Warn: true, Text: "cannot resolve the spindle executable; statusline not checked"})
			return out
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
