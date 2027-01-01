package lifecycle

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/atomicfile"
	"github.com/stanlrt/spindle/internal/task"
)

func openStore(t *testing.T) *Store {
	t.Helper()
	return Open(filepath.Join(t.TempDir(), "spindle"), DefaultLimits(), func() time.Time { return t0 })
}

func mustStore(t *testing.T, s *Store, id string, c Change) Result {
	t.Helper()
	res, err := s.Apply(id, c)
	if err != nil {
		t.Fatalf("Apply(%s, %#v): %v", id, c, err)
	}
	return res
}

func dispatchTo(t *testing.T, s *Store, id string) {
	t.Helper()
	res := mustStore(t, s, id, Input{Event: EventDispatch, Ready: true, MaxTasks: 9, Harness: "h", Blobs: oldBlobs})
	if res.Dropped != "" {
		t.Fatalf("dispatch of %s: %s", id, res.Dropped)
	}
}

func readLog(t *testing.T, s *Store) []map[string]any {
	t.Helper()
	f, err := os.Open(filepath.Join(s.dir, logFile))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out []map[string]any
	for lines := bufio.NewScanner(f); lines.Scan(); {
		var line map[string]any
		if err := json.Unmarshal(lines.Bytes(), &line); err != nil {
			line = map[string]any{"broken": lines.Text()}
		}
		out = append(out, line)
	}
	return out
}

func TestStoreKeepsRecords(t *testing.T) {
	s := openStore(t)
	if r, err := s.Record("a"); err != nil || r.State != Planned {
		t.Fatalf("a task without a record: %+v, %v", r, err)
	}
	if rs, err := s.Records(); err != nil || len(rs) != 0 {
		t.Fatalf("an empty store: %+v, %v", rs, err)
	}
	dispatchTo(t, s, "a")
	launch := mustStore(t, s, "a", Input{Event: EventLaunch, MaxTasks: 9, Harness: "h"})
	if len(launch.Effects) != 1 {
		t.Errorf("asks for %+v", launch.Effects)
	}
	mustStore(t, s, "a", Begin{Launch})
	mustStore(t, s, "a", Launched{Run: 1, Nonce: "n1", Head: "c1", Lease: time.Hour})
	res := mustStore(t, s, "a", Started{Run: 1, Session: Session{"h", "s1"}})
	r, err := s.Record("a")
	if err != nil {
		t.Fatal(err)
	}
	want, _ := json.Marshal(res.Record)
	if got, _ := json.Marshal(r); string(got) != string(want) {
		t.Errorf("read back:\n%s\nwant:\n%s", got, want)
	}
	if f, err := s.Facts(); err != nil || f.Slots.Used != 1 {
		t.Errorf("slots %+v, %v", f.Slots, err)
	}
	mustStore(t, s, "a", closing("cancelled"))
	mustStore(t, s, "a", Begin{Cleanup})
	mustStore(t, s, "a", CleanedUp{Run: 2})
	if files, _ := os.ReadDir(filepath.Join(s.dir, tasksDir)); len(files) != 0 {
		t.Errorf("the record is still there: %v", files)
	}
}

// The slot of a new task depends on the other records.
func TestStoreCountsSlots(t *testing.T) {
	s := openStore(t)
	dispatchTo(t, s, "a")
	in := Input{Event: EventDispatch, Ready: true, MaxTasks: 1, Harness: "h"}
	if res := mustStore(t, s, "b", in); res.Dropped == "" {
		t.Error("two tasks share one slot")
	}
	if _, err := os.Stat(filepath.Join(s.dir, tasksDir, "b.json")); err == nil {
		t.Error("a task that was not dispatched has a record")
	}
}

func TestLog(t *testing.T) {
	s := openStore(t)
	dispatchTo(t, s, "a")
	log := filepath.Join(s.dir, logFile)
	if err := os.WriteFile(log, []byte(`{"at":"cut off`), 0o644); err != nil {
		t.Fatal(err)
	}
	mustStore(t, s, "a", Input{Event: EventLaunch, MaxTasks: 9, Harness: "h"})
	mustStore(t, s, "a", Input{Event: EventIdle})
	if _, err := s.Apply("a", Cancel{}); err == nil {
		t.Fatal("cancel closes an open task")
	}
	if _, err := s.Apply("b", Reply{Text: "x"}); err == nil {
		t.Fatal("a planned task takes a reply")
	}
	lines := readLog(t, s)
	if len(lines) != 5 || lines[0]["broken"] == nil {
		t.Fatalf("log: %v", lines)
	}
	if l := lines[1]; l["row"] != "starting/launch" || l["to"] != "starting" || l["change"] != "input" || l["effects"] == nil {
		t.Errorf("a step: %v", l)
	}
	if l := lines[2]; l["dropped"] == nil || l["row"] != nil {
		t.Errorf("an ignored event: %v", l)
	}
	if l := lines[3]; l["refused"] != "lifecycle: an open task is cancelled on trunk" {
		t.Errorf("a wrong call: %v", l)
	}
	if l := lines[4]; l["refused"] != "reply is not possible now" || l["task"] != "b" {
		t.Errorf("a refusal: %v", l)
	}
}

func TestUnreadableRecords(t *testing.T) {
	good, err := json.Marshal(launched())
	if err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{
		"newer schema":   strings.Replace(string(good), `"schema":1`, `"schema":2,"moon":true`, 1),
		"newer state":    strings.Replace(string(good), `"starting"`, `"packing"`, 1),
		"newer field":    strings.Replace(string(good), `"schema":1`, `"schema":1,"approvals":[]`, 1),
		"damaged":        string(good[:len(good)/2]),
		"another task":   strings.Replace(string(good), `"task":"a"`, `"task":"b"`, 1),
		"without schema": `{}`,
	} {
		t.Run(name, func(t *testing.T) {
			s := openStore(t)
			dispatchTo(t, s, "a")
			dispatchTo(t, s, "c")
			path := filepath.Join(s.dir, tasksDir, "a.json")
			if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
			var unreadable *UnreadableError
			for _, c := range []Change{seen(EventIdle), Reply{Text: "x"}, Cancel{}} {
				if _, err := s.Apply("a", c); !errors.As(err, &unreadable) || !strings.Contains(err.Error(), `spindle task reply a "<text>" --fresh`) {
					t.Errorf("%#v: %v", c, err)
				}
			}
			if data, _ := os.ReadFile(path); string(data) != content {
				t.Error("the record was changed")
			}
			// The others go on, and the slot of its session stays taken.
			if rs, err := s.Records(); !errors.As(err, &unreadable) || len(rs) != 1 {
				t.Errorf("records %+v, %v", rs, err)
			}
			if f, err := s.Facts(); err != nil || f.Slots.Used != 2 {
				t.Errorf("slots %+v, %v", f.Slots, err)
			}
			res := mustStore(t, s, "a", Reply{Text: "go on", Fresh: true})
			if wantState(t, res.Record, Starting); texts(res.Record.Undelivered()) != "reply:go on" || res.Record.effect(Withdraw) < 0 {
				t.Errorf("starts over as %+v", res.Record)
			}
			if data, _ := os.ReadFile(path + brokenExt); string(data) != content {
				t.Error("the old record is lost")
			}
		})
	}
}

// Each record that a reply replaces is kept, and the reply names the file.
func TestStartOverKeepsEveryRecord(t *testing.T) {
	s := openStore(t)
	dir := filepath.Join(s.dir, tasksDir)
	dispatchTo(t, s, "a")
	damage := func(content string) {
		if err := os.WriteFile(filepath.Join(dir, "a.json"), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	fresh := Reply{Text: "go on", Fresh: true}
	kept := map[string]string{}
	for _, content := range []string{"{first", "{second", "{third", "{second"} {
		damage(content)
		res := mustStore(t, s, "a", fresh)
		if data, err := os.ReadFile(res.SetAside); err != nil || string(data) != content {
			t.Errorf("%s: the reply names %q: %s, %v", content, res.SetAside, data, err)
		}
		kept[res.SetAside] = content
	}
	// The last one had a copy already, as after an interrupted start.
	if len(kept) != 3 {
		t.Errorf("kept %v", kept)
	}
	for path, content := range kept {
		if data, _ := os.ReadFile(path); string(data) != content {
			t.Errorf("%s was overwritten with %s", path, data)
		}
	}
	if rs, err := s.Records(); err != nil || len(rs) != 1 {
		t.Errorf("a copy counts as a record: %+v, %v", rs, err)
	}
	if res := mustStore(t, s, "a", fresh); res.SetAside != "" {
		t.Errorf("a good record was set aside: %s", res.SetAside)
	}

	// The copies outlive the record, and the list names them.
	mustStore(t, s, "a", closing(task.Cancelled))
	run := mustStore(t, s, "a", Begin{Cleanup}).Record.Runs
	if err := os.WriteFile(filepath.Join(dir, "a.json"+brokenExt+atomicfile.TempMark+"1"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	copies, err := s.SetAside()
	if err != nil || len(copies) != 3 {
		t.Errorf("a leftover of a write counts as a copy: %+v, %v", copies, err)
	}
	if !mustStore(t, s, "a", CleanedUp{Run: run}).Remove {
		t.Fatal("the record stays")
	}
	copies, err = s.SetAside()
	if err != nil || len(copies) != 3 {
		t.Errorf("listed %+v, %v", copies, err)
	}
	for _, c := range copies {
		if c.Task != "a" || kept[c.Path] == "" {
			t.Errorf("listed %+v", c)
		}
	}
	if copies, err := openStore(t).SetAside(); err != nil || len(copies) > 0 {
		t.Errorf("an empty store lists %+v, %v", copies, err)
	}
}

// A change counts also when its line in the log is missing, and the caller
// hears of it.
func TestLogThatCannotBeWritten(t *testing.T) {
	fresh := Reply{Text: "go on", Fresh: true}
	for name, tc := range map[string]struct {
		unreadable bool
		fails      int // the first lines that are missing
		change     Change
	}{
		"a step":                      {false, 1, fresh},
		"starting over":               {true, 1, fresh},
		"starting over and its reply": {true, 2, fresh},
		"an ignored event":            {false, 1, Input{Event: EventIdle}},
	} {
		t.Run(name, func(t *testing.T) {
			s := openStore(t)
			dispatchTo(t, s, "a")
			if tc.unreadable {
				if err := os.WriteFile(filepath.Join(s.dir, tasksDir, "a.json"), []byte("{"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			s.writeLog = func(f *os.File, line []byte) error {
				if tc.fails--; tc.fails >= 0 {
					return errors.New("no space left")
				}
				return appendLine(f, line)
			}
			res, err := s.Apply("a", tc.change)
			var missing *LogError
			if !errors.As(err, &missing) || !strings.Contains(err.Error(), "no space left") {
				t.Errorf("the missing line is not reported: %v", err)
			}
			if tc.change != Change(fresh) {
				return
			}
			r, err := s.Record("a")
			if err != nil || texts(r.Undelivered()) != "reply:go on" || texts(res.Record.Undelivered()) != "reply:go on" {
				t.Errorf("the reply is lost: %+v, %v", r, err)
			}
			if (res.SetAside != "") != tc.unreadable {
				t.Errorf("set aside: %q", res.SetAside)
			}
		})
	}
	s := openStore(t)
	s.writeLog = func(*os.File, []byte) error { return errors.New("no space left") }
	var refusal *Refusal
	if _, err := s.Apply("a", Reply{Text: "x"}); !errors.As(err, &refusal) {
		t.Errorf("a refusal is hidden: %v", err)
	}
}

func TestUnreadableHarnesses(t *testing.T) {
	s := openStore(t)
	dispatchTo(t, s, "a")
	path := filepath.Join(s.dir, harnessFile)
	for _, content := range []string{`{"schema":2}`, `{`} {
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Apply("a", GiveSlotBack{}); err == nil || !strings.Contains(err.Error(), "delete the file") {
			t.Errorf("%s: %v", content, err)
		}
	}
}

func TestTaskIDsStayInTheFolder(t *testing.T) {
	s := openStore(t)
	for _, id := range []string{"", ".", "..", "../x", `a\b`, "gate/x"} {
		if _, err := s.Apply(id, GiveSlotBack{}); err == nil {
			t.Errorf("%q is accepted", id)
		}
		if _, err := s.Record(id); err == nil {
			t.Errorf("%q is read", id)
		}
	}
}

// The harnesses are written before the record. After a crash between the two,
// the same event comes again and counts once.
func TestCrashBetweenHarnessesAndRecord(t *testing.T) {
	s := openStore(t)
	put(t, s, with(building(), func(r *Record) { r.Counts.Losses = 1 }))
	write := s.write
	s.write = func(dir, name string, data []byte, perm os.FileMode) error {
		if name == "a.json" {
			return errors.New("crash")
		}
		return write(dir, name, data, perm)
	}
	if _, err := s.Apply("a", seen(EventSessionLost)); err == nil {
		t.Fatal("the crash was not noticed")
	}
	s.write = write
	if r, _ := s.Record("a"); r.State != Building {
		t.Fatalf("the record is %s", r.State)
	}
	if hs, err := s.Harnesses(); err != nil || len(hs["h"].Failures) != 1 {
		t.Fatalf("harnesses %+v, %v", hs, err)
	}
	mustStore(t, s, "a", seen(EventSessionLost))
	if hs, _ := s.Harnesses(); len(hs["h"].Failures) != 1 || hs["h"].Stopped() {
		t.Errorf("counted twice: %+v", hs)
	}
}

// The stop of a harness outlives serve, and holds back what was asked for before
// it.
func TestStopOutlivesARestart(t *testing.T) {
	s := openStore(t)
	put(t, s, with(launching(), func(r *Record) { r.Task = "a" }))
	for _, id := range []string{"x", "y"} {
		put(t, s, with(building(), func(r *Record) { r.Task, r.Counts.Losses = id, 1 }))
		mustStore(t, s, id, seen(EventSessionLost))
	}
	s = Open(s.dir, s.limits, s.now)
	if res := mustStore(t, s, "a", Begin{Launch}); res.Dropped == "" {
		t.Error("the launch goes on")
	}
	if r, err := s.Record("a"); err != nil || r.Slot || len(r.Effects) > 0 {
		t.Errorf("the launch is not taken back: %+v, %v", r, err)
	}
}

// Whatever changes about a harness reaches its file.
func TestStoreKeepsHarnesses(t *testing.T) {
	s := openStore(t)
	for _, id := range []string{"x", "y", "z"} {
		put(t, s, with(building(), func(r *Record) { r.Task, r.Counts.Losses = id, 1 }))
	}
	kept := func(what string, holds func(Harness) bool) {
		t.Helper()
		if hs, err := s.Harnesses(); err != nil || !holds(hs["h"]) {
			t.Errorf("%s is not kept: %+v, %v", what, hs["h"], err)
		}
	}
	mustStore(t, s, "x", seen(EventSessionLost))
	kept("the first failure", func(h Harness) bool { return len(h.Failures) == 1 })
	mustStore(t, s, "y", seen(EventSessionLost))
	kept("the stop", Harness.Stopped)
	mustStore(t, s, "z", seen(EventSessionLost))
	kept("a failure during the stop", func(h Harness) bool { return len(h.Failures) == 3 })
	mustStore(t, s, "x", Reply{})
	kept("a try", func(h Harness) bool { return h.allows("x") && !h.allows("y") })
	mustStore(t, s, "x", LaunchRefused{Harness: "h", Reason: "log in"})
	kept("a refusal", func(h Harness) bool { return h.Refusal.Reason == "log in" })
	mustStore(t, s, "x", LaunchAccepted{"h"})
	kept("the end of a refusal", func(h Harness) bool { return h.Refusal == Refused{} && len(h.Failures) == 3 })
}

// An unreadable record whose task is closed on trunk is set aside, keeps its
// worktree for cleanup, and no longer holds a slot.
func TestUnreadableRecordClosedOnTrunk(t *testing.T) {
	s := openStore(t)
	dir := filepath.Join(s.dir, tasksDir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "a.json"), []byte(`{"schema":99,"task":"a"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if f, err := s.Facts(); err != nil || f.Slots.Used != 1 {
		t.Fatalf("before close: slots = %+v, %v", f.Slots, err)
	}
	res := mustStore(t, s, "a", Input{Event: EventClosed, Outcome: task.Cancelled, Branch: "spindle/a", Worktree: "/wt/a"})
	if res.SetAside == "" || res.Record.State != Cancelled || res.Record.Worktree != "/wt/a" || res.Record.effect(Cleanup) < 0 {
		t.Fatalf("after close: %+v", res)
	}
	if f, err := s.Facts(); err != nil || f.Slots.Used != 0 {
		t.Errorf("after close: slots = %+v, %v; want 0", f.Slots, err)
	}
}

func put(t *testing.T, s *Store, r Record) {
	t.Helper()
	dir := filepath.Join(s.dir, tasksDir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := s.writeJSON(dir, r.Task+recordExt, r); err != nil {
		t.Fatal(err)
	}
}

// The two tests below start this test binary again as another process.
const (
	helperEnv     = "SPINDLE_LIFECYCLE_HELPER"
	helperReplies = 40
)

func helper(t *testing.T, mode string, s *Store) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperProcess$")
	cmd.Env = append(os.Environ(), helperEnv+"="+mode+":"+s.dir)
	return cmd
}

func TestHelperProcess(t *testing.T) {
	mode, dir, ok := strings.Cut(os.Getenv(helperEnv), ":")
	if !ok {
		t.Skip("runs only as a child of another test")
	}
	s := Open(dir, DefaultLimits(), time.Now)
	if mode == "kill" {
		s.write = func(dir, name string, data []byte, _ os.FileMode) error {
			// What atomicfile.Write does before its rename.
			if err := os.WriteFile(filepath.Join(dir, name+atomicfile.TempMark+"1"), data, 0o644); err != nil {
				return err
			}
			self, err := os.FindProcess(os.Getpid())
			if err != nil {
				return err
			}
			if err := self.Kill(); err != nil {
				return err
			}
			select {}
		}
		_, err := s.Apply("a", Reply{Text: "from the killed one"})
		t.Fatalf("still alive: %v", err)
	}
	for i := range helperReplies {
		if _, err := s.Apply("a", Reply{Text: fmt.Sprintf("%s %d", mode, i)}); err != nil {
			t.Fatal(err)
		}
	}
}

// Two processes step the same record at once. No step is lost.
func TestTwoProcesses(t *testing.T) {
	s := openStore(t)
	put(t, s, building())
	var cmds []*exec.Cmd
	for _, name := range []string{"one", "two"} {
		cmd := helper(t, name, s)
		var out strings.Builder
		cmd.Stdout, cmd.Stderr = &out, &out
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if t.Failed() {
				t.Logf("%s: %s", name, out.String())
			}
		})
		cmds = append(cmds, cmd)
	}
	for _, cmd := range cmds {
		if err := cmd.Wait(); err != nil {
			t.Error(err)
		}
	}
	r, err := s.Record("a")
	if err != nil {
		t.Fatal(err)
	}
	next := map[string]int{}
	for _, m := range r.Corrections {
		var name string
		var n int
		if _, err := fmt.Sscanf(m.Text, "%s %d", &name, &n); err != nil {
			t.Fatal(err)
		}
		if n != next[name] {
			t.Errorf("%s: reply %d came where %d was due", name, n, next[name])
		}
		next[name] = n + 1
	}
	if next["one"] != helperReplies || next["two"] != helperReplies {
		t.Errorf("kept replies: %v, want %d of each", next, helperReplies)
	}
	if lines := readLog(t, s); len(lines) != 2*helperReplies {
		t.Errorf("the log has %d lines, want %d", len(lines), 2*helperReplies)
	}
}

// A process is killed after it wrote the new record and before it renamed it.
// Its line is in the log, and the number of the step shows that it is void.
func TestKillBeforeRename(t *testing.T) {
	s := openStore(t)
	put(t, s, building())
	if out, err := helper(t, "kill", s).CombinedOutput(); err == nil || strings.Contains(string(out), "still alive") {
		t.Fatalf("the helper was not killed: %v\n%s", err, out)
	}
	left, err := filepath.Glob(filepath.Join(s.dir, tasksDir, "*"+atomicfile.TempMark+"*"))
	if err != nil || len(left) != 1 {
		t.Fatalf("no half-done write to test with: %v, %v", left, err)
	}
	if rs, err := s.Records(); err != nil || len(rs) != 1 || len(rs[0].Corrections) != 0 {
		t.Fatalf("the old record is not intact: %+v, %v", rs, err)
	}
	res := mustStore(t, s, "a", Reply{Text: "again"}) // the lock is free
	if texts(res.Record.Corrections) != "reply:again" {
		t.Errorf("corrections: %s", texts(res.Record.Corrections))
	}
	if left, _ := filepath.Glob(filepath.Join(s.dir, tasksDir, "*"+atomicfile.TempMark+"*")); len(left) > 0 {
		t.Errorf("leftovers: %v", left)
	}
	mustStore(t, s, "a", Input{Event: EventInputGiven}) // does not touch the record
	mustStore(t, s, "a", Reply{Text: "more"})
	var log []string
	for _, l := range readLog(t, s) {
		with, _ := l["with"].(map[string]any)
		log = append(log, fmt.Sprint(l["step"], " ", with["text"]))
	}
	if want := []string{"1 from the killed one", "1 again", "<nil> <nil>", "2 more"}; !slices.Equal(log, want) {
		t.Errorf("log: %q, want %q", log, want)
	}
	if r, err := s.Record("a"); err != nil || r.Step != 2 {
		t.Errorf("the record is at step %d, %v", r.Step, err)
	}
}

// Sweep must only remove Store-owned temp files (harness.json.tmp-* and
// tasks/*.tmp-*), never sibling temp files written under other locks such as
// upkeep.json.tmp-*.
func TestSweepPreservesForeignTempFiles(t *testing.T) {
	s := openStore(t)
	put(t, s, building())

	foreignTmp := filepath.Join(s.dir, "upkeep.json"+atomicfile.TempMark+"12345")
	harnessTmp := filepath.Join(s.dir, harnessFile+atomicfile.TempMark+"67890")
	taskTmp := filepath.Join(s.dir, tasksDir, "a.json"+atomicfile.TempMark+"99999")
	for _, p := range []string{foreignTmp, harnessTmp, taskTmp} {
		if err := os.WriteFile(p, []byte("tmp"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	mustStore(t, s, "a", Reply{Text: "trigger sweep"})

	if _, err := os.Stat(foreignTmp); err != nil {
		t.Errorf("sweep deleted foreign temp file %s: %v", foreignTmp, err)
	}
	for _, p := range []string{harnessTmp, taskTmp} {
		if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("sweep did not remove store temp file %s (err=%v)", p, err)
		}
	}
}
