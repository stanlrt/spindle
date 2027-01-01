package dispatch

import (
	"context"
	"errors"
	"math"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/lifecycle"
	"github.com/stanlrt/spindle/internal/metrics"
	"github.com/stanlrt/spindle/internal/session"
)

type stubHarness struct {
	session.Harness
}

type usageHarness struct {
	session.Harness
	usage session.Usage
	err   error
}

func (u *usageHarness) Usage(_ context.Context, _ session.Ref) (session.Usage, error) {
	return u.usage, u.err
}

func TestMetricsRecordSessionWithUsageReporterAndPrices(t *testing.T) {
	t.Parallel()
	storeDir := t.TempDir()
	now := time.Date(2027, 1, 1, 15, 0, 0, 0, time.UTC)

	inTok := 500_000
	outTok := 100_000
	uh := &usageHarness{
		Harness: stubHarness{},
		usage: session.Usage{
			Model:        "model-a",
			InputTokens:  &inTok,
			OutputTokens: &outTok,
		},
	}

	j := &job{
		Repo: &Repo{
			dir: storeDir,
			Options: Options{
				Now: func() time.Time { return now },
				Log: func(string) {},
			},
		},
		view: &view{
			control: Control{
				Prices: map[string]metrics.Price{
					"model-a": {Input: 3.0, Output: 15.0},
				},
			},
		},
	}

	j.recordSessionMetrics(context.Background(), uh, session.Ref{
		Harness: "fake",
		ID:      "sess-1",
		Dir:     t.TempDir(),
	}, sessionMetricsInfo{
		Task:    "t1",
		Attempt: 1,
		Role:    roleBuilder,
		Harness: "fake",
		Status:  "finished",
		Started: now.Add(-20 * time.Second),
		Ended:   now,
	})

	entries, err := metrics.Read(storeDir)
	if err != nil {
		t.Fatalf("metrics.Read: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("len(entries) = %d, want 1", len(entries))
	}
	got := entries[0]
	if got.Task != "t1" || got.Role != roleBuilder || got.Model != "model-a" {
		t.Errorf("unexpected entry metadata: %+v", got)
	}
	// 500k/1M*3.0 + 100k/1M*15.0 = 1.5 + 1.5 = 3.0
	if got.CostUSD == nil || math.Abs(*got.CostUSD-3.0) > 1e-9 {
		t.Errorf("CostUSD = %v, want 3.0", got.CostUSD)
	}
	if got.DurationS != 20 {
		t.Errorf("DurationS = %v, want 20", got.DurationS)
	}
}

func TestMetricsOptionalUsageReporterFallbackAndFailOpen(t *testing.T) {
	t.Parallel()
	storeDir := t.TempDir()
	now := time.Date(2027, 1, 1, 15, 0, 0, 0, time.UTC)

	j := &job{
		Repo: &Repo{
			dir: storeDir,
			Options: Options{
				Now: func() time.Time { return now },
				Log: func(string) {},
			},
		},
		view: &view{control: Control{}},
	}

	// 1. Harness NOT implementing UsageReporter is silently skipped.
	plain := stubHarness{}
	j.recordSessionMetrics(context.Background(), plain, session.Ref{
		Harness: "fake",
		ID:      "sess-plain",
		Dir:     t.TempDir(),
	}, sessionMetricsInfo{
		Task:    "t-plain",
		Attempt: 1,
		Role:    roleBuilder,
		Harness: "fake",
		Status:  "finished",
		Started: now.Add(-5 * time.Second),
		Ended:   now,
	})
	entries, err := metrics.Read(storeDir)
	if err != nil {
		t.Fatalf("metrics.Read: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("plain harness wrote %d entries, want 0", len(entries))
	}

	// 2. UsageReporter returning an error fails open and records unmeasured entry with nil CostUSD.
	errH := &usageHarness{
		Harness: plain,
		err:     errors.New("transcript unreadable"),
	}
	j.recordSessionMetrics(context.Background(), errH, session.Ref{
		Harness: "fake",
		ID:      "sess-err",
		Dir:     t.TempDir(),
	}, sessionMetricsInfo{
		Task:    "t-err",
		Attempt: 1,
		Role:    roleReviewer,
		Harness: "fake",
		Model:   "model-b",
		Status:  "failed",
		Started: now.Add(-10 * time.Second),
		Ended:   now,
	})
	entries, err = metrics.Read(storeDir)
	if err != nil {
		t.Fatalf("metrics.Read: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("len(entries) = %d, want 1", len(entries))
	}
	if !entries[0].Unmeasured || entries[0].CostUSD != nil {
		t.Errorf("entry = %+v, want Unmeasured=true and CostUSD=nil", entries[0])
	}
	if entries[0].Model != "model-b" || entries[0].Role != roleReviewer {
		t.Errorf("entry metadata = %+v, want model-b reviewer", entries[0])
	}
}

func TestMetricsBuilderStatusMapping(t *testing.T) {
	t.Parallel()
	cases := map[lifecycle.State]string{
		lifecycle.Checking:   "finished",
		lifecycle.Reviewing:  "finished",
		lifecycle.MergeReady: "finished",
		lifecycle.Merging:    "finished",
		lifecycle.Done:       "finished",
		lifecycle.Blocked:    "blocked",
		lifecycle.Cancelled:  "cancelled",
		lifecycle.Building:   "stopped",
		lifecycle.Starting:   "stopped",
		lifecycle.Planned:    "stopped",
	}
	for st, want := range cases {
		if got := builderMetricsStatus(st); got != want {
			t.Errorf("builderMetricsStatus(%s) = %q, want %q", st, got, want)
		}
	}
}

func TestMetricsCleanUpRecordsBuilderMetrics(t *testing.T) {
	t.Parallel()
	storeDir := t.TempDir()
	now := time.Date(2027, 1, 1, 16, 0, 0, 0, time.UTC)
	inTok, outTok := 100_000, 50_000

	uh := &usageHarness{
		Harness: stubHarness{},
		usage: session.Usage{
			Model:        "model-a",
			InputTokens:  &inTok,
			OutputTokens: &outTok,
		},
	}

	j := &job{
		Repo: &Repo{
			dir: storeDir,
			Options: Options{
				Now:       func() time.Time { return now },
				Log:       func(string) {},
				Harnesses: map[string]session.Harness{"fake": uh},
			},
		},
		record: lifecycle.Record{
			Task:       "t-cleanup",
			Attempt:    1,
			State:      lifecycle.Done,
			Harness:    "fake",
			Session:    lifecycle.Session{Harness: "fake", ID: "sess-cleanup"},
			LaunchedAt: now.Add(-15 * time.Second),
		},
		view: &view{
			control: Control{
				Prices: map[string]metrics.Price{
					"model-a": {Input: 2.0, Output: 10.0},
				},
			},
		},
	}

	// Simulate cleanUp recording builder metrics when Session is still bound.
	j.recordBuilderMetrics(context.Background(), "")
	entries, err := metrics.Read(storeDir)
	if err != nil {
		t.Fatalf("metrics.Read: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("len(entries) = %d, want 1", len(entries))
	}
	if entries[0].Task != "t-cleanup" || entries[0].Status != "finished" || entries[0].Role != roleBuilder {
		t.Errorf("unexpected entry: %+v", entries[0])
	}
	// 100k/1M*2.0 + 50k/1M*10.0 = 0.2 + 0.5 = 0.7
	if entries[0].CostUSD == nil || math.Abs(*entries[0].CostUSD-0.7) > 1e-9 {
		t.Errorf("CostUSD = %v, want 0.7", entries[0].CostUSD)
	}

	// Once Session is cleared (as after Stop finishes), calling again is a no-op.
	j.record.Session = lifecycle.Session{}
	j.recordBuilderMetrics(context.Background(), "")
	entries, err = metrics.Read(storeDir)
	if err != nil {
		t.Fatalf("metrics.Read after clear: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("len(entries) = %d after clear, want 1", len(entries))
	}
}
