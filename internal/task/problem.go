// Package task reads the files of tasks, places the open tasks in a graph and
// checks the reports of builders and reviewers. It is pure: it gets bytes and
// lists of paths, and never reads a repository or a clock.
package task

import (
	"fmt"
	"strings"
)

// Problem is one broken rule and the way out of it.
type Problem struct {
	File string
	Line int // 0 when not known
	Key  string
	Rule string // what is wrong
	Fix  string // what to do about it
}

func (p Problem) Error() string { return p.what() + "; " + p.Fix }

// what is the text without the way out.
func (p Problem) what() string {
	at := p.File
	if p.Line > 0 {
		at = fmt.Sprintf("%s:%d", at, p.Line)
	}
	return fmt.Sprintf("%s: %s: %s", at, p.Key, p.Rule)
}

// checker collects the problems of one file.
type checker struct {
	file     string
	problems []Problem
	// mistyped is set when a value has the wrong type. The rules about the
	// values then say nothing of use.
	mistyped bool
}

func (c *checker) refuse(key, rule, fix string) { c.refuseAt(0, key, rule, fix) }

func (c *checker) refuseAt(line int, key, rule, fix string) {
	c.problems = append(c.problems, Problem{File: c.file, Line: line, Key: key, Rule: rule, Fix: fix})
}

// need refuses a missing or blank value.
func (c *checker) need(key, value, fix string) {
	if blank(value) {
		c.refuse(key, "is missing or empty", fix)
	}
}

func blank(s string) bool { return strings.TrimSpace(s) == "" }
