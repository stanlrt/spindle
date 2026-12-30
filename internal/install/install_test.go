package install

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/config"
	"github.com/stanlrt/spindle/internal/harness/claudecode"
)

type fixture struct {
	home, settings string
	out            bytes.Buffer
	claude         [][]string
}

func newFixture(t *testing.T, settings string) *fixture {
	f := &fixture{home: t.TempDir()}
	f.settings = filepath.Join(f.home, ".claude", "settings.json")
	if err := os.MkdirAll(filepath.Dir(f.settings), 0o755); err != nil {
		t.Fatal(err)
	}
	if settings != "" {
		if err := os.WriteFile(f.settings, []byte(settings), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(f.home, ".config"))
	return f
}

func (f *fixture) env(yes string) Env {
	return Env{
		Getenv: func(string) string { return "" }, Home: f.home, Exe: "/opt/bin/spindle",
		TTY: yes != "", In: strings.NewReader(yes), Out: &f.out,
		Claude: func(args ...string) error { f.claude = append(f.claude, args); return nil },
	}
}

func TestFreshInstallWithYes(t *testing.T) {
	f := newFixture(t, "")
	if err := Run(f.env(""), Options{Yes: true, PluginDir: "/src/spindle"}); err != nil {
		t.Fatal(err)
	}
	s, _ := claudecode.Load(f.settings)
	for _, rule := range claudecode.AllowRules {
		if !s.HasAllow(rule) {
			t.Errorf("allow rule %s missing", rule)
		}
	}
	if _, cmd, _ := s.StatusLine(); cmd != "'/opt/bin/spindle' statusline" {
		t.Errorf("statusline = %q", cmd)
	}
	if n, ok := s.StatusLineRefresh(); !ok || n != claudecode.DefaultRefreshSeconds {
		t.Errorf("refreshInterval = %d, %v", n, ok)
	}
	if v, ok := s.Env(claudecode.AutoBackgroundEnv); !ok || v != claudecode.AutoBackgroundTimeoutMS {
		t.Errorf("env %s = %q, %v", claudecode.AutoBackgroundEnv, v, ok)
	}
	if !strings.Contains(f.out.String(), "spindle doctor --fix statusline-refresh") {
		t.Error("no refresh notice")
	}
	if !strings.Contains(f.out.String(), claudecode.AutoBackgroundEnv+"="+claudecode.AutoBackgroundTimeoutMS) {
		t.Errorf("no %s consent line in:\n%s", claudecode.AutoBackgroundEnv, f.out.String())
	}
	want := [][]string{claudecode.MarketplaceAddArgs("/src/spindle"), claudecode.InstallArgs()}
	if len(f.claude) != 2 || strings.Join(f.claude[0], " ") != strings.Join(want[0], " ") ||
		strings.Join(f.claude[1], " ") != strings.Join(want[1], " ") {
		t.Errorf("claude calls = %v, want %v", f.claude, want)
	}
}

func TestWrapAppendsAndKeepsUserFile(t *testing.T) {
	f := newFixture(t, `{"statusLine":{"type":"command","command":"node /h/line.js","refreshInterval":5},"enabledPlugins":{"superpowers-custom@superpowers-custom":true,"spindle@spindle":true}}`)
	user := filepath.Join(f.home, ".config", "spindle", "config.toml")
	if err := os.MkdirAll(filepath.Dir(user), 0o755); err != nil {
		t.Fatal(err)
	}
	orig := "# my settings\n[machine]\nmin_free_mb = 900\n"
	if err := os.WriteFile(user, []byte(orig), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Run(f.env("y\n"), Options{}); err != nil {
		t.Fatal(err)
	}
	s, _ := claudecode.Load(f.settings)
	_, cmd, _ := s.StatusLine()
	want := "'/opt/bin/spindle' statusline --wrapped --settings '" + f.settings + "'"
	if cmd != want {
		t.Errorf("statusline = %q, want %q", cmd, want)
	}
	if n, _ := s.StatusLineRefresh(); n != 5 {
		t.Errorf("user refreshInterval changed to %d", n)
	}
	b, _ := os.ReadFile(user)
	if !strings.HasPrefix(string(b), orig) {
		t.Errorf("user config rewritten:\n%s", b)
	}
	entries, err := config.UserStatusline()
	if err != nil || len(entries) != 1 || entries[0].Command != "node /h/line.js" || entries[0].Settings != f.settings {
		t.Fatalf("entries = %+v, err %v", entries, err)
	}
	if _, _, err := config.Load(t.TempDir()); err != nil {
		t.Fatalf("user config no longer loads: %v", err)
	}
	if !strings.Contains(f.out.String(), claudecode.DisableHint("superpowers-custom@superpowers-custom")) {
		t.Errorf("no legacy hint in %s", f.out.String())
	}
	if _, err := os.Stat(f.settings + ".spindle-backup"); err != nil {
		t.Error("no backup")
	}
	if len(f.claude) != 0 {
		t.Errorf("plugin already enabled, claude called: %v", f.claude)
	}
}

func TestNoTTYWithoutYesChangesNothing(t *testing.T) {
	f := newFixture(t, `{}`)
	if err := Run(f.env(""), Options{}); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(f.settings)
	if string(b) != `{}` || !strings.Contains(f.out.String(), "nothing changed") {
		t.Fatalf("settings %s out %s", b, f.out.String())
	}
}

func TestReinstallIsNoop(t *testing.T) {
	f := newFixture(t, `{"permissions":{"allow":`+allAllowed+`},"statusLine":{"type":"command","command":"'/opt/bin/spindle' statusline","refreshInterval":15},"env":{"CLAUDE_CODE_AUTO_BACKGROUND_TIMEOUT_MS":"5000"},"enabledPlugins":{"spindle@spindle":true}}`)
	if err := Run(f.env(""), Options{Yes: true}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f.out.String(), "nothing to do") {
		t.Fatalf("out = %s", f.out.String())
	}
}

func TestInstallPreservesExistingAutoBackgroundEnv(t *testing.T) {
	f := newFixture(t, `{"permissions":{"allow":`+allAllowed+`},"statusLine":{"type":"command","command":"'/opt/bin/spindle' statusline","refreshInterval":15},"env":{"CLAUDE_CODE_AUTO_BACKGROUND_TIMEOUT_MS":"10000","OTHER":"keep"},"enabledPlugins":{"spindle@spindle":true}}`)
	if err := Run(f.env(""), Options{Yes: true}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f.out.String(), "nothing to do") {
		t.Fatalf("out = %s", f.out.String())
	}
	s, _ := claudecode.Load(f.settings)
	if v, ok := s.Env(claudecode.AutoBackgroundEnv); !ok || v != "10000" {
		t.Errorf("existing value overwritten: %q, %v", v, ok)
	}
	if v, ok := s.Env("OTHER"); !ok || v != "keep" {
		t.Errorf("other env key lost: %q, %v", v, ok)
	}
}

func TestInstallNotesNonStringAutoBackgroundEnv(t *testing.T) {
	f := newFixture(t, `{"permissions":{"allow":`+allAllowed+`},"statusLine":{"type":"command","command":"'/opt/bin/spindle' statusline","refreshInterval":15},"env":{"CLAUDE_CODE_AUTO_BACKGROUND_TIMEOUT_MS":5000},"enabledPlugins":{"spindle@spindle":true}}`)
	if err := Run(f.env(""), Options{Yes: true}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f.out.String(), "! env "+claudecode.AutoBackgroundEnv+" in "+f.settings+" is not a JSON string; left as is") {
		t.Fatalf("expected non-string note in:\n%s", f.out.String())
	}
	s, _ := claudecode.Load(f.settings)
	if raw, ok := s.EnvRaw(claudecode.AutoBackgroundEnv); !ok || string(raw) != "5000" {
		t.Errorf("non-string user value modified: %q, %v", string(raw), ok)
	}
}

func TestDryRunAndDeclineChangeNothing(t *testing.T) {
	for name, run := range map[string]func(f *fixture) error{
		"dry-run": func(f *fixture) error { return Run(f.env("y\n"), Options{DryRun: true, Yes: true}) },
		"decline": func(f *fixture) error { return Run(f.env("n\n"), Options{}) },
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, `{}`)
			if err := run(f); err != nil {
				t.Fatal(err)
			}
			b, _ := os.ReadFile(f.settings)
			if string(b) != `{}` || len(f.claude) != 0 || !strings.Contains(f.out.String(), "nothing changed") {
				t.Fatalf("settings %s claude %v out %s", b, f.claude, f.out.String())
			}
			if _, err := os.Stat(f.settings + ".spindle-backup"); err == nil {
				t.Error("backup made without a write")
			}
		})
	}
}

func TestNoClaudePrintsRunLines(t *testing.T) {
	f := newFixture(t, `{"permissions":{"allow":`+allAllowed+`},"statusLine":{"type":"command","command":"'/opt/bin/spindle' statusline","refreshInterval":15},"env":{"CLAUDE_CODE_AUTO_BACKGROUND_TIMEOUT_MS":"5000"}}`)
	e := f.env("")
	e.Claude = nil
	if err := Run(e, Options{Yes: true}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f.out.String(), "! run: claude plugin install "+claudecode.PluginKey) {
		t.Errorf("out = %s", f.out.String())
	}
}

func TestNonCommandStatuslineLeftAlone(t *testing.T) {
	f := newFixture(t, `{"statusLine":{"type":"text"},"enabledPlugins":{"spindle@spindle":true}}`)
	if err := Run(f.env(""), Options{Yes: true}); err != nil {
		t.Fatal(err)
	}
	s, _ := claudecode.Load(f.settings)
	if typ, _, _ := s.StatusLine(); typ != "text" {
		t.Errorf("type = %q", typ)
	}
	if !strings.Contains(f.out.String(), "! statusline type text is not a command; left as is") {
		t.Errorf("out = %s", f.out.String())
	}
}

func TestQuoteInPathIsError(t *testing.T) {
	f := newFixture(t, `{}`)
	e := f.env("")
	e.Exe = "/opt/it's/spindle"
	if err := Run(e, Options{Yes: true}); err == nil {
		t.Fatal("want error")
	}
	if b, _ := os.ReadFile(f.settings); string(b) != `{}` {
		t.Errorf("settings changed: %s", b)
	}
}

func TestTomlString(t *testing.T) {
	got := tomlString("a\"b\\c\n\x7f")
	want := `"a\"b\\c\u000A\u007F"`
	if got != want {
		t.Errorf("got %s want %s", got, want)
	}
}

func TestReinstallAfterPathChangeRepoints(t *testing.T) {
	f := newFixture(t, "")
	old := "'/old/spindle' statusline --wrapped --settings '" + f.settings + "'"
	os.WriteFile(f.settings, []byte(`{"permissions":{"allow":`+allAllowed+`},"statusLine":{"type":"command","command":`+jsonStr(old)+`,"refreshInterval":15},"enabledPlugins":{"spindle@spindle":true}}`), 0o644)
	user := filepath.Join(f.home, ".config", "spindle", "config.toml")
	os.MkdirAll(filepath.Dir(user), 0o755)
	os.WriteFile(user, []byte("[[statusline.wrapped]]\nsettings = \""+f.settings+"\"\ncommand = \"node /h/line.js\"\n"), 0o644)
	if err := Run(f.env(""), Options{Yes: true}); err != nil {
		t.Fatal(err)
	}
	entries, _ := config.UserStatusline()
	if len(entries) != 1 || entries[0].Command != "node /h/line.js" {
		t.Fatalf("entries = %+v", entries)
	}
	s, _ := claudecode.Load(f.settings)
	_, cmd, _ := s.StatusLine()
	if want := "'/opt/bin/spindle' statusline --wrapped --settings '" + f.settings + "'"; cmd != want {
		t.Errorf("cmd = %q", cmd)
	}
}

func TestReinstallRepointsPlain(t *testing.T) {
	f := newFixture(t, `{"permissions":{"allow":`+allAllowed+`},"statusLine":{"type":"command","command":"/old/spindle statusline","refreshInterval":15},"enabledPlugins":{"spindle@spindle":true}}`)
	if err := Run(f.env(""), Options{Yes: true}); err != nil {
		t.Fatal(err)
	}
	s, _ := claudecode.Load(f.settings)
	if _, cmd, _ := s.StatusLine(); cmd != "'/opt/bin/spindle' statusline" {
		t.Errorf("cmd = %q", cmd)
	}
}

func TestEmptyExeNeverMatchesArbitraryCommand(t *testing.T) {
	f := newFixture(t, `{"statusLine":{"type":"command","command":"node /h/line.js statusline"},"enabledPlugins":{"spindle@spindle":true}}`)
	e := f.env("")
	e.Exe = ""
	// The command is wrapped, not mistaken for spindle's own.
	Run(e, Options{Yes: true})
	entries, _ := config.UserStatusline()
	if len(entries) != 1 {
		t.Fatalf("entries = %+v", entries)
	}
}

func TestNotesOnlyDoesNotSayNothingToDo(t *testing.T) {
	f := newFixture(t, `{"permissions":{"allow":`+allAllowed+`},"statusLine":{"type":"command","command":"'/opt/bin/spindle' statusline","refreshInterval":15},"env":{"CLAUDE_CODE_AUTO_BACKGROUND_TIMEOUT_MS":"5000"}}`)
	e := f.env("")
	e.Claude = nil
	if err := Run(e, Options{Yes: true}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(f.out.String(), "nothing to do") || !strings.Contains(f.out.String(), "! run: claude") {
		t.Errorf("out = %s", f.out.String())
	}
}

func TestQuoteInSettingsPathOnlyBreaksWrap(t *testing.T) {
	f := newFixture(t, "")
	f.home = filepath.Join(f.home, "it's")
	f.settings = filepath.Join(f.home, ".claude", "settings.json")
	os.MkdirAll(filepath.Dir(f.settings), 0o755)
	os.WriteFile(f.settings, []byte(`{}`), 0o644)
	if err := Run(f.env(""), Options{Yes: true}); err != nil {
		t.Fatalf("plain install must not need the settings path quoted: %v", err)
	}
}

func TestStatuslineWithoutTypeIsCommand(t *testing.T) {
	f := newFixture(t, `{"statusLine":{"command":"node /h/line.js"},"enabledPlugins":{"spindle@spindle":true}}`)
	if err := Run(f.env(""), Options{Yes: true}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(f.out.String(), "is not a command") {
		t.Errorf("out = %s", f.out.String())
	}
}

func TestStatuslineMissingTypeAndCommandMessage(t *testing.T) {
	f := newFixture(t, `{"statusLine":{"padding":1},"enabledPlugins":{"spindle@spindle":true}}`)
	if err := Run(f.env(""), Options{Yes: true}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(f.out.String(), "type  is") {
		t.Errorf("out = %s", f.out.String())
	}
}

func jsonStr(s string) string { b, _ := json.Marshal(s); return string(b) }

// allAllowed is the permissions.allow array install writes, spelled out.
const allAllowed = `["Bash(spindle status *)","Bash(spindle next *)","Bash(spindle done *)","Bash(spindle check *)",` +
	`"Bash(spindle check-ask *)","Bash(spindle template *)","Bash(spindle ask *)","Bash(spindle jobs *)",` +
	`"Bash(spindle doctor)","Bash(spindle plan check *)","Bash(spindle statusline *)",` +
	`"Bash(spindle start *)","Bash(spindle new *)","Bash(spindle stop *)","Bash(spindle logs *)"]`

func TestAllowConsentLinePinned(t *testing.T) {
	f := newFixture(t, `{"statusLine":{"type":"command","command":"'/opt/bin/spindle' statusline","refreshInterval":15},"enabledPlugins":{"spindle@spindle":true}}`)
	if err := Run(f.env(""), Options{DryRun: true}); err != nil {
		t.Fatal(err)
	}
	want := "+ allow Bash(spindle status *), Bash(spindle next *), Bash(spindle done *), Bash(spindle check *), " +
		"Bash(spindle check-ask *), Bash(spindle template *), Bash(spindle ask *), Bash(spindle jobs *), " +
		"Bash(spindle doctor), Bash(spindle plan check *), Bash(spindle statusline *), " +
		"Bash(spindle start *), Bash(spindle new *), Bash(spindle stop *), Bash(spindle logs *) in " + f.settings +
		": agents run these spindle commands without a prompt; spindle run, spindle install and spindle doctor --fix still prompt\n"
	if !strings.Contains(f.out.String(), want) {
		t.Fatalf("out = %s\nwant line %s", f.out.String(), want)
	}
}

func TestBroadRuleLeftAloneNarrowRulesAdded(t *testing.T) {
	f := newFixture(t, `{"permissions":{"allow":["Bash(spindle *)","Bash(spindle next *)"]},"statusLine":{"type":"command","command":"'/opt/bin/spindle' statusline","refreshInterval":15},"enabledPlugins":{"spindle@spindle":true}}`)
	if err := Run(f.env(""), Options{Yes: true}); err != nil {
		t.Fatal(err)
	}
	s, _ := claudecode.Load(f.settings)
	if !s.HasAllow("Bash(spindle *)") {
		t.Error("user's own rule removed")
	}
	if strings.Contains(f.out.String(), "Bash(spindle next *),") || !strings.Contains(f.out.String(), "+ allow Bash(spindle status *), Bash(spindle done *),") {
		t.Errorf("consent line must list only the added rules:\n%s", f.out.String())
	}
}

func TestRelativeConfigDirStoresAbsolutePaths(t *testing.T) {
	f := newFixture(t, "")
	t.Chdir(t.TempDir())
	cwd, _ := os.Getwd()
	e := f.env("")
	e.Getenv = func(k string) string {
		if k == "CLAUDE_CONFIG_DIR" {
			return "cc"
		}
		return ""
	}
	settings := filepath.Join(cwd, "cc", "settings.json")
	os.MkdirAll(filepath.Dir(settings), 0o755)
	os.WriteFile(settings, []byte(`{"statusLine":{"type":"command","command":"node /h/line.js"},"enabledPlugins":{"spindle@spindle":true}}`), 0o644)
	if err := Run(e, Options{Yes: true}); err != nil {
		t.Fatal(err)
	}
	s, err := claudecode.Load(settings)
	if err != nil {
		t.Fatal(err)
	}
	if _, cmd, _ := s.StatusLine(); cmd != "'/opt/bin/spindle' statusline --wrapped --settings '"+settings+"'" {
		t.Errorf("cmd = %q", cmd)
	}
	entries, err := config.UserStatusline()
	if err != nil || len(entries) != 1 || entries[0].Settings != settings {
		t.Fatalf("entries = %+v, err %v", entries, err)
	}
	if _, _, err := config.Load(t.TempDir()); err != nil {
		t.Fatalf("user config no longer loads: %v", err)
	}
}

func TestDisabledPluginIsEnabled(t *testing.T) {
	f := newFixture(t, `{"permissions":{"allow":`+allAllowed+`},"statusLine":{"type":"command","command":"'/opt/bin/spindle' statusline","refreshInterval":15},"env":{"CLAUDE_CODE_AUTO_BACKGROUND_TIMEOUT_MS":"5000"},"enabledPlugins":{"spindle@spindle":false}}`)
	if err := Run(f.env(""), Options{Yes: true}); err != nil {
		t.Fatal(err)
	}
	if len(f.claude) != 1 || strings.Join(f.claude[0], " ") != "plugin enable spindle@spindle" {
		t.Fatalf("claude calls = %v", f.claude)
	}
	if !strings.Contains(f.out.String(), "+ claude plugin enable spindle@spindle") {
		t.Errorf("out = %s", f.out.String())
	}
}

func TestMarketplaceFailureContinues(t *testing.T) {
	f := newFixture(t, `{"permissions":{"allow":`+allAllowed+`},"statusLine":{"type":"command","command":"'/opt/bin/spindle' statusline","refreshInterval":15},"env":{"CLAUDE_CODE_AUTO_BACKGROUND_TIMEOUT_MS":"5000"}}`)
	e := f.env("")
	e.Claude = func(args ...string) error {
		f.claude = append(f.claude, args)
		if args[1] == "marketplace" {
			return errors.New("already added")
		}
		return nil
	}
	if err := Run(e, Options{Yes: true}); err != nil {
		t.Fatalf("marketplace failure stopped install: %v", err)
	}
	if len(f.claude) != 2 || !strings.Contains(f.out.String(), "failed (already added); continuing") {
		t.Fatalf("claude %v out %s", f.claude, f.out.String())
	}
	e.Claude = func(args ...string) error {
		if args[1] == "install" {
			return errors.New("boom")
		}
		return nil
	}
	if err := Run(e, Options{Yes: true}); err == nil || !strings.Contains(err.Error(), "claude plugin install") {
		t.Fatalf("install failure: %v", err)
	}
}

func TestRepointKeepsWrappedSettingsPath(t *testing.T) {
	f := newFixture(t, "")
	old := "'/old/spindle' statusline --wrapped --settings '/elsewhere/settings.json'"
	os.WriteFile(f.settings, []byte(`{"permissions":{"allow":`+allAllowed+`},"statusLine":{"type":"command","command":`+jsonStr(old)+`,"refreshInterval":15},"enabledPlugins":{"spindle@spindle":true}}`), 0o644)
	if err := Run(f.env(""), Options{Yes: true}); err != nil {
		t.Fatal(err)
	}
	s, _ := claudecode.Load(f.settings)
	if _, cmd, _ := s.StatusLine(); cmd != "'/opt/bin/spindle' statusline --wrapped --settings '/elsewhere/settings.json'" {
		t.Errorf("cmd = %q", cmd)
	}
}

func TestEmbeddedForeignCommandLeftAlone(t *testing.T) {
	f := newFixture(t, `{"permissions":{"allow":`+allAllowed+`},"statusLine":{"type":"command","command":"node /h/line.js","refreshInterval":5},"env":{"CLAUDE_CODE_AUTO_BACKGROUND_TIMEOUT_MS":"5000"},"enabledPlugins":{"spindle@spindle":true}}`)
	env := f.env("")
	env.StatuslineEmbedded = true
	if err := Run(env, Options{Yes: true}); err != nil {
		t.Fatal(err)
	}
	s, _ := claudecode.Load(f.settings)
	if _, cmd, _ := s.StatusLine(); cmd != "node /h/line.js" {
		t.Errorf("cmd = %q, want unchanged", cmd)
	}
	if _, err := os.Stat(filepath.Join(f.home, ".config", "spindle", "config.toml")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("user file written: %v", err)
	}
	if _, err := os.Stat(f.settings + ".spindle-backup"); !errors.Is(err, os.ErrNotExist) {
		t.Error("settings backed up although nothing written")
	}
	if !strings.Contains(f.out.String(), "! statusline embeds spindle (statusline.embedded); left as is") {
		t.Errorf("out = %s", f.out.String())
	}
}

func TestEmbeddedNoStatuslineSetsSpindle(t *testing.T) {
	f := newFixture(t, `{"enabledPlugins":{"spindle@spindle":true}}`)
	env := f.env("")
	env.StatuslineEmbedded = true
	if err := Run(env, Options{Yes: true}); err != nil {
		t.Fatal(err)
	}
	s, _ := claudecode.Load(f.settings)
	if _, cmd, _ := s.StatusLine(); cmd != "'/opt/bin/spindle' statusline" {
		t.Errorf("statusline = %q", cmd)
	}
}

func TestEmbeddedOwnCommandRepoints(t *testing.T) {
	f := newFixture(t, "")
	old := "'/old/spindle' statusline --wrapped --settings '/elsewhere/settings.json'"
	os.WriteFile(f.settings, []byte(`{"permissions":{"allow":`+allAllowed+`},"statusLine":{"type":"command","command":`+jsonStr(old)+`,"refreshInterval":15},"enabledPlugins":{"spindle@spindle":true}}`), 0o644)
	env := f.env("")
	env.StatuslineEmbedded = true
	if err := Run(env, Options{Yes: true}); err != nil {
		t.Fatal(err)
	}
	s, _ := claudecode.Load(f.settings)
	if _, cmd, _ := s.StatusLine(); cmd != "'/opt/bin/spindle' statusline --wrapped --settings '/elsewhere/settings.json'" {
		t.Errorf("cmd = %q", cmd)
	}
	if strings.Contains(f.out.String(), "embeds spindle") {
		t.Errorf("embedded note printed for spindle's own command: %s", f.out.String())
	}
}

func TestEmbeddedNonCommandLeftAlone(t *testing.T) {
	f := newFixture(t, `{"statusLine":{"type":"text"},"enabledPlugins":{"spindle@spindle":true}}`)
	env := f.env("")
	env.StatuslineEmbedded = true
	if err := Run(env, Options{Yes: true}); err != nil {
		t.Fatal(err)
	}
	s, _ := claudecode.Load(f.settings)
	if typ, _, _ := s.StatusLine(); typ != "text" {
		t.Errorf("type = %q", typ)
	}
	if !strings.Contains(f.out.String(), "statusline type text is not a command; left as is") {
		t.Errorf("out = %s", f.out.String())
	}
	if strings.Contains(f.out.String(), "embeds spindle") {
		t.Errorf("embedded note printed for non-command: %s", f.out.String())
	}
}

func TestNotEmbeddedForeignCommandWraps(t *testing.T) {
	f := newFixture(t, `{"statusLine":{"type":"command","command":"node /h/line.js"},"enabledPlugins":{"spindle@spindle":true}}`)
	if err := Run(f.env(""), Options{Yes: true}); err != nil {
		t.Fatal(err)
	}
	s, _ := claudecode.Load(f.settings)
	if _, cmd, _ := s.StatusLine(); !strings.Contains(cmd, "--wrapped") {
		t.Errorf("cmd = %q, want wrapped", cmd)
	}
	if strings.Contains(f.out.String(), "embeds spindle") {
		t.Errorf("embedded note printed when not embedded: %s", f.out.String())
	}
}

// TestInstallCommandStopsOnBadEmbeddedConfig: a user config whose
// statusline.embedded does not decode makes install exit 1 before it touches
// the settings file.
func TestInstallCommandStopsOnBadEmbeddedConfig(t *testing.T) {
	f := newFixture(t, "")
	t.Setenv("HOME", f.home)
	cfg := filepath.Join(f.home, ".config", "spindle", "config.toml")
	if err := os.MkdirAll(filepath.Dir(cfg), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfg, []byte("[statusline]\nembedded = \"yes\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	if code := InstallCommand(nil).Run(context.Background(), nil, &out, &errb); code != 1 {
		t.Fatalf("exit %d, want 1; stderr %q", code, errb.String())
	}
	if !strings.HasPrefix(errb.String(), "spindle install:") {
		t.Errorf("stderr = %q, want a spindle install: error", errb.String())
	}
	if _, err := os.Stat(f.settings); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("settings written on a config error: %v", err)
	}
}
