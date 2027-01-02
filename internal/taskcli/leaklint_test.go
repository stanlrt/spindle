package taskcli

import (
	"bytes"
	"context"
	"errors"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/dispatch"
	"github.com/stanlrt/spindle/internal/testutil"
)

func runHereWithOpts(t *testing.T, opts []CommandOption, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errs bytes.Buffer
	options := func() dispatch.Options { return dispatch.Options{Now: time.Now, Limits: dispatch.DefaultLimits()} }
	for _, c := range Commands(options, opts...) {
		if c.Name == args[0] {
			code := c.Run(context.Background(), args[1:], &out, &errs)
			return code, out.String(), errs.String()
		}
	}
	t.Fatalf("no command %s", args[0])
	return 0, "", ""
}

func setupLeakLintRepo(t *testing.T, controlTOML string) (repo, draft string) {
	t.Helper()
	remote := t.TempDir()
	testutil.RunGit(t, remote, "init", "-q", "--bare", "-b", "main")

	repo = initNudgeRepo(t)
	testutil.RunGit(t, repo, "config", "user.name", "Test User")
	testutil.RunGit(t, repo, "config", "user.email", "test@example.com")
	testutil.RunGit(t, repo, "remote", "add", "origin", remote)
	writeTestFile(t, filepath.Join(repo, ".spindle.toml"), controlTOML)
	testutil.RunGit(t, repo, "add", ".spindle.toml")
	testutil.RunGit(t, repo, "commit", "-q", "-m", "add control")
	testutil.RunGit(t, repo, "push", "-q", "-u", "origin", "main")
	testutil.RunGit(t, repo, "remote", "set-head", "origin", "--auto")

	draft = filepath.Join(t.TempDir(), "sample-task")
	writeTestFile(t, filepath.Join(draft, "task.toml"), "title = \"Sample\"\ntouches = [\"a.txt\"]\n\n[[accept]]\nrule = \"works\"\nquestion = \"did it work?\"\ndeliverable = true\n")
	writeTestFile(t, filepath.Join(draft, "spec.md"), "# Sample\n\n## Decisions\n\n- Keep it clean.\n")
	return repo, draft
}

func TestLeakLintCleanDraftPassesAndSetsRepoRootDir(t *testing.T) {
	repo, draft := setupLeakLintRepo(t, "max_tasks = 2\n")
	t.Chdir(repo)

	var (
		gotDir  string
		gotBin  string
		gotArgs []string
		calls   int
	)
	runner := LeakLintRunner{
		LookPath: func(file string) (string, error) {
			if file != "leak-lint" {
				t.Errorf("LookPath(%q), want leak-lint", file)
			}
			return "/usr/local/bin/leak-lint", nil
		},
		Run: func(_ context.Context, dir, bin string, args []string) ([]byte, error) {
			calls++
			gotDir = dir
			gotBin = bin
			gotArgs = append([]string(nil), args...)
			return nil, nil
		},
	}

	// Verify --check invokes leak-lint and succeeds.
	code, stdout, stderr := runHereWithOpts(t, []CommandOption{WithLeakLintRunner(runner)}, "task", "add", "--check", draft)
	if code != ok {
		t.Fatalf("task add --check: exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if calls != 1 {
		t.Fatalf("leak-lint calls = %d, want 1", calls)
	}
	wantRepo, _ := filepath.EvalSymlinks(repo)
	gotDirEval, _ := filepath.EvalSymlinks(gotDir)
	if gotDirEval != wantRepo {
		t.Errorf("Dir = %q, want %q", gotDir, repo)
	}
	if gotBin != "/usr/local/bin/leak-lint" {
		t.Errorf("bin = %q, want /usr/local/bin/leak-lint", gotBin)
	}
	wantArgs := []string{"scan", draft}
	if !reflect.DeepEqual(gotArgs, wantArgs) {
		t.Errorf("args = %v, want %v", gotArgs, wantArgs)
	}

	// Verify actual push invokes leak-lint and commits to trunk.
	code, stdout, stderr = runHereWithOpts(t, []CommandOption{WithLeakLintRunner(runner)}, "task", "add", draft)
	if code != ok || !strings.Contains(stdout, "on trunk since commit ") {
		t.Fatalf("task add: exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if calls != 2 {
		t.Fatalf("leak-lint calls after push = %d, want 2", calls)
	}
}

func TestLeakLintBlocksLeakedDraftBeforeTouchingTrunk(t *testing.T) {
	repo, draft := setupLeakLintRepo(t, "max_tasks = 2\n")
	t.Chdir(repo)
	headBefore := strings.TrimSpace(testutil.RunGit(t, repo, "rev-parse", "origin/main"))

	findings := "sample-task/spec.md:5: secret (aws-access-token)\n"
	runner := LeakLintRunner{
		LookPath: func(string) (string, error) { return "/usr/local/bin/leak-lint", nil },
		Run: func(_ context.Context, _, _ string, _ []string) ([]byte, error) {
			return []byte(findings), errors.New("exit status 1")
		},
	}

	code, stdout, stderr := runHereWithOpts(t, []CommandOption{WithLeakLintRunner(runner)}, "task", "add", draft)
	if code != refused {
		t.Fatalf("leaked draft: exit=%d, want %d; stdout=%q stderr=%q", code, refused, stdout, stderr)
	}
	if !strings.Contains(stderr, findings) {
		t.Errorf("stderr did not include verbatim leak-lint findings:\ngot:  %q\nwant: %q", stderr, findings)
	}
	headAfter := strings.TrimSpace(testutil.RunGit(t, repo, "rev-parse", "origin/main"))
	if headAfter != headBefore {
		t.Fatalf("origin/main moved from %s to %s despite leak-lint failure", headBefore, headAfter)
	}
}

func TestLeakLintMissingBinaryOptionalVsRequired(t *testing.T) {
	missingRunner := LeakLintRunner{
		LookPath: func(string) (string, error) { return "", exec.ErrNotFound },
		Run: func(_ context.Context, _, _ string, _ []string) ([]byte, error) {
			t.Fatal("Run must not be called when binary is missing")
			return nil, nil
		},
	}

	t.Run("required_false_skips_with_notice", func(t *testing.T) {
		repo, draft := setupLeakLintRepo(t, "max_tasks = 2\n")
		t.Chdir(repo)

		code, stdout, stderr := runHereWithOpts(t, []CommandOption{WithLeakLintRunner(missingRunner)}, "task", "add", "--check", draft)
		if code != ok {
			t.Fatalf("missing binary (required=false): exit=%d stdout=%q stderr=%q", code, stdout, stderr)
		}
		if !strings.Contains(stderr, "leak-lint not found on PATH") || !strings.Contains(stderr, "skipping") {
			t.Errorf("expected non-fatal skip notice on stderr, got %q", stderr)
		}
	})

	t.Run("required_true_refuses_with_install_instructions", func(t *testing.T) {
		repo, draft := setupLeakLintRepo(t, "max_tasks = 2\n\n[leak_lint]\nrequired = true\n")
		t.Chdir(repo)
		headBefore := strings.TrimSpace(testutil.RunGit(t, repo, "rev-parse", "origin/main"))

		code, stdout, stderr := runHereWithOpts(t, []CommandOption{WithLeakLintRunner(missingRunner)}, "task", "add", draft)
		if code != refused {
			t.Fatalf("missing binary (required=true): exit=%d, want %d; stdout=%q stderr=%q", code, refused, stdout, stderr)
		}
		if !strings.Contains(stderr, "install") || !strings.Contains(stderr, "github.com/stanlrt/leak-lint") {
			t.Errorf("expected install instructions in stderr, got %q", stderr)
		}
		headAfter := strings.TrimSpace(testutil.RunGit(t, repo, "rev-parse", "origin/main"))
		if headAfter != headBefore {
			t.Fatalf("origin/main moved despite required leak-lint being absent")
		}
	})
}

func TestLeakLintOnlyFlagForwardingAndDisabled(t *testing.T) {
	t.Run("only_secrets_forwarded", func(t *testing.T) {
		repo, draft := setupLeakLintRepo(t, "max_tasks = 2\n\n[leak_lint]\nonly = \"secrets\"\n")
		t.Chdir(repo)

		var gotArgs []string
		runner := LeakLintRunner{
			LookPath: func(string) (string, error) { return "/usr/local/bin/leak-lint", nil },
			Run: func(_ context.Context, _, _ string, args []string) ([]byte, error) {
				gotArgs = append([]string(nil), args...)
				return nil, nil
			},
		}

		code, stdout, stderr := runHereWithOpts(t, []CommandOption{WithLeakLintRunner(runner)}, "task", "add", "--check", draft)
		if code != ok {
			t.Fatalf("only=secrets: exit=%d stdout=%q stderr=%q", code, stdout, stderr)
		}
		wantArgs := []string{"scan", "--only", "secrets", draft}
		if !reflect.DeepEqual(gotArgs, wantArgs) {
			t.Errorf("args = %v, want %v", gotArgs, wantArgs)
		}
	})

	t.Run("disabled_skips_lookup_and_run", func(t *testing.T) {
		repo, draft := setupLeakLintRepo(t, "max_tasks = 2\n\n[leak_lint]\nenabled = false\nrequired = true\n")
		t.Chdir(repo)

		runner := LeakLintRunner{
			LookPath: func(string) (string, error) {
				t.Fatal("LookPath must not be called when enabled = false")
				return "", nil
			},
			Run: func(_ context.Context, _, _ string, _ []string) ([]byte, error) {
				t.Fatal("Run must not be called when enabled = false")
				return nil, nil
			},
		}

		code, stdout, stderr := runHereWithOpts(t, []CommandOption{WithLeakLintRunner(runner)}, "task", "add", "--check", draft)
		if code != ok {
			t.Fatalf("enabled=false: exit=%d stdout=%q stderr=%q", code, stdout, stderr)
		}
		if strings.Contains(stderr, "leak-lint") {
			t.Errorf("unexpected leak-lint message when disabled: %q", stderr)
		}
	})
}

func TestLeakLintScansEachDraftDirectorySeparately(t *testing.T) {
	repo, draft1 := setupLeakLintRepo(t, "max_tasks = 2\n")
	t.Chdir(repo)

	draft2 := filepath.Join(t.TempDir(), "second-task")
	writeTestFile(t, filepath.Join(draft2, "task.toml"), "title = \"Second\"\ntouches = [\"b.txt\"]\n\n[[accept]]\nrule = \"works\"\nquestion = \"did it work?\"\ndeliverable = true\n")
	writeTestFile(t, filepath.Join(draft2, "spec.md"), "# Second\n\n## Decisions\n\n- Keep it clean.\n")

	var calls [][]string
	runner := LeakLintRunner{
		LookPath: func(string) (string, error) { return "/usr/local/bin/leak-lint", nil },
		Run: func(_ context.Context, _, _ string, args []string) ([]byte, error) {
			calls = append(calls, append([]string(nil), args...))
			return nil, nil
		},
	}

	code, stdout, stderr := runHereWithOpts(t, []CommandOption{WithLeakLintRunner(runner)}, "task", "add", "--check", draft1, draft2)
	if code != ok {
		t.Fatalf("multi-draft --check: exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	want := [][]string{
		{"scan", draft1},
		{"scan", draft2},
	}
	if !reflect.DeepEqual(calls, want) {
		t.Errorf("leak-lint calls = %v, want %v", calls, want)
	}
}

func TestLeakLintPassesRepoConfigWhenPresent(t *testing.T) {
	repo, draft := setupLeakLintRepo(t, "max_tasks = 2\n")
	cfgPath := filepath.Join(repo, ".leak-lint.toml")
	writeTestFile(t, cfgPath, "[allow]\nemail_domains = [\"example.com\"]\n")
	t.Chdir(repo)

	var gotArgs []string
	runner := LeakLintRunner{
		LookPath: func(string) (string, error) { return "/usr/local/bin/leak-lint", nil },
		Run: func(_ context.Context, _, _ string, args []string) ([]byte, error) {
			gotArgs = append([]string(nil), args...)
			return nil, nil
		},
	}

	code, stdout, stderr := runHereWithOpts(t, []CommandOption{WithLeakLintRunner(runner)}, "task", "add", "--check", draft)
	if code != ok {
		t.Fatalf("with .leak-lint.toml: exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	wantCfg, _ := filepath.EvalSymlinks(cfgPath)
	if len(gotArgs) != 4 || gotArgs[0] != "scan" || gotArgs[1] != "--config" || gotArgs[3] != draft {
		t.Fatalf("args = %v, want [scan --config %s %s]", gotArgs, wantCfg, draft)
	}
	gotCfg, _ := filepath.EvalSymlinks(gotArgs[2])
	if gotCfg != wantCfg {
		t.Errorf("config arg = %q, want %q", gotArgs[2], cfgPath)
	}
}
