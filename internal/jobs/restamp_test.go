package jobs

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/gitx"
	"github.com/stanlrt/spindle/internal/testutil"
)

// restampRepo makes a git repository with one commit and returns its root.
func restampRepo(t *testing.T) string {
	t.Helper()
	testutil.GitEnv(t)
	dir, err := os.MkdirTemp(testBase, "repo-")
	if err != nil {
		t.Fatal(err)
	}
	testutil.RunGit(t, dir, "init", "-q")
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	testutil.RunGit(t, dir, "add", "a.txt")
	testutil.RunGit(t, dir, "commit", "-q", "-m", "init")
	return dir
}

// superviseRepoJob writes a record whose Dir is repo and whose Tree is the
// snapshot taken now, then runs Supervise in process.
func superviseRepoJob(t *testing.T, jobsDir, repo string) (id, tree string, done <-chan int) {
	t.Helper()
	r, err := gitx.Open(repo)
	if err != nil {
		t.Fatal(err)
	}
	tree, err = r.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	id = "jrs" + strconv.FormatInt(time.Now().UnixNano()%1e9, 36)
	self := os.Getpid()
	writeJob(t, jobsDir, Job{
		ID:              id,
		Argv:            []string{"sh", "-c", "exit 0"},
		Dir:             repo,
		Tree:            tree,
		Budget:          time.Minute,
		Started:         time.Now(),
		SupervisorPID:   self,
		SupervisorStart: procStart(self),
		Log:             filepath.Join(jobsDir, id+".log"),
	})
	ch := make(chan int, 1)
	go func() { ch <- Supervise(context.Background(), jobsDir, id) }()
	return id, tree, ch
}

func waitCode(t *testing.T, done <-chan int) int {
	t.Helper()
	select {
	case code := <-done:
		return code
	case <-time.After(10 * time.Second):
		t.Fatal("Supervise did not return")
		return -1
	}
}

// A job that waited in the queue runs against the tree as it is when it
// starts, so the record's Tree is the snapshot taken at start.
func TestQueuedJobRestampedAtStart(t *testing.T) {
	repo := restampRepo(t)
	jobsDir := newJobsDir(t)
	release := make(chan struct{})
	var once sync.Once
	Admit = func(ctx context.Context, j *Job) error {
		<-release
		return nil
	}
	t.Cleanup(func() {
		Admit = nil
		once.Do(func() { close(release) })
	})

	id, before, done := superviseRepoJob(t, jobsDir, repo)
	waitFor(t, "job to be queued", func() bool {
		j, err := Get(jobsDir, id)
		return err == nil && j.QueuedAt != nil
	})
	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("two\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	r, err := gitx.Open(repo)
	if err != nil {
		t.Fatal(err)
	}
	want, err := r.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if want == before {
		t.Fatal("test setup: edit did not change the snapshot")
	}
	once.Do(func() { close(release) })
	if code := waitCode(t, done); code != 0 {
		t.Fatalf("Supervise code = %d, want 0", code)
	}
	got, err := Get(jobsDir, id)
	if err != nil {
		t.Fatal(err)
	}
	if got.Tree != want {
		t.Errorf("Tree = %q, want the snapshot at start %q (queued with %q)", got.Tree, want, before)
	}
	if got.RestampError != "" {
		t.Errorf("RestampError = %q, want none", got.RestampError)
	}
}

// A failed snapshot keeps the queued tree and records the failure on the
// record, so it shows beyond the job log.
func TestRestampFailureIsRecorded(t *testing.T) {
	jobsDir := newJobsDir(t)
	notRepo := t.TempDir()
	queued := time.Now()
	id := "jrf" + strconv.FormatInt(time.Now().UnixNano()%1e9, 36)
	writeJob(t, jobsDir, Job{
		ID:       id,
		Argv:     []string{"sh", "-c", "exit 0"},
		Dir:      notRepo,
		Tree:     "tree-before",
		QueuedAt: &queued,
		Started:  queued,
		Log:      filepath.Join(jobsDir, id+".log"),
	})
	job, err := Get(jobsDir, id)
	if err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	restampQueued(context.Background(), jobsDir, id, &job, &log)
	got, err := Get(jobsDir, id)
	if err != nil {
		t.Fatal(err)
	}
	if got.Tree != "tree-before" {
		t.Errorf("Tree = %q, want the queued tree kept", got.Tree)
	}
	if !strings.Contains(got.RestampError, "restamp: keeping tree tree-before") {
		t.Errorf("RestampError = %q, want the kept tree named", got.RestampError)
	}
	if !strings.Contains(log.String(), got.RestampError) {
		t.Errorf("job log = %q, want the same failure line", log.String())
	}
}

// A job that never queued keeps the tree it was started with.
func TestUnqueuedJobKeepsTree(t *testing.T) {
	repo := restampRepo(t)
	jobsDir := newJobsDir(t)
	id, before, done := superviseRepoJob(t, jobsDir, repo)
	if code := waitCode(t, done); code != 0 {
		t.Fatalf("Supervise code = %d, want 0", code)
	}
	got, err := Get(jobsDir, id)
	if err != nil {
		t.Fatal(err)
	}
	if got.QueuedAt != nil {
		t.Fatalf("QueuedAt = %v, want nil with Admit unset", got.QueuedAt)
	}
	if got.Tree != before {
		t.Errorf("Tree = %q, want %q", got.Tree, before)
	}
}
