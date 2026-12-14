# Review package: 83bb83e65724c41accdf9679553bfa8f8afe48fb..0f8947339ef3cd5cfb1218225d16d6b074fe8c2c
# Scoped to: :(literal)internal/jobs/jobs.go :(literal)internal/jobs/command.go :(literal)internal/jobs/heavy_test.go
# (no-commit model: changes are uncommitted in the working tree)
# Context: each hunk shows its whole enclosing function (cap: 400 lines per file)

## Files changed
 internal/jobs/command.go    |  33 +++++++++---
 internal/jobs/heavy_test.go | 129 ++++++++++++++++++++++++++++++++++++++++++++
 internal/jobs/jobs.go       |  43 ++++++++++++++-
 3 files changed, 196 insertions(+), 9 deletions(-)

## Diff
diff --git a/internal/jobs/command.go b/internal/jobs/command.go
index bc1d4ba..b8ead0b 100644
--- a/internal/jobs/command.go
+++ b/internal/jobs/command.go
@@ -3,38 +3,39 @@ package jobs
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
+	"github.com/stanlrt/spindle/internal/config"
 	"github.com/stanlrt/spindle/internal/flock"
 	"github.com/stanlrt/spindle/internal/gitx"
 	"github.com/stanlrt/spindle/internal/pathclass"
 	"github.com/stanlrt/spindle/internal/workspace"
 )
 
 const superviseName = "__supervise"
 
-// RunCommand is `spindle run [--step ID] [--deadline 20m] [--exclusive NAME]... -- CMD...`.
+// RunCommand is `spindle run [--step ID] [--deadline 20m] [--exclusive NAME]... [--heavy] -- CMD...`.
 func RunCommand() cli.Command {
 	return cli.Command{
 		Name:    "run",
 		Summary: "run a command as a tracked background job",
 		Run:     runMain,
 	}
 }
 
 // SuperviseCommand is the hidden `__supervise <jobs-dir> <id>` command that
 // `spindle run` uses to start a job's supervisor.
@@ -85,96 +86,107 @@ func superviseMain(ctx context.Context, args []string, stdout, stderr io.Writer)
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
+	heavy := flags.Bool("heavy", false, "apply the machine's heavy policy ([machine.heavy] in the user config)")
 	flags.Usage = func() {
-		fmt.Fprintln(stderr, "usage: spindle run [--step ID] [--deadline 20m] [--exclusive NAME]... -- CMD [ARG...]")
+		fmt.Fprintln(stderr, "usage: spindle run [--step ID] [--deadline 20m] [--exclusive NAME]... [--heavy] -- CMD [ARG...]")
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
 			fmt.Fprintf(stderr, "spindle run: exclusive %q: want a name of 1-64 characters of [a-z0-9._-] or an absolute path\n", x)
 			return 2
 		}
 	}
 	repo, wd, err := openHere()
 	if err != nil {
 		fmt.Fprintf(stderr, "spindle run: %v\n", err)
 		return 1
 	}
+	var env []string
+	if *heavy {
+		cfg, _, err := config.Load(repo.Root)
+		if err != nil {
+			fmt.Fprintf(stderr, "spindle run: %v\n", err)
+			return 1
+		}
+		exclusive = append(exclusive, cfg.Machine.Heavy.Exclusive...)
+		env = cfg.Machine.Heavy.EnvList()
+	}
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
 		// of one step cannot both miss each other. StartExclusive records the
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
-		job, err := StartExclusive(dirs[0], run, *step, argv, wd, tree, *deadline, exclusive)
+		job, err := StartWith(dirs[0], run, *step, argv, wd, tree, *deadline, StartOptions{Exclusive: exclusive, Heavy: *heavy, Env: env})
 		unlock()
 		return reportStart(stdout, stderr, dirs[0], job, err)
 	}
-	job, err := StartExclusive(dirs[0], run, *step, argv, wd, tree, *deadline, exclusive)
+	job, err := StartWith(dirs[0], run, *step, argv, wd, tree, *deadline, StartOptions{Exclusive: exclusive, Heavy: *heavy, Env: env})
 	return reportStart(stdout, stderr, dirs[0], job, err)
 }
 
 // reportStart prints the outcome of a job start: the error, or the job with
 // its child pid once recorded.
 func reportStart(stdout, stderr io.Writer, dir string, job *Job, err error) int {
 	if err != nil {
 		fmt.Fprintf(stderr, "spindle run: %v\n", err)
 		return 1
 	}
@@ -219,100 +231,105 @@ func stateText(j Job, now time.Time) string {
 	return s
 }
 
 // exclusiveText is `excl=a,^b` for a job that holds names a and inherits b,
 // or "" for a job with none.
 func exclusiveText(j Job) string {
 	names := slices.Clone(j.Exclusive)
 	for _, n := range j.ExclusiveInherited {
 		names = append(names, "^"+n)
 	}
-	if len(names) == 0 {
-		return ""
+	text := ""
+	if j.Heavy {
+		text = "heavy "
+	}
+	if len(names) > 0 {
+		text += "excl=" + strings.Join(names, ",")
 	}
-	return "excl=" + strings.Join(names, ",")
+	return strings.TrimSpace(text)
 }
 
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
 
+			Heavy              bool     `json:"heavy,omitempty"`
 			Exclusive          []string `json:"exclusive,omitempty"`
 			ExclusiveInherited []string `json:"exclusive_inherited,omitempty"`
 			RestampError       string   `json:"restamp_error,omitempty"`
 		}
 		rows := make([]row, 0, len(all))
 		for _, j := range all {
-			rows = append(rows, row{j.ID, j.Step, State(j, now), j.QueueReason, j.Started, j.Argv, j.Log, j.Exclusive, j.ExclusiveInherited, j.RestampError})
+			rows = append(rows, row{j.ID, j.Step, State(j, now), j.QueueReason, j.Started, j.Argv, j.Log, j.Heavy, j.Exclusive, j.ExclusiveInherited, j.RestampError})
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
 		if x := exclusiveText(j); x != "" {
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
diff --git a/internal/jobs/heavy_test.go b/internal/jobs/heavy_test.go
new file mode 100644
index 0000000..0f30f6a
--- /dev/null
+++ b/internal/jobs/heavy_test.go
@@ -0,0 +1,129 @@
+//go:build unix
+
+package jobs
+
+import (
+	"bytes"
+	"context"
+	"os"
+	"path/filepath"
+	"slices"
+	"strings"
+	"testing"
+
+	"github.com/stanlrt/spindle/internal/workspace"
+)
+
+func writeUserConfig(t *testing.T, body string) {
+	t.Helper()
+	dir := t.TempDir()
+	t.Setenv("XDG_CONFIG_HOME", dir)
+	if err := os.MkdirAll(filepath.Join(dir, "spindle"), 0o755); err != nil {
+		t.Fatal(err)
+	}
+	if err := os.WriteFile(filepath.Join(dir, "spindle", "config.toml"), []byte(body), 0o644); err != nil {
+		t.Fatal(err)
+	}
+}
+
+func repoJobs(t *testing.T, repo string) []Job {
+	t.Helper()
+	scratch, err := workspace.Scratch(repo)
+	if err != nil {
+		t.Fatal(err)
+	}
+	dir := filepath.Join(scratch, "jobs")
+	js, err := List(dir)
+	if err != nil {
+		t.Fatal(err)
+	}
+	return js
+}
+
+func TestRunHeavyAppliesPolicy(t *testing.T) {
+	repo := newRepoHere(t)
+	withHostDir(t)
+	writeUserConfig(t, "[machine.heavy]\nexclusive = [\"heavy-t\"]\n[machine.heavy.env]\nGOMAXPROCS = \"2\"\n")
+	t.Setenv("GOMAXPROCS", "9")
+	var out, errOut bytes.Buffer
+	code := RunCommand().Run(context.Background(), []string{"--heavy", "--", "sh", "-c", `echo "$GOMAXPROCS"`}, &out, &errOut)
+	if code != 0 {
+		t.Fatalf("run --heavy exit %d, stderr %q", code, errOut.String())
+	}
+	js := repoJobs(t, repo)
+	if len(js) != 1 {
+		t.Fatalf("got %d jobs, want 1", len(js))
+	}
+	dir := filepath.Dir(js[0].Log)
+	t.Cleanup(func() { cleanupJob(t, dir, js[0].ID) })
+	got := waitEnded(t, dir, js[0].ID)
+	if !got.Heavy {
+		t.Error("Heavy not recorded")
+	}
+	if !slices.Equal(got.Env, []string{"GOMAXPROCS=2"}) {
+		t.Errorf("Env = %v", got.Env)
+	}
+	if !slices.Equal(got.Exclusive, []string{"heavy-t"}) {
+		t.Errorf("Exclusive = %v", got.Exclusive)
+	}
+	log, err := os.ReadFile(got.Log)
+	if err != nil {
+		t.Fatal(err)
+	}
+	if !strings.Contains(string(log), "2\n") || strings.Contains(string(log), "9") {
+		t.Errorf("log %q, want the policy value 2", log)
+	}
+
+	var jobsOut bytes.Buffer
+	if c := JobsCommand().Run(context.Background(), nil, &jobsOut, &errOut); c != 0 {
+		t.Fatalf("jobs exit %d: %s", c, errOut.String())
+	}
+	if !strings.Contains(jobsOut.String(), "heavy excl=heavy-t") {
+		t.Errorf("jobs text lacks heavy: %q", jobsOut.String())
+	}
+}
+
+func TestRunWithoutHeavyGetsNoPolicyEnv(t *testing.T) {
+	repo := newRepoHere(t)
+	withHostDir(t)
+	writeUserConfig(t, "[machine.heavy]\nexclusive = [\"heavy-t\"]\n[machine.heavy.env]\nGOMAXPROCS = \"2\"\n")
+	t.Setenv("GOMAXPROCS", "9")
+	var out, errOut bytes.Buffer
+	if code := RunCommand().Run(context.Background(), []string{"--", "sh", "-c", `echo "$GOMAXPROCS"`}, &out, &errOut); code != 0 {
+		t.Fatalf("run exit %d, stderr %q", code, errOut.String())
+	}
+	js := repoJobs(t, repo)
+	dir := filepath.Dir(js[0].Log)
+	t.Cleanup(func() { cleanupJob(t, dir, js[0].ID) })
+	got := waitEnded(t, dir, js[0].ID)
+	if got.Heavy || len(got.Env) != 0 || len(got.Exclusive) != 0 {
+		t.Errorf("record %+v carries policy", got)
+	}
+	log, _ := os.ReadFile(got.Log)
+	if string(log) != "9\n" {
+		t.Errorf("log %q, want 9", log)
+	}
+}
+
+func TestRunHeavyBadConfigStartsNoJob(t *testing.T) {
+	repo := newRepoHere(t)
+	writeUserConfig(t, "this is = = not toml\n")
+	var out, errOut bytes.Buffer
+	if code := RunCommand().Run(context.Background(), []string{"--heavy", "--", "true"}, &out, &errOut); code != 1 {
+		t.Fatalf("exit %d, want 1 (stderr %q)", code, errOut.String())
+	}
+	if !strings.HasPrefix(errOut.String(), "spindle run: ") {
+		t.Errorf("stderr %q", errOut.String())
+	}
+	if js := repoJobs(t, repo); len(js) != 0 {
+		t.Errorf("%d jobs started", len(js))
+	}
+}
+
+func TestWithEnv(t *testing.T) {
+	got := withEnv([]string{"A=1", "B=2", "C=3"}, []string{"B=x", "D=4"})
+	want := []string{"A=1", "C=3", "B=x", "D=4"}
+	if !slices.Equal(got, want) {
+		t.Errorf("withEnv = %v, want %v", got, want)
+	}
+}
diff --git a/internal/jobs/jobs.go b/internal/jobs/jobs.go
index 8066e9e..617d21b 100644
--- a/internal/jobs/jobs.go
+++ b/internal/jobs/jobs.go
@@ -83,178 +83,198 @@ func defaultSupervisorCommand(jobsDir, id string) (*exec.Cmd, error) {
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
 	// StartExclusive). ExclusiveInherited names the ones its parent holds.
 	Exclusive          []string `json:"exclusive,omitempty"`
 	ExclusiveInherited []string `json:"exclusive_inherited,omitempty"`
+	// Heavy is set for a job started with --heavy. Env holds the policy's
+	// NAME=value entries set in the child's environment.
+	Heavy bool     `json:"heavy,omitempty"`
+	Env   []string `json:"env,omitempty"`
+}
+
+// StartOptions are the optional parts of StartWith.
+type StartOptions struct {
+	Exclusive []string
+	Heavy     bool
+	Env       []string
 }
 
 // Start records a new job, starts its supervisor detached and returns at once.
 // deadline is the job's budget. Start itself accepts zero, which means no
 // deadline, but `spindle run` rejects a non-positive deadline. run is the run
 // token (see RunToken); the job's environment carries it, the step, the job id
 // and the owner (see Owner). The record's
 // Deadline stays zero until the child starts; the supervisor then sets it to
 // start + budget, so queue time does not use the budget up.
 func Start(jobsDir, run, step string, argv []string, dir, tree string, deadline time.Duration) (*Job, error) {
 	return StartExclusive(jobsDir, run, step, argv, dir, tree, deadline, nil)
 }
 
 // StartExclusive is Start with exclusive names: the supervisor takes each
 // lock (see ValidExclusive for the names) before Admit and the child, and
 // keeps it until it returns. A name the parent job holds (SPINDLE_EXCLUSIVE,
 // with the parent alive in jobsDir) is not locked again, so a nested job
 // never waits on its own parent.
 func StartExclusive(jobsDir, run, step string, argv []string, dir, tree string, deadline time.Duration, names []string) (*Job, error) {
+	return StartWith(jobsDir, run, step, argv, dir, tree, deadline, StartOptions{Exclusive: names})
+}
+
+// StartWith is StartExclusive with the machine's heavy policy: o.Heavy and
+// o.Env are recorded, and the child runs with o.Env set.
+func StartWith(jobsDir, run, step string, argv []string, dir, tree string, deadline time.Duration, o StartOptions) (*Job, error) {
+	names := o.Exclusive
 	if len(argv) == 0 {
 		return nil, errors.New("jobs: start needs a command")
 	}
 	for _, n := range names {
 		if !ValidExclusive(n) {
 			return nil, fmt.Errorf("jobs: invalid exclusive name %q", n)
 		}
 	}
 	if err := os.MkdirAll(jobsDir, 0o755); err != nil {
 		return nil, fmt.Errorf("jobs: create %s: %w", jobsDir, err)
 	}
 	owner := ownerString(Owner())
 	parent := aliveParent(jobsDir)
 	names = slices.Compact(slices.Sorted(slices.Values(names)))
 	lock, inherited := splitInherited(names, os.Getenv(envExclusive), parent != "")
 	var passDown []string
 	if parent != "" {
 		passDown = splitNames(os.Getenv(envExclusive))
 	}
 	job, err := createRecord(jobsDir, func(id string) Job {
 		return Job{
 			ID:        id,
 			Run:       run,
 			Owner:     owner,
 			Parent:    parent,
 			Step:      step,
 			Argv:      argv,
 			Signature: signature(argv, dir),
 			Dir:       dir,
 			Tree:      tree,
 			Started:   time.Now(),
 			Budget:    deadline,
 			Log:       filepath.Join(jobsDir, id+logExt),
 
 			Exclusive:          lock,
 			ExclusiveInherited: inherited,
+			Heavy:              o.Heavy,
+			Env:                o.Env,
 		}
 	})
 	if err != nil {
 		return nil, err
 	}
 	id := job.ID
 
 	cmd, err := SupervisorCommand(jobsDir, id)
 	if err != nil {
 		os.Remove(recordPath(jobsDir, id))
 		return nil, fmt.Errorf("jobs: supervisor command: %w", err)
 	}
 	null, err := os.Open(os.DevNull)
 	if err != nil {
 		os.Remove(recordPath(jobsDir, id))
 		return nil, fmt.Errorf("jobs: open %s: %w", os.DevNull, err)
 	}
 	defer null.Close()
 	// The supervisor carries its own job's tags, so a nested job's supervisor
 	// is never taken for the outer job's process.
 	env := cmd.Env
 	if env == nil {
 		env = os.Environ()
 	}
 	// A live parent's names go on to the supervisor, which hands them to the
 	// child; a stale value from the caller never passes through.
 	cmd.Env = withExclusive(tagEnv(env, job), passDown)
 	cmd.Stdin = null
 	detach(cmd)
 	// The job lock is held from the supervisor's start until its pid is
 	// recorded, so a sweep never sees a starting job as not alive.
 	unlock, err := lockJob(jobsDir, id)
 	if err != nil {
 		os.Remove(recordPath(jobsDir, id))
 		return nil, err
 	}
 	defer unlock()
 	if err := cmd.Start(); err != nil {
 		os.Remove(recordPath(jobsDir, id))
 		return nil, fmt.Errorf("jobs: start supervisor: %w", err)
 	}
 	pid := cmd.Process.Pid
 	_ = cmd.Process.Release()
 	start := procStart(pid)
 	if startHook != nil {
 		startHook(jobsDir, id)
 	}
 	rec, err := readRecord(jobsDir, id)
 	if err != nil {
 		return nil, err
 	}
 	rec.SupervisorPID = pid
 	rec.SupervisorStart = start
 	if err := writeRecord(jobsDir, rec); err != nil {
 		return nil, err
 	}
 	job.SupervisorPID = pid
 	job.SupervisorStart = start
 	return &job, nil
 }
 
 // Supervise runs the child of job id and records its PID, PGID, exit, output
 // and resource use. It is the body of the hidden __supervise command and
 // returns the exit code to report. ctx ends the wait for admission: when it is
 // cancelled (the binary cancels it on SIGINT or SIGTERM), a queued job ends as
 // stopped.
@@ -312,121 +332,121 @@ func appendLog(path, line string) {
 func supervise(ctx context.Context, jobsDir, id string) (int, error) {
 	job, err := Get(jobsDir, id)
 	if err != nil {
 		return 1, err
 	}
 	log, err := os.OpenFile(job.Log, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
 	if err != nil {
 		return 1, fmt.Errorf("open log: %w", err)
 	}
 	defer log.Close()
 
 	if len(job.Exclusive) > 0 {
 		release, code, done, err := takeExclusive(ctx, jobsDir, job, log)
 		defer release()
 		if done {
 			return code, err
 		}
 	}
 
 	var memKB int64
 	var mode string
 	if Admit != nil {
 		now := time.Now()
 		// An exclusive wait already set QueuedAt; keep it so the queue cap
 		// counts the whole wait.
 		if err := update(jobsDir, id, func(j *Job) {
 			if j.QueuedAt == nil {
 				j.QueuedAt = &now
 			}
 		}); err != nil {
 			return 1, err
 		}
 		snapshot, err := Get(jobsDir, id)
 		if err != nil {
 			return 1, err
 		}
 		if err := Admit(ctx, &snapshot); err != nil {
 			// A stopped job, or a cancelled supervisor, takes the stopped path
 			// below: startChild sees Stopped and records 143, never 125.
 			stopped, serr := markStoppedIfCancelled(ctx, jobsDir, id)
 			if serr != nil {
 				return 1, serr
 			}
 			if !stopped {
 				fmt.Fprintf(log, "spindle: admit: %v\n", err)
 				msg := err.Error()
 				if err := update(jobsDir, id, func(j *Job) { j.Error = msg }); err != nil {
 					return 1, err
 				}
 				return admitDeniedExitCode, endJob(jobsDir, id, admitDeniedExitCode, 0, 0)
 			}
 		}
 		memKB, mode = snapshot.MemoryMaxKB, snapshot.ScopeMode
 	}
 	restampQueued(ctx, jobsDir, id, &job, log)
 
 	// The child is built before the job lock is taken: the scope probe may
 	// take seconds, and a Stop must not wait on it.
 	cmd, unit := buildChild(ctx, job, mode, memKB, log)
-	cmd.Env = withExclusive(tagEnv(os.Environ(), job), job.Exclusive, job.ExclusiveInherited, splitNames(os.Getenv(envExclusive)))
+	cmd.Env = withExclusive(tagEnv(withEnv(os.Environ(), job.Env), job), job.Exclusive, job.ExclusiveInherited, splitNames(os.Getenv(envExclusive)))
 	cmd.Stdout = log
 	cmd.Stderr = log
 	ownGroup(cmd)
 	// The supervisor adopts double-forked and setsid descendants, so Stop and
 	// the sampler find them.
 	if supervisorAdopts {
 		if err := setSubreaper(true); err != nil {
 			fmt.Fprintf(log, "spindle: subreaper: %v\n", err)
 		}
 	}
 	started, code, err := startChild(jobsDir, id, cmd, unit, memKB, mode, log)
 	if err != nil || !started {
 		return code, err
 	}
 
 	var stats *scopeStats
 	if unit != "" {
 		stats = newScopeStats(cmd.Process.Pid, unit)
 	}
 	stopSampler := startSupervisorSampler(os.Getpid(), id, stats)
 	stopIdle := startIdleWatch(jobsDir, id, os.Getpid(), job.Log)
 	stopReaper := func() {}
 	if supervisorAdopts {
 		stopReaper = startReaper(cmd.Process.Pid)
 	}
 	waitErr := cmd.Wait()
 	stopIdle()
 	stopReaper()
 	var leftovers []ProcRef
 	if supervisorAdopts {
 		reapRest(cmd.Process.Pid)
 		leftovers = listLeftovers(job, cmd.Process.Pid)
 	}
 	sampled, sampledTotal := stopSampler()
 	code = exitStatus(cmd.ProcessState)
 	if waitErr != nil && cmd.ProcessState == nil {
 		fmt.Fprintf(log, "spindle: wait: %v\n", waitErr)
 	}
 	peak, cpu := usage(cmd.ProcessState)
 	peak = max(peak, sampled)
 	if unit != "" {
 		if finishScope(unit, stats.oomKill, memKB, log) {
 			if err := update(jobsDir, id, func(j *Job) { j.OOMKilled = true }); err != nil {
 				return code, err
 			}
 		}
 	}
 	if sampledTotal > peak {
 		if err := update(jobsDir, id, func(j *Job) { j.PeakTotalRSSKB = sampledTotal }); err != nil {
 			return code, err
 		}
 	}
 	return code, endJob(jobsDir, id, code, peak, cpu, leftovers...)
 }
 
 // restampQueued sets the record's Tree to a fresh snapshot of the job's dir
 // when the job waited in the queue (QueuedAt set), so the job is keyed to the
 // tree it runs against rather than the one it was queued with. A job marked
 // Stopped, or a cancelled supervisor, is skipped: its child never starts. On a
 // snapshot error the old tree stays, and the failure goes to the job log and
 // to the record's RestampError, where `spindle jobs --json` shows it.
@@ -950,10 +970,31 @@ func aliveParent(jobsDir string) string {
 	for _, a := range ancestorsOf(os.Getpid()) {
 		if a == rec.SupervisorPID && procStart(a) == rec.SupervisorStart {
 			isAncestor = true
 		}
 	}
 	if !isAncestor {
 		return ""
 	}
 	return id + "@" + run
 }
+
+// withEnv returns base without every entry whose name (the text before the
+// first "=") is set in set, then set appended in order.
+func withEnv(base, set []string) []string {
+	if len(set) == 0 {
+		return base
+	}
+	names := make(map[string]bool, len(set))
+	for _, e := range set {
+		name, _, _ := strings.Cut(e, "=")
+		names[name] = true
+	}
+	out := make([]string, 0, len(base)+len(set))
+	for _, e := range base {
+		name, _, _ := strings.Cut(e, "=")
+		if !names[name] {
+			out = append(out, e)
+		}
+	}
+	return append(out, set...)
+}
