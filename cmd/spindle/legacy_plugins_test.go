package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/cli"
	agyplugins "github.com/stanlrt/spindle/internal/harness/agy"
	"github.com/stanlrt/spindle/internal/harness/claudecode"
	"github.com/stanlrt/spindle/internal/testutil"
)

func TestClaudeSessionStartHookDisablesLegacyPluginsForRepo(t *testing.T) {
	home := t.TempDir()
	userSettings := filepath.Join(home, ".claude", "settings.json")
	if err := os.MkdirAll(filepath.Dir(userSettings), 0o755); err != nil {
		t.Fatal(err)
	}
	userBody := `{"enabledPlugins":{"superpowers@official":true,"superpowers-custom@local":true,"other@keep":true}}`
	if err := os.WriteFile(userSettings, []byte(userBody), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", "")

	// Spindle-configured git repo.
	repo := t.TempDir()
	testutil.RunGit(t, repo, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(repo, ".spindle.toml"), []byte("max_tasks = 2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	testutil.RunGit(t, repo, "add", ".spindle.toml")
	testutil.RunGit(t, repo, "-c", "user.name=Test", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false", "commit", "-q", "-m", "init")

	// 1. First invocation disables both plugins in repo settings.local.json (without modifying user settings).
	disabled, err := disableClaudeLegacyPlugins(repo)
	if err != nil {
		t.Fatal(err)
	}
	if len(disabled) != 2 {
		t.Fatalf("disabled = %v, want 2 plugins", disabled)
	}
	us, _ := claudecode.Load(userSettings)
	if len(us.LegacyEnabled()) != 2 {
		t.Fatalf("user settings was modified: %v", us.EnabledPlugins())
	}
	if eff := claudecode.EffectiveLegacyEnabled(repo, userSettings); len(eff) != 0 {
		t.Fatalf("effective legacy plugins remain: %+v", eff)
	}

	// 2. Second invocation is a no-op.
	disabled2, err := disableClaudeLegacyPlugins(repo)
	if err != nil || len(disabled2) != 0 {
		t.Fatalf("second call = %v, %v; want nil, nil", disabled2, err)
	}

	// 3. Unset HOME with explicit CLAUDE_CONFIG_DIR still disables plugins cleanly.
	altCfg := t.TempDir()
	altSettings := filepath.Join(altCfg, "settings.json")
	if err := os.WriteFile(altSettings, []byte(`{"enabledPlugins":{"superpowers@alt":true}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	repo2 := t.TempDir()
	t.Setenv("HOME", "")
	t.Setenv("CLAUDE_CONFIG_DIR", altCfg)
	disabled3, err := disableClaudeLegacyPlugins(repo2)
	if err != nil || len(disabled3) != 1 || disabled3[0] != "superpowers@alt" {
		t.Fatalf("unset HOME + CLAUDE_CONFIG_DIR: disabled=%v err=%v", disabled3, err)
	}
}

func TestDoctorLegacyPluginsFixRegistered(t *testing.T) {
	home := t.TempDir()
	userSettings := filepath.Join(home, ".claude", "settings.json")
	if err := os.MkdirAll(filepath.Dir(userSettings), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(userSettings, []byte(`{"enabledPlugins":{"superpowers@official":true}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, ".claude"))
	t.Chdir(t.TempDir())

	// Inject a fake agy runner so tests never invoke host `agy` or touch ~/.gemini.
	origAgy := agyDoctorRunner
	t.Cleanup(func() { agyDoctorRunner = origAgy })
	var agyDisabled []string
	agyDoctorRunner = func() agyplugins.Runner {
		return func(_ context.Context, args ...string) ([]byte, error) {
			if len(args) >= 2 && args[0] == "plugin" && args[1] == "list" {
				return []byte(`[{"name":"superpowers-custom","enabled":true}]`), nil
			}
			if len(args) >= 3 && args[0] == "plugin" && args[1] == "disable" {
				agyDisabled = append(agyDisabled, args[2])
				return nil, nil
			}
			return nil, nil
		}
	}

	var out, errb bytes.Buffer
	code := cli.Main(context.Background(), []string{"doctor", "--fix", "legacy-plugins"}, &out, &errb)
	if code != 0 {
		t.Fatalf("doctor --fix legacy-plugins exit=%d stdout=%q stderr=%q", code, out.String(), errb.String())
	}
	if !strings.Contains(out.String(), "superpowers@official") || !strings.Contains(out.String(), "disabled superpowers-custom in agy") {
		t.Errorf("stdout = %q, want both Claude and agy disable notices", out.String())
	}
	if len(agyDisabled) != 1 || agyDisabled[0] != "superpowers-custom" {
		t.Errorf("agyDisabled = %v", agyDisabled)
	}
	us, _ := claudecode.Load(userSettings)
	if len(us.LegacyEnabled()) != 0 {
		t.Fatalf("legacy plugin still enabled: %v", us.LegacyEnabled())
	}
}
