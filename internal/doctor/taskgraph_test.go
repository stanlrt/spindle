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

	t.Run("no control.toml makes failing harnesses informational", func(t *testing.T) {
		repo := t.TempDir()
		var out bytes.Buffer
		check := TaskGraphChecks(TaskGraphOptions{
			GitVersion: okGit,
			LookPath:   okGH,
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

	t.Run("control.toml warns on configured harness failure and keeps others info", func(t *testing.T) {
		repo := t.TempDir()
		ctrl := filepath.Join(repo, "docs", "spindle", "control.toml")
		if err := os.MkdirAll(filepath.Dir(ctrl), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(ctrl, []byte("[profiles.big]\nharness = \"codex\"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		check := TaskGraphChecks(TaskGraphOptions{
			GitVersion: okGit,
			LookPath:   okGH,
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
		if !strings.Contains(out.String(), "warn: harness codex: sandbox broken; fix bwrap") ||
			!strings.Contains(out.String(), "info: harness claude-code (not configured): not installed") {
			t.Fatalf("output:\n%s", out.String())
		}
	})

	t.Run("tasks dir without control.toml requires default claude-code harness", func(t *testing.T) {
		repo := t.TempDir()
		if err := os.MkdirAll(filepath.Join(repo, "docs", "spindle", "tasks"), 0o755); err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		check := TaskGraphChecks(TaskGraphOptions{
			GitVersion: okGit,
			LookPath:   okGH,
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

	t.Run("control.toml with only non-big profile still requires implicit default big claude-code", func(t *testing.T) {
		repo := t.TempDir()
		ctrl := filepath.Join(repo, "docs", "spindle", "control.toml")
		if err := os.MkdirAll(filepath.Dir(ctrl), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(ctrl, []byte("[profiles.alt]\nharness = \"codex\"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		check := TaskGraphChecks(TaskGraphOptions{
			GitVersion: okGit,
			LookPath:   okGH,
			Harnesses: func() map[string]session.Harness {
				return map[string]session.Harness{
					"claude-code": stubHarness{err: &session.SetupError{Reason: "untrusted", Fix: "run claude"}},
					"codex":       stubHarness{err: nil},
				}
			},
		})
		code := Run(Env{RepoRoot: repo, Exe: "/opt/spindle"}, &out, check)
		if code != 1 ||
			!strings.Contains(out.String(), "warn: harness claude-code: untrusted; run claude") ||
			!strings.Contains(out.String(), "ok: harness codex: ready") {
			t.Fatalf("code %d\n%s", code, out.String())
		}
	})

	t.Run("unknown harness in control.toml warns", func(t *testing.T) {
		repo := t.TempDir()
		ctrl := filepath.Join(repo, "docs", "spindle", "control.toml")
		if err := os.MkdirAll(filepath.Dir(ctrl), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(ctrl, []byte("[profiles.big]\nharness = \"mystery\"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		check := TaskGraphChecks(TaskGraphOptions{
			GitVersion: okGit,
			LookPath:   okGH,
			Harnesses:  func() map[string]session.Harness { return map[string]session.Harness{} },
		})
		code := Run(Env{RepoRoot: repo, Exe: "/opt/spindle"}, &out, check)
		if code != 1 || !strings.Contains(out.String(), "warn: harness mystery: not supported") {
			t.Fatalf("code %d\n%s", code, out.String())
		}
	})
}
