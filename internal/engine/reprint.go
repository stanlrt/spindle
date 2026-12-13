package engine

import (
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/stanlrt/spindle/internal/config"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/state"
)

// Reprint is `spindle next <id>...`: it prints the named steps again for a
// controller that lost the output of spindle next. It takes no lock and
// writes nothing. A running step prints its block behind a RUNNING warning,
// a step Check lists as ready prints a pointer to spindle next (never its
// prompt), a done or archived step prints its record, and an unknown id
// prints so. It returns 1 when any id is unknown or the run cannot be read.
func Reprint(ctx context.Context, root string, ids []string, w io.Writer) int {
	store, err := state.Active(root)
	if err != nil {
		fmt.Fprintf(w, "spindle next: %v\n", err)
		return 1
	}
	rs, err := store.Load()
	if err != nil {
		fmt.Fprintf(w, "spindle next: %v\n", err)
		return 1
	}
	var f NextFormat
	if cfg, _, err := config.Load(root); err == nil {
		f.AgentType = cfg.AgentType(cfg.Harness)
	}
	f = f.withDefaults()

	var ready map[string]bool
	isReady := func(id string) bool {
		if ready == nil {
			ready = map[string]bool{}
			if d, err := Check(ctx, root, Options{}); err == nil {
				for _, a := range d.Ready {
					ready[a.Step.ID] = true
				}
			} else {
				fmt.Fprintf(w, "spindle next: check: %v\n", err)
			}
		}
		return ready[id]
	}

	code := 0
	blocks := 0
	section := func() {
		if blocks > 0 {
			fmt.Fprintln(w)
		}
		blocks++
	}
	var printed []string
	for _, id := range ids {
		rec := rs.Steps[id]
		switch {
		case rec != nil && !state.Archived(id) && rec.State == state.StepRunning:
			section()
			fmt.Fprintf(w, "RUNNING since %s: do not dispatch again unless the agent is lost\n", rec.Started.UTC().Format(time.RFC3339))
			writeNextStep(w, recordStep(store, id, rec), f)
			printed = append(printed, id)
		case isReady(id):
			section()
			fmt.Fprintf(w, "%s: ready, not dispatched: run spindle next\n", id)
		case rec != nil:
			section()
			writeRecord(w, store, id, rec)
			printed = append(printed, id)
		default:
			section()
			fmt.Fprintf(w, "%s: unknown step\n", id)
			code = 1
		}
	}
	fmt.Fprintln(w, strings.TrimRight("printed: "+strings.Join(printed, " "), " "))
	return code
}

// templateFor is the template the graph gives an agent role: the role with
// underscores replaced by hyphens; the controller has none.
func templateFor(r model.Role) string {
	if r == model.RoleController {
		return ""
	}
	return strings.ReplaceAll(string(r), "_", "-")
}

// recordStep rebuilds the printable step of a running record.
func recordStep(store *state.Store, id string, rec *state.StepRecord) model.Step {
	s := model.Step{ID: id, Kind: rec.Kind, Role: rec.Role, Task: rec.Task, Model: rec.Model,
		Statuses: rec.Statuses, Deadline: rec.Deadline, Reason: rec.Reason}
	if rec.Kind == model.StepKindAgent {
		s.Template = templateFor(rec.Role)
		s.Brief = store.BriefPath(id, rec.Attempt)
		s.Report = rec.Report
		if s.Report == "" && rec.Role != model.RoleController {
			s.Report = store.ReportPath(id, rec.Attempt)
		}
	}
	return s
}

// writeRecord prints a done, stale or archived record.
func writeRecord(w io.Writer, store *state.Store, id string, rec *state.StepRecord) {
	line := func(k, v string) { fmt.Fprintf(w, "%s: %s\n", k, v) }
	fmt.Fprintf(w, "STEP %s\n", id)
	line("state", string(rec.State))
	if rec.Status != "" {
		line("status", string(rec.Status))
	}
	if rec.Kind == model.StepKindAgent {
		base, _, _ := strings.Cut(id, state.ArchiveMarker)
		line("brief", store.BriefPath(base, rec.Attempt))
	}
	if rec.Report != "" {
		line("report", rec.Report)
	}
	if rec.JobID != "" {
		line("job", rec.JobID)
	}
}
