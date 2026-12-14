package plan

import (
	"fmt"
	"strings"
	"testing"
)

const diffBase = "# Plan\n\n```spindle-run\ntype = \"feat\"\nslug = \"demo\"\n```\n\n" +
	"## Shared symbols\n\n| Symbol | Producer |\n|---|---|\n| `A` | 1 |\n\nIntro prose.\n\n" +
	"## Task 1: One\n\nDo one.\n\n- [ ] step\n\n```spindle-task\nid = \"1\"\nfiles = [\"a.go\", \"b.go\"]\nproduces = [\"A\"]\nconsumes = []\ntest = \"go test\"\n```\n\n" +
	"### Task 1.1: Child\n\nChild prose.\n\n```spindle-task\nid = \"1.1\"\nfiles = [\"c.go\"]\ntest = \"go test\"\n```\n\n" +
	"## Task 2: Two\n\nDo two.\n\n```spindle-task\nid = \"2\"\nfiles = [\"d.go\"]\ntest = \"go test\"\n```\n"

func diffParse(t *testing.T, src string) *Plan {
	t.Helper()
	p, err := Parse("p.md", []byte(src))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	return p
}

func edit(t *testing.T, old, new string) *Plan {
	t.Helper()
	if !strings.Contains(diffBase, old) {
		t.Fatalf("base lacks %q", old)
	}
	return diffParse(t, strings.Replace(diffBase, old, new, 1))
}

func TestClassifyNone(t *testing.T) {
	base := diffParse(t, diffBase)
	for name, p := range map[string]*Plan{
		"same":        diffParse(t, diffBase),
		"whitespace":  edit(t, "Do one.", "Do   one.\n"),
		"tick":        edit(t, "- [ ] step", "- [x] step"),
		"files order": edit(t, `["a.go", "b.go"]`, `["b.go", "a.go"]`),
		"table moved": diffParse(t, strings.Replace(diffBase,
			"## Shared symbols\n\n| Symbol | Producer |\n|---|---|\n| `A` | 1 |\n\nIntro prose.\n",
			"Intro prose.\n\n## Shared symbols\n\n| Symbol | Producer |\n|---|---|\n| `A` | 1 |\n", 1)),
	} {
		t.Run(name, func(t *testing.T) {
			if got := Classify(base, p).Kind; got != ChangeNone {
				t.Fatalf("Kind = %s, want none", got)
			}
		})
	}
	if got := Classify(base, base); got.Kind != ChangeNone || got.Added != nil || got.Tasks != nil {
		t.Fatalf("Classify = %+v", got)
	}
}

func TestClassifyBookkeeping(t *testing.T) {
	base := diffParse(t, diffBase)
	edge := edit(t, "consumes = []", `consumes = ["B"]`)
	row := edit(t, "| `A` | 1 |", "| `A` | 1 |\n| `B` | 2 |")
	for name, p := range map[string]*Plan{"consumes edge": edge, "symbol row": row} {
		t.Run(name, func(t *testing.T) {
			if got := Classify(base, p).Kind; got != ChangeBookkeeping {
				t.Fatalf("Kind = %s, want bookkeeping", got)
			}
		})
	}
}

func TestClassifyFilesAdded(t *testing.T) {
	base := diffParse(t, diffBase)
	got := Classify(base, edit(t, `["c.go"]`, `["c.go", "c_test.go"]`))
	if got.Kind != ChangeFilesAdded || fmt.Sprint(got.Added) != "map[1.1:[c_test.go]]" {
		t.Fatalf("Classify = %+v, want files-added 1.1:[c_test.go]", got)
	}
}

func TestClassifyFileRemovedIsStructural(t *testing.T) {
	base := diffParse(t, diffBase)
	got := Classify(base, edit(t, `["a.go", "b.go"]`, `["a.go"]`))
	if got.Kind != ChangeStructural || fmt.Sprint(got.Tasks) != "[1]" {
		t.Fatalf("Classify = %+v, want structural [1]", got)
	}
	swap := Classify(base, edit(t, `["c.go"]`, `["e.go"]`))
	if swap.Kind != ChangeStructural {
		t.Fatalf("swap Kind = %s, want structural", swap.Kind)
	}
}

func TestClassifyProse(t *testing.T) {
	base := diffParse(t, diffBase)
	for name, p := range map[string]*Plan{
		"leaf text":   edit(t, "Child prose.", "Child prose changed."),
		"parent text": edit(t, "Do one.", "Do one, then more."),
		"step text":   edit(t, "- [ ] step", "- [ ] step with more words"),
		"issue ref":   edit(t, "Child prose.", "Child prose.\n\n#123 is fixed."),
		"shebang":     edit(t, "Child prose.", "Child prose.\n\n#!/bin/sh"),
	} {
		t.Run(name, func(t *testing.T) {
			if got := Classify(base, p); got.Kind != ChangeProse || got.Tasks != nil || got.Added != nil {
				t.Fatalf("Classify = %+v, want prose", got)
			}
		})
	}
}

func TestClassifyStructural(t *testing.T) {
	base := diffParse(t, diffBase)
	for name, tc := range map[string]struct {
		p     *Plan
		tasks string
	}{
		"preamble prose": {edit(t, "Intro prose.", "Other intro."), "[]"},
		"test key":       {edit(t, "files = [\"d.go\"]\ntest = \"go test\"", "files = [\"d.go\"]\ntest = \"go test ./x/\""), "[2]"},
		"heading text":   {edit(t, "### Task 1.1: Child", "### Task 1.1: Kid"), "[1.1]"},
		"inner heading":  {edit(t, "Child prose.", "Child prose.\n\n#### Notes"), "[1.1]"},
	} {
		t.Run(name, func(t *testing.T) {
			got := Classify(base, tc.p)
			if got.Kind != ChangeStructural || fmt.Sprint(got.Tasks) != tc.tasks {
				t.Fatalf("Classify = %+v, want structural %s", got, tc.tasks)
			}
		})
	}
	extra := diffBase + "\n## Task 3: Three\n\nDo three.\n\n```spindle-task\nid = \"3\"\nfiles = [\"e.go\"]\ntest = \"go test\"\n```\n"
	got := Classify(base, diffParse(t, extra))
	if got.Kind != ChangeStructural || fmt.Sprint(got.Tasks) != "[3]" {
		t.Fatalf("added task: %+v", got)
	}
	under := strings.Replace(diffBase, "## Task 2:",
		"### Task 1.2: Sibling\n\nText.\n\n```spindle-task\nid = \"1.2\"\nfiles = [\"f.go\"]\ntest = \"go test\"\n```\n\n## Task 2:", 1)
	got = Classify(base, diffParse(t, under))
	if got.Kind != ChangeStructural || fmt.Sprint(got.Tasks) != "[1.2]" {
		t.Fatalf("task under parent: %+v", got)
	}
	if got := Classify(diffParse(t, extra), base); got.Kind != ChangeStructural || fmt.Sprint(got.Tasks) != "[3]" {
		t.Fatalf("removed task: %+v", got)
	}
	// A heading-like line inside a fenced block of the body is body text.
	fenced := strings.Replace(diffBase, "Child prose.", "Child prose.\n\n```sh\n# one\n```", 1)
	other := strings.Replace(fenced, "# one", "# two", 1)
	if got := Classify(diffParse(t, fenced), diffParse(t, other)).Kind; got != ChangeProse {
		t.Fatalf("fenced comment: Kind = %s, want prose", got)
	}
}

func TestClassifyMixedIsStructural(t *testing.T) {
	base := diffParse(t, diffBase)
	both := diffParse(t, strings.Replace(strings.Replace(diffBase, `["c.go"]`, `["c.go", "c_test.go"]`, 1),
		"consumes = []", `consumes = ["B"]`, 1))
	if got := Classify(base, both); got.Kind != ChangeStructural || fmt.Sprint(got.Tasks) != "[1 1.1]" {
		t.Fatalf("files plus consumes: %+v", got)
	}
	prose := diffParse(t, strings.Replace(strings.Replace(diffBase, "consumes = []", `consumes = ["B"]`, 1),
		"Do two.", "Do two differently.", 1))
	if got := Classify(base, prose); got.Kind != ChangeBookkeeping {
		t.Fatalf("consumes plus prose: %+v, want bookkeeping", got)
	}
	grant := diffParse(t, strings.Replace(strings.Replace(diffBase, `["c.go"]`, `["c.go", "c_test.go"]`, 1),
		"Do two.", "Do two differently.", 1))
	if got := Classify(base, grant); got.Kind != ChangeFilesAdded || fmt.Sprint(got.Added) != "map[1.1:[c_test.go]]" {
		t.Fatalf("files plus prose: %+v, want files-added", got)
	}
	heading := diffParse(t, strings.Replace(strings.Replace(diffBase, "consumes = []", `consumes = ["B"]`, 1),
		"## Task 2: Two", "## Task 2: Second", 1))
	if got := Classify(base, heading); got.Kind != ChangeStructural {
		t.Fatalf("consumes plus heading: %+v, want structural", got)
	}
}

func TestClassifySymbolTableForms(t *testing.T) {
	bare := strings.Replace(diffBase, "## Shared symbols\n\n", "", 1)
	base := diffParse(t, bare)
	row := diffParse(t, strings.Replace(bare, "| `A` | 1 |", "| `A` | 1 |\n| `B` | 2 |", 1))
	if got := Classify(base, row).Kind; got != ChangeBookkeeping {
		t.Fatalf("unheaded table row: Kind = %s, want bookkeeping", got)
	}
	tight := diffParse(t, strings.Replace(bare, "| `A` | 1 |", "|`A`|1|", 1))
	if got := Classify(base, tight).Kind; got != ChangeNone {
		t.Fatalf("reformatted row: Kind = %s, want none", got)
	}
	fenced := strings.Replace(diffBase, "Intro prose.", "```sh\n# Shared symbols\n| Symbol | x |\n```\n\nIntro prose.", 1)
	other := strings.Replace(fenced, "| Symbol | x |", "| Symbol | y |", 1)
	if got := Classify(diffParse(t, fenced), diffParse(t, other)).Kind; got != ChangeStructural {
		t.Fatalf("fenced text: Kind = %s, want structural", got)
	}
}

// A CRLF plan's closing fence closes its block: the carriage return is not
// part of the fence.
func TestIsClosingIgnoresCarriageReturn(t *testing.T) {
	if !isClosing("```\r", "```") || !isClosing("~~~ \t\r", "~~~") {
		t.Error("a closing fence with a trailing carriage return does not close")
	}
}
