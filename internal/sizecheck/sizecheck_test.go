package sizecheck

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/stanlrt/spindle/internal/config"
	"github.com/stanlrt/spindle/internal/plan"
)

func testConfig() *config.Config {
	return &config.Config{
		Thresholds: config.Thresholds{
			MaxFiles:      3,
			MaxModules:    1,
			MaxBriefLines: 150,
			MaxDiffLines:  300,
		},
		Modules: config.Modules{Markers: []string{"go.mod"}},
		Classes: map[string][]string{
			"schema": {"db/**"},
			"docs":   {"docs/**"},
		},
	}
}

// okTask passes every quick rule: one file, one module, no produces, a test
// command, no open questions, a short brief.
func okTask() *plan.Task {
	return &plan.Task{
		ID:           "t",
		Files:        []string{"internal/a/a.go"},
		Test:         "go test ./internal/a/",
		SectionLines: 10,
	}
}

func withTask(mut func(*plan.Task)) *plan.Task {
	t := okTask()
	mut(t)
	return t
}

func TestQuick(t *testing.T) {
	tests := []struct {
		name    string
		task    *plan.Task
		want    bool
		reasons []string
	}{
		{name: "passes with every rule satisfied", task: okTask(), want: true},
		{
			name: "files over max_files",
			task: withTask(func(t *plan.Task) {
				t.Files = []string{"internal/a/1.go", "internal/a/2.go", "internal/a/3.go", "internal/a/4.go", "internal/a/5.go"}
			}),
			reasons: []string{"files 5 > 3"},
		},
		{
			name: "files at max_files passes",
			task: withTask(func(t *plan.Task) { t.Files = []string{"internal/a/1.go", "internal/a/2.go", "internal/a/3.go"} }),
			want: true,
		},
		{
			name:    "module roots over max_modules",
			task:    withTask(func(t *plan.Task) { t.Files = []string{"cmd/x.go", "internal/y.go"} }),
			reasons: []string{"module roots 2 > 1 (cmd, internal)"},
		},
		{
			name:    "produces declared",
			task:    withTask(func(t *plan.Task) { t.Produces = []string{"model.Foo"} }),
			reasons: []string{"produces declared"},
		},
		{
			name:    "schema file",
			task:    withTask(func(t *plan.Task) { t.Files = []string{"db/0001.sql"} }),
			reasons: []string{"schema files: db/0001.sql"},
		},
		{
			name:    "open question",
			task:    withTask(func(t *plan.Task) { t.OpenQuestions = []string{"which store?"} }),
			reasons: []string{"open question"},
		},
		{
			name:    "no test command",
			task:    withTask(func(t *plan.Task) { t.Test = "   " }),
			reasons: []string{"no test command"},
		},
		{
			name:    "brief over max_brief_lines",
			task:    withTask(func(t *plan.Task) { t.SectionLines = 210 }),
			reasons: []string{"brief 210 lines > 150"},
		},
		{
			name: "brief at max_brief_lines passes",
			task: withTask(func(t *plan.Task) { t.SectionLines = 150 }),
			want: true,
		},
		{
			name: "several rules at once list every reason in rule order",
			task: withTask(func(t *plan.Task) {
				t.Files = []string{"cmd/x.go", "internal/y.go", "db/0001.sql", "z/1.go"}
				t.Produces = []string{"model.Foo"}
				t.Test = ""
				t.SectionLines = 200
			}),
			reasons: []string{
				"files 4 > 3",
				"module roots 4 > 1 (cmd, db, internal, z)",
				"produces declared",
				"schema files: db/0001.sql",
				"no test command",
				"brief 200 lines > 150",
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := Quick(t.TempDir(), tc.task, testConfig())
			assertVerdict(t, got, tc.want, tc.reasons)
		})
	}
}

func TestLeaf(t *testing.T) {
	tests := []struct {
		name    string
		task    *plan.Task
		want    bool
		reasons []string
	}{
		{name: "passes with every rule satisfied", task: okTask(), want: true},
		{
			// produces and schema are not leaf rules in plan mode.
			name: "produces and schema files do not block a leaf",
			task: withTask(func(t *plan.Task) {
				t.Produces = []string{"model.Foo"}
				t.Files = []string{"db/0001.sql"}
			}),
			want: true,
		},
		{
			name: "files over max_files",
			task: withTask(func(t *plan.Task) {
				t.Files = []string{"internal/a/1.go", "internal/a/2.go", "internal/a/3.go", "internal/a/4.go"}
			}),
			reasons: []string{"files 4 > 3"},
		},
		{
			name:    "module roots over max_modules",
			task:    withTask(func(t *plan.Task) { t.Files = []string{"cmd/x.go", "internal/y.go"} }),
			reasons: []string{"module roots 2 > 1 (cmd, internal)"},
		},
		{
			name:    "open question",
			task:    withTask(func(t *plan.Task) { t.OpenQuestions = []string{"q"} }),
			reasons: []string{"open question"},
		},
		{
			name:    "no test command",
			task:    withTask(func(t *plan.Task) { t.Test = "" }),
			reasons: []string{"no test command"},
		},
		{
			name:    "brief over max_brief_lines",
			task:    withTask(func(t *plan.Task) { t.SectionLines = 151 }),
			reasons: []string{"brief 151 lines > 150"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := Leaf(t.TempDir(), tc.task, testConfig())
			assertVerdict(t, got, tc.want, tc.reasons)
		})
	}
}

func TestPromote(t *testing.T) {
	th := testConfig().Thresholds
	tests := []struct {
		name    string
		facts   Facts
		want    bool
		reasons []string
	}{
		{
			name:  "every changed file declared, diff within limit",
			facts: Facts{ChangedFiles: []string{"a.go", "b.go"}, Declared: []string{"a.go", "b.go"}, DiffLines: 300},
			want:  true,
		},
		{
			name:  "file declared by a sibling is allowed",
			facts: Facts{ChangedFiles: []string{"a.go"}, OtherDeclared: []string{"a.go"}, DiffLines: 1},
			want:  true,
		},
		{
			name:    "undeclared file lists every file",
			facts:   Facts{ChangedFiles: []string{"z.go", "a.go", "m.go"}, Declared: []string{"m.go"}, DiffLines: 1},
			reasons: []string{"undeclared files: a.go, z.go"},
		},
		{
			name:    "diff over max_diff_lines",
			facts:   Facts{ChangedFiles: []string{"a.go"}, Declared: []string{"a.go"}, DiffLines: 301},
			reasons: []string{"diff 301 lines > 300"},
		},
		{
			name:    "undeclared file and big diff",
			facts:   Facts{ChangedFiles: []string{"x.go"}, DiffLines: 500},
			reasons: []string{"undeclared files: x.go", "diff 500 lines > 300"},
		},
		{
			name:  "no changes passes",
			facts: Facts{},
			want:  true,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := Promote(tc.facts, th)
			assertVerdict(t, got, tc.want, tc.reasons)
		})
	}
}

func assertVerdict(t *testing.T, got Verdict, want bool, reasons []string) {
	t.Helper()
	if got.OK != want {
		t.Fatalf("OK = %v, want %v (reasons %q)", got.OK, want, got.Reasons)
	}
	if len(got.Reasons) == 0 && len(reasons) == 0 {
		return
	}
	if !reflect.DeepEqual(got.Reasons, reasons) {
		t.Fatalf("Reasons = %q, want %q", got.Reasons, reasons)
	}
}

func TestPathNormalization(t *testing.T) {
	th := testConfig().Thresholds
	tests := []struct {
		name  string
		facts Facts
		want  bool
	}{
		{
			name:  "declared ./a.go matches changed a.go",
			facts: Facts{ChangedFiles: []string{"a.go"}, Declared: []string{"./a.go"}},
			want:  true,
		},
		{
			name:  "declared a.go matches changed ./a.go",
			facts: Facts{ChangedFiles: []string{"./a.go"}, Declared: []string{"a.go"}},
			want:  true,
		},
		{
			name:  "sibling declared with doubled slash matches",
			facts: Facts{ChangedFiles: []string{"internal/a/a.go"}, OtherDeclared: []string{"internal//a/a.go"}},
			want:  true,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assertVerdict(t, Promote(tc.facts, th), tc.want, nil)
		})
	}
}

func TestDuplicateFilesCountOnce(t *testing.T) {
	task := withTask(func(t *plan.Task) { t.Files = []string{"a.go", "./a.go", "b.go", "c.go"} })
	assertVerdict(t, Quick(t.TempDir(), task, testConfig()), true, nil)
}

func TestModuleRootFromMarkerOnDisk(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Both files sit under the same go.mod, so they share the root "." and
	// the module rule passes.
	task := withTask(func(t *plan.Task) { t.Files = []string{"cmd/x.go", "internal/y.go"} })
	assertVerdict(t, Quick(dir, task, testConfig()), true, nil)
}
