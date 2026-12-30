package lifecycle

import (
	"flag"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/chart"
)

var update = flag.Bool("update", false, "write the golden files")

// Each pair without a row that always fires must stand in the list, and no
// other pair may.
func TestIgnoredListIsExact(t *testing.T) {
	always := map[State]map[Event]bool{}
	for _, tr := range taskChart(table).Transitions {
		s := stateOf(tr.Source)
		if always[s] == nil {
			always[s] = map[Event]bool{}
		}
		if tr.Guard.Fn == nil {
			always[s][Event(tr.Event)] = true
		}
	}
	for _, s := range states {
		for _, ev := range events {
			reason, listed := ignored[s][ev]
			asked := slices.Contains(refused[s], ev)
			switch {
			case listed && asked:
				t.Errorf("%s/%s is both ignored and refused", s, ev)
			case always[s][ev] && (listed || asked):
				t.Errorf("%s/%s has a row that always fires, so its entry is wrong", s, ev)
			case !always[s][ev] && !listed && !asked:
				t.Errorf("%s/%s may find no row and has no reason", s, ev)
			case listed && strings.TrimSpace(reason) == "":
				t.Errorf("%s/%s has an empty reason", s, ev)
			case listed && (ev == EventReply || ev == EventApprove):
				t.Errorf("%s/%s: a person must get a refusal, not silence", s, ev)
			}
		}
	}
	for s, reasons := range ignored {
		for ev := range reasons {
			if !slices.Contains(states, s) || !slices.Contains(events, ev) {
				t.Errorf("the entry %s/%s names an unknown state or event", s, ev)
			}
		}
	}
}

func TestDiagram(t *testing.T) {
	const golden = "../../docs/diagrams/task-lifecycle.d2"
	got := ChartD2()
	if *update {
		if err := os.WriteFile(golden, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		t.Errorf("%s is outdated; run go test ./internal/lifecycle/ -update", golden)
	}
}

// Every guard that may refuse is asked by name, so the log can show it.
func TestGuardsHaveDifferentNames(t *testing.T) {
	seen := map[string]string{}
	for _, tr := range taskChart(table).Transitions {
		if tr.Guard.Name == "" {
			continue
		}
		key := tr.Source + tr.Event + tr.Guard.Name
		if other, dup := seen[key]; dup {
			t.Errorf("%s and %s have the same guard", other, tr.ID)
		}
		seen[key] = tr.ID
	}
}

// withTable runs fn with another table in place. It reports whether the kernel
// accepts the table.
func withTable(rows []row, fn func()) bool {
	m, err := chart.New(taskChart(rows))
	if err != nil {
		return false
	}
	oldTable, oldMachine := table, machine
	table, machine = rows, m
	defer func() { table, machine = oldTable, oldMachine }()
	fn()
	return true
}
