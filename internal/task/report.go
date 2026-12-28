package task

import (
	"fmt"
	"slices"
)

// Report is what a builder hands over with its claim to be finished.
type Report struct {
	Summary string
	// Evidence holds the proof for each accept rule of the task.
	Evidence []Evidence
	// Interface holds the exact names, signatures or formats that other work
	// can use. It is passed to every task that needs this one.
	Interface string
	// NotDone says what was asked for and is missing, with the reason.
	NotDone string
	// Answers holds what the builder says about each finding of the last review.
	// CheckAnswers compares them with the findings.
	Answers []FindingAnswer
}

// Evidence is the proof for the accept rule with the same text.
type Evidence struct {
	Rule  string
	Proof string
}

// ParseReport reads a builder's report on a task with the given accept rules.
// file names the report in the problems.
func ParseReport(file string, data []byte, rules []string) (Report, []Problem) {
	var r Report
	c := &checker{file: file}
	top, ok := c.open(data)
	if !ok {
		return r, c.problems
	}
	top.only([]string{"summary", "interface", "not_done", "evidence", "answers"})
	r.Summary, r.Interface, r.NotDone = top.text("summary"), top.text("interface"), top.text("not_done")
	for _, e := range top.entries("evidence") {
		e.only([]string{"rule", "proof"})
		r.Evidence = append(r.Evidence, Evidence{Rule: e.text("rule"), Proof: e.text("proof")})
	}
	r.Answers = top.findingAnswers()
	if c.mistyped {
		return r, c.problems
	}
	c.need("summary", r.Summary, "say what the change does")
	c.need("interface", r.Interface, `write the exact names, signatures or formats that other work can use, or "None"`)
	c.need("not_done", r.NotDone, `write what was asked for and is missing, with the reason, or "None"`)
	c.evidence(r.Evidence, rules)
	c.resolutions(r.Answers)
	return r, c.problems
}

func (c *checker) evidence(entries []Evidence, rules []string) {
	proven := map[string]bool{}
	for i, e := range entries {
		key := fmt.Sprintf("evidence[%d]", i+1)
		if !slices.Contains(rules, e.Rule) {
			c.refuse(key+".rule", fmt.Sprintf("%q is no accept rule of this task", e.Rule), "copy the text of a rule from task.toml")
		}
		c.need(key+".proof", e.Proof, "name the test, command or place that proves the rule")
		proven[e.Rule] = true
	}
	for _, rule := range rules {
		if !proven[rule] {
			c.refuse("evidence", fmt.Sprintf("has no entry for the rule %q", rule), "add an [[evidence]] entry with this rule and its proof")
		}
	}
}
