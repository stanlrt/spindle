package gate

import (
	"slices"
	"testing"
)

func names(gates []Gate) []string {
	var out []string
	for _, g := range gates {
		out = append(out, g.Name)
	}
	return out
}

func TestSelect(t *testing.T) {
	gates := []Gate{
		{Name: "src", When: AtEdit, Inputs: []string{"src/**", "deps.txt"}},
		{Name: "docs", When: AtEdit, Inputs: []string{"docs"}},
		{Name: "all", When: AtEdit, Inputs: []string{"**"}},
		{Name: "slow", When: AtLanding, Inputs: []string{"src/**"}},
		{Name: "pages", When: AtEdit, Inputs: []string{"app/[id]/**"}},
	}
	for _, tc := range []struct {
		name    string
		changed []string
		landing bool
		want    []string
	}{
		{"nothing changed", nil, true, nil},
		{"one input", []string{"src/a/b.txt"}, false, []string{"src", "all"}},
		{"a file outside the inputs", []string{"other.txt"}, false, []string{"all"}},
		{"one of many files", []string{"other.txt", "deps.txt"}, false, []string{"src", "all"}},
		{"landing", []string{"src/a"}, true, []string{"src", "all", "slow"}},
		{"a folder with brackets in its name", []string{"app/[id]/page"}, false, []string{"all", "pages"}},
		{"only files of tasks", []string{"docs/spindle/tasks/a/task.toml", "docs/spindle/closed/a.tsv", "docs/spindle/closed.tsv"}, true, nil},
		{"a gate folder", []string{"docs/spindle/gates/a/gate.toml"}, true, []string{"docs", "all"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := names(Select(gates, tc.changed, tc.landing)); !slices.Equal(got, tc.want) {
				t.Errorf("Select = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestOverlaps(t *testing.T) {
	g := Gate{Name: "g", Inputs: []string{"src/core/**", "deps.txt"}}
	others := []Gate{
		g,
		{Name: "parent", Inputs: []string{"src"}},
		{Name: "child", Inputs: []string{"other/**", "src/core/x/new.txt"}},
		{Name: "beside", Inputs: []string{"src/corex/**", "docs/**"}},
		{Name: "by-ending", Inputs: []string{"**/*.txt"}},
	}
	got := Overlaps(g, others)
	want := []struct{ name, on string }{
		{"parent", `"src/core/**" and "src"`}, {"child", `"src/core/**" and "src/core/x/new.txt"`}, {"by-ending", `"src/core/**" and "**/*.txt"`},
	}
	if len(got) != len(want) {
		t.Fatalf("Overlaps = %+v, want %v", got, want)
	}
	for i, w := range want {
		if got[i].Gate.Name != w.name || got[i].On != w.on {
			t.Errorf("overlap %d = %s on %s, want %v", i, got[i].Gate.Name, got[i].On, w)
		}
	}
}
