//go:build linux

package dispatch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/lifecycle"
	"github.com/stanlrt/spindle/internal/session"
	"github.com/stanlrt/spindle/internal/session/fake"
)

func readPIDFile(t *testing.T, path string) int {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read pid file %s: %v", path, err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 1 {
		t.Fatalf("invalid pid in %s: %q (%v)", path, string(data), err)
	}
	return pid
}

func waitForFile(t *testing.T, path string) {
	t.Helper()
	for end := time.Now().Add(15 * time.Second); time.Now().Before(end); time.Sleep(15 * time.Millisecond) {
		if exists(path) {
			return
		}
	}
	t.Fatalf("file did not appear: %s", path)
}

func procAlive(pid int) bool {
	if pid <= 1 {
		return false
	}
	if _, ok := readProcStat(pid); !ok {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

// killCleanup registers a PID-reuse-safe cleanup for an externally spawned
// process (such as one detached via setsid): it records the process's start
// time at registration and only signals in cleanup if that exact process is
// still alive.
func killCleanup(t *testing.T, pid int, pgrp bool) {
	t.Helper()
	st, ok := readProcStat(pid)
	if !ok {
		return
	}
	start := st.start
	t.Cleanup(func() {
		if pid <= 1 {
			return
		}
		cur, ok := readProcStat(pid)
		if !ok || cur.start != start {
			return
		}
		if pgrp && cur.pid == cur.pgrp {
			_ = syscall.Kill(-cur.pgrp, syscall.SIGKILL)
		}
		_ = syscall.Kill(pid, syscall.SIGKILL)
	})
}

// startCleanupCmd starts cmd, reaps it in the background, and registers a
// cleanup that only signals cmd if it has not yet exited (preventing signaling
// a reused PID after Wait).
func startCleanupCmd(t *testing.T, cmd *exec.Cmd, killPgrp bool) <-chan struct{} {
	t.Helper()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = cmd.Wait()
	}()
	t.Cleanup(func() {
		select {
		case <-done:
			return
		default:
		}
		if killPgrp {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		} else {
			_ = syscall.Kill(cmd.Process.Pid, syscall.SIGKILL)
		}
		<-done
	})
	return done
}

// TestReadProcStat verifies /proc/<pid>/stat parsing including spaces and
// parentheses in comm, zombie/dead filtering, and live self parsing.
func TestReadProcStat(t *testing.T) {
	t.Parallel()
	tail := " 0 0 0 0 0 0 0 0 0 0 0 1 0 0 0 123456 0 0"
	tests := []struct {
		name      string
		raw       string
		wantOK    bool
		wantComm  string
		wantState string
		wantPPID  int
		wantPGRP  int
		wantStart string
	}{
		{
			name:      "normal",
			raw:       "100 (sleep) S 50 100 100" + tail,
			wantOK:    true,
			wantComm:  "sleep",
			wantState: "S",
			wantPPID:  50,
			wantPGRP:  100,
			wantStart: "123456",
		},
		{
			name:      "spaces_in_comm",
			raw:       "101 (my helper proc) R 51 51 51" + tail,
			wantOK:    true,
			wantComm:  "my helper proc",
			wantState: "R",
			wantPPID:  51,
			wantPGRP:  51,
			wantStart: "123456",
		},
		{
			name:      "parens_in_comm",
			raw:       "102 (foo (bar) ) baz) D 1 102 102" + tail,
			wantOK:    true,
			wantComm:  "foo (bar) ) baz",
			wantState: "D",
			wantPPID:  1,
			wantPGRP:  102,
			wantStart: "123456",
		},
		{
			name:   "zombie_skipped",
			raw:    "103 (defunct) Z 1 103 103" + tail,
			wantOK: false,
		},
		{
			name:   "dead_skipped",
			raw:    "104 (gone) X 1 104 104" + tail,
			wantOK: false,
		},
		{
			name:   "truncated",
			raw:    "105 (short) S 1 105",
			wantOK: false,
		},
		{
			name:   "no_parens",
			raw:    "106 broken S 1 106" + tail,
			wantOK: false,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, ok := parseProcStat(100, []byte(tc.raw))
			if ok != tc.wantOK {
				t.Fatalf("parseProcStat ok = %v, want %v (got %+v)", ok, tc.wantOK, got)
			}
			if !ok {
				return
			}
			if got.comm != tc.wantComm || got.state != tc.wantState || got.ppid != tc.wantPPID || got.pgrp != tc.wantPGRP || got.start != tc.wantStart {
				t.Errorf("got %+v, want comm=%q state=%q ppid=%d pgrp=%d start=%q", got, tc.wantComm, tc.wantState, tc.wantPPID, tc.wantPGRP, tc.wantStart)
			}
		})
	}

	st, ok := readProcStat(os.Getpid())
	if !ok || st.pid != os.Getpid() || st.start == "" {
		t.Errorf("readProcStat(self) = %+v, %v", st, ok)
	}
}

// TestEnvLookup verifies NUL-separated /proc/<pid>/environ lookup edge cases.
func TestEnvLookup(t *testing.T) {
	t.Parallel()
	buf := []byte("FIRST=1\x00FOO_BAR=wrong\x00FOO=val=with=eq\x00EMPTY=\x00LAST=end")
	tests := []struct {
		name string
		env  []byte
		key  string
		want string
	}{
		{"first", buf, "FIRST", "1"},
		{"prefix_collision", buf, "FOO", "val=with=eq"},
		{"longer_key", buf, "FOO_BAR", "wrong"},
		{"empty_value", buf, "EMPTY", ""},
		{"last_no_trailing_nul", buf, "LAST", "end"},
		{"missing", buf, "NOPE", ""},
		{"empty_key", buf, "", ""},
		{"empty_env", nil, "FOO", ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := envLookup(tc.env, tc.key); got != tc.want {
				t.Errorf("envLookup(%q) = %q, want %q", tc.key, got, tc.want)
			}
		})
	}
}

// TestChildWriterExitsDuringGraceWait verifies that when a detached background
// child outlives Harness.Stop and exits cleanly during the settle wait, the
// dispatcher waits for it without sending SIGTERM and then launches the next
// session cleanly.
func TestChildWriterExitsDuringGraceWait(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.childStop = childStopConfig{
		settle:    2 * time.Second,
		termGrace: 2 * time.Second,
		killGrace: time.Second,
		poll:      25 * time.Millisecond,
	}
	markerDir := t.TempDir()
	pidFile := filepath.Join(markerDir, "child.pid")
	releaseFile := filepath.Join(markerDir, "release")
	cleanFile := filepath.Join(markerDir, "clean")
	killedFile := filepath.Join(markerDir, "killed")
	observedFile := filepath.Join(markerDir, "observed")

	spawnScript := fmt.Sprintf(
		`setsid sh -c 'trap "echo killed > %s; exit 1" TERM; echo $$ > %s.tmp && mv %s.tmp %s; while [ ! -e %s ]; do sleep 0.02; done; sleep 0.15; echo clean > %s.tmp && mv %s.tmp %s' </dev/null >/dev/null 2>&1 & while [ ! -e %s ]; do sleep 0.01; done`,
		killedFile, pidFile, pidFile, pidFile, releaseFile, cleanFile, cleanFile, cleanFile, pidFile,
	)

	w.play("a",
		w.script([]fake.Step{
			fake.Exec("sh", "-c", spawnScript),
			fake.HangForever(),
		}),
		w.script(
			[]fake.Step{
				fake.Exec("sh", "-c", fmt.Sprintf("test -f %q && cp %q %q", cleanFile, cleanFile, observedFile)),
				fake.Commit("a.txt", "work on a\n"),
			},
			w.finish("the file a.txt"),
		),
	)
	w.add(plan{id: "a"})
	w.serve()
	w.reaches("a", lifecycle.Building)
	waitForFile(t, pidFile)
	pid := readPIDFile(t, pidFile)
	killCleanup(t, pid, true)

	// Trigger reply --now: stops attempt 1, enters settle wait for the child.
	w.reply("a", lifecycle.Reply{Text: "go on", Now: true})
	// Wait until session 1 has ended while the detached child is still alive.
	w.until("attempt 1 session stopped", func() bool {
		runs := w.runs("a")
		return len(runs) >= 1 && !runs[0].Ended.IsZero()
	})
	if !procAlive(pid) {
		t.Fatalf("detached child %d exited before release", pid)
	}
	// Release the child so it exits cleanly during the settle wait.
	write(t, releaseFile, "go\n")

	w.openPull("a")
	if !exists(cleanFile) {
		t.Errorf("child did not finish cleanly before exit")
	}
	if exists(killedFile) {
		t.Errorf("child received SIGTERM instead of exiting cleanly during settle wait")
	}
	if !exists(observedFile) {
		t.Errorf("attempt 2 started before detached child finished writing clean marker")
	}
	if procAlive(pid) {
		t.Errorf("detached child %d is still alive", pid)
	}
}

// TestChildWriterIgnoresSIGTERMKilledBySIGKILL verifies that a stubborn
// detached background child trapping SIGTERM is terminated by SIGKILL before
// the next launch proceeds.
func TestChildWriterIgnoresSIGTERMKilledBySIGKILL(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.childStop = childStopConfig{
		settle:    80 * time.Millisecond,
		termGrace: 250 * time.Millisecond,
		killGrace: time.Second,
		poll:      25 * time.Millisecond,
	}
	markerDir := t.TempDir()
	pidFile := filepath.Join(markerDir, "stubborn.pid")
	termFile := filepath.Join(markerDir, "got-term")
	deadAtLaunch := filepath.Join(markerDir, "dead-at-launch")

	spawnScript := fmt.Sprintf(
		`setsid sh -c 'trap "echo term > %s" TERM; echo $$ > %s.tmp && mv %s.tmp %s; while true; do sleep 0.05; done' </dev/null >/dev/null 2>&1 & while [ ! -e %s ]; do sleep 0.01; done`,
		termFile, pidFile, pidFile, pidFile, pidFile,
	)

	w.play("a",
		w.script([]fake.Step{
			fake.Exec("sh", "-c", spawnScript),
			fake.HangForever(),
		}),
		w.script(
			[]fake.Step{
				fake.Exec("sh", "-c", fmt.Sprintf("! kill -0 $(cat %q) 2>/dev/null && echo dead > %q", pidFile, deadAtLaunch)),
				fake.Commit("a.txt", "work on a\n"),
			},
			w.finish("the file a.txt"),
		),
	)
	w.add(plan{id: "a"})
	w.serve()
	w.reaches("a", lifecycle.Building)
	waitForFile(t, pidFile)
	pid := readPIDFile(t, pidFile)
	killCleanup(t, pid, true)

	w.reply("a", lifecycle.Reply{Text: "retry", Now: true})
	w.openPull("a")

	if !exists(termFile) {
		t.Errorf("stubborn child did not receive SIGTERM before SIGKILL")
	}
	if !exists(deadAtLaunch) {
		t.Errorf("stubborn child was still alive when attempt 2 started")
	}
	if procAlive(pid) {
		t.Errorf("stubborn child %d survived SIGKILL", pid)
	}
}

// TestChildWriterNeverTouchesUnrelatedSession verifies that ending leftover
// children of a stopped session never signals a process carrying a different
// session ID.
func TestChildWriterNeverTouchesUnrelatedSession(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.childStop = childStopConfig{
		settle:    80 * time.Millisecond,
		termGrace: 200 * time.Millisecond,
		killGrace: time.Second,
		poll:      25 * time.Millisecond,
	}
	markerDir := t.TempDir()
	unrelatedPIDFile := filepath.Join(markerDir, "unrelated.pid")
	childPIDFile := filepath.Join(markerDir, "child.pid")

	// Start an unrelated process carrying a different SPINDLE_FAKE_SESSION value.
	unrelated := exec.Command("sh", "-c", fmt.Sprintf(
		`echo $$ > %q.tmp && mv %q.tmp %q; while true; do sleep 0.05; done`,
		unrelatedPIDFile, unrelatedPIDFile, unrelatedPIDFile,
	))
	unrelated.Env = append(os.Environ(), "SPINDLE_FAKE_SESSION=unrelated-other-session-id")
	unrelated.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	startCleanupCmd(t, unrelated, true)
	waitForFile(t, unrelatedPIDFile)
	unrelatedPID := readPIDFile(t, unrelatedPIDFile)

	spawnScript := fmt.Sprintf(
		`setsid sh -c 'trap "" TERM; echo $$ > %s.tmp && mv %s.tmp %s; while true; do sleep 0.05; done' </dev/null >/dev/null 2>&1 & while [ ! -e %s ]; do sleep 0.01; done`,
		childPIDFile, childPIDFile, childPIDFile, childPIDFile,
	)
	w.play("a",
		w.script([]fake.Step{
			fake.Exec("sh", "-c", spawnScript),
			fake.HangForever(),
		}),
		w.builds("a"),
	)
	w.add(plan{id: "a"})
	w.serve()
	w.reaches("a", lifecycle.Building)
	waitForFile(t, childPIDFile)
	childPID := readPIDFile(t, childPIDFile)
	killCleanup(t, childPID, true)

	w.reply("a", lifecycle.Reply{Text: "go on", Now: true})
	w.merge("a")
	w.gone("a")

	if procAlive(childPID) {
		t.Errorf("task child %d survived stop/cleanup", childPID)
	}
	if !procAlive(unrelatedPID) {
		t.Errorf("unrelated process %d with different session ID was killed", unrelatedPID)
	}
}

// TestChildWriterEndedInCleanUpAndRemoveWork verifies that leftover detached
// background children are terminated before worktree removal both through full
// cleanUp and when removeWork is invoked directly.
func TestChildWriterEndedInCleanUpAndRemoveWork(t *testing.T) {
	t.Parallel()
	t.Run("cleanUp", func(t *testing.T) {
		t.Parallel()
		w := newWorld(t)
		w.childStop = childStopConfig{
			settle:    80 * time.Millisecond,
			termGrace: 200 * time.Millisecond,
			killGrace: time.Second,
			poll:      25 * time.Millisecond,
		}
		markerDir := t.TempDir()
		pidFile := filepath.Join(markerDir, "cleanup-child.pid")
		spawnScript := fmt.Sprintf(
			`setsid sh -c 'trap "" TERM; echo $$ > %s.tmp && mv %s.tmp %s; while true; do sleep 0.05; done' </dev/null >/dev/null 2>&1 & while [ ! -e %s ]; do sleep 0.01; done`,
			pidFile, pidFile, pidFile, pidFile,
		)
		w.play("a", w.script([]fake.Step{
			fake.Exec("sh", "-c", spawnScript),
			fake.HangForever(),
		}))
		w.add(plan{id: "a"})
		w.serve()
		w.reaches("a", lifecycle.Building)
		waitForFile(t, pidFile)
		pid := readPIDFile(t, pidFile)
		killCleanup(t, pid, true)
		if !procAlive(pid) {
			t.Fatalf("detached child %d died before cleanup", pid)
		}

		if _, err := w.open().Cancel(context.Background(), "a"); err != nil {
			t.Fatalf("Cancel: %v", err)
		}
		w.gone("a")
		if procAlive(pid) {
			t.Errorf("detached child %d survived cleanUp", pid)
		}
	})

	t.Run("removeWork_direct", func(t *testing.T) {
		t.Parallel()
		w := newWorld(t)
		w.childStop = childStopConfig{
			settle:    80 * time.Millisecond,
			termGrace: 200 * time.Millisecond,
			killGrace: time.Second,
			poll:      25 * time.Millisecond,
		}
		w.play("a", w.builds("a"))
		w.add(plan{id: "a"})
		stop := w.serve()
		w.openPull("a")
		stop()

		rec := w.record("a")
		wt := w.worktree("a")
		w.merge("a")
		r := w.open()
		ctx := context.Background()
		tr, err := r.openTrunk(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := tr.Fetch(ctx); err != nil {
			t.Fatal(err)
		}
		v, err := r.readView(ctx, tr, nil)
		if err != nil {
			t.Fatal(err)
		}
		rec.State = lifecycle.Done

		markerDir := t.TempDir()
		pidFile := filepath.Join(markerDir, "removework-child.pid")
		cmd := exec.Command("sh", "-c", fmt.Sprintf(
			`trap "" TERM; echo $$ > %q.tmp && mv %q.tmp %q; while true; do sleep 0.05; done`,
			pidFile, pidFile, pidFile,
		))
		cmd.Dir = wt
		cmd.Env = append(os.Environ(), "SPINDLE_FAKE_SESSION="+rec.Session.ID)
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		doneWait := startCleanupCmd(t, cmd, true)
		waitForFile(t, pidFile)
		pid := readPIDFile(t, pidFile)

		j := &job{Repo: r, trunk: tr, view: v, record: rec}
		kept, err := j.removeWork(ctx, wt)
		if err != nil || kept != "" {
			t.Fatalf("removeWork = (%q, %v), want (\"\", nil)", kept, err)
		}
		<-doneWait
		if procAlive(pid) {
			t.Errorf("detached child %d survived removeWork", pid)
		}
		if exists(wt) {
			t.Errorf("worktree %s still exists after removeWork", wt)
		}
	})
}

// TestChildWriterRemoveWorkRefusesTerminalSession verifies that calling
// removeWork directly while a live ErrInTerminal session is open in the
// worktree refuses removal (returning kept) and never kills the terminal
// session's child processes.
func TestChildWriterRemoveWorkRefusesTerminalSession(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.childStop = childStopConfig{
		settle:    50 * time.Millisecond,
		termGrace: 150 * time.Millisecond,
		killGrace: time.Second,
		poll:      20 * time.Millisecond,
	}
	w.play("a", w.builds("a"))
	w.add(plan{id: "a"})
	stop := w.serve()
	w.openPull("a")
	stop()

	rec := w.record("a")
	wt := w.worktree("a")
	w.merge("a")
	r := w.open()
	ctx := context.Background()
	tr, err := r.openTrunk(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := tr.Fetch(ctx); err != nil {
		t.Fatal(err)
	}
	v, err := r.readView(ctx, tr, nil)
	if err != nil {
		t.Fatal(err)
	}
	rec.State = lifecycle.Done

	termRef := w.fake.OpenInTerminal(wt)
	markerDir := t.TempDir()
	termPIDFile := filepath.Join(markerDir, "term-child.pid")
	termChild := exec.Command("sh", "-c", fmt.Sprintf(
		`echo $$ > %q.tmp && mv %q.tmp %q; while true; do sleep 0.05; done`,
		termPIDFile, termPIDFile, termPIDFile,
	))
	termChild.Env = append(os.Environ(), "SPINDLE_FAKE_SESSION="+termRef.ID)
	termChild.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	startCleanupCmd(t, termChild, true)
	waitForFile(t, termPIDFile)
	termPID := readPIDFile(t, termPIDFile)

	j := &job{Repo: r, trunk: tr, view: v, record: rec}
	kept, err := j.removeWork(ctx, wt)
	if err != nil {
		t.Fatalf("removeWork err = %v, want nil (kept)", err)
	}
	if kept == "" || !strings.Contains(kept, termRef.ID) {
		t.Errorf("removeWork kept = %q, want mention of terminal session %s", kept, termRef.ID)
	}
	if !exists(wt) {
		t.Errorf("worktree %s was removed while terminal session was open", wt)
	}
	if !procAlive(termPID) {
		t.Errorf("terminal session's child %d was killed by removeWork", termPID)
	}
}

// TestChildWriterResumeTerminalSessionExcluded verifies that endSessions checks
// h.Stop on r.Resume before child cleanup, so a live ErrInTerminal session in
// r.Resume returns busyError and its children are never killed.
func TestChildWriterResumeTerminalSessionExcluded(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.childStop = childStopConfig{
		settle:    50 * time.Millisecond,
		termGrace: 150 * time.Millisecond,
		killGrace: time.Second,
		poll:      20 * time.Millisecond,
	}
	wt := t.TempDir()
	termRef := w.fake.OpenInTerminal(wt)

	markerDir := t.TempDir()
	pidFile := filepath.Join(markerDir, "resume-term.pid")
	child := exec.Command("sh", "-c", fmt.Sprintf(
		`echo $$ > %q.tmp && mv %q.tmp %q; while true; do sleep 0.05; done`,
		pidFile, pidFile, pidFile,
	))
	child.Env = append(os.Environ(), "SPINDLE_FAKE_SESSION="+termRef.ID)
	child.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	startCleanupCmd(t, child, true)
	waitForFile(t, pidFile)
	childPID := readPIDFile(t, pidFile)

	// Pass dir="" so Find is not used; only r.Resume seeds left.
	j := &job{
		Repo: w.open(),
		record: lifecycle.Record{
			Task:    "a",
			Harness: fake.Name,
			Resume:  lifecycle.Session{Harness: fake.Name, ID: termRef.ID},
		},
	}
	err := j.endSessions(context.Background(), "")
	var busy busyError
	if !errors.As(err, &busy) {
		t.Fatalf("endSessions = %v, want busyError for terminal r.Resume session", err)
	}
	if !procAlive(childPID) {
		t.Errorf("terminal r.Resume child %d was killed by endSessions", childPID)
	}
}

// TestChildWriterSeenJSONLAllAttemptsAndUnreadableRecovery verifies that
// readAllProofSessions reads every distinct valid session ID across nonces and
// corrupt lines, and that endSessions cleans up an earlier attempt's leftover
// child even when attempt.json is missing/damaged and r.Nonce is empty.
func TestChildWriterSeenJSONLAllAttemptsAndUnreadableRecovery(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.childStop = childStopConfig{
		settle:    50 * time.Millisecond,
		termGrace: 150 * time.Millisecond,
		killGrace: time.Second,
		poll:      20 * time.Millisecond,
	}
	wt := t.TempDir()
	if err := os.MkdirAll(inWorkspace(wt), 0o755); err != nil {
		t.Fatal(err)
	}
	seenContent := strings.Join([]string{
		`{"nonce":"nonce-1","session":"old-attempt-sess-1"}`,
		`{corrupt truncated line`,
		`{"nonce":"nonce-2","session":"old-attempt-sess-2"}`,
		`{"nonce":"nonce-2","session":"old-attempt-sess-1"}`,
		`{"nonce":"nonce-3","session":""}`,
		``,
	}, "\n")
	if err := os.WriteFile(inWorkspace(wt, seenFile), []byte(seenContent), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := readAllProofSessions(wt)
	if err != nil {
		t.Fatalf("readAllProofSessions: %v", err)
	}
	want := []string{"old-attempt-sess-1", "old-attempt-sess-2"}
	if !slices.Equal(got, want) {
		t.Fatalf("readAllProofSessions = %v, want %v", got, want)
	}

	// Also place a damaged attempt.json to simulate unreadable-record recovery.
	if err := os.WriteFile(inWorkspace(wt, attemptFile), []byte("{damaged"), 0o644); err != nil {
		t.Fatal(err)
	}

	markerDir := t.TempDir()
	pidFile := filepath.Join(markerDir, "old-attempt.pid")
	cmd := exec.Command("sh", "-c", fmt.Sprintf(
		`trap "" TERM; echo $$ > %q.tmp && mv %q.tmp %q; while true; do sleep 0.05; done`,
		pidFile, pidFile, pidFile,
	))
	cmd.Env = append(os.Environ(), "SPINDLE_FAKE_SESSION=old-attempt-sess-1")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	doneWait := startCleanupCmd(t, cmd, true)
	waitForFile(t, pidFile)
	pid := readPIDFile(t, pidFile)

	// Record has empty Harness, Session, Resume, and Nonce (unreadable recovery).
	j := &job{
		Repo:   w.open(),
		record: lifecycle.Record{Task: "a", Worktree: wt},
	}
	if err := j.endSessions(context.Background(), wt); err != nil {
		t.Fatalf("endSessions: %v", err)
	}
	<-doneWait
	if procAlive(pid) {
		t.Errorf("earlier-attempt child %d survived endSessions", pid)
	}
}

// TestChildWriterSharedPgrpDoesNotKillSelf verifies that a matching process
// sharing our own process group is signaled by PID only, never by -pgrp.
func TestChildWriterSharedPgrpDoesNotKillSelf(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	h := fake.Connect(w.Harness)
	sessID := "shared-pgrp-session-test"

	markerDir := t.TempDir()
	pidFile := filepath.Join(markerDir, "shared.pid")
	cmd := exec.Command("sh", "-c", fmt.Sprintf(
		`trap "" TERM; echo $$ > %q.tmp && mv %q.tmp %q; while true; do sleep 0.05; done`,
		pidFile, pidFile, pidFile,
	))
	cmd.Env = append(os.Environ(), "SPINDLE_FAKE_SESSION="+sessID)
	// Deliberately do NOT set Setpgid so the child shares our process group.
	doneWait := startCleanupCmd(t, cmd, false)
	waitForFile(t, pidFile)
	pid := readPIDFile(t, pidFile)

	groups := []sessionGroup{{harness: h, ids: map[string]struct{}{sessID: {}}}}
	cfg := childStopConfig{
		settle:    50 * time.Millisecond,
		termGrace: 150 * time.Millisecond,
		killGrace: time.Second,
		poll:      20 * time.Millisecond,
	}
	if err := endSessionChildren(context.Background(), groups, cfg); err != nil {
		t.Fatalf("endSessionChildren: %v", err)
	}
	<-doneWait
	if procAlive(pid) {
		t.Errorf("shared-pgrp child %d is still alive", pid)
	}
}

// TestChildWriterExcludesTerminalSession verifies that endSessions terminates
// leftover children of stopped background sessions without touching children of
// an ErrInTerminal session in the same worktree.
func TestChildWriterExcludesTerminalSession(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.childStop = childStopConfig{
		settle:    50 * time.Millisecond,
		termGrace: 150 * time.Millisecond,
		killGrace: time.Second,
		poll:      20 * time.Millisecond,
	}
	wt := t.TempDir()
	h := fake.Connect(w.Harness)
	markerDir := t.TempDir()
	bgPIDFile := filepath.Join(markerDir, "bg-child.pid")
	termPIDFile := filepath.Join(markerDir, "term-child.pid")

	spawnBG := fmt.Sprintf(
		`setsid sh -c 'trap "" TERM; echo $$ > %s.tmp && mv %s.tmp %s; while true; do sleep 0.05; done' </dev/null >/dev/null 2>&1 & while [ ! -e %s ]; do sleep 0.01; done`,
		bgPIDFile, bgPIDFile, bgPIDFile, bgPIDFile,
	)
	w.fake.Play(fake.Rule{Dir: wt, Scripts: []fake.Script{
		{Steps: []fake.Step{
			fake.Exec("sh", "-c", spawnBG),
			fake.HangForever(),
		}},
	}})
	termRef := w.fake.OpenInTerminal(wt)
	bgRef, err := h.Start(context.Background(), session.Launch{Dir: wt, Prompt: "bg"})
	if err != nil {
		t.Fatal(err)
	}
	waitForFile(t, bgPIDFile)
	bgPID := readPIDFile(t, bgPIDFile)
	killCleanup(t, bgPID, true)

	termChild := exec.Command("sh", "-c", fmt.Sprintf(
		`echo $$ > %q.tmp && mv %q.tmp %q; while true; do sleep 0.05; done`,
		termPIDFile, termPIDFile, termPIDFile,
	))
	termChild.Env = append(os.Environ(), "SPINDLE_FAKE_SESSION="+termRef.ID)
	termChild.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	startCleanupCmd(t, termChild, true)
	waitForFile(t, termPIDFile)
	termPID := readPIDFile(t, termPIDFile)

	j := &job{
		Repo:   w.open(),
		record: lifecycle.Record{Task: "a", Harness: fake.Name, Worktree: wt, Session: lifecycle.Session{Harness: fake.Name, ID: bgRef.ID}},
	}
	err = j.endSessions(context.Background(), wt)
	var busy busyError
	if !errors.As(err, &busy) {
		t.Fatalf("endSessions = %v, want busyError for terminal session", err)
	}
	if procAlive(bgPID) {
		t.Errorf("background session's detached child %d survived endSessions", bgPID)
	}
	if !procAlive(termPID) {
		t.Errorf("terminal session's child %d was killed by endSessions", termPID)
	}
}

// TestChildWriterSurvivingProcessReturnsBusyError covers uninterruptible
// D-state and EPERM stragglers, per-process error attribution, and Stop
// deadline expiry during child cleanup.
func TestChildWriterSurvivingProcessReturnsBusyError(t *testing.T) {
	t.Parallel()
	h := stubSessionHarness{key: "TEST_SESS_ID"}
	groups := []sessionGroup{{harness: h, ids: map[string]struct{}{"sess-1": {}}}}
	cfg := childStopConfig{
		settle:    20 * time.Millisecond,
		termGrace: 40 * time.Millisecond,
		killGrace: 40 * time.Millisecond,
		poll:      10 * time.Millisecond,
	}

	t.Run("D_state", func(t *testing.T) {
		t.Parallel()
		var sigs []syscall.Signal
		ops := childProcOps{
			ancestors: func() (map[int]struct{}, map[int]struct{}) { return nil, nil },
			scan: func([]sessionGroup, map[int]struct{}) ([]sessionProc, error) {
				return []sessionProc{{
					procStat:  procStat{pid: 42424, comm: "nfs-write", state: "D", ppid: 1, pgrp: 42424, start: "999"},
					sessionID: "sess-1",
				}}, nil
			},
			signal: func(_ sessionProc, sig syscall.Signal, _ map[int]struct{}) error {
				sigs = append(sigs, sig)
				return nil
			},
		}
		err := endSessionChildrenWith(context.Background(), groups, cfg, ops)
		var busy busyError
		if !errors.As(err, &busy) {
			t.Fatalf("err = %v, want busyError", err)
		}
		if !strings.Contains(busy.why, "42424") || !strings.Contains(busy.why, "state D") || !strings.Contains(busy.why, "sess-1") {
			t.Errorf("unexpected busy reason: %q", busy.why)
		}
		if len(sigs) != 2 || sigs[0] != syscall.SIGTERM || sigs[1] != syscall.SIGKILL {
			t.Errorf("signals = %v, want [SIGTERM SIGKILL]", sigs)
		}
	})

	t.Run("EPERM_per_process", func(t *testing.T) {
		t.Parallel()
		p1 := sessionProc{
			procStat:  procStat{pid: 51515, comm: "locked", state: "S", ppid: 1, pgrp: 51515, start: "123"},
			sessionID: "sess-1",
		}
		p2 := sessionProc{
			procStat:  procStat{pid: 51516, comm: "stuck", state: "D", ppid: 1, pgrp: 51516, start: "124"},
			sessionID: "sess-1",
		}
		ops := childProcOps{
			ancestors: func() (map[int]struct{}, map[int]struct{}) { return nil, nil },
			scan: func([]sessionGroup, map[int]struct{}) ([]sessionProc, error) {
				return []sessionProc{p1, p2}, nil
			},
			signal: func(p sessionProc, _ syscall.Signal, _ map[int]struct{}) error {
				if p.pid == p1.pid {
					return syscall.EPERM
				}
				return nil
			},
		}
		err := endSessionChildrenWith(context.Background(), groups, cfg, ops)
		var busy busyError
		if !errors.As(err, &busy) {
			t.Fatalf("err = %v, want busyError", err)
		}
		wantP1 := fmt.Sprintf("pid 51515 (locked, state S) of session sess-1 (%v)", syscall.EPERM)
		wantP2 := "pid 51516 (stuck, state D) of session sess-1"
		if !strings.Contains(busy.why, wantP1) || !strings.Contains(busy.why, wantP2) || strings.Contains(busy.why, wantP2+" (") {
			t.Errorf("unexpected per-process busy reason: %q", busy.why)
		}
	})

	t.Run("stop_deadline_expired", func(t *testing.T) {
		t.Parallel()
		w := newWorld(t)
		w.Limits.Stop = 150 * time.Millisecond
		w.childStop = childStopConfig{
			settle:    5 * time.Second,
			termGrace: 5 * time.Second,
			killGrace: 5 * time.Second,
			poll:      20 * time.Millisecond,
		}
		markerDir := t.TempDir()
		pidFile := filepath.Join(markerDir, "slow.pid")
		sessID := "deadline-sess-1"
		cmd := exec.Command("sh", "-c", fmt.Sprintf(
			`echo $$ > %q.tmp && mv %q.tmp %q; while true; do sleep 0.05; done`,
			pidFile, pidFile, pidFile,
		))
		cmd.Env = append(os.Environ(), "SPINDLE_FAKE_SESSION="+sessID)
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		startCleanupCmd(t, cmd, true)
		waitForFile(t, pidFile)

		j := &job{
			Repo:   w.open(),
			record: lifecycle.Record{Task: "a", Harness: fake.Name, Session: lifecycle.Session{Harness: fake.Name, ID: sessID}},
		}
		err := j.endSessions(context.Background(), "")
		var busy busyError
		if !errors.As(err, &busy) {
			t.Fatalf("endSessions = %v, want busyError when Stop deadline expires", err)
		}
	})
}

// TestChildWriterEmptyAndBrokenSessionIDNoOp verifies that harnesses without a
// SessionID env var (or broken harnesses that ignore getenv) are skipped safely.
func TestChildWriterEmptyAndBrokenSessionIDNoOp(t *testing.T) {
	t.Parallel()
	groups := []sessionGroup{
		{harness: noopSessionHarness{}, ids: map[string]struct{}{"s1": {}}},
		{harness: stubSessionHarness{key: "UNUSED_KEY", forceEmpty: true}, ids: map[string]struct{}{"s2": {}}},
		{harness: constantSessionHarness{id: "always-matches"}, ids: map[string]struct{}{"always-matches": {}}},
		{harness: stubSessionHarness{key: "TEST_KEY"}, ids: nil},
	}
	if got := filterSessionGroups(groups[:1]); len(got) != 0 {
		t.Errorf("noop harness not filtered: %d", len(got))
	}
	if got := filterSessionGroups(groups[2:3]); len(got) != 0 {
		t.Errorf("constant harness not filtered: %d", len(got))
	}
	if got := filterSessionGroups(groups[3:4]); len(got) != 0 {
		t.Errorf("empty ids group not filtered: %d", len(got))
	}
	if err := endSessionChildren(context.Background(), groups, childStopConfig{}); err != nil {
		t.Fatalf("endSessionChildren with empty/broken harnesses = %v, want nil", err)
	}
}

type stubSessionHarness struct {
	session.Harness
	key        string
	forceEmpty bool
}

func (h stubSessionHarness) SessionID(getenv func(string) string) string {
	v := getenv(h.key)
	if h.forceEmpty {
		return ""
	}
	return v
}

type noopSessionHarness struct{ session.Harness }

func (noopSessionHarness) SessionID(func(string) string) string { return "" }

type constantSessionHarness struct {
	session.Harness
	id string
}

func (h constantSessionHarness) SessionID(func(string) string) string { return h.id }
