package engine

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"

	"github.com/stanlrt/spindle/internal/cli"
	"github.com/stanlrt/spindle/internal/config"
	"github.com/stanlrt/spindle/internal/graph"
	"github.com/stanlrt/spindle/internal/jobs"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/runbind"
	"github.com/stanlrt/spindle/internal/state"
)

func noRunMessage(w io.Writer, name string) {
	fmt.Fprintf(w, "spindle %s: no active run (start one with spindle start <plan.md>)\n", name)
}

// StartCommand is `spindle start <plan.md> [--quick] [--label L] [--new]`.
func StartCommand() cli.Command {
	return cli.Command{Name: "start", Summary: "start a run for a plan", Run: func(ctx context.Context, args []string, stdout, stderr io.Writer) int {
		fs := flag.NewFlagSet("start", flag.ContinueOnError)
		fs.SetOutput(stderr)
		quick := fs.Bool("quick", false, "quick mode: a one-task plan")
		label := fs.String("label", "", "label the run (for bench compare)")
		replace := fs.Bool("new", false, "abandon an unfinished active run")
		pos, err := parseInterspersed(fs, args)
		if err != nil {
			return 2
		}
		if len(pos) != 1 {
			fmt.Fprintln(stderr, "usage: spindle start <plan.md> [--quick] [--label L] [--new]")
			return 2
		}
		root, err := repoRoot()
		if err != nil {
			fmt.Fprintf(stderr, "spindle start: %v\n", err)
			return 1
		}
		st, err := Start(ctx, root, pos[0], *quick, *label, *replace, Options{Warn: stderr})
		if err != nil {
			fmt.Fprintf(stderr, "spindle start: %v\n", err)
			return 1
		}
		// The binding lets the owner drive the run from another checkout;
		// without it the run still works from its own worktree.
		if err := runbind.Bind(root, st.Dir); err != nil {
			if lerr := st.AppendLedger(state.LedgerEvent{Kind: state.KindNote, Text: fmt.Sprintf("bind run to its owner: %v", err)}); lerr != nil {
				fmt.Fprintf(stderr, "spindle start: bind run to its owner: %v\n", err)
			}
		}
		fmt.Fprintf(stdout, "started run %s\n", filepath.Base(st.Dir))
		return 0
	}}
}

// agentStopStdin is the stream check --agent-stop reads; tests swap it.
var agentStopStdin io.Reader = os.Stdin

// decide runs f and prints its decision: JSON with asJSON, else text.
// With exitReady it returns 2 while a step is ready or check blocks an
// undispatched step (F47), or while the run is idle with no wait armed
// (R14), and 0 with no run.
func decide(ctx context.Context, name string, asJSON bool, stdout, stderr io.Writer, f func(context.Context, string, Options) (graph.Decision, error), exitReady bool, text func(root string, w io.Writer, d graph.Decision)) int {
	root, err := cwdRoot()
	if err != nil {
		fmt.Fprintf(stderr, "spindle %s: %v\n", name, err)
		return 1
	}
	d, err := f(ctx, root, Options{})
	if errors.Is(err, state.ErrNoRun) {
		if exitReady {
			return 0
		}
		noRunMessage(stderr, name)
		return 1
	}
	if err != nil {
		fmt.Fprintf(stderr, "spindle %s: %v\n", name, err)
		return 1
	}
	if asJSON {
		WriteJSON(stdout, d)
	} else {
		text(root, stdout, d)
	}
	if exitReady && (len(d.Ready) > 0 || len(d.Undispatched) > 0) {
		return 2
	}
	if exitReady && idle(root, d) {
		w := stdout
		if asJSON {
			w = stderr
		}
		fmt.Fprintln(w, idleLine)
		return 2
	}
	return 0
}

// idleLine is what check prints when it refuses an idle turn end (R14).
// hooks/run-hook matches "no spindle wait is armed" in it to leave out its
// steps-are-ready lead line; keep that phrase.
const idleLine = "no step is ready, no agent step runs and no spindle wait is armed: start spindle wait in the background, then end the turn"

// idle reports the idle guard of check (R14, gaps 88b and 100): the run is
// active, nothing is ready (the caller checked), no agent step runs, no wake
// wait is armed, and the open work is not only human steps. Open work is a
// running record or an alive job; a running human step alone lets the turn
// end, so a print-mode session can end and take the answer on resume. It
// only reads: a state or job list that cannot be read reads as not idle.
func idle(root string, d graph.Decision) bool {
	if d.Done {
		return false
	}
	store, err := state.Active(root)
	if err != nil {
		return false
	}
	rs, err := store.Load()
	if err != nil || rs.Finished != nil {
		return false
	}
	work := false
	for key, r := range rs.Steps {
		if state.Archived(key) || r.State != state.StepRunning {
			continue
		}
		switch {
		case r.Kind == model.StepKindAgent:
			return false
		case r.Kind == model.StepKindHuman || graph.IsHumanStep(key):
			// A running human step is not open work by itself.
		default:
			work = true
		}
	}
	all, err := jobs.List(store.JobsDir())
	if err != nil {
		return false
	}
	for _, j := range all {
		if jobs.Alive(j) {
			work = true
		}
	}
	// Only open work holds the turn: a human step alone, or nothing open,
	// lets the turn end (the answer arrives on resume).
	if !work {
		return false
	}
	return !waitArmed(store.Dir)
}

// nextFormat is the NextFormat of the repo's harness; the defaults when the
// config does not load, so the decision still prints.
func nextFormat(root string) NextFormat {
	cfg, _, err := config.Load(root)
	if err != nil {
		return NextFormat{}
	}
	return NextFormat{AgentType: cfg.AgentType(cfg.Harness), StopTokens: StopHarnessRegistered(cfg.Harness)}
}

// NextCommand is `spindle next [--json]` and `spindle next <id>...`.
func NextCommand() cli.Command {
	return cli.Command{Name: "next", Summary: "print every ready step, or print the named steps again", Run: func(ctx context.Context, args []string, stdout, stderr io.Writer) int {
		fs := flag.NewFlagSet("next", flag.ContinueOnError)
		fs.SetOutput(stderr)
		asJSON := fs.Bool("json", false, "print JSON")
		ids, err := parseInterspersed(fs, args)
		if err != nil {
			return 2
		}
		if len(ids) > 0 {
			if *asJSON {
				fmt.Fprintln(stderr, "usage: spindle next [--json] | spindle next <id>... (no --json with ids)")
				return 2
			}
			root, err := cwdRoot()
			if err != nil {
				fmt.Fprintf(stderr, "spindle next: %v\n", err)
				return 1
			}
			return Reprint(ctx, root, ids, stdout, stderr)
		}
		return decide(ctx, "next", *asJSON, stdout, stderr, Next, false, func(root string, w io.Writer, d graph.Decision) {
			WriteNext(w, d, nextFormat(root))
		})
	}}
}

// CheckCommand is `spindle check`: exit 2 with the ready steps, an issued
// step no agent started (the dispatch block, F47), or an idle run with no
// spindle wait armed (R14), else 0. It writes only
// the .blocks counter of a step it blocks (S17.8).
// `spindle check --agent-stop` is the agent-stop guard (AgentStopMain).
func CheckCommand() cli.Command {
	return cli.Command{Name: "check", Summary: "stop hook: exit 2 while a step is ready or undispatched, or the run idles with no wait armed (writes only block counters)", Run: func(ctx context.Context, args []string, stdout, stderr io.Writer) int {
		fs := flag.NewFlagSet("check", flag.ContinueOnError)
		fs.SetOutput(stderr)
		asJSON := fs.Bool("json", false, "print JSON")
		agentStop := fs.Bool("agent-stop", false, "agent-stop guard: read the harness payload from stdin")
		if err := fs.Parse(args); err != nil {
			return 2
		}
		if *agentStop {
			return AgentStopMain(ctx, agentStopStdin, stderr)
		}
		check := func(ctx context.Context, root string, o Options) (graph.Decision, error) {
			o.dispatchBlock = true
			return Check(ctx, root, o)
		}
		return decide(ctx, "check", *asJSON, stdout, stderr, check, true, func(root string, w io.Writer, d graph.Decision) {
			WriteCheck(w, d, issuedSteps(root), d.Undispatched...)
		})
	}}
}

// issuedSteps lists the ids of the live running records in the run state:
// the steps spindle next has issued. It reads without the lock; a run state
// that cannot be read lists none, so check prints only its pointer line.
func issuedSteps(root string) []string {
	store, err := state.Active(root)
	if err != nil {
		return nil
	}
	rs, err := store.Load()
	if err != nil {
		return nil
	}
	return runningSteps(rs)
}

// runningSteps lists the sorted ids of the live running records of rs.
func runningSteps(rs *state.RunState) []string {
	var ids []string
	for key, r := range rs.Steps {
		if !state.Archived(key) && r.State == state.StepRunning {
			ids = append(ids, key)
		}
	}
	slices.Sort(ids)
	return ids
}

// DoneCommand is `spindle done <step> [<status>] [--file F] ...`.
func DoneCommand() cli.Command {
	return cli.Command{Name: "done", Summary: "record a step result", Run: func(ctx context.Context, args []string, stdout, stderr io.Writer) int {
		fs := flag.NewFlagSet("done", flag.ContinueOnError)
		fs.SetOutput(stderr)
		file := fs.String("file", "", "report or answer file")
		agent := fs.String("agent-id", "", "the subagent's handle")
		in := fs.String("input-tokens", "", "input tokens")
		out := fs.String("output-tokens", "", "output tokens")
		total := fs.String("tokens", "", "total tokens when the split is unknown")
		planPath := fs.String("plan", "", "the new plan (replan steps)")
		pos, err := parseInterspersed(fs, args)
		if err != nil || len(pos) < 1 || len(pos) > 2 {
			if err == nil {
				fmt.Fprintln(stderr, "usage: spindle done <step> [<status>] [--file F] [--agent-id ID] [--input-tokens N] [--output-tokens N] [--tokens N] [--plan P]")
			}
			return 2
		}
		opts := DoneOpts{ReportFile: *file, AgentID: *agent, PlanPath: *planPath}
		for _, t := range []struct {
			name, v string
			dst     **int
		}{{"input-tokens", *in, &opts.InputTokens}, {"output-tokens", *out, &opts.OutputTokens}, {"tokens", *total, &opts.Tokens}} {
			if t.v == "" {
				continue
			}
			n, err := strconv.Atoi(t.v)
			if err != nil || n < 0 {
				fmt.Fprintf(stderr, "spindle done: --%s %q is not a count\n", t.name, t.v)
				return 2
			}
			*t.dst = &n
		}
		var status model.Status
		if len(pos) == 2 {
			status = model.Status(pos[1])
			if !status.Valid() {
				fmt.Fprintf(stderr, "spindle done: unknown status %q\n", pos[1])
				return 2
			}
		}
		root, err := cwdRoot()
		if err != nil {
			fmt.Fprintf(stderr, "spindle done: %v\n", err)
			return 1
		}
		err = Done(ctx, root, pos[0], status, opts, Options{Warn: stderr})
		if errors.Is(err, ErrResultDropped) {
			fmt.Fprintf(stdout, "%s: %v\n", pos[0], err)
			return 0
		}
		if err != nil {
			if errors.Is(err, state.ErrNoRun) {
				noRunMessage(stderr, "done")
			} else {
				fmt.Fprintf(stderr, "spindle done: %v\n", err)
			}
			return 1
		}
		fmt.Fprintf(stdout, "recorded %s\n", pos[0])
		return 0
	}}
}
