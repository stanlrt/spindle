package land

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/trunk"
)

func TestWatchChecksPendingToPassed(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	res, err := WatchChecks(context.Background(), 5*time.Millisecond, func(context.Context) (CheckResult, error) {
		if calls.Add(1) < 3 {
			return CheckResult{State: CheckPending, Total: 2}, nil
		}
		return CheckResult{State: CheckPassed, Total: 2}, nil
	})
	if err != nil {
		t.Fatalf("WatchChecks: %v", err)
	}
	if res.State != CheckPassed {
		t.Errorf("State = %v, want %v", res.State, CheckPassed)
	}
	if calls.Load() != 3 {
		t.Errorf("calls = %d, want 3", calls.Load())
	}
}

func TestWatchChecksFailed(t *testing.T) {
	t.Parallel()
	wantFailed := []FailedCheck{
		{Name: "unit-tests", Conclusion: "failure", URL: "https://github.com/o/r/actions/runs/1"},
	}
	var calls atomic.Int32
	res, err := WatchChecks(context.Background(), 5*time.Millisecond, func(context.Context) (CheckResult, error) {
		if calls.Add(1) == 1 {
			return CheckResult{State: CheckPending, Total: 1}, nil
		}
		return CheckResult{State: CheckFailed, Failed: wantFailed, Total: 1}, nil
	})
	if err != nil {
		t.Fatalf("WatchChecks: %v", err)
	}
	if res.State != CheckFailed || len(res.Failed) != 1 || res.Failed[0] != wantFailed[0] {
		t.Errorf("got %+v, want failed %+v", res, wantFailed)
	}
	summary := FormatFailures(res.Failed)
	if !strings.Contains(summary, "unit-tests") || !strings.Contains(summary, "failure") || !strings.Contains(summary, wantFailed[0].URL) {
		t.Errorf("FormatFailures = %q, want name, conclusion, and URL", summary)
	}
}

func TestWatchChecksZeroChecksGracePeriod(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	res, err := WatchChecksWithGrace(context.Background(), 5*time.Millisecond, 15*time.Millisecond, func(context.Context) (CheckResult, error) {
		calls.Add(1)
		return CheckResult{State: CheckPending, NoChecks: true}, nil
	})
	if err != nil {
		t.Fatalf("WatchChecksWithGrace: %v", err)
	}
	if res.State != CheckPassed {
		t.Errorf("State = %v, want %v after grace period", res.State, CheckPassed)
	}
	if calls.Load() < 2 {
		t.Errorf("calls = %d, want >= 2 during grace period", calls.Load())
	}
}

func TestWatchChecksNoChecksThenAppears(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	res, err := WatchChecksWithGrace(context.Background(), 5*time.Millisecond, 50*time.Millisecond, func(context.Context) (CheckResult, error) {
		switch calls.Add(1) {
		case 1:
			return CheckResult{State: CheckPending, NoChecks: true}, nil
		case 2:
			return CheckResult{State: CheckPending, Total: 1}, nil
		default:
			return CheckResult{
				State:  CheckFailed,
				Total:  1,
				Failed: []FailedCheck{{Name: "lint", Conclusion: "failure", URL: "https://github.com/o/r/runs/9"}},
			}, nil
		}
	})
	if err != nil {
		t.Fatalf("WatchChecksWithGrace: %v", err)
	}
	if res.State != CheckFailed || len(res.Failed) != 1 || res.Failed[0].Name != "lint" {
		t.Errorf("got %+v, want lint failure", res)
	}
}

func TestWatchChecksTimeout(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Millisecond)
	defer cancel()
	res, err := WatchChecks(ctx, 5*time.Millisecond, func(context.Context) (CheckResult, error) {
		return CheckResult{State: CheckPending, Total: 1}, nil
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want context.DeadlineExceeded", err)
	}
	if res.State != CheckPending {
		t.Errorf("State = %v, want %v", res.State, CheckPending)
	}
}

func TestWatchChecksRetriesTransientErrorsAndStopsOnPermanent(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	res, err := WatchChecks(context.Background(), 5*time.Millisecond, func(context.Context) (CheckResult, error) {
		if calls.Add(1) == 1 {
			return CheckResult{}, fmt.Errorf("blip: %w", trunk.ErrNoAnswer)
		}
		return CheckResult{State: CheckPassed, Total: 1}, nil
	})
	if err != nil || res.State != CheckPassed {
		t.Fatalf("transient retry = (%+v, %v), want CheckPassed", res, err)
	}

	permErr := &trunk.RefusedError{Reason: "gh is not logged in"}
	_, err = WatchChecks(context.Background(), 5*time.Millisecond, func(context.Context) (CheckResult, error) {
		return CheckResult{}, permErr
	})
	if !errors.Is(err, permErr) {
		t.Fatalf("permanent error = %v, want %v", err, permErr)
	}
}
