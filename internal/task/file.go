package task

import (
	"fmt"
	"path"
	"regexp"
	"strings"

	"github.com/stanlrt/spindle/internal/markdown"
	"github.com/stanlrt/spindle/internal/tomlread"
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
	// TrunkRepair is true for upkeep tasks that repair trunk. They go first
	// in Graph.Views and are never held by footprint collisions.
	TrunkRepair bool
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
	c := &tomlread.File{Name: f.Dir + "/task.toml"}
	if top, ok := c.Open(f.TOML); ok {
		t.read(top)
	}
	problems := append(checkID(f), c.Problems...)
	if f.HasSpec {
		problems = append(problems, checkSpec(f)...)
		t.TrunkRepair = isTrunkRepairSpec(t.ID, f.Spec)
	}
	return t, problems
}

func isTrunkRepairSpec(id string, spec []byte) bool {
	if !strings.HasPrefix(id, "upkeep-") || len(spec) == 0 {
		return false
	}
	var hasTrigger, hasPriority, inFence bool
	for line := range strings.Lines(string(spec)) {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			inFence = !inFence
			continue
		}
		if inFence {
			continue
		}
		// Only inspect the metadata header above the first section heading.
		if strings.HasPrefix(trimmed, "## ") {
			break
		}
		if val, ok := strings.CutPrefix(trimmed, "Trigger:"); ok {
			val = strings.Trim(strings.TrimSpace(val), "`")
			if strings.HasPrefix(val, "trunk-broken:") && len(val) > len("trunk-broken:") {
				hasTrigger = true
			}
		}
		if val, ok := strings.CutPrefix(trimmed, "Priority:"); ok {
			val = strings.Trim(strings.TrimSpace(val), "`")
			if val == "trunk-repair" {
				hasPriority = true
			}
		}
	}
	return hasTrigger && hasPriority
}

func checkID(f Folder) []Problem {
	c := &tomlread.File{Name: f.Dir}
	switch id := f.ID(); {
	case id == reservedID:
		c.Refuse("id", fmt.Sprintf("%q is reserved", id), "rename the folder")
	case !idPattern.MatchString(id):
		c.Refuse("id", fmt.Sprintf("%q is not kebab-case with at most five words", id), `rename the folder, for example "export-csv"`)
	case len(id) > maxIDLength:
		c.Refuse("id", fmt.Sprintf("has %d characters, but at most %d are allowed", len(id), maxIDLength), "rename the folder")
	}
	return c.Problems
}

func checkSpec(f Folder) []Problem {
	c := &tomlread.File{Name: f.Dir + "/spec.md"}
	if tomlread.Blank(string(f.Spec)) {
		c.Refuse("content", "is empty", "write the spec, or delete the file to keep the task a stub")
	}
	if line := markdown.OpenQuestion(string(f.Spec)); line > 0 {
		c.RefuseAt(line, "## Open questions", "holds an open question", "answer it and move it to ## Decisions, or remove the section")
	}
	return c.Problems
}

// read reads task.toml into t and checks its content.
func (t *Task) read(top tomlread.Table) {
	top.Only([]string{"title", "needs", "touches", "profile", "accept"})
	t.Title, t.Profile = top.Line("title"), top.Text("profile")
	t.Needs, t.Touches = top.Texts("needs"), top.Texts("touches")
	// Checked even beside a wrong type, because the footprint of a running task
	// depends on whether its touches can be trusted.
	for _, g := range t.Touches {
		top.Glob("touches", g, "what the task will change")
	}
	entries := top.Entries("accept")
	for _, e := range entries {
		t.Accept = append(t.Accept, readAccept(e))
	}
	if top.Mistyped {
		return
	}

	top.Need("title", t.Title, "write one line that names the result")
	for _, need := range t.Needs {
		if id, _, ok := strings.Cut(need, "/"); ok {
			top.Refuse("needs", fmt.Sprintf("%q names a condition of a task, which this version cannot wait for", need), fmt.Sprintf("write %q to wait for the whole task", id))
		}
	}
	first := map[string]string{}
	for i, a := range t.Accept {
		checkAccept(entries[i], a)
		rule := strings.TrimSpace(a.Rule)
		if other, ok := first[rule]; ok && rule != "" {
			top.Refuse(entries[i].Key("rule"), "repeats the rule of "+other, "say in each one what only its judge decides, because evidence is matched by the text of the rule")
			continue
		}
		first[rule] = entries[i].Entry
	}
	if !t.Stub {
		t.complete(top.File)
	}
}

// complete checks what a task needs before it can start.
func (t *Task) complete(c *tomlread.File) {
	if len(t.Touches) == 0 {
		c.Refuse("touches", "is missing, but the task has a spec", `list the globs of the files it will change, or "**" for all`)
	}
	if len(t.Accept) == 0 {
		c.Refuse("accept", "is missing, but the task has a spec", "add an [[accept]] entry for each rule that must hold")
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
		c.Refuse("accept", "marks no entry as deliverable", fix)
	case n > 1:
		c.Refuse("accept", fmt.Sprintf("marks %d entries as deliverable", n), fix)
	}
}

func readAccept(e tomlread.Table) Accept {
	e.Only([]string{"rule", "check", "gate", "question", "budget", "deliverable"}, "human", "files")
	return Accept{
		Rule: e.Text("rule"), Check: e.Text("check"), Gate: e.Text("gate"), Question: e.Text("question"),
		Budget: e.Text("budget"), Deliverable: e.Flag("deliverable"),
	}
}

// checkAccept checks one [[accept]] entry. A key counts when it is there, also
// with an empty value.
func checkAccept(t tomlread.Table, a Accept) {
	t.Need(t.Key("rule"), a.Rule, "write the sentence that must hold")
	if t.Has("human") {
		t.Refuse(t.Key("human"), "a condition that a person approves is not supported by this version", "use a question, which the reviewer answers with evidence")
		return
	}
	if t.Has("files") {
		t.Refuse(t.Key("files"), "belongs to a human entry", "remove it")
	}
	checkJudge(t, a)
	if t.Has("budget") {
		if !t.Has("check") {
			t.Refuse(t.Key("budget"), "belongs to a check entry", "remove it")
		}
		t.Duration("budget", a.Budget)
	}
}

// checkJudge refuses an entry without exactly one judge.
func checkJudge(t tomlread.Table, a Accept) {
	var named []string
	empty := false
	for _, j := range []struct{ name, value string }{{"check", a.Check}, {"gate", a.Gate}, {"question", a.Question}} {
		switch {
		case !t.Has(j.name):
		case tomlread.Blank(j.value):
			empty = true
			t.Refuse(t.Key(j.name), "is empty", "fill it in, or remove it if another key names the judge")
		default:
			named = append(named, j.name)
		}
	}
	switch {
	case len(named) > 1:
		t.Refuse(t.Entry, fmt.Sprintf("names %d judges (%s)", len(named), strings.Join(named, ", ")), "keep one, and add an entry for each other one")
	case len(named) == 0 && !empty:
		t.Refuse(t.Entry, "names no judge", "give it exactly one of check, gate and question")
	}
}
