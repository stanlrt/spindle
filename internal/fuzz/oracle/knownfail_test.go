package oracle

import (
	"os"
	"slices"
	"strings"
	"testing"
)

const sample = `# comment

W1-a  | stuck      | drop-orphan     | uncommitted paths | -              | refactor-report W1 limit (a)
W1-N1 | stuck      | undeclared+drop | uncommitted paths | -              | refactor-report W1 N1
W1-N2 | pass-error | git-fault       | *                 | -              | refactor-report W1 N2
G-1   | nonempty   | -               | *                 | graph:seed-g1  | found by FuzzGraph
`

func TestParseKnownFailing(t *testing.T) {
	k, err := ParseKnownFailing(sample)
	if err != nil || len(k) != 4 || k[3].Seed != "graph:seed-g1" || len(k[3].Features) != 0 {
		t.Fatalf("Parse = %+v, %v", k, err)
	}
	stuck := Violation{Invariant: Stuck, Step: "human/stuck", Detail: "the tree has uncommitted paths: c.txt"}
	c := map[string][]string{"drop": {"c.txt"}, "drop-orphan": {"c.txt"}, "undeclared": {"c.txt"}}
	if got := k.Match(stuck, Facts{Features: []string{"drop", "drop-orphan"}, Paths: c}); !slices.Equal(got, []string{"W1-a"}) {
		t.Errorf("drop-orphan match = %v", got)
	}
	if got := k.Match(stuck, Facts{Features: []string{"drop", "undeclared"}, Paths: c}); !slices.Equal(got, []string{"W1-N1"}) {
		t.Errorf("undeclared+drop match = %v", got)
	}
	if got := k.Match(stuck, Facts{Features: []string{"undeclared"}, Paths: c}); len(got) != 0 {
		t.Errorf("undeclared alone must not match: %v", got)
	}
	if got := k.Match(Violation{Invariant: PassError, Detail: "fatal: bad object"}, Facts{Features: []string{"git-fault"}}); !slices.Equal(got, []string{"W1-N2"}) {
		t.Errorf("git-fault match = %v", got)
	}
	if got := k.Match(Violation{Invariant: NonEmpty, Detail: "x"}, Facts{Level: LevelGraph}); !slices.Equal(got, []string{"G-1"}) {
		t.Errorf("no-feature match = %v", got)
	}
	if got := k.Match(Violation{Invariant: NonEmpty, Detail: "x"}, Facts{Level: LevelEngine}); len(got) != 0 {
		t.Errorf("a graph: entry must not match an engine episode: %v", got)
	}
}

// A stuck violation matches only when the matched entries' fault paths hold
// every uncommitted path it lists.
func TestMatchScopesStuckToFaultPaths(t *testing.T) {
	k, err := ParseKnownFailing(`A | stuck | drop-orphan | uncommitted paths | - | r
B | stuck | narrow | uncommitted paths | - | r
`)
	if err != nil {
		t.Fatal(err)
	}
	both := []string{"drop-orphan", "narrow"}
	stuck := func(paths string) Violation {
		return Violation{Invariant: Stuck, Step: "human/stuck", Detail: "every check is green but the tree has uncommitted paths: " + paths}
	}
	for _, c := range []struct {
		name  string
		v     Violation
		paths map[string][]string
		want  []string
	}{
		{"one fault holds the path", stuck("a.txt"), map[string][]string{"drop-orphan": {"a.txt"}, "narrow": {"b.txt"}}, []string{"A"}},
		{"no fault holds the path", stuck("c.txt"), map[string][]string{"drop-orphan": {"a.txt"}, "narrow": {"b.txt"}}, nil},
		{"one path held, one not", stuck("a.txt, c.txt"), map[string][]string{"drop-orphan": {"a.txt"}}, nil},
		{"two faults hold one path each", stuck("a.txt, b.txt"), map[string][]string{"drop-orphan": {"a.txt"}, "narrow": {"b.txt"}}, []string{"A", "B"}},
		{"no path list: features alone", Violation{Invariant: Stuck, Detail: "uncommitted paths"}, nil, []string{"A", "B"}},
	} {
		if got := k.Match(c.v, Facts{Features: both, Paths: c.paths}); !slices.Equal(got, c.want) {
			t.Errorf("%s: Match = %v, want %v", c.name, got, c.want)
		}
	}
}

// A termination violation matches the consultant-replan entry only when every
// step it lists had a consultant replan before.
func TestMatchScopesReplanLoopToItsTask(t *testing.T) {
	k, err := ParseKnownFailing("C | termination | consultant-replan | " + strings.TrimSpace(ReplanMarker) + " | - | r\n")
	if err != nil {
		t.Fatal(err)
	}
	f := Facts{Features: []string{"consultant-replan"}, Paths: map[string][]string{"consultant-replan": {"task-1.1/replan"}}}
	loop := "pass cap 150 reached; last trace \"x\"; " + ReplanMarker
	for detail, want := range map[string][]string{
		loop + "task-1.1/replan":                             {"C"},
		loop + "task-9.9/replan":                             nil,
		loop + "task-1.1/replan, task-9.9/replan":            nil,
		`pass cap 150 reached; last trace "task-9.9/replan"`: nil,
		`pass cap 150 reached; last trace "task-1.1/replan"`: nil,
	} {
		if got := k.Match(Violation{Invariant: Termination, Step: RunStep, Detail: detail}, f); !slices.Equal(got, want) {
			t.Errorf("%s: Match = %v, want %v", detail, got, want)
		}
	}
}

// The detail is matched against "<step>: <detail>", so it can pin the step.
func TestMatchDetailSeesStep(t *testing.T) {
	k, err := ParseKnownFailing("D | double-dispatch | - | plan-review: ready | - | r\n")
	if err != nil {
		t.Fatal(err)
	}
	if got := k.Match(Violation{Invariant: DoubleDispatch, Step: "plan-review", Detail: "ready while already started"}, Facts{}); !slices.Equal(got, []string{"D"}) {
		t.Errorf("plan-review match = %v", got)
	}
	if got := k.Match(Violation{Invariant: DoubleDispatch, Step: "task-1.1/implement", Detail: "ready while already started"}, Facts{}); len(got) != 0 {
		t.Errorf("another step must not match: %v", got)
	}
}

func TestParseKnownFailingRejects(t *testing.T) {
	for _, src := range []string{
		"a | stuck | drop | x | -\n",
		"a | nope | drop | x | - | r\n",
		"a | stuck |  | x | - | r\n",
		"a | stuck | drop | x | disk:f | r\n",
		"a | stuck | drop | x | - | r\na | stuck | drop | y | - | r\n",
		"a | stuck | a++b | x | - | r\n",
		"a | stuck | x+ | x | - | r\n",
		"a | stuck | drop | x | engine: | r\n",
		"a | stuck | drop | x | graph: | r\n",
	} {
		if _, err := ParseKnownFailing(src); err == nil || !strings.Contains(err.Error(), "line ") {
			t.Errorf("Parse(%q) error = %v, want a line error", src, err)
		}
	}
}

func TestParseKnownFailingLoad(t *testing.T) {
	if _, err := LoadKnownFailing(t.TempDir() + "/missing.txt"); err == nil {
		t.Error("missing file must be an error")
	}
	p := t.TempDir() + "/k.txt"
	if err := writeFile(p, sample); err != nil {
		t.Fatal(err)
	}
	k, err := LoadKnownFailing(p)
	if err != nil || len(k) != 4 {
		t.Errorf("Load = %+v, %v", k, err)
	}
}

func writeFile(p, s string) error { return os.WriteFile(p, []byte(s), 0o644) }
