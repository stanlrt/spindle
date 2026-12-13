package status

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/graph"
	"github.com/stanlrt/spindle/internal/jobs"
	"github.com/stanlrt/spindle/internal/state"
	"github.com/stanlrt/spindle/internal/workspace"
)

func activeSnap(alert *Alert) Snapshot {
	return Snapshot{Schema: Schema, Run: "20261214-000000-x", Active: true, Phase: "gates",
		Alert: alert, Running: []string{}, Next: []string{}}
}

func TestPatchSetsIdleWithoutPass(t *testing.T) {
	root := t.TempDir()
	if err := Write(root, activeSnap(nil)); err != nil {
		t.Fatal(err)
	}
	a := &Alert{Kind: graph.AlertIdle, Step: "gate/check", Reason: "job j1 idle since 10:00: no CPU or output"}
	if err := PatchJobAlert(root, "20261214-000000-x", "gate/check", a); err != nil {
		t.Fatal(err)
	}
	s, err := Read(root)
	if err != nil || s.Alert == nil || *s.Alert != *a {
		t.Fatalf("alert = %+v, err %v", s.Alert, err)
	}
	before, _ := os.Stat(StatusPathForTest(root))
	time.Sleep(10 * time.Millisecond)
	if err := PatchJobAlert(root, "20261214-000000-x", "gate/check", a); err != nil {
		t.Fatal(err)
	}
	if after, _ := os.Stat(StatusPathForTest(root)); !after.ModTime().Equal(before.ModTime()) {
		t.Error("an equal alert was written again")
	}
	if err := PatchJobAlert(root, "20261214-000000-x", "gate/check", nil); err != nil {
		t.Fatal(err)
	}
	if s, _ = Read(root); s.Alert != nil {
		t.Fatalf("alert not cleared: %+v", s.Alert)
	}
}

func TestPatchKeepsNeedsYouAndOtherRuns(t *testing.T) {
	root := t.TempDir()
	needs := &Alert{Kind: graph.AlertNeedsYou, Step: "human/q", Reason: "which way?"}
	if err := Write(root, activeSnap(needs)); err != nil {
		t.Fatal(err)
	}
	idle := &Alert{Kind: graph.AlertIdle, Step: "gate/check", Reason: "r"}
	if err := PatchJobAlert(root, "20261214-000000-x", "gate/check", idle); err != nil {
		t.Fatal(err)
	}
	if s, _ := Read(root); *s.Alert != *needs {
		t.Fatalf("needs-you replaced: %+v", s.Alert)
	}
	if err := PatchJobAlert(root, "20261214-000000-x", "other/step", nil); err != nil {
		t.Fatal(err)
	}
	if s, _ := Read(root); *s.Alert != *needs {
		t.Fatalf("clear touched a non-idle alert: %+v", s.Alert)
	}
	if err := PatchJobAlert(root, "20990101-000000-y", "gate/check", idle); err != nil {
		t.Fatal(err)
	}
	if s, _ := Read(root); *s.Alert != *needs {
		t.Fatal("patch for another run changed the file")
	}
}

func TestPatchMissingFileIsNoop(t *testing.T) {
	if err := PatchJobAlert(t.TempDir(), "20261214-000000-x", "s", &Alert{Kind: graph.AlertIdle}); err != nil {
		t.Fatal(err)
	}
}

func TestOnIdleWritesGraphReason(t *testing.T) {
	root := t.TempDir()
	store, err := state.NewRun(root, &state.RunState{ID: "20261214-000000-x"})
	if err != nil {
		t.Fatal(err)
	}
	if err := Write(root, activeSnap(nil)); err != nil {
		t.Fatal(err)
	}
	j := jobs.Job{ID: "j1", Step: "gate/check", Dir: root,
		Log:  filepath.Join(store.JobsDir(), "j1.log"),
		Idle: &jobs.IdleState{Since: time.Date(2026, 12, 14, 10, 7, 0, 0, time.UTC), WaitsOn: "pid 7 (sleep) waits in hrtimer_nanosleep"}}
	oldIdle, oldAfter := jobs.OnIdle, jobs.IdleAfter
	t.Cleanup(func() { jobs.OnIdle, jobs.IdleAfter = oldIdle, oldAfter })
	InstallJobAlerts()
	jobs.OnIdle(&j)
	s, _ := Read(root)
	if s.Alert == nil || s.Alert.Kind != graph.AlertIdle || s.Alert.Reason != graph.IdleReason(j) || s.Alert.Step != "gate/check" {
		t.Fatalf("alert = %+v", s.Alert)
	}
	j.Idle = nil
	jobs.OnIdle(&j)
	if s, _ = Read(root); s.Alert != nil {
		t.Fatalf("not cleared: %+v", s.Alert)
	}
}

func StatusPathForTest(root string) string { return workspace.StatusFile(root) }
