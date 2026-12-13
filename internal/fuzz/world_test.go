package fuzz

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/config"
	"github.com/stanlrt/spindle/internal/fuzz/oracle"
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

func TestWorldFailedCheckStartsFix(t *testing.T) {
	sc := Scenario{Type: "test", Slug: "fuzz-run", Leaves: []TaskSpec{{ID: "1.1", Files: []string{"a.txt"}}}}
	w, err := NewWorld(GraphMachine{}, worldConfig(t), sc, GraphStart)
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

// Known-failing masking reads the dirty paths out of the graph's human/stuck
// reason. If the graph rewords it, the paths stop parsing and Match falls
// back to features alone; this test then fails. Graph seed 323 ends at
// human/stuck with c.txt uncommitted after a result landed under a chase.
func TestWorldStuckPathsParse(t *testing.T) {
	script, err := ReadCorpus(filepath.Join("testdata", "fuzz", "FuzzGraph", "seed-323"))
	if err != nil {
		t.Fatal(err)
	}
	r := runGraphScript(t, script)
	k, err := oracle.ParseKnownFailing("D1 | stuck | result-under-chase | uncommitted paths | - | r\n")
	if err != nil {
		t.Fatal(err)
	}
	var stuck []oracle.Violation
	for _, v := range r.Violations {
		if v.Invariant == oracle.Stuck {
			stuck = append(stuck, v)
		}
	}
	if len(stuck) != 1 || r.End != EndStuck {
		t.Fatalf("end %s, stuck violations %v; want one stuck run", r.End, stuck)
	}
	v := stuck[0]
	if !strings.HasSuffix(v.Detail, "uncommitted paths: c.txt") {
		t.Fatalf("stuck detail %q; want it to list c.txt", v.Detail)
	}
	if got := k.Match(v, r.Facts()); !slices.Equal(got, []string{"D1"}) {
		t.Errorf("with the episode's fault paths %v: Match = %v, want [D1]", r.FeaturePaths, got)
	}
	// Paths that do not hold c.txt must not mask it: this fails if the
	// paths no longer parse and Match falls back to features alone.
	other := oracle.Facts{Features: r.Features, Paths: map[string][]string{FeatResultUnderChase: {"z.txt"}}, Level: r.Level}
	if got := k.Match(v, other); len(got) != 0 {
		t.Errorf("with fault paths that miss c.txt: Match = %v, want none", got)
	}
}
