package plan

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

const specPrefix = "**Spec:**"

// specPathPattern matches the rest of a **Spec:** line that opens with a
// backticked path.
var specPathPattern = regexp.MustCompile("^\\s*`([^`]+)`")

// listItemPattern matches a Markdown list item at line start.
var listItemPattern = regexp.MustCompile(`^(?:[-*] |\d+\. )`)

// specPointer finds the first preamble line, outside fenced blocks, that
// starts with **Spec:**. It returns the backticked path that follows the
// prefix, or "" when the line has none, and the line's 1-based number.
func specPointer(preamble []string, fences []fence) (string, int) {
	for i, raw := range preamble {
		if inFence(i, fences) {
			continue
		}
		line := strings.TrimSuffix(raw, "\r")
		rest, ok := strings.CutPrefix(line, specPrefix)
		if !ok {
			continue
		}
		if m := specPathPattern.FindStringSubmatch(rest); m != nil {
			return strings.TrimSpace(m[1]), i + 1
		}
		return "", i + 1
	}
	return "", 0
}

func inFence(i int, fences []fence) bool {
	for _, f := range fences {
		if i >= f.start && i <= f.contentEnd {
			return true
		}
	}
	return false
}

// CheckSpec refuses a plan whose spec is not settled: the plan's **Spec:**
// file does not exist, or it has an ## Open questions section that still
// holds a list item. A plan with no spec path passes only when quick is true.
// repoRoot resolves the spec's repo-relative path.
func CheckSpec(repoRoot string, p *Plan, quick bool) []error {
	if p.SpecPath == "" {
		switch {
		case quick:
			return nil
		case p.SpecLine > 0:
			return []error{&Problem{Msg: fmt.Sprintf(
				"%s:%d: the **Spec:** line has no backticked path right after **Spec:**; write it as **Spec:** `docs/spindle/<change>/spec.md`",
				p.Path, p.SpecLine)}}
		default:
			return []error{&Problem{Msg: fmt.Sprintf(
				"%s: the plan has no **Spec:** line; write a spec with the brainstorming skill, then point to it with **Spec:** `<path>` in the plan preamble",
				p.Path)}}
		}
	}
	path := p.SpecPath
	if !filepath.IsAbs(path) {
		path = filepath.Join(repoRoot, path)
	}
	src, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return []error{&Problem{Msg: fmt.Sprintf(
			"spec %s does not exist (plan %s:%d); write the spec there with the brainstorming skill, or fix the **Spec:** path",
			p.SpecPath, p.Path, p.SpecLine)}}
	}
	if err != nil {
		return []error{&Problem{Msg: fmt.Sprintf("spec %s: %v", p.SpecPath, err)}}
	}
	if line := openQuestion(string(src)); line > 0 {
		return []error{&Problem{Msg: fmt.Sprintf(
			"%s:%d: open question in ## Open questions; the spec is not settled. Answer the questions and move them to ## Decisions, or remove the section",
			p.SpecPath, line)}}
	}
	return nil
}

// openQuestion returns the 1-based line of the first list item inside an
// ## Open questions section, or 0 when there is none. A section ends at the
// next level-one or level-two heading. Lines inside fenced blocks are skipped.
func openQuestion(src string) int {
	var marker string
	fenced, open := false, false
	for i, raw := range strings.Split(src, "\n") {
		line := strings.TrimSuffix(raw, "\r")
		trimmed := strings.TrimLeft(line, " ")
		indent := len(line) - len(trimmed)
		if fenced {
			if indent <= 3 && isClosing(trimmed, marker) {
				fenced = false
			}
			continue
		}
		if indent <= 3 {
			if m, _ := fenceOpen(trimmed); m != "" {
				fenced, marker = true, m
				continue
			}
		}
		if strings.HasPrefix(line, "# ") || strings.HasPrefix(line, "## ") {
			open = openQuestionsHeading(line)
			continue
		}
		if open && listItemPattern.MatchString(line) {
			return i + 1
		}
	}
	return 0
}

// openQuestionsHeading reports whether a level-two heading opens the Open
// questions section. The heading text is "Open questions", which may carry a
// count or a colon after it, as in "## Open questions (2)" or "## Open
// questions:". A level-one heading never opens it.
func openQuestionsHeading(line string) bool {
	t := strings.TrimSpace(line)
	if !strings.HasPrefix(t, "## ") {
		return false
	}
	text := strings.TrimSpace(t[len("## "):])
	const name = "open questions"
	if len(text) < len(name) || !strings.EqualFold(text[:len(name)], name) {
		return false
	}
	rest := text[len(name):]
	return rest == "" || strings.ContainsAny(rest[:1], " (:")
}
