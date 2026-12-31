package doctor

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/session"
	"github.com/stanlrt/spindle/internal/testutil"
)

type stubHarness struct {
	err error
}

func (s stubHarness) Preflight(context.Context, string) error { return s.err }
func (s stubHarness) Start(context.Context, session.Launch) (session.Ref, error) {
	return session.Ref{}, nil
}
func (s stubHarness) Find(context.Context, string) ([]session.Ref, error) { return nil, nil }
func (s stubHarness) Observe(context.Context, []session.Ref) (map[session.Ref]session.Observation, error) {
	return nil, nil
}
func (s stubHarness) Send(context.Context, session.Ref, string) (session.Ref, error) {
	return session.Ref{}, nil
}
func (s stubHarness) Stop(context.Context, session.Ref) error { return nil }
func (s stubHarness) OpenCommand(session.Ref) string          { return "" }
func (s stubHarness) SessionID(func(string) string) string    { return "" }
func (s stubHarness) DecodeHook(string, []byte) (session.HookInput, error) {
	return session.HookInput{}, nil
}

// permStubHarness implements session.PermissionPreflighter to verify doctor
// passes profile.Permission to PreflightPermission.
type permStubHarness struct {
	stubHarness
	seenPerms []string
	fn        func(permission string) error
}

func (p *permStubHarness) PreflightPermission(_ context.Context, _ string, permission string) error {
	p.seenPerms = append(p.seenPerms, permission)
	if p.fn != nil {
		return p.fn(permission)
	}
	return p.err
}

func TestTaskGraphChecksGitAndGH(t *testing.T) {
	t.Run("old git and missing gh warn", func(t *testing.T) {
		var out bytes.Buffer
		check := TaskGraphChecks(TaskGraphOptions{
			GitVersion: func(context.Context) (string, error) { return "git version 2.40.1", nil },
			LookPath:   func(string) (string, error) { return "", errors.New("not found") },
		})
		code := Run(Env{Exe: "/opt/spindle"}, &out, check)
		if code != 1 {
			t.Fatalf("code = %d, want 1\n%s", code, out.String())
		}
		for _, want := range []string{
			"warn: git version 2.40.1 is too old",
			"warn: gh is not on PATH",
		} {
			if !strings.Contains(out.String(), want) {
				t.Errorf("missing %q in:\n%s", want, out.String())
			}
		}
	})

	t.Run("git 2.43 and gh present pass", func(t *testing.T) {
		var out bytes.Buffer
		check := TaskGraphChecks(TaskGraphOptions{
			GitVersion: func(context.Context) (string, error) { return "git version 2.43.0", nil },
			LookPath:   func(string) (string, error) { return "/usr/bin/gh", nil },
		})
		code := Run(Env{Exe: "/opt/spindle"}, &out, check)
		if code != 0 {
			t.Fatalf("code = %d, want 0\n%s", code, out.String())
		}
		for _, want := range []string{
			"ok: git version 2.43.0 (supports GIT_ATTR_SOURCE)",
			"ok: gh /usr/bin/gh",
		} {
			if !strings.Contains(out.String(), want) {
				t.Errorf("missing %q in:\n%s", want, out.String())
			}
		}
	})
}

func TestTaskGraphChecksHarnessPreflight(t *testing.T) {
	okGit := func(context.Context) (string, error) { return "git version 2.43.0", nil }
	okGH := func(string) (string, error) { return "/usr/bin/gh", nil }
	noEnv := func(string) string { return "" }
	fixedCPU := func() int { return 4 }
	fixedRAM := func() (uint64, bool) { return 16 << 30, true }
	onlyBins := func(bins ...string) func(string) (string, error) {
		set := map[string]bool{"gh": true}
		for _, b := range bins {
			set[b] = true
		}
		return func(file string) (string, error) {
			if set[file] {
				return "/usr/bin/" + file, nil
			}
			return "", errors.New("not found")
		}
	}

	t.Run("no .spindle.toml makes failing harnesses informational", func(t *testing.T) {
		repo := t.TempDir()
		var out bytes.Buffer
		check := TaskGraphChecks(TaskGraphOptions{
			GitVersion: okGit,
			LookPath:   okGH,
			Getenv:     noEnv,
			NumCPU:     fixedCPU,
			RAMBytes:   fixedRAM,
			Harnesses: func() map[string]session.Harness {
				return map[string]session.Harness{
					"claude-code": stubHarness{err: nil},
					"codex":       stubHarness{err: &session.SetupError{Reason: "Codex CLI is not installed", Fix: "install it"}},
				}
			},
		})
		code := Run(Env{RepoRoot: repo, Exe: "/opt/spindle"}, &out, check)
		if code != 0 {
			t.Fatalf("unconfigured harness caused warn exit %d:\n%s", code, out.String())
		}
		if !strings.Contains(out.String(), "ok: harness claude-code: ready") ||
			!strings.Contains(out.String(), "info: harness codex (not configured): Codex CLI is not installed; install it") {
			t.Fatalf("output:\n%s", out.String())
		}
	})

	t.Run(".spindle.toml warns on active harness failure and keeps others info", func(t *testing.T) {
		repo := t.TempDir()
		ctrl := filepath.Join(repo, ".spindle.toml")
		if err := os.WriteFile(ctrl, []byte("[profiles.big]\nharness = \"codex\"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		check := TaskGraphChecks(TaskGraphOptions{
			GitVersion: okGit,
			LookPath:   okGH,
			Getenv:     noEnv,
			NumCPU:     fixedCPU,
			RAMBytes:   fixedRAM,
			Harnesses: func() map[string]session.Harness {
				return map[string]session.Harness{
					"claude-code": stubHarness{err: errors.New("not installed")},
					"codex":       stubHarness{err: &session.SetupError{Reason: "sandbox broken", Fix: "fix bwrap"}},
				}
			},
		})
		code := Run(Env{RepoRoot: repo, Exe: "/opt/spindle"}, &out, check)
		if code != 1 {
			t.Fatalf("code = %d, want 1\n%s", code, out.String())
		}
		if !strings.Contains(out.String(), "ok: resolved config: max_tasks = 2 (auto), profile = big (auto (PATH))") ||
			!strings.Contains(out.String(), "warn: harness codex: sandbox broken; fix bwrap") ||
			!strings.Contains(out.String(), "info: harness claude-code (not configured): not installed") {
			t.Fatalf("output:\n%s", out.String())
		}
	})

	t.Run("tasks dir without .spindle.toml requires default claude-code harness", func(t *testing.T) {
		repo := t.TempDir()
		if err := os.MkdirAll(filepath.Join(repo, "docs", "spindle", "tasks"), 0o755); err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		check := TaskGraphChecks(TaskGraphOptions{
			GitVersion: okGit,
			LookPath:   okGH,
			Getenv:     noEnv,
			NumCPU:     fixedCPU,
			RAMBytes:   fixedRAM,
			Harnesses: func() map[string]session.Harness {
				return map[string]session.Harness{
					"claude-code": stubHarness{err: &session.SetupError{Reason: "untrusted", Fix: "run claude"}},
				}
			},
		})
		code := Run(Env{RepoRoot: repo, Exe: "/opt/spindle"}, &out, check)
		if code != 1 || !strings.Contains(out.String(), "warn: harness claude-code: untrusted; run claude") {
			t.Fatalf("code %d\n%s", code, out.String())
		}
	})

	t.Run(".spindle.toml with only non-big profile uses that profile without phantom big", func(t *testing.T) {
		repo := t.TempDir()
		ctrl := filepath.Join(repo, ".spindle.toml")
		if err := os.WriteFile(ctrl, []byte("[profiles.alt]\nharness = \"codex\"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		check := TaskGraphChecks(TaskGraphOptions{
			GitVersion: okGit,
			LookPath:   onlyBins("codex"),
			Getenv:     noEnv,
			NumCPU:     fixedCPU,
			RAMBytes:   fixedRAM,
			Harnesses: func() map[string]session.Harness {
				return map[string]session.Harness{
					"claude-code": stubHarness{err: &session.SetupError{Reason: "untrusted", Fix: "run claude"}},
					"codex":       stubHarness{err: nil},
				}
			},
		})
		code := Run(Env{RepoRoot: repo, Exe: "/opt/spindle"}, &out, check)
		if code != 0 ||
			!strings.Contains(out.String(), "ok: resolved config: max_tasks = 2 (auto), profile = alt (auto (PATH))") ||
			!strings.Contains(out.String(), "info: harness claude-code (not configured): untrusted; run claude") ||
			!strings.Contains(out.String(), "ok: harness codex: ready") {
			t.Fatalf("code %d\n%s", code, out.String())
		}
	})

	t.Run("unknown harness in .spindle.toml warns", func(t *testing.T) {
		repo := t.TempDir()
		ctrl := filepath.Join(repo, ".spindle.toml")
		if err := os.WriteFile(ctrl, []byte("[profiles.big]\nharness = \"mystery\"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		check := TaskGraphChecks(TaskGraphOptions{
			GitVersion: okGit,
			LookPath:   okGH,
			Getenv:     noEnv,
			NumCPU:     fixedCPU,
			RAMBytes:   fixedRAM,
			Harnesses:  func() map[string]session.Harness { return map[string]session.Harness{} },
		})
		code := Run(Env{RepoRoot: repo, Exe: "/opt/spindle"}, &out, check)
		if code != 1 || !strings.Contains(out.String(), "warn: harness mystery: not supported") {
			t.Fatalf("code %d\n%s", code, out.String())
		}
	})

	t.Run("PreflightPermission uses profile permission mode", func(t *testing.T) {
		repo := t.TempDir()
		ctrl := filepath.Join(repo, ".spindle.toml")
		if err := os.WriteFile(ctrl, []byte("[profiles.codex]\nharness = \"codex\"\npermission = \"danger-full-access\"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		codexStub := &permStubHarness{
			stubHarness: stubHarness{err: errors.New("bwrap failed under workspace-write")},
			fn: func(perm string) error {
				if perm == "danger-full-access" {
					return nil
				}
				return errors.New("bwrap failed under " + perm)
			},
		}
		var out bytes.Buffer
		check := TaskGraphChecks(TaskGraphOptions{
			GitVersion: okGit,
			LookPath:   onlyBins("codex"),
			Getenv:     noEnv,
			NumCPU:     fixedCPU,
			RAMBytes:   fixedRAM,
			Harnesses: func() map[string]session.Harness {
				return map[string]session.Harness{"codex": codexStub}
			},
		})
		code := Run(Env{RepoRoot: repo, Exe: "/opt/spindle"}, &out, check)
		if code != 0 || !strings.Contains(out.String(), "ok: harness codex: ready") {
			t.Fatalf("code = %d\n%s", code, out.String())
		}
		if len(codexStub.seenPerms) != 1 || codexStub.seenPerms[0] != "danger-full-access" {
			t.Errorf("seenPerms = %v, want [danger-full-access]", codexStub.seenPerms)
		}
	})

	t.Run("multi-profile repo keeps uninstalled optional profiles info when active profile is ready", func(t *testing.T) {
		repo := t.TempDir()
		ctrl := filepath.Join(repo, ".spindle.toml")
		body := "[profiles.claude]\nharness = \"claude-code\"\n\n[profiles.agy]\nharness = \"agy\"\n\n[profiles.codex]\nharness = \"codex\"\n"
		if err := os.WriteFile(ctrl, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		check := TaskGraphChecks(TaskGraphOptions{
			GitVersion: okGit,
			LookPath:   onlyBins("claude"),
			Getenv:     noEnv,
			NumCPU:     fixedCPU,
			RAMBytes:   fixedRAM,
			Harnesses: func() map[string]session.Harness {
				return map[string]session.Harness{
					"claude-code": stubHarness{err: nil},
					"agy":         stubHarness{err: errors.New("agy not installed")},
					"codex":       stubHarness{err: errors.New("codex not installed")},
				}
			},
		})
		code := Run(Env{RepoRoot: repo, Exe: "/opt/spindle"}, &out, check)
		if code != 0 {
			t.Fatalf("code = %d, want 0\n%s", code, out.String())
		}
		for _, want := range []string{
			"ok: resolved config: max_tasks = 2 (auto), profile = claude (auto (PATH))",
			"ok: harness claude-code: ready",
			"info: harness agy (optional profile): agy not installed",
			"info: harness codex (optional profile): codex not installed",
		} {
			if !strings.Contains(out.String(), want) {
				t.Errorf("missing %q in:\n%s", want, out.String())
			}
		}
	})

	t.Run("multi-profile repo warns when no configured harness is ready", func(t *testing.T) {
		repo := t.TempDir()
		ctrl := filepath.Join(repo, ".spindle.toml")
		body := "[profiles.claude]\nharness = \"claude-code\"\n\n[profiles.codex]\nharness = \"codex\"\n"
		if err := os.WriteFile(ctrl, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		check := TaskGraphChecks(TaskGraphOptions{
			GitVersion: okGit,
			LookPath:   onlyBins(),
			Getenv:     noEnv,
			NumCPU:     fixedCPU,
			RAMBytes:   fixedRAM,
			Harnesses: func() map[string]session.Harness {
				return map[string]session.Harness{
					"claude-code": stubHarness{err: errors.New("claude not installed")},
					"codex":       stubHarness{err: errors.New("codex not installed")},
				}
			},
		})
		code := Run(Env{RepoRoot: repo, Exe: "/opt/spindle"}, &out, check)
		if code != 1 {
			t.Fatalf("code = %d, want 1\n%s", code, out.String())
		}
		if !strings.Contains(out.String(), "warn: harness claude-code: claude not installed") ||
			!strings.Contains(out.String(), "warn: harness codex: codex not installed") {
			t.Fatalf("output:\n%s", out.String())
		}
	})

	t.Run("local.toml overrides resolved config in doctor", func(t *testing.T) {
		repo := t.TempDir()
		body := "[profiles.claude]\nharness = \"claude-code\"\n\n[profiles.codex]\nharness = \"codex\"\n"
		if err := os.WriteFile(filepath.Join(repo, ".spindle.toml"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(repo, ".spindle"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(repo, ".spindle", "local.toml"), []byte("max_tasks = 4\nprofile = \"codex\"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		check := TaskGraphChecks(TaskGraphOptions{
			GitVersion: okGit,
			LookPath:   onlyBins("claude", "codex"),
			Getenv:     noEnv,
			NumCPU:     fixedCPU,
			RAMBytes:   fixedRAM,
			Harnesses: func() map[string]session.Harness {
				return map[string]session.Harness{
					"claude-code": stubHarness{err: errors.New("claude broken")},
					"codex":       stubHarness{err: nil},
				}
			},
		})
		code := Run(Env{RepoRoot: repo, Exe: "/opt/spindle"}, &out, check)
		if code != 0 {
			t.Fatalf("code = %d, want 0\n%s", code, out.String())
		}
		if !strings.Contains(out.String(), "ok: resolved config: max_tasks = 4 (.spindle/local.toml), profile = codex (.spindle/local.toml)") ||
			!strings.Contains(out.String(), "ok: harness codex: ready") ||
			!strings.Contains(out.String(), "info: harness claude-code (optional profile): claude broken") {
			t.Fatalf("output:\n%s", out.String())
		}
	})

	t.Run("unused optional profile permission does not fail active ready harness", func(t *testing.T) {
		repo := t.TempDir()
		body := `profile = "codex"

[profiles.codex]
harness = "codex"
permission = "danger-full-access"

[profiles.codex-strict]
harness = "codex"
permission = "workspace-write"
`
		if err := os.WriteFile(filepath.Join(repo, ".spindle.toml"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		codexStub := &permStubHarness{
			stubHarness: stubHarness{err: errors.New("bwrap failed")},
			fn: func(perm string) error {
				if perm == "danger-full-access" {
					return nil
				}
				return errors.New("bwrap failed under " + perm)
			},
		}
		var out bytes.Buffer
		check := TaskGraphChecks(TaskGraphOptions{
			GitVersion: okGit,
			LookPath:   onlyBins("codex"),
			Getenv:     noEnv,
			NumCPU:     fixedCPU,
			RAMBytes:   fixedRAM,
			Harnesses: func() map[string]session.Harness {
				return map[string]session.Harness{"codex": codexStub}
			},
		})
		code := Run(Env{RepoRoot: repo, Exe: "/opt/spindle"}, &out, check)
		if code != 0 || !strings.Contains(out.String(), "ok: harness codex: ready") {
			t.Fatalf("code = %d\n%s", code, out.String())
		}
		if len(codexStub.seenPerms) != 1 || codexStub.seenPerms[0] != "danger-full-access" {
			t.Errorf("seenPerms = %v, want only [danger-full-access]", codexStub.seenPerms)
		}
	})

	t.Run("cross_vendor off with explicit reviewer requires reviewer harness", func(t *testing.T) {
		repo := t.TempDir()
		body := `profile = "claude"

[review]
cross_vendor = "off"

[profiles.claude]
harness = "claude-code"
reviewer = "codex"

[profiles.codex]
harness = "codex"
`
		if err := os.WriteFile(filepath.Join(repo, ".spindle.toml"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		check := TaskGraphChecks(TaskGraphOptions{
			GitVersion: okGit,
			LookPath:   onlyBins("claude"),
			Getenv:     noEnv,
			NumCPU:     fixedCPU,
			RAMBytes:   fixedRAM,
			Harnesses: func() map[string]session.Harness {
				return map[string]session.Harness{
					"claude-code": stubHarness{err: nil},
					"codex":       stubHarness{err: errors.New("codex missing")},
				}
			},
		})
		code := Run(Env{RepoRoot: repo, Exe: "/opt/spindle"}, &out, check)
		if code != 1 || !strings.Contains(out.String(), "warn: harness codex: codex missing") {
			t.Fatalf("code = %d, want 1 with warn on required reviewer\n%s", code, out.String())
		}
	})

	t.Run("linked worktree resolves local.toml from main checkout root", func(t *testing.T) {
		top := t.TempDir()
		mainRepo := filepath.Join(top, "main")
		wtRepo := filepath.Join(top, "wt")
		if err := os.MkdirAll(mainRepo, 0o755); err != nil {
			t.Fatal(err)
		}
		testutil.RunGit(t, mainRepo, "init", "-q", "-b", "main")
		body := "[profiles.claude]\nharness = \"claude-code\"\n\n[profiles.codex]\nharness = \"codex\"\n"
		if err := os.WriteFile(filepath.Join(mainRepo, ".spindle.toml"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		testutil.RunGit(t, mainRepo, "add", ".spindle.toml")
		testutil.RunGit(t, mainRepo, "-c", "user.name=Test", "-c", "user.email=test@example.com", "-c", "commit.gpgsign=false", "commit", "-q", "-m", "init")
		testutil.RunGit(t, mainRepo, "worktree", "add", "-q", "-b", "feat-wt", wtRepo)

		// Put .spindle/local.toml only in main checkout (gitignored).
		if err := os.MkdirAll(filepath.Join(mainRepo, ".spindle"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(mainRepo, ".spindle", "local.toml"), []byte("max_tasks = 5\nprofile = \"codex\"\n"), 0o644); err != nil {
			t.Fatal(err)
		}

		var out bytes.Buffer
		check := TaskGraphChecks(TaskGraphOptions{
			GitVersion: okGit,
			LookPath:   onlyBins("claude", "codex"),
			Getenv:     noEnv,
			NumCPU:     fixedCPU,
			RAMBytes:   fixedRAM,
			Harnesses: func() map[string]session.Harness {
				return map[string]session.Harness{
					"claude-code": stubHarness{err: errors.New("claude broken")},
					"codex":       stubHarness{err: nil},
				}
			},
		})
		code := Run(Env{RepoRoot: wtRepo, Exe: "/opt/spindle"}, &out, check)
		if code != 0 || !strings.Contains(out.String(), "ok: resolved config: max_tasks = 5 (.spindle/local.toml), profile = codex (.spindle/local.toml)") {
			t.Fatalf("code = %d\n%s", code, out.String())
		}
	})
}
