package templates

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/ask"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/report"
	"github.com/stanlrt/spindle/internal/testutil"
)

var (
	writer   = []model.Status{model.StatusDone, model.StatusDoneWithConcerns, model.StatusBlockedContext, model.StatusBlockedReasoning, model.StatusBlockedDesign, model.StatusNeedsContext}
	reviewer = []model.Status{model.StatusPass, model.StatusPassMinor, model.StatusFail}
	roles    = map[string]struct {
		role     model.Role
		statuses []model.Status
		phrases  []string
	}{
		"implementer":       {model.RoleImplementer, writer, []string{"spindle run --step", "spindle ask", "Do not commit", "--exclusive", "Never pipe a test command; read its output with `spindle logs <job>` after the job ends."}},
		"fixer":             {model.RoleFixer, writer, []string{"spindle run --step", "spindle ask", "Do not commit", "--exclusive", "Never pipe a test command; read its output with `spindle logs <job>` after the job ends.", "under `## Open findings`", "Minors are in scope", "`## Inputs` reports carry", "`## Run` lines"}},
		"task-reviewer":     {model.RoleTaskReviewer, reviewer, []string{"Do not re-run", "[[declined]]", "Never pipe a test command; read its output with `spindle logs <job>` after the job ends."}},
		"final-reviewer":    {model.RoleFinalReviewer, reviewer, []string{"Do not re-run", "[[declined]]", "fix-wave delta", "The first review covers the full branch"}},
		"refactor-reviewer": {model.RoleRefactorReviewer, reviewer, []string{"[[declined]]", "fix-wave delta", "The first review covers the full branch"}},
		"plan-reviewer":     {model.RolePlanReviewer, []model.Status{model.StatusPass, model.StatusFixed, model.StatusNeedsHuman}, []string{"risk", "produces"}},
		"plan-consultant":   {model.RolePlanConsultant, []model.Status{model.StatusReplan, model.StatusGuidance, model.StatusNeedsHuman}, []string{"replan", "guidance"}},
	}
)

// fenced returns the bodies of fenced blocks whose info string is info. A
// fence of 3+ backticks closes only on a line of the same backtick run.
func fenced(text, info string) []string {
	var out []string
	lines := strings.Split(text, "\n")
	for i := 0; i < len(lines); i++ {
		l := strings.TrimSpace(lines[i])
		n := len(l) - len(strings.TrimLeft(l, "`"))
		if n < 3 {
			continue
		}
		open, tag := l[:n], strings.TrimSpace(l[n:])
		var body []string
		j := i + 1
		for ; j < len(lines) && strings.TrimSpace(lines[j]) != open; j++ {
			body = append(body, lines[j])
		}
		if tag == info {
			out = append(out, strings.Join(body, "\n")+"\n")
		}
		i = j
	}
	return out
}

func TestTemplate(t *testing.T) {
	for _, name := range Names {
		t.Run(name, func(t *testing.T) {
			text, err := Get(name)
			if err != nil {
				t.Fatal(err)
			}
			if m := testutil.BannedNames.FindString(text); m != "" {
				t.Errorf("names a product or harness: %q", m)
			}
			if testutil.ArgDigit.MatchString(text) {
				t.Error("contains $<digit>")
			}
			if name == "question" {
				blocks := fenced(text, "toml")
				if len(blocks) != 1 {
					t.Fatalf("%d toml blocks, want 1", len(blocks))
				}
				q, err := ask.Parse([]byte(blocks[0]))
				if err != nil {
					t.Fatal(err)
				}
				if errs := ask.Validate(q); len(errs) > 0 {
					t.Fatalf("example question invalid: %v", errs)
				}
				return
			}
			spec := roles[name]
			for _, p := range append([]string{"by the PID", "pkill"}, spec.phrases...) {
				if !strings.Contains(text, p) {
					t.Errorf("missing required phrase %q", p)
				}
			}
			blocks := fenced(text, "report")
			if len(blocks) != 1 {
				t.Fatalf("%d report blocks, want 1", len(blocks))
			}
			r, err := report.Parse(name, []byte(blocks[0]))
			if err != nil {
				t.Fatal(err)
			}
			if err := report.Validate(r, spec.role, spec.statuses); err != nil {
				t.Fatalf("example report invalid: %v", err)
			}
		})
	}
}

func TestAllNamesPresentAndNoExtras(t *testing.T) {
	for _, n := range Names {
		if _, err := os.Stat(n + ".md"); err != nil {
			t.Errorf("missing %s.md", n)
		}
	}
	md, _ := filepath.Glob("*.md")
	if len(md) != len(Names) {
		t.Errorf("files %v, want exactly Names", md)
	}
}

func TestGoldenNamesCovered(t *testing.T) {
	goldens, _ := filepath.Glob("../internal/engine/testdata/golden/*.txt")
	if len(goldens) == 0 {
		t.Fatal("no goldens found")
	}
	for _, g := range goldens {
		b, _ := os.ReadFile(g)
		for _, l := range strings.Split(string(b), "\n") {
			if name, ok := strings.CutPrefix(l, "template: "); ok {
				if _, err := Get(name); err != nil {
					t.Errorf("%s: %v", filepath.Base(g), err)
				}
			}
		}
	}
}

func TestGet(t *testing.T) {
	if _, err := Get("nope"); err == nil || !strings.Contains(err.Error(), `unknown template "nope"`) {
		t.Fatalf("err = %v", err)
	}
	if _, err := Get("question"); err != nil {
		t.Fatal(err)
	}
}

func TestTemplateCommand(t *testing.T) {
	c := TemplateCommand()
	var out, errb bytes.Buffer
	if code := c.Run(context.Background(), nil, &out, &errb); code != 0 || strings.Fields(out.String())[0] != "implementer" {
		t.Fatalf("list: code %d out %q", code, out.String())
	}
	out.Reset()
	want, _ := Get("question")
	if code := c.Run(context.Background(), []string{"question"}, &out, &errb); code != 0 || out.String() != want {
		t.Fatalf("question: code %d", code)
	}
	if code := c.Run(context.Background(), []string{"nope"}, &out, &errb); code != 1 {
		t.Fatalf("unknown: code %d", code)
	}
	if code := c.Run(context.Background(), []string{"a", "b"}, &out, &errb); code != 2 {
		t.Fatalf("two args: code %d", code)
	}
}
