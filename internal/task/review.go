package task

import (
	"fmt"
	"slices"
	"strings"
)

// Review is the report of the end reviewer.
type Review struct {
	Verdict  Verdict
	Answers  []Answer
	Findings []Finding
	// NotChecked says what the reviewer could not judge. It does not stop a
	// review from passing.
	NotChecked string
}

// Verdict is the judgement on the whole change.
type Verdict string

// The verdicts.
const (
	Pass Verdict = "pass"
	Fail Verdict = "fail"
)

// Answer is the answer to the question with the same name.
type Answer struct {
	Question string
	// Text is the text that was asked. It is not in the report: ParseReview
	// takes it from the question.
	Text     string
	Reply    Reply
	Evidence string
}

// Reply is the short form of an answer.
type Reply string

// The replies.
const (
	Yes    Reply = "yes"
	No     Reply = "no"
	Unsure Reply = "unsure"
)

// Finding is one place that breaks a rule. Rule and Place together identify it.
type Finding struct {
	// Questions names the questions whose answers the finding explains, if any.
	Questions []string
	Rule      string
	Place     string
	Reason    string
}

// FindingAnswer is what the builder says about the finding with the same rule
// and place.
type FindingAnswer struct {
	Rule       string
	Place      string
	Resolution Resolution
	Reason     string
}

// Resolution says what the builder did about a finding.
type Resolution string

// The resolutions.
const (
	Fixed    Resolution = "fixed"
	Rebutted Resolution = "rebutted"
)

// ParseReview reads the report of a reviewer who was asked the given
// questions. file names the report in the problems. A refused report comes
// back empty, so that it can never pass.
func ParseReview(file string, data []byte, asked []Question) (Review, []Problem) {
	c := &checker{file: file}
	if top, ok := c.open(data); ok {
		if r := c.review(top, asked); len(c.problems) == 0 {
			return r, nil
		}
	}
	return Review{}, c.problems
}

func (c *checker) review(top table, asked []Question) Review {
	top.only([]string{"verdict", "not_checked", "answers", "findings"})
	r := Review{Verdict: Verdict(top.text("verdict")), NotChecked: top.text("not_checked")}
	for _, e := range top.entries("answers") {
		e.only([]string{"question", "answer", "evidence"})
		name := e.text("question")
		r.Answers = append(r.Answers, Answer{Question: name, Text: textOf(asked, name), Reply: Reply(e.text("answer")), Evidence: e.text("evidence")})
	}
	findings := top.entries("findings")
	for _, e := range findings {
		e.only([]string{"rule", "place", "reason", "questions"})
		r.Findings = append(r.Findings, Finding{Questions: e.texts("questions"), Rule: strings.TrimSpace(e.text("rule")), Place: strings.TrimSpace(e.line("place")), Reason: e.text("reason")})
	}
	if c.mistyped {
		return r
	}
	oneOf(c, "verdict", r.Verdict, Pass, Fail)
	c.answers(r.Answers, asked)
	c.findings(r.Findings)
	for i, e := range findings {
		if e.has("questions") {
			c.explained(e.key("questions"), r.Findings[i].Questions, asked)
		}
	}
	c.need("not_checked", r.NotChecked, `write what you could not judge, with the reason, or "None"`)
	c.verdict(r, asked)
	return r
}

// explained checks the names of the questions that a finding explains.
func (c *checker) explained(key string, names []string, asked []Question) {
	if len(names) == 0 {
		c.refuse(key, "is empty", "name the questions that the finding explains, or remove the key")
	}
	for i, name := range names {
		switch {
		case !isAsked(asked, name):
			c.refuse(key, fmt.Sprintf("%q is no question of this review", name), "copy the name of a question that was asked, or remove it")
		case slices.Contains(names[:i], name):
			c.refuse(key, fmt.Sprintf("names %q twice", name), "keep one")
		}
	}
}

func isAsked(asked []Question, name string) bool {
	return slices.ContainsFunc(asked, func(q Question) bool { return q.Name == name })
}

// textOf is the text of the question with this name, or "" without one.
func textOf(asked []Question, name string) string {
	for _, q := range asked {
		if q.Name == name {
			return q.Text
		}
	}
	return ""
}

func (c *checker) answers(answers []Answer, asked []Question) {
	first := map[string]string{}
	for i, a := range answers {
		entry := fmt.Sprintf("answers[%d]", i+1)
		switch other, repeated := first[a.Question]; {
		case blank(a.Question):
			c.need(entry+".question", a.Question, "copy the name of the question")
		case !isAsked(asked, a.Question):
			c.refuse(entry+".question", fmt.Sprintf("%q is no question of this review", a.Question), "copy the name of a question that was asked")
		case repeated:
			c.refuse(entry+".question", fmt.Sprintf("%q is answered in %s already", a.Question, other), "keep one answer")
		default:
			first[a.Question] = entry
		}
		oneOf(c, entry+".answer", a.Reply, Yes, No, Unsure)
		c.substance(entry+".evidence", a.Evidence, "name the place, test or command that shows it")
	}
	for _, q := range asked {
		if first[q.Name] == "" {
			c.refuse("answers", fmt.Sprintf("has no entry for the question %q", q.Name), `add an [[answers]] entry with this question, an answer and its evidence; "unsure" is an answer`)
		}
	}
}

// findingID identifies a finding. The case of the rule does not count.
func findingID(rule, place string) [2]string {
	return [2]string{strings.ToLower(strings.TrimSpace(rule)), strings.TrimSpace(place)}
}

func (c *checker) findings(findings []Finding) {
	first := map[[2]string]string{}
	for i, f := range findings {
		entry := fmt.Sprintf("findings[%d]", i+1)
		c.substance(entry+".rule", f.Rule, "write the rule that is broken")
		c.substance(entry+".place", f.Place, "write the file and line, or the part that is missing")
		c.substance(entry+".reason", f.Reason, "say how the place breaks the rule")
		id := findingID(f.Rule, f.Place)
		if other, ok := first[id]; ok && !blank(f.Rule) && !blank(f.Place) {
			c.refuse(entry, "repeats the rule and the place of "+other, "join the two and their questions, or name each place more exactly, because the builder answers by rule and place")
			continue
		}
		first[id] = entry
	}
}

// verdict refuses a verdict that the rest of the report contradicts.
func (c *checker) verdict(r Review, asked []Question) {
	var failed []Question
	for _, q := range asked {
		if reply := r.Reply(q); reply != "" && !q.passes(reply) {
			failed = append(failed, q)
		}
	}
	switch r.Verdict {
	case Pass:
		if n := len(r.Findings); n > 0 {
			c.refuse("verdict", fmt.Sprintf("is %q, but the number of findings is %d", Pass, n), `write "fail", because the builder must answer each finding, or remove what is no finding`)
		}
		for _, q := range failed {
			c.refuse("verdict", fmt.Sprintf("is %q, but the answer to %q is %q", Pass, q.Name, r.Reply(q)), fmt.Sprintf(`write "fail" and add a finding with questions = [%q] that says what is wrong or not shown`, q.Name))
		}
	case Fail:
		for _, q := range failed {
			if !slices.ContainsFunc(r.Findings, func(f Finding) bool { return slices.Contains(f.Questions, q.Name) }) {
				c.refuse("findings", fmt.Sprintf("has no entry for the answer %q to %q", r.Reply(q), q.Name), fmt.Sprintf("add %q to the questions of the finding that explains it, or add a [[findings]] entry with questions = [%[1]q]", q.Name))
			}
		}
		if len(r.Findings) == 0 && len(failed) == 0 {
			c.refuse("verdict", fmt.Sprintf("is %q, but there is no finding", Fail), "add a [[findings]] entry for each thing that the builder must fix or rebut")
		}
	}
}

// Reply is the reply to this question, or "" without one. A reply to another
// text under the same name does not count.
func (r Review) Reply(q Question) Reply {
	for _, a := range r.Answers {
		if a.Question == q.Name && a.Text == q.Text {
			return a.Reply
		}
	}
	return ""
}

// Passed tells whether the review lets the change go on. asked holds the
// questions that match the change now, so one that is newer than the review,
// or worded differently, fails it. Such a type does not: the merge policy adds
// each type whose reply is not "no".
func (r Review) Passed(asked []Question) bool {
	return r.Verdict == Pass && len(r.Findings) == 0 &&
		!slices.ContainsFunc(asked, func(q Question) bool { return !q.passes(r.Reply(q)) })
}

// findingAnswers reads the answers to findings in the report of a builder.
func (t table) findingAnswers() []FindingAnswer {
	var out []FindingAnswer
	for _, e := range t.entries("answers") {
		e.only([]string{"rule", "place", "answer", "reason"})
		out = append(out, FindingAnswer{Rule: strings.TrimSpace(e.text("rule")), Place: strings.TrimSpace(e.line("place")), Resolution: Resolution(e.text("answer")), Reason: e.text("reason")})
	}
	return out
}

func (c *checker) resolutions(answers []FindingAnswer) {
	for i, a := range answers {
		entry := fmt.Sprintf("answers[%d]", i+1)
		c.need(entry+".rule", a.Rule, "copy the rule of the finding")
		c.need(entry+".place", a.Place, "copy the place of the finding")
		oneOf(c, entry+".answer", a.Resolution, Fixed, Rebutted)
		c.substance(entry+".reason", a.Reason, "say what you changed, or why the finding is wrong")
	}
}

// CheckAnswers refuses a report of a builder that does not answer each finding
// of the last review exactly once. ParseReport has checked the answers
// themselves. file names the report in the problems.
func CheckAnswers(file string, answers []FindingAnswer, findings []Finding) []Problem {
	c := &checker{file: file}
	first := map[[2]string]string{}
	for i, a := range answers {
		entry := fmt.Sprintf("answers[%d]", i+1)
		id := findingID(a.Rule, a.Place)
		known := slices.ContainsFunc(findings, func(f Finding) bool { return findingID(f.Rule, f.Place) == id })
		switch other, repeated := first[id]; {
		case !known:
			c.refuse(entry, fmt.Sprintf("%q at %q is no finding of the last review", a.Rule, a.Place), "copy the rule and the place of a finding, or remove the entry")
		case repeated:
			c.refuse(entry, "answers the same finding as "+other, "keep one answer")
		default:
			first[id] = entry
		}
	}
	for _, f := range findings {
		if first[findingID(f.Rule, f.Place)] == "" {
			c.refuse("answers", fmt.Sprintf("has no entry for the finding %q at %q", f.Rule, f.Place), `add an [[answers]] entry with this rule and place, the answer "fixed" or "rebutted", and the reason`)
		}
	}
	return c.problems
}

// substance refuses a value that is missing, blank or "None", where nothing is
// no valid content.
func (c *checker) substance(key, value, fix string) {
	if strings.EqualFold(strings.TrimRight(strings.TrimSpace(value), "."), "none") {
		c.refuse(key, fmt.Sprintf("is %q, which is not allowed here", value), fix)
		return
	}
	c.need(key, value, fix)
}

// oneOf refuses a value that is not one of the allowed words.
func oneOf[T ~string](c *checker, key string, value T, allowed ...T) {
	var words []string
	for _, a := range allowed {
		words = append(words, fmt.Sprintf("%q", string(a)))
	}
	fix := "write one of " + strings.Join(words, ", ")
	switch {
	case blank(string(value)):
		c.need(key, string(value), fix)
	case !slices.Contains(allowed, value):
		c.refuse(key, fmt.Sprintf("%q is not a known word", string(value)), fix)
	}
}
