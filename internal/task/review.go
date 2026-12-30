package task

import (
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/stanlrt/spindle/internal/tomlread"
)

// Review is the report of the end reviewer.
type Review struct {
	Verdict  Verdict
	Answers  []Answer
	Findings []Finding
	// NotChecked says what the reviewer could not judge. It does not stop a
	// review from passing.
	NotChecked string
	// Coverage records whether the reviewer read the full diff or only part of
	// it. A partial coverage review can never pass.
	Coverage Coverage
	// ReviewedFiles optionally lists the diff files that the reviewer covered.
	// When present on a passing review, CheckCoverage refuses any omitted file.
	ReviewedFiles []string
}

// Coverage reports how much of the diff or shard the reviewer inspected.
type Coverage string

// The coverage values.
const (
	CoverageFull    Coverage = "full"
	CoveragePartial Coverage = "partial"
)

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
	c := &tomlread.File{Name: file}
	if top, ok := c.Open(data); ok {
		if r := readReview(top, asked); len(c.Problems) == 0 {
			return r, nil
		}
	}
	return Review{}, c.Problems
}

func readReview(top tomlread.Table, asked []Question) Review {
	c := top.File
	top.Only([]string{"verdict", "not_checked", "coverage", "reviewed_files", "answers", "findings"})
	r := Review{
		Verdict:    Verdict(top.Text("verdict")),
		NotChecked: top.Text("not_checked"),
		Coverage:   Coverage(top.Text("coverage")),
	}
	if top.Has("reviewed_files") {
		r.ReviewedFiles = top.Texts("reviewed_files")
	}
	for _, e := range top.Entries("answers") {
		e.Only([]string{"question", "answer", "evidence"})
		name := e.Text("question")
		r.Answers = append(r.Answers, Answer{Question: name, Text: textOf(asked, name), Reply: Reply(e.Text("answer")), Evidence: e.Text("evidence")})
	}
	findings := top.Entries("findings")
	for _, e := range findings {
		e.Only([]string{"rule", "place", "reason", "questions"})
		r.Findings = append(r.Findings, Finding{Questions: e.Texts("questions"), Rule: strings.TrimSpace(e.Text("rule")), Place: strings.TrimSpace(e.Line("place")), Reason: e.Text("reason")})
	}
	if c.Mistyped {
		return r
	}
	oneOf(c, "verdict", r.Verdict, Pass, Fail)
	oneOf(c, "coverage", r.Coverage, CoverageFull, CoveragePartial)
	if top.Has("reviewed_files") {
		for _, f := range r.ReviewedFiles {
			if tomlread.Blank(f) {
				c.Refuse("reviewed_files", "contains an empty path", "list each reviewed file path without blanks")
				break
			}
		}
	}
	checkReplies(c, r.Answers, asked)
	checkFindings(c, r.Findings)
	for i, e := range findings {
		if e.Has("questions") {
			checkExplained(c, e.Key("questions"), r.Findings[i].Questions, asked)
		}
	}
	c.Need("not_checked", r.NotChecked, `write what you could not judge, with the reason, or "None"`)
	checkVerdict(c, r, asked)
	return r
}

// checkExplained checks the names of the questions that a finding explains.
func checkExplained(c *tomlread.File, key string, names []string, asked []Question) {
	if len(names) == 0 {
		c.Refuse(key, "is empty", "name the questions that the finding explains, or remove the key")
	}
	for i, name := range names {
		switch {
		case !isAsked(asked, name):
			c.Refuse(key, fmt.Sprintf("%q is no question of this review", name), "copy the name of a question that was asked, or remove it")
		case slices.Contains(names[:i], name):
			c.Refuse(key, fmt.Sprintf("names %q twice", name), "keep one")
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

func checkReplies(c *tomlread.File, answers []Answer, asked []Question) {
	first := map[string]string{}
	for i, a := range answers {
		entry := fmt.Sprintf("answers[%d]", i+1)
		switch other, repeated := first[a.Question]; {
		case tomlread.Blank(a.Question):
			c.Need(entry+".question", a.Question, "copy the name of the question")
		case !isAsked(asked, a.Question):
			c.Refuse(entry+".question", fmt.Sprintf("%q is no question of this review", a.Question), "copy the name of a question that was asked")
		case repeated:
			c.Refuse(entry+".question", fmt.Sprintf("%q is answered in %s already", a.Question, other), "keep one answer")
		default:
			first[a.Question] = entry
		}
		oneOf(c, entry+".answer", a.Reply, Yes, No, Unsure)
		checkSubstance(c, entry+".evidence", a.Evidence, "name the place, test or command that shows it")
	}
	for _, q := range asked {
		if first[q.Name] == "" {
			c.Refuse("answers", fmt.Sprintf("has no entry for the question %q", q.Name), `add an [[answers]] entry with this question, an answer and its evidence; "unsure" is an answer`)
		}
	}
}

// findingID identifies a finding. The case of the rule does not count.
func findingID(rule, place string) [2]string {
	return [2]string{strings.ToLower(strings.TrimSpace(rule)), strings.TrimSpace(place)}
}

func checkFindings(c *tomlread.File, findings []Finding) {
	first := map[[2]string]string{}
	for i, f := range findings {
		entry := fmt.Sprintf("findings[%d]", i+1)
		checkSubstance(c, entry+".rule", f.Rule, "write the rule that is broken")
		checkSubstance(c, entry+".place", f.Place, "write the file and line, or the part that is missing")
		checkSubstance(c, entry+".reason", f.Reason, "say how the place breaks the rule")
		id := findingID(f.Rule, f.Place)
		if other, ok := first[id]; ok && !tomlread.Blank(f.Rule) && !tomlread.Blank(f.Place) {
			c.Refuse(entry, "repeats the rule and the place of "+other, "join the two and their questions, or name each place more exactly, because the builder answers by rule and place")
			continue
		}
		first[id] = entry
	}
}

// checkVerdict refuses a verdict that the rest of the report contradicts.
func checkVerdict(c *tomlread.File, r Review, asked []Question) {
	var failed []Question
	for _, q := range asked {
		if reply := r.Reply(q); reply != "" && !q.passes(reply) {
			failed = append(failed, q)
		}
	}
	switch r.Verdict {
	case Pass:
		if r.Coverage == CoveragePartial {
			c.Refuse("verdict", fmt.Sprintf("is %q, but coverage is %q", Pass, CoveragePartial), `write "fail", or review the entire diff/shard so coverage is "full"`)
		}
		if n := len(r.Findings); n > 0 {
			c.Refuse("verdict", fmt.Sprintf("is %q, but the number of findings is %d", Pass, n), `write "fail", because the builder must answer each finding, or remove what is no finding`)
		}
		for _, q := range failed {
			c.Refuse("verdict", fmt.Sprintf("is %q, but the answer to %q is %q", Pass, q.Name, r.Reply(q)), fmt.Sprintf(`write "fail" and add a finding with questions = [%q] that says what is wrong or not shown`, q.Name))
		}
	case Fail:
		for _, q := range failed {
			if !slices.ContainsFunc(r.Findings, func(f Finding) bool { return slices.Contains(f.Questions, q.Name) }) {
				c.Refuse("findings", fmt.Sprintf("has no entry for the answer %q to %q", r.Reply(q), q.Name), fmt.Sprintf("add %q to the questions of the finding that explains it, or add a [[findings]] entry with questions = [%[1]q]", q.Name))
			}
		}
		if len(r.Findings) == 0 && len(failed) == 0 {
			c.Refuse("verdict", fmt.Sprintf("is %q, but there is no finding", Fail), "add a [[findings]] entry for each thing that the builder must fix or rebut")
		}
	}
}

// CheckCoverage refuses a passing review whose coverage is not "full" or whose
// reviewed_files omits any changed file in expectedFiles.
func (r Review) CheckCoverage(file string, expectedFiles []string) []Problem {
	if r.Verdict != Pass {
		return nil
	}
	c := &tomlread.File{Name: file}
	if r.Coverage != CoverageFull {
		c.Refuse("coverage", fmt.Sprintf("is %q, so verdict cannot be %q", r.Coverage, Pass), `review every file in scope and set coverage = "full"`)
	}
	if len(expectedFiles) > 0 {
		covered := map[string]bool{}
		for _, f := range r.ReviewedFiles {
			if norm := cleanReviewPath(f); norm != "" {
				covered[norm] = true
			}
		}
		var missing []string
		seenExpected := map[string]bool{}
		for _, f := range expectedFiles {
			norm := cleanReviewPath(f)
			if norm == "" || seenExpected[norm] {
				continue
			}
			seenExpected[norm] = true
			if !covered[norm] {
				missing = append(missing, norm)
			}
		}
		if len(missing) > 0 {
			c.Refuse("reviewed_files", fmt.Sprintf("omits %d changed file(s): %s", len(missing), strings.Join(missing, ", ")),
				"review every changed file in the diff/shard and include it in reviewed_files")
		}
	}
	return c.Problems
}

func cleanReviewPath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	norm := path.Clean(strings.ReplaceAll(p, "\\", "/"))
	if norm == "." {
		return ""
	}
	return strings.TrimPrefix(norm, "./")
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
	return r.Verdict == Pass && r.Coverage == CoverageFull && len(r.Findings) == 0 &&
		!slices.ContainsFunc(asked, func(q Question) bool { return !q.passes(r.Reply(q)) })
}

// findingAnswers reads the answers to findings in the report of a builder.
func findingAnswers(top tomlread.Table) []FindingAnswer {
	var out []FindingAnswer
	for _, e := range top.Entries("answers") {
		e.Only([]string{"rule", "place", "answer", "reason"})
		out = append(out, FindingAnswer{Rule: strings.TrimSpace(e.Text("rule")), Place: strings.TrimSpace(e.Line("place")), Resolution: Resolution(e.Text("answer")), Reason: e.Text("reason")})
	}
	return out
}

func checkResolutions(c *tomlread.File, answers []FindingAnswer) {
	for i, a := range answers {
		entry := fmt.Sprintf("answers[%d]", i+1)
		c.Need(entry+".rule", a.Rule, "copy the rule of the finding")
		c.Need(entry+".place", a.Place, "copy the place of the finding")
		oneOf(c, entry+".answer", a.Resolution, Fixed, Rebutted)
		checkSubstance(c, entry+".reason", a.Reason, "say what you changed, or why the finding is wrong")
	}
}

// CheckAnswers refuses a report of a builder that does not answer each finding
// of the last review exactly once. ParseReport has checked the answers
// themselves. file names the report in the problems.
func CheckAnswers(file string, answers []FindingAnswer, findings []Finding) []Problem {
	c := &tomlread.File{Name: file}
	first := map[[2]string]string{}
	for i, a := range answers {
		entry := fmt.Sprintf("answers[%d]", i+1)
		id := findingID(a.Rule, a.Place)
		known := slices.ContainsFunc(findings, func(f Finding) bool { return findingID(f.Rule, f.Place) == id })
		switch other, repeated := first[id]; {
		case !known:
			c.Refuse(entry, fmt.Sprintf("%q at %q is no finding of the last review", a.Rule, a.Place), "copy the rule and the place of a finding, or remove the entry")
		case repeated:
			c.Refuse(entry, "answers the same finding as "+other, "keep one answer")
		default:
			first[id] = entry
		}
	}
	for _, f := range findings {
		if first[findingID(f.Rule, f.Place)] == "" {
			c.Refuse("answers", fmt.Sprintf("has no entry for the finding %q at %q", f.Rule, f.Place), `add an [[answers]] entry with this rule and place, the answer "fixed" or "rebutted", and the reason`)
		}
	}
	return c.Problems
}

// checkSubstance refuses a value that is missing, blank or "None", where nothing is
// no valid content.
func checkSubstance(c *tomlread.File, key, value, fix string) {
	if strings.EqualFold(strings.TrimRight(strings.TrimSpace(value), "."), "none") {
		c.Refuse(key, fmt.Sprintf("is %q, which is not allowed here", value), fix)
		return
	}
	c.Need(key, value, fix)
}

// oneOf refuses a value that is not one of the allowed words.
func oneOf[T ~string](c *tomlread.File, key string, value T, allowed ...T) {
	var words []string
	for _, a := range allowed {
		words = append(words, fmt.Sprintf("%q", string(a)))
	}
	fix := "write one of " + strings.Join(words, ", ")
	switch {
	case tomlread.Blank(string(value)):
		c.Need(key, string(value), fix)
	case !slices.Contains(allowed, value):
		c.Refuse(key, fmt.Sprintf("%q is not a known word", string(value)), fix)
	}
}
