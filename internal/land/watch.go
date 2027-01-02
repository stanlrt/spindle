package land

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/stanlrt/spindle/internal/trunk"
)

// CheckState classifies the aggregate status of remote CI checks.
type CheckState int

const (
	// CheckPending means at least one check is still running/queued, or no
	// checks have registered yet within the initial grace period.
	CheckPending CheckState = iota
	// CheckPassed means all registered checks succeeded (or skipped/neutral),
	// or zero checks registered after the grace period.
	CheckPassed
	// CheckFailed means at least one check failed, timed out, or was cancelled.
	CheckFailed
)

func (s CheckState) String() string {
	switch s {
	case CheckPending:
		return "pending"
	case CheckPassed:
		return "passed"
	case CheckFailed:
		return "failed"
	}
	return fmt.Sprintf("check_state(%d)", int(s))
}

// FailedCheck records a single failing remote CI check with actionable details.
type FailedCheck struct {
	Name       string
	Conclusion string
	URL        string
}

func (f FailedCheck) String() string {
	name := strings.TrimSpace(f.Name)
	if name == "" {
		name = "unnamed check"
	}
	conclusion := strings.TrimSpace(f.Conclusion)
	link := strings.TrimSpace(f.URL)
	switch {
	case conclusion != "" && link != "":
		return fmt.Sprintf("%s (%s): %s", name, conclusion, link)
	case conclusion != "":
		return fmt.Sprintf("%s (%s)", name, conclusion)
	case link != "":
		return fmt.Sprintf("%s: %s", name, link)
	default:
		return name
	}
}

// CheckResult is the classified outcome of a single remote CI check query.
type CheckResult struct {
	State  CheckState
	Failed []FailedCheck
	// Total is the number of checks reported by the remote.
	Total int
	// NoChecks is true when the remote reported zero registered checks.
	// WatchChecks treats sustained NoChecks beyond the grace period as CheckPassed.
	NoChecks bool
}

// FormatFailures renders failing checks into a single actionable summary line.
func FormatFailures(failed []FailedCheck) string {
	if len(failed) == 0 {
		return "unknown check failure"
	}
	parts := make([]string, len(failed))
	for i, f := range failed {
		parts[i] = f.String()
	}
	return strings.Join(parts, "; ")
}

// CheckWatcher queries remote CI checks for pull requests and commits.
// GitHub implements CheckWatcher.
type CheckWatcher interface {
	PRChecks(ctx context.Context, prRef string) (CheckResult, error)
	CommitChecks(ctx context.Context, commitSHA string) (CheckResult, error)
}

const (
	// DefaultPollInterval is the default cadence between remote CI check polls.
	DefaultPollInterval = 15 * time.Second
	// DefaultNoChecksGrace is how long WatchChecks waits for checks to appear
	// when a repository reports zero registered checks before treating the
	// commit/PR as CheckPassed.
	DefaultNoChecksGrace = 30 * time.Second
)

// WatchChecks polls fetch every pollInterval until all checks pass, any check
// fails, or ctx expires. Zero registered checks (res.NoChecks) are treated as
// CheckPassed after a short grace period so repositories without CI workflows
// never stall.
func WatchChecks(ctx context.Context, pollInterval time.Duration, fetch func(context.Context) (CheckResult, error)) (CheckResult, error) {
	if pollInterval <= 0 {
		pollInterval = DefaultPollInterval
	}
	grace := min(DefaultNoChecksGrace, 2*pollInterval)
	return WatchChecksWithGrace(ctx, pollInterval, grace, fetch)
}

// WatchChecksWithGrace is like WatchChecks with an explicit grace period for
// treating zero registered checks as CheckPassed.
func WatchChecksWithGrace(ctx context.Context, pollInterval, noChecksGrace time.Duration, fetch func(context.Context) (CheckResult, error)) (CheckResult, error) {
	if pollInterval <= 0 {
		pollInterval = DefaultPollInterval
	}
	if noChecksGrace < 0 {
		noChecksGrace = 0
	}
	var (
		noChecksSince time.Time
		lastErr       error
	)
	for {
		if ctx.Err() != nil {
			return CheckResult{State: CheckPending}, wrapWatchCtxErr(ctx.Err(), lastErr)
		}
		res, err := fetch(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return CheckResult{State: CheckPending}, wrapWatchCtxErr(ctx.Err(), err)
			}
			if errors.Is(err, trunk.ErrNoAnswer) {
				lastErr = err
			} else {
				return CheckResult{}, err
			}
		} else {
			lastErr = nil
			switch res.State {
			case CheckPassed, CheckFailed:
				return res, nil
			case CheckPending:
				if res.NoChecks {
					if noChecksSince.IsZero() {
						noChecksSince = time.Now()
					}
					if time.Since(noChecksSince) >= noChecksGrace {
						return CheckResult{State: CheckPassed, NoChecks: true}, nil
					}
				} else {
					noChecksSince = time.Time{}
				}
			default:
				return CheckResult{}, fmt.Errorf("land: unknown check state %v", res.State)
			}
		}

		timer := time.NewTimer(pollInterval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return CheckResult{State: CheckPending}, wrapWatchCtxErr(ctx.Err(), lastErr)
		case <-timer.C:
		}
	}
}

func wrapWatchCtxErr(ctxErr, lastErr error) error {
	if lastErr != nil && !errors.Is(lastErr, ctxErr) {
		return fmt.Errorf("remote CI watch stopped (%v): %w", lastErr, ctxErr)
	}
	return ctxErr
}
