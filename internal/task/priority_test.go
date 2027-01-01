package task

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func TestParsePriority(t *testing.T) {
	base := "title = \"Demo\"\ntouches = [\"a.txt\"]\n[[accept]]\nrule = \"ok\"\ncheck = \"true\"\ndeliverable = true\n"

	for _, tc := range []struct {
		name      string
		extra     string
		wantPrio  Priority
		wantProbs []string
	}{
		{"omitted", "", PriorityNormal, nil},
		{"normal normalized to empty", "priority = \"normal\"\n", PriorityNormal, nil},
		{"high", "priority = \"high\"\n", PriorityHigh, nil},
		{"urgent", "priority = \"urgent\"\n", PriorityUrgent, nil},
		{"empty string refused", "priority = \"\"\n", PriorityNormal, []string{`priority: "" is not a valid priority; must be "normal", "high", or "urgent"`}},
		{"unknown value refused", "priority = \"critical\"\n", PriorityNormal, []string{`priority: "critical" is not a valid priority; must be "normal", "high", or "urgent"`}},
		{"uppercase refused", "priority = \"HIGH\"\n", PriorityNormal, []string{`priority: "HIGH" is not a valid priority; must be "normal", "high", or "urgent"`}},
		{"wrong type refused", "priority = 1\n", PriorityNormal, []string{`priority: is not a string`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, probs := Parse(openFolder("demo", tc.extra+base))
			wantProblems(t, probs, tc.wantProbs...)
			if len(tc.wantProbs) == 0 && got.Priority != tc.wantPrio {
				t.Errorf("Priority = %q, want %q", got.Priority, tc.wantPrio)
			}
		})
	}

	if p, err := ParsePriority("normal"); err != nil || p != PriorityNormal {
		t.Errorf("ParsePriority(normal) = %q, %v", p, err)
	}
	if p, err := ParsePriority("high"); err != nil || p != PriorityHigh {
		t.Errorf("ParsePriority(high) = %q, %v", p, err)
	}
	if p, err := ParsePriority("urgent"); err != nil || p != PriorityUrgent {
		t.Errorf("ParsePriority(urgent) = %q, %v", p, err)
	}
	if _, err := ParsePriority("p0"); err == nil || !strings.Contains(err.Error(), `must be "normal", "high", or "urgent"`) {
		t.Errorf("ParsePriority(p0) = %v, want clear error", err)
	}
}

func TestEqualIgnoringPriority(t *testing.T) {
	base := "title = \"Demo\"\ntouches = [\"a.txt\"]\n[[accept]]\nrule = \"ok\"\ncheck = \"true\"\ndeliverable = true\n"
	a, _ := Parse(openFolder("demo", base))
	b, _ := Parse(openFolder("demo", "priority = \"high\"\n"+base))
	c, _ := Parse(openFolder("demo", "priority = \"urgent\"\n"+base))
	d, _ := Parse(openFolder("demo", strings.Replace(base, "a.txt", "b.txt", 1)))

	if !a.EqualIgnoringPriority(b) || !b.EqualIgnoringPriority(c) {
		t.Errorf("tasks differing only in priority should be equal ignoring priority")
	}
	if a.EqualIgnoringPriority(d) {
		t.Errorf("tasks differing in touches should NOT be equal ignoring priority")
	}
}

func prioFolder(id, glob string, prio Priority, needs ...string) Folder {
	var buf strings.Builder
	buf.WriteString("title = \"Title\"\n")
	if len(needs) > 0 {
		quoted := make([]string, len(needs))
		for i, n := range needs {
			quoted[i] = `"` + n + `"`
		}
		buf.WriteString("needs = [" + strings.Join(quoted, ", ") + "]\n")
	}
	buf.WriteString("touches = [\"" + glob + "\"]\n")
	if prio != PriorityNormal {
		buf.WriteString("priority = \"" + string(prio) + "\"\n")
	}
	buf.WriteString("[[accept]]\nrule = \"r\"\ncheck = \"c\"\ndeliverable = true\n")
	return openFolder(id, buf.String())
}

func entryIDs(entries []Entry) []string {
	out := make([]string, len(entries))
	for i, e := range entries {
		out[i] = e.ID
	}
	return out
}

func TestViewsPriorityTiersAndUrgentHolds(t *testing.T) {
	upkeepSpec := "# Repair lint\n\nTrigger: `trunk-broken:lint`\nPriority: `trunk-repair`\n\n## Decisions\n\n- Fix lint.\n"
	upkeep := Folder{
		Dir:     "docs/spindle/tasks/upkeep-lint-1234567",
		TOML:    []byte("title = \"Fix lint\"\ntouches = [\"shared/**\"]\n[[accept]]\nrule = \"r\"\ncheck = \"c\"\ndeliverable = true\n"),
		HasSpec: true,
		Spec:    []byte(upkeepSpec),
	}
	g := NewGraph([]Folder{
		prioFolder("z-normal", "z.txt", PriorityNormal),
		prioFolder("m-high", "m.txt", PriorityHigh),
		prioFolder("a-urgent", "shared/a.txt", PriorityUrgent),
		prioFolder("b-collides", "shared/a.txt", PriorityNormal),
		prioFolder("running-shared", "shared/a.txt", PriorityNormal),
		upkeep,
	}, nil)

	// 1. Without running-shared active: TrunkRepair > urgent > high > normal.
	got := g.Views(Live{})
	wantOrder := []string{"upkeep-lint-1234567", "a-urgent", "m-high", "b-collides", "running-shared", "z-normal"}
	if ids := entryIDs(got); !slices.Equal(ids, wantOrder) {
		t.Fatalf("order = %v, want %v", ids, wantOrder)
	}
	if got[1].Priority != PriorityUrgent || got[2].Priority != PriorityHigh || got[3].Priority != PriorityNormal {
		t.Errorf("priorities not populated: %+v", got[:4])
	}

	// 2. With running-shared active on shared/a.txt:
	//    - TrunkRepair still Ready (never held)
	//    - a-urgent is Held by running-shared AND reserves shared/a.txt
	//    - b-collides is Held by running-shared too
	//    - m-high is Ready (disjoint)
	got = g.Views(Live{Running: []Running{{ID: "running-shared"}}})
	byID := map[string]Entry{}
	for _, e := range got {
		byID[e.ID] = e
	}
	if byID["upkeep-lint-1234567"].View != Ready {
		t.Errorf("TrunkRepair view = %s, want ready", byID["upkeep-lint-1234567"].View)
	}
	if byID["a-urgent"].View != Held {
		t.Errorf("a-urgent view = %s, want held when colliding with running task", byID["a-urgent"].View)
	}
	if byID["m-high"].View != Ready {
		t.Errorf("m-high view = %s, want ready", byID["m-high"].View)
	}

	// 3. Urgent reserves its files first when held by a running task on one of its globs.
	gRes := NewGraph([]Folder{
		prioFolder("running-a", "a.txt", PriorityNormal),
		{
			Dir:     "docs/spindle/tasks/urg-ab",
			TOML:    []byte("title = \"Urgent AB\"\npriority = \"urgent\"\ntouches = [\"a.txt\", \"b.txt\"]\n[[accept]]\nrule = \"r\"\ncheck = \"c\"\ndeliverable = true\n"),
			HasSpec: true,
			Spec:    []byte("# Spec\n"),
		},
		prioFolder("norm-b", "b.txt", PriorityNormal),
	}, nil)
	resViews := gRes.Views(Live{Running: []Running{{ID: "running-a"}}})
	resByID := map[string]Entry{}
	for _, e := range resViews {
		resByID[e.ID] = e
	}
	if resByID["urg-ab"].View != Held {
		t.Fatalf("urg-ab view = %s, want held", resByID["urg-ab"].View)
	}
	if resByID["norm-b"].View != Held || !slices.Equal(resByID["norm-b"].Holders, []string{"urg-ab"}) {
		t.Errorf("norm-b = %+v, want held by urg-ab reservation", resByID["norm-b"])
	}
}

func TestViewsAgingBeatsFreshHigh(t *testing.T) {
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	g := NewGraph([]Folder{
		prioFolder("old-normal", "a.txt", PriorityNormal),
		prioFolder("fresh-high", "b.txt", PriorityHigh),
		prioFolder("dep-of-high", "c.txt", PriorityNormal, "fresh-high"),
		prioFolder("fresh-normal", "d.txt", PriorityNormal),
	}, nil)

	// After 30m (1 aging window): old-normal reaches score 1 (aged=true),
	// tying fresh-high (score 1, aged=false). fresh-high has Unblocks=1 > 0,
	// so fresh-high still leads at exactly 1 window.
	live1 := Live{
		Now: now,
		Meta: map[string]TaskMeta{
			"old-normal":   {Author: "alice@example.com", QueuedAt: now.Add(-30 * time.Minute)},
			"fresh-high":   {Author: "bob@example.com", QueuedAt: now.Add(-1 * time.Minute)},
			"fresh-normal": {Author: "carol@example.com", QueuedAt: now.Add(-1 * time.Minute)},
		},
		Schedule: SchedulePolicy{AgingWindow: 30 * time.Minute, FairShare: true},
	}
	v1 := g.Views(live1)
	if v1[0].ID != "fresh-high" || v1[1].ID != "old-normal" || !v1[1].Aged || v1[1].EffectiveScore != 1 {
		t.Errorf("at 1 window: got %+v", v1[:3])
	}

	// After 60m (2 aging windows): old-normal reaches score 2, strictly beating
	// fresh-high (score 1) even though fresh-high unblocks a dependent!
	live2 := live1
	live2.Meta = map[string]TaskMeta{
		"old-normal":   {Author: "alice@example.com", QueuedAt: now.Add(-60 * time.Minute)},
		"fresh-high":   {Author: "bob@example.com", QueuedAt: now.Add(-1 * time.Minute)},
		"fresh-normal": {Author: "carol@example.com", QueuedAt: now.Add(-1 * time.Minute)},
	}
	v2 := g.Views(live2)
	if v2[0].ID != "old-normal" || !v2[0].Aged || v2[0].EffectiveScore != 2 {
		t.Errorf("at 2 windows: first = %+v, want old-normal aged score 2", v2[0])
	}
	if v2[1].ID != "fresh-high" || v2[1].Aged || v2[1].EffectiveScore != 1 {
		t.Errorf("at 2 windows: second = %+v, want fresh-high score 1", v2[1])
	}

	// AgingWindow == 0 disables aging completely.
	liveOff := live2
	liveOff.Schedule.AgingWindow = 0
	vOff := g.Views(liveOff)
	if vOff[0].ID != "fresh-high" || vOff[1].Aged {
		t.Errorf("with AgingWindow=0: got %+v", vOff[:2])
	}
}

func TestViewsFairShareRoundRobinAndActiveSlots(t *testing.T) {
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)

	// 1. Round-robin interleaving across authors: Alice has a1, a2, a3; Bob has b1, b2.
	// Without fair-share (by ID asc): a1, a2, a3, b1, b2.
	// With fair-share: a1, b1, a2, b2, a3.
	g := NewGraph([]Folder{
		prioFolder("a1", "a1.txt", PriorityNormal),
		prioFolder("a2", "a2.txt", PriorityNormal),
		prioFolder("a3", "a3.txt", PriorityNormal),
		prioFolder("b1", "b1.txt", PriorityNormal),
		prioFolder("b2", "b2.txt", PriorityNormal),
	}, nil)
	meta := map[string]TaskMeta{
		"a1": {Author: "alice@example.com", QueuedAt: now},
		"a2": {Author: "alice@example.com", QueuedAt: now},
		"a3": {Author: "alice@example.com", QueuedAt: now},
		"b1": {Author: "bob@example.com", QueuedAt: now},
		"b2": {Author: "bob@example.com", QueuedAt: now},
	}

	rr := g.Views(Live{Now: now, Meta: meta, Schedule: SchedulePolicy{FairShare: true}})
	if got, want := entryIDs(rr), []string{"a1", "b1", "a2", "b2", "a3"}; !slices.Equal(got, want) {
		t.Errorf("round-robin = %v, want %v", got, want)
	}

	noFS := g.Views(Live{Now: now, Meta: meta, Schedule: SchedulePolicy{FairShare: false}})
	if got, want := entryIDs(noFS), []string{"a1", "a2", "a3", "b1", "b2"}; !slices.Equal(got, want) {
		t.Errorf("fair_share=false = %v, want %v", got, want)
	}

	// 2. Active-slot fairness: Alice already has a1 running (!WaitsForPerson).
	// Remaining ready tasks: a2 (alice, rank=1+0=1), a3 (alice, rank=1+1=2),
	// b1 (bob, rank=0+0=0), b2 (bob, rank=0+1=1).
	// Ready order must pick b1 first, then a2/b2 (rank 1, tie by ID -> a2 then b2), then a3.
	active := g.Views(Live{
		Running:  []Running{{ID: "a1"}},
		Now:      now,
		Meta:     meta,
		Schedule: SchedulePolicy{FairShare: true},
	})
	var readyIDs []string
	for _, e := range active {
		if e.View == Ready {
			readyIDs = append(readyIDs, e.ID)
		}
	}
	if want := []string{"b1", "a2", "b2", "a3"}; !slices.Equal(readyIDs, want) {
		t.Errorf("with alice a1 running: ready = %v, want %v", readyIDs, want)
	}

	// 3. Human-blocked running task (WaitsForPerson: true) does NOT count against Alice's active slots!
	blockedActive := g.Views(Live{
		Running:  []Running{{ID: "a1", WaitsForPerson: true}},
		Now:      now,
		Meta:     meta,
		Schedule: SchedulePolicy{FairShare: true},
	})
	readyIDs = nil
	for _, e := range blockedActive {
		if e.View == Ready {
			readyIDs = append(readyIDs, e.ID)
		}
	}
	if want := []string{"a2", "b1", "a3", "b2"}; !slices.Equal(readyIDs, want) {
		t.Errorf("with alice a1 waiting on person: ready = %v, want %v", readyIDs, want)
	}

	// 4. Waiting/Stub tasks of Alice do NOT penalize Alice's Ready rank.
	gWithWaiting := NewGraph([]Folder{
		prioFolder("a-wait1", "w1.txt", PriorityNormal, "b1"),
		prioFolder("a-wait2", "w2.txt", PriorityNormal, "b1"),
		stubFolder("a-stub", `title = "Stub"`),
		prioFolder("a-ready", "ar.txt", PriorityNormal),
		prioFolder("b1", "b1.txt", PriorityNormal),
		prioFolder("b2", "b2.txt", PriorityNormal),
	}, nil)
	metaW := map[string]TaskMeta{
		"a-wait1": {Author: "alice@example.com", QueuedAt: now},
		"a-wait2": {Author: "alice@example.com", QueuedAt: now},
		"a-stub":  {Author: "alice@example.com", QueuedAt: now},
		"a-ready": {Author: "alice@example.com", QueuedAt: now},
		"b1":      {Author: "bob@example.com", QueuedAt: now},
		"b2":      {Author: "bob@example.com", QueuedAt: now},
	}
	wViews := gWithWaiting.Views(Live{Now: now, Meta: metaW, Schedule: SchedulePolicy{FairShare: true}})
	readyIDs = nil
	for _, e := range wViews {
		if e.View == Ready {
			readyIDs = append(readyIDs, e.ID)
		}
	}
	// b1 has Unblocks=2 so b1 (rank 0) beats a-ready (rank 0), then a-ready (rank 0) beats b2 (rank 1).
	if want := []string{"b1", "a-ready", "b2"}; !slices.Equal(readyIDs, want) {
		t.Errorf("waiting/stub should not inflate ready rank: ready = %v, want %v", readyIDs, want)
	}
}
