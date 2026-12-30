package fuzz

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/config"
	"github.com/stanlrt/spindle/internal/jobs"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/state"
)

// TestMain marks inherited descriptors close-on-exec first (-fuzz starts
// workers), then points HOME and XDG_CONFIG_HOME at a temp dir so no user
// config reaches config.Load.
func TestMain(m *testing.M) {
	jobs.MarkCloseOnExec()
	dir, err := os.MkdirTemp("", "spindle-fuzz-home-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Setenv("HOME", dir)
	os.Setenv("XDG_CONFIG_HOME", dir)
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

// worldConfig is ConfigFor(t.TempDir()); it fails the test on error.
func worldConfig(t testing.TB) *config.Config {
	t.Helper()
	cfg, err := ConfigFor(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func TestWorldBenignRunsFinish(t *testing.T) {
	for seed := uint64(1); seed <= 20; seed++ {
		sc := GenScenario(NewSource(Script(seed, 128)), 4)
		w, err := NewWorld(GraphMachine{}, worldConfig(t), sc, GraphStart)
		if err != nil {
			t.Fatal(err)
		}
		if r := Run(w, NewDriver(NewSource(nil), Benign), 300); r.End != EndDone || len(r.Violations) > 0 {
			t.Fatalf("seed %d: end %s, %v\n%s", seed, r.End, r.Violations, strings.Join(r.Trace, "\n"))
		}
	}
}

// finishReady runs the ready step id with outcome o, failing the test when
// the step is not ready.
func finishReady(t *testing.T, w *World, id string, o Outcome) {
	t.Helper()
	d, err := w.Next()
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range d.Ready {
		if a.Step.ID == id {
			if err := w.Finish(a.Step, o); err != nil {
				t.Fatal(err)
			}
			return
		}
	}
	t.Fatalf("%s not ready: %+v", id, d)
}

// oneLeafWorld is the world of one leaf 1.1 that writes a.txt.
func oneLeafWorld(t *testing.T) *World {
	t.Helper()
	sc := Scenario{Type: "test", Slug: "fuzz-run", Leaves: []TaskSpec{{ID: "1.1", Files: []string{"a.txt"}}}}
	w, err := NewWorld(GraphMachine{}, worldConfig(t), sc, GraphStart)
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func TestWorldFailedCheckStartsFix(t *testing.T) {
	w := oneLeafWorld(t)
	finishReady(t, w, "plan-review", Outcome{Status: model.StatusPass})
	finishReady(t, w, "task-1.1/implement", Outcome{Status: model.StatusDone, Writes: []string{"a.txt"}})
	finishReady(t, w, "task-1.1/code-check", Outcome{Exit: 1})
	finishReady(t, w, "task-1.1/fix-1", Outcome{Status: model.StatusDone, Writes: []string{"a.txt"}})
}

// TestWorldStaleFailedCheckRechecks: a failed code check whose scope changed
// while its job ran is archived, opens no fix and is checked again (R2).
func TestWorldStaleFailedCheckRechecks(t *testing.T) {
	w := oneLeafWorld(t)
	finishReady(t, w, "plan-review", Outcome{Status: model.StatusPass})
	finishReady(t, w, "task-1.1/implement", Outcome{Status: model.StatusDone, Writes: []string{"a.txt"}})
	finishReady(t, w, "task-1.1/code-check", Outcome{Exit: 1})
	w.write([]string{"a.txt"}) // the scope changes while the check's job has ended
	d, err := w.Next()
	if err != nil {
		t.Fatal(err)
	}
	var ready []string
	for _, a := range d.Ready {
		ready = append(ready, a.Step.ID)
	}
	if slices.ContainsFunc(ready, func(id string) bool { return strings.HasPrefix(id, "task-1.1/fix-") }) {
		t.Fatalf("stale failure opened a fix: ready %v", ready)
	}
	if !slices.Contains(ready, "task-1.1/code-check") {
		t.Fatalf("stale failure not checked again: ready %v", ready)
	}
	archived := 0
	for k := range w.run.Steps {
		if strings.HasPrefix(k, "task-1.1/code-check"+state.ArchiveMarker) {
			archived++
		}
	}
	if archived != 1 {
		t.Errorf("%d archived code-check records, want 1", archived)
	}
}
