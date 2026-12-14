//go:build unix

package jobs

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// shortWaitPoll shortens waitPoll for one test.
func shortWaitPoll(t *testing.T) {
	t.Helper()
	old := waitPoll
	waitPoll = 10 * time.Millisecond
	t.Cleanup(func() { waitPoll = old })
}

// endedRecord is a record of a job that ended with code.
func endedRecord(id string, code int) Job {
	now := time.Now()
	return Job{ID: id, Step: "s", Started: now, Ended: &now, ExitCode: &code, Log: "/logs/" + id + ".log"}
}

// aliveRecord is a record whose supervisor is this test process, so Alive holds.
func aliveRecord(id string) Job {
	return Job{
		ID: id, Step: "s", Started: time.Now(), Log: "/logs/" + id + ".log",
		SupervisorPID: os.Getpid(), SupervisorStart: procStart(os.Getpid()),
	}
}

func waitJobDirs(t *testing.T) []string {
	t.Helper()
	root := t.TempDir()
	dirs := []string{filepath.Join(root, "run"), filepath.Join(root, "scratch")}
	for _, d := range dirs {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return dirs
}

func TestWaitJobsExitCodes(t *testing.T) {
	shortWaitPoll(t)
	dirs := waitJobDirs(t)
	writeJob(t, dirs[0], endedRecord("jok", 0))
	writeJob(t, dirs[1], endedRecord("jthree", 3)) // found in the second dir
	writeJob(t, dirs[0], endedRecord("jfive", 5))
	stopped := endedRecord("jstopped", ExitStopped)
	stopped.Stopped = true
	writeJob(t, dirs[0], stopped)
	writeJob(t, dirs[0], Job{ID: "jlost", Step: "s", Started: time.Now(), Log: "/logs/jlost.log"})
	// late ends between polls: alive at the first read, ended later.
	writeJob(t, dirs[0], aliveRecord("jlate"))
	done := make(chan struct{})
	go func() {
		defer close(done)
		time.Sleep(50 * time.Millisecond)
		if err := writeRecord(dirs[0], endedRecord("jlate", 0)); err != nil {
			t.Error(err)
		}
	}()

	var out bytes.Buffer
	code := WaitJobs(context.Background(), dirs, []string{"jok", "jlate", "jthree", "jstopped", "jfive", "jlost"}, 10*time.Second, &out)
	<-done
	if code != 3 {
		t.Errorf("code = %d, want 3 (first non-zero in argument order)", code)
	}
	want := "jok exit 0 log /logs/jok.log\n" +
		"jlate exit 0 log /logs/jlate.log\n" +
		"jthree exit 3 log /logs/jthree.log\n" +
		"jstopped stopped log /logs/jstopped.log\n" +
		"jfive exit 5 log /logs/jfive.log\n" +
		"jlost lost log /logs/jlost.log\n"
	if out.String() != want {
		t.Errorf("output =\n%s\nwant\n%s", out.String(), want)
	}

	// A job with no exit code of its own counts as exit 1.
	out.Reset()
	if code := WaitJobs(context.Background(), dirs, []string{"jok", "jstopped", "jfive"}, time.Second, &out); code != 1 {
		t.Errorf("stopped first: code = %d, want 1", code)
	}
	out.Reset()
	if code := WaitJobs(context.Background(), dirs, []string{"jok"}, time.Second, &out); code != 0 {
		t.Errorf("all zero: code = %d, want 0", code)
	}
}

func TestWaitJobsTimeout(t *testing.T) {
	shortWaitPoll(t)
	dirs := waitJobDirs(t)
	writeJob(t, dirs[0], aliveRecord("ja"))
	writeJob(t, dirs[0], endedRecord("jdone", 0))
	writeJob(t, dirs[1], aliveRecord("jb"))
	var out bytes.Buffer
	start := time.Now()
	code := WaitJobs(context.Background(), dirs, []string{"ja", "jdone", "jb"}, 100*time.Millisecond, &out)
	if code != 124 {
		t.Errorf("code = %d, want 124", code)
	}
	if want := "still running; run spindle wait again: ja jb\n"; out.String() != want {
		t.Errorf("output = %q, want %q", out.String(), want)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("returned after %v, want about the 100ms timeout", d)
	}
}

func TestWaitJobsUnknown(t *testing.T) {
	dirs := waitJobDirs(t)
	writeJob(t, dirs[0], aliveRecord("ja"))
	var out bytes.Buffer
	start := time.Now()
	code := WaitJobs(context.Background(), dirs, []string{"ja", "jnope"}, time.Minute, &out)
	if code != 2 {
		t.Errorf("code = %d, want 2", code)
	}
	if want := "spindle wait: unknown job jnope\n"; out.String() != want {
		t.Errorf("output = %q, want %q", out.String(), want)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("returned after %v, want at once", d)
	}
}

func TestRunGuardRefuses(t *testing.T) {
	repo := newRepoHere(t)
	var gotRoot, gotStep string
	RegisterStepGuard(func(ctx context.Context, root, step string) error {
		gotRoot, gotStep = root, step
		return errors.New("unknown step bogus")
	})
	t.Cleanup(func() { RegisterStepGuard(nil) })

	var out, errb bytes.Buffer
	if code := runMain(context.Background(), []string{"--step", "bogus", "--", "true"}, &out, &errb); code != 2 {
		t.Fatalf("exit %d, want 2 (stderr %q)", code, errb.String())
	}
	if want := "spindle run: unknown step bogus\n"; errb.String() != want {
		t.Errorf("stderr = %q, want %q", errb.String(), want)
	}
	if gotRoot != repo || gotStep != "bogus" {
		t.Errorf("guard got (%q, %q), want (%q, %q)", gotRoot, gotStep, repo, "bogus")
	}
	dirs, err := JobDirs(repo)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range dirs {
		if js, err := List(d); err != nil || len(js) != 0 {
			t.Errorf("jobs in %s = %v, %v; want none", d, js, err)
		}
	}
}

func TestRunDedupe(t *testing.T) {
	withHostDir(t)
	repo := newRepoHere(t)
	RegisterStepGuard(nil)
	dirs, err := JobDirs(repo)
	if err != nil {
		t.Fatal(err)
	}
	args := []string{"--step", "s", "--", "sleep", "30"}

	var out, errb bytes.Buffer
	if code := runMain(context.Background(), args, &out, &errb); code != 0 {
		t.Fatalf("first run: exit %d (stderr %q)", code, errb.String())
	}
	js, err := List(dirs[0])
	if err != nil || len(js) != 1 {
		t.Fatalf("jobs = %v, %v; want one", js, err)
	}
	first := js[0]
	t.Cleanup(func() { cleanupJob(t, dirs[0], first.ID) })

	out.Reset()
	errb.Reset()
	if code := runMain(context.Background(), args, &out, &errb); code != 0 {
		t.Fatalf("second run: exit %d (stderr %q)", code, errb.String())
	}
	want := "job " + first.ID + " already running for s; spindle wait " + first.ID + "\n"
	if out.String() != want {
		t.Errorf("stdout = %q, want %q", out.String(), want)
	}
	if js, err := List(dirs[0]); err != nil || len(js) != 1 {
		t.Fatalf("after dedupe: jobs = %v, %v; want one", js, err)
	}

	// A different tree is a different job.
	if err := os.WriteFile(filepath.Join(repo, "changed.txt"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errb.Reset()
	if code := runMain(context.Background(), args, &out, &errb); code != 0 {
		t.Fatalf("third run: exit %d (stderr %q)", code, errb.String())
	}
	js, err = List(dirs[0])
	if err != nil || len(js) != 2 {
		t.Fatalf("after tree change: jobs = %v, %v; want two", js, err)
	}
	for _, j := range js {
		if j.ID != first.ID {
			id := j.ID
			t.Cleanup(func() { cleanupJob(t, dirs[0], id) })
		}
	}
}

// TestRunDedupeConcurrent pins the dedupe under the start lock: two runs of
// the same step, argv and tree at once give one job, and the other run reports
// it already running.
func TestRunDedupeConcurrent(t *testing.T) {
	withHostDir(t)
	repo := newRepoHere(t)
	RegisterStepGuard(nil)
	dirs, err := JobDirs(repo)
	if err != nil {
		t.Fatal(err)
	}
	args := []string{"--step", "s", "--", "sleep", "30"}

	type result struct {
		code      int
		out, errs string
	}
	results := make(chan result, 2)
	start := make(chan struct{})
	for range 2 {
		go func() {
			<-start
			var out, errb bytes.Buffer
			code := runMain(context.Background(), args, &out, &errb)
			results <- result{code, out.String(), errb.String()}
		}()
	}
	close(start)
	dups := 0
	for range 2 {
		r := <-results
		if r.code != 0 {
			t.Errorf("run: exit %d (stderr %q)", r.code, r.errs)
		}
		if strings.Contains(r.out, "already running") {
			dups++
		}
	}
	js, err := List(dirs[0])
	for _, j := range js {
		id := j.ID
		t.Cleanup(func() { cleanupJob(t, dirs[0], id) })
	}
	if err != nil || len(js) != 1 {
		t.Fatalf("jobs = %v, %v; want one", js, err)
	}
	if dups != 1 {
		t.Errorf("%d runs printed already running, want 1", dups)
	}
}

// TestWaitJobsEndRace pins a job that ends between the record read and the
// Alive check: the stale copy has no Ended and no live process, but the record
// on disk has the real exit code. The job must not be reported lost.
func TestWaitJobsEndRace(t *testing.T) {
	dirs := waitJobDirs(t)
	writeJob(t, dirs[0], endedRecord("jrace", 0))
	stale := endedRecord("jrace", 0)
	stale.Ended, stale.ExitCode = nil, nil // read before the supervisor wrote the end
	writeJob(t, dirs[0], Job{ID: "jlost", Step: "s", Started: time.Now(), Log: "/logs/jlost.log"})

	var jobs []Job
	for _, j := range []Job{stale, {ID: "jlost", Step: "s", Log: "/logs/jlost.log"}} {
		got, ended, err := settle(dirs, j)
		if err != nil || !ended {
			t.Fatalf("settle(%s) = ended %v, err %v; want ended", j.ID, ended, err)
		}
		jobs = append(jobs, got)
	}
	var out bytes.Buffer
	if code := printEnded(jobs, &out); code != 1 {
		t.Errorf("code = %d, want 1 (from the lost job only)", code)
	}
	want := "jrace exit 0 log /logs/jrace.log\njlost lost log /logs/jlost.log\n"
	if out.String() != want {
		t.Errorf("output = %q, want %q", out.String(), want)
	}
}
