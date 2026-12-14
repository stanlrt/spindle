package state

import (
	"bytes"
	"context"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/gitx"
	"github.com/stanlrt/spindle/internal/testutil"
)

// frictionRepo makes a git repo with one run holding the given events and
// chdirs into it, so LedgerCommand reads the active run.
func frictionRepo(t *testing.T, runID string, evs []LedgerEvent) {
	t.Helper()
	testutil.GitEnv(t)
	repoDir := t.TempDir()
	if out, err := exec.Command("git", "-C", repoDir, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	repo, err := gitx.Open(repoDir)
	if err != nil {
		t.Fatal(err)
	}
	s, err := NewRun(repo.Root, newRunState(runID))
	if err != nil {
		t.Fatal(err)
	}
	for _, ev := range evs {
		if err := s.AppendLedger(ev); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(repo.Root)
}

var frictionEvents = []LedgerEvent{
	{Time: time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC), Kind: KindNote, Step: "final/review", Text: "approved"},
	{Time: time.Date(2026, 12, 13, 10, 1, 0, 0, time.UTC), Kind: KindFriction, Step: "task-3.2/implement", Task: "3.2", Text: "flock waited 40s"},
	{Time: time.Date(2026, 12, 13, 10, 2, 0, 0, time.UTC), Kind: KindEscalation, Step: "task-2/implement", Task: "2", Text: "tier 2 to 3"},
	{Time: time.Date(2026, 12, 13, 10, 3, 0, 0, time.UTC), Kind: KindFriction, Step: "task-3.2/test", Task: "3.2", Text: "test log truncated"},
}

func TestLedgerFrictionKindConstant(t *testing.T) {
	if KindFriction != "friction" {
		t.Fatalf("KindFriction = %q, want %q", KindFriction, "friction")
	}
}

func TestLedgerFrictionPrintsOnlyFrictionEvents(t *testing.T) {
	frictionRepo(t, "20261213-093000-friction", frictionEvents)

	var out, errb bytes.Buffer
	code := LedgerCommand().Run(context.Background(), []string{"--friction"}, &out, &errb)
	if code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errb.String())
	}
	want := "2026-12-13T10:01:00Z task-3.2/implement: flock waited 40s\n" +
		"2026-12-13T10:03:00Z task-3.2/test: test log truncated\n"
	if out.String() != want {
		t.Fatalf("stdout = %q, want %q", out.String(), want)
	}
}

func TestLedgerFrictionWithRun(t *testing.T) {
	testutil.GitEnv(t)
	repoDir := t.TempDir()
	if out, err := exec.Command("git", "-C", repoDir, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	repo, err := gitx.Open(repoDir)
	if err != nil {
		t.Fatal(err)
	}
	first, err := CreateRun(repo.Root, newRunState("20261213-093000-friction"))
	if err != nil {
		t.Fatal(err)
	}
	for _, ev := range frictionEvents {
		if err := first.AppendLedger(ev); err != nil {
			t.Fatal(err)
		}
	}
	// The second run becomes the current one, so --run must pick the first.
	if _, err := NewRun(repo.Root, newRunState("20261213-100000-other")); err != nil {
		t.Fatal(err)
	}
	active, err := Active(repo.Root)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(active.Dir) != "20261213-100000-other" {
		t.Fatalf("active run = %s, want the second run", active.Dir)
	}
	t.Chdir(repo.Root)

	var out, errb bytes.Buffer
	code := LedgerCommand().Run(context.Background(),
		[]string{"--friction", "--run", "20261213-093000-friction"}, &out, &errb)
	if code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errb.String())
	}
	if n := strings.Count(out.String(), "\n"); n != 2 {
		t.Fatalf("got %d lines, want 2: %q", n, out.String())
	}
}

func TestLedgerFrictionNoEventsPrintsNothing(t *testing.T) {
	frictionRepo(t, "20261213-093000-friction", frictionEvents[:1])

	var out, errb bytes.Buffer
	code := LedgerCommand().Run(context.Background(), []string{"--friction"}, &out, &errb)
	if code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errb.String())
	}
	if out.Len() != 0 {
		t.Fatalf("stdout = %q, want empty", out.String())
	}
}

func TestLedgerFrictionWithMdExitsTwo(t *testing.T) {
	frictionRepo(t, "20261213-093000-friction", frictionEvents)

	var out, errb bytes.Buffer
	code := LedgerCommand().Run(context.Background(), []string{"--friction", "--md"}, &out, &errb)
	if code != 2 {
		t.Fatalf("exit %d, want 2", code)
	}
	if !strings.Contains(errb.String(), "--friction and --md do not combine") {
		t.Fatalf("stderr = %q", errb.String())
	}
	if out.Len() != 0 {
		t.Fatalf("stdout = %q, want empty", out.String())
	}
}
