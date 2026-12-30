package batches

// Goldens. testdata/<name>.legacy.txt is the stdout of the legacy oracle
// (skills/subagent-driven-development/scripts/plan-batches, not modified),
// made once by running from testdata/:
//
//	python3 <legacy>/plan-batches <name>.deps.txt > <name>.legacy.txt
//
// <name>.deps.txt is the legacy input and <name>.md is the same plan in
// spindle format: same task IDs, same leaf declaration order, and each
// "needs: X consumes=S" edge expressed as a leaf consuming S that X produces.
// Parents exist only in the .md. To regenerate, rerun the command above.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/plan"
)

var okLimits = plan.Limits{MaxDepth: 3, MaxChildren: 7, MaxLeaves: 40}

var fixtures = []string{
	"independent", "chain", "diamond",
	"collide-same-layer", "collide-cross-layer", "mixed",
}

// readLegacy extracts batches and split reasons from a legacy golden.
// Batch lines look like "batch 1 (parallel): 1.1, 1.2". Split reasons are the
// two-space-indented lines after the collision header; per-task file lines
// are indented four spaces and skipped.
func readLegacy(t *testing.T, name string) ([][]string, []string) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", name+".legacy.txt"))
	if err != nil {
		t.Fatal(err)
	}
	var batches [][]string
	var splits []string
	inSplits := false
	for _, line := range strings.Split(string(raw), "\n") {
		switch {
		case strings.HasPrefix(line, "file-collision splits"):
			inSplits = true
		case inSplits && strings.HasPrefix(line, "    "):
		case inSplits && strings.HasPrefix(line, "  "):
			splits = append(splits, strings.TrimSpace(line))
		case strings.HasPrefix(line, "batch "):
			idx := strings.Index(line, "): ")
			if idx < 0 {
				t.Fatalf("%s: unparsable batch line %q", name, line)
			}
			batches = append(batches, strings.Split(line[idx+3:], ", "))
		}
	}
	return batches, splits
}

func TestComputeMatchesLegacy(t *testing.T) {
	for _, name := range fixtures {
		t.Run(name, func(t *testing.T) {
			p, err := plan.ParseFile(filepath.Join("testdata", name+".md"))
			if err != nil {
				t.Fatal(err)
			}
			if errs := p.Validate(okLimits); len(errs) != 0 {
				t.Fatalf("fixture is invalid: %v", errs)
			}
			got, err := Compute(p)
			if err != nil {
				t.Fatalf("Compute: %v", err)
			}
			wantBatches, wantSplits := readLegacy(t, name)

			gotBatches := make([][]string, len(got.Batches))
			for i, b := range got.Batches {
				for _, id := range b {
					gotBatches[i] = append(gotBatches[i], string(id))
				}
			}
			if fmt.Sprint(gotBatches) != fmt.Sprint(wantBatches) {
				t.Errorf("batches:\n got  %v\n want %v", gotBatches, wantBatches)
			}
			if !slices.Equal(got.Splits, wantSplits) {
				t.Errorf("splits:\n got  %q\n want %q", got.Splits, wantSplits)
			}
		})
	}
}

func TestComputeCycle(t *testing.T) {
	src := []byte("# Cycle\n\n" +
		"```spindle-run\ntype = \"feat\"\nslug = \"cycle\"\n```\n\n" +
		"## Task 1: Parent\n\n```spindle-task\nid = \"1\"\n```\n\n" +
		"### Task 1.1: A\n\n```spindle-task\nid = \"1.1\"\nfiles = [\"a.go\"]\n" +
		"produces = [\"pkg.A\"]\nconsumes = [\"pkg.B\"]\ntest = \"t\"\n```\n\n" +
		"### Task 1.2: B\n\n```spindle-task\nid = \"1.2\"\nfiles = [\"b.go\"]\n" +
		"produces = [\"pkg.B\"]\nconsumes = [\"pkg.A\"]\ntest = \"t\"\n```\n")
	p, err := plan.Parse("cycle.md", src)
	if err != nil {
		t.Fatal(err)
	}
	_, err = Compute(p)
	if err == nil || !strings.Contains(err.Error(), "dependency cycle") {
		t.Fatalf("Compute error = %v, want dependency cycle", err)
	}
}

func TestBatchesCommandText(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	var out, errb bytes.Buffer
	code := batchesMain(context.Background(), []string{"testdata/collide-same-layer.md"}, &out, &errb)
	want := "batch 1: 1.1 1.2\nbatch 2: 2.1\n" +
		"split: 2.1 and 1.1 both write shared.go — split into separate batches\n"
	if code != 0 || out.String() != want {
		t.Fatalf("exit %d, stdout %q (stderr %q), want 0 and %q", code, out.String(), errb.String(), want)
	}
}

func TestBatchesCommandJSON(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	var out, errb bytes.Buffer
	code := batchesMain(context.Background(), []string{"testdata/chain.md", "--json"}, &out, &errb)
	if code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errb.String())
	}
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(out.Bytes(), &keys); err != nil {
		t.Fatalf("decode %q: %v", out.String(), err)
	}
	for _, k := range []string{"batches", "splits"} {
		if _, ok := keys[k]; !ok {
			t.Errorf("JSON lacks lowercase key %q: %s", k, out.String())
		}
	}
	var got struct {
		Batches [][]string
		Splits  []string
	}
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("decode %q: %v", out.String(), err)
	}
	want := [][]string{{"1.1"}, {"1.2"}, {"2.1"}}
	if fmt.Sprint(got.Batches) != fmt.Sprint(want) || len(got.Splits) != 0 {
		t.Fatalf("got %+v, want batches %v and no splits", got, want)
	}
}

// leafPlan builds a plan of independent leaves with the given files.
func leafPlan(files map[model.TaskID][]string, order ...model.TaskID) *plan.Plan {
	p := &plan.Plan{Tasks: map[model.TaskID]*plan.Task{}, Order: order}
	for _, id := range order {
		p.Tasks[id] = &plan.Task{ID: id, Files: files[id]}
	}
	return p
}

func TestComputeSeveralClashesInOneLayer(t *testing.T) {
	p := leafPlan(map[model.TaskID][]string{
		"1": {"a.go"}, "2": {"b.go"}, "3": {"a.go", "b.go"},
	}, "1", "2", "3")
	res, err := Compute(p)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := fmt.Sprint(res.Batches), "[[1 2] [3]]"; got != want {
		t.Errorf("Batches = %s, want %s", got, want)
	}
	want := []string{
		"3 and 1 both write a.go — split into separate batches",
		"3 and 2 both write b.go — split into separate batches",
	}
	if !slices.Equal(res.Splits, want) {
		t.Errorf("Splits = %q, want %q", res.Splits, want)
	}
}

func TestComputeComparesCleanedPaths(t *testing.T) {
	p := leafPlan(map[model.TaskID][]string{"1": {"./a.go"}, "2": {"a.go"}}, "1", "2")
	res, err := Compute(p)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := fmt.Sprint(res.Batches), "[[1] [2]]"; got != want {
		t.Errorf("Batches = %s, want %s: ./a.go and a.go are one file", got, want)
	}
}

func TestBatchesCommandExitCodes(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	dir := t.TempDir()
	var leaves strings.Builder
	leaves.WriteString("```spindle-run\ntype = \"feat\"\nslug = \"many\"\n```\n\n")
	for i := 1; i <= 41; i++ {
		fmt.Fprintf(&leaves, "## Task %d: Leaf\n\n```spindle-task\nid = \"%d\"\nfiles = [\"f%d.go\"]\ntest = \"t\"\n```\n\n", i, i, i)
	}
	tooMany := filepath.Join(dir, "too-many.md")
	if err := os.WriteFile(tooMany, []byte(leaves.String()), 0o644); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name string
		args []string
		code int
	}{
		{"no args", nil, 2},
		{"unknown flag", []string{"testdata/chain.md", "--bogus"}, 2},
		{"two plans", []string{"testdata/chain.md", "testdata/chain.md"}, 2},
		{"missing plan", []string{filepath.Join(dir, "absent.md")}, 1},
		{"leaf limit breached", []string{tooMany}, 3},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var out, errb bytes.Buffer
			if code := batchesMain(context.Background(), tc.args, &out, &errb); code != tc.code {
				t.Fatalf("exit %d, want %d (stderr %q)", code, tc.code, errb.String())
			}
		})
	}
}

func TestDepsPlanOrder(t *testing.T) {
	mk := func(id string, produces, consumes []string) *plan.Task {
		return &plan.Task{ID: model.TaskID(id), Produces: produces, Consumes: consumes}
	}
	p := &plan.Plan{Tasks: map[model.TaskID]*plan.Task{}}
	for _, task := range []*plan.Task{
		mk("1", []string{"B"}, nil),
		mk("2", []string{"A"}, nil),
		mk("3", []string{"A"}, nil),
		mk("4", nil, []string{"A", "B"}),
		mk("5", nil, nil),
	} {
		p.Tasks[task.ID] = task
		p.Order = append(p.Order, task.ID)
	}
	deps := p.Deps()
	if got, want := deps["4"], []model.TaskID{"1", "2", "3"}; !slices.Equal(got, want) {
		t.Errorf("deps[4] = %v, want %v", got, want)
	}
	if len(deps["5"]) != 0 || len(deps["1"]) != 0 {
		t.Errorf("deps = %v", deps)
	}
	res, err := Compute(p)
	if err != nil {
		t.Fatal(err)
	}
	if want := [][]model.TaskID{{"1", "2", "3", "5"}, {"4"}}; !equalBatches(res.Batches, want) {
		t.Errorf("batches = %v, want %v", res.Batches, want)
	}
}

func equalBatches(a, b [][]model.TaskID) bool {
	return slices.EqualFunc(a, b, func(x, y []model.TaskID) bool { return slices.Equal(x, y) })
}
