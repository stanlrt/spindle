package task

import (
	"reflect"
	"slices"
	"strings"
	"testing"
)

const example = `
title   = "Export reports as CSV"
needs   = ["report-model"]
touches = ["internal/report/**", "cmd/export/**"]
profile = "big"

[[accept]]
rule   = "An export read back gives the same rows"
check  = "$SPINDLE_CHECKS/roundtrip.sh"
budget = "90s"

[[accept]]
rule        = "A user can start the export from the reports page"
check       = "$SPINDLE_CHECKS/from-the-page.sh"
deliverable = true

[[accept]]
rule     = "The columns match the ones in the spec"
question = "Which test proves the column order?"

[[accept]]
rule = "The build stays small"
gate = "binary-size"
`

func TestParseExample(t *testing.T) {
	got, problems := Parse(openFolder("export-csv", example))
	wantProblems(t, problems)
	want := Task{
		ID:      "export-csv",
		Title:   "Export reports as CSV",
		Needs:   []string{"report-model"},
		Touches: []string{"internal/report/**", "cmd/export/**"},
		Profile: "big",
		Accept: []Accept{
			{Rule: "An export read back gives the same rows", Check: "$SPINDLE_CHECKS/roundtrip.sh", Budget: "90s"},
			{Rule: "A user can start the export from the reports page", Check: "$SPINDLE_CHECKS/from-the-page.sh", Deliverable: true},
			{Rule: "The columns match the ones in the spec", Question: "Which test proves the column order?"},
			{Rule: "The build stays small", Gate: "binary-size"},
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Parse = %+v\nwant %+v", got, want)
	}
}

func TestParseStubNeedsOnlyATitle(t *testing.T) {
	got, problems := Parse(stubFolder("later", `title = "Later"`))
	wantProblems(t, problems)
	if !got.Stub {
		t.Error("a folder without a spec is not a stub")
	}
}

func TestTaskID(t *testing.T) {
	for _, tc := range []struct {
		id   string
		want []string
	}{
		{"export-csv", nil},
		{"v2", nil},
		{"a-b-c-d-e", nil},
		{"a-b-c-d-e-f", []string{"docs/spindle/tasks/a-b-c-d-e-f: id: \"a-b-c-d-e-f\" is not kebab-case with at most five words; rename the folder"}},
		{"gate", []string{`id: "gate" is reserved`}},
		{"gate-list", nil},
		{strings.Repeat("a", 60), nil},
		{strings.Repeat("a", 61), []string{"id: has 61 characters, but at most 60 are allowed; rename the folder"}},
		{"Export", []string{"kebab-case"}},
		{"export_csv", []string{"kebab-case"}},
		{"export--csv", []string{"kebab-case"}},
		{"-export", []string{"kebab-case"}},
		{"export-", []string{"kebab-case"}},
		{"été", []string{"kebab-case"}},
	} {
		t.Run(tc.id, func(t *testing.T) {
			_, problems := Parse(stubFolder(tc.id, `title = "T"`))
			wantProblems(t, problems, tc.want...)
		})
	}
}

// TestParseRefusesStub covers the rules that hold with and without a spec.
func TestParseRefusesStub(t *testing.T) {
	const title = "title = \"T\"\n"
	entry := func(body string) string { return title + "[[accept]]\n" + body }
	for _, tc := range []struct {
		name, toml string
		want       []string
	}{
		{"no file content", "", []string{"docs/spindle/tasks/x/task.toml: title: is missing or empty; "}},
		{"blank title", `title = " "`, []string{"title: is missing or empty"}},
		{"tab in title", `title = "a\tb"`, []string{"title: holds the character U+0009, which is not allowed here; write it as one line of text"}},
		{"newline in title", `title = "a\nb"`, []string{"title: holds the character U+000A"}},
		{"carriage return in title", `title = "a\rb"`, []string{"title: holds the character U+000D"}},
		{"NUL in title", `title = "a\u0000b"`, []string{"title: holds the character U+0000"}},
		{"escape in title", `title = "a\u001bb"`, []string{"title: holds the character U+001B"}},
		{"next line in title", `title = "a\u0085b"`, []string{"title: holds the character U+0085"}},
		{"line separator in title", `title = "a\u2028b"`, []string{"title: holds the character U+2028"}},
		{"paragraph separator in title", `title = "a\u2029b"`, []string{"title: holds the character U+2029"}},

		{"control character in the other keys", title + `needs = ["a\u0000"]
touches = ["a", "b\u001b"]
profile = "\u007f"`, []string{"profile: holds the character U+007F, ", "needs: holds the character U+0000, ", "touches: holds the character U+001B, "}},
		{"control character in each text of an entry", entry(`rule = "a\u0000"
check = "b\u0000"
budget = "60s\u0000"`), []string{"accept[1].rule: holds ", "accept[1].check: holds ", "accept[1].budget: holds ", "accept[1].budget: "}},
		{"control character in a gate", entry("rule = \"r\"\ngate = \"a\\u0000\""), []string{"accept[1].gate: holds "}},
		{"control character in a question", entry("rule = \"r\"\nquestion = \"a\\u0000\""), []string{"accept[1].question: holds "}},
		{"tabs and newlines in an entry", entry("rule = \"\"\"a\r\n\tb\nc\"\"\"\ncheck = \"c\""), nil},
		{"carriage return alone in an entry", entry("rule = \"a\\rb\"\ncheck = \"c\""), []string{"accept[1].rule: holds the character U+000D"}},

		{"syntax error", title + "needs = [", []string{"task.toml:2: syntax: "}},
		{"wrong type", title + "needs = \"a\"", []string{`task.toml:2: needs: is not a list of strings; write it like ["a", "b"]`}},
		{"every wrong type is named", "profile = 3\ntitle = 1\ntouches = [\"a\", 2]", []string{"task.toml:2: title: is not a string", "task.toml:1: profile: ", "task.toml:3: touches: "}},
		{"wrong type in the second entry", entry("rule = \"r\"\ncheck = \"c\"\n[[accept]]\nrule = \"s\"\ndeliverable = 1"), []string{"task.toml: accept[2].deliverable: is not true or false"}},
		{"a bad glob beside a wrong type", "title = 1\ntouches = [\"/a\"]", []string{"title: is not a string", "touches: glob "}},
		{"one entry in place of a list", title + "[accept]\nrule = \"r\"", []string{"accept: is not a list of tables; write each entry under its own [[accept]] line"}},
		{"entry that is no table", title + "accept = [1]", []string{"accept[1]: is not a table; "}},
		{"unknown key", title + "status = \"done\"", []string{"task.toml:2: status: is not a known key; "}},
		{"unknown key in an entry", entry("rule = \"r\"\ncheck = \"c\"\ntitle = \"x\""), []string{"task.toml: accept[1].title: is not a known key; remove it, or use one of rule, check, gate, question, human, files, budget, deliverable"}},
		{"unknown key in an inline entry", title + `accept = [{rule = "r", check = "c", nope = 1}]`, []string{"accept[1].nope: is not a known key"}},
		{"unknown table", title + "[metrics]\nx = 1", []string{"task.toml:2: metrics: is not a known key; remove it, or use one of title, needs, touches, profile, group, priority, accept"}},
		{"unknown table inside a table", title + "[a.b]\nx = 1", []string{"a: is not a known key"}},
		{"unknown keys in two entries", entry("rule = \"r\"\ncheck = \"c\"\nnope = 1\n[[accept]]\nrule = \"s\"\ncheck = \"c\"\nnope = 2"),
			[]string{"task.toml: accept[1].nope: ", "task.toml: accept[2].nope: "}},
		{"unknown key below a text that looks like it", "title = \"T\"\nprofile = \"\"\"\nstatus = 1\n\"\"\"\nstatus = 1", []string{"task.toml:5: status: "}},
		{"unknown key that needs quotes", title + `"a\u001bb" = 1`, []string{`task.toml:2: "a\x1bb": is not a known key`}},
		{"key in other case", "Title = \"T\"", []string{"task.toml:1: Title: is not a known key", "title: is missing"}},

		{"parent folder", title + `touches = ["../x/**"]`, []string{`touches: glob "../x/**" leaves the repository`}},
		{"parent folder further in", title + `touches = ["a/../../x"]`, []string{"leaves the repository"}},
		{"absolute path", title + `touches = ["/etc/**"]`, []string{"leaves the repository"}},
		{"empty glob", title + `touches = [""]`, []string{`touches: an empty glob matches the whole repository; write "**"`}},
		{"leading dot", title + `touches = ["./docs/**"]`, []string{`matches nothing in this form; write "docs/**"`}},
		{"only a dot", title + `touches = ["."]`, []string{`matches nothing in this form; write "**"`}},
		{"parent folder inside", title + `touches = ["a/../b"]`, []string{`write "b"`}},
		{"malformed glob", title + `touches = ["a/[x"]`, []string{`touches: glob "a/[x" is malformed`}},
		{"class without a member", title + `touches = ["x/[!]"]`, []string{`touches: glob "x/[!]" is malformed`}},
		{"class with an unknown name", title + `touches = ["x/[[:letters:]]"]`, []string{`touches: glob "x/[[:letters:]]" is malformed`}},
		{"classes with a bracket or a dash", title + `touches = ["x/[!-a]*", "x/[!]a]", "x/[]a]", "x/[a-z0-9_-]*", "x/[[:alpha:]]"]`, nil},
		{"folder with a wildcard and a slash", title + `touches = ["docs/*/"]`, []string{`touches: glob "docs/*/" matches nothing in this form; write "docs/*/**"`}},
		{"two stars and a slash", title + `touches = ["docs/**/"]`, []string{`write "docs/**"`}},
		{"leading blank", title + `touches = [" a/**"]`, []string{`touches: glob " a/**" starts or ends with a blank; write "a/**"`}},
		{"trailing blank", title + `touches = ["a/** "]`, []string{`write "a/**"`}},
		{"negation", title + `touches = ["!a/**"]`, []string{`touches: glob "!a/**" cannot leave files out; list only what the task will change, or write "\\!a/**" if the name starts with that character`}},
		{"pathspec magic", title + `touches = [":(glob)a"]`, []string{`touches: glob ":(glob)a" is a pathspec of git; `}},
		{"short pathspec magic", title + `touches = [":!a"]`, []string{"is a pathspec of git"}},
		{"separator of Windows", title + `touches = ['internal\auth\**']`, []string{`touches: glob "internal\\auth\\**" holds a backslash that looks like a separator of folders; write "/" between folders`}},
		{"braces", title + `touches = ["{a,b}/**"]`, []string{`touches: glob "{a,b}/**" lists alternatives in braces, which match nothing; write one glob for each`}},
		{"nested braces", title + `touches = ["a.{x,{y,z}}"]`, []string{"lists alternatives in braces"}},
		{"range in braces", title + `touches = ["a{1..3}"]`, []string{"lists alternatives in braces"}},
		{"names that look special", title + `touches = ["{{name}}/**", "a b/c", "a!/b", "a:b", 'a\{b,c\}', '\!a', '\:a', "app/[id]/**", "[!x]/**"]`, nil},
		{"each bad glob is named", title + `touches = ["/a", "ok/", "/b"]`, []string{`"/a"`, `"/b"`}},

		{"need on a condition", title + `needs = ["logo/dialog"]`, nil},
		{"malformed condition need", title + `needs = ["logo/"]`, []string{`needs: "logo/" is not a valid task or condition reference`}},
		{"nested condition need", title + `needs = ["logo/a/b"]`, []string{`needs: "logo/a/b" is not a valid task or condition reference`}},

		{"entry without a rule", entry(`check = "c"`), []string{"accept[1].rule: is missing or empty"}},
		{"entry without a judge", entry(`rule = "r"`), []string{"accept[1]: names no judge; give it exactly one of check, gate, question and human"}},
		{"entry with a blank judge", entry("rule = \"r\"\ncheck = \" \""), []string{"accept[1].check: is empty; "}},
		{"entry with two judges", entry("rule = \"r\"\ncheck = \"c\"\ngate = \"g\""), []string{"accept[1]: names 2 judges (check, gate)"}},
		{"entry with an empty judge beside another", entry("rule = \"r\"\ncheck = \"\"\ngate = \"g\""), []string{"accept[1].check: is empty; "}},
		{"entries are counted from one", entry("rule = \"r\"\ncheck = \"c\"\n[[accept]]\ncheck = \"c\""), []string{"accept[2].rule: "}},
		{"repeated rule", entry("rule = \"r\"\ncheck = \"c\"\n[[accept]]\nrule = \"s\"\ngate = \"g\"\n[[accept]]\nrule = \"r \"\nquestion = \"q\""),
			[]string{"accept[3].rule: repeats the rule of accept[1]; "}},
		{"human entry", entry("rule = \"r\"\nhuman = \"dialog\""), nil},
		{"human entry with files", entry("rule = \"r\"\nhuman = \"dialog\"\nfiles = [\"a/**\"]"), nil},
		{"empty human beside a judge", entry("rule = \"r\"\ncheck = \"c\"\nhuman = \"\""), []string{"accept[1].human: is empty"}},
		{"blank human alone", entry("rule = \"r\"\nhuman = \" \""), []string{"accept[1].human: is empty"}},
		{"bad human name", entry("rule = \"r\"\nhuman = \"Bad Name\""), []string{"accept[1].human: \"Bad Name\" is not kebab-case"}},
		{"duplicate human name", entry("rule = \"r1\"\nhuman = \"dialog\"\n[[accept]]\nrule = \"r2\"\nhuman = \"dialog\""), []string{"accept[2].human: repeats the human condition name of accept[1]"}},
		{"overlapping part files", entry("rule = \"r1\"\nhuman = \"p1\"\nfiles = [\"design/**\"]\n[[accept]]\nrule = \"r2\"\nhuman = \"p2\"\nfiles = [\"design/export/**\"]"), []string{"accept[2].files: overlaps accept[1] on \"design/export/**\" and \"design/**\""}},
		{"disjoint part files", entry("rule = \"r1\"\nhuman = \"p1\"\nfiles = [\"design/a/**\"]\n[[accept]]\nrule = \"r2\"\nhuman = \"p2\"\nfiles = [\"design/b/**\"]"), nil},
		{"human with empty files", entry("rule = \"r\"\nhuman = \"dialog\"\nfiles = []"), []string{"accept[1].files: is empty"}},
		{"human with bad file glob", entry("rule = \"r\"\nhuman = \"dialog\"\nfiles = [\"../escape/**\"]"), []string{"accept[1].files: glob \"../escape/**\" leaves the repository"}},
		{"empty files without human", entry("rule = \"r\"\ncheck = \"c\"\nfiles = []"), []string{"accept[1].files: belongs to a human entry"}},
		{"files without human", entry("rule = \"r\"\ncheck = \"c\"\nfiles = [\"a/**\"]"), []string{"accept[1].files: belongs to a human entry"}},
		{"budget without check", entry("rule = \"r\"\ngate = \"g\"\nbudget = \"60s\""), []string{"accept[1].budget: belongs to a check entry"}},
		{"budget that is no duration", entry("rule = \"r\"\ncheck = \"c\"\nbudget = \"soon\""), []string{`accept[1].budget: "soon" is not a time above zero; write it like "60s"`}},
		{"empty budget", entry("rule = \"r\"\ncheck = \"c\"\nbudget = \"\""), []string{`accept[1].budget: "" is not a time above zero`}},
		{"budget of zero", entry("rule = \"r\"\ncheck = \"c\"\nbudget = \"0s\""), []string{"accept[1].budget: "}},

		{"all problems at once", "needs = [\"a/\"]\ntouches = [\"/x\"]", []string{"touches: ", "title: ", "needs: "}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, problems := Parse(stubFolder("x", tc.toml))
			wantProblems(t, problems, tc.want...)
		})
	}
}

// A decoder that fills a struct goes through the keys in random order. The
// graph would then change from pass to pass, although no file did.
func TestSameBytesGiveTheSameTask(t *testing.T) {
	for _, toml := range []string{
		"title = 1\nneeds = [\"a\"]\ntouches = [\"b/**\"]\nprofile = 3\n",
		"title = \"T\"\nneeds = [\"a\"]\nNeeds = [\"b\"]\ntouches = [\"b/**\"]\nTouches = []\n",
	} {
		first, firstProblems := Parse(openFolder("x", toml))
		if !slices.Equal(first.Needs, []string{"a"}) || !slices.Equal(first.Touches, []string{"b/**"}) {
			t.Errorf("Parse(%q) = %+v, want the needs and touches that are right", toml, first)
		}
		for range 100 {
			again, problems := Parse(openFolder("x", toml))
			if !reflect.DeepEqual(again, first) || !slices.Equal(problems, firstProblems) {
				t.Fatalf("Parse(%q) = %+v, %q; before: %+v, %q", toml, again, problems, first, firstProblems)
			}
		}
	}
}

// TestParseRefusesWithSpec covers the rules that only a spec brings.
func TestParseRefusesWithSpec(t *testing.T) {
	const good = "title = \"T\"\ntouches = [\"a/**\"]\n"
	second := "\n[[accept]]\nrule = \"s\"\nquestion = \"q\"\n"
	for _, tc := range []struct {
		name, toml, spec string
		want             []string
	}{
		{"complete", good + acceptOne + second, "# S\n", nil},
		{"no touches", "title = \"T\"\n" + acceptOne, "# S\n", []string{"task.toml: touches: is missing, but the task has a spec; "}},
		{"no accept", good, "# S\n", []string{"accept: is missing, but the task has a spec"}},
		{"no deliverable", good + second, "# S\n", []string{"accept: marks no entry as deliverable"}},
		{"two deliverables", good + acceptOne + second + "deliverable = true\n", "# S\n", []string{"accept: marks 2 entries as deliverable"}},
		{"open question", good + acceptOne, "# S\n\n## Open questions\n\n- Which port?\n",
			[]string{"docs/spindle/tasks/x/spec.md:5: ## Open questions: holds an open question; "}},
		{"empty list of questions", good + acceptOne, "# S\n\n## Open questions\n\nNone.\n", nil},
		{"blank spec", good + acceptOne, "\n", []string{"spec.md: content: is empty; "}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := openFolder("x", tc.toml)
			f.Spec = []byte(tc.spec)
			_, problems := Parse(f)
			wantProblems(t, problems, tc.want...)
		})
	}
}

func TestProblemText(t *testing.T) {
	p := Problem{File: "a/task.toml", Line: 3, Key: "needs", Rule: "is bad", Fix: "remove it"}
	if got, want := p.Error(), "a/task.toml:3: needs: is bad; remove it"; got != want {
		t.Errorf("Error() = %q, want %q", got, want)
	}
	if got := (Problem{File: "f", Key: "k", Rule: "r", Fix: "x"}).Error(); strings.Contains(got, ":0") {
		t.Errorf("Error() = %q shows a line that is not known", got)
	}
}

func TestParseGroup(t *testing.T) {
	long := strings.Repeat("a", 61)
	for _, tc := range []struct {
		name, toml string
		wantGroup  string
		wantProbs  []string
	}{
		{"omitted", "title = \"T\"\n", "", nil},
		{"empty", "title = \"T\"\ngroup = \"\"\n", "", nil},
		{"valid kebab", "title = \"T\"\ngroup = \"auth-v2\"\n", "auth-v2", nil},
		{"five words", "title = \"T\"\ngroup = \"a-b-c-d-e\"\n", "a-b-c-d-e", nil},
		{"six words", "title = \"T\"\ngroup = \"a-b-c-d-e-f\"\n", "a-b-c-d-e-f", []string{`group: "a-b-c-d-e-f" is not kebab-case with at most five words`}},
		{"contains slash", "title = \"T\"\ngroup = \"auth/v2\"\n", "auth/v2", []string{`group: "auth/v2" is not kebab-case`}},
		{"path traversal", "title = \"T\"\ngroup = \"../escape\"\n", "../escape", []string{`group: "../escape" is not kebab-case`}},
		{"uppercase", "title = \"T\"\ngroup = \"Auth\"\n", "Auth", []string{`group: "Auth" is not kebab-case`}},
		{"whitespace", "title = \"T\"\ngroup = \"   \"\n", "   ", []string{`group: "   " is not kebab-case`}},
		{"too long", "title = \"T\"\ngroup = \"" + long + "\"\n", long, []string{"group: has 61 characters, but at most 60 are allowed"}},
		{"wrong type", "title = \"T\"\ngroup = 42\n", "", []string{"group: is not a string; write it in quotes"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, probs := Parse(stubFolder("x", tc.toml))
			if got.Group != tc.wantGroup {
				t.Errorf("Group = %q, want %q", got.Group, tc.wantGroup)
			}
			wantProblems(t, probs, tc.wantProbs...)
		})
	}
}
