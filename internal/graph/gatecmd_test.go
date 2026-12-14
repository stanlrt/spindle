package graph

import (
	"testing"

	"github.com/stanlrt/spindle/internal/config"
	"github.com/stanlrt/spindle/internal/plan"
)

// gateCfg has a go class with a scoped vet and an unscoped build, an always
// class with a scoped lint, a docs class with no gates, and a duplicate vet
// name in the always class's tail that must not run twice.
func gateCfg() *config.Config {
	return &config.Config{
		Classes: map[string][]string{
			"go":   {"**/*.go"},
			"docs": {"**/*.md", "*.md"},
		},
		Gates: map[string][]config.Gate{
			"always": {{Name: "lint", Cmd: "lint .", Scoped: "lint {dirs}"}},
			"go": {
				{Name: "build", Cmd: "go build ./..."},
				{Name: "vet", Cmd: "go vet ./...", Scoped: "go vet {dirs}"},
				{Name: "lint", Cmd: "other lint", Scoped: "other {dirs}"},
			},
		},
	}
}

func TestCodeCheckCmdNoScoped(t *testing.T) {
	cfg := &config.Config{
		Classes: map[string][]string{"go": {"**/*.go"}, "docs": {"**/*.md"}},
		Gates: map[string][]config.Gate{
			"always": {{Name: "fmt", Cmd: "fmt"}},
			"go":     {{Name: "vet", Cmd: "go vet ./..."}},
		},
	}
	task := &plan.Task{Files: []string{"a/b.go", "docs/x.md"}, Test: "go test ./a"}
	if got := CodeCheckCmd(cfg, task); got != task.Test {
		t.Fatalf("got %q, want %q", got, task.Test)
	}
	// No files: no directory to scope to, even with scoped gates.
	if got := CodeCheckCmd(gateCfg(), &plan.Task{Test: "t"}); got != "t" {
		t.Fatalf("no files: got %q, want %q", got, "t")
	}
	// No config gates at all.
	if got := CodeCheckCmd(&config.Config{}, task); got != task.Test {
		t.Fatalf("empty config: got %q, want %q", got, task.Test)
	}
}

func TestCodeCheckCmdScoped(t *testing.T) {
	task := &plan.Task{
		Files: []string{"internal/graph/b.go", "internal/graph/a.go", "cmd/x/main.go", "README.md"},
		Test:  "go test ./internal/graph",
	}
	want := "go test ./internal/graph" +
		" && lint ./. ./cmd/x ./internal/graph" +
		" && go vet ./. ./cmd/x ./internal/graph"
	if got := CodeCheckCmd(gateCfg(), task); got != want {
		t.Fatalf("got\n%q\nwant\n%q", got, want)
	}

	// Only a docs file: the docs class has no gates, so only always runs.
	docs := &plan.Task{Files: []string{"docs/a.md"}, Test: "true"}
	if got, want := CodeCheckCmd(gateCfg(), docs), "true && lint ./docs"; got != want {
		t.Fatalf("docs only: got %q, want %q", got, want)
	}
}

func TestCodeCheckCmdQuotesDirs(t *testing.T) {
	task := &plan.Task{
		Files: []string{"my dir/a.go", "it's/b.go", "plain/c.go"},
		Test:  "t",
	}
	cfg := &config.Config{
		Classes: map[string][]string{"go": {"**/*.go"}},
		Gates:   map[string][]config.Gate{"go": {{Name: "vet", Cmd: "v", Scoped: "go vet {dirs}"}}},
	}
	want := `t && go vet './it'\''s' './my dir' ./plain`
	if got := CodeCheckCmd(cfg, task); got != want {
		t.Fatalf("got\n%q\nwant\n%q", got, want)
	}
}

func TestParentCheckCmd(t *testing.T) {
	p := &plan.Task{ID: "2", IntegrationTest: "go test ./...", Files: []string{"ignored/x.go"}}
	leafFiles := []string{"a/x.go", "b/y.go", "a/z.go"}
	want := "go test ./..." +
		" && lint ./a ./b" +
		" && go vet ./a ./b"
	if got := ParentCheckCmd(gateCfg(), p, leafFiles); got != want {
		t.Fatalf("got\n%q\nwant\n%q", got, want)
	}

	cfg := &config.Config{Classes: map[string][]string{"go": {"**/*.go"}}}
	if got := ParentCheckCmd(cfg, p, leafFiles); got != p.IntegrationTest {
		t.Fatalf("no scoped: got %q, want %q", got, p.IntegrationTest)
	}
}
