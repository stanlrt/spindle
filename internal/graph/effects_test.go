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
	// The S17.3 spellings.
	if EvEditStepStarted != "edit-step-started" || EvPlanEdited != "plan-edited" ||
		EvChildrenPending != "children-pending" {
		t.Error("run event names do not match S17.3")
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
	want, _ := json.Marshal(oldAction{Step: a.Step, Auto: "commit"})
	if string(got) != string(want) {
		t.Errorf("Action JSON = %s, want %s", got, want)
	}
	b, err := json.Marshal(Decision{})
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"Effects", "PlanNote", "Undispatched"} {
		var m map[string]any
		_ = json.Unmarshal(b, &m)
		if _, ok := m[k]; ok {
			t.Errorf("empty Decision JSON carries %s: %s", k, b)
		}
	}
}
