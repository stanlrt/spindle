// Package tomlread reads the TOML files that people and agents write for
// spindle. It refuses what it does not know, names every problem of a file at
// once, and gives the same result for the same bytes.
package tomlread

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

func (p Problem) Error() string { return p.What() + "; " + p.Fix }

// What is the text without the way out.
func (p Problem) What() string {
	at := p.File
	if p.Line > 0 {
		at = fmt.Sprintf("%s:%d", at, p.Line)
	}
	return fmt.Sprintf("%s: %s: %s", at, p.Key, p.Rule)
}

// File collects the problems of one file.
type File struct {
	Name     string
	Problems []Problem
	// Mistyped is set when a value has the wrong type. The rules about the
	// values then say nothing of use.
	Mistyped bool
}

// Refuse adds a problem.
func (f *File) Refuse(key, rule, fix string) { f.RefuseAt(0, key, rule, fix) }

// RefuseAt adds a problem with its line.
func (f *File) RefuseAt(line int, key, rule, fix string) {
	f.Problems = append(f.Problems, Problem{File: f.Name, Line: line, Key: key, Rule: rule, Fix: fix})
}

// Need refuses a missing or blank value.
func (f *File) Need(key, value, fix string) {
	if Blank(value) {
		f.Refuse(key, "is missing or empty", fix)
	}
}

// Blank reports whether s holds no visible text.
func Blank(s string) bool { return strings.TrimSpace(s) == "" }
