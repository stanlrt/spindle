package graph

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestFixWavesActions(t *testing.T) {
	if got, want := FixWavesActions(false), []string{"wave", "stop"}; !reflect.DeepEqual(got, want) {
		t.Errorf("FixWavesActions(false) = %v, want %v", got, want)
	}
	if got, want := FixWavesActions(true), []string{"wave", "abandon"}; !reflect.DeepEqual(got, want) {
		t.Errorf("FixWavesActions(true) = %v, want %v", got, want)
	}
	// Each call returns a fresh slice: a caller may change it.
	a := FixWavesActions(false)
	a[0] = "x"
	if FixWavesActions(false)[0] != ActionWave {
		t.Error("FixWavesActions shares its result slice between calls")
	}
}

func TestRunEffectKindsDistinct(t *testing.T) {
	kinds := []RunEffectKind{RunEffectAdoptPlan, RunEffectArchiveStep, RunEffectWriteQuestion,
		RunEffectRetryPlanCommit, RunEffectLedger}
	seen := map[RunEffectKind]bool{}
	for _, k := range kinds {
		if k == "" {
			t.Error("empty run effect kind")
		}
		if seen[k] {
			t.Errorf("duplicate run effect kind %q", k)
		}
		seen[k] = true
	}
}

func TestRunEventNamesDistinct(t *testing.T) {
	names := []string{EvEditStepStarted, EvPlanEdited, EvEditStepDone, EvStepDone, EvPlanAdopted,
		EvEmitted, EvDispatch, EvCheckStale, EvReviewStale, EvContextCap, EvCapAgain, EvStepLost,
		EvChildrenDone, EvChildrenPending}
	seen := map[string]bool{}
	for _, n := range names {
		if n == "" {
			t.Error("empty run event name")
		}
		if seen[n] {
			t.Errorf("duplicate run event name %q", n)
		}
		seen[n] = true
	}
	// The S17.3 spellings, every name.
	spelled := map[string]string{
		EvEditStepStarted: "edit-step-started", EvPlanEdited: "plan-edited", EvEditStepDone: "edit-step-done",
		EvStepDone: "step-done", EvPlanAdopted: "plan-adopted", EvEmitted: "emitted", EvDispatch: "dispatch",
		EvCheckStale: "check-stale", EvReviewStale: "review-stale", EvContextCap: "context-cap",
		EvCapAgain: "cap-again", EvStepLost: "step-lost", EvChildrenDone: "children-done",
		EvChildrenPending: "children-pending",
	}
	for name, want := range spelled {
		if name != want {
			t.Errorf("run event name %q, want %q (S17.3)", name, want)
		}
	}
	if len(spelled) != len(names) {
		t.Errorf("%d spellings for %d names", len(spelled), len(names))
	}
}

// TestDecideNewFieldsKeepJSON checks that the new Action and Decision fields leave
// the JSON of a decision without them unchanged.
func TestDecideNewFieldsKeepJSON(t *testing.T) {
	type oldAction struct {
		Step   any
		Auto   string
		Inputs []string
		Scope  []string
	}
	a := Action{Auto: "commit"}
	got, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	want, err := json.Marshal(oldAction{Step: a.Step, Auto: "commit"})
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Errorf("Action JSON = %s, want %s", got, want)
	}
	b, err := json.Marshal(Decision{})
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"Effects", "PlanNote", "Undispatched"} {
		var m map[string]any
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatal(err)
		}
		if _, ok := m[k]; ok {
			t.Errorf("empty Decision JSON carries %s: %s", k, b)
		}
	}
}
