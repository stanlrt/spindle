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
	if got := k.Match(stuck, []string{"drop", "drop-orphan"}); !slices.Equal(got, []string{"W1-a"}) {
		t.Errorf("drop-orphan match = %v", got)
	}
	if got := k.Match(stuck, []string{"drop", "undeclared"}); !slices.Equal(got, []string{"W1-N1"}) {
		t.Errorf("undeclared+drop match = %v", got)
	}
	if got := k.Match(stuck, []string{"undeclared"}); len(got) != 0 {
		t.Errorf("undeclared alone must not match: %v", got)
	}
	if got := k.Match(Violation{Invariant: PassError, Detail: "fatal: bad object"}, []string{"git-fault"}); !slices.Equal(got, []string{"W1-N2"}) {
		t.Errorf("git-fault match = %v", got)
	}
	if got := k.Match(Violation{Invariant: NonEmpty, Detail: "x"}, nil); !slices.Equal(got, []string{"G-1"}) {
		t.Errorf("no-feature match = %v", got)
	}
}

func TestParseKnownFailingRejects(t *testing.T) {
	for _, src := range []string{
		"a | stuck | drop | x | -\n",
		"a | nope | drop | x | - | r\n",
		"a | stuck |  | x | - | r\n",
		"a | stuck | drop | x | disk:f | r\n",
		"a | stuck | drop | x | - | r\na | stuck | drop | y | - | r\n",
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
