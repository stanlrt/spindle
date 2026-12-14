package engine

import (
	"fmt"
	"os"

	"github.com/stanlrt/spindle/internal/admit"
	"github.com/stanlrt/spindle/internal/config"
	"github.com/stanlrt/spindle/internal/graph"
	"github.com/stanlrt/spindle/internal/jobs"
	"github.com/stanlrt/spindle/internal/metrics"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/state"
	"github.com/stanlrt/spindle/internal/status"
)

func workersFor(s admit.Sample, cfg *config.Config) int {
	return admit.Workers(s, admit.LimitsFor(s, cfg.Machine))
}

// costOf sums the priced metrics entries of the run.
func (p *pass) costOf() status.Cost {
	entries, _, err := metrics.ReadAll(p.root)
	var c status.Cost
	if err != nil {
		return c
	}
	var sum float64
	priced := false
	for _, e := range entries {
		if e.Run != p.rs.ID {
			continue
		}
		if e.CostUSD == nil {
			// An agent step with no price or no measurement leaves the sum
			// short.
			if e.Kind == model.StepKindAgent {
				c.Partial = true
			}
			continue
		}
		sum += *e.CostUSD
		priced = true
		if e.CostEstimated {
			c.Estimated = true
		}
	}
	if priced {
		c.USD = &sum
	}
	return c
}

// writeStatus writes status.json when this run is the current run. A write
// error goes to stderr and changes nothing else. The caller holds the engine
// lock and has written its last state. With no live steps given it lists
// the jobs itself, so a write from done or ask counts a step with an alive
// job as running (R6).
func (p *pass) writeStatus(d *graph.Decision, live []string) {
	if !p.mark {
		return
	}
	cur, err := state.Active(p.root)
	if err != nil || cur.Dir != p.store.Dir {
		return
	}
	if live == nil {
		if all, err := jobs.List(p.store.JobsDir()); err == nil {
			live = p.liveSteps(all)
		}
	}
	prev, _ := status.Read(p.root)
	snap := status.Build(prev, p.rs, d, live, p.costOf(), p.now)
	if err := status.Write(p.root, snap); err != nil {
		fmt.Fprintf(os.Stderr, "spindle: status.json: %v\n", err)
	}
}
