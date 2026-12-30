package engine

import (
	"slices"
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/graph"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/state"
)

// Round 3: uncommitted work a dropped or split task left in the tree is owned
// per file (RunState.PendingBases) until the leaf that inherits the file
// commits it.

func r3leaf(id string, fs ...string) tk {
	return tk{id, "T" + id, files(fs...), "test = \"true\"\nrisk = []\n"}
}

func r3parent(id string) tk { return tk{id, "P" + id, "", "risk = []\n"} }

// dropTask2 starts leaves 1.1 (b.txt) and 2.1 (a.txt, c.txt), lets write
// run while 2.1 holds its files, then replaces task 2 with the given tasks
// and answers the plan review. It returns the decision after the review.
func (e *env) dropTask2(write func(), then ...tk) graph.Decision {
	e.t.Helper()
	// The drift keeps task-2.1/implement running (only its late result
	// archives it), so 1.1 and 2.1 hold two writer slots and the inheritors
	// need room beside them. These tests are about inheritance, not writer
	// admission, so the cap lifts to 4.
	userMaxWriters(e.t, 4)
	e.write("spindle.toml", "[thresholds]\nmax_diff_lines = 5\n")
	e.startPlan(r3parent("1"), r3leaf("1.1", "b.txt"), r3parent("2"), r3leaf("2.1", "a.txt", "c.txt"))
	d := e.next()
	e.step(d, "task-1.1/implement")
	e.step(d, "task-2.1/implement")
	write()
	e.write("plan.md", planText("feat", "demo", append([]tk{r3parent("1"), r3leaf("1.1", "b.txt")}, then...)...))
	d = e.next()
	e.agentDone(d, "plan-review", reviewPass)
	return e.next()
}

// implementTo records the implement step of a leaf after writing content to
// file (nothing when file is empty) and drives it through the code check and
// a passing review. It returns the decision after the review, in which the
// task's commit has run.
func (e *env) implementTo(d graph.Decision, id, file, content string) graph.Decision {
	e.t.Helper()
	s := e.step(d, "task-"+id+"/implement")
	if file != "" {
		e.write(file, content)
	}
	e.reportFor(s, writerDone)
	e.mustDone("task-"+id+"/implement", "", DoneOpts{})
	d = e.next()
	if slices.Contains(e.ids(d), "task-"+id+"/replan") {
		e.t.Fatalf("task %s promoted: ready %v; ledger %v", id, e.ids(d), e.ledger())
	}
	e.runCmd("task-"+id+"/code-check", "true")
	d = e.next()
	e.agentDone(d, "task-"+id+"/review", reviewPass)
	return e.next()
}

// committedFiles lists the files of the commit a task made.
func (e *env) committedFiles(id model.TaskID) []string {
	e.t.Helper()
	_, rs := e.rs()
	it := rs.Items[id]
	if it == nil || !it.Committed || it.CommitSHA == "" {
		e.t.Fatalf("task %s not committed: %+v", id, it)
	}
	return strings.Fields(e.git("show", "--name-only", "--format=", it.CommitSHA))
}

// R5: the inheritor of a.txt is not promoted for c.txt, the other file the
// dropped task wrote.
func TestInheritorIsNotPromotedForTheDroppedTasksOtherFiles(t *testing.T) {
	e := newEnv(t)
	d := e.dropTask2(func() { e.write("c.txt", "C\n") }, r3parent("3"), r3leaf("3.1", "a.txt"))
	s := e.step(d, "task-3.1/implement")
	e.write("a.txt", "1\n2\n3\n")
	e.reportFor(s, writerDone)
	e.mustDone("task-3.1/implement", "", DoneOpts{})
	d = e.next()
	if slices.Contains(e.ids(d), "task-3.1/replan") {
		t.Fatalf("task 3.1 promoted for the dropped task's c.txt: %v", e.ids(d))
	}
	if _, rs := e.rs(); rs.PendingBases["c.txt"] == "" {
		t.Errorf("c.txt is not pending: %v", rs.PendingBases)
	}
}

// R5, second half: a leaf that also touches a pending file it does not
// declare counts that file as another task's, not as undeclared.
func TestPendingFilesCountAsOtherDeclared(t *testing.T) {
	e := newEnv(t)
	d := e.dropTask2(func() { e.write("c.txt", "C\n") }, r3parent("3"), r3leaf("3.1", "a.txt"))
	s := e.step(d, "task-3.1/implement")
	e.write("a.txt", "1\n")
	e.write("c.txt", "C\nD\n")
	e.reportFor(s, writerDone)
	e.mustDone("task-3.1/implement", "", DoneOpts{})
	d = e.next()
	if slices.Contains(e.ids(d), "task-3.1/replan") {
		t.Fatalf("task 3.1 promoted for the pending c.txt: %v; ledger %v", e.ids(d), e.ledger())
	}
}

// R6: once the inheritor of a.txt commits it, a later a.txt leaf diffs from
// the committed tree, not from the dropped task's base.
func TestCommittedInheritanceIsRetired(t *testing.T) {
	e := newEnv(t)
	d := e.dropTask2(func() {}, r3parent("3"), r3leaf("3.1", "a.txt"), r3parent("4"), r3leaf("4.1", "a.txt"))
	d = e.implementTo(d, "3.1", "a.txt", "1\n2\n3\n")
	s := e.step(d, "task-4.1/implement")
	e.write("a.txt", "1\n2\n3\n4\n5\n6\n")
	e.reportFor(s, writerDone)
	e.mustDone("task-4.1/implement", "", DoneOpts{})
	d = e.next()
	if slices.Contains(e.ids(d), "task-4.1/replan") {
		t.Fatalf("task 4.1 promoted for lines task 3.1 committed: %v", e.ids(d))
	}
}

// Chain: the dropped task wrote a.txt and c.txt; two inheritors that change
// nothing commit one file each, and a third leaf on a.txt counts only its own
// lines.
func TestDroppedWorkIsCommittedOncePerFile(t *testing.T) {
	e := newEnv(t)
	d := e.dropTask2(func() {
		e.write("a.txt", "x\ny\nz\n")
		e.write("c.txt", "C\n")
	}, r3parent("3"), r3leaf("3.1", "a.txt"), r3parent("4"), r3leaf("4.1", "c.txt"), r3parent("5"), r3leaf("5.1", "a.txt"))
	for _, id := range []string{"3.1", "4.1"} {
		e.step(d, "task-"+id+"/implement")
	}
	// Both inheritors find the work done and change nothing.
	for _, id := range []string{"3.1", "4.1"} {
		e.reportFor(e.step(d, "task-"+id+"/implement"), writerDone)
		e.mustDone("task-"+id+"/implement", "", DoneOpts{})
	}
	d = e.next()
	for _, id := range []string{"3.1", "4.1"} {
		e.runCmd("task-"+id+"/code-check", "true")
	}
	d = e.next()
	for _, id := range []string{"3.1", "4.1"} {
		e.agentDone(d, "task-"+id+"/review", reviewPass)
	}
	d = e.next()
	if e.hasLedger(state.KindNote, "nothing to commit") {
		t.Errorf("an inheritor had nothing to commit: %v", e.ledger())
	}
	if got := e.committedFiles("3.1"); !slices.Equal(got, []string{"a.txt"}) {
		t.Errorf("task 3.1 committed %v, want [a.txt]", got)
	}
	if got := e.committedFiles("4.1"); !slices.Equal(got, []string{"c.txt"}) {
		t.Errorf("task 4.1 committed %v, want [c.txt]", got)
	}
	s := e.step(d, "task-5.1/implement")
	e.write("a.txt", "x\ny\nz\n1\n2\n3\n")
	e.reportFor(s, writerDone)
	e.mustDone("task-5.1/implement", "", DoneOpts{})
	d = e.next()
	if slices.Contains(e.ids(d), "task-5.1/replan") {
		t.Fatalf("task 5.1 promoted for the dropped task's committed lines: %v", e.ids(d))
	}
	if _, rs := e.rs(); len(rs.PendingBases) != 0 {
		t.Errorf("pending after both inheritors committed: %v", rs.PendingBases)
	}
}
