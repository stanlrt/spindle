package jobs

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/testutil"
	"github.com/stanlrt/spindle/internal/workspace"
)

// newRepo makes a git repository without changing the working directory.
func newRepo(t *testing.T) string {
	t.Helper()
	testutil.GitEnv(t)
	repo := t.TempDir()
	if out, err := exec.Command("git", "-C", repo, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	repo, err := filepath.EvalSymlinks(repo)
	if err != nil {
		t.Fatal(err)
	}
	return repo
}

// registerRunRoot registers f for the test and removes it afterwards.
func registerRunRoot(t *testing.T, f func(cwd string) (string, bool, error)) {
	t.Helper()
	RegisterRunRoot(f)
	t.Cleanup(func() { RegisterRunRoot(nil) })
}

// awaitEnd waits until job id in dir has recorded an exit and its supervisor
// has exited.
func awaitEnd(t *testing.T, dir, id string) Job {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		j, err := Get(dir, id)
		if err == nil && j.ExitCode != nil && !supervisorAlive(j) {
			return j
		}
		if time.Now().After(deadline) {
			t.Fatalf("job %s did not end: %+v, %v", id, j, err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestRunRootSendsJobsAndStepToFoundRoot(t *testing.T) {
	withHostDir(t)
	bound := newRepo(t)
	here := newRepoHere(t)
	var gotCwd string
	registerRunRoot(t, func(cwd string) (string, bool, error) {
		gotCwd = cwd
		return bound, true, nil
	})
	var guardRoot string
	RegisterStepGuard(func(ctx context.Context, root, step string) error {
		guardRoot = root
		return nil
	})
	t.Cleanup(func() { RegisterStepGuard(nil) })

	var out, errb bytes.Buffer
	if code := runMain(context.Background(), []string{"--step", "s", "--", "true"}, &out, &errb); code != 0 {
		t.Fatalf("run: exit %d (stderr %q)", code, errb.String())
	}
	if gotCwd != here {
		t.Errorf("finder got cwd %q, want %q", gotCwd, here)
	}
	if guardRoot != bound {
		t.Errorf("step guard got root %q, want %q", guardRoot, bound)
	}
	dirs, err := JobDirs(bound)
	if err != nil {
		t.Fatal(err)
	}
	js, err := List(dirs[0])
	if err != nil || len(js) != 1 {
		t.Fatalf("jobs in bound root = %v, %v; want one", js, err)
	}
	t.Cleanup(func() { cleanupJob(t, dirs[0], js[0].ID) })
	awaitEnd(t, dirs[0], js[0].ID)
	hereDirs, err := JobDirs(here)
	if err != nil {
		t.Fatal(err)
	}
	if js, err := List(hereDirs[0]); err != nil || len(js) != 0 {
		t.Errorf("jobs in cwd repo = %v, %v; want none", js, err)
	}

	out.Reset()
	errb.Reset()
	if code := jobsMain(context.Background(), nil, &out, &errb); code != 0 {
		t.Fatalf("jobs: exit %d (stderr %q)", code, errb.String())
	}
	if !strings.Contains(out.String(), js[0].ID) {
		t.Errorf("jobs output %q lacks job %s", out.String(), js[0].ID)
	}

	out.Reset()
	errb.Reset()
	if code := logsMain(context.Background(), []string{js[0].ID}, &out, &errb); code != 0 {
		t.Errorf("logs: exit %d (stderr %q)", code, errb.String())
	}
}

func TestRunRootStartsOutsideJobInRoot(t *testing.T) {
	withHostDir(t)
	bound := newRepo(t)
	newRepoHere(t)
	registerRunRoot(t, func(string) (string, bool, error) { return bound, true, nil })
	RegisterStepGuard(nil)

	var out, errb bytes.Buffer
	if code := runMain(context.Background(), []string{"--", "sh", "-c", "pwd > where.txt"}, &out, &errb); code != 0 {
		t.Fatalf("run: exit %d (stderr %q)", code, errb.String())
	}
	dirs, err := JobDirs(bound)
	if err != nil {
		t.Fatal(err)
	}
	js, err := List(dirs[0])
	if err != nil || len(js) != 1 {
		t.Fatalf("jobs in bound root = %v, %v; want one", js, err)
	}
	t.Cleanup(func() { cleanupJob(t, dirs[0], js[0].ID) })
	awaitEnd(t, dirs[0], js[0].ID)
	got, err := os.ReadFile(filepath.Join(bound, "where.txt"))
	if err != nil {
		t.Fatalf("job did not run in the bound root: %v", err)
	}
	if strings.TrimSpace(string(got)) != bound {
		t.Errorf("job ran in %q, want %q", strings.TrimSpace(string(got)), bound)
	}
}

func TestRunRootInsideRootKeepsCwd(t *testing.T) {
	withHostDir(t)
	repo := newRepoHere(t)
	sub := filepath.Join(repo, "sub")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(sub)
	registerRunRoot(t, func(string) (string, bool, error) { return repo, true, nil })
	RegisterStepGuard(nil)

	r, wd, err := openHere()
	if err != nil {
		t.Fatal(err)
	}
	if r.Root != repo || wd != sub {
		t.Errorf("openHere = (%q, %q), want (%q, %q)", r.Root, wd, repo, sub)
	}
}

func TestRunRootFallsBackToCwd(t *testing.T) {
	cases := map[string]func(string) (string, bool, error){
		"no finder": nil,
		"not found": func(string) (string, bool, error) { return "", false, nil },
		"error":     func(string) (string, bool, error) { return "/nowhere", true, errors.New("boom") },
	}
	for name, f := range cases {
		t.Run(name, func(t *testing.T) {
			repo := newRepoHere(t)
			registerRunRoot(t, f)
			r, wd, err := openHere()
			if err != nil {
				t.Fatal(err)
			}
			if r.Root != repo || wd != repo {
				t.Errorf("openHere = (%q, %q), want (%q, %q)", r.Root, wd, repo, repo)
			}
		})
	}
}

func TestRunRootSymlinkedCwdKeepsCwd(t *testing.T) {
	repo := newRepo(t)
	sub := filepath.Join(repo, "sub")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(repo, link); err != nil {
		t.Fatal(err)
	}
	via := filepath.Join(link, "sub")
	t.Chdir(via)
	registerRunRoot(t, func(string) (string, bool, error) { return repo, true, nil })

	r, wd, err := openHere()
	if err != nil {
		t.Fatal(err)
	}
	if r.Root != repo || wd != via {
		t.Errorf("openHere = (%q, %q), want (%q, %q)", r.Root, wd, repo, via)
	}
}

func TestRunRootUnopenableRootFallsBackToCwd(t *testing.T) {
	repo := newRepoHere(t)
	notRepo := t.TempDir()
	registerRunRoot(t, func(string) (string, bool, error) { return notRepo, true, nil })

	r, wd, err := openHere()
	if err != nil {
		t.Fatal(err)
	}
	if r.Root != repo || wd != repo {
		t.Errorf("openHere = (%q, %q), want (%q, %q)", r.Root, wd, repo, repo)
	}
}

func TestRunRootStopReachesFoundRoot(t *testing.T) {
	withHostDir(t)
	bound := newRepo(t)
	newRepoHere(t)
	registerRunRoot(t, func(string) (string, bool, error) { return bound, true, nil })
	RegisterStepGuard(nil)

	var out, errb bytes.Buffer
	if code := runMain(context.Background(), []string{"--", "sleep", "30"}, &out, &errb); code != 0 {
		t.Fatalf("run: exit %d (stderr %q)", code, errb.String())
	}
	dirs, err := JobDirs(bound)
	if err != nil {
		t.Fatal(err)
	}
	js, err := List(dirs[0])
	if err != nil || len(js) != 1 {
		t.Fatalf("jobs in bound root = %v, %v; want one", js, err)
	}
	id := js[0].ID
	t.Cleanup(func() { cleanupJob(t, dirs[0], id) })
	awaitStart(dirs[0], id, 5*time.Second)

	out.Reset()
	errb.Reset()
	if code := stopMain(context.Background(), []string{id}, &out, &errb); code != 0 {
		t.Fatalf("stop: exit %d (stderr %q)", code, errb.String())
	}
	if want := "stopped job " + id + "\n"; out.String() != want {
		t.Errorf("stop stdout = %q, want %q", out.String(), want)
	}
	awaitEnd(t, dirs[0], id)
}

func TestRunRootAcceptsSweepError(t *testing.T) {
	withHostDir(t)
	bound := newRepo(t)
	here := newRepoHere(t)
	registerRunRoot(t, func(string) (string, bool, error) { return bound, true, errors.New("sweep") })
	RegisterStepGuard(nil)

	var out, errb bytes.Buffer
	if code := runMain(context.Background(), []string{"--", "true"}, &out, &errb); code != 0 {
		t.Fatalf("run: exit %d (stderr %q)", code, errb.String())
	}
	dirs, err := JobDirs(bound)
	if err != nil {
		t.Fatal(err)
	}
	js, err := List(dirs[0])
	if err != nil || len(js) != 1 {
		t.Fatalf("jobs in found root = %v, %v; want one", js, err)
	}
	t.Cleanup(func() { cleanupJob(t, dirs[0], js[0].ID) })
	awaitEnd(t, dirs[0], js[0].ID)
	hereDirs, err := JobDirs(here)
	if err != nil {
		t.Fatal(err)
	}
	if js, err := List(hereDirs[0]); err != nil || len(js) != 0 {
		t.Errorf("jobs in cwd repo = %v, %v; want none", js, err)
	}
}

func TestJobDirs(t *testing.T) {
	withHostDir(t)
	repo := newRepo(t)
	scratch, err := workspace.Scratch(repo)
	if err != nil {
		t.Fatal(err)
	}
	scratchJobs := filepath.Join(scratch, "jobs")

	got, err := JobDirs(repo)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0] != scratchJobs {
		t.Errorf("no current run: JobDirs = %q, want [%q]", got, scratchJobs)
	}

	runDir := filepath.Join(repo, workspace.Dir, "runs", "r9")
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, workspace.Dir, workspace.CurrentFile), []byte("r9\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err = JobDirs(repo)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{filepath.Join(runDir, "jobs"), scratchJobs}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("current run r9: JobDirs = %q, want %q", got, want)
	}
}
