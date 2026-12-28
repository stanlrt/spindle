package task

import (
	"fmt"
	"path"
	"regexp"
	"strings"
	"time"

	"github.com/stanlrt/spindle/internal/glob"
	"github.com/stanlrt/spindle/internal/markdown"
)

// Folder is the folder of one open task.
type Folder struct {
	// Dir is its slash-separated path. The last element is the task id.
	Dir string
	// TOML is the content of task.toml.
	TOML []byte
	// HasSpec tells an empty spec.md from a missing one. Without a spec the
	// task is a stub.
	HasSpec bool
	Spec    []byte
}

// ID is the task id, which is the name of the folder.
func (f Folder) ID() string { return path.Base(f.Dir) }

// Task is a parsed task.toml.
type Task struct {
	ID      string
	Stub    bool
	Title   string
	Needs   []string
	Touches []string
	Profile string
	Accept  []Accept
}

// Accept is one condition of a task. Exactly one of Check, Gate and Question
// is set: its judge.
type Accept struct {
	Rule     string
	Check    string
	Gate     string
	Question string
	// Budget is the expected time of Check, such as "60s".
	Budget string
	// Deliverable marks the entry that uses the result the way its user would.
	Deliverable bool
}

// reservedID would clash with commands that take gate/<name>.
const reservedID = "gate"

// maxIDLength keeps the file and the branches that are named after a task far
// below the limit of 255 bytes that file systems have.
const maxIDLength = 60

var idPattern = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+){0,4}$`)

// Parse reads the files of one task and checks every rule that needs no other
// task. NewGraph checks the rest. A key that is refused for its name or type
// is empty in the task, and every other key keeps its value.
func Parse(f Folder) (Task, []Problem) {
	t := Task{ID: f.ID(), Stub: !f.HasSpec}
	c := &checker{file: f.Dir + "/task.toml"}
	if top, ok := c.open(f.TOML); ok {
		c.task(&t, top)
	}
	problems := append(checkID(f), c.problems...)
	if f.HasSpec {
		problems = append(problems, checkSpec(f)...)
	}
	return t, problems
}

func checkID(f Folder) []Problem {
	c := &checker{file: f.Dir}
	switch id := f.ID(); {
	case id == reservedID:
		c.refuse("id", fmt.Sprintf("%q is reserved", id), "rename the folder")
	case !idPattern.MatchString(id):
		c.refuse("id", fmt.Sprintf("%q is not kebab-case with at most five words", id), `rename the folder, for example "export-csv"`)
	case len(id) > maxIDLength:
		c.refuse("id", fmt.Sprintf("has %d characters, but at most %d are allowed", len(id), maxIDLength), "rename the folder")
	}
	return c.problems
}

func checkSpec(f Folder) []Problem {
	c := &checker{file: f.Dir + "/spec.md"}
	if blank(string(f.Spec)) {
		c.refuse("content", "is empty", "write the spec, or delete the file to keep the task a stub")
	}
	if line := markdown.OpenQuestion(string(f.Spec)); line > 0 {
		c.refuseAt(line, "## Open questions", "holds an open question", "answer it and move it to ## Decisions, or remove the section")
	}
	return c.problems
}

// task reads task.toml into t and checks its content.
func (c *checker) task(t *Task, top table) {
	top.only([]string{"title", "needs", "touches", "profile", "accept"})
	t.Title, t.Profile = top.line("title"), top.text("profile")
	t.Needs, t.Touches = top.texts("needs"), top.texts("touches")
	// Checked even beside a wrong type, because the footprint of a running task
	// depends on whether its touches can be trusted.
	for _, g := range t.Touches {
		c.glob("touches", g)
	}
	entries := top.entries("accept")
	for _, e := range entries {
		t.Accept = append(t.Accept, readAccept(e))
	}
	if c.mistyped {
		return
	}

	c.need("title", t.Title, "write one line that names the result")
	for _, need := range t.Needs {
		if id, _, ok := strings.Cut(need, "/"); ok {
			c.refuse("needs", fmt.Sprintf("%q names a condition of a task, which this version cannot wait for", need), fmt.Sprintf("write %q to wait for the whole task", id))
		}
	}
	first := map[string]string{}
	for i, a := range t.Accept {
		entries[i].accept(a)
		rule := strings.TrimSpace(a.Rule)
		if other, ok := first[rule]; ok && rule != "" {
			c.refuse(entries[i].key("rule"), "repeats the rule of "+other, "say in each one what only its judge decides, because evidence is matched by the text of the rule")
			continue
		}
		first[rule] = entries[i].entry
	}
	if !t.Stub {
		c.complete(*t)
	}
}

// complete checks what a task needs before it can start.
func (c *checker) complete(t Task) {
	if len(t.Touches) == 0 {
		c.refuse("touches", "is missing, but the task has a spec", `list the globs of the files it will change, or "**" for all`)
	}
	if len(t.Accept) == 0 {
		c.refuse("accept", "is missing, but the task has a spec", "add an [[accept]] entry for each rule that must hold")
		return
	}
	n := 0
	for _, a := range t.Accept {
		if a.Deliverable {
			n++
		}
	}
	const fix = "set deliverable = true on the one entry that uses the result the way its user would"
	switch {
	case n == 0:
		c.refuse("accept", "marks no entry as deliverable", fix)
	case n > 1:
		c.refuse("accept", fmt.Sprintf("marks %d entries as deliverable", n), fix)
	}
}

func readAccept(e table) Accept {
	e.only([]string{"rule", "check", "gate", "question", "budget", "deliverable"}, "human", "files")
	return Accept{
		Rule: e.text("rule"), Check: e.text("check"), Gate: e.text("gate"), Question: e.text("question"),
		Budget: e.text("budget"), Deliverable: e.flag("deliverable"),
	}
}

// accept checks one [[accept]] entry. A key counts when it is there, also
// with an empty value.
func (t table) accept(a Accept) {
	t.need(t.key("rule"), a.Rule, "write the sentence that must hold")
	if t.has("human") {
		t.refuse(t.key("human"), "a condition that a person approves is not supported by this version", "use a question, which the reviewer answers with evidence")
		return
	}
	if t.has("files") {
		t.refuse(t.key("files"), "belongs to a human entry", "remove it")
	}
	t.judge(a)
	if t.has("budget") {
		t.budget(a.Budget)
	}
}

// judge refuses an entry without exactly one judge.
func (t table) judge(a Accept) {
	var named []string
	empty := false
	for _, j := range []struct{ name, value string }{{"check", a.Check}, {"gate", a.Gate}, {"question", a.Question}} {
		switch {
		case !t.has(j.name):
		case blank(j.value):
			empty = true
			t.refuse(t.key(j.name), "is empty", "fill it in, or remove it if another key names the judge")
		default:
			named = append(named, j.name)
		}
	}
	switch {
	case len(named) > 1:
		t.refuse(t.entry, fmt.Sprintf("names %d judges (%s)", len(named), strings.Join(named, ", ")), "keep one, and add an entry for each other one")
	case len(named) == 0 && !empty:
		t.refuse(t.entry, "names no judge", "give it exactly one of check, gate and question")
	}
}

func (t table) budget(value string) {
	if !t.has("check") {
		t.refuse(t.key("budget"), "belongs to a check entry", "remove it")
	}
	if d, err := time.ParseDuration(value); err != nil || d <= 0 {
		t.refuse(t.key("budget"), fmt.Sprintf("%q is not a time above zero", value), `write it like "60s"`)
	}
}

// bracePattern finds the alternatives of a shell, such as "{a,b}" and "{1..3}".
var bracePattern = regexp.MustCompile(`\{[^{}]*(,|\.\.)[^{}]*\}`)

// escapePattern finds the characters that a backslash makes literal.
var escapePattern = regexp.MustCompile(`\\.`)

// glob refuses a glob that leaves the repository, or that matches nothing
// because it is written in a form that git does not know.
func (c *checker) glob(key, g string) {
	clean := path.Clean(g)
	folder := strings.TrimSuffix(g, "/")
	refuse := func(rule, fix string) { c.refuse(key, fmt.Sprintf("glob %q %s", g, rule), fix) }
	const nothing = "matches nothing in this form"
	switch {
	case blank(g):
		c.refuse(key, "an empty glob matches the whole repository", `write "**" if you mean that, or remove it`)
	case strings.TrimSpace(g) != g:
		refuse("starts or ends with a blank", fmt.Sprintf("write %q", strings.TrimSpace(g)))
	case g[0] == '!':
		refuse("cannot leave files out", fmt.Sprintf("list only what the task will change, or write %q if the name starts with that character", `\`+g))
	case g[0] == ':':
		refuse("is a pathspec of git", fmt.Sprintf("write only the path, or write %q if the name starts with that character", `\`+g))
	case path.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, "../"):
		refuse("leaves the repository", "write a path relative to the root of the repository")
	case clean == ".":
		refuse(nothing, `write "**"`)
	case clean != folder:
		refuse(nothing, fmt.Sprintf("write %q", clean))
	case !glob.Valid(g):
		refuse("is malformed", `close each "[" before the next "/", with a character or a known name such as [:alpha:] in it, or write "\\[" for the character itself`)
	case bracePattern.MatchString(escapePattern.ReplaceAllString(g, "")):
		refuse("lists alternatives in braces, which match nothing", `write one glob for each, or "\\{" for the character itself`)
	case folder != g && path.Base(folder) == "**":
		refuse(nothing, fmt.Sprintf("write %q", folder))
	case folder != g && glob.HasWildcard(g):
		refuse(nothing, fmt.Sprintf("write %q", folder+"/**"))
	}
}
