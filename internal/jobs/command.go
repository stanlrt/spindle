package jobs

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
	"github.com/stanlrt/spindle/internal/flock"
	"github.com/stanlrt/spindle/internal/gitx"
	"github.com/stanlrt/spindle/internal/pathclass"
	"github.com/stanlrt/spindle/internal/workspace"
)

const superviseName = "__supervise"

// RunCommand is `spindle run [--step ID] [--deadline 20m] [--exclusive NAME]... -- CMD...`.
func RunCommand() cli.Command {
	return cli.Command{
		Name:    "run",
		Summary: "run a command as a tracked background job",
		Run:     runMain,
	}
}

// SuperviseCommand is the hidden `__supervise <jobs-dir> <id>` command that
// `spindle run` uses to start a job's supervisor.
func SuperviseCommand() cli.Command {
	return cli.Command{
		Name:   superviseName,
		Hidden: true,
		Run:    superviseMain,
	}
}

// JobsCommand is `spindle jobs [--json]`.
func JobsCommand() cli.Command {
	return cli.Command{
		Name:    "jobs",
		Summary: "list jobs with their state",
		Run:     jobsMain,
	}
}

// StopCommand is `spindle stop <job-id>`.
func StopCommand() cli.Command {
	return cli.Command{
		Name:    "stop",
		Summary: "stop a running job by its recorded process group",
		Run:     stopMain,
	}
}

// LogsCommand is `spindle logs <job-id> [--tail N]`.
func LogsCommand() cli.Command {
	return cli.Command{
		Name:    "logs",
		Summary: "print a job's output",
		Run:     logsMain,
	}
}

func superviseMain(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	MarkCloseOnExec()
	if len(args) != 2 {
		fmt.Fprintf(stderr, "usage: spindle %s <jobs-dir> <id>\n", superviseName)
		return 2
	}
	return Supervise(ctx, args[0], args[1])
}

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
	flags.Usage = func() {
		fmt.Fprintln(stderr, "usage: spindle run [--step ID] [--deadline 20m] [--exclusive NAME]... -- CMD [ARG...]")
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
		if !checkDiskBeforeStart(wd, stderr) {
			unlock()
			return 1
		}
		job, err := StartExclusive(dirs[0], run, *step, argv, wd, tree, *deadline, exclusive)
		unlock()
		return reportStart(stdout, stderr, dirs[0], job, err)
	}
	if !checkDiskBeforeStart(wd, stderr) {
		return 1
	}
	job, err := StartExclusive(dirs[0], run, *step, argv, wd, tree, *deadline, exclusive)
	return reportStart(stdout, stderr, dirs[0], job, err)
}

// checkDiskBeforeStart runs the disk check for a job that starts in wd. It
// prints a refusal and returns false when the job must not start; a check
// that could not run prints a warning and returns true.
func checkDiskBeforeStart(wd string, stderr io.Writer) bool {
	refuse, warn := diskGate(wd)
	if refuse != "" {
		fmt.Fprintf(stderr, "spindle run: %s\n", refuse)
		return false
	}
	if warn != "" {
		fmt.Fprintf(stderr, "spindle run: warning: %s\n", warn)
	}
	return true
}

// reportStart prints the outcome of a job start: the error, or the job with
// its child pid once recorded.
func reportStart(stdout, stderr io.Writer, dir string, job *Job, err error) int {
	if err != nil {
		fmt.Fprintf(stderr, "spindle run: %v\n", err)
		return 1
	}
	pid, queued := awaitStart(dir, job.ID, time.Second)
	switch {
	case pid > 0:
		fmt.Fprintf(stdout, "job %s started (pid %d), log %s\n", job.ID, pid, job.Log)
	case queued:
		fmt.Fprintf(stdout, "job %s queued (supervisor pid %d), log %s\n", job.ID, job.SupervisorPID, job.Log)
	default:
		fmt.Fprintf(stdout, "job %s started (supervisor pid %d, child pid not yet recorded), log %s\n", job.ID, job.SupervisorPID, job.Log)
	}
	return 0
}

// awaitStart polls the record until the child PID is recorded, the job is
// queued for admission, or limit passes. A queued job returns at once.
func awaitStart(dir, id string, limit time.Duration) (pid int, queued bool) {
	deadline := time.Now().Add(limit)
	for {
		if j, err := Get(dir, id); err == nil {
			if j.PID > 0 {
				return j.PID, false
			}
			if j.QueuedAt != nil {
				return 0, true
			}
		}
		if time.Now().After(deadline) {
			return 0, false
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// stateText is State, with the queue reason appended for a queued job.
func stateText(j Job, now time.Time) string {
	s := State(j, now)
	if s == "queued" && j.QueueReason != "" {
		return fmt.Sprintf("queued (%s)", j.QueueReason)
	}
	return s
}

// exclusiveText is `excl=a,^b` for a job that holds names a and inherits b,
// or "" for a job with none.
func exclusiveText(j Job) string {
	names := slices.Clone(j.Exclusive)
	for _, n := range j.ExclusiveInherited {
		names = append(names, "^"+n)
	}
	if len(names) == 0 {
		return ""
	}
	return "excl=" + strings.Join(names, ",")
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

			Exclusive          []string `json:"exclusive,omitempty"`
			ExclusiveInherited []string `json:"exclusive_inherited,omitempty"`
			RestampError       string   `json:"restamp_error,omitempty"`
		}
		rows := make([]row, 0, len(all))
		for _, j := range all {
			rows = append(rows, row{j.ID, j.Step, State(j, now), j.QueueReason, j.Started, j.Argv, j.Log, j.Exclusive, j.ExclusiveInherited, j.RestampError})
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

func stopMain(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := newFlagSet("stop", stderr)
	step := flags.String("step", "", "stop every job and tagged process of this step")
	pos, err := parseArgs(flags, args)
	if err != nil || (*step == "") == (len(pos) != 1) || (*step != "" && len(pos) != 0) {
		fmt.Fprintln(stderr, "usage: spindle stop <job-id> | spindle stop --step <step-id>")
		return 2
	}
	repo, _, err := openHere()
	if err != nil {
		fmt.Fprintf(stderr, "spindle stop: %v\n", err)
		return 1
	}
	dirs, run, err := jobDirsAndToken(repo.Root)
	if err != nil {
		fmt.Fprintf(stderr, "spindle stop: %v\n", err)
		return 1
	}
	if *step != "" {
		return stopStep(run, dirs, *step, stdout, stderr)
	}
	id := pos[0]
	dir, job, err := findJob(dirs, id)
	if err != nil {
		fmt.Fprintf(stderr, "spindle stop: %v\n", err)
		return 1
	}
	wasAlive := Alive(job)
	if err := Stop(dir, id); err != nil {
		fmt.Fprintf(stderr, "spindle stop: %v\n", err)
		return 1
	}
	if wasAlive {
		fmt.Fprintf(stdout, "stopped job %s\n", id)
	} else {
		fmt.Fprintf(stdout, "job %s already ended\n", id)
	}
	return 0
}

// stopStep stops every alive job of step, then kills the tagged processes the
// step left behind.
func stopStep(run string, dirs []string, step string, stdout, stderr io.Writer) int {
	stopped := 0
	for _, d := range dirs {
		js, err := List(d)
		if err != nil {
			fmt.Fprintf(stderr, "spindle stop: %v\n", err)
			return 1
		}
		for _, j := range js {
			// A scratch dir is shared by every run: only this run's jobs stop.
			if j.Step != step || j.Run != run || !Alive(j) {
				continue
			}
			if err := Stop(d, j.ID); err != nil {
				fmt.Fprintf(stderr, "spindle stop: %v\n", err)
				return 1
			}
			stopped++
		}
	}
	killed, err := KillTagged(dirs[0], Selector{Run: run, Step: step}, 5*time.Second)
	if err != nil {
		fmt.Fprintf(stderr, "spindle stop: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "stopped step %s: %d jobs, %d leftover processes\n", step, stopped, killed)
	return 0
}

func logsMain(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := newFlagSet("logs", stderr)
	tail := flags.Int("tail", 0, "print only the last N lines (0 for all)")
	pos, err := parseArgs(flags, args)
	if err != nil || len(pos) != 1 || *tail < 0 {
		fmt.Fprintln(stderr, "usage: spindle logs <job-id> [--tail N]")
		return 2
	}
	id := pos[0]
	repo, _, err := openHere()
	if err != nil {
		fmt.Fprintf(stderr, "spindle logs: %v\n", err)
		return 1
	}
	dirs, err := JobDirs(repo.Root)
	if err != nil {
		fmt.Fprintf(stderr, "spindle logs: %v\n", err)
		return 1
	}
	_, job, err := findJob(dirs, id)
	if err != nil {
		fmt.Fprintf(stderr, "spindle logs: %v\n", err)
		return 1
	}
	data, err := os.ReadFile(job.Log)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		fmt.Fprintf(stderr, "spindle logs: %v\n", err)
		return 1
	}
	stdout.Write(tailLines(data, *tail))
	return 0
}

// tailLines returns the last n lines of b. n <= 0 returns b whole.
func tailLines(b []byte, n int) []byte {
	if n <= 0 {
		return b
	}
	lines := bytes.SplitAfter(b, []byte("\n"))
	if len(lines) > 0 && len(lines[len(lines)-1]) == 0 {
		lines = lines[:len(lines)-1]
	}
	if len(lines) <= n {
		return b
	}
	return bytes.Join(lines[len(lines)-n:], nil)
}

func newFlagSet(name string, stderr io.Writer) *flag.FlagSet {
	flags := flag.NewFlagSet(name, flag.ContinueOnError)
	flags.SetOutput(stderr)
	return flags
}

// parseArgs parses flags that may follow positional arguments, such as
// `logs <id> --tail 5`.
func parseArgs(fs *flag.FlagSet, args []string) ([]string, error) {
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		args = fs.Args()
		if len(args) == 0 {
			return pos, nil
		}
		pos = append(pos, args[0])
		args = args[1:]
	}
}

var (
	runRootMu sync.Mutex
	runRoot   func(cwd string) (string, bool, error)
)

// RegisterRunRoot stores f as the process-wide finder of the bound run's
// root, replacing any earlier one. f gets the working directory and returns
// the root of the run bound to it; ok is false when none is bound. A nil f
// removes the finder. The jobs commands use the found root, so a run line
// typed in another checkout reaches the run's worktree.
func RegisterRunRoot(f func(cwd string) (string, bool, error)) {
	runRootMu.Lock()
	defer runRootMu.Unlock()
	runRoot = f
}

// openHere opens the repository of the bound run, if the registered finder
// finds one, else the git repository that contains the working directory.
// The returned directory is where a job starts: the working directory when it
// lies inside the repository, else the bound run's root. A found run counts
// even when the finder also returns an error (a failed sweep), as in
// engine.cwdRoot. A finder error with no run, or a found root that does not
// open, falls back to the working directory.
func openHere() (*gitx.Repo, string, error) {
	wd, err := os.Getwd()
	if err != nil {
		return nil, "", err
	}
	runRootMu.Lock()
	find := runRoot
	runRootMu.Unlock()
	if find != nil {
		if root, ok, _ := find(wd); ok {
			if repo, err := gitx.Open(root); err == nil {
				if !within(repo.Root, wd) {
					wd = repo.Root
				}
				return repo, wd, nil
			}
		}
	}
	repo, err := gitx.Open(wd)
	if err != nil {
		return nil, "", err
	}
	return repo, wd, nil
}

// within reports whether dir is root or lies below it. dir is resolved
// through symlinks first, since root comes from git with symlinks resolved
// while os.Getwd may keep them.
func within(root, dir string) bool {
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		dir = real
	}
	rel, err := filepath.Rel(root, dir)
	return err == nil && !pathclass.Escapes(rel)
}

// JobDirs lists the job directories of a repository. The first entry is where
// new jobs go: <run dir>/jobs when a run is current, else <scratch>/jobs.
// The scratch directory is always last, so jobs started before a run began
// stay visible.
func JobDirs(root string) ([]string, error) {
	dirs, _, err := jobDirsAndToken(root)
	return dirs, err
}

// jobDirsAndToken is JobDirs plus the run token, both derived from one read
// of the current run, so a run that becomes current in between cannot split
// them.
func jobDirsAndToken(root string) ([]string, string, error) {
	scratch, err := workspace.Scratch(root)
	if err != nil {
		return nil, "", err
	}
	dirs := []string{filepath.Join(scratch, "jobs")}
	run, ok, err := workspace.CurrentRunDir(root)
	if err != nil {
		return nil, "", err
	}
	if !ok {
		return dirs, RunToken(root, ""), nil
	}
	return append([]string{filepath.Join(run, "jobs")}, dirs...), RunToken(root, filepath.Base(run)), nil
}

// findJob returns the directory and record of job id, searching dirs in order.
func findJob(dirs []string, id string) (string, Job, error) {
	d, job, ok, err := searchJob(dirs, id)
	if err != nil {
		return "", Job{}, err
	}
	if !ok {
		return "", Job{}, fmt.Errorf("no job %q", id)
	}
	return d, job, nil
}

// searchJob returns the directory and record of job id from the first of dirs
// that holds it; ok is false when none does.
func searchJob(dirs []string, id string) (string, Job, bool, error) {
	for _, d := range dirs {
		job, err := Get(d, id)
		if err == nil {
			return d, job, true, nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", Job{}, false, err
		}
	}
	return "", Job{}, false, nil
}
