package dispatch

import (
	"cmp"
	"context"
	"fmt"
	"time"

	"github.com/stanlrt/spindle/internal/lifecycle"
	"github.com/stanlrt/spindle/internal/metrics"
	"github.com/stanlrt/spindle/internal/session"
)

const usageQueryTimeout = 5 * time.Second

type sessionMetricsInfo struct {
	Task    string
	Attempt int
	Role    string
	Harness string
	Model   string
	Status  string
	Started time.Time
	Ended   time.Time
}

// recordSessionMetrics queries h for local session usage if h implements
// session.UsageReporter and appends a metrics.Entry to <storeDir>/metrics.jsonl.
// All errors fail open so metrics collection never blocks task progress.
func (j *job) recordSessionMetrics(ctx context.Context, h session.Harness, ref session.Ref, info sessionMetricsInfo) {
	if j == nil || j.dir == "" || info.Task == "" || ref.ID == "" || h == nil {
		return
	}
	reporter, ok := h.(session.UsageReporter)
	if !ok {
		return
	}
	qCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), usageQueryTimeout)
	defer cancel()

	usage, err := reporter.Usage(qCtx, ref)
	if err != nil {
		j.Log(fmt.Sprintf("metrics: usage for %s (%s): %v", info.Task, info.Role, err))
		usage = session.Usage{}
	}

	var prices map[string]metrics.Price
	if j.view != nil {
		prices = j.view.control.Prices
	}

	entry := metrics.Entry{
		Task:         info.Task,
		Attempt:      info.Attempt,
		Role:         info.Role,
		Harness:      cmp.Or(info.Harness, ref.Harness),
		Model:        cmp.Or(usage.Model, info.Model),
		Status:       info.Status,
		InputTokens:  usage.InputTokens,
		OutputTokens: usage.OutputTokens,
		TotalTokens:  usage.TotalTokens,
		CostUSD:      usage.CostUSD,
		Started:      info.Started,
		Ended:        info.Ended,
	}
	if err := metrics.Record(j.dir, entry, prices); err != nil {
		j.Log(fmt.Sprintf("metrics: record for %s (%s): %v", info.Task, info.Role, err))
	}
}

func (j *job) recordBuilderMetrics(ctx context.Context, dir string) {
	if j == nil {
		return
	}
	r := j.record
	if r.Session.ID == "" {
		return
	}
	h, err := j.harness(r.Session.Harness)
	if err != nil {
		return
	}
	var model string
	if j.view != nil && j.view.graph != nil {
		if t, ok := j.view.graph.Task(r.Task); ok {
			if p, perr := j.view.control.profile(t.Profile); perr == nil {
				model = p.Model
			}
		}
	}
	ref := session.Ref{
		Harness: r.Session.Harness,
		ID:      r.Session.ID,
		Dir:     cmp.Or(dir, r.Worktree),
	}
	j.recordSessionMetrics(ctx, h, ref, sessionMetricsInfo{
		Task:    r.Task,
		Attempt: r.Attempt,
		Role:    roleBuilder,
		Harness: r.Session.Harness,
		Model:   model,
		Status:  builderMetricsStatus(r.State),
		Started: r.LaunchedAt,
		Ended:   j.Now(),
	})
}

func builderMetricsStatus(s lifecycle.State) string {
	switch s {
	case lifecycle.Checking, lifecycle.Reviewing, lifecycle.MergeReady, lifecycle.Merging, lifecycle.Done:
		return "finished"
	case lifecycle.Blocked:
		return "blocked"
	case lifecycle.Cancelled:
		return "cancelled"
	case lifecycle.Planned, lifecycle.Starting, lifecycle.Building:
		return "stopped"
	default:
		return "stopped"
	}
}
