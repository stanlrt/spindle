// Package jobs runs long commands as supervised background jobs. Each job has
// a detached supervisor process that runs the command in its own process
// group, logs its output and records the exit. Jobs are stopped only through
// the PIDs and PGID recorded in the job record.
package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/stanlrt/spindle/internal/flock"
	"github.com/stanlrt/spindle/internal/gitx"
	"github.com/stanlrt/spindle/internal/pathclass"
)

const (
	recordExt = ".json"
	logExt    = ".log"
	lockWait  = 5 * time.Second
	lockPoll  = 50 * time.Millisecond

	// stoppedExitCode is recorded when Stop ends a job: 128 + SIGTERM.
	stoppedExitCode = 143
	// notFoundExitCode is recorded when the child cannot be started.
	notFoundExitCode = 127
	// admitDeniedExitCode is recorded when Admit returns an error.
	admitDeniedExitCode = 125
	// stopGraceLimit bounds the wait for a terminated supervisor to exit.
	stopGraceLimit = 5 * time.Second
)

// startHook, when non-nil, is called by Start while it holds the job lock,
// after the supervisor started and before its pid is recorded. Tests only.
var startHook func(jobsDir, id string)

// hookWait bounds how long the supervisor waits for Options.OnExit or OnIdle.
// Tests lower it.
var hookWait = 2 * time.Second

// hookLog receives the message for a panic in OnExit, OnIdle or IdleAfter.
var hookLog io.Writer = os.Stderr

func defaultSupervisorCommand(jobsDir, id string) (*exec.Cmd, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("jobs: locate executable: %w", err)
	}
	return exec.Command(exe, superviseName, jobsDir, id), nil
}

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
}

// Start records a new job, starts its supervisor detached and returns at once.
// deadline is the job's budget. Start itself accepts zero, which means no
// deadline, but `spindle run` rejects a non-positive deadline. run is the run
// token (see RunToken); the job's environment carries it, the step, the job id
// and the owner (see Options.Owner). The record's
// Deadline stays zero until the child starts; the supervisor then sets it to
// start + budget, so queue time does not use the budget up.
func (o *Options) Start(jobsDir, run, step string, argv []string, dir, tree string, deadline time.Duration) (*Job, error) {
	return o.StartExclusive(jobsDir, run, step, argv, dir, tree, deadline, nil)
}

// StartExclusive is Start with exclusive names: the supervisor takes each
// lock (see ValidExclusive for the names) before Admit and the child, and
// keeps it until it returns. A name the parent job holds (SPINDLE_EXCLUSIVE,
// with the parent alive in jobsDir) is not locked again, so a nested job
// never waits on its own parent.
func (o *Options) StartExclusive(jobsDir, run, step string, argv []string, dir, tree string, deadline time.Duration, names []string) (*Job, error) {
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
	owner := ownerString(o.Owner())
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
		}
	})
	if err != nil {
		return nil, err
	}
	id := job.ID

	supervisor := o.SupervisorCommand
	if supervisor == nil {
		supervisor = defaultSupervisorCommand
	}
	cmd, err := supervisor(jobsDir, id)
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
func (o *Options) Supervise(ctx context.Context, jobsDir, id string) int {
	code, err := o.supervise(ctx, jobsDir, id)
	if err != nil {
		msg := fmt.Sprintf("spindle: supervise %s: %v", id, err)
		fmt.Fprintln(os.Stderr, msg)
		appendLog(filepath.Join(jobsDir, id+logExt), msg)
	}
	if o.OnExit != nil {
		if job, err := Get(jobsDir, id); err == nil && job.Ended != nil && job.PID > 0 {
			callHook("OnExit", o.OnExit, job)
		}
	}
	return code
}

// callHook runs the hook fn, named name in a panic message, on a copy of
// job. It recovers a panic and gives up after hookWait, so the supervisor
// can always finish.
func callHook(name string, fn func(*Job), job Job) {
	select {
	case <-callHookAsync(name, fn, job):
	case <-time.After(hookWait):
	}
}

// callHookAsync starts fn on a copy of job in its own goroutine, recovering
// a panic, and returns a channel closed when the call returns.
func callHookAsync(name string, fn func(*Job), job Job) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer func() {
			if r := recover(); r != nil {
				fmt.Fprintf(hookLog, "spindle: %s panicked for %s: %v\n", name, job.ID, r)
			}
		}()
		fn(&job)
	}()
	return done
}

// appendLog adds one line to an existing log file. A missing log is skipped.
func appendLog(path, line string) {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintln(f, line)
}

func (o *Options) supervise(ctx context.Context, jobsDir, id string) (int, error) {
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
		release, code, done, err := o.takeExclusive(ctx, jobsDir, job, log)
		defer release()
		if done {
			return code, err
		}
	}

	var memKB int64
	var mode string
	if o.Admit != nil {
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
		if err := o.Admit(ctx, &snapshot); err != nil {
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
	cmd.Env = withExclusive(tagEnv(os.Environ(), job), job.Exclusive, job.ExclusiveInherited, splitNames(os.Getenv(envExclusive)))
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
	stopIdle := o.startIdleWatch(jobsDir, id, os.Getpid(), job.Log)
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
func restampQueued(ctx context.Context, jobsDir, id string, job *Job, log io.Writer) {
	if ctx.Err() != nil {
		return
	}
	rec, err := Get(jobsDir, id)
	if err != nil || rec.QueuedAt == nil || rec.Stopped || rec.Dir == "" {
		return
	}
	tree, err := snapshotDir(ctx, rec.Dir)
	if err == nil {
		err = update(jobsDir, id, func(j *Job) { j.Tree = tree })
	}
	if err != nil {
		restampFailed(jobsDir, id, rec.Tree, err, log)
		return
	}
	job.Tree = tree
}

// restampFailed keeps the queued tree and records why the restamp failed. A
// failure to record it goes to the job log too.
func restampFailed(jobsDir, id, tree string, cause error, log io.Writer) {
	msg := fmt.Sprintf("restamp: keeping tree %s: %v", tree, cause)
	fmt.Fprintf(log, "spindle: %s\n", msg)
	if err := update(jobsDir, id, func(j *Job) { j.RestampError = msg }); err != nil {
		fmt.Fprintf(log, "spindle: restamp error not recorded: %v\n", err)
	}
}

func snapshotDir(ctx context.Context, dir string) (string, error) {
	repo, err := gitx.Open(dir)
	if err != nil {
		return "", err
	}
	return repo.Snapshot(ctx)
}

// listLeftovers names the processes still running below the supervisor after
// the main child exited. Nothing is killed here: they stay for `done` and the
// sweep.
func listLeftovers(job Job, mainPID int) []ProcRef {
	procs, err := listBelow(os.Getpid())
	if err != nil {
		return nil
	}
	return leftoverRefs(procs, os.Getpid(), mainPID, job)
}

// markStoppedIfCancelled reports whether job id is stopped. When ctx is
// cancelled but the record is not yet Stopped, it marks it so.
func markStoppedIfCancelled(ctx context.Context, jobsDir, id string) (bool, error) {
	stopped := false
	err := update(jobsDir, id, func(j *Job) {
		if ctx.Err() != nil {
			j.Stopped = true
		}
		stopped = j.Stopped
	})
	return stopped, err
}

// startChild starts cmd under the job lock, so a Stop that marked the job
// stopped first wins. It records the child's PID, PGID and start time, and
// sets the deadline (start + budget) at this moment. memKB and mode, the
// values Admit set, and unit, the scope cmd runs in, go into the record with
// them. started is false when the job ended before the child ran; code then
// holds the exit code already recorded.
func startChild(jobsDir, id string, cmd *exec.Cmd, unit string, memKB int64, mode string, log *os.File) (started bool, code int, err error) {
	unlock, err := lockJob(jobsDir, id)
	if err != nil {
		return false, 1, err
	}
	defer unlock()
	rec, err := readRecord(jobsDir, id)
	if err != nil {
		return false, 1, err
	}
	if rec.Stopped {
		fmt.Fprintln(log, "spindle: stopped before the child started")
		return false, stoppedExitCode, endJobLocked(jobsDir, id, stoppedExitCode, 0, 0)
	}
	if err := cmd.Start(); err != nil {
		fmt.Fprintf(log, "spindle: start %s: %v\n", cmd.Args[0], err)
		return false, notFoundExitCode, endJobLocked(jobsDir, id, notFoundExitCode, 0, 0)
	}
	pid := cmd.Process.Pid
	rec.PID = pid
	rec.PGID = pid
	rec.ChildStart = procStart(pid)
	rec.MemoryMaxKB = memKB
	rec.ScopeMode = mode
	rec.Scope = unit
	now := time.Now()
	rec.ChildStarted = &now
	rec.QueueReason = ""
	if rec.Budget > 0 {
		rec.Deadline = now.Add(rec.Budget)
	}
	if err := writeRecord(jobsDir, rec); err != nil {
		// The child is not recorded, so nothing else can stop it. Kill the
		// process we just started.
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return false, 1, err
	}
	return true, 0, nil
}

// endJob records the exit of job id, with the processes left running below
// the supervisor.
func endJob(jobsDir, id string, code int, peakRSSKB int64, cpuSeconds float64, leftovers ...ProcRef) error {
	unlock, err := lockJob(jobsDir, id)
	if err != nil {
		return err
	}
	defer unlock()
	return endJobLocked(jobsDir, id, code, peakRSSKB, cpuSeconds, leftovers...)
}

// endJobLocked is endJob for a caller that already holds the job lock.
func endJobLocked(jobsDir, id string, code int, peakRSSKB int64, cpuSeconds float64, leftovers ...ProcRef) error {
	rec, err := readRecord(jobsDir, id)
	if err != nil {
		return err
	}
	now := time.Now()
	rec.Ended = &now
	rec.ExitCode = &code
	rec.PeakRSSKB = peakRSSKB
	rec.CPUSeconds = cpuSeconds
	if len(leftovers) > 0 {
		rec.Leftovers = leftovers
	}
	return writeRecord(jobsDir, rec)
}

// Get reads the record of job id.
func Get(jobsDir, id string) (Job, error) {
	if !validID(id) {
		return Job{}, fmt.Errorf("jobs: invalid job id %q", id)
	}
	return readRecord(jobsDir, id)
}

// List returns every job record in jobsDir, oldest first. A missing directory
// holds no jobs.
func List(jobsDir string) ([]Job, error) {
	entries, err := os.ReadDir(jobsDir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("jobs: read %s: %w", jobsDir, err)
	}
	var out []Job
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, recordExt) {
			continue
		}
		id := strings.TrimSuffix(name, recordExt)
		if !validID(id) {
			continue
		}
		job, err := readRecord(jobsDir, id)
		if err != nil {
			return nil, err
		}
		out = append(out, job)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].Started.Equal(out[j].Started) {
			return out[i].Started.Before(out[j].Started)
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

// Alive reports whether the job has not ended and either its supervisor or
// its child still runs. The start times guard against PID reuse.
func Alive(job Job) bool {
	return job.Ended == nil && (supervisorAlive(job) || childAlive(job))
}

// PIDAlive reports whether pid runs and still has the start token start, as
// ProcStart returned it. The token guards against PID reuse, so callers pass
// the token they recorded with the PID (unlike the one-argument pidAlive).
func PIDAlive(pid int, start string) bool {
	return pidAlive(pid) && procStart(pid) == start
}

// ProcStart returns a token that is stable for the life of pid, or "" when
// it is unknown.
func ProcStart(pid int) string { return procStart(pid) }

func supervisorAlive(job Job) bool {
	if !pidAlive(job.SupervisorPID) {
		return false
	}
	return procStart(job.SupervisorPID) == job.SupervisorStart
}

func childAlive(job Job) bool {
	if !pidAlive(job.PID) {
		return false
	}
	return procStart(job.PID) == job.ChildStart
}

// State names the job's condition at time now.
func State(job Job, now time.Time) string {
	switch {
	case job.Ended != nil && job.Stopped:
		return StateStopped
	case job.Ended != nil:
		if job.ExitCode == nil {
			return StateExited + " ?"
		}
		return fmt.Sprintf(StateExited+" %d", *job.ExitCode)
	case job.Stopped:
		return StateStopped
	case !supervisorAlive(job) && !childAlive(job):
		return StateLost
	case job.PID == 0 && job.QueuedAt != nil:
		return StateQueued
	case !job.Deadline.IsZero() && now.After(job.Deadline):
		return StateDeadlineMissed
	default:
		return StateRunning
	}
}

// Stop ends a job through its recorded PGID (after SIGTERM, five seconds,
// then SIGKILL) and waits (up to stopGraceLimit) for its supervisor to exit
// so the record is settled and nothing still writes to jobsDir. A job that has
// not started its child is marked stopped, so its supervisor never starts the
// child. A job that has ended is left alone.
func Stop(jobsDir, id string) error {
	if _, err := Get(jobsDir, id); err != nil {
		return err
	}
	unlock, err := lockJob(jobsDir, id)
	if err != nil {
		return err
	}
	rec, err := readRecord(jobsDir, id)
	if err != nil {
		unlock()
		return err
	}
	if rec.Ended != nil {
		unlock()
		waitSupervisorGone(rec, stopGraceLimit)
		return nil
	}
	if rec.PID == 0 {
		rec.Stopped = true
		err = writeRecord(jobsDir, rec)
		unlock()
		if err != nil {
			return err
		}
		return stopBeforeChild(jobsDir, id, rec)
	}
	unlock()

	if procStart(rec.PID) == rec.ChildStart {
		if g := newGuard(); g.refusesPID(rec.PID) || g.refusesPID(rec.PGID) {
			g.log(rec.PID)
			return fmt.Errorf("jobs: stop %s: refused to signal %d (owner or ancestor)", id, rec.PID)
		}
	}
	if procStart(rec.PID) != rec.ChildStart {
		// The recorded PID now belongs to something else, or the child is gone.
		// Never signal it; mark the job only.
		if err := update(jobsDir, id, func(j *Job) { j.Stopped = true }); err != nil {
			return err
		}
		// The child is gone, so its cgroup cannot be read; the user manager
		// still knows the scope's own cgroup, and escapees may live in it.
		if err := errors.Join(killJobProcs(jobsDir, rec), killScopePath(jobsDir, rec, scopePathViaSystemd(rec.Scope))); err != nil {
			return err
		}
		waitSupervisorGone(rec, stopGraceLimit)
		return finishStop(jobsDir, id)
	}
	// The scope's cgroup is read while the child still exists; once the
	// scope is checked to be the job's own unit it is killed last, after the
	// group's SIGTERM and the descendant sweep.
	scopePath := scopePathOf(rec.PID, rec.Scope)
	termErr := terminateChild(rec)
	if err := errors.Join(termErr, killJobProcs(jobsDir, rec), killScopePath(jobsDir, rec, scopePath)); err != nil {
		return fmt.Errorf("jobs: stop %s: %w", id, err)
	}
	if err := update(jobsDir, id, func(j *Job) { j.Stopped = true }); err != nil {
		return err
	}
	waitSupervisorGone(rec, stopGraceLimit)
	return finishStop(jobsDir, id)
}

// killJobProcs ends the job's own processes that outlive its process group:
// its live descendants (below the supervisor, setsid and double-forked ones
// included), its recorded leftovers, and every process carrying its tag. It
// follows the group kill, so a descendant that left the group is still
// found. The supervisor itself is spared, so it can record the end. A
// process of another alive job (a nested job) is never touched.
func killJobProcs(jobsDir string, rec Job) error {
	skip := func(p TagProc) bool {
		return p.PID == rec.SupervisorPID && startOf(&p) == rec.SupervisorStart
	}
	_, err := killTagged(jobsDir, Selector{Run: rec.Run, Job: rec.ID}, stopGraceLimit, skip)
	return err
}

// stopBeforeChild ends a job whose child has not started: it terminates the
// recorded supervisor, if one still runs, and records the end.
func stopBeforeChild(jobsDir, id string, rec Job) error {
	if supervisorAlive(rec) {
		if g := newGuard(); g.refusesPID(rec.SupervisorPID) {
			g.log(rec.SupervisorPID)
			return fmt.Errorf("jobs: stop %s: refused to signal %d (owner or ancestor)", id, rec.SupervisorPID)
		}
		if err := terminateSupervisor(rec); err != nil {
			return fmt.Errorf("jobs: stop %s: %w", id, err)
		}
		if !waitSupervisorGone(rec, stopGraceLimit) {
			return fmt.Errorf("jobs: stop %s: supervisor %d did not exit", id, rec.SupervisorPID)
		}
	}
	return finishStop(jobsDir, id)
}

// finishStop marks the job stopped and, when no supervisor is left to do it,
// records the end itself.
func finishStop(jobsDir, id string) error {
	unlock, err := lockJob(jobsDir, id)
	if err != nil {
		return err
	}
	defer unlock()
	j, err := readRecord(jobsDir, id)
	if err != nil {
		return err
	}
	changed := false
	if !j.Stopped {
		j.Stopped = true
		changed = true
	}
	if j.Ended == nil && !supervisorAlive(j) {
		now := time.Now()
		code := stoppedExitCode
		j.Ended = &now
		j.ExitCode = &code
		changed = true
	}
	if !changed {
		return nil
	}
	return writeRecord(jobsDir, j)
}

// waitSupervisorGone polls until job's recorded supervisor stops running (or
// its PID is reused) or limit passes.
func waitSupervisorGone(job Job, limit time.Duration) bool {
	if job.SupervisorPID <= 0 || job.SupervisorPID == os.Getpid() {
		return true
	}
	deadline := time.Now().Add(limit)
	for supervisorAlive(job) {
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(lockPoll)
	}
	return true
}

// waitPIDGone polls until pid stops running or limit passes.
func waitPIDGone(pid int, limit time.Duration) bool {
	deadline := time.Now().Add(limit)
	for pidAlive(pid) {
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(lockPoll)
	}
	return true
}

// signature is argv joined with spaces. Absolute arguments inside the
// repository that holds dir are shown relative to its root.
func signature(argv []string, dir string) string {
	root := ""
	if dir != "" {
		if repo, err := gitx.Open(dir); err == nil {
			root = repo.Root
		}
	}
	parts := make([]string, len(argv))
	for i, a := range argv {
		parts[i] = a
		if root == "" || !filepath.IsAbs(a) {
			continue
		}
		rel, err := filepath.Rel(root, a)
		if err != nil || pathclass.Escapes(rel) {
			continue
		}
		parts[i] = rel
	}
	return strings.Join(parts, " ")
}

func validID(id string) bool {
	if len(id) < 2 || id[0] != 'j' {
		return false
	}
	for _, r := range id[1:] {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'z') {
			return false
		}
	}
	return true
}

func recordPath(jobsDir, id string) string {
	return filepath.Join(jobsDir, id+recordExt)
}

func lockPath(jobsDir, id string) string {
	return filepath.Join(jobsDir, id+".lock")
}

// createRecord claims an unused ID by creating its record exclusively: the
// record is written to a temp file, then linked into place, so it exists
// complete or not at all, and two starts in one millisecond get different IDs.
func createRecord(jobsDir string, build func(id string) Job) (Job, error) {
	ms := time.Now().UnixMilli()
	for {
		job := build("j" + strconv.FormatInt(ms, 36))
		tmp, err := writeTemp(jobsDir, job)
		if err != nil {
			return Job{}, err
		}
		err = os.Link(tmp, recordPath(jobsDir, job.ID))
		os.Remove(tmp)
		switch {
		case err == nil:
			return job, nil
		case !errors.Is(err, fs.ErrExist):
			return Job{}, fmt.Errorf("jobs: claim id: %w", err)
		}
		ms++
	}
}

// lockJob takes the job's kernel lock on <jobsDir>/<id>.lock, waiting up to
// lockWait. The kernel drops it when the holder dies.
func lockJob(jobsDir, id string) (func(), error) {
	unlock, err := flock.Lock(lockPath(jobsDir, id), lockWait)
	if err != nil {
		return nil, fmt.Errorf("jobs: %s: %w", id, err)
	}
	return unlock, nil
}

// update applies fn to the record of job id as one read-modify-write under the
// job lock, so concurrent writers never drop each other's fields.
func update(jobsDir, id string, fn func(*Job)) error {
	unlock, err := lockJob(jobsDir, id)
	if err != nil {
		return err
	}
	defer unlock()
	job, err := readRecord(jobsDir, id)
	if err != nil {
		return err
	}
	fn(&job)
	return writeRecord(jobsDir, job)
}

func readRecord(jobsDir, id string) (Job, error) {
	b, err := os.ReadFile(recordPath(jobsDir, id))
	if err != nil {
		return Job{}, fmt.Errorf("jobs: read %s: %w", id, err)
	}
	var job Job
	if err := json.Unmarshal(b, &job); err != nil {
		return Job{}, fmt.Errorf("jobs: parse %s: %w", id, err)
	}
	return job, nil
}

// writeRecord replaces the record atomically: a temp file, then rename.
func writeRecord(jobsDir string, job Job) error {
	tmp, err := writeTemp(jobsDir, job)
	if err != nil {
		return err
	}
	if err := os.Rename(tmp, recordPath(jobsDir, job.ID)); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("jobs: write %s: %w", job.ID, err)
	}
	return nil
}

// writeTemp writes job to a new temp file in jobsDir and returns its path.
func writeTemp(jobsDir string, job Job) (string, error) {
	b, err := json.MarshalIndent(job, "", "  ")
	if err != nil {
		return "", fmt.Errorf("jobs: encode %s: %w", job.ID, err)
	}
	f, err := os.CreateTemp(jobsDir, job.ID+".tmp-*")
	if err != nil {
		return "", fmt.Errorf("jobs: write %s: %w", job.ID, err)
	}
	tmp := f.Name()
	_, werr := f.Write(append(b, '\n'))
	cerr := f.Close()
	if err := errors.Join(werr, cerr); err != nil {
		os.Remove(tmp)
		return "", fmt.Errorf("jobs: write %s: %w", job.ID, err)
	}
	return tmp, nil
}

// SetQueueReason records why job j waits for admission, as one locked update
// of its record. The jobs directory is the directory of j.Log.
func SetQueueReason(j *Job, reason string) error {
	if err := update(filepath.Dir(j.Log), j.ID, func(r *Job) { r.QueueReason = reason }); err != nil {
		return err
	}
	j.QueueReason = reason
	return nil
}

// aliveParent reads the job tags this process inherited, before tagEnv
// replaces them, and returns "<id>@<run token>" when they name a job of
// jobsDir that is still alive (supervisor or child, by pid and start token)
// and whose supervisor is an ancestor of this process.
// It returns "" for a dead, unknown or absent job.
func aliveParent(jobsDir string) string {
	id, run := os.Getenv(envJob), os.Getenv(envRun)
	if id == "" || run == "" {
		return ""
	}
	rec, found, alive := jobLive(jobsDir, id)
	if !found || !alive || rec.Run != run {
		return ""
	}
	// The environment alone proves nothing (it can be copied): the parent's
	// supervisor, pid and start token, must be an ancestor of this process.
	if rec.SupervisorPID <= 0 || rec.SupervisorStart == "" {
		return ""
	}
	isAncestor := false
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
