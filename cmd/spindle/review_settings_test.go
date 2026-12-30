package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/cli"
	"github.com/stanlrt/spindle/internal/testutil"
)

// reviewRepo enters a repository with two commits, whose spindle.toml holds
// config. The user's own config and context cap stay out of the test.
func reviewRepo(t *testing.T, config string) {
	t.Helper()
	repo := testutil.NewRepo(t)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("SPINDLE_CONTEXT_CAP", "")
	testutil.WriteFile(t, filepath.Join(repo, "spindle.toml"), config)
	testutil.WriteFile(t, filepath.Join(repo, "RULES.md"), "CONFIGURED_RULE\n")
	testutil.WriteFile(t, filepath.Join(repo, "AGENTS.md"), "DEFAULT_RULE\n")
	testutil.WriteFile(t, filepath.Join(repo, "f.txt"), "one\n")
	testutil.CommitAll(t, repo, "c1")
	testutil.WriteFile(t, filepath.Join(repo, "f.txt"), "two\n")
	testutil.CommitAll(t, repo, "c2")
	t.Chdir(repo)
}

// runSpindle runs args as the binary does.
func runSpindle(args ...string) (code int, stdout, stderr string) {
	var out, errb bytes.Buffer
	code = cli.Main(context.Background(), args, &out, &errb)
	return code, out.String(), errb.String()
}

func TestReviewCommandsUseTheConfig(t *testing.T) {
	reviewRepo(t, "[review]\ncontext_cap = 37\ninstruction_files = [\"RULES.md\"]\n")

	checkRules := func(text string) {
		t.Helper()
		if !strings.Contains(text, "CONFIGURED_RULE") {
			t.Errorf("no rule from the configured RULES.md:\n%s", text)
		}
		if strings.Contains(text, "DEFAULT_RULE") {
			t.Errorf("a rule from AGENTS.md, which the config leaves out:\n%s", text)
		}
	}

	code, out, stderr := runSpindle("instruction-files", "f.txt")
	if code != 0 {
		t.Fatalf("instruction-files: exit %d, stderr %q", code, stderr)
	}
	checkRules(out)

	code, out, stderr = runSpindle("review-package", "--print-path", "HEAD~1", "HEAD")
	if code != 0 {
		t.Fatalf("review-package: exit %d, stderr %q", code, stderr)
	}
	pkg, err := os.ReadFile(strings.TrimSuffix(out, "\n"))
	if err != nil {
		t.Fatal(err)
	}
	checkRules(string(pkg))
	if !strings.Contains(string(pkg), "(cap: 37 lines per file)") {
		t.Errorf("the package does not use the configured cap of 37:\n%s", pkg)
	}
}

func TestReviewCommandsRefuseABrokenConfig(t *testing.T) {
	reviewRepo(t, "[review\n")
	for _, tt := range []struct {
		args []string
		code int
	}{
		{[]string{"instruction-files", "f.txt"}, 1},
		{[]string{"review-package", "HEAD~1", "HEAD"}, 2},
	} {
		code, out, stderr := runSpindle(tt.args...)
		if code != tt.code {
			t.Errorf("%s: exit %d, want %d", tt.args[0], code, tt.code)
		}
		// The exit code alone does not show the cause: an empty cap also gives 2.
		if !strings.Contains(stderr, "load config: ") || !strings.Contains(stderr, "spindle.toml") {
			t.Errorf("%s: stderr %q does not name the broken config file", tt.args[0], stderr)
		}
		if out != "" {
			t.Errorf("%s: stdout %q, want nothing", tt.args[0], out)
		}
	}
}
