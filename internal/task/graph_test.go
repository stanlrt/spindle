package task

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// views renders the entries in their order as "id view".
func views(entries []Entry) []string {
	var out []string
	for _, e := range entries {
		out = append(out, e.ID+" "+string(e.View))
	}
	return out
}

func wantViews(t *testing.T, g *Graph, live Live, want ...string) {
	t.Helper()
	if got := views(g.Views(live)); !slices.Equal(got, want) {
		t.Errorf("views = %q, want %q", got, want)
	}
}

func entry(t *testing.T, g *Graph, live Live, id string) Entry {
	t.Helper()
	for _, e := range g.Views(live) {
		if e.ID == id {
			return e
		}
	}
	t.Fatalf("no entry for %s", id)
	return Entry{}
}

func TestViewAndReason(t *testing.T) {
	folders := []Folder{
		valid("ready", ``, `"a/**"`),
		valid("met", `"old"`, `"b/**"`),
		valid("waiting", `"ready", "old", "met"`, `"c/**"`),
		stubFolder("stub", `title = "T"`),
		stubFolder("stub-that-needs", "title = \"T\"\nneeds = [\"ready\"]"),
		valid("held", ``, `"live/x/**"`),
		valid("live", ``, `"live/**"`),
		valid("live-again", `"ready"`, `"again/**"`),
		openFolder("bad", "nope = 1"),
		valid("needs-bad", `"bad"`, `"d/**"`),
	}
	g := NewGraph(folders, []ClosedFile{closedAs("old", Done)})
	live := Live{Running: []Running{{ID: "live"}, {ID: "live-again"}}}
	for _, tc := range []struct {
		id     string
		view   View
		reason string
	}{
		{"ready", Ready, "can start"},
		{"met", Ready, "can start"},
		{"waiting", Waiting, "needs met, ready"},
		{"stub", Stub, "no spec.md"},
		{"stub-that-needs", Stub, "no spec.md"},
		{"held", Held, `collides with live: "live/x/**" and "live/**"`},
		{"live", InProgress, "in progress"},
		{"live-again", InProgress, "in progress"}, // got a new need while it runs
		{"bad", Invalid, "nope: is not a known key"},
		{"needs-bad", Invalid, `"bad" is invalid`},
	} {
		e := entry(t, g, live, tc.id)
		if e.View != tc.view || !strings.Contains(e.Reason, tc.reason) {
			t.Errorf("%s: %s, %q; want %s, %q", tc.id, e.View, e.Reason, tc.view, tc.reason)
		}
	}
	if got := entry(t, g, live, "held").Holders; !slices.Equal(got, []string{"live"}) {
		t.Errorf("holders = %q, want live", got)
	}
}

func TestNeeds(t *testing.T) {
	broken := ClosedFile{ID: "old", Data: []byte("nonsense\n")}
	twice := ClosedFile{ID: "old", Data: slices.Concat(closedAs("old", Cancelled).Data, closedAs("old", Done).Data)}
	for _, tc := range []struct {
		name   string
		closed []ClosedFile
		view   View
		want   []string
	}{
		{"closed as done", []ClosedFile{closedAs("old", Done)}, Ready, nil},
		{"the last line decides", []ClosedFile{twice}, Ready, nil},
		{"unknown", nil, Invalid, []string{`docs/spindle/tasks/x/task.toml: needs: "old" is no open or closed task; `}},
		{"cancelled", []ClosedFile{closedAs("old", Cancelled)}, Invalid, []string{`needs: "old" was cancelled; `}},
		{"closed with a broken file", []ClosedFile{broken}, Invalid, []string{`needs: "old" has a closing file that cannot be read (docs/spindle/closed/old.tsv:1: line: has 1 columns, not 6); spindle writes this file; restore it`}},
		{"reopened without open folder", []ClosedFile{closedAs("old", Reopened)}, Invalid, []string{`needs: "old" is not closed as done`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := NewGraph([]Folder{valid("x", `"old"`, `"a"`)}, tc.closed)
			if got := entry(t, g, Live{}, "x").View; got != tc.view {
				t.Errorf("view = %s, want %s", got, tc.view)
			}
			wantProblems(t, g.Problems("x"), tc.want...)
		})
	}
}

func TestRepeatedNeedCountsOnce(t *testing.T) {
	g := NewGraph([]Folder{valid("a", ``, `"a"`), valid("b", `"a", "a"`, `"b"`), valid("c", `"none", "none"`, `"c"`)}, nil)
	if got := entry(t, g, Live{}, "b").Reason; got != "needs a" {
		t.Errorf("reason = %q, want a named once", got)
	}
	wantProblems(t, g.Problems("c"), `"none" is no open or closed task`)
}

func TestIDIsNeverReused(t *testing.T) {
	for _, o := range []Outcome{Done, Cancelled} {
		g := NewGraph([]Folder{valid("x", ``, `"a"`)}, []ClosedFile{closedAs("x", o)})
		wantProblems(t, g.Problems("x"), `docs/spindle/tasks/x: id: "x" already has a closing file; an id is never reused; rename the folder`)
	}
	g := NewGraph([]Folder{valid("x", ``, `"a"`)}, []ClosedFile{{ID: "x"}})
	wantProblems(t, g.Problems("x"), `id: "x" already has a closing file; `)
}

func TestTaskReopenedAndConditionNeeds(t *testing.T) {
	// An open task whose closing file has last task outcome "reopened" is allowed.
	g := NewGraph([]Folder{valid("x", ``, `"a"`)}, []ClosedFile{closedAs("x", Reopened)})
	wantProblems(t, g.Problems("x"))

	// An open task with 2 parts: p1 approved (landed), p2 pending.
	parentTOML := `title = "Parent"
touches = ["part1/**", "part2/**"]

[[accept]]
rule = "Part 1 looks right"
human = "p1"
files = ["part1/**"]
deliverable = true

[[accept]]
rule = "Part 2 looks right"
human = "p2"
files = ["part2/**"]
`
	approvedP1 := Closing{
		Date: closingExample.Date, ID: "parent/p1", Outcome: Approved,
		TaskBlob: blobA, SpecBlob: blobB, Title: "Parent",
	}
	lineP1, err := approvedP1.Line()
	if err != nil {
		t.Fatal(err)
	}
	closedFile := ClosedFile{ID: "parent", Data: []byte(lineP1)}

	// dep1 needs parent/p1 and touches part1/** (which left parent's footprint!) -> Ready!
	// dep2 needs parent/p2 (not approved) -> Waiting!
	// dep3 touches part2/** (still in parent's footprint) -> Held!
	g2 := NewGraph([]Folder{
		openFolder("parent", parentTOML),
		valid("dep1", `"parent/p1"`, `"part1/use.txt"`),
		valid("dep2", `"parent/p2"`, `"other/**"`),
		valid("dep3", ``, `"part2/use.txt"`),
		valid("bad-cond", `"parent/nope"`, `"z/**"`),
	}, []ClosedFile{closedFile})
	wantProblems(t, g2.Problems("parent"))
	wantProblems(t, g2.Problems("dep1"))
	wantProblems(t, g2.Problems("dep2"))
	wantProblems(t, g2.Problems("dep3"))
	wantProblems(t, g2.Problems("bad-cond"), `"parent" has no human condition "nope"`)

	live := Live{Running: []Running{{ID: "parent", Changed: []string{"part1/a.txt", "part2/b.txt"}}}}
	if e := entry(t, g2, live, "dep1"); e.View != Ready {
		t.Errorf("dep1 view = %s (%s), want Ready (p1 approved and left parent footprint)", e.View, e.Reason)
	}
	if e := entry(t, g2, live, "dep2"); e.View != Waiting || e.Reason != "needs parent/p2" {
		t.Errorf("dep2 = %+v, want Waiting on parent/p2", e)
	}
	if e := entry(t, g2, live, "dep3"); e.View != Held {
		t.Errorf("dep3 view = %s (%s), want Held by parent on part2", e.View, e.Reason)
	}

	// Reopening parent/p1 puts dep1 back to Waiting and returns part1/** to parent's footprint!
	reopenedP1, _ := Closing{
		Date: closingExample.Date, ID: "parent/p1", Outcome: Reopened,
		TaskBlob: blobA, SpecBlob: blobB, Title: "fix p1",
	}.Line()
	reopenedTask, _ := Closing{
		Date: closingExample.Date, ID: "parent", Outcome: Reopened,
		TaskBlob: blobA, SpecBlob: blobB, Title: "fix p1",
	}.Line()
	closedReopened := ClosedFile{ID: "parent", Data: []byte(lineP1 + reopenedP1 + reopenedTask)}
	g3 := NewGraph([]Folder{
		openFolder("parent", parentTOML),
		valid("dep1", `"parent/p1"`, `"part1/use.txt"`),
	}, []ClosedFile{closedReopened})
	if e := entry(t, g3, live, "dep1"); e.View != Waiting || e.Reason != "needs parent/p1" {
		t.Errorf("after reopen: dep1 = %+v, want Waiting on parent/p1", e)
	}
}

func TestCycles(t *testing.T) {
	for _, tc := range []struct {
		name    string
		folders []Folder
		views   []string
		reasons map[string]string
	}{
		{"a task that needs itself",
			[]Folder{valid("a", `"a"`, `"a"`)},
			[]string{"a invalid"},
			map[string]string{"a": "is in a cycle: a needs a; "}},
		// Each branch alone is valid: one lets a need b, the other lets b need a.
		{"from two valid branches",
			[]Folder{valid("a", `"b"`, `"a"`), valid("b", `"a"`, `"b"`), valid("c", ``, `"c"`)},
			[]string{"a invalid", "b invalid", "c ready"},
			map[string]string{"a": "a needs b needs a", "b": "b needs a needs b"}},
		{"three tasks, in the direction of the needs",
			[]Folder{valid("a", `"b"`, `"a"`), valid("b", `"c"`, `"b"`), valid("c", `"a"`, `"c"`)},
			[]string{"a invalid", "b invalid", "c invalid"},
			map[string]string{"a": "is in a cycle: a needs b needs c needs a; ", "b": "is in a cycle: b needs c needs a needs b; ", "c": "is in a cycle: c needs a needs b needs c; "}},
		{"two cycles that share a task",
			[]Folder{valid("a", `"b", "c"`, `"a"`), valid("b", `"a"`, `"b"`), valid("c", `"d"`, `"c"`), valid("d", `"a"`, `"d"`)},
			[]string{"a invalid", "b invalid", "c invalid", "d invalid"},
			map[string]string{"a": "is in a cycle: a needs b needs a; ", "b": "is in a cycle: b needs a needs b; ", "c": "is in a cycle: c needs d needs a needs c; "}},
		{"stubs",
			[]Folder{stubFolder("a", "title = \"T\"\nneeds = [\"b\"]"), stubFolder("b", "title = \"T\"\nneeds = [\"a\"]")},
			[]string{"a invalid", "b invalid"},
			map[string]string{"a": "is in a cycle: a needs b needs a; "}},
		{"a dependent is not in the cycle",
			[]Folder{valid("a", `"b"`, `"a"`), valid("b", `"a"`, `"b"`), valid("c", `"b"`, `"c"`)},
			[]string{"a invalid", "b invalid", "c invalid"},
			map[string]string{"c": `needs: "b" is invalid`}},
		{"a need of the cycle stays valid",
			[]Folder{valid("a", `"b"`, `"a"`), valid("b", `"a", "c"`, `"b"`), valid("c", ``, `"c"`)},
			[]string{"a invalid", "b invalid", "c ready"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := NewGraph(tc.folders, nil)
			got := views(g.Views(Live{}))
			slices.Sort(got)
			if !slices.Equal(got, tc.views) {
				t.Errorf("views = %q, want %q", got, tc.views)
			}
			for id, want := range tc.reasons {
				wantProblems(t, g.Problems(id), want)
			}
		})
	}
}

func TestInvalidFileBlocksOnlyItsDependents(t *testing.T) {
	g := NewGraph([]Folder{
		openFolder("bad", "title ="),
		valid("child", `"bad"`, `"a"`),
		valid("grandchild", `"child"`, `"b"`),
		valid("other", ``, `"c"`),
	}, nil)
	wantViews(t, g, Live{Running: []Running{{ID: "other"}}},
		"bad invalid", "child invalid", "grandchild invalid", "other in progress")
	wantProblems(t, g.Problems("child"), `"bad" is invalid; repair docs/spindle/tasks/bad first`)
	wantProblems(t, g.Problems("grandchild"), `"child" is invalid`)
	if got := g.Problems("none"); got != nil {
		t.Errorf("problems of an unknown id = %v", got)
	}
}

func TestLaterFolderReplacesEarlier(t *testing.T) {
	g := NewGraph([]Folder{openFolder("x", "nope = 1"), valid("x", ``, `"a"`)}, nil)
	wantViews(t, g, Live{}, "x ready")
}

func TestOrder(t *testing.T) {
	g := NewGraph([]Folder{
		valid("a", ``, `"a"`),
		valid("b", ``, `"b"`),
		valid("root", ``, `"root"`),
		valid("mid", `"root", "root"`, `"mid"`),
		valid("leaf-1", `"mid"`, `"l1"`),
		valid("leaf-2", `"mid", "root"`, `"l2"`),
		valid("wide", ``, `"wide"`),
		stubFolder("leaf-3", "title = \"T\"\nneeds = [\"wide\"]"),
	}, nil)
	wantViews(t, g, Live{},
		"root ready", "mid waiting", "wide ready", "a ready", "b ready", "leaf-1 waiting", "leaf-2 waiting", "leaf-3 stub")
	if got := entry(t, g, Live{}, "root").Unblocks; got != 3 {
		t.Errorf("root unblocks %d, want 3: each dependent counts once", got)
	}
}

func TestFootprint(t *testing.T) {
	for _, tc := range []struct {
		name           string
		touches        string // of the new task
		holderTouches  string
		changed        []string
		waitsForPerson bool
		shared         []string
		want           View
	}{
		{"disjoint", `"a/**"`, `"b/**"`, nil, false, nil, Ready},
		{"touches overlap", `"a/x/**"`, `"a/**"`, nil, false, nil, Held},
		{"a changed file outside touches counts", `"a/**"`, `"b/**"`, []string{"a/new.go"}, false, nil, Held},
		{"a changed file is a name, not a glob", `"a/x.md"`, `"b/**"`, []string{"a/*.md"}, false, nil, Ready},
		{"a changed file that no glob matches", `"a/*.go"`, `"b/**"`, []string{"a/sub/x.go"}, false, nil, Ready},
		{"brackets in the name of a folder", `"app/[id]/**"`, `"b/**"`, []string{"app/[id]/p.tsx"}, false, nil, Held},
		{"brackets as a name and as a class", `"app/[id]/p[0-9].tsx"`, `"b/**"`, []string{"app/[id]/p1.tsx"}, false, nil, Held},
		{"brackets as a class", `"app/[id]/**"`, `"b/**"`, []string{"app/i/p.tsx"}, false, nil, Held},
		{"brackets that match neither way", `"app/[id]/**"`, `"b/**"`, []string{"app/x/p.tsx"}, false, nil, Ready},
		{"negated class", `"app/[!x]"`, `"b/**"`, []string{"app/y"}, false, nil, Held},
		{"negated class that starts with a dash", `"x/[!-a]*"`, `"b/**"`, []string{"x/zz"}, false, nil, Held},
		{"negated class that starts with a bracket", `"x/[!]a]"`, `"b/**"`, []string{"x/z"}, false, nil, Held},
		{"while waiting, touches do not count", `"a/**"`, `"**"`, []string{"b/x"}, true, nil, Ready},
		{"while waiting, changed files count", `"b/**"`, `"**"`, []string{"b/x"}, true, nil, Held},
		{"shared touches", `"a/**", "go.sum"`, `"b/**", "go.sum"`, nil, false, []string{"go.sum"}, Ready},
		{"not shared", `"a/**", "go.sum"`, `"b/**", "go.sum"`, nil, false, nil, Held},
		{"shared changed file", `"**"`, `"b/**"`, []string{"go.sum"}, true, []string{"go.sum"}, Ready},
		{"shared by a wider glob", `"x/deep/go.sum"`, `"**"`, nil, false, []string{"**/go.sum"}, Ready},
		{"shared by the name of its folder", `"locks/*.txt"`, `"**"`, nil, false, []string{"locks"}, Ready},
		{"shared by all files of its folder", `"locks/*.txt"`, `"**"`, nil, false, []string{"locks/**"}, Ready},
		{"shared by a parent folder", `"locks/x/*.txt"`, `"**"`, nil, false, []string{"locks/**"}, Ready},
		{"shared by the kind of file", `"yarn.lock"`, `"**"`, nil, false, []string{"*.lock"}, Ready},
		{"everything is shared", `"a/*"`, `"**"`, nil, false, []string{"**"}, Ready},
		{"shared by the files of several folders", `"a/bc/d"`, `"**"`, nil, false, []string{"a/b*/**"}, Ready},
		{"the task in progress has only shared touches", `"**"`, `"locks/*.txt"`, nil, false, []string{"locks/**"}, Ready},
		{"wider than the shared folder", `"lo*/a"`, `"lo/a"`, nil, false, []string{"locks/**"}, Held},
		{"a wildcard is not matched as a name", `"a/*"`, `"a/bb"`, nil, false, []string{"a/?"}, Held},
		{"deeper than the shared file", `"x/**/y/z"`, `"x/a/y/z"`, nil, false, []string{"x/**/y"}, Held},
		{"a shared star does not cover a folder", `"internal"`, `"internal/a"`, nil, false, []string{"*"}, Held},
		{"a shared class does not cover a folder", `"a/x"`, `"a/x/y"`, nil, false, []string{"a/[a-z]*"}, Held},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := NewGraph([]Folder{valid("new", ``, tc.touches), valid("old", ``, tc.holderTouches)}, nil)
			live := Live{Shared: tc.shared, Running: []Running{{ID: "old", Changed: tc.changed, WaitsForPerson: tc.waitsForPerson}}}
			if e := entry(t, g, live, "new"); e.View != tc.want {
				t.Errorf("view = %s (%s), want %s", e.View, e.Reason, tc.want)
			}
		})
	}
}

func TestFootprintWithoutAFolder(t *testing.T) {
	g := NewGraph([]Folder{valid("new", ``, `"a/**"`)}, nil)
	live := Live{Running: []Running{{ID: "gone", Changed: []string{"a/x"}}}}
	if e := entry(t, g, live, "new"); e.View != Held || !strings.Contains(e.Reason, `gone: "a/**" and the changed file "a/x"`) {
		t.Errorf("entry = %+v, want held by gone", e)
	}
}

// A branch without a commit in common with trunk may have changed any file.
func TestFootprintOfAnUnknownBranch(t *testing.T) {
	g := NewGraph([]Folder{valid("live", ``, `"b/**"`), valid("new", ``, `"a/**"`)}, nil)
	for _, waits := range []bool{false, true} {
		live := Live{Running: []Running{{ID: "live", Unknown: true, WaitsForPerson: waits}}}
		if e := entry(t, g, live, "new"); e.View != Held {
			t.Errorf("waits for a person %v: view = %s (%s), want held", waits, e.View, e.Reason)
		}
	}
}

// The file of a running task can be damaged on trunk while the task works.
func TestFootprintOfARunningTaskWithAnInvalidFile(t *testing.T) {
	for _, tc := range []struct {
		name, toml string
		waits      bool
		want       View
	}{
		{"wrong syntax", "title =", false, Held},
		{"touches of a wrong type", "title = \"T\"\ntouches = 3" + acceptOne, false, Held},
		{"touches in another case", "title = \"T\"\nTouches = [\"b/**\"]" + acceptOne, false, Held},
		{"no touches", "title = \"T\"" + acceptOne, false, Held},
		{"a glob that is refused", "title = \"T\"\ntouches = [\"b/**\", \"!a\"]" + acceptOne, false, Held},
		{"a refused glob beside a wrong type", "title = 3\ntouches = [\" a/**\"]" + acceptOne, false, Held},
		{"wrong syntax while it waits for a person", "title =", true, Ready},
		{"a problem elsewhere, sweep", "title = \"\"\ntouches = [\"**\"]" + acceptOne, false, Held},
		{"a wrong type elsewhere, sweep", "title = 3\ntouches = [\"**\"]" + acceptOne, false, Held},
		{"a problem elsewhere, other files", "title = \"\"\ntouches = [\"b/**\"]" + acceptOne, false, Ready},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := NewGraph([]Folder{openFolder("live", tc.toml), valid("new", ``, `"a/**"`)}, nil)
			live := Live{Running: []Running{{ID: "live", Changed: []string{"b/x"}, WaitsForPerson: tc.waits}}}
			if got := entry(t, g, live, "live").View; got != Invalid {
				t.Errorf("the running task is %s, want invalid", got)
			}
			if e := entry(t, g, live, "new"); e.View != tc.want {
				t.Errorf("view = %s (%s), want %s", e.View, e.Reason, tc.want)
			}
		})
	}
}

func TestReservation(t *testing.T) {
	sweep := func(id string) Folder { return valid(id, ``, `"**"`) }
	for _, tc := range []struct {
		name    string
		folders []Folder
		running []Running
		want    []string
	}{
		{"a sweep is not starved",
			[]Folder{sweep("a-sweep"), valid("live", ``, `"x"`), valid("later", ``, `"y"`)},
			[]Running{{ID: "live"}},
			[]string{"a-sweep held", "later held", "live in progress"}},
		{"a task that cannot start reserves nothing",
			[]Folder{stubFolder("a-stub", `title = "T"`), sweep("b-sweep"), valid("live", ``, `"x"`), valid("later", ``, `"y"`)},
			[]Running{{ID: "live"}},
			[]string{"a-stub stub", "b-sweep held", "later held", "live in progress"}},
		{"a later task that does not collide may start",
			[]Folder{valid("a-first", ``, `"x/**"`), valid("live", ``, `"x/1"`), valid("later", ``, `"x/2"`), valid("other", ``, `"y"`)},
			[]Running{{ID: "live"}},
			[]string{"a-first held", "later held", "live in progress", "other ready"}},
		{"only the first task in the order reserves",
			[]Folder{valid("a-first", ``, `"y"`), sweep("b-sweep"), valid("live", ``, `"x"`), valid("later", ``, `"z"`)},
			[]Running{{ID: "live"}},
			[]string{"a-first ready", "b-sweep held", "later ready", "live in progress"}},
		{"a holder that waits for a person ends the reservation",
			[]Folder{sweep("a-sweep"), valid("live", ``, `"x"`), valid("later", ``, `"y"`)},
			[]Running{{ID: "live", Changed: []string{"x"}, WaitsForPerson: true}},
			[]string{"a-sweep held", "later ready", "live in progress"}},
		{"one of two holders waits for a person",
			[]Folder{sweep("a-sweep"), valid("live", ``, `"x"`), valid("live-2", ``, `"w"`), valid("later", ``, `"y"`)},
			[]Running{{ID: "live", Changed: []string{"x"}, WaitsForPerson: true}, {ID: "live-2"}},
			[]string{"a-sweep held", "later ready", "live in progress", "live-2 in progress"}},
		{"a blocked sweep covers only its changed files",
			[]Folder{sweep("a-sweep"), valid("free", ``, `"y"`), valid("hit", ``, `"x/**"`)},
			[]Running{{ID: "a-sweep", Changed: []string{"x/1"}, WaitsForPerson: true}},
			[]string{"a-sweep in progress", "free ready", "hit held"}},
		{"a running sweep runs alone",
			[]Folder{sweep("a-sweep"), valid("b", ``, `"y"`)},
			[]Running{{ID: "a-sweep"}},
			[]string{"a-sweep in progress", "b held"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wantViews(t, NewGraph(tc.folders, nil), Live{Running: tc.running}, tc.want...)
		})
	}
}

func TestReservationLeavesOutSharedFiles(t *testing.T) {
	for _, tc := range []struct{ name, first, later string }{
		{"in the task that reserves", `"x/1", "locks/a"`, `"locks/**"`},
		{"in the later task", `"**"`, `"locks/a"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := NewGraph([]Folder{valid("a-first", ``, tc.first), valid("later", ``, tc.later), valid("live", ``, `"x/**"`)}, nil)
			live := Live{Shared: []string{"locks/a"}, Running: []Running{{ID: "live"}}}
			wantViews(t, g, live, "a-first held", "later ready", "live in progress")
		})
	}
}

func TestReservationNamesTheFirstTask(t *testing.T) {
	g := NewGraph([]Folder{valid("a-sweep", ``, `"**"`), valid("live", ``, `"x"`), valid("later", ``, `"y"`)}, nil)
	e := entry(t, g, Live{Running: []Running{{ID: "live"}}}, "later")
	if !slices.Equal(e.Holders, []string{"a-sweep"}) || !strings.Contains(e.Reason, "a-sweep goes first") {
		t.Errorf("entry = %+v, want it held for a-sweep", e)
	}
}

// Two ready tasks can collide with each other. The caller starts one, and the
// next call shows the other as held.
func TestStartingOneHoldsTheOther(t *testing.T) {
	g := NewGraph([]Folder{valid("a", ``, `"x/**"`), valid("b", ``, `"x/**"`)}, nil)
	wantViews(t, g, Live{}, "a ready", "b ready")
	wantViews(t, g, Live{Running: []Running{{ID: "a"}}}, "a in progress", "b held")
}

func TestCollisions(t *testing.T) {
	g := NewGraph([]Folder{
		valid("new", ``, `"a/**", "go.sum"`),
		valid("planned", ``, `"a/x/**"`),
		stubFolder("stub", "title = \"T\"\ntouches = [\"a/y/**\"]"),
		valid("shared-only", ``, `"go.sum"`),
		valid("far", ``, `"b/**"`),
		valid("root-files", ``, `"*.sum"`),
		valid("live", ``, `"c/**"`),
	}, nil)
	live := Live{
		Shared:  []string{"go.sum"},
		Running: []Running{{ID: "live", Changed: []string{"a/y"}}, {ID: "gone", Changed: []string{"a/z"}}},
	}
	want := []Collision{
		{"gone", `"a/**" and the changed file "a/z"`},
		{"live", `"a/**" and the changed file "a/y"`},
		{"planned", `"a/**" and "a/x/**"`},
		{"root-files", `"a/**" and "*.sum"`},
		{"stub", `"a/**" and "a/y/**"`},
	}
	if got := g.Collisions("new", live); !slices.Equal(got, want) {
		t.Errorf("collisions = %q, want %q", got, want)
	}
	if got := g.Collisions("shared-only", Live{Shared: live.Shared, Running: []Running{{ID: "gone", Changed: []string{"a/z"}}}}); got != nil {
		t.Errorf("collisions of a task with only shared touches = %q", got)
	}
	if got := g.Collisions("none", live); got != nil {
		t.Errorf("collisions of an unknown id = %q", got)
	}
}

// A changed spec of a running task is checked with its touches, also while the
// task waits for a person and holds only its changed files.
func TestCollisionsOfARunningTask(t *testing.T) {
	g := NewGraph([]Folder{valid("a", ``, `"x/**"`), valid("b", ``, `"x/**"`)}, nil)
	want := []Collision{{"b", `"x/**" and "x/**"`}}
	for _, waits := range []bool{false, true} {
		live := Live{Running: []Running{{ID: "a", WaitsForPerson: waits}}}
		if got := g.Collisions("a", live); !slices.Equal(got, want) {
			t.Errorf("waits for a person %v: collisions = %q, want %q", waits, got, want)
		}
	}
}

// benchmarkInput is a repository with 500 open and 5,000 closed tasks. Four
// tasks run, each with 500 changed files that no other task touches, so every
// comparison runs to its end.
func benchmarkInput(needs func(i int) string) ([]Folder, []ClosedFile, Live) {
	var folders []Folder
	for i := range 500 {
		touches := fmt.Sprintf(`"internal/p%d/**", "cmd/p%d/**", "docs/p%d.md"`, i, i, i)
		folders = append(folders, valid(fmt.Sprintf("task-%d", i), needs(i), touches))
	}
	var closed []ClosedFile
	for i := range 5000 {
		closed = append(closed, closedAs(fmt.Sprintf("old-%d", i), Done))
	}
	live := Live{Shared: []string{"go.sum"}}
	for i := range 4 {
		r := Running{ID: fmt.Sprintf("task-%d", i)}
		for f := range 500 {
			r.Changed = append(r.Changed, fmt.Sprintf("internal/p%d/dir/file-%d.go", i, f))
		}
		live.Running = append(live.Running, r)
	}
	return folders, closed, live
}

func BenchmarkGraph500(b *testing.B) {
	need := func(ids ...int) string {
		var out []string
		for _, id := range ids {
			if id >= 0 {
				out = append(out, fmt.Sprintf(`"task-%d"`, id))
			}
		}
		return strings.Join(out, ", ")
	}
	for _, shape := range []struct {
		name  string
		needs func(i int) string
	}{
		{"flat", func(int) string { return `"old-1", "old-2"` }},
		{"layers", func(i int) string { return need(i-20, i-21, i-25) }},
		{"chain", func(i int) string { return need(i-1, i-2, i-3) }},
	} {
		b.Run(shape.name, func(b *testing.B) {
			folders, closed, live := benchmarkInput(shape.needs)
			b.ReportAllocs()
			for b.Loop() {
				if got := len(NewGraph(folders, closed).Views(live)); got != 500 {
					b.Fatalf("%d entries, want 500", got)
				}
			}
		})
	}
}

func TestWrongTypeGivesTheSameGraphEachTime(t *testing.T) {
	folders := []Folder{
		openFolder("z-bad", "title = \"T\"\nneeds = [\"root\"]\nprofile = 3\n"),
		openFolder("sweep", "title = \"T\"\ntouches = [\"live/**\"]\nprofile = 3\n"),
		valid("a", ``, `"a"`),
		valid("root", ``, `"root"`),
		valid("y", ``, `"live/y"`),
	}
	live := Live{Running: []Running{{ID: "sweep"}}}
	for range 100 {
		wantViews(t, NewGraph(folders, nil), live, "root ready", "a ready", "sweep invalid", "y held", "z-bad invalid")
		if t.Failed() {
			return
		}
	}
}

func TestTrunkRepairUpkeepPriorityNeverHeld(t *testing.T) {
	upkeep := Folder{
		Dir:     "docs/spindle/tasks/upkeep-lint-a1b2c3d",
		TOML:    []byte("title = \"Repair broken gate lint on trunk\"\ntouches = [\"**\"]\n[[accept]]\nrule = \"Gate lint passes\"\ngate = \"lint\"\ndeliverable = true\n"),
		HasSpec: true,
		Spec:    []byte("# Upkeep: repair broken gate `lint` on trunk\n\nTrigger: `trunk-broken:lint`\nTrunk commit: `a1b2c3d`\nPriority: `trunk-repair`\n\n## Goal\nFix lint.\n"),
	}
	// Build a graph where "blocker" unblocks 3 tasks and "sweep" is already
	// running touching "**". Normally anything else would be held behind sweep,
	// and blocker would sort first by Unblocks. Trunk-repair upkeep MUST sort
	// first AND remain Ready (never Held)!
	folders := []Folder{
		valid("sweep", ``, `"**"`),
		valid("blocker", ``, `"internal/a/**"`),
		valid("dep-1", `"blocker"`, `"internal/b/**"`),
		valid("dep-2", `"blocker"`, `"internal/c/**"`),
		valid("dep-3", `"blocker"`, `"internal/d/**"`),
		upkeep,
	}
	g := NewGraph(folders, nil)
	if tk, ok := g.Task("upkeep-lint-a1b2c3d"); !ok || !tk.TrunkRepair {
		t.Fatalf("expected TrunkRepair=true on upkeep task, got %+v, ok=%t", tk, ok)
	}
	live := Live{Running: []Running{{ID: "sweep"}}}
	views := g.Views(live)
	if len(views) == 0 || views[0].ID != "upkeep-lint-a1b2c3d" || views[0].View != Ready {
		t.Fatalf("views[0] = %+v, want upkeep-lint-a1b2c3d Ready (highest priority and never held)", views[0])
	}
	// Non-priority ready tasks colliding with running sweep remain Held.
	for _, e := range views {
		if e.ID == "blocker" && e.View != Held {
			t.Errorf("blocker view = %s, want held behind running sweep", e.View)
		}
	}

	// M1: Priority: trunk-repair inside body section or fenced code block, or
	// missing Trigger: trunk-broken:..., must NOT set TrunkRepair.
	for name, spec := range map[string]string{
		"in body section": "# Upkeep\n\n## Details\nPriority: `trunk-repair`\nTrigger: `trunk-broken:lint`\n",
		"in code fence":   "# Upkeep\n\n```text\nTrigger: `trunk-broken:lint`\nPriority: `trunk-repair`\n```\n",
		"missing trigger": "# Upkeep\n\nPriority: `trunk-repair`\n\n## Goal\nFix.\n",
	} {
		t.Run(name, func(t *testing.T) {
			f := upkeep
			f.Spec = []byte(spec)
			parsed, _ := Parse(f)
			if parsed.TrunkRepair {
				t.Errorf("%s: TrunkRepair = true, want false", name)
			}
		})
	}
}

func TestReopenedPartOverridesStaleLandedPartsInFootprint(t *testing.T) {
	parentTOML := `title = "Design with parts"
touches = ["p1/**", "p2/**"]

[[accept]]
rule = "P1 ok"
human = "p1"
files = ["p1/**"]
deliverable = true

[[accept]]
rule = "P2 ok"
human = "p2"
files = ["p2/**"]
`
	parent := Folder{Dir: "docs/spindle/tasks/design", TOML: []byte(parentTOML), HasSpec: true, Spec: []byte("# Spec\n")}
	other := valid("other", ``, `"p1/file.txt"`)
	blob := strings.Repeat("a", 40)

	// When p1 is approved on trunk, p1 leaves design's footprint so "other" is ready.
	approvedClosed := ClosedFile{
		ID:   "design",
		Data: []byte("2027-01-08\tdesign/p1\tapproved\t" + blob + "\t" + blob + "\tDesign\n"),
	}
	gApproved := NewGraph([]Folder{parent, other}, []ClosedFile{approvedClosed})
	live := Live{Running: []Running{{ID: "design", Changed: []string{"p1/file.txt"}, LandedParts: []string{"p1"}}}}
	wantViews(t, gApproved, live, "design in progress", "other ready")

	// When p1 is later reopened on trunk, trunk overrides stale store LandedParts=["p1"]
	// so p1 re-enters design's footprint and "other" is held again.
	reopenedClosed := ClosedFile{
		ID: "design",
		Data: []byte(
			"2027-01-08\tdesign/p1\tapproved\t" + blob + "\t" + blob + "\tDesign\n" +
				"2027-01-09\tdesign/p1\treopened\t" + blob + "\t" + blob + "\tfix p1\n" +
				"2027-01-09\tdesign\treopened\t" + blob + "\t" + blob + "\tfix p1\n",
		),
	}
	gReopened := NewGraph([]Folder{parent, other}, []ClosedFile{reopenedClosed})
	wantViews(t, gReopened, live, "design in progress", "other held")
}
