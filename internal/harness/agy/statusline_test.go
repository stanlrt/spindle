package agy

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func noLookPath(string) (string, error) { return "", exec.ErrNotFound }
func hasAgyPath(name string) (string, error) {
	if name == CLI {
		return "/usr/local/bin/agy", nil
	}
	return "", exec.ErrNotFound
}

func TestConfigDirRespectsEnvBeforeHome(t *testing.T) {
	custom := filepath.Join(t.TempDir(), "custom-agy")
	got := ConfigDir(func(k string) string {
		if k == AppDataDirEnv {
			return custom
		}
		return ""
	}, "/ignored-home")
	if got != custom {
		t.Fatalf("ConfigDir = %q, want %q", got, custom)
	}
	fallback := ConfigDir(func(string) string { return "" }, "/home/tester")
	want := filepath.Join("/home/tester", ".gemini", "antigravity-cli")
	if fallback != want {
		t.Fatalf("fallback ConfigDir = %q, want %q", fallback, want)
	}
}

func TestStatuslineFastSkipsWhenAgyAbsentAndDirMissing(t *testing.T) {
	home := t.TempDir()
	plan, err := InstallStatusline(StatuslineOptions{
		Getenv:   func(string) string { return "" },
		Home:     home,
		LookPath: noLookPath,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !plan.Skipped || plan.NeedsChange {
		t.Fatalf("expected skipped no-op plan, got %+v", plan)
	}
	if _, err := os.Stat(filepath.Join(home, ".gemini", "antigravity-cli")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected config dir not created, stat err = %v", err)
	}
	check := CheckStatusline(StatuslineOptions{
		Getenv:   func(string) string { return "" },
		Home:     home,
		LookPath: noLookPath,
	})
	if !check.Skipped {
		t.Fatalf("expected CheckStatusline skipped, got %+v", check)
	}
}

func TestStatuslineFreshInstallAndIdempotentNoop(t *testing.T) {
	cfgDir := filepath.Join(t.TempDir(), "agy-data")
	if err := os.MkdirAll(cfgDir, 0o700); err != nil {
		t.Fatal(err)
	}
	settingsPath := filepath.Join(cfgDir, SettingsFileName)
	initial := "{\n  \"theme\": \"dark\",\n  \"nested\": {\n    \"keep\": true\n  }\n}\n"
	if err := os.WriteFile(settingsPath, []byte(initial), 0o600); err != nil {
		t.Fatal(err)
	}

	opts := StatuslineOptions{
		Getenv: func(k string) string {
			if k == AppDataDirEnv {
				return cfgDir
			}
			return ""
		},
		Home:     t.TempDir(),
		LookPath: noLookPath, // config dir exists, so should still configure
	}

	plan, err := InstallStatusline(opts)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Skipped || !plan.NeedsChange {
		t.Fatalf("expected change on fresh install, got %+v", plan)
	}

	// Verify script exists and is 0755.
	scriptPath := filepath.Join(cfgDir, StatuslineScriptName)
	sfi, err := os.Stat(scriptPath)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && sfi.Mode().Perm() != 0o755 {
		t.Fatalf("script mode = %o, want 0755", sfi.Mode().Perm())
	}

	// Verify settings.json is 0600, preserves existing keys, and sets stack_with_default.
	ffi, err := os.Stat(settingsPath)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && ffi.Mode().Perm() != 0o600 {
		t.Fatalf("settings.json mode = %o, want 0600", ffi.Mode().Perm())
	}
	raw, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if doc["theme"] != "dark" {
		t.Fatalf("existing key lost: %v", doc)
	}
	sl, ok := doc["statusLine"].(map[string]any)
	if !ok {
		t.Fatalf("missing statusLine object: %v", doc)
	}
	if sl["command"] != scriptPath {
		t.Fatalf("statusLine.command = %v, want %q", sl["command"], scriptPath)
	}
	if sl["stack_with_default"] != true {
		t.Fatalf("statusLine.stack_with_default = %v, want true", sl["stack_with_default"])
	}
	if _, err := os.Stat(filepath.Join(cfgDir, StatuslineWrappedFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unexpected wrapped file on fresh install: %v", err)
	}

	// Set old mtimes to verify 2nd run does zero writes.
	past := time.Now().Add(-2 * time.Hour).Truncate(time.Second)
	if err := os.Chtimes(settingsPath, past, past); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(scriptPath, past, past); err != nil {
		t.Fatal(err)
	}

	plan2, err := InstallStatusline(opts)
	if err != nil {
		t.Fatal(err)
	}
	if plan2.NeedsChange {
		t.Fatalf("2nd run expected NeedsChange=false, got %+v", plan2)
	}
	ffi2, _ := os.Stat(settingsPath)
	sfi2, _ := os.Stat(scriptPath)
	if !ffi2.ModTime().Equal(past) || !sfi2.ModTime().Equal(past) {
		t.Fatalf("2nd run modified files: settings=%v script=%v want=%v", ffi2.ModTime(), sfi2.ModTime(), past)
	}

	check := CheckStatusline(opts)
	if check.Skipped || !check.Configured {
		t.Fatalf("CheckStatusline = %+v, want Configured=true", check)
	}
}

func TestStatuslineWrapsExistingCommand(t *testing.T) {
	cfgDir := filepath.Join(t.TempDir(), "agy-wrap")
	if err := os.MkdirAll(cfgDir, 0o700); err != nil {
		t.Fatal(err)
	}
	settingsPath := filepath.Join(cfgDir, SettingsFileName)
	initial := `{"statusLine":{"command":"my-custom-bar --color","customFlag":42},"other":"keep"}`
	if err := os.WriteFile(settingsPath, []byte(initial), 0o600); err != nil {
		t.Fatal(err)
	}

	opts := StatuslineOptions{
		Getenv: func(k string) string {
			if k == AppDataDirEnv {
				return cfgDir
			}
			return ""
		},
		LookPath: hasAgyPath,
	}
	plan, err := InstallStatusline(opts)
	if err != nil {
		t.Fatal(err)
	}
	if plan.WrapCommand != "my-custom-bar --color" {
		t.Fatalf("WrapCommand = %q, want %q", plan.WrapCommand, "my-custom-bar --color")
	}

	// Verify wrapped file written and one-time backup created.
	wrappedRaw, err := os.ReadFile(filepath.Join(cfgDir, StatuslineWrappedFile))
	if err != nil {
		t.Fatal(err)
	}
	backupRaw, err := os.ReadFile(settingsPath + ".spindle-backup")
	if err != nil {
		t.Fatalf("expected backup file: %v", err)
	}
	if string(backupRaw) != initial {
		t.Fatalf("backup content = %q, want %q", string(backupRaw), initial)
	}
	var wrappedDoc struct {
		Command string `json:"command"`
	}
	if err := json.Unmarshal(wrappedRaw, &wrappedDoc); err != nil {
		t.Fatal(err)
	}
	if wrappedDoc.Command != "my-custom-bar --color" {
		t.Fatalf("wrapped command = %q", wrappedDoc.Command)
	}

	// Verify settings.json preserves customFlag and did NOT inject stack_with_default.
	raw, _ := os.ReadFile(settingsPath)
	var doc map[string]any
	_ = json.Unmarshal(raw, &doc)
	sl := doc["statusLine"].(map[string]any)
	if sl["customFlag"] != float64(42) {
		t.Fatalf("customFlag lost: %v", sl)
	}
	if _, hasStack := sl["stack_with_default"]; hasStack {
		t.Fatalf("unexpected stack_with_default when prior statusLine existed: %v", sl)
	}
}

func TestStatuslineMatchesQuotedSpindlePathsAsNoop(t *testing.T) {
	cases := []string{
		`'/opt/bin/spindle' statusline`,
		`"/opt/bin/spindle" statusline --wrapped`,
		`spindle statusline`,
		`node '/some/dir/spindle-statusline.cjs'`,
	}
	for _, cmd := range cases {
		t.Run(cmd, func(t *testing.T) {
			cfgDir := t.TempDir()
			settingsPath := filepath.Join(cfgDir, SettingsFileName)
			body, _ := json.Marshal(map[string]any{
				"statusLine": map[string]any{"command": cmd},
			})
			if err := os.WriteFile(settingsPath, body, 0o600); err != nil {
				t.Fatal(err)
			}
			opts := StatuslineOptions{
				Getenv: func(k string) string {
					if k == AppDataDirEnv {
						return cfgDir
					}
					return ""
				},
				LookPath: hasAgyPath,
			}
			plan, err := PlanStatusline(opts)
			if err != nil {
				t.Fatal(err)
			}
			if plan.writeSettings || plan.writeWrapped {
				t.Fatalf("expected no settings/wrapped write for %q, got %+v", cmd, plan)
			}
		})
	}
}

func TestStatuslineRefusesMalformedJSON(t *testing.T) {
	cfgDir := t.TempDir()
	settingsPath := filepath.Join(cfgDir, SettingsFileName)
	bad := "{ not valid json"
	if err := os.WriteFile(settingsPath, []byte(bad), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := InstallStatusline(StatuslineOptions{
		Getenv: func(k string) string {
			if k == AppDataDirEnv {
				return cfgDir
			}
			return ""
		},
		LookPath: hasAgyPath,
	})
	if err == nil {
		t.Fatal("expected error for malformed JSON")
	}
	got, _ := os.ReadFile(settingsPath)
	if string(got) != bad {
		t.Fatalf("malformed file was modified: %q", string(got))
	}
}

func TestStatuslineWrapperScriptExecution(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script test on unix only")
	}
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not on PATH")
	}

	cfgDir := t.TempDir()
	_, err := InstallStatusline(StatuslineOptions{
		Getenv: func(k string) string {
			if k == AppDataDirEnv {
				return cfgDir
			}
			return ""
		},
		LookPath: hasAgyPath,
	})
	if err != nil {
		t.Fatal(err)
	}
	scriptPath := filepath.Join(cfgDir, StatuslineScriptName)

	// Fake spindle binary that prints its arguments.
	fakeBin := filepath.Join(t.TempDir(), "fake-spindle")
	fakeSrc := "#!/bin/sh\necho \"FAKE_SPINDLE:$*\"\n"
	if err := os.WriteFile(fakeBin, []byte(fakeSrc), 0o755); err != nil {
		t.Fatal(err)
	}

	// 1. Inside a Spindle repo (subdir of .spindle.toml), uses SPINDLE_BIN.
	spindleRepo := t.TempDir()
	if err := os.WriteFile(filepath.Join(spindleRepo, ".spindle.toml"), []byte("merge = \"ask\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	subDir := filepath.Join(spindleRepo, "a", "b")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatal(err)
	}

	stdinJSON, _ := json.Marshal(map[string]any{
		"workspace": map[string]any{"current_dir": subDir},
	})
	cmd := exec.Command(scriptPath)
	cmd.Stdin = bytes.NewReader(stdinJSON)
	cmd.Env = append(os.Environ(), "SPINDLE_BIN="+fakeBin)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("wrapper failed: %v", err)
	}
	if got := strings.TrimSpace(string(out)); got != "FAKE_SPINDLE:statusline" {
		t.Fatalf("output = %q, want %q", got, "FAKE_SPINDLE:statusline")
	}

	// 2. With wrapped command configured:
	wrappedPath := filepath.Join(cfgDir, StatuslineWrappedFile)
	if err := os.WriteFile(wrappedPath, []byte(`{"command":"echo WRAPPED_OK"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Inside Spindle repo -> passes --wrap-command to spindle.
	cmd2 := exec.Command(scriptPath)
	cmd2.Stdin = bytes.NewReader(stdinJSON)
	cmd2.Env = append(os.Environ(), "SPINDLE_BIN="+fakeBin)
	out2, err := cmd2.Output()
	if err != nil {
		t.Fatalf("wrapper wrapped failed: %v", err)
	}
	if got := strings.TrimSpace(string(out2)); got != "FAKE_SPINDLE:statusline --wrap-command echo WRAPPED_OK" {
		t.Fatalf("wrapped output = %q", got)
	}

	// 3. Outside Spindle repo -> runs wrapped command directly without calling spindle.
	nonSpindleDir := t.TempDir()
	nonStdin, _ := json.Marshal(map[string]any{"cwd": nonSpindleDir})
	cmd3 := exec.Command(scriptPath)
	cmd3.Stdin = bytes.NewReader(nonStdin)
	cmd3.Env = append(os.Environ(), "SPINDLE_BIN="+fakeBin)
	out3, err := cmd3.Output()
	if err != nil {
		t.Fatalf("non-spindle wrapper failed: %v", err)
	}
	if got := strings.TrimSpace(string(out3)); got != "WRAPPED_OK" {
		t.Fatalf("non-spindle output = %q, want WRAPPED_OK", got)
	}

	// 4. Recursion guard -> exits 0 with empty output.
	cmd4 := exec.Command(scriptPath)
	cmd4.Stdin = bytes.NewReader(stdinJSON)
	cmd4.Env = append(os.Environ(), "SPINDLE_BIN="+fakeBin, "SPINDLE_STATUSLINE_WRAPPER_ACTIVE=1")
	out4, err := cmd4.Output()
	if err != nil {
		t.Fatalf("guard failed: %v", err)
	}
	if len(out4) != 0 {
		t.Fatalf("guard output = %q, want empty", string(out4))
	}

	// 5. Fallback to wrapped command when spindle exits with error (stderr/non-1) or times out.
	failBin := filepath.Join(t.TempDir(), "fail-spindle")
	if err := os.WriteFile(failBin, []byte("#!/bin/sh\necho boom >&2\nexit 2\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd5 := exec.Command(scriptPath)
	cmd5.Stdin = bytes.NewReader(stdinJSON)
	cmd5.Env = append(os.Environ(), "SPINDLE_BIN="+failBin)
	out5, err := cmd5.Output()
	if err != nil {
		t.Fatalf("fallback on error failed: %v", err)
	}
	if got := strings.TrimSpace(string(out5)); got != "WRAPPED_OK" {
		t.Fatalf("fallback output = %q, want WRAPPED_OK", got)
	}

	// 6. When spindle exits 1 with empty stderr (both segments empty), do NOT double-execute wrapped.
	emptyBin := filepath.Join(t.TempDir(), "empty-spindle")
	if err := os.WriteFile(emptyBin, []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd6 := exec.Command(scriptPath)
	cmd6.Stdin = bytes.NewReader(stdinJSON)
	cmd6.Env = append(os.Environ(), "SPINDLE_BIN="+emptyBin)
	out6, err := cmd6.Output()
	if err != nil {
		t.Fatalf("empty exit 1 failed: %v", err)
	}
	if len(out6) != 0 {
		t.Fatalf("empty exit 1 double-executed wrapped: %q", string(out6))
	}
}

func TestStatuslinePathsWithSpacesSingleQuotesAndCustomRefCheck(t *testing.T) {
	cfgDir := filepath.Join(t.TempDir(), "dir with spaces", "o'connor")
	opts := StatuslineOptions{
		Getenv: func(k string) string {
			if k == AppDataDirEnv {
				return cfgDir
			}
			return ""
		},
		LookPath: hasAgyPath,
	}
	plan, err := InstallStatusline(opts)
	if err != nil {
		t.Fatal(err)
	}
	if !plan.NeedsChange {
		t.Fatalf("expected change on fresh install")
	}
	// 2nd run must be idempotent even with spaces and single quotes in path.
	plan2, err := PlanStatusline(opts)
	if err != nil {
		t.Fatal(err)
	}
	if plan2.NeedsChange {
		t.Fatalf("2nd run with spaces/quotes not idempotent: %+v", plan2)
	}
	st := CheckStatusline(opts)
	if !st.Configured {
		t.Fatalf("CheckStatusline with spaces/quotes = %+v, want Configured=true", st)
	}

	// Custom referenced wrapper script path missing should report missing at that custom path.
	customDir := t.TempDir()
	missingScript := filepath.Join(t.TempDir(), "elsewhere", StatuslineScriptName)
	body, _ := json.Marshal(map[string]any{
		"statusLine": map[string]any{"command": formatStatuslineCommand(missingScript)},
	})
	if err := os.WriteFile(filepath.Join(customDir, SettingsFileName), body, 0o600); err != nil {
		t.Fatal(err)
	}
	stMissing := CheckStatusline(StatuslineOptions{
		Getenv: func(k string) string {
			if k == AppDataDirEnv {
				return customDir
			}
			return ""
		},
		LookPath: hasAgyPath,
	})
	if stMissing.Configured || !strings.Contains(stMissing.Detail, missingScript) {
		t.Fatalf("CheckStatusline custom ref = %+v, want missing at %q", stMissing, missingScript)
	}
}
