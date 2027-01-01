//go:build unix

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/jobs"
	"github.com/stanlrt/spindle/internal/session/fake"
)

// asSpindleEnv makes the test binary act as the spindle binary: main runs with
// the arguments after the program name, and __supervise re-executes this same
// binary for its supervisor (the variable is inherited).
const asSpindleEnv = "SPINDLE_TEST_AS_SPINDLE"

func TestMain(m *testing.M) {
	if os.Getenv(asSpindleEnv) == "1" {
		// Acting as spindle: keep the inherited descriptors, main must handle them.
		useFakes()
		main()
		return
	}
	// No inherited descriptor survives into anything the tests start.
	for fd := 3; fd < 256; fd++ {
		syscall.CloseOnExec(fd)
	}
	for name, value := range map[string]string{
		"GIT_CONFIG_GLOBAL": os.DevNull, "GIT_CONFIG_NOSYSTEM": "1",
		"GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@example.com",
		"GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@example.com",
	} {
		os.Setenv(name, value)
	}
	os.Exit(fake.Main(m.Run))
}

// TestSuperviseHoldsNoInheritedDescriptor verifies that `main()` marks
// inherited file descriptors close-on-exec so a held lock fd passed to
// `spindle __supervise --plain` never reaches the supervised child process.
func TestSuperviseHoldsNoInheritedDescriptor(t *testing.T) {
	repo := t.TempDir()
	home := t.TempDir()
	env := append(os.Environ(), asSpindleEnv+"=1", "HOME="+home, "XDG_CONFIG_HOME="+home,
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	git := exec.Command("git", "init", "-q", repo)
	git.Env = env
	if out, err := git.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}
	lockPath := filepath.Join(t.TempDir(), "held.lock")
	lock, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}

	jDir := filepath.Join(repo, ".git", "spindle", "codex", "cloexec-test", "jobs")
	if err := os.MkdirAll(jDir, 0o700); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	opts := jobs.Options{
		SupervisorCommand: func(dir, id string) (*exec.Cmd, error) {
			cmd := exec.Command(exe, "__supervise", "--plain", dir, id)
			cmd.Env = env
			cmd.ExtraFiles = []*os.File{lock} // arrives as fd 3, not close-on-exec
			return cmd, nil
		},
	}
	// If fd 3 leaked into the child, `true >&3` succeeds and exits 99.
	job, err := opts.Start(jDir, "cloexec-test", "codex", []string{"/bin/sh", "-c", "if true >&3 2>/dev/null; then exit 99; fi"}, repo, "", 0)
	if err != nil {
		t.Fatalf("jobs.Start: %v", err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		j, err := jobs.Get(jDir, job.ID)
		if err == nil && !jobs.Alive(j) && j.Ended != nil {
			if j.ExitCode == nil || *j.ExitCode != 0 {
				t.Fatalf("supervised child inherited fd 3 or failed: %+v", j)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("job %s did not finish", job.ID)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestSupervisePlainCLI exercises the real `spindle __supervise --plain <dir> <id>`
// binary entrypoint used by supervised harness sessions (internal/session/codex),
// verifying it completes cleanly without writing costs.jsonl.
func TestSupervisePlainCLI(t *testing.T) {
	repo := t.TempDir()
	home := t.TempDir()
	env := append(os.Environ(), asSpindleEnv+"=1", "HOME="+home, "XDG_CONFIG_HOME="+home,
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	git := exec.Command("git", "init", "-q", repo)
	git.Env = env
	if out, err := git.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}

	jDir := filepath.Join(repo, ".git", "spindle", "codex", "cli-test", "jobs")
	if err := os.MkdirAll(jDir, 0o700); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	opts := jobs.Options{
		SupervisorCommand: func(dir, id string) (*exec.Cmd, error) {
			cmd := exec.Command(exe, "__supervise", "--plain", dir, id)
			cmd.Env = env
			return cmd, nil
		},
	}
	job, err := opts.Start(jDir, "codex-cli-test", "codex", []string{"true", "secret prompt"}, repo, "", 0)
	if err != nil {
		t.Fatalf("jobs.Start: %v", err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		j, err := jobs.Get(jDir, job.ID)
		if err == nil && !jobs.Alive(j) && j.Ended != nil {
			if j.ExitCode == nil || *j.ExitCode != 0 {
				t.Fatalf("plain supervised job exited %+v, want 0", j)
			}
			if j.QueuedAt != nil {
				t.Errorf("plain supervised job was queued: %v", j.QueuedAt)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("plain supervised job %s did not finish", job.ID)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if _, err := os.Stat(filepath.Join(repo, ".spindle", "history", "costs.jsonl")); !os.IsNotExist(err) {
		t.Errorf("costs.jsonl must not be written by __supervise --plain: %v", err)
	}
}
