package engine

import (
	"bytes"
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/gitx"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/plan"
	"github.com/stanlrt/spindle/internal/testutil"
	"github.com/stanlrt/spindle/internal/workspace"
)

// briefPlan is the port of the legacy task-brief fixture, in the spindle
// format. Task 5.1 sits under group 5 to exercise the ancestor headings.
const briefPlan = "# Engine plan: demo\n\n" +
	"**Goal:** Ship the widget.\n\n" +
	"```spindle-run\ntype = \"feat\"\nslug = \"demo\"\n```\n\n" +
	"### Task 1: Sub change\n\n" +
	"```spindle-task\nid = \"1\"\nfiles = [\"pkg/sub/widget.js\"]\ntest = \"go test ./pkg/sub/\"\n```\n\n" +
	"Do the sub change.\n\n" +
	"### Task 2: Root change\n\n" +
	"```spindle-task\nid = \"2\"\nfiles = [\"README.md\"]\n```\n\n" +
	"Do the root change.\n\n" +
	"### Task 3: No files\n\n" +
	"```spindle-task\nid = \"3\"\n```\n\n" +
	"Do something without files.\n\n" +
	"### Task 4: New directory\n\n" +
	"```spindle-task\nid = \"4\"\nfiles = [\"pkg/sub/newdir/new.js\"]\n```\n\n" +
	"Create it.\n\n" +
	"### Task 5: Group\n\n" +
	"```spindle-task\nid = \"5\"\n```\n\n" +
	"Group body text.\n\n" +
	"#### Task 5.1: Leaf\n\n" +
	"```spindle-task\nid = \"5.1\"\nfiles = [\"pkg/sub/widget.js\"]\n```\n\n" +
	"Leaf body text.\n"

const nestedRule = "# Sub rules\nNESTED_RULE: never read a whole collection in one call.\n"

// testNames are the default instruction file names.
var testNames = []string{"AGENTS.md", "CLAUDE.md"}

func openRepo(t *testing.T, dir string) *gitx.Repo {
	t.Helper()
	r, err := gitx.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// briefRepo commits the instruction files the legacy fixture uses, plus the
// plan, and returns the repo's physical path.
func briefRepo(t *testing.T) string {
	t.Helper()
	repo := testutil.NewRepo(t)
	testutil.WriteFile(t, filepath.Join(repo, "AGENTS.md"), "# Root rules\nROOT_RULE: keep functions small.\n")
	testutil.WriteFile(t, filepath.Join(repo, "pkg/sub/AGENTS.md"), nestedRule)
	testutil.WriteFile(t, filepath.Join(repo, "pkg/other/AGENTS.md"), "SIBLING_RULE: other only.\n")
	testutil.WriteFile(t, filepath.Join(repo, "README.md"), "readme\n")
	testutil.WriteFile(t, filepath.Join(repo, "plan.md"), briefPlan)
	testutil.CommitAll(t, repo, "c1")
	return repo
}

func parseBriefPlan(t *testing.T) *plan.Plan {
	t.Helper()
	p, err := plan.Parse("plan.md", []byte(briefPlan))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestBrief(t *testing.T) {
	repo := briefRepo(t)
	p := parseBriefPlan(t)
	r := openRepo(t, repo)

	tests := []struct {
		name     string
		repo     *gitx.Repo
		id       model.TaskID
		context  string
		has      []string
		hasNot   []string
		hasLines []string // exact lines that must appear
	}{
		{
			name:     "task text, header and nested rules for a modified file",
			repo:     r,
			id:       "1",
			has:      []string{"# Engine plan: demo", "**Goal:** Ship the widget.", "Do the sub change.", "ROOT_RULE", "NESTED_RULE"},
			hasNot:   []string{"SIBLING_RULE", "Do the root change.", "## Context"},
			hasLines: []string{"     2  NESTED_RULE: never read a whole collection in one call."},
		},
		{
			name:   "root-level file gets root rules only",
			repo:   r,
			id:     "2",
			has:    []string{"Do the root change.", "ROOT_RULE"},
			hasNot: []string{"NESTED_RULE", "Do the sub change."},
		},
		{
			name:   "no files, no instruction section",
			repo:   r,
			id:     "3",
			has:    []string{"Do something without files."},
			hasNot: []string{"## Instruction files"},
		},
		{
			name: "file in a new directory gets ancestor rules",
			repo: r,
			id:   "4",
			has:  []string{"Create it.", "NESTED_RULE"},
		},
		{
			name:   "leaf brief shows ancestor heading only, not its body",
			repo:   r,
			id:     "5.1",
			has:    []string{"### Task 5: Group", "Leaf body text."},
			hasNot: []string{"Group body text."},
		},
		{
			name:    "context section when non-empty",
			repo:    r,
			id:      "3",
			context: "Reviewer note: keep it small.",
			has:     []string{"## Context\n\nReviewer note: keep it small."},
		},
		{
			name:   "outside a repository: task text, no instruction section",
			repo:   nil,
			id:     "1",
			has:    []string{"Do the sub change."},
			hasNot: []string{"## Instruction files", "ROOT_RULE"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := taskBrief(context.Background(), tt.repo, p, tt.id, tt.context, testNames)
			if err != nil {
				t.Fatal(err)
			}
			for _, s := range tt.has {
				if !strings.Contains(got, s) {
					t.Errorf("brief lacks %q:\n%s", s, got)
				}
			}
			for _, s := range tt.hasNot {
				if strings.Contains(got, s) {
					t.Errorf("brief has %q:\n%s", s, got)
				}
			}
			for _, line := range tt.hasLines {
				if !slices.Contains(strings.Split(got, "\n"), line) {
					t.Errorf("brief lacks line %q:\n%s", line, got)
				}
			}
		})
	}
}

func TestBriefStopsAtNextTask(t *testing.T) {
	got, err := taskBrief(context.Background(), nil, parseBriefPlan(t), "1", "", testNames)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(got, "Do the root change.") || strings.Contains(got, "### Task 2") {
		t.Errorf("brief runs past its task:\n%s", got)
	}
}

func TestBriefUnknownTask(t *testing.T) {
	_, err := taskBrief(context.Background(), nil, parseBriefPlan(t), "99", "", testNames)
	if !errors.Is(err, errTaskNotFound) {
		t.Fatalf("err = %v, want errTaskNotFound", err)
	}
}

// The rest of the file belongs to the old engine. New code must not find an
// exported name to build on.
func TestBriefExportsOnlyItsCommand(t *testing.T) {
	f, err := parser.ParseFile(token.NewFileSet(), "taskbrief.go", nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	ast.FileExports(f)
	var names []string
	for _, d := range f.Decls {
		switch d := d.(type) {
		case *ast.FuncDecl:
			names = append(names, d.Name.Name)
		case *ast.GenDecl:
			for _, s := range d.Specs {
				switch s := s.(type) {
				case *ast.ValueSpec:
					for _, n := range s.Names {
						names = append(names, n.Name)
					}
				case *ast.TypeSpec:
					names = append(names, s.Name.Name)
				}
			}
		}
	}
	if want := []string{"BriefCommand"}; !slices.Equal(names, want) {
		t.Errorf("taskbrief.go exports %q, want %q", names, want)
	}
}

// briefRun runs BriefCommand in dir with args, with the user config isolated.
func briefRun(t *testing.T, dir string, args ...string) (int, string, string) {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Chdir(dir)
	var stdout, stderr bytes.Buffer
	code := BriefCommand().Run(context.Background(), args, &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

func TestBriefCommand(t *testing.T) {
	repo := briefRepo(t)
	scratch, err := workspace.Scratch(repo)
	if err != nil {
		t.Fatal(err)
	}
	wroteRE := regexp.MustCompile(`^wrote (.+): (\d+) lines\n$`)

	t.Run("default outfile in scratch", func(t *testing.T) {
		code, out, errOut := briefRun(t, repo, "plan.md", "1")
		if code != 0 {
			t.Fatalf("exit = %d, stderr %q", code, errOut)
		}
		m := wroteRE.FindStringSubmatch(out)
		if m == nil {
			t.Fatalf("stdout %q is not the wrote line", out)
		}
		want := filepath.Join(scratch, "task-1-brief.md")
		if m[1] != want {
			t.Fatalf("path = %s, want %s", m[1], want)
		}
		b, err := os.ReadFile(want)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(b), "ROOT_RULE") {
			t.Errorf("brief lacks instruction section:\n%s", b)
		}
	})

	t.Run("print-path prints the absolute default path", func(t *testing.T) {
		code, out, errOut := briefRun(t, repo, "--print-path", "plan.md", "2")
		if code != 0 {
			t.Fatalf("exit = %d, stderr %q", code, errOut)
		}
		want := filepath.Join(scratch, "task-2-brief.md") + "\n"
		if out != want {
			t.Fatalf("stdout = %q, want %q", out, want)
		}
	})

	t.Run("print-path with a relative outfile prints it absolute", func(t *testing.T) {
		code, out, errOut := briefRun(t, repo, "--print-path", "plan.md", "1", "rel-brief.md")
		if code != 0 {
			t.Fatalf("exit = %d, stderr %q", code, errOut)
		}
		want := filepath.Join(repo, "rel-brief.md") + "\n"
		if out != want {
			t.Fatalf("stdout = %q, want %q", out, want)
		}
		if _, err := os.Stat(filepath.Join(repo, "rel-brief.md")); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("outside a git repository writes the brief without a section", func(t *testing.T) {
		dir := t.TempDir()
		t.Setenv("GIT_CEILING_DIRECTORIES", filepath.Dir(dir))
		if err := os.WriteFile(filepath.Join(dir, "plan.md"), []byte(briefPlan), 0o644); err != nil {
			t.Fatal(err)
		}
		code, _, errOut := briefRun(t, dir, "plan.md", "1", "brief.md")
		if code != 0 {
			t.Fatalf("exit = %d, stderr %q", code, errOut)
		}
		b, err := os.ReadFile(filepath.Join(dir, "brief.md"))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), "## Instruction files") || !strings.Contains(string(b), "Do the sub change.") {
			t.Errorf("unexpected brief:\n%s", b)
		}
	})

	exits := []struct {
		name string
		args []string
		code int
	}{
		{"no arguments", nil, 2},
		{"one argument", []string{"plan.md"}, 2},
		{"too many arguments", []string{"plan.md", "1", "a.md", "extra"}, 2},
		{"missing plan file", []string{"nosuch.md", "1"}, 2},
		{"unknown task", []string{"plan.md", "99"}, 3},
		{"path-like task id is unknown", []string{"plan.md", "../1"}, 3},
	}
	for _, tt := range exits {
		t.Run(tt.name, func(t *testing.T) {
			code, _, errOut := briefRun(t, repo, tt.args...)
			if code != tt.code {
				t.Errorf("exit = %d, want %d", code, tt.code)
			}
			if errOut == "" {
				t.Errorf("exit %d with no stderr message", code)
			}
		})
	}
}

func TestBriefAncestorHeadingsPrecedeTaskText(t *testing.T) {
	got, err := taskBrief(context.Background(), nil, parseBriefPlan(t), "5.1", "", testNames)
	if err != nil {
		t.Fatal(err)
	}
	anc, leaf := strings.Index(got, "### Task 5: Group"), strings.Index(got, "Leaf body text.")
	if anc < 0 || leaf < 0 || anc > leaf {
		t.Errorf("ancestor heading at %d, task text at %d; want heading first:\n%s", anc, leaf, got)
	}
}

func TestBriefCommandPlanPathErrorKinds(t *testing.T) {
	repo := briefRepo(t)
	blocked := filepath.Join(repo, "file.txt")
	if err := os.WriteFile(blocked, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	_, _, missing := briefRun(t, repo, "nope.md", "1")
	if !strings.Contains(missing, "no such plan file") {
		t.Errorf("missing plan stderr = %q", missing)
	}
	_, _, other := briefRun(t, repo, "file.txt/plan.md", "1")
	if strings.Contains(other, "no such plan file") || !strings.Contains(other, "not a directory") {
		t.Errorf("ENOTDIR stderr = %q, want the real error", other)
	}
}

// TestBriefSpecPath checks R10: a task whose text names a spec requirement
// id gets the spec path, from the plan's **Spec:** pointer, resolved against
// the repo root; a task with no R-id, or a plan with no spec, gets none.
func TestBriefSpecPath(t *testing.T) {
	repo := briefRepo(t)
	r := openRepo(t, repo)
	src := "# Engine plan: demo\n\n**Spec:** `docs/spec.md` (R1-R3)\n**Goal:** Ship it.\n\n" +
		"```spindle-run\ntype = \"feat\"\nslug = \"demo\"\n```\n\n" +
		"### Task 1: Named\n\n```spindle-task\nid = \"1\"\n```\n\nSpec R2 and R3.\n\n" +
		"### Task 2: Plain\n\n```spindle-task\nid = \"2\"\n```\n\nNo requirement here; Run it.\n"
	p, err := plan.Parse("plan.md", []byte(src))
	if err != nil {
		t.Fatal(err)
	}
	want := "Spec: " + filepath.Join(r.Root, "docs/spec.md")
	got, err := taskBrief(context.Background(), r, p, "1", "", testNames)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, "\n"+want+"\n") {
		t.Errorf("brief of a task naming R-ids lacks %q:\n%s", want, got)
	}
	got, err = taskBrief(context.Background(), r, p, "2", "", testNames)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(got, "Spec: ") {
		t.Errorf("brief of a task with no R-id has a spec line:\n%s", got)
	}
	noSpec, err := plan.Parse("plan.md", []byte(strings.Replace(src, "**Spec:** `docs/spec.md` (R1-R3)\n", "", 1)))
	if err != nil {
		t.Fatal(err)
	}
	got, err = taskBrief(context.Background(), nil, noSpec, "1", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(got, "Spec: ") {
		t.Errorf("brief from a plan with no spec has a spec line:\n%s", got)
	}
}
