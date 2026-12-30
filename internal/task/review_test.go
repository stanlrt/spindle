package task

import (
	"reflect"
	"slices"
	"strings"
	"testing"
)

// asked holds one question of each kind.
var asked = append([]Question{
	RuleQuestion("accept/3", "the columns match", "Which test proves the order?"),
	TypeQuestion("payments", "Prices and refunds"),
}, StandingQuestions()...)

const passingReview = `
verdict = "pass"
coverage = "full"
not_checked = "None"

[[answers]]
question = "accept/3"
answer   = "yes"
evidence = "TestColumns"

[[answers]]
question = "type/payments"
answer   = "unsure"
evidence = "price.go changes a label"

[[answers]]
question = "reached"
answer   = "yes"
evidence = "main.go:12 calls Export"

[[answers]]
question = "unguarded-rule"
answer   = "no"
evidence = "Read the spec, 4 rules"
`

const oneFinding = `
[[findings]]
rule   = "errors are wrapped"
place  = "export.go:12"
reason = "returns the bare error"
`

func editOf(t *testing.T, src string) func(old, new string) string {
	return func(old, new string) string {
		t.Helper()
		if !strings.Contains(src, old) {
			t.Fatalf("the example lacks %q", old)
		}
		return strings.Replace(src, old, new, 1)
	}
}

// failing is the passing review with the verdict "fail" and one finding.
func failing(t *testing.T) string {
	return editOf(t, passingReview)(`"pass"`, `"fail"`) + oneFinding
}

func TestParseReview(t *testing.T) {
	answers := []Answer{
		{"accept/3", asked[0].Text, Yes, "TestColumns"},
		{"type/payments", asked[1].Text, Unsure, "price.go changes a label"},
		{"reached", asked[2].Text, Yes, "main.go:12 calls Export"},
		{"unguarded-rule", asked[3].Text, No, "Read the spec, 4 rules"},
	}
	broken := slices.Clone(answers)
	broken[0].Reply = No
	explained := strings.Replace(failing(t), `"yes"`, `"no"`, 1) + "questions = [\"accept/3\"]\n"
	for _, tc := range []struct {
		name, src string
		want      Review
		passed    bool
	}{
		{"pass", passingReview, Review{Verdict: Pass, Coverage: CoverageFull, Answers: answers, NotChecked: "None"}, true},
		{"fail", failing(t), Review{Verdict: Fail, Coverage: CoverageFull, Answers: answers, NotChecked: "None",
			Findings: []Finding{{nil, "errors are wrapped", "export.go:12", "returns the bare error"}}}, false},
		{"fail with a broken rule", explained, Review{Verdict: Fail, Coverage: CoverageFull, Answers: broken, NotChecked: "None",
			Findings: []Finding{{[]string{"accept/3"}, "errors are wrapped", "export.go:12", "returns the bare error"}}}, false},
		{"blanks around rule and place", strings.NewReplacer(`"errors are wrapped"`, `" errors are wrapped\n"`, `"export.go:12"`, `" export.go:12 "`).Replace(failing(t)),
			Review{Verdict: Fail, Coverage: CoverageFull, Answers: answers, NotChecked: "None",
				Findings: []Finding{{nil, "errors are wrapped", "export.go:12", "returns the bare error"}}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, problems := ParseReview("review.toml", []byte(tc.src), asked)
			wantProblems(t, problems)
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("ParseReview = %+v\nwant %+v", got, tc.want)
			}
			if got.Passed(asked) != tc.passed {
				t.Errorf("Passed = %v, want %v", !tc.passed, tc.passed)
			}
		})
	}
}

func TestParseReviewRefuses(t *testing.T) {
	edit := editOf(t, passingReview)
	failing := failing(t)
	editFail := editOf(t, failing)
	reached := "[[answers]]\nquestion = \"reached\"\nanswer   = \"yes\"\nevidence = \"main.go:12 calls Export\"\n"
	typed := "[[answers]]\nquestion = \"type/payments\"\nanswer   = \"unsure\"\nevidence = \"price.go changes a label\"\n"
	for _, tc := range []struct {
		name, src string
		want      []string
	}{
		{"missing verdict", edit("verdict = \"pass\"\n", ""), []string{`review.toml: verdict: is missing or empty; write one of "pass", "fail"`}},
		{"unknown verdict", edit(`"pass"`, `"Pass"`), []string{`verdict: "Pass" is not a known word`}},
		{"missing not_checked", edit("not_checked = \"None\"\n", ""), []string{"not_checked: is missing or empty"}},
		{"blank not_checked", edit(`"None"`, `" "`), []string{"not_checked: is missing or empty"}},
		{"unanswered standing question", edit(reached, ""), []string{`answers: has no entry for the question "reached"`}},
		{"unanswered type", edit(typed, ""), []string{`answers: has no entry for the question "type/payments"`}},
		{"answer without question", edit(`question = "reached"`, ""), []string{"answers[3].question: is missing or empty", `for the question "reached"`}},
		{"answer to another question", edit(`"reached"`, `"other"`), []string{`answers[3].question: "other" is no question of this review`, `for the question "reached"`}},
		{"second answer", passingReview + reached, []string{`answers[5].question: "reached" is answered in answers[3] already`}},
		{"missing answer", edit("answer   = \"unsure\"\n", ""), []string{`answers[2].answer: is missing or empty; write one of "yes", "no", "unsure"`}},
		{"unknown answer", edit(`"unsure"`, `"maybe"`), []string{`answers[2].answer: "maybe" is not a known word`}},
		{"missing evidence", edit("evidence = \"TestColumns\"\n", ""), []string{"answers[1].evidence: is missing or empty"}},
		{"None as evidence", edit("TestColumns", "none."), []string{`answers[1].evidence: is "none.", which is not allowed here`}},
		{"finding without rule", editFail("errors are wrapped", ""), []string{"findings[1].rule: is missing or empty"}},
		{"finding without place", editFail("place  = \"export.go:12\"\n", ""), []string{"findings[1].place: is missing or empty"}},
		{"None as the rule of a finding", editFail("errors are wrapped", "None"), []string{`findings[1].rule: is "None"`}},
		{"None as the place of a finding", editFail("export.go:12", "None"), []string{`findings[1].place: is "None"`}},
		{"finding without reason", editFail("returns the bare error", "None"), []string{`findings[1].reason: is "None"`}},
		{"place on two lines", editFail("export.go:12", `a\nb`), []string{"findings[1].place: holds the character U+000A"}},
		{"finding twice", failing + oneFinding, []string{"findings[2]: repeats the rule and the place of findings[1]"}},
		{"finding twice in another case", failing + strings.Replace(oneFinding, `"errors are wrapped"`, `"Errors are wrapped "`, 1), []string{"findings[2]: repeats the rule and the place of findings[1]"}},
		{"finding for an unknown question", failing + "questions = [\"accept/3\", \"other\"]\n", []string{`findings[1].questions: "other" is no question of this review`}},
		{"finding for no question", failing + "questions = []\n", []string{"findings[1].questions: is empty"}},
		{"finding for one question twice", failing + "questions = [\"accept/3\", \"accept/3\"]\n", []string{`findings[1].questions: names "accept/3" twice`}},
		{"finding with a single name", failing + "questions = \"accept/3\"\n", []string{"findings[1].questions: is not a list of strings"}},
		{"broken rule without its finding", editFail(`"yes"`, `"no"`), []string{`findings: has no entry for the answer "no" to "accept/3"`}},
		{"broken rule, finding for another question", editFail(`"yes"`, `"no"`) + "questions = [\"reached\"]\n", []string{`findings: has no entry for the answer "no" to "accept/3"`}},
		{"broken rule without any finding", strings.Replace(edit(`"pass"`, `"fail"`), `"yes"`, `"no"`, 1), []string{`findings: has no entry for the answer "no" to "accept/3"`}},
		{"same rule at another place", failing + strings.Replace(oneFinding, ":12", ":13", 1), nil},
		{"pass with a finding", passingReview + oneFinding, []string{`verdict: is "pass", but the number of findings is 1`}},
		{"fail without a finding", edit(`"pass"`, `"fail"`), []string{`verdict: is "fail", but there is no finding`}},
		{"pass with a broken rule", edit(`"yes"`, `"no"`), []string{`verdict: is "pass", but the answer to "accept/3" is "no"`}},
		{"pass with an unsure rule", edit(`"yes"`, `"unsure"`), []string{`the answer to "accept/3" is "unsure"`}},
		{"pass with an unguarded rule", edit(`"no"`, `"yes"`), []string{`the answer to "unguarded-rule" is "yes"`}},
		{"pass with partial coverage", edit(`coverage = "full"`, `coverage = "partial"`), []string{`verdict: is "pass", but coverage is "partial"`}},
		{"missing coverage", edit("coverage = \"full\"\n", ""), []string{`coverage: is missing or empty; write one of "full", "partial"`}},
		{"empty coverage", edit(`coverage = "full"`, `coverage = ""`), []string{`coverage: is missing or empty; write one of "full", "partial"`}},
		{"unknown coverage", edit(`coverage = "full"`, `coverage = "half"`), []string{`coverage: "half" is not a known word`}},
		{"blank reviewed_files entry", "reviewed_files = [\"a.go\", \" \"]\n" + passingReview, []string{`reviewed_files: contains an empty path`}},
		{"unknown key", "status = 1\n" + passingReview, []string{"review.toml:1: status: is not a known key"}},
		{"unknown key in an answer", passingReview + "note = 1\n", []string{"answers[4].note: is not a known key"}},
		{"unknown key in a finding", failing + "severity = \"minor\"\n", []string{"findings[1].severity: is not a known key"}},
		{"control character", edit("TestColumns", `a\u001b`), []string{"answers[1].evidence: holds the character U+001B"}},
		{"wrong type", edit(`"None"`, "[]"), []string{"not_checked: is not a string"}},
		{"syntax error", "verdict = \n", []string{"review.toml:1: syntax: "}},
		{"empty file", "", []string{"verdict: ", "coverage: ", `"accept/3"`, `"type/payments"`, `"reached"`, `"unguarded-rule"`, "not_checked: "}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, problems := ParseReview("review.toml", []byte(tc.src), asked)
			wantProblems(t, problems, tc.want...)
			if len(tc.want) > 0 && !reflect.DeepEqual(got, Review{}) {
				t.Errorf("a refused report gives %+v, want it empty", got)
			}
		})
	}
}

// One defect can break two questions with the same rule. The builder answers it
// once.
func TestOneFindingForTwoQuestions(t *testing.T) {
	two := []Question{RuleQuestion("accept/1", "names are short", "Are they?"), RuleQuestion("gate/names", "names are short", "Are they?")}
	const answers = `
verdict = "fail"
coverage = "full"
not_checked = "None"
[[answers]]
question = "accept/1"
answer   = "no"
evidence = "names.go:4"
[[answers]]
question = "gate/names"
answer   = "no"
evidence = "names.go:4"
[[findings]]
rule   = "names are short"
place  = "names.go:4"
reason = "has 60 characters"
`
	r, problems := ParseReview("review.toml", []byte(answers+`questions = ["accept/1", "gate/names"]`), two)
	wantProblems(t, problems)
	if want := []Finding{{[]string{"accept/1", "gate/names"}, "names are short", "names.go:4", "has 60 characters"}}; !reflect.DeepEqual(r.Findings, want) {
		t.Errorf("Findings = %+v, want %+v", r.Findings, want)
	}
	_, problems = ParseReview("review.toml", []byte(answers+`questions = ["accept/1"]`), two)
	wantProblems(t, problems, `findings: has no entry for the answer "no" to "gate/names"; add "gate/names" to the questions of the finding that explains it, or add a [[findings]] entry with questions = ["gate/names"]`)
}

func TestPassed(t *testing.T) {
	review := func(v Verdict, name string, r Reply) Review {
		out := Review{Verdict: v, Coverage: CoverageFull, NotChecked: "None"}
		for _, a := range []Answer{
			{"accept/3", asked[0].Text, Yes, "e"}, {"type/payments", asked[1].Text, No, "e"},
			{"reached", asked[2].Text, Yes, "e"}, {"unguarded-rule", asked[3].Text, No, "e"},
		} {
			if a.Question == name {
				a.Reply = r
			}
			if a.Reply != "" {
				out.Answers = append(out.Answers, a)
			}
		}
		return out
	}
	withFinding := review(Pass, "", "")
	withFinding.Findings = []Finding{{nil, "r", "p", "w"}}
	newer := append(slices.Clone(asked), RuleQuestion("gate/names", "names are short", "Are they?"))
	newerType := append(slices.Clone(asked), TypeQuestion("login", ""))
	reworded := slices.Clone(asked)
	reworded[0] = RuleQuestion("accept/3", "the columns match the spec", "Which test proves the order?")
	widened := slices.Clone(asked)
	widened[1] = TypeQuestion("payments", "Prices, refunds and invoices")
	for _, tc := range []struct {
		name   string
		review Review
		asked  []Question
		want   bool
	}{
		{"all answers good", review(Pass, "", ""), asked, true},
		{"empty review", Review{}, nil, false},
		{"verdict fail", review(Fail, "", ""), asked, false},
		{"open finding", withFinding, asked, false},
		{"rule broken", review(Pass, "accept/3", No), asked, false},
		{"rule unsure", review(Pass, "accept/3", Unsure), asked, false},
		{"rule unanswered", review(Pass, "accept/3", ""), asked, false},
		{"part not reached", review(Pass, "reached", No), asked, false},
		{"part unsure", review(Pass, "reached", Unsure), asked, false},
		{"reached unanswered", review(Pass, "reached", ""), asked, false},
		{"rule unguarded", review(Pass, "unguarded-rule", Yes), asked, false},
		{"unguarded unsure", review(Pass, "unguarded-rule", Unsure), asked, false},
		{"unguarded unanswered", review(Pass, "unguarded-rule", ""), asked, false},
		{"of the type", review(Pass, "type/payments", Yes), asked, true},
		{"type unsure", review(Pass, "type/payments", Unsure), asked, true},
		{"question newer than the review", review(Pass, "", ""), newer, false},
		{"rule reworded after the review", review(Pass, "", ""), reworded, false},
		{"type widened after the review", review(Pass, "", ""), widened, true},
		{"type newer than the review", review(Pass, "", ""), newerType, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.review.Passed(tc.asked); got != tc.want {
				t.Errorf("Passed = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestReviewReply(t *testing.T) {
	login := TypeQuestion("login", "Sessions")
	r := Review{Answers: []Answer{{login.Name, login.Text, No, "e"}}}
	for _, tc := range []struct {
		name string
		q    Question
		want Reply
	}{
		{"answered", login, No},
		{"another type", TypeQuestion("payments", "Sessions"), ""},
		{"widened type", TypeQuestion("login", "Sessions and secrets"), ""},
	} {
		if got := r.Reply(tc.q); got != tc.want {
			t.Errorf("%s: Reply = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestTaskQuestions(t *testing.T) {
	task := Task{Accept: []Accept{
		{Rule: "a", Check: "c"},
		{Rule: "b", Question: "Which test?"},
		{Rule: "c", Gate: "g"},
		{Rule: "d", Question: "Which test?"},
	}}
	got := task.Questions()
	want := []Question{RuleQuestion("accept/2", "b", "Which test?"), RuleQuestion("accept/4", "d", "Which test?")}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Questions = %+v\nwant %+v", got, want)
	}
	if got[0].Rule != "b" || !strings.Contains(got[0].Text, "Which test?") || !strings.HasSuffix(got[0].Text, ": b") {
		t.Errorf("the question %+v lacks its text or its rule", got[0])
	}
}

func TestTypeQuestionText(t *testing.T) {
	if q := TypeQuestion("payments", "Prices"); !strings.Contains(q.Text, `"payments"`) || !strings.HasSuffix(q.Text, "Prices") {
		t.Errorf("Text = %q lacks the type or its meaning", q.Text)
	}
	if q := TypeQuestion("gates", " "); strings.Contains(q.Text, "means") {
		t.Errorf("Text = %q announces a meaning that is missing", q.Text)
	}
}

const builderAnswers = `
[[answers]]
rule   = "errors are wrapped"
place  = "export.go:12"
answer = "fixed"
reason = "wraps it with the path"

[[answers]]
rule   = "errors are wrapped"
place  = "export.go:40"
answer = "rebutted"
reason = "the caller wraps it"
`

func TestParseReportAnswers(t *testing.T) {
	got, problems := ParseReport("report.toml", []byte(builderReport+builderAnswers), reportRules)
	wantProblems(t, problems)
	want := []FindingAnswer{
		{"errors are wrapped", "export.go:12", Fixed, "wraps it with the path"},
		{"errors are wrapped", "export.go:40", Rebutted, "the caller wraps it"},
	}
	if !reflect.DeepEqual(got.Answers, want) {
		t.Errorf("Answers = %+v\nwant %+v", got.Answers, want)
	}

	edit := editOf(t, builderReport+builderAnswers)
	got, problems = ParseReport("report.toml", []byte(edit("\"errors are wrapped\"\nplace  = \"export.go:12\"", "\" errors are wrapped \"\nplace  = \" export.go:12 \"")), reportRules)
	wantProblems(t, problems)
	if !reflect.DeepEqual(got.Answers, want) {
		t.Errorf("with blanks, Answers = %+v\nwant %+v", got.Answers, want)
	}
	for _, tc := range []struct {
		name, src string
		want      []string
	}{
		{"missing rule", edit("rule   = \"errors are wrapped\"\n", ""), []string{"report.toml: answers[1].rule: is missing or empty"}},
		{"blank place", edit("export.go:12", " "), []string{"answers[1].place: is missing or empty"}},
		{"missing answer", edit("answer = \"fixed\"\n", ""), []string{`answers[1].answer: is missing or empty; write one of "fixed", "rebutted"`}},
		{"unknown answer", edit(`"fixed"`, `"later"`), []string{`answers[1].answer: "later" is not a known word`}},
		{"missing reason", edit("reason = \"the caller wraps it\"\n", ""), []string{"answers[2].reason: is missing or empty"}},
		{"None as reason", edit("the caller wraps it", "None"), []string{`answers[2].reason: is "None"`}},
		{"unknown key", builderReport + builderAnswers + "note = 1\n", []string{"answers[2].note: is not a known key"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, problems := ParseReport("report.toml", []byte(tc.src), reportRules)
			wantProblems(t, problems, tc.want...)
		})
	}
}

func TestCheckAnswers(t *testing.T) {
	findings := []Finding{{nil, "errors are wrapped", "export.go:12", "x"}, {nil, "errors are wrapped", "export.go:40", "y"}}
	first := FindingAnswer{"errors are wrapped", "export.go:12", Fixed, "done"}
	second := FindingAnswer{"errors are wrapped", "export.go:40", Rebutted, "wrong"}
	for _, tc := range []struct {
		name     string
		answers  []FindingAnswer
		findings []Finding
		want     []string
	}{
		{"each answered, in any order", []FindingAnswer{second, first}, findings, nil},
		{"answered in another case", []FindingAnswer{{"Errors are wrapped", "export.go:12", Fixed, "done"}, second}, findings, nil},
		{"no findings", nil, nil, nil},
		{"one unanswered", []FindingAnswer{first}, findings, []string{`report.toml: answers: has no entry for the finding "errors are wrapped" at "export.go:40"`}},
		{"none answered", nil, findings, []string{`at "export.go:12"`, `at "export.go:40"`}},
		{"answered twice", []FindingAnswer{first, second, first}, findings, []string{"answers[3]: answers the same finding as answers[1]"}},
		{"answer to an older finding", []FindingAnswer{first}, nil, []string{`answers[1]: "errors are wrapped" at "export.go:12" is no finding of the last review`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wantProblems(t, CheckAnswers("report.toml", tc.answers, tc.findings), tc.want...)
		})
	}
}

func TestReviewCoverage(t *testing.T) {
	fullSrc := "reviewed_files = [\"a.go\", \"././b.go\"]\n" + passingReview
	r, problems := ParseReview("review.toml", []byte(fullSrc), asked)
	wantProblems(t, problems)
	if r.Coverage != CoverageFull || !slices.Equal(r.ReviewedFiles, []string{"a.go", "././b.go"}) {
		t.Fatalf("got coverage=%q reviewed=%v", r.Coverage, r.ReviewedFiles)
	}
	wantProblems(t, r.CheckCoverage("review.toml", []string{"a.go", "b.go", "b.go"}))
	wantProblems(t, r.CheckCoverage("review.toml", []string{"a.go", "b.go", "c.go", "c.go"}),
		`review.toml: reviewed_files: omits 1 changed file(s): c.go`)

	// Omitting reviewed_files or setting reviewed_files = [] must be refused when expectedFiles is non-empty!
	rOmitted, problems := ParseReview("review.toml", []byte(passingReview), asked)
	wantProblems(t, problems)
	wantProblems(t, rOmitted.CheckCoverage("review.toml", []string{"a.go", "b.go"}),
		`review.toml: reviewed_files: omits 2 changed file(s): a.go, b.go`)
	rEmpty, problems := ParseReview("review.toml", []byte("reviewed_files = []\n"+passingReview), asked)
	wantProblems(t, problems)
	wantProblems(t, rEmpty.CheckCoverage("review.toml", []string{"a.go"}),
		`review.toml: reviewed_files: omits 1 changed file(s): a.go`)

	partialFail := strings.Replace(failing(t), `coverage = "full"`, `coverage = "partial"`, 1)
	rf, problems := ParseReview("review.toml", []byte(partialFail), asked)
	wantProblems(t, problems)
	if rf.Passed(asked) {
		t.Errorf("partial review should never pass")
	}
	// Passing verdict with partial, empty, or unknown coverage is refused in Passed() and CheckCoverage().
	for _, badCov := range []Coverage{CoveragePartial, "", Coverage("unknown")} {
		manual := r
		manual.Coverage = badCov
		if manual.Passed(asked) {
			t.Errorf("Passed() should return false for coverage %q", badCov)
		}
		wantProblems(t, manual.CheckCoverage("review.toml", []string{"a.go"}),
			`review.toml: coverage: is "`+string(badCov)+`", so verdict cannot be "pass"`)
	}
}
