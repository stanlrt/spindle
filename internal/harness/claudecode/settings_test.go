package claudecode

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func TestSettingsPath(t *testing.T) {
	if got := SettingsPath(env(nil), "/h"); got != "/h/.claude/settings.json" {
		t.Fatal(got)
	}
	if got := SettingsPath(env(map[string]string{"CLAUDE_CONFIG_DIR": "/alt"}), "/h"); got != "/alt/settings.json" {
		t.Fatal(got)
	}
	got := SettingsFiles(env(nil), "/h", "/repo")
	want := []string{"/h/.claude/settings.json", "/repo/.claude/settings.json", "/repo/.claude/settings.local.json"}
	if !reflect.DeepEqual(got, want) {
		t.Fatal(got)
	}
	if got := SettingsFiles(env(nil), "/h", ""); len(got) != 1 {
		t.Fatal(got)
	}
}

func TestEditKeepsOrderAndUnknownKeys(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	src := `{"zeta": 1, "permissions": {"deny": ["x"], "allow": ["Read"]}, "statusLine": {"type": "command", "command": "node a.js", "padding": 0}, "alpha": {"b": 2}}`
	os.WriteFile(path, []byte(src), 0o644)
	s, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	s.AddAllow(testRule)
	s.AddAllow(testRule)
	s.SetStatusLineCommand("/bin/spindle statusline")
	if !s.SetStatusLineRefresh(DefaultRefreshSeconds) || s.SetStatusLineRefresh(30) {
		t.Error("refresh not set once")
	}
	if !s.ShowsSpindle("/bin/spindle") || !s.ShowsSpindle("/other/spindle") || !s.ShowsSpindle("") {
		t.Error("ShowsSpindle wrong")
	}
	if s.UnsetStatusLineRefresh(30) {
		t.Error("removed a refresh that differs")
	}
	if err := s.Save(); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(path)
	out := string(b)
	for _, want := range []string{`"Bash(spindle status *)"`, `"command": "/bin/spindle statusline"`, `"padding": 0`, `"deny"`, `"refreshInterval": 15`} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %s in\n%s", want, out)
		}
	}
	if strings.Count(out, "Bash(spindle status *)") != 1 {
		t.Error("allow rule added twice")
	}
	if strings.Index(out, `"zeta"`) > strings.Index(out, `"alpha"`) {
		t.Error("top-level order changed")
	}
	if strings.Index(out, `"deny"`) > strings.Index(out, `"allow"`) || !strings.HasSuffix(out, "}\n") {
		t.Errorf("nested order or newline wrong:\n%s", out)
	}
	s2, _ := Load(path)
	if typ, cmd, ok := s2.StatusLine(); !ok || typ != "command" || cmd != "/bin/spindle statusline" {
		t.Fatal(typ, cmd, ok)
	}
}

func TestMissingFileAndBadFile(t *testing.T) {
	dir := t.TempDir()
	s, err := Load(filepath.Join(dir, "none.json"))
	if err != nil || s.HasAllow(testRule) {
		t.Fatal(err)
	}
	bad := filepath.Join(dir, "bad.json")
	os.WriteFile(bad, []byte(`[1]`), 0o644)
	if _, err := Load(bad); err == nil || !strings.Contains(err.Error(), bad) {
		t.Fatalf("err = %v", err)
	}
}

func TestHarnessStrings(t *testing.T) {
	if DisableHint("x@y") != "claude plugin disable x@y" ||
		strings.Join(MarketplaceAddArgs("/src"), " ") != "plugin marketplace add /src" ||
		strings.Join(InstallArgs(), " ") != "plugin install spindle@spindle" {
		t.Fatal("harness strings changed")
	}
	path := filepath.Join(t.TempDir(), "s.json")
	if err := os.WriteFile(path, []byte(`{"statusLine":{"type":"command","command":"'/a b/spindle' statusline","refreshInterval":15}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	s, _ := Load(path)
	if !s.ShowsSpindle("/a b/spindle") || !s.UnsetStatusLineRefresh(DefaultRefreshSeconds) {
		t.Fatal("quoted exe or unset failed")
	}
	if _, ok := s.StatusLineRefresh(); ok {
		t.Fatal("refresh still set")
	}
}

func TestEnabledPlugins(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.json")
	os.WriteFile(path, []byte(`{"enabledPlugins":{"a@b":true,"c@d":false}}`), 0o644)
	s, _ := Load(path)
	if got := s.EnabledPlugins(); !reflect.DeepEqual(got, map[string]bool{"a@b": true, "c@d": false}) {
		t.Fatal(got)
	}
}

func TestLegacyKeys(t *testing.T) {
	got := LegacyKeys(map[string]bool{
		"superpowers-custom@superpowers-custom": true, "superpowers@official": true,
		"superpowers-custom@synced": false, "superpowers-extra@x": true, "spindle@spindle": true,
	})
	want := []string{"superpowers-custom@superpowers-custom", "superpowers@official"}
	if !reflect.DeepEqual(got, want) {
		t.Fatal(got)
	}
}

func TestSessionDir(t *testing.T) {
	d := t.TempDir()
	if got, ok := SessionDir([]byte(`{"cwd":"/nope","workspace":{"current_dir":"` + d + `"}}`)); !ok || got != d {
		t.Fatal(got, ok)
	}
	if got, ok := SessionDir([]byte(`{"cwd":"` + d + `"}`)); !ok || got != d {
		t.Fatal(got, ok)
	}
	for _, in := range []string{``, `not json`, `{"cwd":"rel"}`, `{"cwd":"/does/not/exist"}`} {
		if _, ok := SessionDir([]byte(in)); ok {
			t.Errorf("%q accepted", in)
		}
	}
}

func TestAddAllowKeepsExistingBytes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.json")
	os.WriteFile(path, []byte(`{"permissions":{"allow":["Bash(a && b > c)"]}}`), 0o644)
	s, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	s.AddAllow("Bash(x && y)")
	if err := s.Save(); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(path)
	if !strings.Contains(string(b), `"Bash(a && b > c)"`) || !strings.Contains(string(b), `"Bash(x && y)"`) {
		t.Fatalf("escaped:\n%s", b)
	}
}

func TestSaveKeepsModeNewFile0644(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "s.json")
	os.WriteFile(path, []byte(`{}`), 0o600)
	s, _ := Load(path)
	s.AddAllow(testRule)
	if err := s.Save(); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(path); err != nil {
		t.Fatal(err)
	} else if fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", fi.Mode().Perm())
	}
	np := filepath.Join(dir, "new.json")
	n, _ := Load(np)
	n.AddAllow(testRule)
	if err := n.Save(); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(np); err != nil {
		t.Fatal(err)
	} else if fi.Mode().Perm() != 0o644 {
		t.Fatalf("new mode %v", fi.Mode().Perm())
	}
}

func TestDuplicateKeysActOnLast(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.json")
	os.WriteFile(path, []byte(`{"permissions":{"allow":["A"]},"permissions":{"allow":["B"]}}`), 0o644)
	s, _ := Load(path)
	if s.HasAllow("A") || !s.HasAllow("B") {
		t.Fatal("did not read the last copy")
	}
	s.AddAllow("C")
	s.Save()
	b, _ := os.ReadFile(path)
	if !strings.Contains(string(b), `"A"`) || strings.Count(string(b), `"C"`) != 1 {
		t.Fatalf("%s", b)
	}
	s2, _ := Load(path)
	if !s2.HasAllow("C") || s2.HasAllow("A") {
		t.Fatal("edit hit the wrong copy")
	}
}

func TestLoadRejectsWrongTypes(t *testing.T) {
	for _, src := range []string{`{"permissions":[]}`, `{"permissions":{"allow":"Read"}}`, `{"statusLine":"x"}`, `{"enabledPlugins":1}`} {
		path := filepath.Join(t.TempDir(), "s.json")
		os.WriteFile(path, []byte(src), 0o644)
		if _, err := Load(path); err == nil || !strings.Contains(err.Error(), path) {
			t.Errorf("%s: err = %v", src, err)
		}
	}
	path := filepath.Join(t.TempDir(), "s.json")
	os.WriteFile(path, []byte(`{"permissions":null,"statusLine":null}`), 0o644)
	if _, err := Load(path); err != nil {
		t.Fatal(err)
	}
}

func TestSaveThroughSymlinkKeepsLink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "dotfiles", "settings.json")
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "settings.json")
	if err := os.Symlink(target, link); err != nil {
		t.Skip("symlinks unsupported:", err)
	}
	s, err := Load(link)
	if err != nil {
		t.Fatal(err)
	}
	s.AddAllow(testRule)
	if err := s.Save(); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Lstat(link); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("link replaced: %v %v", fi, err)
	}
	b, _ := os.ReadFile(target)
	if !strings.Contains(string(b), testRule) {
		t.Fatalf("target not updated:\n%s", b)
	}
	if fi, err := os.Stat(target); err != nil {
		t.Fatal(err)
	} else if fi.Mode().Perm() != 0o600 {
		t.Fatalf("target mode %v", fi.Mode().Perm())
	}
	if s.Path != link {
		t.Fatalf("Path changed to %s", s.Path)
	}
}

func TestSaveDanglingSymlinkErrors(t *testing.T) {
	dir := t.TempDir()
	link := filepath.Join(dir, "settings.json")
	missing := filepath.Join(dir, "gone", "settings.json")
	if err := os.Symlink(missing, link); err != nil {
		t.Skip("symlinks unsupported:", err)
	}
	s, err := Load(link)
	if err != nil {
		t.Fatal(err)
	}
	s.AddAllow(testRule)
	if err := s.Save(); err == nil || !strings.Contains(err.Error(), link) {
		t.Fatalf("err = %v", err)
	}
	if fi, err := os.Lstat(link); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("link replaced: %v %v", fi, err)
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatalf("target created: %v", err)
	}
}

// testRule is a permission rule for the generic allow-list tests.
const testRule = "Bash(spindle status *)"

func TestAllowRulesPinned(t *testing.T) {
	want := []string{
		"Bash(spindle status *)",
		"Bash(spindle next *)",
		"Bash(spindle done *)",
		"Bash(spindle check *)",
		"Bash(spindle check-ask *)",
		"Bash(spindle template *)",
		"Bash(spindle ask *)",
		"Bash(spindle jobs *)",
		"Bash(spindle doctor)",
		"Bash(spindle plan check *)",
		"Bash(spindle statusline *)",
		"Bash(spindle start *)",
		"Bash(spindle new *)",
		"Bash(spindle stop *)",
		"Bash(spindle logs *)",
	}
	if !reflect.DeepEqual(AllowRules, want) {
		t.Fatalf("AllowRules = %q", AllowRules)
	}
	for _, r := range AllowRules {
		for _, banned := range []string{"Bash(spindle *)", "Bash(spindle run", "Bash(spindle install", "Bash(spindle doctor *)"} {
			if strings.HasPrefix(r, banned) {
				t.Errorf("rule %q starts with %q", r, banned)
			}
		}
	}
}

func TestSettingsPathAbsolute(t *testing.T) {
	t.Chdir(t.TempDir())
	cwd, _ := os.Getwd()
	got := SettingsPath(func(k string) string {
		if k == "CLAUDE_CONFIG_DIR" {
			return "cc"
		}
		return ""
	}, "/h")
	if want := filepath.Join(cwd, "cc", "settings.json"); got != want {
		t.Fatalf("SettingsPath = %q, want %q", got, want)
	}
	if got := SettingsPath(func(string) string { return "" }, "/h"); got != "/h/.claude/settings.json" {
		t.Fatalf("default = %q", got)
	}
}

func TestShowsSpindleByBinaryName(t *testing.T) {
	for _, tc := range []struct {
		cmd, exe string
		want     bool
	}{
		{"'/old/dir/spindle' statusline --wrapped --settings '/s'", "/new/spindle", true},
		{"/a/spindle statusline", "", true},
		{"/a/mytool statusline", "/new/mytool", true},
		{"/a/mytool statusline", "/new/spindle", false},
		{"node /h/line.js statusline", "", false},
		{"node /h/line.js", "/x/spindle", false},
		{"'/a b/spindle' statusline", "", true},
		{"spindle-other statusline", "", false},
	} {
		path := filepath.Join(t.TempDir(), "s.json")
		b, _ := json.Marshal(map[string]any{"statusLine": map[string]any{"type": "command", "command": tc.cmd}})
		os.WriteFile(path, b, 0o644)
		s, _ := Load(path)
		if got := s.ShowsSpindle(tc.exe); got != tc.want {
			t.Errorf("ShowsSpindle(%q) on %q = %v, want %v", tc.exe, tc.cmd, got, tc.want)
		}
	}
}

// TestCommandStatusline: a command line is type "command" or "" with a
// non-empty command; anything else is not ok.
func TestCommandStatusline(t *testing.T) {
	cases := []struct {
		name, statusLine string
		wantCmd          string
		wantOK           bool
	}{
		{"no statusLine", ``, "", false},
		{"command type", `{"type":"command","command":"node a.js"}`, "node a.js", true},
		{"empty type", `{"command":"node a.js"}`, "node a.js", true},
		{"empty command", `{"type":"command","command":""}`, "", false},
		{"no command", `{"type":"command"}`, "", false},
		{"non-command type", `{"type":"text","command":"node a.js"}`, "node a.js", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "settings.json")
			src := `{}`
			if c.statusLine != "" {
				src = `{"statusLine":` + c.statusLine + `}`
			}
			if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
				t.Fatal(err)
			}
			s, err := Load(path)
			if err != nil {
				t.Fatal(err)
			}
			cmd, ok := s.CommandStatusline()
			if cmd != c.wantCmd || ok != c.wantOK {
				t.Errorf("CommandStatusline() = (%q, %v), want (%q, %v)", cmd, ok, c.wantCmd, c.wantOK)
			}
		})
	}
}

func TestEnvAndBoolSettings(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	if err := os.WriteFile(path, []byte(`{"env":{"KEEP":"1"},"disableAllHooks":true}`), 0o644); err != nil {
		t.Fatal(err)
	}
	s, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if b, ok := s.Bool("disableAllHooks"); !ok || !b {
		t.Fatalf("Bool(disableAllHooks) = %v, %v", b, ok)
	}
	if _, ok := s.Bool("allowManagedHooksOnly"); ok {
		t.Fatal("absent bool returned ok")
	}
	if !s.SetEnvDefault(AutoBackgroundEnv, AutoBackgroundTimeoutMS) {
		t.Fatal("SetEnvDefault did not set missing key")
	}
	if s.SetEnvDefault(AutoBackgroundEnv, "9999") {
		t.Fatal("SetEnvDefault overwrote existing key")
	}
	if err := s.Save(); err != nil {
		t.Fatal(err)
	}
	s2, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if v, ok := s2.Env(AutoBackgroundEnv); !ok || v != AutoBackgroundTimeoutMS {
		t.Fatalf("Env(%s) = %q, %v", AutoBackgroundEnv, v, ok)
	}
	if v, ok := s2.Env("KEEP"); !ok || v != "1" {
		t.Fatalf("existing env key lost: %q, %v", v, ok)
	}

	// Non-string JSON value under env is detected by HasEnv/EnvRaw, returns
	// ok=false from Env, and is not overwritten by SetEnvDefault.
	numPath := filepath.Join(t.TempDir(), "num.json")
	_ = os.WriteFile(numPath, []byte(`{"env":{"CLAUDE_CODE_AUTO_BACKGROUND_TIMEOUT_MS":5000}}`), 0o644)
	ns, err := Load(numPath)
	if err != nil {
		t.Fatal(err)
	}
	if !ns.HasEnv(AutoBackgroundEnv) {
		t.Fatal("HasEnv = false for numeric value")
	}
	if raw, ok := ns.EnvRaw(AutoBackgroundEnv); !ok || string(raw) != "5000" {
		t.Fatalf("EnvRaw = %q, %v", string(raw), ok)
	}
	if _, ok := ns.Env(AutoBackgroundEnv); ok {
		t.Fatal("Env returned ok for non-string JSON number")
	}
	if ns.SetEnvDefault(AutoBackgroundEnv, AutoBackgroundTimeoutMS) {
		t.Fatal("SetEnvDefault overwrote non-string user value")
	}

	// Non-object env is rejected on Load; null env is accepted.
	bad := filepath.Join(t.TempDir(), "bad.json")
	_ = os.WriteFile(bad, []byte(`{"env":["x"]}`), 0o644)
	if _, err := Load(bad); err == nil {
		t.Error("expected error for non-object env")
	}
	nullEnv := filepath.Join(t.TempDir(), "null.json")
	_ = os.WriteFile(nullEnv, []byte(`{"env":null}`), 0o644)
	if _, err := Load(nullEnv); err != nil {
		t.Errorf("null env rejected: %v", err)
	}
}

func TestTrustConfigPath(t *testing.T) {
	if got := TrustConfigPath(env(nil), "/h"); got != "/h/.claude.json" {
		t.Fatalf("TrustConfigPath = %q", got)
	}
	if got := TrustConfigPath(env(map[string]string{"CLAUDE_CONFIG_DIR": "/alt"}), "/h"); got != "/alt/.claude.json" {
		t.Fatalf("TrustConfigPath with CLAUDE_CONFIG_DIR = %q", got)
	}
}

func TestSetEnabledPluginAndDisableLegacyPlugins(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "settings.json")
	orig := `{
  "env": {
    "KEEP": "1"
  },
  "hooks": {
    "SessionStart": []
  },
  "enabledPlugins": {
    "spindle@spindle": true,
    "superpowers@claude-plugins-official": true,
    "superpowers-custom@local": true,
    "other@mkt": true
  },
  "statusLine": {
    "type": "command",
    "command": "my-line"
  }
}
`
	if err := os.WriteFile(path, []byte(orig), 0o644); err != nil {
		t.Fatal(err)
	}
	disabled, err := DisableLegacyPlugins(path)
	if err != nil {
		t.Fatal(err)
	}
	wantDisabled := []string{"superpowers-custom@local", "superpowers@claude-plugins-official"}
	if !reflect.DeepEqual(disabled, wantDisabled) {
		t.Fatalf("disabled = %v, want %v", disabled, wantDisabled)
	}
	s, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	ep := s.EnabledPlugins()
	if !ep["spindle@spindle"] || !ep["other@mkt"] || ep["superpowers@claude-plugins-official"] || ep["superpowers-custom@local"] {
		t.Fatalf("unexpected enabledPlugins: %+v", ep)
	}
	if v, ok := s.Env("KEEP"); !ok || v != "1" {
		t.Fatalf("env lost: %q, %v", v, ok)
	}
	if _, cmd, ok := s.StatusLine(); !ok || cmd != "my-line" {
		t.Fatalf("statusLine lost: %q, %v", cmd, ok)
	}
	raw, _ := os.ReadFile(path)
	if !strings.Contains(string(raw), `"hooks"`) {
		t.Fatalf("hooks lost:\n%s", raw)
	}

	// Second call is a no-op with zero write.
	fi1, _ := os.Stat(path)
	disabled2, err := DisableLegacyPlugins(path)
	if err != nil || len(disabled2) != 0 {
		t.Fatalf("second DisableLegacyPlugins = %v, %v", disabled2, err)
	}
	fi2, _ := os.Stat(path)
	if !fi1.ModTime().Equal(fi2.ModTime()) {
		t.Errorf("second DisableLegacyPlugins modified file unnecessarily")
	}

	// Missing file returns nil, nil without creating anything.
	missing := filepath.Join(dir, "missing.json")
	if d, err := DisableLegacyPlugins(missing); err != nil || len(d) != 0 {
		t.Fatalf("missing file: %v, %v", d, err)
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatalf("missing file was created")
	}
}

func TestEffectiveLegacyEnabledAndDisableForRepo(t *testing.T) {
	home := t.TempDir()
	repo := t.TempDir()
	userPath := filepath.Join(home, ".claude", "settings.json")
	repoPath := filepath.Join(repo, ".claude", "settings.json")
	localPath := filepath.Join(repo, ".claude", "settings.local.json")

	// Fast no-op when nothing is enabled: does NOT create .claude/ in repo.
	disabled, err := DisableLegacyPluginsForRepo(repo, userPath)
	if err != nil || len(disabled) != 0 {
		t.Fatalf("empty no-op: %v, %v", disabled, err)
	}
	if _, err := os.Stat(filepath.Join(repo, ".claude")); !os.IsNotExist(err) {
		t.Fatalf("expected .claude dir not to be created on no-op")
	}

	// User enables official superpowers, repo settings enables custom superpowers.
	writeFile(t, userPath, `{"enabledPlugins":{"superpowers@official":true,"other@x":true}}`)
	writeFile(t, repoPath, `{"enabledPlugins":{"superpowers-custom@custom":true}}`)
	writeFile(t, localPath, `{"env":{"MY_FLAG":"keep"}}`)

	eff := EffectiveLegacyEnabled(repo, userPath)
	wantEff := []LegacyFinding{
		{Key: "superpowers-custom@custom", Path: repoPath},
		{Key: "superpowers@official", Path: userPath},
	}
	if !reflect.DeepEqual(eff, wantEff) {
		t.Fatalf("EffectiveLegacyEnabled = %+v, want %+v", eff, wantEff)
	}

	disabled, err = DisableLegacyPluginsForRepo(repo, userPath)
	if err != nil {
		t.Fatal(err)
	}
	wantKeys := []string{"superpowers-custom@custom", "superpowers@official"}
	if !reflect.DeepEqual(disabled, wantKeys) {
		t.Fatalf("DisableLegacyPluginsForRepo = %v, want %v", disabled, wantKeys)
	}

	// User settings and repo settings.json MUST remain untouched!
	us, _ := Load(userPath)
	if !us.EnabledPlugins()["superpowers@official"] {
		t.Errorf("user settings was modified!")
	}
	rs, _ := Load(repoPath)
	if !rs.EnabledPlugins()["superpowers-custom@custom"] {
		t.Errorf("repo settings.json was modified!")
	}

	// Repo settings.local.json has both disabled and preserves env.
	ls, err := Load(localPath)
	if err != nil {
		t.Fatal(err)
	}
	lep := ls.EnabledPlugins()
	if lep["superpowers@official"] || lep["superpowers-custom@custom"] {
		t.Fatalf("local overrides not false: %+v", lep)
	}
	if _, ok := lep["superpowers@official"]; !ok {
		t.Errorf("superpowers@official key missing from settings.local.json")
	}
	if _, ok := lep["superpowers-custom@custom"]; !ok {
		t.Errorf("superpowers-custom@custom key missing from settings.local.json")
	}
	if v, ok := ls.Env("MY_FLAG"); !ok || v != "keep" {
		t.Errorf("existing env in settings.local.json lost: %q, %v", v, ok)
	}

	// EffectiveLegacyEnabled is now empty!
	if eff2 := EffectiveLegacyEnabled(repo, userPath); len(eff2) != 0 {
		t.Fatalf("EffectiveLegacyEnabled after disable = %+v, want empty", eff2)
	}

	// Second DisableLegacyPluginsForRepo is a fast no-op.
	fi1, _ := os.Stat(localPath)
	if d2, err := DisableLegacyPluginsForRepo(repo, userPath); err != nil || len(d2) != 0 {
		t.Fatalf("second DisableLegacyPluginsForRepo = %v, %v", d2, err)
	}
	fi2, _ := os.Stat(localPath)
	if !fi1.ModTime().Equal(fi2.ModTime()) {
		t.Errorf("second DisableLegacyPluginsForRepo rewrote settings.local.json")
	}

	// If local re-enables a plugin, EffectiveLegacyEnabled reports localPath as source.
	ls.SetEnabledPlugin("superpowers@official", true)
	if err := ls.Save(); err != nil {
		t.Fatal(err)
	}
	eff3 := EffectiveLegacyEnabled(repo, userPath)
	if len(eff3) != 1 || eff3[0].Key != "superpowers@official" || eff3[0].Path != localPath {
		t.Fatalf("re-enabled local finding = %+v, want key=superpowers@official path=%s", eff3, localPath)
	}
}

func TestHasRepoSpindleHooks(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
		want bool
	}{
		{"empty", `{}`, false},
		{"unrelated hook", `{"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"echo hi"}]}]}}`, false},
		{"substring non-boundary", `{"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"my-spindle hook session-start"}]}]}}`, false},
		{"non-boundary spindle-hook", `{"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"echo not-spindle-hook"}]}]}}`, false},
		{"spindle-hook script", `{"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"./scripts/spindle-hook session-start"}]}]}}`, true},
		{"spindle hook cli", `{"hooks":{"PreToolUse":[{"hooks":[{"type":"command","command":"spindle hook --format claude pre-tool-use"}]}]}}`, true},
		{"single-quoted binary path", `{"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"'/usr/local/bin/spindle' hook --format claude session-start"}]}]}}`, true},
		{"double-quoted binary path", `{"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"\"/opt/my dir/spindle\" hook session-start"}]}]}}`, true},
		{"windows quoted exe path", `{"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"\"C:\\tools\\spindle.exe\" hook session-start"}]}]}}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "settings.json")
			writeFile(t, p, tc.body)
			s, err := Load(p)
			if err != nil {
				t.Fatal(err)
			}
			if got := s.HasRepoSpindleHooks(); got != tc.want {
				t.Errorf("HasRepoSpindleHooks() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestDisableLegacyPluginsPreserves0600AndRefusesMalformedJSON(t *testing.T) {
	dir := t.TempDir()
	userPath := filepath.Join(dir, "user-settings.json")
	if err := os.WriteFile(userPath, []byte(`{"enabledPlugins":{"superpowers@official":true}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if d, err := DisableLegacyPlugins(userPath); err != nil || len(d) != 1 {
		t.Fatalf("DisableLegacyPlugins = %v, %v", d, err)
	}
	if fi, err := os.Stat(userPath); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("DisableLegacyPlugins mode = %v, err=%v; want 0600", fi.Mode().Perm(), err)
	}

	// Malformed JSON in DisableLegacyPlugins returns error without overwriting.
	badUser := filepath.Join(dir, "bad-user.json")
	if err := os.WriteFile(badUser, []byte("{not-json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := DisableLegacyPlugins(badUser); err == nil {
		t.Fatal("expected error for malformed JSON in DisableLegacyPlugins")
	}
	if b, _ := os.ReadFile(badUser); string(b) != "{not-json" {
		t.Fatalf("malformed user settings overwritten: %q", string(b))
	}

	// DisableLegacyPluginsForRepo preserves 0600 on existing settings.local.json.
	repo := t.TempDir()
	userEnabled := filepath.Join(dir, "user-enabled.json")
	writeFile(t, userEnabled, `{"enabledPlugins":{"superpowers@official":true}}`)
	localPath := filepath.Join(repo, ".claude", "settings.local.json")
	if err := os.MkdirAll(filepath.Dir(localPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(localPath, []byte(`{"env":{"SECRET":"1"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if d, err := DisableLegacyPluginsForRepo(repo, userEnabled); err != nil || len(d) != 1 {
		t.Fatalf("DisableLegacyPluginsForRepo = %v, %v", d, err)
	}
	if fi, err := os.Stat(localPath); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("settings.local.json mode = %v, err=%v; want 0600", fi.Mode().Perm(), err)
	}

	// Malformed JSON in settings.local.json returns error without clobbering.
	badRepo := t.TempDir()
	badLocal := filepath.Join(badRepo, ".claude", "settings.local.json")
	writeFile(t, badLocal, "{broken")
	if _, err := DisableLegacyPluginsForRepo(badRepo, userEnabled); err == nil {
		t.Fatal("expected error for malformed settings.local.json")
	}
	if b, _ := os.ReadFile(badLocal); string(b) != "{broken" {
		t.Fatalf("malformed settings.local.json overwritten: %q", string(b))
	}
}
