package gate

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/trunk"
)

func TestParse(t *testing.T) {
	got := parse(t, folder("core-imports", fullTOML, map[string]string{"plants/by-hand/run*": "#!/bin/sh\n", "plants/by-hand/data/x.bin": "\x00", "notes.md": "x"}))
	want := Gate{
		Name: "core-imports", Rule: "Core packages never reach the old engine", Source: "design decision, 2026-12-27", Owner: "maintainer",
		Cmd: "scripts/import-check", Inputs: []string{"src/**", "deps.txt"}, Owns: []string{"scripts/import-check"},
		Versions: "scripts/import-check --version", Env: []string{"CHECK_LEVEL"}, Budget: 90 * time.Second, When: AtLanding, Blocks: Yes,
	}
	if len(got.Plants) != 2 || got.Plants[0].Name != "p" || string(got.Plants[0].Patch) != "patch" || got.Plants[1].Name != "by-hand" || len(got.Plants[1].Folder) != 2 {
		t.Errorf("plants = %+v", got.Plants)
	}
	got.Plants = nil
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Parse = %+v\nwant    %+v", got, want)
	}

	short := parse(t, folder("short", shortTOML, nil))
	if short.Budget != time.Minute || short.When != AtEdit || short.Blocks != Proposed {
		t.Errorf("defaults = %s, %q, %q", short.Budget, short.When, short.Blocks)
	}
}

func TestParseRefuses(t *testing.T) {
	for _, tc := range []struct {
		name, toml string
		want       []string
	}{
		{"nothing", "", []string{
			"docs/spindle/gates/x/gate.toml: rule: is missing", "source: is missing", "owner: is missing", "cmd: is missing", "inputs: is missing"}},
		{"syntax", "rule = ", []string{"gate.toml:1: syntax: "}},
		{"wrong type", strings.Replace(shortTOML, `["src/**"]`, `"src/**"`, 1), []string{"gate.toml:5: inputs: is not a list of strings"}},
		{"unknown key", shortTOML + "input = []", []string{"gate.toml:6: input: is not a known key; remove it, or use one of rule, source, owner, cmd, question, inputs, owns, versions, env, budget, when, blocks"}},
		{"blank command", strings.Replace(shortTOML, `"true"`, `" "`, 1), []string{"cmd: is missing or empty"}},
		{"control character", strings.Replace(shortTOML, `"true"`, `"a\u001b"`, 1), []string{"cmd: holds the character U+001B"}},
		{"no inputs", strings.Replace(shortTOML, `["src/**"]`, `[]`, 1), []string{"inputs: is missing or empty"}},
		{"inputs that match nothing", strings.Replace(shortTOML, `["src/**"]`, `["./src", "../x", "!a"]`, 1), []string{
			`inputs: glob "./src" matches nothing in this form; write "src"`, `glob "../x" leaves the repository`, "list only what the rule is about and what the check reads"}},
		{"owns that match nothing", shortTOML + `owns = ["a/{b,c}"]`, []string{`owns: glob "a/{b,c}" lists alternatives`}},
		{"empty versions", shortTOML + `versions = ""`, []string{"versions: is missing or empty"}},
		{"variable with a value", shortTOML + `env = ["A", "B=1"]`, []string{`env: "B=1" is not the name of a variable`}},
		{"budget", shortTOML + `budget = "0s"`, []string{`budget: "0s" is not a time above zero`}},
		{"empty budget", shortTOML + `budget = ""`, []string{`budget: "" is not a time above zero`}},
		{"when", shortTOML + `when = "always"`, []string{`when: is "always"; write one of ["edit" "land"]`}},
		{"blocks", shortTOML + `blocks = "Yes"`, []string{`blocks: is "Yes"; write one of ["proposed" "yes" "no"]`}},
		{"remote", strings.Replace(shortTOML, "cmd", "remote", 1), []string{"remote: is not supported by this version; "}},
		{"both cmd and question", shortTOML + "question = \"Does it hold?\"\n", []string{"question: cannot be set beside cmd"}},
		{"blank question", strings.Replace(strings.Replace(shortTOML, "cmd", "question", 1), `"true"`, `" "`, 1), []string{"question: is missing or empty"}},
		{"keys of a number", shortTOML + "limit = 3\nbetter = \"lower\"\nratchet = true\nautomate = true", []string{"automate: is not supported", "limit: is not supported", "better: is not supported", "ratchet: is not supported"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, problems := Parse(folder("x", tc.toml, nil))
			wantProblems(t, problems, tc.want...)
		})
	}
}

func TestParseRefusesNames(t *testing.T) {
	for _, name := range []string{"Core", "a_b", "a b", "-a", strings.Repeat("a", 61)} {
		_, problems := Parse(folder(name, shortTOML, nil))
		wantProblems(t, problems, "name: ")
	}
	parse(t, folder("a-name-with-more-than-five-words", shortTOML, nil))
	_, problems := Parse(Folder{Name: "x", Files: folder("x", "", nil).Files[1:]})
	wantProblems(t, problems, "gate.toml: file: is missing")
}

func TestParseRefusesPlants(t *testing.T) {
	for _, tc := range []struct {
		name  string
		files map[string]string
		want  string
	}{
		{"file of another kind", map[string]string{"plants/a.diff": ""}, "docs/spindle/gates/x/plants: a.diff: is no plant"},
		{"patch without a name", map[string]string{"plants/.patch": ""}, ".patch: is no plant"},
		{"patch with another name", map[string]string{"plants/A.patch": ""}, "A: is not kebab-case"},
		{"folder without a run", map[string]string{"plants/a/go": ""}, `a: has no executable "run"`},
		{"run that is not executable", map[string]string{"plants/a/run": ""}, `a: has no executable "run"`},
		{"run in a deeper folder", map[string]string{"plants/a/b/run*": ""}, `a: has no executable "run"`},
		{"path out of the folder", map[string]string{"plants/a/run*": "", "plants/a/../../../evil": ""}, `a: holds the path "../../../evil", which may lead out of its folder`},
		{"path out of the folder on Windows", map[string]string{"plants/a/run*": "", `plants/a/..\evil`: ""}, `a: holds the path "..\\evil", which may lead out of its folder`},
		{"one name twice", map[string]string{"plants/p/run*": ""}, "p: is the name of a patch and of a folder"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, problems := Parse(folder("x", shortTOML, tc.files))
			wantProblems(t, problems, tc.want)
		})
	}
	_, problems := Parse(Folder{Name: "x", Files: folder("x", shortTOML, nil).Files[:1]})
	wantProblems(t, problems, "plants: holds no plant")
}

func TestFolders(t *testing.T) {
	got, problems := Folders([]trunk.File{
		{Path: Dir + "/README.md"}, {Path: Dir + "/a/gate.toml"}, {Path: Dir + "/a/plants/p.patch"}, {Path: Dir + "/b/gate.toml"}, {Path: "elsewhere/c/gate.toml"},
	})
	if len(got) != 2 || got[0].Name != "a" || len(got[0].Files) != 2 || got[1].Name != "b" || len(got[1].Files) != 1 {
		t.Errorf("Folders = %+v, want a with two files and b with one", got)
	}
	wantProblems(t, problems)
	got, problems = Folders([]trunk.File{{Path: Dir + "/core-imports.toml"}, {Path: Dir + "/A note"}})
	if len(got) != 0 {
		t.Errorf("Folders = %+v, want none", got)
	}
	wantProblems(t, problems,
		"docs/spindle/gates: core-imports.toml: lies in the folder of no gate, so nothing reads it; move it to core-imports/gate.toml",
		"docs/spindle/gates: A note: lies in the folder of no gate, so nothing reads it; move it to <name>/gate.toml")
	_, problems = Folders([]trunk.File{{Path: Dir}})
	wantProblems(t, problems, "file: is a file, but must be the folder of the gates; ")
}

func TestQuestionGateParseSelectAndProtect(t *testing.T) {
	// Valid question-only gate without plants defaults to Blocks == Yes.
	qTOML := `
rule     = "No hardcoded secrets"
source   = "security policy"
owner    = "team"
question = "Are all secrets loaded from config?"
inputs   = ["pkg/**"]
`
	f := Folder{Name: "no-secrets", Files: []trunk.File{{Path: Dir + "/no-secrets/gate.toml", Data: []byte(qTOML)}}}
	g, problems := Parse(f)
	wantProblems(t, problems)
	if g.Question != "Are all secrets loaded from config?" || g.Blocks != Yes {
		t.Fatalf("got question=%q blocks=%q", g.Question, g.Blocks)
	}

	// Explicit blocks = "proposed" is accepted and excluded by SelectQuestions.
	fProp := Folder{Name: "prop-q", Files: []trunk.File{{Path: Dir + "/prop-q/gate.toml", Data: []byte(qTOML + "blocks = \"proposed\"\n")}}}
	gProp, problems := Parse(fProp)
	wantProblems(t, problems)
	if gProp.Blocks != Proposed {
		t.Fatalf("expected Proposed, got %q", gProp.Blocks)
	}

	// Blank question without plants emits only question error, not spurious missing-plant error.
	fBlank := Folder{Name: "blank-q", Files: []trunk.File{{Path: Dir + "/blank-q/gate.toml", Data: []byte(strings.Replace(qTOML, `"Are all secrets loaded from config?"`, `" "`, 1))}}}
	_, problems = Parse(fBlank)
	wantProblems(t, problems, "question: is missing or empty")

	// Select skips question gates; SelectQuestions returns only blocking matching gates and ignores TaskFile.
	if got := Select([]Gate{g, gProp}, []string{"pkg/a.go"}, true); len(got) != 0 {
		t.Errorf("Select should skip question gates, got %+v", got)
	}
	if qs := SelectQuestions([]Gate{g, gProp}, []string{"pkg/a.go"}); len(qs) != 1 || qs[0].Name != "gate/no-secrets" {
		t.Errorf("SelectQuestions matching = %+v", qs)
	}
	if qs := SelectQuestions([]Gate{g}, []string{"other/a.go", "docs/spindle/tasks/a/task.toml"}); len(qs) != 0 {
		t.Errorf("SelectQuestions non-matching/taskfile = %+v", qs)
	}

	// CheckBranchGates catches tampering with Question on an existing blocking gate.
	tampered := g
	tampered.Question = "Is everything fine?"
	if probs := CheckBranchGates([]Gate{g}, []Gate{tampered}); len(probs) == 0 {
		t.Errorf("expected CheckBranchGates to flag modified Question field")
	}
}
