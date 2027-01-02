package initcmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/dispatch"
	"github.com/stanlrt/spindle/internal/testutil"
)

func initEmptyGitRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	testutil.RunGit(t, dir, "init", "-q", "-b", "main")
	return dir
}

func TestDetectStackAndLockfiles(t *testing.T) {
	cases := []struct {
		name          string
		files         []string
		wantLockfiles []string
		wantGate      string
	}{
		{
			name:          "go repo",
			files:         []string{"go.mod", "go.sum"},
			wantLockfiles: []string{"go.sum"},
			wantGate:      "go test ./...",
		},
		{
			name:          "bun repo",
			files:         []string{"package.json", "bun.lock"},
			wantLockfiles: []string{"bun.lock"},
			wantGate:      "bun test",
		},
		{
			name:          "pnpm repo",
			files:         []string{"package.json", "pnpm-lock.yaml"},
			wantLockfiles: []string{"pnpm-lock.yaml"},
			wantGate:      "pnpm test",
		},
		{
			name:          "yarn repo",
			files:         []string{"package.json", "yarn.lock"},
			wantLockfiles: []string{"yarn.lock"},
			wantGate:      "yarn test",
		},
		{
			name:          "npm repo",
			files:         []string{"package.json", "package-lock.json"},
			wantLockfiles: []string{"package-lock.json"},
			wantGate:      "npm test",
		},
		{
			name:          "rust repo",
			files:         []string{"Cargo.toml", "Cargo.lock"},
			wantLockfiles: []string{"Cargo.lock"},
			wantGate:      "cargo test",
		},
		{
			name:          "uv python repo",
			files:         []string{"pyproject.toml", "uv.lock"},
			wantLockfiles: []string{"uv.lock"},
			wantGate:      "uv run pytest",
		},
		{
			name:          "poetry python repo",
			files:         []string{"pyproject.toml", "poetry.lock"},
			wantLockfiles: []string{"poetry.lock"},
			wantGate:      "poetry run pytest",
		},
		{
			name:          "plain python repo",
			files:         []string{"pyproject.toml"},
			wantLockfiles: nil,
			wantGate:      "pytest",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			for _, f := range tc.files {
				if err := os.WriteFile(filepath.Join(dir, f), []byte(""), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			got := DetectStack(dir)
			if !slices.Equal(got.Lockfiles, tc.wantLockfiles) {
				t.Fatalf("Lockfiles = %v, want %v", got.Lockfiles, tc.wantLockfiles)
			}
			if got.FullGate != tc.wantGate {
				t.Fatalf("FullGate = %q, want %q", got.FullGate, tc.wantGate)
			}
		})
	}
}

func TestRenderControlTOMLValidAndModelAgnostic(t *testing.T) {
	rendered := RenderControlTOML(StackInfo{
		Lockfiles: []string{"go.sum", "bun.lock"},
		FullGate:  "go test ./... && bun test",
	})

	ctrl, err := dispatch.ParseControl([]byte(rendered))
	if err != nil {
		t.Fatalf("ParseControl failed: %v\n%s", err, rendered)
	}
	if ctrl.MaxTasksSet {
		t.Fatalf("generated .spindle.toml must not hardcode max_tasks:\n%s", rendered)
	}
	if ctrl.ProfileSet {
		t.Fatalf("generated .spindle.toml must not hardcode default profile:\n%s", rendered)
	}
	if ctrl.Review.CrossVendor != dispatch.CrossVendorPrefer || ctrl.Review.ShardLines != 3000 {
		t.Fatalf("unexpected review config: %+v", ctrl.Review)
	}
	if ctrl.Gates.Full != "go test ./... && bun test" {
		t.Fatalf("gates.full = %q", ctrl.Gates.Full)
	}
	if !slices.Equal(ctrl.Shared, []string{"go.sum", "bun.lock"}) {
		t.Fatalf("shared = %v", ctrl.Shared)
	}
	for _, name := range []string{"claude", "codex", "agy"} {
		p, ok := ctrl.Profiles[name]
		if !ok {
			t.Fatalf("missing profile %q", name)
		}
		if p.Model != "" {
			t.Fatalf("profile %q hardcoded model %q", name, p.Model)
		}
	}
	for _, m := range testutil.BannedNames.FindAllString(rendered, -1) {
		if !slices.Contains([]string{"claude", "codex", "go test"}, strings.ToLower(m)) {
			t.Fatalf("unexpected banned name %q in rendered TOML", m)
		}
	}
}

func TestRunFreshInitDryRunAndIdempotency(t *testing.T) {
	repo := initEmptyGitRepo(t)
	if err := os.WriteFile(filepath.Join(repo, "go.mod"), []byte("module example.com/x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "go.sum"), []byte(""), 0o644); err != nil {
		t.Fatal(err)
	}

	var userCalls int
	var lastDry, lastYes bool
	userSetup := func(_ context.Context, _ string, dryRun, yes bool, stdout, _ io.Writer) error {
		userCalls++
		lastDry, lastYes = dryRun, yes
		_, _ = io.WriteString(stdout, "user setup ok\n")
		return nil
	}

	// 1. Dry-run touches nothing on disk and forwards dryRun=true to UserSetup.
	var out bytes.Buffer
	if _, err := Run(context.Background(), Env{Dir: repo, Out: &out, UserSetup: userSetup}, Options{DryRun: true, Yes: true}); err != nil {
		t.Fatal(err)
	}
	if userCalls != 1 || !lastDry || !lastYes {
		t.Fatalf("dry-run userSetup: calls=%d dry=%v yes=%v", userCalls, lastDry, lastYes)
	}
	for _, rel := range []string{".spindle.toml", ".claude/settings.json", ".agents/hooks.json", ".codex/hooks.json", ".gitignore"} {
		if _, err := os.Stat(filepath.Join(repo, rel)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("dry-run created %s", rel)
		}
	}

	// 2. Real run with --no-user creates all repo files without calling UserSetup.
	out.Reset()
	userCalls = 0
	if _, err := Run(context.Background(), Env{Dir: repo, Out: &out, UserSetup: userSetup}, Options{NoUser: true}); err != nil {
		t.Fatal(err)
	}
	if userCalls != 0 {
		t.Fatalf("--no-user called UserSetup %d times", userCalls)
	}
	if !strings.Contains(out.String(), "Next steps:") {
		t.Fatalf("missing Next steps in output:\n%s", out.String())
	}
	for _, rel := range []string{".spindle.toml", ".claude/settings.json", ".agents/hooks.json", ".codex/hooks.json", ".gitignore"} {
		if _, err := os.Stat(filepath.Join(repo, rel)); err != nil {
			t.Fatalf("missing %s after init: %v", rel, err)
		}
	}

	// Verify .claude/settings.json does NOT inject statusLine (left to user-level spindle install).
	rawClaude, _ := os.ReadFile(filepath.Join(repo, ".claude", "settings.json"))
	var freshClaude map[string]any
	if err := json.Unmarshal(rawClaude, &freshClaude); err != nil {
		t.Fatal(err)
	}
	if _, hasSL := freshClaude["statusLine"]; hasSL {
		t.Fatalf("repo .claude/settings.json must not inject statusLine: %v", freshClaude["statusLine"])
	}

	// Verify .gitignore contains .spindle/.
	gi, _ := os.ReadFile(filepath.Join(repo, ".gitignore"))
	if !strings.Contains(string(gi), ".spindle/") {
		t.Fatalf(".gitignore missing .spindle/: %q", string(gi))
	}

	// 3. 2nd run is a zero-write no-op on repo files.
	past := time.Now().Add(-2 * time.Hour).Truncate(time.Second)
	files := []string{".spindle.toml", ".claude/settings.json", ".agents/hooks.json", ".codex/hooks.json", ".gitignore"}
	for _, rel := range files {
		_ = os.Chtimes(filepath.Join(repo, rel), past, past)
	}
	out.Reset()
	if _, err := Run(context.Background(), Env{Dir: repo, Out: &out, UserSetup: userSetup}, Options{Yes: true}); err != nil {
		t.Fatal(err)
	}
	if userCalls != 1 || lastDry || !lastYes {
		t.Fatalf("2nd run userSetup: calls=%d dry=%v yes=%v", userCalls, lastDry, lastYes)
	}
	for _, rel := range files {
		fi, _ := os.Stat(filepath.Join(repo, rel))
		if !fi.ModTime().Equal(past) {
			t.Fatalf("2nd run rewrote %s", rel)
		}
	}
}

func TestInitPreservesExistingFilesAndUserHooks(t *testing.T) {
	repo := initEmptyGitRepo(t)

	// Existing .spindle.toml must NEVER be overwritten.
	customTOML := "# custom\nmerge = \"ask\"\n"
	if err := os.WriteFile(filepath.Join(repo, ".spindle.toml"), []byte(customTOML), 0o644); err != nil {
		t.Fatal(err)
	}

	// Existing .claude/settings.json with user hook, custom statusLine, and enabled legacy plugin.
	claudePath := filepath.Join(repo, ".claude", "settings.json")
	if err := os.MkdirAll(filepath.Dir(claudePath), 0o755); err != nil {
		t.Fatal(err)
	}
	claudeInit := `{
  "customKey": "keep-me",
  "statusLine": {"type": "command", "command": "my-custom-status"},
  "enabledPlugins": {
    "superpowers@team": true,
    "superpowers-custom@local": true,
    "keep-plugin@x": true
  },
  "hooks": {
    "PreToolUse": [
      {"matcher": "Bash", "hooks": [{"type": "command", "command": "my-linter"}]}
    ]
  }
}`
	if err := os.WriteFile(claudePath, []byte(claudeInit), 0o644); err != nil {
		t.Fatal(err)
	}

	// Existing .agents/hooks.json with another namespace.
	agentsPath := filepath.Join(repo, ".agents", "hooks.json")
	if err := os.MkdirAll(filepath.Dir(agentsPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(agentsPath, []byte(`{"other-tool":{"Stop":[{"type":"command","command":"echo other"}]}}`), 0o644); err != nil {
		t.Fatal(err)
	}

	// Existing .codex/hooks.json with a user Stop hook.
	codexPath := filepath.Join(repo, ".codex", "hooks.json")
	if err := os.MkdirAll(filepath.Dir(codexPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(codexPath, []byte(`{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"my-codex-stop"}]}]}}`), 0o644); err != nil {
		t.Fatal(err)
	}

	// Existing .gitignore without trailing newline.
	if err := os.WriteFile(filepath.Join(repo, ".gitignore"), []byte("node_modules/"), 0o644); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	if _, err := Run(context.Background(), Env{Dir: repo, Out: &out}, Options{NoUser: true}); err != nil {
		t.Fatal(err)
	}

	// 1. .spindle.toml untouched.
	gotTOML, _ := os.ReadFile(filepath.Join(repo, ".spindle.toml"))
	if string(gotTOML) != customTOML {
		t.Fatalf(".spindle.toml was overwritten: %q", string(gotTOML))
	}

	// 2. .claude/settings.json preserved customKey, custom statusLine, custom PreToolUse hook, and disabled legacy plugins.
	rawClaude, _ := os.ReadFile(claudePath)
	var cDoc map[string]any
	if err := json.Unmarshal(rawClaude, &cDoc); err != nil {
		t.Fatal(err)
	}
	if cDoc["customKey"] != "keep-me" {
		t.Fatalf("customKey lost: %v", cDoc)
	}
	if sl := cDoc["statusLine"].(map[string]any); sl["command"] != "my-custom-status" {
		t.Fatalf("custom statusLine clobbered: %v", sl)
	}
	ep := cDoc["enabledPlugins"].(map[string]any)
	if ep["superpowers@team"] != false || ep["superpowers-custom@local"] != false || ep["keep-plugin@x"] != true {
		t.Fatalf("enabledPlugins unexpected: %v", ep)
	}
	preHooks := cDoc["hooks"].(map[string]any)["PreToolUse"].([]any)
	if len(preHooks) != 2 {
		t.Fatalf("expected user + spindle PreToolUse hooks (2), got %d: %v", len(preHooks), preHooks)
	}

	// 3. .agents/hooks.json kept other-tool AND added spindle.
	rawAgents, _ := os.ReadFile(agentsPath)
	var aDoc map[string]any
	_ = json.Unmarshal(rawAgents, &aDoc)
	if _, ok := aDoc["other-tool"]; !ok {
		t.Fatalf("other-tool lost in .agents/hooks.json: %v", aDoc)
	}
	if _, ok := aDoc["spindle"]; !ok {
		t.Fatalf("spindle missing in .agents/hooks.json: %v", aDoc)
	}

	// 4. .codex/hooks.json kept my-codex-stop AND appended spindle stop hook.
	rawCodex, _ := os.ReadFile(codexPath)
	var xDoc map[string]any
	_ = json.Unmarshal(rawCodex, &xDoc)
	stopHooks := xDoc["hooks"].(map[string]any)["Stop"].([]any)
	if len(stopHooks) != 2 {
		t.Fatalf("expected user + spindle Stop hooks (2), got %d: %v", len(stopHooks), stopHooks)
	}

	// 5. .gitignore cleanly appended .spindle/ on a new line.
	gi, _ := os.ReadFile(filepath.Join(repo, ".gitignore"))
	if string(gi) != "node_modules/\n.spindle/\n" {
		t.Fatalf(".gitignore = %q", string(gi))
	}
}

func TestInitEdgeCasesMalformedJSONOutsideGitAndCommandFlags(t *testing.T) {
	// 1. Outside a git repository -> returns error.
	if _, err := Run(context.Background(), Env{Dir: t.TempDir()}, Options{NoUser: true}); err == nil {
		t.Fatal("expected error outside git repository")
	}

	// 2. Malformed JSON in each hook/settings file fails cleanly without writing.
	for _, rel := range []string{".claude/settings.json", ".agents/hooks.json", ".codex/hooks.json"} {
		t.Run("malformed "+rel, func(t *testing.T) {
			repo := initEmptyGitRepo(t)
			p := filepath.Join(repo, filepath.FromSlash(rel))
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			bad := "{ invalid json"
			if err := os.WriteFile(p, []byte(bad), 0o644); err != nil {
				t.Fatal(err)
			}
			if _, err := Run(context.Background(), Env{Dir: repo}, Options{NoUser: true}); err == nil {
				t.Fatalf("expected error for malformed %s", rel)
			}
			got, _ := os.ReadFile(p)
			if string(got) != bad {
				t.Fatalf("malformed %s was modified: %q", rel, string(got))
			}
		})
	}

	// 3. matchesSpindleHookCmd matches quoted spindle binary paths and enforces token boundaries.
	if !matchesSpindleHookCmd(`'/opt/bin/spindle' hook stop`, "spindle hook stop", "stop") {
		t.Fatal("expected quoted spindle path to match")
	}
	if !matchesSpindleHookCmd(`"/usr/local/bin/spindle" hook --format agy pre-tool-use`, "spindle hook --format agy pre-tool-use", "pre-tool-use") {
		t.Fatal("expected double-quoted spindle path to match")
	}
	if matchesSpindleHookCmd(`spindle hook agent-stop`, "spindle hook stop", "stop") {
		t.Fatal("agent-stop must not match stop")
	}

	// 4. InitCommand flag validation.
	repo := initEmptyGitRepo(t)
	t.Chdir(repo)
	var calledUser bool
	cmd := InitCommand(func(_ context.Context, _ string, _, _ bool, _, _ io.Writer) error {
		calledUser = true
		return nil
	})
	var out, errb bytes.Buffer
	if code := cmd.Run(context.Background(), []string{"--bogus"}, &out, &errb); code != 2 {
		t.Fatalf("unknown flag code=%d, want 2", code)
	}
	if code := cmd.Run(context.Background(), []string{"extra-arg"}, &out, &errb); code != 2 {
		t.Fatalf("unexpected arg code=%d, want 2", code)
	}
	if code := cmd.Run(context.Background(), []string{"--dry-run", "--no-user"}, &out, &errb); code != 0 || calledUser {
		t.Fatalf("--dry-run --no-user: code=%d calledUser=%v stderr=%q", code, calledUser, errb.String())
	}
	if code := cmd.Run(context.Background(), []string{"--yes"}, &out, &errb); code != 0 || !calledUser {
		t.Fatalf("--yes: code=%d calledUser=%v stderr=%q", code, calledUser, errb.String())
	}
}

func TestInitShareTelemetryFlag(t *testing.T) {
	// 1. Default init writes [telemetry] share = false with opt-in comment.
	repoDefault := initEmptyGitRepo(t)
	if _, err := Run(context.Background(), Env{Dir: repoDefault}, Options{NoUser: true}); err != nil {
		t.Fatal(err)
	}
	rawDefault, err := os.ReadFile(filepath.Join(repoDefault, ".spindle.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rawDefault), "[telemetry]") || !strings.Contains(string(rawDefault), "share = false") {
		t.Fatalf("default .spindle.toml missing [telemetry] share = false:\n%s", rawDefault)
	}
	if !strings.Contains(strings.ToLower(string(rawDefault)), "opt-in") || !strings.Contains(strings.ToLower(string(rawDefault)), "anonymized") {
		t.Fatalf("default .spindle.toml missing opt-in anonymized comment:\n%s", rawDefault)
	}
	ctrlDefault, err := dispatch.ParseControl(rawDefault)
	if err != nil {
		t.Fatalf("ParseControl(default): %v", err)
	}
	if ctrlDefault.Telemetry.Share {
		t.Fatalf("default init parsed Telemetry.Share = true, want false")
	}

	// 2. CLI --share-telemetry writes [telemetry] share = true.
	repoOptIn := initEmptyGitRepo(t)
	t.Chdir(repoOptIn)
	cmd := InitCommand(nil)
	var out, errb bytes.Buffer
	if code := cmd.Run(context.Background(), []string{"--no-user", "--share-telemetry"}, &out, &errb); code != 0 {
		t.Fatalf("init --share-telemetry: code=%d stderr=%q", code, errb.String())
	}
	rawOptIn, err := os.ReadFile(filepath.Join(repoOptIn, ".spindle.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rawOptIn), "[telemetry]") || !strings.Contains(string(rawOptIn), "share = true") {
		t.Fatalf("--share-telemetry .spindle.toml missing [telemetry] share = true:\n%s", rawOptIn)
	}
	ctrlOptIn, err := dispatch.ParseControl(rawOptIn)
	if err != nil {
		t.Fatalf("ParseControl(opt-in): %v", err)
	}
	if !ctrlOptIn.Telemetry.Share {
		t.Fatalf("--share-telemetry init parsed Telemetry.Share = false, want true")
	}
}
