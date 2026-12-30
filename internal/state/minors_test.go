package state

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestLedgerFrictionEmptyStep(t *testing.T) {
	frictionRepo(t, "20261213-093000-emptystep", []LedgerEvent{
		{Time: time.Date(2026, 12, 13, 10, 5, 0, 0, time.UTC), Kind: KindFriction, Text: "shell lost its PATH"},
	})

	var out, errb bytes.Buffer
	code := LedgerCommand().Run(context.Background(), []string{"--friction"}, &out, &errb)
	if code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errb.String())
	}
	want := "2026-12-13T10:05:00Z shell lost its PATH\n"
	if out.String() != want {
		t.Fatalf("stdout = %q, want %q", out.String(), want)
	}
}

func TestKindReplanKeptKnown(t *testing.T) {
	if KindReplanKept != "replan-kept" {
		t.Fatalf("KindReplanKept = %q, want %q", KindReplanKept, "replan-kept")
	}
	if !slices.Contains(ledgerKinds, KindReplanKept) {
		t.Fatalf("ledgerKinds %v lacks %q", ledgerKinds, KindReplanKept)
	}
	if !isKnownKind(KindReplanKept) {
		t.Fatalf("isKnownKind(%q) = false", KindReplanKept)
	}
	md := RenderLedgerMarkdown([]LedgerEvent{
		{Time: time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC), Kind: KindReplanKept, Text: "kept plan"},
	})
	if !strings.Contains(md, "## "+KindReplanKept+"\n") {
		t.Fatalf("markdown = %q, want a %q section", md, KindReplanKept)
	}
}

func TestRecordDispatchFieldsOmitEmpty(t *testing.T) {
	zero, err := json.Marshal(&StepRecord{})
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{`"effort"`, `"advisor"`, `"resume"`} {
		if strings.Contains(string(zero), key) {
			t.Fatalf("zero StepRecord marshals %s: %s", key, zero)
		}
	}
	rsZero, err := json.Marshal(&RunState{})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rsZero), `"stale_plan_review"`) {
		t.Fatalf("zero RunState marshals stale_plan_review: %s", rsZero)
	}

	set := &StepRecord{Effort: "high", Advisor: true, Resume: "session-7"}
	b, err := json.Marshal(set)
	if err != nil {
		t.Fatal(err)
	}
	var back StepRecord
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	if back.Effort != "high" || !back.Advisor || back.Resume != "session-7" {
		t.Fatalf("round trip = %+v, want effort high, advisor true, resume session-7", back)
	}

	rs := &RunState{StalePlanReview: true}
	b, err = json.Marshal(rs)
	if err != nil {
		t.Fatal(err)
	}
	var rsBack RunState
	if err := json.Unmarshal(b, &rsBack); err != nil {
		t.Fatal(err)
	}
	if !rsBack.StalePlanReview {
		t.Fatalf("StalePlanReview did not round trip: %s", b)
	}
}
