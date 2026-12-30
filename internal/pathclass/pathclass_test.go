package pathclass

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
)

func TestClassify(t *testing.T) {
	classes := map[string][]string{
		"docs":    {"docs/**", "*.md"},
		"backend": {"**/*.go"},
		"ui":      {"web/**"},
		"schema":  {"migrations/**", "web/schema.go"},
	}
	tests := []struct {
		name  string
		paths []string
		want  map[string][]string
	}{
		{
			name:  "each path lands in its class, unmatched go to unclassified",
			paths: []string{"docs/a.txt", "x/main.go", "web/app.tsx", "Makefile"},
			want: map[string][]string{
				"docs":         {"docs/a.txt"},
				"backend":      {"x/main.go"},
				"ui":           {"web/app.tsx"},
				"unclassified": {"Makefile"},
			},
		},
		{
			name:  "a path may be in several classes",
			paths: []string{"web/schema.go"},
			want: map[string][]string{
				"backend": {"web/schema.go"},
				"ui":      {"web/schema.go"},
				"schema":  {"web/schema.go"},
			},
		},
		{
			name:  "output lists are sorted and deduplicated",
			paths: []string{"x/b.go", "x/a.go", "x/a.go"},
			want: map[string][]string{
				"backend": {"x/a.go", "x/b.go"},
			},
		},
		{
			name:  "classes with no match are absent",
			paths: []string{"README.md"},
			want: map[string][]string{
				"docs": {"README.md"},
			},
		},
		{
			name:  "no paths gives an empty map",
			paths: nil,
			want:  map[string][]string{},
		},
		{
			name:  "nothing matches gives only unclassified",
			paths: []string{"zz/q"},
			want: map[string][]string{
				"unclassified": {"zz/q"},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := Classify(classes, tt.paths)
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("Classify = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestCodeChanged(t *testing.T) {
	tests := []struct {
		name       string
		classified map[string][]string
		want       bool
	}{
		{"empty", map[string][]string{}, false},
		{"docs only", map[string][]string{"docs": {"README.md"}}, false},
		{"docs with empty list", map[string][]string{"docs": {}, "ui": {}}, false},
		{"backend", map[string][]string{"docs": {"a.md"}, "backend": {"a.go"}}, true},
		{"ui only", map[string][]string{"ui": {"web/a.tsx"}}, true},
		{"unclassified counts as code", map[string][]string{"unclassified": {"Makefile"}}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := CodeChanged(tt.classified, []string{"docs"}); got != tt.want {
				t.Errorf("CodeChanged = %v, want %v", got, tt.want)
			}
		})
	}
}

// writeFiles creates each relative path under root, making parent dirs.
func writeFiles(t *testing.T, root string, files ...string) {
	t.Helper()
	for _, f := range files {
		full := filepath.Join(root, filepath.FromSlash(f))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestModuleRoots(t *testing.T) {
	tests := []struct {
		name    string
		files   []string
		markers []string
		paths   []string
		want    []string
	}{
		{
			name:    "marker in the repo root",
			files:   []string{"go.mod", "cmd/x/main.go"},
			markers: []string{"go.mod"},
			paths:   []string{"cmd/x/main.go", "internal/y/y.go"},
			want:    []string{"."},
		},
		{
			name:    "nearest marker wins over the root marker",
			files:   []string{"go.mod", "svc/go.mod", "svc/api/h.go", "other/o.go"},
			markers: []string{"go.mod"},
			paths:   []string{"svc/api/h.go", "svc/x.go", "other/o.go"},
			want:    []string{".", "svc"},
		},
		{
			name:    "glob marker matches base names",
			files:   []string{"app/App.csproj", "app/src/p.cs"},
			markers: []string{"*.csproj"},
			paths:   []string{"app/src/p.cs"},
			want:    []string{"app"},
		},
		{
			name:    "no marker falls back to first segment",
			files:   []string{"src/a/b.go", "lib/c.go"},
			markers: []string{"go.mod"},
			paths:   []string{"src/a/b.go", "lib/c.go", "src/z.go"},
			want:    []string{"lib", "src"},
		},
		{
			name:    "no markers at all falls back to first segment",
			files:   []string{"pkg/a.go"},
			markers: nil,
			paths:   []string{"pkg/a.go"},
			want:    []string{"pkg"},
		},
		{
			name:    "root file without marker is the repo root",
			files:   []string{"README.md"},
			markers: []string{"go.mod"},
			paths:   []string{"README.md"},
			want:    []string{"."},
		},
		{
			name:    "root file with root marker is the repo root",
			files:   []string{"go.mod"},
			markers: []string{"go.mod"},
			paths:   []string{"Makefile"},
			want:    []string{"."},
		},
		{
			name:    "missing path walks up from nearest existing ancestor",
			files:   []string{"svc/go.mod", "svc/api/h.go"},
			markers: []string{"go.mod"},
			paths:   []string{"svc/new/deep/x.go"},
			want:    []string{"svc"},
		},
		{
			name:    "missing path with no marker uses first segment",
			files:   []string{"svc/api/h.go"},
			markers: []string{"go.mod"},
			paths:   []string{"newdir/deep/x.go"},
			want:    []string{"newdir"},
		},
		{
			name:    "a directory named like a marker is not a marker",
			files:   []string{"tools/go.mod/inner.txt", "tools/t.go"},
			markers: []string{"go.mod"},
			paths:   []string{"tools/t.go"},
			want:    []string{"tools"},
		},
		{
			name:    "an empty marker matches nothing",
			files:   []string{"pkg/a.go"},
			markers: []string{""},
			paths:   []string{"pkg/a.go"},
			want:    []string{"pkg"},
		},
		{
			name:    "escaping paths skip the marker walk",
			files:   []string{"go.mod", "pkg/a.go"},
			markers: []string{"go.mod"},
			paths:   []string{"../out/x.go"},
			want:    []string{".."},
		},
		{
			name:    "paths in one module collapse to one root",
			files:   []string{"m/go.mod", "m/a/a.go", "m/b/b.go"},
			markers: []string{"go.mod"},
			paths:   []string{"m/a/a.go", "m/b/b.go", "m/go.mod"},
			want:    []string{"m"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			writeFiles(t, root, tt.files...)
			got := ModuleRoots(root, tt.markers, tt.paths)
			if !slices.Equal(got, tt.want) {
				t.Errorf("ModuleRoots = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestEscapes(t *testing.T) {
	sep := string(filepath.Separator)
	relUp, err := filepath.Rel("x/y", "x/y/../..")
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name string
		rel  string
		want bool
	}{
		{"parent dir", "..", true},
		{"child of parent", ".." + sep + "x", true},
		{"rel result leaving base", relUp, true},
		{"name starting with dots", "..x", false},
		{"three dots", "...", false},
		{"base itself", ".", false},
		{"inside base", "a", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Escapes(tt.rel); got != tt.want {
				t.Errorf("Escapes(%q) = %v, want %v", tt.rel, got, tt.want)
			}
		})
	}
}

func TestTraitsByClassList(t *testing.T) {
	notes := map[string][]string{"notes": {"notes/a.md"}}
	if CodeChanged(notes, []string{"notes"}) {
		t.Error("notes-only change with docs [notes] counted as code")
	}
	withSrc := map[string][]string{"notes": {"notes/a.md"}, "src": {"src/a.go"}}
	if !CodeChanged(withSrc, []string{"notes"}) {
		t.Error("src change with docs [notes] not counted as code")
	}
	if !CodeChanged(map[string][]string{"docs": {"docs/a.md"}}, nil) {
		t.Error("docs path with nil docs not counted as code")
	}
	both := map[string][]string{"docs": {"a.md"}, "src": {"a.md"}}
	if !CodeChanged(both, []string{"docs"}) {
		t.Error("path in both docs and code class not counted as code")
	}
	classified := map[string][]string{"db": {"db/b.sql", "db/a.sql"}, "mig": {"db/a.sql"}, "src": {"x.go"}}
	want := []string{"db/a.sql", "db/b.sql"}
	if got := InClasses(classified, []string{"mig", "db"}); !slices.Equal(got, want) {
		t.Errorf("InClasses = %v, want %v", got, want)
	}
}
