package claudecode

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/doctor"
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
	s := texts(DoctorChecks(getenv, home, "/opt/spindle", nil)(""))
	want := "warn: superpowers-custom@superpowers-custom is enabled in " + filepath.Join(alt, "settings.json") +
		"; spindle replaces it. Disable it: " + DisableHint("superpowers-custom@superpowers-custom")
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
	writeFile(t, path, `{"enabledPlugins":{"spindle@spindle":true},"statusLine":{"type":"command","command":"'`+exe+`' statusline","refreshInterval":15}}`)
	getenv := func(string) string { return "" }
	s := texts(DoctorChecks(getenv, home, exe, nil)(""))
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
		`{"enabledPlugins":{"spindle@spindle":true},"statusLine":{"type":"command","command":"'`+resolved+`' statusline"}}`)
	getenv := func(string) string { return "" }
	s := texts(DoctorChecks(getenv, home, link, nil)(""))
	if !strings.Contains(s, "ok: statusline shows spindle") || strings.Contains(s, "warn:") {
		t.Fatalf("symlinked exe not resolved:\n%s", s)
	}
}

func TestDoctorUnresolvedExecutableSkipsStatusline(t *testing.T) {
	home := t.TempDir()
	writeFile(t, filepath.Join(home, ".claude", "settings.json"),
		`{"enabledPlugins":{"spindle@spindle":true},"statusLine":{"type":"command","command":"npx ccusage statusline","refreshInterval":15}}`)
	getenv := func(string) string { return "" }
	s := texts(DoctorChecks(getenv, home, "", nil)(""))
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
	s := texts(DoctorChecks(getenv, home, "/opt/spindle", nil)(""))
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
	})
	writeFile(t, filepath.Join(home, ".claude", "settings.json"), string(b))
	return home, func(string) string { return "" }
}

func TestDoctorStatuslineBinaryMissing(t *testing.T) {
	exe := fakeExe(t)
	gone := filepath.Join(t.TempDir(), "old", "spindle")
	home, getenv := userSettings(t, "'"+gone+"' statusline")
	s := texts(DoctorChecks(getenv, home, exe, nil)(""))
	want := "warn: the statusline runs " + gone + ", which is missing; run spindle install"
	if !strings.Contains(s, want) || strings.Contains(s, "statusline shows spindle") {
		t.Fatalf("missing %q in\n%s", want, s)
	}
}

func TestDoctorStatuslineOtherBinary(t *testing.T) {
	exe, other := fakeExe(t), fakeExe(t)
	home, getenv := userSettings(t, "'"+other+"' statusline")
	s := texts(DoctorChecks(getenv, home, exe, nil)(""))
	want := "warn: the statusline runs " + other + ", not this binary " + exe + "; run spindle install"
	if !strings.Contains(s, want) {
		t.Fatalf("missing %q in\n%s", want, s)
	}
}

func TestDoctorStatuslineShimNotChecked(t *testing.T) {
	home, getenv := userSettings(t, "spindle statusline")
	s := texts(DoctorChecks(getenv, home, fakeExe(t), nil)(""))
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
	s := texts(DoctorChecks(getenv, home, exe, has(false))(""))
	if !strings.Contains(s, "warn: the statusline wraps a stored command for "+settings) || strings.Contains(s, "statusline shows spindle") {
		t.Fatalf("missing wrapped entry not reported:\n%s", s)
	}
	if len(asked) != 1 || asked[0] != settings {
		t.Fatalf("looked up %q, want %q", asked, settings)
	}
	s = texts(DoctorChecks(getenv, home, exe, has(true))(""))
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
