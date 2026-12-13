package plan

import (
	"errors"
	"fmt"
	"os"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/BurntSushi/toml"
	"github.com/stanlrt/spindle/internal/model"
)

const (
	runInfo  = "spindle-run"
	taskInfo = "spindle-task"
	maxDepth = 3
)

// typeErrPattern matches a decoder type error: "toml: line N (last key \"k\"): msg".
var typeErrPattern = regexp.MustCompile(`^toml: line (\d+) \(last key "([^"]+)"\): (.*)$`)

// lastKeyPattern finds the key of a decoder error that carries no line.
var lastKeyPattern = regexp.MustCompile(`last key "([^"]+)"`)

// headingPattern accepts any dotted number so that a too-deep task heading is
// reported as an error instead of being read as prose.
var headingPattern = regexp.MustCompile(`^(#{2,5}) Task (\d+(?:\.\d+)*): (.+)$`)

type heading struct {
	idx    int // 0-based line index
	number string
	title  string
}

// fence is one fenced block. Line indexes are 0-based; the content is
// lines[contentStart:contentEnd].
type fence struct {
	start        int
	info         string
	contentStart int
	contentEnd   int
}

type rawRun struct {
	Type string `toml:"type"`
	Slug string `toml:"slug"`
}

type rawTask struct {
	ID              string    `toml:"id"`
	Files           []string  `toml:"files"`
	Produces        []string  `toml:"produces"`
	Consumes        []string  `toml:"consumes"`
	Test            string    `toml:"test"`
	IntegrationTest string    `toml:"integration_test"`
	OpenQuestions   []string  `toml:"open_questions"`
	Risk            *[]string `toml:"risk"`
}

// Parse parses a plan. name is used in error messages as name:line.
func Parse(name string, src []byte) (*Plan, error) {
	lines := strings.Split(string(src), "\n")
	if n := len(lines); n > 0 && lines[n-1] == "" {
		lines = lines[:n-1] // the final newline ends the last line; it is not an empty line
	}
	headings, fences, err := scan(name, lines)
	if err != nil {
		return nil, err
	}

	firstHead := len(lines)
	if len(headings) > 0 {
		firstHead = headings[0].idx
	}
	p := &Plan{
		Path:     name,
		Preamble: strings.Join(lines[:firstHead], "\n"),
		Tasks:    map[model.TaskID]*Task{},
	}

	var runs []fence
	for _, f := range fences {
		switch {
		case f.info == runInfo && f.start < firstHead:
			runs = append(runs, f)
		case f.info == runInfo:
			return nil, errAt(name, f.start+1, "spindle-run block after the first task heading")
		case f.info == taskInfo && f.start < firstHead:
			return nil, errAt(name, f.start+1, "spindle-task block outside any task section")
		}
	}
	switch {
	case len(runs) == 0:
		return nil, errAt(name, 1, "no spindle-run block in preamble")
	case len(runs) > 1:
		return nil, errAt(name, runs[1].start+1, "more than one spindle-run block in preamble")
	}
	var run rawRun
	if err := decodeBlock(name, lines, runs[0], &run); err != nil {
		return nil, err
	}
	at := runs[0].start + 1
	switch {
	case run.Type == "":
		return nil, errAt(name, at, "spindle-run: missing type")
	case !model.ChangeType(run.Type).Valid():
		// The allowed list mirrors the ChangeType constants in internal/model/model.go.
		return nil, errAt(name, at, fmt.Sprintf(
			"spindle-run: type %q is not a Conventional Commits type (allowed: feat, fix, refactor, perf, docs, test, chore)", run.Type))
	case run.Slug == "":
		return nil, errAt(name, at, "spindle-run: missing slug")
	case !model.ValidSlug(run.Slug):
		return nil, errAt(name, at, fmt.Sprintf(
			"spindle-run: slug %q is not kebab-case with at most five words", run.Slug))
	}
	p.Type = model.ChangeType(run.Type)
	p.Slug = run.Slug

	if len(headings) == 0 {
		return nil, errAt(name, 1, "no task headings")
	}
	for hi, h := range headings {
		if err := addTask(p, name, lines, h, headingEnd(headings, hi, len(lines)), fences); err != nil {
			return nil, err
		}
	}
	return p, nil
}

// ParseFile reads and parses the plan at path.
func ParseFile(path string) (*Plan, error) {
	src, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read plan: %w", err)
	}
	return Parse(path, src)
}

func headingEnd(headings []heading, hi, n int) int {
	if hi+1 < len(headings) {
		return headings[hi+1].idx
	}
	return n
}

func addTask(p *Plan, name string, lines []string, h heading, end int, fences []fence) error {
	line := h.idx + 1
	parts := strings.Split(h.number, ".")
	depth := len(parts)
	id := model.TaskID(h.number)

	if depth > maxDepth {
		return errAt(name, line, fmt.Sprintf("task %s: depth %d exceeds %d", id, depth, maxDepth))
	}
	if _, dup := p.Tasks[id]; dup {
		return errAt(name, line, fmt.Sprintf("duplicate task id %s", id))
	}
	var parent model.TaskID
	if depth > 1 {
		parent = model.TaskID(strings.Join(parts[:depth-1], "."))
		if _, ok := p.Tasks[parent]; !ok {
			return errAt(name, line, fmt.Sprintf("task %s: parent %s is not declared above", id, parent))
		}
	}

	var blocks []fence
	for _, f := range fences {
		if f.start >= h.idx && f.start < end && f.info == taskInfo {
			blocks = append(blocks, f)
		}
	}
	switch {
	case len(blocks) == 0:
		return errAt(name, line, fmt.Sprintf("task %s: no spindle-task block", id))
	case len(blocks) > 1:
		return errAt(name, blocks[1].start+1, fmt.Sprintf("task %s: more than one spindle-task block", id))
	}

	var raw rawTask
	if err := decodeBlock(name, lines, blocks[0], &raw); err != nil {
		return err
	}
	bl := blocks[0].start + 1
	switch {
	case raw.ID == "":
		return errAt(name, bl, fmt.Sprintf("task %s: missing id", id))
	case raw.ID != h.number:
		return errAt(name, bl, fmt.Sprintf("task %s: block id %q differs from heading number", id, raw.ID))
	}
	fields := []struct {
		name string
		list []string
	}{{"files", raw.Files}, {"produces", raw.Produces}, {"consumes", raw.Consumes}}
	for _, f := range fields {
		for _, v := range f.list {
			if strings.TrimSpace(v) == "" {
				return errAt(name, bl, fmt.Sprintf("task %s: empty string in %s", id, f.name))
			}
		}
	}

	var rawRisk []string
	if raw.Risk != nil {
		rawRisk = *raw.Risk
	}
	risk, err := parseRisk(name, lines, blocks[0], rawRisk)
	if err != nil {
		return err
	}

	var files []string
	for _, f := range raw.Files {
		c, bad := cleanFile(f)
		if bad != "" {
			return errAt(name, bl, fmt.Sprintf("task %s: %s", id, bad))
		}
		if !slices.Contains(files, c) { // "a.go" and "./a.go" are one file
			files = append(files, c)
		}
	}

	t := &Task{
		ID:              id,
		Title:           h.title,
		Depth:           depth,
		Parent:          parent,
		Files:           files,
		Produces:        raw.Produces,
		Consumes:        raw.Consumes,
		Test:            raw.Test,
		IntegrationTest: raw.IntegrationTest,
		OpenQuestions:   raw.OpenQuestions,
		Risk:            risk,
		RiskDeclared:    raw.Risk != nil,
		Section:         strings.Join(lines[h.idx:end], "\n"),
		SectionLines:    end - h.idx,
		HeadingLine:     line,
		BlockLine:       bl,
	}
	p.Tasks[id] = t
	p.Order = append(p.Order, id)
	if depth > 1 {
		pt := p.Tasks[parent]
		pt.Children = append(pt.Children, id)
	}
	return nil
}

// parseRisk checks the risk tags of one spindle-task block against the fixed
// vocabulary and rejects repeats. Errors point at the risk key's line.
func parseRisk(name string, lines []string, f fence, tags []string) ([]model.RiskTag, error) {
	var out []model.RiskTag
	seen := map[model.RiskTag]bool{}
	at := keyLine(lines, f, "risk")
	for _, s := range tags {
		t := model.RiskTag(s)
		switch {
		case !t.Valid():
			return nil, errAt(name, at, fmt.Sprintf("risk: unknown tag %q (allowed: %s)", s, joinRiskTags(model.RiskTags())))
		case seen[t]:
			return nil, errAt(name, at, fmt.Sprintf("risk: duplicate tag %q", s))
		}
		seen[t] = true
		out = append(out, t)
	}
	return out, nil
}

func joinRiskTags(tags []model.RiskTag) string {
	parts := make([]string, len(tags))
	for i, t := range tags {
		parts[i] = string(t)
	}
	return strings.Join(parts, ", ")
}

// cleanFile normalizes one files entry to a slash-separated path relative to
// the repo root. It returns a non-empty reason when the entry cannot name a
// file inside the repo.
func cleanFile(f string) (string, string) {
	switch {
	case strings.Contains(f, `\`):
		return "", fmt.Sprintf("file %q uses a backslash; use forward slashes", f)
	case path.IsAbs(f):
		return "", fmt.Sprintf("file %q is absolute; use a path relative to the repo root", f)
	}
	c := path.Clean(f)
	switch {
	case c == ".":
		return "", fmt.Sprintf("file %q names the repo root, not a file", f)
	case c == ".." || strings.HasPrefix(c, "../"):
		return "", fmt.Sprintf("file %q escapes the repo root", f)
	}
	return c, ""
}

// scan finds task headings and fenced blocks outside other fences.
func scan(name string, lines []string) ([]heading, []fence, error) {
	var headings []heading
	var fences []fence
	var open fence
	var marker string
	inFence := false
	for i, raw := range lines {
		line := strings.TrimSuffix(raw, "\r")
		trimmed := strings.TrimLeft(line, " ")
		if inFence {
			if len(line)-len(trimmed) <= 3 && isClosing(trimmed, marker) {
				open.contentEnd = i
				fences = append(fences, open)
				inFence = false
			}
			continue
		}
		if len(line)-len(trimmed) <= 3 {
			if m, info := fenceOpen(trimmed); m != "" {
				inFence = true
				marker = m
				open = fence{start: i, info: info, contentStart: i + 1}
				continue
			}
		}
		if m := headingPattern.FindStringSubmatch(line); m != nil {
			headings = append(headings, heading{idx: i, number: m[2], title: m[3]})
		}
	}
	if inFence {
		return nil, nil, errAt(name, open.start+1, "unclosed fenced block")
	}
	return headings, fences, nil
}

// fenceOpen reports the fence marker and info string when trimmed opens a
// fence (``` or ~~~, three or more characters).
func fenceOpen(trimmed string) (string, string) {
	if !strings.HasPrefix(trimmed, "```") && !strings.HasPrefix(trimmed, "~~~") {
		return "", ""
	}
	c := trimmed[0]
	n := 0
	for n < len(trimmed) && trimmed[n] == c {
		n++
	}
	info := strings.TrimSpace(trimmed[n:])
	if c == '`' && strings.Contains(info, "`") {
		return "", "" // CommonMark: a backtick fence's info string has no backticks
	}
	return strings.Repeat(string(c), n), info
}

// isClosing reports whether trimmed closes a fence opened with marker: the
// same character, at least as many of them, and nothing else.
func isClosing(trimmed, marker string) bool {
	t := strings.TrimRight(trimmed, " \t")
	return len(t) >= len(marker) && strings.Trim(t, marker[:1]) == ""
}

// decodeBlock decodes a fenced TOML block into v. Syntax errors point at the
// decoder's line; type errors at the offending key; unknown keys at the key.
func decodeBlock(name string, lines []string, f fence, v any) error {
	content := strings.Join(lines[f.contentStart:f.contentEnd], "\n")
	md, err := toml.Decode(content, v)
	if err != nil {
		var pe toml.ParseError
		if errors.As(err, &pe) && pe.Position.Line > 0 {
			return errAt(name, f.contentStart+pe.Position.Line, pe.Message)
		}
		// Type errors: the decoder text is "toml: line N (last key \"k\"): msg".
		// N is the block-relative content line, so report contentStart+N and
		// drop the relative number and the toml prefix from the message.
		if m := typeErrPattern.FindStringSubmatch(err.Error()); m != nil {
			n, _ := strconv.Atoi(m[1])
			return errAt(name, f.contentStart+n, fmt.Sprintf("key %q: %s", m[2], m[3]))
		}
		if m := lastKeyPattern.FindStringSubmatch(err.Error()); m != nil {
			return errAt(name, keyLine(lines, f, m[1]), err.Error())
		}
		return errAt(name, f.start+1, err.Error())
	}
	if undecoded := md.Undecoded(); len(undecoded) > 0 {
		key := undecoded[0].String()
		return errAt(name, keyLine(lines, f, key), fmt.Sprintf("unknown key %q", key))
	}
	return nil
}

// keyLine returns the 1-based line of the assignment to key inside the block,
// or the opening fence line when no assignment matches.
func keyLine(lines []string, f fence, key string) int {
	for i := f.contentStart; i < f.contentEnd; i++ {
		t := strings.TrimLeft(lines[i], " \t")
		if strings.HasPrefix(t, key) {
			rest := t[len(key):]
			if rest != "" && (rest[0] == ' ' || rest[0] == '\t' || rest[0] == '=') {
				return i + 1
			}
		}
	}
	return f.start + 1
}

func errAt(name string, line int, msg string) error {
	return fmt.Errorf("%s:%d: %s", name, line, msg)
}
