package doctor

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	agyharness "github.com/stanlrt/spindle/internal/harness/agy"
	codexharness "github.com/stanlrt/spindle/internal/harness/codex"
)

func TestAgyAndCodexStatuslineDoctorChecks(t *testing.T) {
	noPath := func(string) (string, error) { return "", exec.ErrNotFound }
	emptyEnv := func(string) string { return "" }

	// 1. Skipped silently when neither binary nor config dir exists.
	home := t.TempDir()
	if got := AgyStatuslineChecks(emptyEnv, home, noPath)(""); len(got) != 0 {
		t.Fatalf("expected no agy findings when absent, got %+v", got)
	}
	if got := CodexStatuslineChecks(emptyEnv, home, noPath)(""); len(got) != 0 {
		t.Fatalf("expected no codex findings when absent, got %+v", got)
	}

	// 2. Emits info finding when config dir exists but not yet configured.
	agyDir := filepath.Join(t.TempDir(), "agy")
	codexDir := filepath.Join(t.TempDir(), "codex")
	if err := os.MkdirAll(agyDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(codexDir, 0o700); err != nil {
		t.Fatal(err)
	}
	env := func(k string) string {
		switch k {
		case agyharness.AppDataDirEnv:
			return agyDir
		case codexharness.CodexHomeEnv:
			return codexDir
		default:
			return ""
		}
	}

	agyInfo := AgyStatuslineChecks(env, home, noPath)("")
	if len(agyInfo) != 1 || agyInfo[0].Warn || !agyInfo[0].Info || !strings.Contains(agyInfo[0].Text, "spindle install") {
		t.Fatalf("agy unconfigured findings = %+v, want single info", agyInfo)
	}
	codexInfo := CodexStatuslineChecks(env, home, noPath)("")
	if len(codexInfo) != 1 || codexInfo[0].Warn || !codexInfo[0].Info || !strings.Contains(codexInfo[0].Text, "spindle install") {
		t.Fatalf("codex unconfigured findings = %+v, want single info", codexInfo)
	}

	// 3. After installing both, doctor reports ok findings.
	if _, err := agyharness.InstallStatusline(agyharness.StatuslineOptions{Getenv: env, Home: home, LookPath: noPath}); err != nil {
		t.Fatal(err)
	}
	if _, err := codexharness.InstallStatusline(codexharness.StatuslineOptions{Getenv: env, Home: home, LookPath: noPath}); err != nil {
		t.Fatal(err)
	}

	agyOK := AgyStatuslineChecks(env, home, noPath)("")
	if len(agyOK) != 1 || agyOK[0].Warn || agyOK[0].Info || !strings.Contains(agyOK[0].Text, "agy statusline configured") {
		t.Fatalf("agy configured findings = %+v, want single ok", agyOK)
	}
	codexOK := CodexStatuslineChecks(env, home, noPath)("")
	if len(codexOK) != 1 || codexOK[0].Warn || codexOK[0].Info || !strings.Contains(codexOK[0].Text, "codex statusline configured") {
		t.Fatalf("codex configured findings = %+v, want single ok", codexOK)
	}
}
