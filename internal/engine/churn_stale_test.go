package engine

import (
	"slices"
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/state"
)

// archivedCount counts the archived records of step.
func archivedCount(rs *state.RunState, step string) int {
	n := 0
	for k := range rs.Steps {
		if state.Archived(k) && state.Unarchived(k) == step {
			n++
		}
	}
	return n
}

// archivedAttempt is the highest attempt of the archived records of step.
func archivedAttempt(rs *state.RunState, step string) int {
	best := 0
	for k, r := range rs.Steps {
		if state.Archived(k) && state.Unarchived(k) == step {
			best = max(best, r.Attempt)
		}
	}
	return best
}

// leafCheckFails drives task 1 of threeApart to a failed task-1/code-check whose
// job ran on the tree before stale, when stale is set.
func (e *env) leafCheckFails(stale bool) {
	e.t.Helper()
	e.startPlan(threeApart()...)
	d := e.next()
	e.write("a/a.txt", "one\n")
	e.write("b/b.txt", "two\n")
	e.agentDone(d, "task-1/implement", writerDone)
	e.next()
	e.runCmd("task-1/code-check", "exit 1")
	if stale {
		e.write("a/a.txt", "written while the check ran\n")
	}
}

// R2: a failed code check whose tree is current opens a fix as before.
func TestChurnStaleCurrentFailureOpensFix(t *testing.T) {
	e := newEnv(t)
	e.leafCheckFails(false)
	d := e.next()
	e.step(d, "task-1/fix-1")
	_, rs := e.rs()
	if rs.Items["1"].Rounds != 1 {
		t.Errorf("Rounds = %d, want 1", rs.Items["1"].Rounds)
	}
	if n := archivedCount(rs, "task-1/code-check"); n != 0 {
		t.Errorf("%d archived code-check records, want 0", n)
	}
}

// R2: a failed code check whose scope changed while it ran re-checks: no fix
// round, Rounds and Tier unchanged, the job collected once.
func TestChurnStaleLeafFailureRechecks(t *testing.T) {
	e := newEnv(t)
	e.leafCheckFails(true)
	_, before := e.rs()
	rounds, tier := before.Items["1"].Rounds, before.Items["1"].Tier

	d := e.next()
	if got := e.ids(d); slices.ContainsFunc(got, func(id string) bool { return strings.HasPrefix(id, "task-1/fix-") }) {
		t.Fatalf("stale failure opened a fix: ready %v", got)
	}
	e.step(d, "task-1/code-check")
	_, rs := e.rs()
	if it := rs.Items["1"]; it.Rounds != rounds || it.Tier != tier {
		t.Errorf("Rounds %d Tier %d, want %d %d", it.Rounds, it.Tier, rounds, tier)
	}
	if rs.Steps["task-1/code-check"] != nil {
		t.Errorf("stale failure left a live record: %+v", rs.Steps["task-1/code-check"])
	}
	if n := archivedCount(rs, "task-1/code-check"); n != 1 {
		t.Errorf("%d archived code-check records, want 1", n)
	}
	if !e.hasLedger("note", "task-1/code-check: stale failure, re-check") {
		t.Error("no stale-failure note in the ledger")
	}

	// A later pass does not collect the same job again.
	e.next()
	_, rs = e.rs()
	if n := archivedCount(rs, "task-1/code-check"); n != 1 {
		t.Errorf("after a second pass: %d archived code-check records, want 1", n)
	}

	// The re-check on the current tree fails for real: the fix opens. Its
	// record counts attempts past the archived stale failure, not from 1 again.
	e.runCmd("task-1/code-check", "exit 1")
	d = e.next()
	_, rs = e.rs()
	if live, a := rs.Steps["task-1/code-check"], archivedAttempt(rs, "task-1/code-check"); live == nil || live.Attempt <= a {
		t.Errorf("re-check attempt %+v, want above the archived attempt %d", live, a)
	}
	e.step(d, "task-1/fix-1")
	_, rs = e.rs()
	if rs.Items["1"].Rounds != rounds+1 {
		t.Errorf("Rounds = %d after a current failure, want %d", rs.Items["1"].Rounds, rounds+1)
	}
}

// R2: a failed parent check whose subtree changed while it ran re-checks: no
// parent fix, no climb.
func TestChurnStaleParentFailureRechecks(t *testing.T) {
	e := newEnv(t)
	e.parentCheckReady()
	_, before := e.rs()
	rounds, tier := before.Items["1"].Rounds, before.Items["1"].Tier

	e.runCmd("parent-1/check", "exit 1")
	e.write("p/a.txt", "written while the parent check ran\n")
	d := e.next()
	if got := e.ids(d); slices.ContainsFunc(got, func(id string) bool { return strings.HasPrefix(id, "parent-1/fix-") }) {
		t.Fatalf("stale parent failure opened a fix: ready %v", got)
	}
	e.step(d, "parent-1/check")
	_, rs := e.rs()
	if it := rs.Items["1"]; it.Rounds != rounds || it.Tier != tier {
		t.Errorf("parent Rounds %d Tier %d, want %d %d", it.Rounds, it.Tier, rounds, tier)
	}
	for k := range rs.Steps {
		if strings.HasPrefix(k, "parent-1/fix-") {
			t.Errorf("parent fix record %s", k)
		}
	}
	if n := archivedCount(rs, "parent-1/check"); n != 1 {
		t.Errorf("%d archived parent check records, want 1", n)
	}
	if !e.hasLedger("note", "parent-1/check: stale failure, re-check") {
		t.Error("no stale-failure note in the ledger")
	}
}
