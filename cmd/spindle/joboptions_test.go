package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"

	"github.com/stanlrt/spindle/internal/harness"
	"github.com/stanlrt/spindle/internal/jobs"
)

// A missing hook makes no error at run time: jobs would start without
// admission, a step check, an owner or the disk floor of the user.
func TestJobOptionsAreComplete(t *testing.T) {
	o := newJobOptions()
	for name, missing := range map[string]bool{
		"Admit":             o.Admit == nil,
		"OnExit":            o.OnExit == nil,
		"IdleAfter":         o.IdleAfter == nil,
		"OnIdle":            o.OnIdle == nil,
		"RunRoot":           o.RunRoot == nil,
		"StepGuard":         o.StepGuard == nil,
		"UserMinFreeDiskMB": o.UserMinFreeDiskMB == nil,
	} {
		if missing {
			t.Errorf("%s is not set", name)
		}
	}
	if want := harness.OwnerEnv(); len(want) == 0 || !slices.Equal(o.OwnerEnv, want) {
		t.Errorf("OwnerEnv = %v, want %v", o.OwnerEnv, want)
	}
}

// A method value on an empty admit.Options is non-nil but ignores [machine].
// Verify newJobOptions().Admit reads the user's [machine] config.
func TestJobOptionsAdmitReadsMachineConfig(t *testing.T) {
	repo := t.TempDir()
	if out, err := exec.Command("git", "-C", repo, "init", "-q").CombinedOutput(); err != nil {
		t.Skipf("git init: %v %s", err, out)
	}
	xdg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", xdg)
	if err := os.MkdirAll(filepath.Join(xdg, "spindle"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(xdg, "spindle", "config.toml"), []byte("[machine]\ncontain = \"off\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(t.TempDir(), "j1.log")
	if err := os.WriteFile(logPath, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	j := jobs.Job{ID: "j1", Dir: repo, Log: logPath}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_ = newJobOptions().Admit(ctx, &j)
	if j.ScopeMode != "off" {
		t.Fatalf("ScopeMode = %q, want %q", j.ScopeMode, "off")
	}
}
