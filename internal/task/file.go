package task

import (
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/stanlrt/spindle/internal/markdown"
	"github.com/stanlrt/spindle/internal/tomlread"
)

// Priority is the scheduling priority of a task declared in task.toml.
type Priority string

const (
	// PriorityNormal is the default task priority (omitted or "normal" in task.toml).
	PriorityNormal Priority = ""
	// PriorityHigh elevates a task above fresh normal tasks (subject to per-author caps and aging).
	PriorityHigh Priority = "high"
	// PriorityUrgent is a gated hotfix override strictly above high and normal tasks.
	PriorityUrgent Priority = "urgent"
)

// ParsePriority parses a CLI or config priority string ("normal", "high", or "urgent").
func ParsePriority(raw string) (Priority, error) {
	switch strings.TrimSpace(raw) {
	case "normal":
		return PriorityNormal, nil
	case string(PriorityHigh):
		return PriorityHigh, nil
	case string(PriorityUrgent):
		return PriorityUrgent, nil
	default:
		return "", fmt.Errorf("invalid priority %q: must be \"normal\", \"high\", or \"urgent\"", raw)
	}
}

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
	// Group optionally groups parallel tasks so they publish together into one
	// shared pull request (branch spindle-group/<group>).
	Group string
	// Priority is the optional scheduling priority ("", "high", or "urgent").
	Priority Priority
	Accept   []Accept
	// TrunkRepair is true for upkeep tasks that repair trunk. They go first
	// in Graph.Views and are never held by footprint collisions.
	TrunkRepair bool
}

// EqualIgnoringPriority reports whether t and other are identical apart from
// their Priority field.
func (t Task) EqualIgnoringPriority(other Task) bool {
	if t.ID != other.ID ||
		t.Stub != other.Stub ||
		t.Title != other.Title ||
		t.Profile != other.Profile ||
		t.Group != other.Group ||
		t.TrunkRepair != other.TrunkRepair ||
		!slices.Equal(t.Needs, other.Needs) ||
		!slices.Equal(t.Touches, other.Touches) ||
		len(t.Accept) != len(other.Accept) {
		return false
	}
	for i := range t.Accept {
		a, b := t.Accept[i], other.Accept[i]
		if a.Rule != b.Rule ||
			a.Check != b.Check ||
			a.Gate != b.Gate ||
			a.Question != b.Question ||
			a.Human != b.Human ||
			a.Budget != b.Budget ||
			a.Deliverable != b.Deliverable ||
			!slices.Equal(a.Files, b.Files) {
			return false
		}
	}
	return true
}

// Accept is one condition of a task. Exactly one of Check, Gate, Question and
// Human is set: its judge. Files is allowed only with Human and turns the
// condition into a part that lands alone.
type Accept struct {
	Rule     string
	Check    string
	Gate     string
	Question string
	Human    string
	Files    []string
	// Budget is the expected time of Check, such as "60s".
	Budget string
	// Deliverable marks the entry that uses the result the way its user would.
	Deliverable bool
}

// SplitID splits a task or condition reference ("<task>" or "<task>/<name>").
func SplitID(id string) (taskID, cond string, isCond bool) {
	return strings.Cut(id, "/")
}

// HumanConditions returns all accept entries judged by a human, in order.
func (t Task) HumanConditions() []Accept {
	var out []Accept
	for _, a := range t.Accept {
		if a.Human != "" {
			out = append(out, a)
		}
	}
	return out
}

// Parts returns all human accept entries that declare files (parts that land
// alone), in order.
func (t Task) Parts() []Accept {
	var out []Accept
	for _, a := range t.Accept {
		if a.Human != "" && len(a.Files) > 0 {
			out = append(out, a)
		}
	}
	return out
}

// HumanCondition returns the human accept entry with the given name.
func (t Task) HumanCondition(name string) (Accept, bool) {
	for _, a := range t.Accept {
		if a.Human != "" && a.Human == name {
			return a, true
		}
	}
	return Accept{}, false
}

// PartForFile returns the name of the part whose files match path, if any.
func (t Task) PartForFile(file string) (string, bool) {
	for _, a := range t.Accept {
		if a.Human == "" || len(a.Files) == 0 {
			continue
		}
		for _, g := range a.Files {
			if Matches(g, file) {
				return a.Human, true
			}
		}
	}
	return "", false
}

// IsPartFile reports whether file belongs to any part of t.
func (t Task) IsPartFile(file string) bool {
	_, ok := t.PartForFile(file)
	return ok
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
	top.Only([]string{"title", "needs", "touches", "profile", "group", "priority", "accept"})
	t.Title, t.Profile, t.Group = top.Line("title"), top.Text("profile"), top.Text("group")
	rawPriority := top.Text("priority")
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
	if top.Has("priority") {
		switch rawPriority {
		case "normal":
			t.Priority = PriorityNormal
		case string(PriorityHigh):
			t.Priority = PriorityHigh
		case string(PriorityUrgent):
			t.Priority = PriorityUrgent
		default:
			top.Refuse("priority", fmt.Sprintf("%q is not a valid priority", rawPriority), `must be "normal", "high", or "urgent"`)
		}
	}
	if t.Group != "" {
		switch {
		case !idPattern.MatchString(t.Group):
			top.Refuse("group", fmt.Sprintf("%q is not kebab-case with at most five words", t.Group), `name the group in kebab-case, for example "auth-v2"`)
		case len(t.Group) > maxIDLength:
			top.Refuse("group", fmt.Sprintf("has %d characters, but at most %d are allowed", len(t.Group), maxIDLength), "shorten the group name")
		}
	}
	for _, need := range t.Needs {
		if id, cond, ok := strings.Cut(need, "/"); ok {
			if id == "" || cond == "" || strings.Contains(cond, "/") {
				top.Refuse("needs", fmt.Sprintf("%q is not a valid task or condition reference", need), `write "<task>" or "<task>/<condition>"`)
			}
		}
	}
	first := map[string]string{}
	seenHuman := map[string]string{}
	type partEntry struct {
		entry string
		files []string
	}
	var parts []partEntry
	for i, a := range t.Accept {
		checkAccept(entries[i], a)
		rule := strings.TrimSpace(a.Rule)
		if other, ok := first[rule]; ok && rule != "" {
			top.Refuse(entries[i].Key("rule"), "repeats the rule of "+other, "say in each one what only its judge decides, because evidence is matched by the text of the rule")
		} else if rule != "" {
			first[rule] = entries[i].Entry
		}
		human := strings.TrimSpace(a.Human)
		if human != "" {
			if other, ok := seenHuman[human]; ok {
				top.Refuse(entries[i].Key("human"), "repeats the human condition name of "+other, "give each human condition on a task a unique name")
			} else {
				seenHuman[human] = entries[i].Entry
			}
		}
		if len(a.Files) > 0 && entries[i].Has("human") {
			for _, prev := range parts {
				if on := Overlap(a.Files, prev.files); on != "" {
					top.Refuse(entries[i].Key("files"), fmt.Sprintf("overlaps %s on %s", prev.entry, on), "give each part disjoint file globs")
					break
				}
			}
			parts = append(parts, partEntry{entry: entries[i].Entry, files: a.Files})
		}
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
	e.Only([]string{"rule", "check", "gate", "question", "human", "files", "budget", "deliverable"})
	files := e.Texts("files")
	for _, g := range files {
		e.Glob(e.Key("files"), g, "files that belong to this part")
	}
	return Accept{
		Rule: e.Text("rule"), Check: e.Text("check"), Gate: e.Text("gate"), Question: e.Text("question"),
		Human: e.Text("human"), Files: files,
		Budget: e.Text("budget"), Deliverable: e.Flag("deliverable"),
	}
}

// checkAccept checks one [[accept]] entry. A key counts when it is there, also
// with an empty value.
func checkAccept(t tomlread.Table, a Accept) {
	t.Need(t.Key("rule"), a.Rule, "write the sentence that must hold")
	if t.Has("human") && !tomlread.Blank(a.Human) {
		if !idPattern.MatchString(a.Human) || len(a.Human) > maxIDLength {
			t.Refuse(t.Key("human"), fmt.Sprintf("%q is not kebab-case with at most five words", a.Human), `name the condition in kebab-case, for example "dialog"`)
		}
	}
	if t.Has("files") {
		if !t.Has("human") {
			t.Refuse(t.Key("files"), "belongs to a human entry", "remove it")
		} else if len(a.Files) == 0 {
			t.Refuse(t.Key("files"), "is empty", "list the globs of files that belong to this part, or remove files")
		}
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
	for _, j := range []struct{ name, value string }{
		{"check", a.Check}, {"gate", a.Gate}, {"question", a.Question}, {"human", a.Human},
	} {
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
		t.Refuse(t.Entry, "names no judge", "give it exactly one of check, gate, question and human")
	}
}
