package telemetry

import (
	"math"
	"strings"
	"testing"
	"time"
)

func intPtr(v int) *int         { return &v }
func boolPtr(v bool) *bool      { return &v }
func f64Ptr(v float64) *float64 { return &v }

func validRecord() Record {
	return Record{
		Schema:            SchemaVersion,
		TaskID:            "export-csv",
		Attempt:           1,
		RecordedAt:        time.Date(2026, 12, 30, 8, 0, 0, 0, time.UTC),
		Profile:           "profile-primary",
		Harness:           "harness-a",
		Vendor:            "vendor-alpha",
		WorkClass:         "feature",
		DiffAdded:         120,
		DiffDeleted:       30,
		WallSeconds:       100,
		ToolSeconds:       60,
		WaitSeconds:       25,
		CompactionCount:   nil, // unknown by default
		ReviewFirstPass:   boolPtr(true),
		ReviewCrossVendor: true,
		ReviewCoverage:    f64Ptr(1.0),
		ReviewShards:      1,
		ReviewRounds:      1,
		GateRuns:          3,
		LocalMisses:       0,
		BlockingChecks:    4,
		Swings:            0,
		Outcome:           OutcomeDone,
	}
}

func validEscape() EscapeFollowUp {
	return EscapeFollowUp{
		Schema:         SchemaVersion,
		TaskID:         "export-csv",
		RecordedAt:     time.Date(2026, 12, 30, 20, 0, 0, 0, time.UTC),
		FollowUpCommit: "abcdef123456",
		Kind:           EscapeFix,
		Reason:         "handle empty header row",
	}
}

func TestRecordValidate(t *testing.T) {
	t.Run("valid nil vs zero compaction and optional fields", func(t *testing.T) {
		r := validRecord()
		if err := r.Validate(); err != nil {
			t.Fatalf("nil compaction record rejected: %v", err)
		}
		if r.DiffLines() != 150 {
			t.Fatalf("DiffLines = %d, want 150", r.DiffLines())
		}

		r.CompactionCount = intPtr(0)
		r.WorkClass = ""
		r.ReviewFirstPass = nil
		r.ReviewCoverage = nil
		if err := r.Validate(); err != nil {
			t.Fatalf("zero compaction / no review record rejected: %v", err)
		}

		// Within floating-point rounding tolerance for tool+wait vs wall.
		r.WallSeconds = 10.0
		r.ToolSeconds = 6.0004
		r.WaitSeconds = 4.0004
		if err := r.Validate(); err != nil {
			t.Fatalf("timing within tolerance rejected: %v", err)
		}
	})

	t.Run("all valid outcomes", func(t *testing.T) {
		for _, o := range []Outcome{OutcomeDone, OutcomeBlocked, OutcomeCancelled, OutcomeReverted} {
			r := validRecord()
			r.Outcome = o
			if err := r.Validate(); err != nil {
				t.Errorf("outcome %q rejected: %v", o, err)
			}
		}
	})

	cases := []struct {
		name   string
		mutate func(*Record)
		want   string
	}{
		{"schema zero", func(r *Record) { r.Schema = 0 }, "schema"},
		{"schema future", func(r *Record) { r.Schema = 99 }, "schema"},
		{"empty task_id", func(r *Record) { r.TaskID = "" }, "task_id"},
		{"task_id whitespace", func(r *Record) { r.TaskID = "bad task" }, "task_id"},
		{"task_id control char", func(r *Record) { r.TaskID = "bad\ntask" }, "task_id"},
		{"attempt zero", func(r *Record) { r.Attempt = 0 }, "attempt"},
		{"attempt negative", func(r *Record) { r.Attempt = -2 }, "attempt"},
		{"zero timestamp", func(r *Record) { r.RecordedAt = time.Time{} }, "recorded_at"},
		{"empty profile", func(r *Record) { r.Profile = "" }, "profile"},
		{"profile control char", func(r *Record) { r.Profile = "p\x1b[31m" }, "profile"},
		{"profile leading space", func(r *Record) { r.Profile = " p" }, "profile"},
		{"empty harness", func(r *Record) { r.Harness = "" }, "harness"},
		{"empty vendor", func(r *Record) { r.Vendor = "" }, "vendor"},
		{"work_class tab", func(r *Record) { r.WorkClass = "auth\tflow" }, "work_class"},
		{"negative diff_added", func(r *Record) { r.DiffAdded = -1 }, "diff_added"},
		{"negative diff_deleted", func(r *Record) { r.DiffDeleted = -1 }, "diff_deleted"},
		{"negative wall_seconds", func(r *Record) { r.WallSeconds = -0.1 }, "wall_seconds"},
		{"NaN wall_seconds", func(r *Record) { r.WallSeconds = math.NaN() }, "wall_seconds"},
		{"Inf tool_seconds", func(r *Record) { r.ToolSeconds = math.Inf(1) }, "tool_seconds"},
		{"negative wait_seconds", func(r *Record) { r.WaitSeconds = -1 }, "wait_seconds"},
		{"tool plus wait exceeds wall", func(r *Record) {
			r.WallSeconds = 10
			r.ToolSeconds = 7
			r.WaitSeconds = 4
		}, "exceeds wall_seconds"},
		{"sub-millisecond wall rejects disproportionate tool time", func(r *Record) {
			r.WallSeconds = 0.0001
			r.ToolSeconds = 0.001
			r.WaitSeconds = 0
		}, "exceeds wall_seconds"},
		{"negative compaction_count", func(r *Record) { r.CompactionCount = intPtr(-1) }, "compaction_count"},
		{"coverage below 0", func(r *Record) { r.ReviewCoverage = f64Ptr(-0.01) }, "review_coverage"},
		{"coverage above 1", func(r *Record) { r.ReviewCoverage = f64Ptr(1.01) }, "review_coverage"},
		{"coverage NaN", func(r *Record) { r.ReviewCoverage = f64Ptr(math.NaN()) }, "review_coverage"},
		{"negative review_shards", func(r *Record) { r.ReviewShards = -1 }, "review_shards"},
		{"negative review_rounds", func(r *Record) { r.ReviewRounds = -1 }, "review_rounds"},
		{"negative gate_runs", func(r *Record) { r.GateRuns = -1 }, "gate_runs"},
		{"negative gate_flakes", func(r *Record) { r.GateFlakes = -1 }, "gate_flakes"},
		{"negative local_misses", func(r *Record) { r.LocalMisses = -1 }, "local_misses"},
		{"negative blocking_checks", func(r *Record) { r.BlockingChecks = -1 }, "blocking_checks"},
		{"negative swings", func(r *Record) { r.Swings = -1 }, "swings"},
		{"unknown outcome", func(r *Record) { r.Outcome = Outcome("merged") }, "outcome"},
		{"empty outcome", func(r *Record) { r.Outcome = "" }, "outcome"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := validRecord()
			tc.mutate(&r)
			err := r.Validate()
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.want)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %q, want substring %q", err.Error(), tc.want)
			}
		})
	}
}

func TestEscapeFollowUpValidate(t *testing.T) {
	if err := validEscape().Validate(); err != nil {
		t.Fatalf("valid escape rejected: %v", err)
	}
	rev := validEscape()
	rev.Kind = EscapeRevert
	rev.Reason = ""
	if err := rev.Validate(); err != nil {
		t.Fatalf("valid revert escape rejected: %v", err)
	}

	cases := []struct {
		name   string
		mutate func(*EscapeFollowUp)
		want   string
	}{
		{"wrong schema", func(f *EscapeFollowUp) { f.Schema = 2 }, "schema"},
		{"empty task_id", func(f *EscapeFollowUp) { f.TaskID = "" }, "task_id"},
		{"zero timestamp", func(f *EscapeFollowUp) { f.RecordedAt = time.Time{} }, "recorded_at"},
		{"empty commit", func(f *EscapeFollowUp) { f.FollowUpCommit = "" }, "follow_up_commit"},
		{"commit with space", func(f *EscapeFollowUp) { f.FollowUpCommit = "abc def" }, "follow_up_commit"},
		{"unknown kind", func(f *EscapeFollowUp) { f.Kind = EscapeKind("patch") }, "escape kind"},
		{"reason control char", func(f *EscapeFollowUp) { f.Reason = "bad\x00reason" }, "reason"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := validEscape()
			tc.mutate(&f)
			err := f.Validate()
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.want)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %q, want substring %q", err.Error(), tc.want)
			}
		})
	}
}

func TestEventMarshalUnmarshalPreservesNilVsZero(t *testing.T) {
	rNil := validRecord()
	rNil.CompactionCount = nil
	rNil.RecordedAt = time.Date(2026, 12, 30, 10, 0, 0, 0, time.FixedZone("UTC+2", 2*3600))

	lineNil, err := marshalEventLine(Event{Kind: KindRecord, Record: &rNil})
	if err != nil {
		t.Fatalf("marshal nil compaction: %v", err)
	}
	if !strings.Contains(string(lineNil), `"compaction_count":null`) {
		t.Fatalf("expected explicit null compaction_count in JSON, got %s", string(lineNil))
	}
	if !strings.Contains(string(lineNil), `"recorded_at":"2026-12-30T08:00:00Z"`) {
		t.Fatalf("expected UTC RFC3339 timestamp, got %s", string(lineNil))
	}

	gotNil, err := unmarshalEventLine(lineNil)
	if err != nil {
		t.Fatalf("unmarshal nil compaction: %v", err)
	}
	if gotNil.Record.CompactionCount != nil {
		t.Fatalf("expected nil CompactionCount after round-trip, got %d", *gotNil.Record.CompactionCount)
	}

	rZero := validRecord()
	rZero.CompactionCount = intPtr(0)
	rZero.ReviewFirstPass = boolPtr(false)
	rZero.ReviewCoverage = f64Ptr(0.0)
	lineZero, err := marshalEventLine(Event{Kind: KindRecord, Record: &rZero})
	if err != nil {
		t.Fatalf("marshal zero fields: %v", err)
	}
	gotZero, err := unmarshalEventLine(lineZero)
	if err != nil {
		t.Fatalf("unmarshal zero fields: %v", err)
	}
	if gotZero.Record.CompactionCount == nil || *gotZero.Record.CompactionCount != 0 {
		t.Fatalf("expected non-nil 0 CompactionCount after round-trip, got %v", gotZero.Record.CompactionCount)
	}
	if gotZero.Record.ReviewFirstPass == nil || *gotZero.Record.ReviewFirstPass {
		t.Fatalf("expected non-nil false ReviewFirstPass after round-trip, got %v", gotZero.Record.ReviewFirstPass)
	}
	if gotZero.Record.ReviewCoverage == nil || *gotZero.Record.ReviewCoverage != 0.0 {
		t.Fatalf("expected non-nil 0.0 ReviewCoverage after round-trip, got %v", gotZero.Record.ReviewCoverage)
	}

	// Nil ReviewFirstPass and nil ReviewCoverage stay nil (distinct from false / 0.0).
	rNoReview := validRecord()
	rNoReview.ReviewFirstPass = nil
	rNoReview.ReviewCoverage = nil
	lineNoRev, err := marshalEventLine(Event{Kind: KindRecord, Record: &rNoReview})
	if err != nil {
		t.Fatalf("marshal nil review fields: %v", err)
	}
	if !strings.Contains(string(lineNoRev), `"review_first_pass":null`) ||
		!strings.Contains(string(lineNoRev), `"review_coverage":null`) {
		t.Fatalf("expected explicit null review fields in JSON, got %s", string(lineNoRev))
	}
	gotNoRev, err := unmarshalEventLine(lineNoRev)
	if err != nil {
		t.Fatalf("unmarshal nil review fields: %v", err)
	}
	if gotNoRev.Record.ReviewFirstPass != nil || gotNoRev.Record.ReviewCoverage != nil {
		t.Fatalf("expected nil review fields after round-trip, got pass=%v cov=%v",
			gotNoRev.Record.ReviewFirstPass, gotNoRev.Record.ReviewCoverage)
	}

	// EscapeFollowUp JSONL round-trip with timezone normalization.
	esc := validEscape()
	esc.RecordedAt = time.Date(2026, 12, 30, 22, 0, 0, 0, time.FixedZone("UTC+2", 2*3600))
	lineEsc, err := marshalEventLine(Event{Kind: KindEscape, Escape: &esc})
	if err != nil {
		t.Fatalf("marshal escape: %v", err)
	}
	gotEsc, err := unmarshalEventLine(lineEsc)
	if err != nil {
		t.Fatalf("unmarshal escape: %v", err)
	}
	if gotEsc.Kind != KindEscape || gotEsc.Escape == nil {
		t.Fatalf("unexpected escape event: %+v", gotEsc)
	}
	if gotEsc.Escape.Kind != EscapeFix || gotEsc.Escape.Reason != esc.Reason ||
		!gotEsc.Escape.RecordedAt.Equal(esc.RecordedAt.UTC()) {
		t.Fatalf("escape round-trip mismatch: got %+v", gotEsc.Escape)
	}

	// Zero GateFlakes is omitted from JSON; positive GateFlakes round-trips.
	rFlake := validRecord()
	lineNoFlake, err := marshalEventLine(Event{Kind: KindRecord, Record: &rFlake})
	if err != nil {
		t.Fatalf("marshal zero gate_flakes: %v", err)
	}
	if strings.Contains(string(lineNoFlake), `"gate_flakes"`) {
		t.Fatalf("expected zero gate_flakes omitted from JSON, got %s", string(lineNoFlake))
	}
	rFlake.GateFlakes = 2
	lineFlake, err := marshalEventLine(Event{Kind: KindRecord, Record: &rFlake})
	if err != nil {
		t.Fatalf("marshal positive gate_flakes: %v", err)
	}
	if !strings.Contains(string(lineFlake), `"gate_flakes":2`) {
		t.Fatalf("expected gate_flakes:2 in JSON, got %s", string(lineFlake))
	}
	gotFlake, err := unmarshalEventLine(lineFlake)
	if err != nil {
		t.Fatalf("unmarshal positive gate_flakes: %v", err)
	}
	if gotFlake.Record.GateFlakes != 2 {
		t.Fatalf("GateFlakes = %d, want 2", gotFlake.Record.GateFlakes)
	}

	// Reject unknown fields, trailing data, and explicit null payloads.
	for _, raw := range []string{
		`null`,
		`{"kind":"record","record":null}`,
		`{"kind":"escape","escape":null}`,
		`{"kind":"record","extra":1}`,
	} {
		if _, err := unmarshalEventLine([]byte(raw)); err == nil {
			t.Errorf("expected error for %s", raw)
		}
	}
	if _, err := unmarshalEventLine(append(lineZero, []byte(`{"extra":true}`)...)); err == nil {
		t.Fatal("expected error for trailing JSON token")
	}

	// Event payload mismatches.
	r := validRecord()
	f := validEscape()
	for _, bad := range []Event{
		{Kind: KindRecord},
		{Kind: KindRecord, Record: &r, Escape: &f},
		{Kind: KindEscape},
		{Kind: KindEscape, Record: &r, Escape: &f},
		{Kind: EventKind("other")},
	} {
		if err := bad.Validate(); err == nil {
			t.Errorf("expected invalid Event %+v to fail validation", bad)
		}
	}
}
