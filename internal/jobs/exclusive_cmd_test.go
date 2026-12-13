//go:build unix

package jobs

import (
	"bytes"
	"context"
	"os"
	"strings"
	"testing"
	"time"
)

func TestRunExclusiveFlagRejectsRelative(t *testing.T) {
	repo := newRepoHere(t)
	var out, errb bytes.Buffer
	args := []string{"--exclusive", "ok-name", "--exclusive", "rel/x.lock", "--", "true"}
	if code := runMain(context.Background(), args, &out, &errb); code != 2 {
		t.Fatalf("exit %d, want 2 (stderr %q)", code, errb.String())
	}
	want := `spindle run: exclusive "rel/x.lock": want a name of 1-64 characters of [a-z0-9._-] or an absolute path` + "\n"
	if errb.String() != want {
		t.Errorf("stderr = %q, want %q", errb.String(), want)
	}
	dirs, err := jobDirs(repo)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range dirs {
		if js, err := List(d); err != nil || len(js) != 0 {
			t.Errorf("jobs in %s = %v, %v; want none", d, js, err)
		}
	}
}

func TestJobsListsExclusive(t *testing.T) {
	repo := newRepoHere(t)
	dirs, err := jobDirs(repo)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dirs[0], 0o755); err != nil {
		t.Fatal(err)
	}
	writeJob(t, dirs[0], Job{
		ID: "j1", Step: "s", Argv: []string{"true"}, Started: time.Now(),
		Exclusive: []string{"a"}, ExclusiveInherited: []string{"b"},
	})
	var out, errb bytes.Buffer
	if code := jobsMain(context.Background(), nil, &out, &errb); code != 0 {
		t.Fatalf("exit %d (stderr %q)", code, errb.String())
	}
	if !strings.Contains(out.String(), "excl=a,^b") {
		t.Errorf("jobs output lacks excl=a,^b:\n%s", out.String())
	}
}

func TestIdleNoteNamesHeldExclusives(t *testing.T) {
	got := idleWaitsOn(nil, &Job{Exclusive: []string{"a", "b"}})
	if got != `holds exclusive "a", "b"` {
		t.Errorf("WaitsOn = %q, want no leading separator and %q", got, `holds exclusive "a", "b"`)
	}
	if got := idleWaitsOn(nil, &Job{}); strings.Contains(got, "holds") {
		t.Errorf("WaitsOn = %q for a job with no names", got)
	}
}

func TestJobsJSONCarriesExclusive(t *testing.T) {
	repo := newRepoHere(t)
	dirs, err := jobDirs(repo)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dirs[0], 0o755); err != nil {
		t.Fatal(err)
	}
	writeJob(t, dirs[0], Job{
		ID: "j1", Step: "s", Argv: []string{"true"}, Started: time.Now(),
		Exclusive: []string{"a"}, ExclusiveInherited: []string{"b"},
	})
	var out, errb bytes.Buffer
	if code := jobsMain(context.Background(), []string{"--json"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d (stderr %q)", code, errb.String())
	}
	for _, want := range []string{`"exclusive": [`, `"exclusive_inherited": [`} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("jobs --json lacks %s:\n%s", want, out.String())
		}
	}
}

func TestRunExclusiveFlagRepeats(t *testing.T) {
	withHostDir(t)
	repo := newRepoHere(t)
	var out, errb bytes.Buffer
	args := []string{"--exclusive", "a", "--exclusive", "b", "--", "true"}
	if code := runMain(context.Background(), args, &out, &errb); code != 0 {
		t.Fatalf("exit %d (stderr %q)", code, errb.String())
	}
	dirs, err := jobDirs(repo)
	if err != nil {
		t.Fatal(err)
	}
	js, err := List(dirs[0])
	if err != nil || len(js) != 1 {
		t.Fatalf("jobs = %v, %v; want one", js, err)
	}
	t.Cleanup(func() { cleanupJob(t, dirs[0], js[0].ID) })
	if got := strings.Join(js[0].Exclusive, ","); got != "a,b" {
		t.Errorf("Exclusive = %q, want a,b", got)
	}
}
