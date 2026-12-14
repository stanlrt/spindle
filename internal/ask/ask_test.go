package ask

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

func readGolden(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func errStrings(errs []error) []string {
	var out []string
	for _, e := range errs {
		out = append(out, e.Error())
	}
	return out
}

func checkErrs(t *testing.T, got []error, want []string) {
	t.Helper()
	g := errStrings(got)
	if len(g) != len(want) {
		t.Fatalf("errors:\n got  %q\n want %q", g, want)
	}
	for i := range want {
		if g[i] != want[i] {
			t.Fatalf("error %d:\n got  %q\n want %q", i, g[i], want[i])
		}
	}
}

func goodOpt(label string) Option {
	return Option{
		Label:        label,
		Summary:      "Do it.",
		Pros:         []string{"Quick"},
		Cons:         []string{"Narrow"},
		Consequences: Consequences{Cost: "Low."},
	}
}

func goodQ() *Question {
	a := goodOpt("A")
	a.Recommended = true
	a.Why = "It is quick."
	return &Question{
		ID:       "pick-one",
		Question: "Which way?",
		Context:  "Two ways exist.",
		Options:  []Option{a, goodOpt("B")},
	}
}

func words(n int) string {
	return strings.TrimSpace(strings.Repeat("word ", n))
}

func TestParseFileValid(t *testing.T) {
	q, err := ParseFile(filepath.Join("testdata", "valid.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if q.ID != "storage-choice" || len(q.Options) != 2 {
		t.Fatalf("decoded %+v", q)
	}
	if !q.Options[0].Recommended || q.Options[0].Why == "" {
		t.Fatalf("recommended option not decoded: %+v", q.Options[0])
	}
	if q.Options[1].Consequences.Cost != "About 5 USD a month." {
		t.Fatalf("consequences not decoded: %+v", q.Options[1].Consequences)
	}
	checkErrs(t, Validate(q), nil)
}

func TestParseUnknownKey(t *testing.T) {
	src := "id = \"x\"\nquestion = \"q\"\ncontext = \"c\"\nbogus = 1\n"
	_, err := Parse([]byte(src))
	if err == nil || err.Error() != `question: line 4: unknown key "bogus"` {
		t.Fatalf("got %v", err)
	}
}

func TestParseUnknownConsequenceKey(t *testing.T) {
	src := "id = \"x\"\nquestion = \"q\"\ncontext = \"c\"\n\n[[option]]\nlabel = \"A\"\n\n[option.consequences]\ncolour = \"red\"\n"
	_, err := Parse([]byte(src))
	if err == nil || !strings.HasPrefix(err.Error(), "question: line ") || !strings.Contains(err.Error(), `unknown key "option.consequences.colour"`) {
		t.Fatalf("got %v", err)
	}
}

func TestParseDecoderError(t *testing.T) {
	_, err := Parse([]byte("id = \n"))
	if err == nil || !strings.HasPrefix(err.Error(), "question: line 1: ") {
		t.Fatalf("got %v", err)
	}
}

func TestParseTypeError(t *testing.T) {
	src := "id = \"x\"\nquestion = \"q\"\ncontext = \"c\"\n\n[[option]]\nlabel = \"A\"\npros = \"not a list\"\n"
	_, err := Parse([]byte(src))
	if err == nil || !strings.HasPrefix(err.Error(), "question: line 7: ") || !strings.Contains(err.Error(), "pros") {
		t.Fatalf("got %v", err)
	}
}

func TestParseMissingFile(t *testing.T) {
	_, err := ParseFile(filepath.Join("testdata", "nope.toml"))
	if err == nil || !strings.HasPrefix(err.Error(), "question: ") || !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("got %v", err)
	}
	_, err = ParseAnswerFile(filepath.Join("testdata", "nope.md"))
	if err == nil || !strings.HasPrefix(err.Error(), "answer: ") || !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("got %v", err)
	}
}

func TestRenderGolden(t *testing.T) {
	q, err := ParseFile(filepath.Join("testdata", "valid.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := Render(q, 80), readGolden(t, "valid.golden"); got != want {
		t.Fatalf("render mismatch\n--- got\n%s\n--- want\n%s", got, want)
	}
}

func TestRenderWidth50(t *testing.T) {
	q, err := ParseFile(filepath.Join("testdata", "valid.toml"))
	if err != nil {
		t.Fatal(err)
	}
	got := Render(q, 50)
	if want := readGolden(t, "valid-w50.golden"); got != want {
		t.Fatalf("render mismatch\n--- got\n%s\n--- want\n%s", got, want)
	}
	for _, line := range strings.Split(got, "\n") {
		if n := utf8.RuneCountInString(line); n > 50 {
			t.Fatalf("line over 50 columns (%d): %q", n, line)
		}
	}
}

func TestRenderDefaultWidth(t *testing.T) {
	q, err := ParseFile(filepath.Join("testdata", "valid.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if Render(q, 0) != Render(q, 80) {
		t.Fatal("width 0 must render at 80 columns")
	}
}

func TestRenderMultiline(t *testing.T) {
	q, err := ParseFile(filepath.Join("testdata", "multiline.toml"))
	if err != nil {
		t.Fatal(err)
	}
	checkErrs(t, Validate(q), nil)
	if got, want := Render(q, 80), readGolden(t, "multiline.golden"); got != want {
		t.Fatalf("render mismatch\n--- got\n%s\n--- want\n%s", got, want)
	}
}

func TestRenderOpenGolden(t *testing.T) {
	q, err := ParseFile(filepath.Join("testdata", "open.toml"))
	if err != nil {
		t.Fatal(err)
	}
	checkErrs(t, Validate(q), nil)
	if got, want := Render(q, 80), readGolden(t, "open.golden"); got != want {
		t.Fatalf("render mismatch\n--- got\n%s\n--- want\n%s", got, want)
	}
}

func TestValidateValid(t *testing.T) {
	checkErrs(t, Validate(goodQ()), nil)
}

func TestValidateErrors(t *testing.T) {
	cases := []struct {
		name string
		mod  func(q *Question)
		want []string
	}{
		{"missing id", func(q *Question) { q.ID = "" }, []string{"missing id"}},
		{"bad id", func(q *Question) { q.ID = "Pick_One" }, []string{`id "Pick_One" is not kebab-case (at most 5 words)`}},
		{"six word id", func(q *Question) { q.ID = "a-b-c-d-e-f" }, []string{`id "a-b-c-d-e-f" is not kebab-case (at most 5 words)`}},
		{"missing question", func(q *Question) { q.Question = " " }, []string{"missing question"}},
		{"missing context", func(q *Question) { q.Context = "" }, []string{"missing context"}},
		{"one option only", func(q *Question) { q.Options = q.Options[:1] },
			[]string{"one option only: give two or more, or none for an open question"}},
		{"missing label", func(q *Question) { q.Options[1].Label = "" }, []string{"option 2: missing label"}},
		{"missing summary", func(q *Question) { q.Options[1].Summary = "" }, []string{"option 2: missing summary"}},
		{"missing pros", func(q *Question) { q.Options[1].Pros = nil }, []string{"option 2: missing pros"}},
		{"missing cons", func(q *Question) { q.Options[1].Cons = nil }, []string{"option 2: missing cons"}},
		{"duplicate label", func(q *Question) { q.Options[1].Label = "A" }, []string{`option 2: duplicate label "A"`}},
		{"no consequences", func(q *Question) { q.Options[1].Consequences = Consequences{} },
			[]string{"option 2: no consequences (give at least one of: user_experience, security, performance, cost, maintenance, reversibility)"}},
		{"no recommended", func(q *Question) { q.Options[0].Recommended = false; q.Options[0].Why = "" },
			[]string{"no recommended option"}},
		{"more than one recommended", func(q *Question) { q.Options[1].Recommended = true; q.Options[1].Why = "Also." },
			[]string{"more than one recommended option"}},
		{"recommended not first", func(q *Question) {
			q.Options[0].Recommended = false
			q.Options[0].Why = ""
			q.Options[1].Recommended = true
			q.Options[1].Why = "It is quick."
		}, []string{"the recommended option must come first"}},
		{"missing why", func(q *Question) { q.Options[0].Why = "" }, []string{"option 1: missing why"}},
		{"why on non-recommended", func(q *Question) { q.Options[1].Why = "Nope." },
			[]string{"option 2: why on an option that is not recommended"}},
		{"long cons sentence", func(q *Question) { q.Options[1].Cons = []string{words(26)} },
			[]string{"option 2 cons 1: sentence over 25 words: \"word word word word word word word word...\""}},
		{"long dimension", func(q *Question) { q.Options[1].Consequences.Cost = words(26) },
			[]string{"option 2 cost: sentence over 25 words: \"word word word word word word word word...\""}},
		{"long user_experience key", func(q *Question) { q.Options[1].Consequences = Consequences{UserExperience: words(26)} },
			[]string{"option 2 user_experience: sentence over 25 words: \"word word word word word word word word...\""}},
		{"blank pros item", func(q *Question) { q.Options[1].Pros = []string{"Fast", " "} },
			[]string{"option 2: missing pros"}},
		{"duplicate label ignores spaces", func(q *Question) { q.Options[1].Label = "A " },
			[]string{`option 2: duplicate label "A "`}},
		{"long question", func(q *Question) { q.Question = words(26) + "?" },
			[]string{"question: sentence over 25 words: \"word word word word word word word word...\""}},
		{"long summary", func(q *Question) { q.Options[0].Summary = words(26) + "." },
			[]string{"option 1 summary: sentence over 25 words: \"word word word word word word word word...\""}},
		{"long why", func(q *Question) { q.Options[0].Why = words(26) },
			[]string{"option 1 why: sentence over 25 words: \"word word word word word word word word...\""}},
		{"long sentence among short ones", func(q *Question) {
			q.Context = "Short one. " + words(26) + ". Short two."
		}, []string{"context: sentence over 25 words: \"word word word word word word word word...\""}},
		{"25 words is allowed", func(q *Question) { q.Options[1].Cons = []string{words(25)} }, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			q := goodQ()
			c.mod(q)
			checkErrs(t, Validate(q), c.want)
		})
	}
}

func TestOpenQuestionValid(t *testing.T) {
	q := &Question{ID: "open-one", Question: "What now?", Context: "Nothing is decided."}
	checkErrs(t, Validate(q), nil)
}

func writeTemp(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "answer.md")
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func intp(n int) *int { return &n }

func TestParseAnswerValid(t *testing.T) {
	a, err := ParseAnswerFile(filepath.Join("testdata", "answer-valid.md"))
	if err != nil {
		t.Fatal(err)
	}
	if a.Choice == nil || *a.Choice != 1 || a.Note != "Local disk for now." {
		t.Fatalf("decoded %+v", a)
	}
	if err := CheckAnswer(goodQ(), a); err != nil {
		t.Fatalf("valid choice rejected: %v", err)
	}
}

func TestParseAnswerOpenWithNote(t *testing.T) {
	a, err := ParseAnswerFile(filepath.Join("testdata", "answer-open.md"))
	if err != nil {
		t.Fatal(err)
	}
	q := &Question{ID: "branch-name", Question: "q?", Context: "c."}
	if err := CheckAnswer(q, a); err != nil {
		t.Fatalf("open answer with note rejected: %v", err)
	}
}

func TestCheckAnswerErrors(t *testing.T) {
	open := &Question{ID: "branch-name", Question: "q?", Context: "c."}
	cases := []struct {
		name string
		q    *Question
		a    *Answer
		want string
	}{
		{"choice out of range", goodQ(), &Answer{Choice: intp(3)}, "answer: choice 3 out of range (1-2)"},
		{"choice zero", goodQ(), &Answer{Choice: intp(0)}, "answer: choice 0 out of range (1-2)"},
		{"choice required", goodQ(), &Answer{Note: "why not"}, "answer: choice required (the question has options)"},
		{"open needs note", open, &Answer{}, "answer: open question needs a note"},
		{"open blank note", open, &Answer{Note: "  "}, "answer: open question needs a note"},
		{"open takes no choice", open, &Answer{Choice: intp(1), Note: "x"}, "answer: an open question takes no choice"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := CheckAnswer(c.q, c.a)
			if err == nil || err.Error() != c.want {
				t.Fatalf("got %v, want %q", err, c.want)
			}
		})
	}
}

func TestParseAnswerErrors(t *testing.T) {
	cases := []struct {
		name    string
		content string
		want    string
	}{
		{"no front matter", "choice = 1\n", "answer: missing front matter"},
		{"unterminated", "+++\nchoice = 1\n", "answer: unterminated front matter"},
		{"unknown key", "+++\nchoice = 1\nbogus = 2\n+++\n", `answer: line 3: unknown key "bogus"`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := ParseAnswerFile(writeTemp(t, c.content))
			if err == nil || err.Error() != c.want {
				t.Fatalf("got %v, want %q", err, c.want)
			}
		})
	}
}

func TestOptionActionParsed(t *testing.T) {
	src := `id = "fix-waves"
question = "Which path?"
context = "Three paths exist."

[[option]]
label = "Fix"
summary = "Run another fix wave."
pros = ["Quick"]
cons = ["Costs time"]
recommended = true
why = "It is quick."
action = "wave"

[option.consequences]
cost = "Low."

[[option]]
label = "Retry"
summary = "Run the same wave again."
pros = ["Simple"]
cons = ["Repeats work"]
action = "wave"

[option.consequences]
cost = "Low."

[[option]]
label = "Stop"
summary = "Stop the run."
pros = ["Safe"]
cons = ["Unfinished"]

[option.consequences]
reversibility = "Easy to resume."
`
	q, err := Parse([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	if q.Options[0].Action != "wave" {
		t.Fatalf("action not decoded: %+v", q.Options[0])
	}
	want := []string{"wave", "wave", ""}
	got := q.Actions()
	if len(got) != len(want) {
		t.Fatalf("Actions() = %q, want %q", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("Actions() = %q, want %q", got, want)
		}
	}
	checkErrs(t, Validate(q), nil)
	if Render(q, 80) == "" {
		t.Fatal("render is empty")
	}
	// The action is for the machine: the human render of the question is the
	// render of the same question without its action lines (1.6).
	plain, err := Parse([]byte(strings.ReplaceAll(src, "action = \"wave\"\n", "")))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := Render(q, 80), Render(plain, 80); got != want {
		t.Errorf("render with actions:\n%s\nwithout:\n%s", got, want)
	}
}

func TestOptionActionInvalid(t *testing.T) {
	cases := []struct {
		name   string
		action string
		want   string
	}{
		{"upper case", "Wave", `option 2: invalid action "Wave" (use lower-case letters and -)`},
		{"underscore", "fix_wave", `option 2: invalid action "fix_wave" (use lower-case letters and -)`},
		{"digit", "wave2", `option 2: invalid action "wave2" (use lower-case letters and -)`},
		{"space", "fix wave", `option 2: invalid action "fix wave" (use lower-case letters and -)`},
		{"leading space", " wave", `option 2: invalid action " wave" (use lower-case letters and -)`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			q := goodQ()
			q.Options[1].Action = c.action
			checkErrs(t, Validate(q), []string{c.want})
		})
	}
}
