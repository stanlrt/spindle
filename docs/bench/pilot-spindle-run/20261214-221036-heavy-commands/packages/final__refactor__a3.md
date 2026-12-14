# Review package: e24422eec8c50ac249e94c12c0b277c1b56c9e61..83da5e6335ddc779ecf5b24e1635d24cc8d40222
# (no-commit model: changes are uncommitted in the working tree)
# Context: each hunk shows its whole enclosing function (cap: 400 lines per file)

## Files changed
 internal/config/load.go     |  2 +-
 internal/engine/record.go   |  3 +--
 internal/jobs/command.go    | 14 ++++++++------
 internal/jobs/jobs.go       |  9 ++++++---
 internal/model/exclusive.go |  4 ++++
 5 files changed, 20 insertions(+), 12 deletions(-)

## Diff
diff --git a/internal/config/load.go b/internal/config/load.go
index d9e89db..5a8543d 100644
--- a/internal/config/load.go
+++ b/internal/config/load.go
@@ -335,24 +335,24 @@ var heavyEnvName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
 // checkHeavy validates one layer's [machine.heavy] values. Env names are
 // checked in sorted order so the first error is stable.
 func checkHeavy(h Heavy) error {
 	for _, name := range slices.Sorted(maps.Keys(h.Env)) {
 		if !heavyEnvName.MatchString(name) {
 			return fmt.Errorf("machine.heavy.env: %q is not a variable name", name)
 		}
 		if strings.HasPrefix(name, "SPINDLE_") {
 			return fmt.Errorf("machine.heavy.env: %q: SPINDLE_ variables are reserved", name)
 		}
 	}
 	for _, arg := range h.Exclusive {
 		if !model.ValidExclusive(arg) {
-			return fmt.Errorf("machine.heavy.exclusive: %q: want a name of 1-64 characters of [a-z0-9._-] or an absolute path", arg)
+			return fmt.Errorf("machine.heavy.exclusive: %q: %s", arg, model.ExclusiveRule)
 		}
 	}
 	return nil
 }
 
 // capKeys names the capability keys and reaches each field of a CapOverrides.
 var capKeys = []struct {
 	key   string
 	field func(*CapOverrides) **bool
 }{
diff --git a/internal/engine/record.go b/internal/engine/record.go
index 425d001..a9d9148 100644
--- a/internal/engine/record.go
+++ b/internal/engine/record.go
@@ -188,102 +188,101 @@ func (p *pass) previousReviewedPlan() string {
 // writeBrief writes the brief (and review package) of an agent step and sets
 // the step's brief and report paths.
 func (p *pass) writeBrief(a *graph.Action, rec *state.StepRecord, tree string) error {
 	s := &a.Step
 	var parts []string
 	task := p.leaf(s.Task)
 	switch {
 	case (graph.IsWriter(s.Role) || s.Role == model.RoleTaskReviewer || s.Role == model.RolePlanConsultant) && task != nil:
 		text, err := review.Brief(p.ctx, p.repo, p.plan, s.Task, "", p.cfg.Review.InstructionFiles)
 		if err != nil {
 			return err
 		}
 		parts = append(parts, strings.TrimRight(text, "\n"))
 	case s.Role == model.RolePlanReviewer:
 		// A fixed result arrives as a proposed plan in the step dir of this
 		// attempt (S11.1, S17.4); a new episode or attempt gets a new path.
 		proposed := p.store.ProposedPlanPath(s.ID, rec.Attempt)
 		if err := os.MkdirAll(filepath.Dir(proposed), 0o755); err != nil {
 			return err
 		}
 		text := "# Plan review\n\nPlan: " + p.rs.PlanPath + "\n\nProposed plan: " + proposed
 		if prev := p.previousReviewedPlan(); prev != "" {
 			text += "\n\nPrevious reviewed plan: " + prev
 		}
 		parts = append(parts, text+
 			"\n\nTo report fixed, write the full fixed plan to the proposed plan path and run spindle plan check on it first.")
 	default:
 		parts = append(parts, "# "+s.ID)
 	}
 	if s.Reason != "" {
 		parts = append(parts, "## Reason\n\n"+s.Reason)
 	}
 	if len(rec.Inputs) > 0 {
 		parts = append(parts, "## Inputs\n\n- "+strings.Join(rec.Inputs, "\n- "))
 	}
 	if s.Role != model.RoleController {
 		parts = append(parts, searchSection(p.cfg.HarnessCaps(p.cfg.Harness).NestedSearch))
 	}
 	switch s.Role {
 	case model.RoleTaskReviewer, model.RoleFinalReviewer, model.RoleRefactorReviewer:
 		if open := p.openFindingLines(s.ID); len(open) > 0 {
 			parts = append(parts, "## Open findings\n\nThese findings of earlier attempts are open. When you report one again, give it the same id.\n\n- "+
 				strings.Join(open, "\n- "))
 		}
 		base, firstParent := briefBase(*a, p.rs)
 		opts := review.PackageOptions{Base: base, FirstParent: firstParent, Head: tree, Cap: max(p.cfg.Review.ContextCap, 1), InstructionFiles: p.cfg.Review.InstructionFiles}
 		if s.Role == model.RoleTaskReviewer && task != nil {
 			if it := p.rs.Items[s.Task]; it != nil && it.BaseTree != "" {
 				opts.Base, opts.FirstParent = it.BaseTree, false
 			}
 			opts.Paths = lit(task.Files)
 		}
 		text, err := review.BuildPackage(p.ctx, p.repo, opts)
 		if err != nil {
 			return err
 		}
 		pkg := p.store.PackagePath(s.ID, rec.Attempt)
 		if err := os.WriteFile(pkg, []byte(text), 0o644); err != nil {
 			return err
 		}
 		parts = append(parts, "## Review package\n\n"+pkg)
 	case model.RoleImplementer, model.RoleFixer, model.RolePlanReviewer, model.RoleUIText,
 		model.RoleUIVision, model.RolePlanConsultant, model.RoleController:
 		// No review package for these roles.
 	}
 	if graph.IsWriter(s.Role) {
 		cmds, err := p.runCommands(s, rec, tree)
 		if err != nil {
 			return err
 		}
 		if len(cmds) > 0 {
 			shell := p.cfg.Commands.ShellArgv(runtime.GOOS)
 			lines := make([]string, len(cmds))
-			leaf := p.leaf(s.Task)
-			heavy := leaf != nil && leaf.Heavy
+			heavy := task != nil && task.Heavy
 			for i, c := range cmds {
 				lines[i] = graph.RunLine(s.ID, shell, c, heavy)
 			}
 			tail := "Copy this line; never type a step id."
 			if len(lines) > 1 {
 				tail = "Copy these lines; never type a step id."
 			}
 			parts = append(parts, "## Run\n\n"+strings.Join(lines, "\n")+"\n\n"+tail)
 		}
 	}
 	path := p.store.BriefPath(s.ID, rec.Attempt)
 	if err := os.WriteFile(path, []byte(strings.Join(parts, "\n\n")+"\n"), 0o644); err != nil {
 		return err
 	}
 	s.Brief = path
 	if s.Role != model.RoleController {
 		s.Report = p.store.ReportPath(s.ID, rec.Attempt)
 	}
 	return nil
 }
 
 // runCommands lists the commands the Run section of a writer brief offers,
 // each run under the writer's own step id (R12). A final fix wave gets the
 // command of every gate that applies to the branch at tree, in walker.gates
 // order; a parent fix gets the command its parent check runs over the fix's
 // scope, or none when the parent has no integration test; a leaf writer gets
 // its test.
diff --git a/internal/jobs/command.go b/internal/jobs/command.go
index b8ead0b..acfc634 100644
--- a/internal/jobs/command.go
+++ b/internal/jobs/command.go
@@ -3,32 +3,33 @@ package jobs
 import (
 	"bytes"
 	"context"
 	"encoding/json"
 	"errors"
 	"flag"
 	"fmt"
 	"io"
 	"io/fs"
 	"os"
 	"path/filepath"
 	"slices"
 	"sort"
 	"strings"
 	"sync"
 	"text/tabwriter"
 	"time"
 
 	"github.com/stanlrt/spindle/internal/cli"
 	"github.com/stanlrt/spindle/internal/config"
 	"github.com/stanlrt/spindle/internal/flock"
 	"github.com/stanlrt/spindle/internal/gitx"
+	"github.com/stanlrt/spindle/internal/model"
 	"github.com/stanlrt/spindle/internal/pathclass"
 	"github.com/stanlrt/spindle/internal/workspace"
 )
 
 const superviseName = "__supervise"
 
 // RunCommand is `spindle run [--step ID] [--deadline 20m] [--exclusive NAME]... [--heavy] -- CMD...`.
 func RunCommand() cli.Command {
 	return cli.Command{
 		Name:    "run",
@@ -86,102 +87,102 @@ func superviseMain(ctx context.Context, args []string, stdout, stderr io.Writer)
 func runMain(ctx context.Context, args []string, stdout, stderr io.Writer) int {
 	flags := flag.NewFlagSet("run", flag.ContinueOnError)
 	flags.SetOutput(stderr)
 	step := flags.String("step", "", "step ID the job belongs to")
 	deadline := flags.Duration("deadline", 20*time.Minute, "time after which a live job reports deadline missed (must be positive)")
 	var exclusive []string
 	flags.Func("exclusive", "name or absolute path of a lock the job holds while it runs (repeatable)", func(v string) error {
 		exclusive = append(exclusive, v)
 		return nil
 	})
 	heavy := flags.Bool("heavy", false, "apply the machine's heavy policy ([machine.heavy] in the user config)")
 	flags.Usage = func() {
 		fmt.Fprintln(stderr, "usage: spindle run [--step ID] [--deadline 20m] [--exclusive NAME]... [--heavy] -- CMD [ARG...]")
 		flags.PrintDefaults()
 	}
 	if err := flags.Parse(args); err != nil {
 		if errors.Is(err, flag.ErrHelp) {
 			return 0
 		}
 		return 2
 	}
 	argv := flags.Args()
 	if len(argv) == 0 {
 		flags.Usage()
 		return 2
 	}
 	if *deadline <= 0 {
 		fmt.Fprintln(stderr, "spindle run: --deadline must be positive; every job has a deadline")
 		return 2
 	}
 	for _, x := range exclusive {
 		if !ValidExclusive(x) {
-			fmt.Fprintf(stderr, "spindle run: exclusive %q: want a name of 1-64 characters of [a-z0-9._-] or an absolute path\n", x)
+			fmt.Fprintf(stderr, "spindle run: exclusive %q: %s\n", x, model.ExclusiveRule)
 			return 2
 		}
 	}
 	repo, wd, err := openHere()
 	if err != nil {
 		fmt.Fprintf(stderr, "spindle run: %v\n", err)
 		return 1
 	}
 	var env []string
 	if *heavy {
 		cfg, _, err := config.Load(repo.Root)
 		if err != nil {
 			fmt.Fprintf(stderr, "spindle run: %v\n", err)
 			return 1
 		}
 		exclusive = append(exclusive, cfg.Machine.Heavy.Exclusive...)
 		env = cfg.Machine.Heavy.EnvList()
 	}
 	if *step != "" {
 		if err := checkStep(ctx, repo.Root, *step); err != nil {
 			fmt.Fprintf(stderr, "spindle run: %v\n", err)
 			return 2
 		}
 	}
 	dirs, run, err := jobDirsAndToken(repo.Root)
 	if err != nil {
 		fmt.Fprintf(stderr, "spindle run: %v\n", err)
 		return 1
 	}
 	tree, err := repo.Snapshot(ctx)
 	if err != nil {
 		fmt.Fprintf(stderr, "spindle run: %v\n", err)
 		return 1
 	}
 	if *step != "" {
 		// The start lock spans the duplicate check and the start, so two runs
-		// of one step cannot both miss each other. StartExclusive records the
+		// of one step cannot both miss each other. StartWith records the
 		// supervisor pid before it returns, so the next holder sees this job
 		// alive. The leading dot keeps the name off every job id and record.
 		if err := os.MkdirAll(dirs[0], 0o755); err != nil {
 			fmt.Fprintf(stderr, "spindle run: %v\n", err)
 			return 1
 		}
 		unlock, err := flock.Lock(filepath.Join(dirs[0], ".start.lock"), lockWait)
 		if err != nil {
 			fmt.Fprintf(stderr, "spindle run: %v\n", err)
 			return 1
 		}
 		dup, ok, err := liveDuplicate(dirs[0], *step, argv, tree)
 		if err != nil {
 			unlock()
 			fmt.Fprintf(stderr, "spindle run: %v\n", err)
 			return 1
 		}
 		if ok {
 			unlock()
 			fmt.Fprintf(stdout, "job %s already running for %s; spindle wait %s\n", dup.ID, *step, dup.ID)
 			return 0
 		}
 		job, err := StartWith(dirs[0], run, *step, argv, wd, tree, *deadline, StartOptions{Exclusive: exclusive, Heavy: *heavy, Env: env})
 		unlock()
 		return reportStart(stdout, stderr, dirs[0], job, err)
 	}
 	job, err := StartWith(dirs[0], run, *step, argv, wd, tree, *deadline, StartOptions{Exclusive: exclusive, Heavy: *heavy, Env: env})
 	return reportStart(stdout, stderr, dirs[0], job, err)
 }
 
 // reportStart prints the outcome of a job start: the error, or the job with
 // its child pid once recorded.
@@ -224,26 +225,27 @@ func awaitStart(dir, id string, limit time.Duration) (pid int, queued bool) {
 
 // stateText is State, with the queue reason appended for a queued job.
 func stateText(j Job, now time.Time) string {
 	s := State(j, now)
 	if s == "queued" && j.QueueReason != "" {
 		return fmt.Sprintf("queued (%s)", j.QueueReason)
 	}
 	return s
 }
 
-// exclusiveText is `excl=a,^b` for a job that holds names a and inherits b,
-// or "" for a job with none.
-func exclusiveText(j Job) string {
+// jobMarks is the status text of a job's policy marks: `heavy` for a heavy
+// job, `excl=a,^b` for a job that holds names a and inherits b, both joined
+// by a space, or "" for a job with neither.
+func jobMarks(j Job) string {
 	names := slices.Clone(j.Exclusive)
 	for _, n := range j.ExclusiveInherited {
 		names = append(names, "^"+n)
 	}
 	text := ""
 	if j.Heavy {
 		text = "heavy "
 	}
 	if len(names) > 0 {
 		text += "excl=" + strings.Join(names, ",")
 	}
 	return strings.TrimSpace(text)
 }
@@ -251,85 +253,85 @@ func exclusiveText(j Job) string {
 func jobsMain(ctx context.Context, args []string, stdout, stderr io.Writer) int {
 	flags := flag.NewFlagSet("jobs", flag.ContinueOnError)
 	flags.SetOutput(stderr)
 	asJSON := flags.Bool("json", false, "print the jobs as JSON")
 	if err := flags.Parse(args); err != nil {
 		if errors.Is(err, flag.ErrHelp) {
 			return 0
 		}
 		return 2
 	}
 	if flags.NArg() != 0 {
 		fmt.Fprintln(stderr, "usage: spindle jobs [--json]")
 		return 2
 	}
 	repo, _, err := openHere()
 	if err != nil {
 		fmt.Fprintf(stderr, "spindle jobs: %v\n", err)
 		return 1
 	}
 	dirs, err := JobDirs(repo.Root)
 	if err != nil {
 		fmt.Fprintf(stderr, "spindle jobs: %v\n", err)
 		return 1
 	}
 	var all []Job
 	for _, d := range dirs {
 		js, err := List(d)
 		if err != nil {
 			fmt.Fprintf(stderr, "spindle jobs: %v\n", err)
 			return 1
 		}
 		all = append(all, js...)
 	}
 	sort.SliceStable(all, func(i, j int) bool {
 		if !all[i].Started.Equal(all[j].Started) {
 			return all[i].Started.Before(all[j].Started)
 		}
 		return all[i].ID < all[j].ID
 	})
 	now := time.Now()
 
 	if *asJSON {
 		type row struct {
 			ID      string    `json:"id"`
 			Step    string    `json:"step"`
 			State   string    `json:"state"`
 			Reason  string    `json:"queue_reason,omitempty"`
 			Started time.Time `json:"started"`
 			Command []string  `json:"command"`
 			Log     string    `json:"log"`
 
 			Heavy              bool     `json:"heavy,omitempty"`
 			Exclusive          []string `json:"exclusive,omitempty"`
 			ExclusiveInherited []string `json:"exclusive_inherited,omitempty"`
 			RestampError       string   `json:"restamp_error,omitempty"`
 		}
 		rows := make([]row, 0, len(all))
 		for _, j := range all {
 			rows = append(rows, row{j.ID, j.Step, State(j, now), j.QueueReason, j.Started, j.Argv, j.Log, j.Heavy, j.Exclusive, j.ExclusiveInherited, j.RestampError})
 		}
 		b, err := json.MarshalIndent(rows, "", "  ")
 		if err != nil {
 			fmt.Fprintf(stderr, "spindle jobs: %v\n", err)
 			return 1
 		}
 		fmt.Fprintln(stdout, string(b))
 		return 0
 	}
 
 	tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
 	fmt.Fprintln(tw, "ID\tSTEP\tSTATE\tAGE\tCOMMAND")
 	for _, j := range all {
 		age := now.Sub(j.Started).Round(time.Second)
 		cmd := strings.Join(j.Argv, " ")
-		if x := exclusiveText(j); x != "" {
+		if x := jobMarks(j); x != "" {
 			cmd = x + " " + cmd
 		}
 		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", j.ID, j.Step, stateText(j, now), age, cmd)
 	}
 	if err := tw.Flush(); err != nil {
 		fmt.Fprintf(stderr, "spindle jobs: %v\n", err)
 		return 1
 	}
 	return 0
 }
diff --git a/internal/jobs/jobs.go b/internal/jobs/jobs.go
index 617d21b..9fb0ac7 100644
--- a/internal/jobs/jobs.go
+++ b/internal/jobs/jobs.go
@@ -83,65 +83,65 @@ func defaultSupervisorCommand(jobsDir, id string) (*exec.Cmd, error) {
 // Job is one supervised command. Its record is <jobsDir>/<ID>.json.
 type Job struct {
 	ID              string        `json:"id"`
 	Run             string        `json:"run"`
 	Step            string        `json:"step"`
 	Owner           string        `json:"owner,omitempty"`
 	Argv            []string      `json:"argv"`
 	Signature       string        `json:"signature"`
 	Dir             string        `json:"dir"`
 	Tree            string        `json:"tree"`
 	SupervisorPID   int           `json:"supervisor_pid"`
 	PID             int           `json:"pid"`
 	PGID            int           `json:"pgid"`
 	SupervisorStart string        `json:"supervisor_start"`
 	ChildStart      string        `json:"child_start"`
 	Started         time.Time     `json:"started"`
 	QueuedAt        *time.Time    `json:"queued_at,omitempty"`
 	QueueReason     string        `json:"queue_reason,omitempty"`
 	ChildStarted    *time.Time    `json:"child_started,omitempty"`
 	Budget          time.Duration `json:"budget"`
 	Deadline        time.Time     `json:"deadline"`
 	Ended           *time.Time    `json:"ended,omitempty"`
 	ExitCode        *int          `json:"exit_code,omitempty"`
 	PeakRSSKB       int64         `json:"peak_rss_kb"`
 	// PeakTotalRSSKB is the peak with the nested jobs' trees counted
 	// (PeakRSSKB leaves them out, each nested job records its own). The
 	// admission history learns from it, so a parent's reservation covers the
 	// jobs it starts.
 	PeakTotalRSSKB int64   `json:"peak_total_rss_kb,omitempty"`
 	CPUSeconds     float64 `json:"cpu_seconds"`
 	Stopped        bool    `json:"stopped"`
 	Error          string  `json:"error,omitempty"`
 	// RestampError is set when a queued job could not take a fresh snapshot at
 	// start and keeps the tree it was queued with.
 	RestampError string `json:"restamp_error,omitempty"`
 	Log          string `json:"log"`
 	// Leftovers are the processes the supervisor recorded when the child
 	// exited: the sweep and KillTagged match them by pid and start token.
 	Leftovers []ProcRef `json:"leftovers,omitempty"`
 	// MemoryMaxKB and ScopeMode come from Admit (zero and empty without it):
 	// the scope's memory cap in KB (0 = none) and `auto`, `on` or `off`
 	// (empty = off). Scope is the systemd unit the child runs in, empty
 	// without one. OOMKilled is set when the scope was out-of-memory killed.
 	MemoryMaxKB int64  `json:"memory_max_kb,omitempty"`
 	ScopeMode   string `json:"scope_mode,omitempty"`
 	Scope       string `json:"scope,omitempty"`
 	OOMKilled   bool   `json:"oom_killed,omitempty"`
 	// Parent names the alive job this job was started from (a nested
 	// `spindle run`), as "<id>@<run token>"; empty for a top-level job.
 	Parent string `json:"parent,omitempty"`
 	// Idle is set while the job's processes have been quiet for IdleAfter,
 	// and cleared when they act again or the job ends.
 	Idle *IdleState `json:"idle,omitempty"`
 	// Exclusive names the locks this job takes before its child starts (see
-	// StartExclusive). ExclusiveInherited names the ones its parent holds.
+	// StartWith). ExclusiveInherited names the ones its parent holds.
 	Exclusive          []string `json:"exclusive,omitempty"`
 	ExclusiveInherited []string `json:"exclusive_inherited,omitempty"`
 	// Heavy is set for a job started with --heavy. Env holds the policy's
 	// NAME=value entries set in the child's environment.
 	Heavy bool     `json:"heavy,omitempty"`
 	Env   []string `json:"env,omitempty"`
 }
 
 // StartOptions are the optional parts of StartWith.
 type StartOptions struct {
@@ -163,22 +163,25 @@ func Start(jobsDir, run, step string, argv []string, dir, tree string, deadline
 
 // StartExclusive is Start with exclusive names: the supervisor takes each
 // lock (see ValidExclusive for the names) before Admit and the child, and
 // keeps it until it returns. A name the parent job holds (SPINDLE_EXCLUSIVE,
 // with the parent alive in jobsDir) is not locked again, so a nested job
 // never waits on its own parent.
 func StartExclusive(jobsDir, run, step string, argv []string, dir, tree string, deadline time.Duration, names []string) (*Job, error) {
 	return StartWith(jobsDir, run, step, argv, dir, tree, deadline, StartOptions{Exclusive: names})
 }
 
-// StartWith is StartExclusive with the machine's heavy policy: o.Heavy and
-// o.Env are recorded, and the child runs with o.Env set.
+// StartWith records a new job like Start, and takes the locks o.Exclusive
+// names before Admit and the child, keeping each until the supervisor returns.
+// A name the parent job holds is not locked again. o.Heavy and o.Env are
+// recorded as values: Env entries are set in the child's environment.
+// jobs knows no policy; the caller resolves it.
 func StartWith(jobsDir, run, step string, argv []string, dir, tree string, deadline time.Duration, o StartOptions) (*Job, error) {
 	names := o.Exclusive
 	if len(argv) == 0 {
 		return nil, errors.New("jobs: start needs a command")
 	}
 	for _, n := range names {
 		if !ValidExclusive(n) {
 			return nil, fmt.Errorf("jobs: invalid exclusive name %q", n)
 		}
 	}
diff --git a/internal/model/exclusive.go b/internal/model/exclusive.go
index d55409e..d14de7b 100644
--- a/internal/model/exclusive.go
+++ b/internal/model/exclusive.go
@@ -1,20 +1,24 @@
 package model
 
 import (
 	"path/filepath"
 	"regexp"
 	"strings"
 )
 
 var exclusiveName = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)
 
+// ExclusiveRule is the human text of the ValidExclusive rule, for error
+// messages. Change it with ValidExclusive, which it describes.
+const ExclusiveRule = "want a name of 1-64 characters of [a-z0-9._-] or an absolute path"
+
 // ValidExclusive reports whether arg is a name (1-64 characters of
 // [a-z0-9._-] starting with a letter or digit) or an absolute, clean path
 // without a comma. SPINDLE_EXCLUSIVE splits on commas, so a comma would
 // hide the path from a nested job.
 func ValidExclusive(arg string) bool {
 	if filepath.IsAbs(arg) {
 		return filepath.Clean(arg) == arg && !strings.Contains(arg, ",")
 	}
 	return exclusiveName.MatchString(arg)
 }
