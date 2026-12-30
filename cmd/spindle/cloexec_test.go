//go:build unix

package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"syscall"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/jobs"
	"github.com/stanlrt/spindle/internal/workspace"
)

// asSpindleEnv makes the test binary act as the spindle binary: main runs with
// the arguments after the program name, and `run` re-executes this same binary
// for its supervisor (the variable is inherited).
const asSpindleEnv = "SPINDLE_TEST_AS_SPINDLE"

func TestMain(m *testing.M) {
	if os.Getenv(asSpindleEnv) == "1" {
		// Acting as spindle: keep the inherited descriptors, main must handle them.
		jobOptions.Admit = nil // host admission state is shared; not under test here
		main()
		return
	}
	// No inherited descriptor survives into anything the tests start.
	for fd := 3; fd < 256; fd++ {
		syscall.CloseOnExec(fd)
	}
	os.Exit(m.Run())
}

// TestJobsHoldNoInheritedDescriptor: `flock LOCK spindle run -- CMD` must not
// leave the lock held by the supervisor or the job's child.
func TestJobsHoldNoInheritedDescriptor(t *testing.T) {
	repo := t.TempDir()
	home := t.TempDir()
	env := append(os.Environ(), asSpindleEnv+"=1", "HOME="+home, "XDG_CONFIG_HOME="+home,
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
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

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	sleepArg := fmt.Sprintf("25.%d", os.Getpid())
	cmd := exec.Command(exe, "run", "--", "sleep", sleepArg)
	cmd.Dir = repo
	cmd.Env = env
	cmd.ExtraFiles = []*os.File{lock} // arrives as fd 3, not close-on-exec
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("spindle run: %v: %s", err, out)
	}
	m := regexp.MustCompile(`job (\S+) started`).FindSubmatch(out)
	if m == nil {
		t.Fatalf("no job id in %q", out)
	}
	id := string(m[1])
	scratch, err := workspace.Scratch(repo)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(scratch, "jobs")
	t.Cleanup(func() {
		j, err := jobs.Get(dir, id)
		if err != nil {
			return
		}
		if jobs.Alive(j) {
			_ = jobs.Stop(dir, id)
		}
		deadline := time.Now().Add(5 * time.Second)
		for j.SupervisorPID > 0 && jobs.PIDAlive(j.SupervisorPID, j.SupervisorStart) && time.Now().Before(deadline) {
			time.Sleep(20 * time.Millisecond)
		}
	})
	deadline := time.Now().Add(10 * time.Second)
	for {
		j, err := jobs.Get(dir, id)
		if err == nil && j.PID > 0 {
			if !jobs.Alive(j) {
				t.Fatalf("job ended early: %+v", j)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("job %s never started: %+v %v", id, j, err)
		}
		time.Sleep(20 * time.Millisecond)
	}

	// The job is alive. If the supervisor or the child kept fd 3, the lock is
	// still held after this process drops its own copy.
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	again, err := os.OpenFile(lockPath, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	if err := syscall.Flock(int(again.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Errorf("lock still held while the job runs: %v", err)
	}
}
