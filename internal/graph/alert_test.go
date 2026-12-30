package graph

import (
	"testing"

	"github.com/stanlrt/spindle/internal/model"
)

// TestControllerHumanStepsRaiseNoAlert checks R9: human/fix-waves and
// human/parent-* are controller work and raise no needs-you alert, while other
// human steps still do, and a lower alert still shows past them.
func TestControllerHumanStepsRaiseNoAlert(t *testing.T) {
	lateAgent := func(in *Input) {
		r := running("task-2/implement", model.StepKindAgent)
		r.Deadline = at(100)
		put(in, r)
	}
	tests := []struct {
		name   string
		mutate func(*Input)
		want   *Alert
	}{
		{"context step still needs you", func(in *Input) { put(in, humanRunning("human/context-1")) },
			&Alert{Kind: AlertNeedsYou, Step: "human/context-1", Reason: "which way?"}},
		{"fix-waves is controller work", func(in *Input) { put(in, humanRunning(HumanFixWavesStep)) }, nil},
		{"parent step is controller work", func(in *Input) { put(in, humanRunning("human/parent-1")) }, nil},
		{"late shows while fix-waves runs", func(in *Input) {
			lateAgent(in)
			put(in, humanRunning(HumanFixWavesStep))
		}, &Alert{Kind: AlertLate, Step: "chase/task-2/implement", Reason: "task-2/implement is past its deadline"}},
		{"context step beats fix-waves and late", func(in *Input) {
			lateAgent(in)
			put(in, humanRunning(HumanFixWavesStep), humanRunning("human/context-1"))
		}, &Alert{Kind: AlertNeedsYou, Step: "human/context-1", Reason: "which way?"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			in := checkingInput()
			tc.mutate(&in)
			got := Decide(in).Alert
			switch {
			case tc.want == nil && got != nil:
				t.Errorf("alert = %+v, want nil", *got)
			case tc.want != nil && (got == nil || *got != *tc.want):
				t.Errorf("alert = %+v, want %+v", got, *tc.want)
			}
		})
	}
}

func TestIsControllerHumanStep(t *testing.T) {
	for id, want := range map[string]bool{
		"human/fix-waves": true, "human/parent-1": true, "human/parent-1.2": true,
		"human/context-1": false, "human/approve": false, "human/stuck": false, "parent-1/check": false,
	} {
		if got := IsControllerHumanStep(id); got != want {
			t.Errorf("IsControllerHumanStep(%q) = %v, want %v", id, got, want)
		}
	}
}
