package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"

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

// TestSupervisePlainSkipsAdmitAndOnExit verifies the real `spindle __supervise --plain`
// CLI path used by supervised harness sessions (such as internal/session/codex):
// it must not invoke Admit, OnExit, IdleAfter, or OnIdle, and must not write
// prompt-bearing argv into costs.jsonl.
func TestSupervisePlainSkipsAdmitAndOnExit(t *testing.T) {
	repo := t.TempDir()
	if out, err := exec.Command("git", "-C", repo, "init", "-q").CombinedOutput(); err != nil {
		t.Skipf("git init: %v %s", err, out)
	}
	jDir := filepath.Join(repo, ".git", "spindle", "codex", "test", "jobs")
	if err := os.MkdirAll(jDir, 0o700); err != nil {
		t.Fatal(err)
	}
	id := "jplain1"
	rec := jobs.Job{
		ID:      id,
		Run:     "test-run",
		Step:    "codex",
		Argv:    []string{"true", "secret prompt text"},
		Dir:     repo,
		Started: time.Now(),
		Log:     filepath.Join(jDir, id+".log"),
	}
	data, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(jDir, id+".json"), data, 0o600); err != nil {
		t.Fatal(err)
	}

	admitCalled := false
	exitCalled := false
	idleCalled := false
	o := newJobOptions()
	o.Admit = func(ctx context.Context, j *jobs.Job) error {
		admitCalled = true
		return errors.New("admit must not run in --plain mode")
	}
	o.OnExit = func(j *jobs.Job) { exitCalled = true }
	o.IdleAfter = func(j *jobs.Job) time.Duration {
		idleCalled = true
		return time.Millisecond
	}
	o.OnIdle = func(j *jobs.Job) { idleCalled = true }

	var stdout, stderr bytes.Buffer
	code := o.SuperviseCommand().Run(context.Background(), []string{"--plain", jDir, id}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("__supervise --plain exited %d: stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
	if admitCalled || exitCalled || idleCalled {
		t.Errorf("hooks called under --plain: admit=%v onExit=%v idle=%v", admitCalled, exitCalled, idleCalled)
	}
	got, err := jobs.Get(jDir, id)
	if err != nil {
		t.Fatalf("jobs.Get: %v", err)
	}
	if got.Ended == nil || got.ExitCode == nil || *got.ExitCode != 0 {
		t.Errorf("job record not completed cleanly: %+v", got)
	}
	if got.QueuedAt != nil {
		t.Errorf("QueuedAt was set under --plain: %v", got.QueuedAt)
	}
	if _, err := os.Stat(filepath.Join(repo, ".spindle", "history", "costs.jsonl")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("costs.jsonl must not be written under --plain: %v", err)
	}
}
