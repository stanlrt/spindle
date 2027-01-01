package claudecode

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/doctor"
	"github.com/stanlrt/spindle/internal/testutil"
)

func writeFile(t *testing.T, path, body string) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func texts(fs []doctor.Finding) string {
	var b strings.Builder
	for _, f := range fs {
		if f.Warn {
			b.WriteString("warn: ")
		} else if f.Info {
			b.WriteString("info: ")
		} else {
			b.WriteString("ok: ")
		}
		b.WriteString(f.Text + "\n")
	}
	return b.String()
}

func TestDoctorLegacyHonoursConfigDir(t *testing.T) {
	home, alt := t.TempDir(), t.TempDir()
	writeFile(t, filepath.Join(home, ".claude", "settings.json"), `{"enabledPlugins":{"superpowers@x":true}}`)
	writeFile(t, filepath.Join(alt, "settings.json"), `{"enabledPlugins":{"superpowers-custom@superpowers-custom":true,"superpowers-custom@synced":false}}`)
	getenv := func(k string) string {
		if k == "CLAUDE_CONFIG_DIR" {
			return alt
		}
		return ""
	}
	s := texts(DoctorChecks(getenv, home, "/opt/spindle", nil, nil)(""))
	want := "warn: superpowers-custom@superpowers-custom is enabled in " + filepath.Join(alt, "settings.json") +
		"; spindle replaces it. Disable it: spindle doctor --fix legacy-plugins (or " + DisableHint("superpowers-custom@superpowers-custom") + ")"
	if !strings.Contains(s, want) {
		t.Fatalf("missing %q in\n%s", want, s)
	}
	if strings.Contains(s, "superpowers@x") || strings.Contains(s, "@synced") {
		t.Fatalf("read the default root or a disabled key:\n%s", s)
	}
}

func TestDoctorHealthyAndRefreshFix(t *testing.T) {
	home := t.TempDir()
	exe := fakeExe(t)
	path := filepath.Join(home, ".claude", "settings.json")
	writeFile(t, path, `{"enabledPlugins":{"spindle@spindle":true},"statusLine":{"type":"command","command":"'`+exe+`' statusline","refreshInterval":15},"env":{"CLAUDE_CODE_AUTO_BACKGROUND_TIMEOUT_MS":"5000"}}`)
	getenv := func(string) string { return "" }
	s := texts(DoctorChecks(getenv, home, exe, nil, nil)(""))
	if strings.Contains(s, "warn:") || !strings.Contains(s, "spindle doctor --fix statusline-refresh") {
		t.Fatalf("unexpected findings:\n%s", s)
	}
	var out bytes.Buffer
	fix := RefreshFix(getenv, home)
	if fix.Name != "statusline-refresh" {
		t.Fatalf("name %q", fix.Name)
	}
	if err := fix.Run(&out); err != nil {
		t.Fatal(err)
	}
	st, _ := Load(path)
	if _, ok := st.StatusLineRefresh(); ok {
		t.Fatal("refreshInterval still set")
	}
	writeFile(t, path, `{"statusLine":{"type":"command","command":"x","refreshInterval":5}}`)
	out.Reset()
	if err := fix.Run(&out); err != nil || !strings.Contains(out.String(), "nothing to undo") {
		t.Fatalf("user value touched: %v %q", err, out.String())
	}
}

func TestDoctorSymlinkedExecutable(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "cellar", "spindle")
	writeFile(t, target, "")
	link := filepath.Join(dir, "bin", "spindle")
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	resolved, err := filepath.EvalSymlinks(target)
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	writeFile(t, filepath.Join(home, ".claude", "settings.json"),
		`{"enabledPlugins":{"spindle@spindle":true},"statusLine":{"type":"command","command":"'`+resolved+`' statusline"},"env":{"CLAUDE_CODE_AUTO_BACKGROUND_TIMEOUT_MS":"5000"}}`)
	getenv := func(string) string { return "" }
	s := texts(DoctorChecks(getenv, home, link, nil, nil)(""))
	if !strings.Contains(s, "ok: statusline shows spindle") || strings.Contains(s, "warn:") {
		t.Fatalf("symlinked exe not resolved:\n%s", s)
	}
}

func TestDoctorUnresolvedExecutableSkipsStatusline(t *testing.T) {
	home := t.TempDir()
	writeFile(t, filepath.Join(home, ".claude", "settings.json"),
		`{"enabledPlugins":{"spindle@spindle":true},"statusLine":{"type":"command","command":"npx ccusage statusline","refreshInterval":15}}`)
	getenv := func(string) string { return "" }
	s := texts(DoctorChecks(getenv, home, "", nil, nil)(""))
	if strings.Contains(s, "statusline shows spindle") || strings.Contains(s, "re-runs every") {
		t.Fatalf("statusline checked with no executable:\n%s", s)
	}
	if !strings.Contains(s, "warn: cannot resolve the spindle executable; statusline not checked") {
		t.Fatalf("missing warn:\n%s", s)
	}
}

func TestDoctorRefreshOnlyWhenStatuslineShowsSpindle(t *testing.T) {
	home := t.TempDir()
	writeFile(t, filepath.Join(home, ".claude", "settings.json"),
		`{"enabledPlugins":{"spindle@spindle":true},"statusLine":{"type":"command","command":"my-tool statusline","refreshInterval":15}}`)
	getenv := func(string) string { return "" }
	s := texts(DoctorChecks(getenv, home, "/opt/spindle", nil, nil)(""))
	if strings.Contains(s, "re-runs every") || !strings.Contains(s, "warn: the statusline does not show spindle") {
		t.Fatalf("refresh finding for a foreign statusline:\n%s", s)
	}
}

func TestRefreshFixRefusesRelativePath(t *testing.T) {
	var out bytes.Buffer
	err := RefreshFix(func(string) string { return "" }, "").Run(&out)
	if err == nil || !strings.Contains(err.Error(), ".claude/settings.json") {
		t.Fatalf("relative settings path accepted: %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(".claude", "settings.json")); statErr == nil {
		t.Fatal("touched a relative settings file")
	}
}

// fakeExe creates an executable file named spindle and returns its resolved path.
func fakeExe(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "spindle")
	writeFile(t, p, "#!/bin/sh\n")
	r, err := filepath.EvalSymlinks(p)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func userSettings(t *testing.T, command string) (home string, getenv func(string) string) {
	t.Helper()
	home = t.TempDir()
	b, _ := json.Marshal(map[string]any{
		"enabledPlugins": map[string]bool{PluginKey: true},
		"statusLine":     map[string]any{"type": "command", "command": command},
		"env":            map[string]string{AutoBackgroundEnv: AutoBackgroundTimeoutMS},
	})
	writeFile(t, filepath.Join(home, ".claude", "settings.json"), string(b))
	return home, func(string) string { return "" }
}

func TestDoctorStatuslineBinaryMissing(t *testing.T) {
	exe := fakeExe(t)
	gone := filepath.Join(t.TempDir(), "old", "spindle")
	home, getenv := userSettings(t, "'"+gone+"' statusline")
	s := texts(DoctorChecks(getenv, home, exe, nil, nil)(""))
	want := "warn: the statusline runs " + gone + ", which is missing; run spindle install"
	if !strings.Contains(s, want) || strings.Contains(s, "statusline shows spindle") {
		t.Fatalf("missing %q in\n%s", want, s)
	}
}

func TestDoctorStatuslineOtherBinary(t *testing.T) {
	exe, other := fakeExe(t), fakeExe(t)
	home, getenv := userSettings(t, "'"+other+"' statusline")
	s := texts(DoctorChecks(getenv, home, exe, nil, nil)(""))
	want := "warn: the statusline runs " + other + ", not this binary " + exe + "; run spindle install"
	if !strings.Contains(s, want) {
		t.Fatalf("missing %q in\n%s", want, s)
	}
}

func TestDoctorStatuslineShimNotChecked(t *testing.T) {
	home, getenv := userSettings(t, "spindle statusline")
	s := texts(DoctorChecks(getenv, home, fakeExe(t), nil, nil)(""))
	if !strings.Contains(s, "ok: statusline shows spindle") {
		t.Fatalf("shim name flagged:\n%s", s)
	}
}

func TestDoctorWrappedEntryMissing(t *testing.T) {
	exe := fakeExe(t)
	settings := "/cfg/a b/settings.json"
	home, getenv := userSettings(t, "'"+exe+"' statusline --wrapped --settings '"+settings+"'")
	var asked []string
	has := func(want bool) func(string) bool {
		return func(p string) bool { asked = append(asked, p); return want }
	}
	s := texts(DoctorChecks(getenv, home, exe, has(false), nil)(""))
	if !strings.Contains(s, "warn: the statusline wraps a stored command for "+settings) || strings.Contains(s, "statusline shows spindle") {
		t.Fatalf("missing wrapped entry not reported:\n%s", s)
	}
	if len(asked) != 1 || asked[0] != settings {
		t.Fatalf("looked up %q, want %q", asked, settings)
	}
	s = texts(DoctorChecks(getenv, home, exe, has(true), nil)(""))
	if !strings.Contains(s, "ok: statusline shows spindle") || strings.Contains(s, "warn:") {
		t.Fatalf("present wrapped entry reported:\n%s", s)
	}
}

func TestWrappedSettings(t *testing.T) {
	for _, tc := range []struct {
		rest, want string
		ok         bool
	}{
		{" statusline --wrapped --settings '/a b/s.json'", "/a b/s.json", true},
		{" statusline --wrapped --settings /s.json", "/s.json", true},
		{" statusline --settings /s.json", "", false},
		{" statusline --wrapped", "", false},
		{" statusline --wrapped --settings '/s.json", "", false},
	} {
		got, ok := wrappedSettings(tc.rest)
		if got != tc.want || ok != tc.ok {
			t.Errorf("wrappedSettings(%q) = %q, %v; want %q, %v", tc.rest, got, ok, tc.want, tc.ok)
		}
	}
}

func TestDoctorEmbeddedStatusline(t *testing.T) {
	exe := fakeExe(t)
	embedded := func(v bool) func() (bool, error) { return func() (bool, error) { return v, nil } }
	const own = "my-statusline --show-spindle"
	const embeddedText = "statusline shows spindle (embedded in your own statusline command)"
	withStatusline := func(sl string) (string, func(string) string) {
		home := t.TempDir()
		body := `{"enabledPlugins":{"` + PluginKey + `":true}}`
		if sl != "" {
			body = `{"enabledPlugins":{"` + PluginKey + `":true},"statusLine":` + sl + `}`
		}
		writeFile(t, filepath.Join(home, ".claude", "settings.json"), body)
		return home, func(string) string { return "" }
	}
	for _, tc := range []struct {
		name, sl string
		embedded func() (bool, error)
		want     string
		wantOK   bool
	}{
		{"embedded own command", `{"type":"command","command":"` + own + `"}`, embedded(true), embeddedText, true},
		{"embedded nil", `{"type":"command","command":"` + own + `"}`, nil, "warn: the statusline does not show spindle", false},
		{"embedded false", `{"type":"command","command":"` + own + `"}`, embedded(false), "warn: the statusline does not show spindle", false},
		{"embedded no statusline", ``, embedded(true), "warn: the statusline does not show spindle", false},
		{"embedded non-command type", `{"type":"script","command":"` + own + `"}`, embedded(true), "warn: the statusline does not show spindle", false},
		{"embedded empty command", `{"type":"command","command":""}`, embedded(true), "warn: the statusline does not show spindle", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home, getenv := withStatusline(tc.sl)
			s := texts(DoctorChecks(getenv, home, exe, nil, tc.embedded)(""))
			want := tc.want
			if tc.wantOK {
				want = "ok: " + tc.want
			}
			if !strings.Contains(s, want) {
				t.Fatalf("want %q in\n%s", want, s)
			}
			if !tc.wantOK && strings.Contains(s, embeddedText) {
				t.Fatalf("embedded text without embedded statusline:\n%s", s)
			}
		})
	}

	t.Run("config error warns and takes not-embedded path", func(t *testing.T) {
		home, getenv := withStatusline(`{"type":"command","command":"` + own + `"}`)
		failing := func() (bool, error) { return false, errors.New(`statusline.embedded: want bool, got "yes"`) }
		s := texts(DoctorChecks(getenv, home, exe, nil, failing)(""))
		if !strings.Contains(s, `warn: cannot read the spindle user config: statusline.embedded: want bool, got "yes"`) ||
			!strings.Contains(s, "warn: the statusline does not show spindle") ||
			strings.Contains(s, embeddedText) {
			t.Fatalf("config error hidden or embedded path taken:\n%s", s)
		}
	})

	t.Run("refresh interval shown when embedded", func(t *testing.T) {
		home, getenv := withStatusline(`{"type":"command","command":"` + own + `","refreshInterval":` + strconv.Itoa(DefaultRefreshSeconds) + `}`)
		s := texts(DoctorChecks(getenv, home, exe, nil, embedded(true))(""))
		if !strings.Contains(s, embeddedText) || !strings.Contains(s, "re-runs every") {
			t.Fatalf("embedded path skipped refresh check:\n%s", s)
		}
	})

	t.Run("spindle own command takes normal path", func(t *testing.T) {
		home, getenv := userSettings(t, "'"+exe+"' statusline")
		s := texts(DoctorChecks(getenv, home, exe, nil, embedded(true))(""))
		if !strings.Contains(s, "ok: statusline shows spindle\n") || strings.Contains(s, "embedded in your own") {
			t.Fatalf("spindle's own command reported as embedded:\n%s", s)
		}
	})
}

// installPlugin writes an install record of the spindle plugin under home's
// default config dir with the given hooks.json body, and enables the plugin.
func installPlugin(t *testing.T, home, hooks string) string {
	t.Helper()
	dir := filepath.Join(home, ".claude")
	inst := filepath.Join(dir, "plugins", "cache", "spindle", "spindle", "0.1.0")
	writeFile(t, filepath.Join(inst, "hooks", "hooks.json"), hooks)
	rec, _ := json.Marshal(map[string]any{"plugins": map[string]any{PluginKey: []map[string]string{{"installPath": inst, "version": "0.1.0"}}}})
	writeFile(t, filepath.Join(dir, "plugins", "installed_plugins.json"), string(rec))
	writeFile(t, filepath.Join(dir, "settings.json"), `{"enabledPlugins":{"`+PluginKey+`":true}}`)
	return inst
}

func TestDoctorPluginMissingRequiredHooksWarns(t *testing.T) {
	home := t.TempDir()
	inst := installPlugin(t, home, `{"hooks":{"Stop":[]}}`)
	s := texts(DoctorChecks(func(string) string { return "" }, home, "/opt/spindle", nil, nil)(""))
	want := "warn: the installed plugin " + PluginKey + " 0.1.0 (" + inst + ") is missing hooks (SessionStart, PreToolUse, PostToolUse, UserPromptSubmit); update it, then restart Claude Code: " + UpdateHint
	if !strings.Contains(s, want) {
		t.Fatalf("missing %q in\n%s", want, s)
	}
}

func TestDoctorPluginWithAllRequiredHooks(t *testing.T) {
	home := t.TempDir()
	inst := installPlugin(t, home, `{"hooks":{"SessionStart":[],"PreToolUse":[],"PostToolUse":[],"UserPromptSubmit":[],"Stop":[]}}`)
	s := texts(DoctorChecks(func(string) string { return "" }, home, "/opt/spindle", nil, nil)(""))
	if !strings.Contains(s, "ok: plugin hooks configured ("+inst+")") || strings.Contains(s, "missing hooks") {
		t.Fatalf("hook check:\n%s", s)
	}
}

func TestDoctorPluginNoInstallRecordSilent(t *testing.T) {
	home := t.TempDir()
	writeFile(t, filepath.Join(home, ".claude", "settings.json"), `{"enabledPlugins":{"`+PluginKey+`":true}}`)
	s := texts(DoctorChecks(func(string) string { return "" }, home, "/opt/spindle", nil, nil)(""))
	if strings.Contains(s, "plugin hooks") || strings.Contains(s, "installed plugins") {
		t.Fatalf("hook finding without an install record:\n%s", s)
	}
}

// Each warn branch of pluginHookFindings: an unreadable or unparsable install
// record, and an installed hooks file that cannot be read or parsed.
func TestDoctorPluginHookWarnBranches(t *testing.T) {
	check := func(home string) string {
		return texts(DoctorChecks(func(string) string { return "" }, home, "/opt/spindle", nil, nil)(""))
	}
	t.Run("install record unreadable", func(t *testing.T) {
		home := t.TempDir()
		writeFile(t, filepath.Join(home, ".claude", "settings.json"), `{"enabledPlugins":{"`+PluginKey+`":true}}`)
		// A directory where the record file belongs: reading it fails.
		if err := os.MkdirAll(filepath.Join(home, ".claude", "plugins", "installed_plugins.json"), 0o755); err != nil {
			t.Fatal(err)
		}
		if s := check(home); !strings.Contains(s, "warn: cannot read the installed plugins:") {
			t.Fatalf("unreadable record:\n%s", s)
		}
	})
	t.Run("install record unparsable", func(t *testing.T) {
		home := t.TempDir()
		writeFile(t, filepath.Join(home, ".claude", "settings.json"), `{"enabledPlugins":{"`+PluginKey+`":true}}`)
		writeFile(t, filepath.Join(home, ".claude", "plugins", "installed_plugins.json"), "{not json")
		if s := check(home); !strings.Contains(s, "warn: cannot parse the installed plugins:") {
			t.Fatalf("unparsable record:\n%s", s)
		}
	})
	t.Run("installed hooks unreadable", func(t *testing.T) {
		home := t.TempDir()
		inst := filepath.Join(home, "cache", "spindle", "0.1.0")
		if err := os.MkdirAll(inst, 0o755); err != nil {
			t.Fatal(err)
		}
		rec, _ := json.Marshal(map[string]any{"plugins": map[string]any{PluginKey: []map[string]string{{"installPath": inst, "version": "0.1.0"}}}})
		writeFile(t, filepath.Join(home, ".claude", "plugins", "installed_plugins.json"), string(rec))
		writeFile(t, filepath.Join(home, ".claude", "settings.json"), `{"enabledPlugins":{"`+PluginKey+`":true}}`)
		if s := check(home); !strings.Contains(s, "warn: cannot read the installed plugin hooks "+filepath.Join(inst, "hooks", "hooks.json")) {
			t.Fatalf("missing hooks file:\n%s", s)
		}
	})
	t.Run("installed hooks unparsable", func(t *testing.T) {
		home := t.TempDir()
		inst := installPlugin(t, home, "{not json")
		if s := check(home); !strings.Contains(s, "warn: cannot parse the installed plugin hooks "+filepath.Join(inst, "hooks", "hooks.json")) {
			t.Fatalf("unparsable hooks:\n%s", s)
		}
	})
}

func TestDoctorDisabledHooksAndAutoBackground(t *testing.T) {
	exe := fakeExe(t)
	home := t.TempDir()
	repo := t.TempDir()
	writeFile(t, filepath.Join(home, ".claude", "settings.json"),
		`{"enabledPlugins":{"spindle@spindle":true},"statusLine":{"type":"command","command":"'`+exe+`' statusline"},"disableAllHooks":true}`)
	writeFile(t, filepath.Join(repo, ".claude", "settings.local.json"),
		`{"allowManagedHooksOnly":true,"env":{"CLAUDE_CODE_AUTO_BACKGROUND_TIMEOUT_MS":"0","CLAUDE_CODE_DISABLE_BACKGROUND_TASKS":"1"}}`)

	s := texts(DoctorChecks(func(string) string { return "" }, home, exe, nil, nil)(repo))
	for _, want := range []string{
		"warn: disableAllHooks is true",
		"warn: allowManagedHooksOnly is true",
		"warn: CLAUDE_CODE_DISABLE_BACKGROUND_TASKS=1",
		`warn: CLAUDE_CODE_AUTO_BACKGROUND_TIMEOUT_MS="0"`,
	} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q in:\n%s", want, s)
		}
	}

	// Missing variable warns to run spindle install.
	home2 := t.TempDir()
	writeFile(t, filepath.Join(home2, ".claude", "settings.json"),
		`{"enabledPlugins":{"spindle@spindle":true},"statusLine":{"type":"command","command":"'`+exe+`' statusline"}}`)
	s2 := texts(DoctorChecks(func(string) string { return "" }, home2, exe, nil, nil)(""))
	if !strings.Contains(s2, "warn: "+AutoBackgroundEnv+" is not set; run spindle install") {
		t.Errorf("missing unset env warning:\n%s", s2)
	}

	// Non-string JSON value under env gets a specific type warning rather than
	// contradicting install with "is not set; run spindle install".
	home3 := t.TempDir()
	writeFile(t, filepath.Join(home3, ".claude", "settings.json"),
		`{"enabledPlugins":{"spindle@spindle":true},"statusLine":{"type":"command","command":"'`+exe+`' statusline"},"env":{"CLAUDE_CODE_AUTO_BACKGROUND_TIMEOUT_MS":5000}}`)
	s3 := texts(DoctorChecks(func(string) string { return "" }, home3, exe, nil, nil)(""))
	if !strings.Contains(s3, "must be a JSON string (got 5000)") || strings.Contains(s3, "is not set; run spindle install") {
		t.Errorf("non-string env warning wrong:\n%s", s3)
	}
}

func TestDoctorFolderTrust(t *testing.T) {
	exe := fakeExe(t)
	home := t.TempDir()
	parent := t.TempDir()
	repo := filepath.Join(parent, "myrepo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(home, ".claude", "settings.json"),
		`{"enabledPlugins":{"spindle@spindle":true},"statusLine":{"type":"command","command":"'`+exe+`' statusline"},"env":{"CLAUDE_CODE_AUTO_BACKGROUND_TIMEOUT_MS":"5000"}}`)
	getenv := func(string) string { return "" }

	// Untrusted repo warns with fix command.
	s := texts(DoctorChecks(getenv, home, exe, nil, nil)(repo))
	if !strings.Contains(s, "warn: Claude Code does not trust "+repo) || !strings.Contains(s, "run claude once in "+repo) {
		t.Fatalf("untrusted repo not flagged:\n%s", s)
	}

	// Trusting a parent folder trusts the repo.
	trustDoc, _ := json.Marshal(map[string]any{
		"projects": map[string]any{
			resolvePath(parent): map[string]bool{"hasTrustDialogAccepted": true},
		},
	})
	writeFile(t, filepath.Join(home, ".claude.json"), string(trustDoc))
	s = texts(DoctorChecks(getenv, home, exe, nil, nil)(repo))
	if !strings.Contains(s, "ok: Claude Code trusts "+repo) || strings.Contains(s, "warn:") {
		t.Fatalf("trusted parent not accepted:\n%s", s)
	}

	// CLAUDE_CONFIG_DIR is respected for trust lookup and fix hint.
	alt := t.TempDir()
	writeFile(t, filepath.Join(alt, "settings.json"),
		`{"enabledPlugins":{"spindle@spindle":true},"statusLine":{"type":"command","command":"'`+exe+`' statusline"},"env":{"CLAUDE_CODE_AUTO_BACKGROUND_TIMEOUT_MS":"5000"}}`)
	altEnv := func(k string) string {
		if k == "CLAUDE_CONFIG_DIR" {
			return alt
		}
		return ""
	}
	s = texts(DoctorChecks(altEnv, home, exe, nil, nil)(repo))
	if !strings.Contains(s, "CLAUDE_CONFIG_DIR="+alt) || !strings.Contains(s, "warn: Claude Code does not trust") {
		t.Fatalf("CLAUDE_CONFIG_DIR not honored:\n%s", s)
	}
}

func TestDoctorFolderTrustLinkedWorktreeAndHomeExclusion(t *testing.T) {
	exe := fakeExe(t)
	home := t.TempDir()
	writeFile(t, filepath.Join(home, ".claude", "settings.json"),
		`{"enabledPlugins":{"spindle@spindle":true},"statusLine":{"type":"command","command":"'`+exe+`' statusline"},"env":{"CLAUDE_CODE_AUTO_BACKGROUND_TIMEOUT_MS":"5000"}}`)
	getenv := func(string) string { return "" }

	// Build a real git repo and a linked worktree outside it.
	mainDir := filepath.Join(t.TempDir(), "main-repo")
	if err := os.MkdirAll(mainDir, 0o755); err != nil {
		t.Fatal(err)
	}
	testutil.RunGit(t, mainDir, "init", "-q", "-b", "main")
	testutil.RunGit(t, mainDir, "config", "user.name", "Test")
	testutil.RunGit(t, mainDir, "config", "user.email", "test@example.com")
	testutil.RunGit(t, mainDir, "config", "commit.gpgsign", "false")
	writeFile(t, filepath.Join(mainDir, "a.txt"), "hi\n")
	testutil.RunGit(t, mainDir, "add", "a.txt")
	testutil.RunGit(t, mainDir, "commit", "-q", "-m", "init")
	wtDir := filepath.Join(t.TempDir(), "linked-wt")
	testutil.RunGit(t, mainDir, "worktree", "add", "--detach", wtDir, "HEAD")
	resolvedMain := resolvePath(mainDir)

	// Untrusted linked worktree must recommend trusting the main checkout, not wtDir.
	s := texts(DoctorChecks(getenv, home, exe, nil, nil)(wtDir))
	if !strings.Contains(s, "warn: Claude Code does not trust "+resolvedMain) ||
		!strings.Contains(s, "run claude once in "+resolvedMain) ||
		strings.Contains(s, wtDir) {
		t.Fatalf("untrusted worktree did not point to main checkout:\n%s", s)
	}

	// Trusting the main checkout covers the linked worktree even when wtDir's
	// own parent is untrusted.
	trustDoc, _ := json.Marshal(map[string]any{
		"projects": map[string]any{
			resolvedMain: map[string]bool{"hasTrustDialogAccepted": true},
		},
	})
	writeFile(t, filepath.Join(home, ".claude.json"), string(trustDoc))
	s = texts(DoctorChecks(getenv, home, exe, nil, nil)(wtDir))
	if !strings.Contains(s, "ok: Claude Code trusts "+resolvedMain) || strings.Contains(s, "warn:") {
		t.Fatalf("linked worktree did not inherit main checkout trust:\n%s", s)
	}

	// $HOME itself is excluded from parent-trust inheritance.
	homeSubRepo := filepath.Join(home, "projects", "subrepo")
	if err := os.MkdirAll(homeSubRepo, 0o755); err != nil {
		t.Fatal(err)
	}
	homeTrustDoc, _ := json.Marshal(map[string]any{
		"projects": map[string]any{
			resolvePath(home): map[string]bool{"hasTrustDialogAccepted": true},
		},
	})
	writeFile(t, filepath.Join(home, ".claude.json"), string(homeTrustDoc))
	s = texts(DoctorChecks(getenv, home, exe, nil, nil)(homeSubRepo))
	if !strings.Contains(s, "warn: Claude Code does not trust "+homeSubRepo) {
		t.Fatalf("$HOME trust should not cover child repos:\n%s", s)
	}
}

func TestDoctorRepoLocalLegacyOverrideSuppressesWarning(t *testing.T) {
	exe := fakeExe(t)
	home := t.TempDir()
	repo := t.TempDir()
	writeFile(t, filepath.Join(home, ".claude", "settings.json"),
		`{"enabledPlugins":{"spindle@spindle":true,"superpowers@official":true,"superpowers-custom@local":true},"statusLine":{"type":"command","command":"'`+exe+`' statusline"},"env":{"CLAUDE_CODE_AUTO_BACKGROUND_TIMEOUT_MS":"5000"}}`)
	writeFile(t, filepath.Join(repo, ".claude", "settings.local.json"),
		`{"enabledPlugins":{"superpowers@official":false,"superpowers-custom@local":false}}`)
	trustDoc, _ := json.Marshal(map[string]any{
		"projects": map[string]any{resolvePath(repo): map[string]bool{"hasTrustDialogAccepted": true}},
	})
	writeFile(t, filepath.Join(home, ".claude.json"), string(trustDoc))

	s := texts(DoctorChecks(func(string) string { return "" }, home, exe, nil, nil)(repo))
	if strings.Contains(s, "superpowers") || strings.Contains(s, "warn:") {
		t.Fatalf("repo-level false override did not suppress warning:\n%s", s)
	}
}

func TestDoctorLegacyPluginsFix(t *testing.T) {
	// 1. User-only legacy plugins: disabling in user settings does NOT create
	// a redundant .claude/settings.local.json in the repo.
	homeOnly := t.TempDir()
	repoOnly := t.TempDir()
	testutil.RunGit(t, repoOnly, "init", "-q", "-b", "main")
	userOnlyPath := filepath.Join(homeOnly, ".claude", "settings.json")
	writeFile(t, userOnlyPath, `{"enabledPlugins":{"spindle@spindle":true,"superpowers@official":true,"superpowers-custom@local":true}}`)
	t.Chdir(repoOnly)
	getenv := func(string) string { return "" }
	var out bytes.Buffer
	if err := LegacyPluginsFix(getenv, homeOnly).Run(&out); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(repoOnly, ".claude", "settings.local.json")); !os.IsNotExist(err) {
		t.Fatalf("expected no redundant settings.local.json when only user settings had legacy plugins, stat err=%v", err)
	}
	usOnly, _ := Load(userOnlyPath)
	if len(usOnly.LegacyEnabled()) != 0 {
		t.Fatalf("user settings still has legacy plugins: %v", usOnly.LegacyEnabled())
	}

	// 2. Both user and repo settings have legacy plugins: disables in user
	// settings AND writes repo override only for the repo-enabled key.
	home := t.TempDir()
	repo := t.TempDir()
	testutil.RunGit(t, repo, "init", "-q", "-b", "main")
	userPath := filepath.Join(home, ".claude", "settings.json")
	writeFile(t, userPath, `{"enabledPlugins":{"spindle@spindle":true,"superpowers@official":true,"superpowers-custom@local":true}}`)
	writeFile(t, filepath.Join(repo, ".claude", "settings.json"), `{"enabledPlugins":{"superpowers-custom@repo":true}}`)

	t.Chdir(repo)
	fix := LegacyPluginsFix(getenv, home)
	if fix.Name != "legacy-plugins" {
		t.Fatalf("fix.Name = %q, want legacy-plugins", fix.Name)
	}
	out.Reset()
	if err := fix.Run(&out); err != nil {
		t.Fatal(err)
	}
	us, _ := Load(userPath)
	if len(us.LegacyEnabled()) != 0 {
		t.Fatalf("user settings still has legacy plugins: %v", us.LegacyEnabled())
	}
	if !us.EnabledPlugins()[PluginKey] {
		t.Fatalf("spindle plugin was disturbed")
	}
	if eff := EffectiveLegacyEnabled(repo, userPath); len(eff) != 0 {
		t.Fatalf("effective legacy plugins remain: %+v", eff)
	}
	ls, _ := Load(filepath.Join(repo, ".claude", "settings.local.json"))
	lep := ls.EnabledPlugins()
	if lep["superpowers-custom@repo"] {
		t.Fatalf("repo-enabled legacy plugin not disabled in settings.local.json: %+v", lep)
	}
	if _, has := lep["superpowers-custom@repo"]; !has {
		t.Fatalf("expected explicit false override for superpowers-custom@repo in settings.local.json: %+v", lep)
	}

	// Second run is a clean no-op.
	out.Reset()
	if err := fix.Run(&out); err != nil || !strings.Contains(out.String(), "no legacy plugins enabled") {
		t.Fatalf("second run: err=%v out=%q", err, out.String())
	}

	// Refuses relative settings path when HOME is unset.
	out.Reset()
	if err := LegacyPluginsFix(getenv, "").Run(&out); err == nil {
		t.Fatal("expected error for unset HOME")
	}
}

func TestDoctorRepoSpindleHooksDowngradeGlobalPluginWarnings(t *testing.T) {
	exe := fakeExe(t)
	home := t.TempDir()
	repo := t.TempDir()
	writeFile(t, filepath.Join(home, ".claude", "settings.json"),
		`{"statusLine":{"type":"command","command":"'`+exe+`' statusline"},"env":{"CLAUDE_CODE_AUTO_BACKGROUND_TIMEOUT_MS":"5000"}}`)
	writeFile(t, filepath.Join(repo, ".claude", "settings.json"),
		`{"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"./scripts/spindle-hook session-start"}]}]}}`)
	trustDoc, _ := json.Marshal(map[string]any{
		"projects": map[string]any{resolvePath(repo): map[string]bool{"hasTrustDialogAccepted": true}},
	})
	writeFile(t, filepath.Join(home, ".claude.json"), string(trustDoc))

	// 1. Global spindle@spindle NOT enabled -> info instead of warn!
	s := texts(DoctorChecks(func(string) string { return "" }, home, exe, nil, nil)(repo))
	if strings.Contains(s, "warn:") {
		t.Fatalf("expected no warnings when repo hooks configured:\n%s", s)
	}
	if !strings.Contains(s, "info: repo-level spindle hooks configured") {
		t.Fatalf("expected info finding for repo-level hooks:\n%s", s)
	}

	// 2. Global spindle@spindle enabled with outdated cache (missing required hooks) -> downgraded to info!
	installPlugin(t, home, `{"hooks":{"Stop":[]}}`)
	writeFile(t, filepath.Join(home, ".claude", "settings.json"),
		`{"enabledPlugins":{"`+PluginKey+`":true},"statusLine":{"type":"command","command":"'`+exe+`' statusline"},"env":{"CLAUDE_CODE_AUTO_BACKGROUND_TIMEOUT_MS":"5000"}}`)
	s2 := texts(DoctorChecks(func(string) string { return "" }, home, exe, nil, nil)(repo))
	if strings.Contains(s2, "warn:") {
		t.Fatalf("expected outdated global cache warning downgraded to info when repo hooks configured:\n%s", s2)
	}
	if !strings.Contains(s2, "info: the installed plugin "+PluginKey) {
		t.Fatalf("expected downgraded info line for outdated cache:\n%s", s2)
	}

	// 3. Repo-level hooks in .claude/settings.local.json using a quoted binary path also downgrade warnings.
	home3 := t.TempDir()
	repo3 := t.TempDir()
	writeFile(t, filepath.Join(home3, ".claude", "settings.json"),
		`{"statusLine":{"type":"command","command":"'`+exe+`' statusline"},"env":{"CLAUDE_CODE_AUTO_BACKGROUND_TIMEOUT_MS":"5000"}}`)
	writeFile(t, filepath.Join(repo3, ".claude", "settings.local.json"),
		`{"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"'/usr/local/bin/spindle' hook --format claude session-start"}]}]}}`)
	trustDoc3, _ := json.Marshal(map[string]any{
		"projects": map[string]any{resolvePath(repo3): map[string]bool{"hasTrustDialogAccepted": true}},
	})
	writeFile(t, filepath.Join(home3, ".claude.json"), string(trustDoc3))
	s3 := texts(DoctorChecks(func(string) string { return "" }, home3, exe, nil, nil)(repo3))
	if strings.Contains(s3, "warn:") || !strings.Contains(s3, "info: repo-level spindle hooks configured in "+filepath.Join(repo3, ".claude", "settings.local.json")) {
		t.Fatalf("expected settings.local.json quoted hook to downgrade global plugin warning:\n%s", s3)
	}
}
