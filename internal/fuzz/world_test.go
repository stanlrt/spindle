package fuzz

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/config"
	"github.com/stanlrt/spindle/internal/jobs"
	"github.com/stanlrt/spindle/internal/model"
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

var t0 = time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)

func TestWorldBenignRunsFinish(t *testing.T) {
	for seed := uint64(1); seed <= 20; seed++ {
		sc := GenScenario(NewSource(Script(seed, 128)), 4)
		w, err := NewWorld(GraphMachine{}, worldConfig(t), sc, t0)
		if err != nil {
			t.Fatal(err)
		}
		if r := Run(w, NewDriver(NewSource(nil), Benign), 300); r.End != EndDone || len(r.Violations) > 0 {
			t.Fatalf("seed %d: end %s, %v\n%s", seed, r.End, r.Violations, strings.Join(r.Trace, "\n"))
		}
	}
}

func TestWorldFailedCheckStartsFix(t *testing.T) {
	sc := Scenario{Type: "test", Slug: "fuzz-run", Leaves: []TaskSpec{{ID: "1.1", Files: []string{"a.txt"}}}}
	w, err := NewWorld(GraphMachine{}, worldConfig(t), sc, t0)
	if err != nil {
		t.Fatal(err)
	}
	stepTo := func(id string, o Outcome) {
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
	stepTo("plan-review", Outcome{Status: model.StatusPass})
	stepTo("task-1.1/implement", Outcome{Status: model.StatusDone, Writes: []string{"a.txt"}})
	stepTo("task-1.1/code-check", Outcome{Exit: 1})
	stepTo("task-1.1/fix-1", Outcome{Status: model.StatusDone, Writes: []string{"a.txt"}})
}
