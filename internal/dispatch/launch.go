package dispatch

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/stanlrt/spindle/internal/atomicfile"
	"github.com/stanlrt/spindle/internal/executor"
	"github.com/stanlrt/spindle/internal/gitx"
	"github.com/stanlrt/spindle/internal/jobs"
	"github.com/stanlrt/spindle/internal/land"
	"github.com/stanlrt/spindle/internal/lifecycle"
	"github.com/stanlrt/spindle/internal/session"
	"github.com/stanlrt/spindle/internal/task"
	"github.com/stanlrt/spindle/internal/trunk"
	"github.com/stanlrt/spindle/internal/workspace"
)

// taskDir is where the worktree has the task as it is on trunk. Its own copy
// under docs/spindle/tasks/ is as old as the branch.
const taskDir = workspace.Dir + "/" + taskCopy

// The errors that end a launch in another way than launch_failed.
type (
	// busyError is an old session that does not end.
	busyError struct{ why string }
	// setupError is a setup command that failed.
	setupError struct{ why string }
	// refusedError is something that a person must change first.
	refusedError struct{ why string }
)

func (e busyError) Error() string    { return e.why }
func (e setupError) Error() string   { return e.why }
func (e refusedError) Error() string { return e.why }

// errNoReport ends a run that has nothing to tell.
var errNoReport = errors.New("the run has nothing to report")

func (j *job) launch(ctx context.Context) []lifecycle.Change {
	c, err := j.tryLaunch(ctx)
	run := j.effect.Run
	var busy busyError
	var setup setupError
	var refused refusedError
	var fault *session.SetupError
	switch {
	case err == nil:
	case errors.Is(err, errNoReport):
		return nil
	case errors.As(err, &busy):
		c = lifecycle.Input{Event: lifecycle.EventWorktreeBusy, Run: run, Text: busy.why}
	case errors.As(err, &setup):
		c = lifecycle.Input{Event: lifecycle.EventSetupFailed, Run: run, Text: setup.why}
	case errors.As(err, &refused):
		c = lifecycle.LaunchRefused{Run: run, Reason: refused.why}
	case errors.As(err, &fault):
		c = lifecycle.LaunchRefused{Run: run, Reason: fault.Error()}
	default:
		c = lifecycle.Input{Event: lifecycle.EventLaunchFailed, Run: run, Text: err.Error()}
	}
	return []lifecycle.Change{c}
}

// tryLaunch does the steps of a launch or resume. All of them can be repeated:
// after a crash, the next run begins again with the first one.
func (j *job) tryLaunch(ctx context.Context) (lifecycle.Change, error) {
	id := j.record.Task
	// Stop any existing session before checks that can refuse or setup runs,
	// so no old session ever runs beside setup or survives a refused launch.
	stoppedDir := j.record.Worktree
	if stoppedDir != "" || j.record.Session.ID != "" || j.record.Resume.ID != "" {
		if err := j.endSessions(ctx, stoppedDir); err != nil {
			return nil, err
		}
		j.recordBuilderMetrics(ctx, stoppedDir)
	}
	t, p, err := j.plan(j.view, id)
	if err != nil {
		return nil, refusedError{err.Error()}
	}
	if p.Harness != j.record.Harness {
		return nil, refusedError{fmt.Sprintf("the profile %q now uses harness %q instead of %q", p.Name, p.Harness, j.record.Harness)}
	}
	h, err := j.harness(j.record.Harness)
	if err != nil {
		return nil, refusedError{err.Error()}
	}
	dir, err := j.makeWorktree(ctx)
	if err != nil {
		return nil, err
	}
	if stoppedDir == "" || !samePath(dir, stoppedDir) {
		if err := j.endSessions(ctx, dir); err != nil {
			return nil, err
		}
	}
	if err := j.setUp(ctx, dir); err != nil {
		return nil, err
	}
	// No session is left that could claim from now on.
	if waits, err := claimed(j.record); err != nil || waits {
		return lifecycle.Finished{Kind: lifecycle.Launch, Run: j.effect.Run}, err
	}

	var a executor.Assignment
	var l session.Launch
	for try := range 2 {
		// Re-read trunk right before writing .spindle/task/ so a spec change
		// that arrived during a slow setup is never overwritten with old files.
		v, err := j.readView(ctx, j.trunk, j.view)
		if err != nil {
			return nil, err
		}
		j.view = v
		t, p, err = j.plan(j.view, id)
		if err != nil {
			return nil, refusedError{err.Error()}
		}
		if p.Harness != j.record.Harness {
			return nil, refusedError{fmt.Sprintf("the profile %q now uses harness %q instead of %q", p.Name, p.Harness, j.record.Harness)}
		}
		written := j.view.blobs(id)
		if err := j.outside("write the task", func() error { return j.writeTask(dir) }); err != nil {
			return nil, err
		}
		a, err = j.assignment(ctx, t, dir)
		if err != nil {
			return nil, err
		}
		head, err := j.branchHead(ctx, id, dir)
		if err != nil {
			return nil, err
		}
		// Run Prepare before Launched so a refusal never increments Attempt or
		// marks undelivered messages as Repeated.
		preview := a
		preview.Attempt, preview.Messages = j.record.Attempt+1, words(previewMessages(j.record, j.Now()))
		if _, err := j.prepare(t, p, preview); err != nil {
			return nil, refusedError{err.Error()}
		}
		launchedBlobs := written
		if j.record.Told != (lifecycle.Blobs{}) && written != j.record.Told &&
			written.Spec == j.record.Told.Spec && written.Checks == j.record.Told.Checks &&
			j.onlyPriorityChanged(ctx, j.trunk, id, j.record.Told.Task, written.Task) {
			launchedBlobs = j.record.Told
		}
		res, ok := j.apply(lifecycle.Launched{Run: j.effect.Run, Nonce: rand.Text(), Head: head, Lease: p.Lease, Blobs: launchedBlobs})
		if !ok {
			if res.Record.State == lifecycle.Starting && res.Record.Told != written {
				if res.Record.Told != j.record.Told && try == 0 {
					j.record = res.Record
					continue
				}
				j.retrySoon = true
			}
			return nil, errNoReport
		}
		j.record = res.Record
		a.Attempt, a.Messages = j.record.Attempt, words(j.record.Messages())
		if len(j.record.Corrections) == 0 {
			if reason := reopenedReason(j.view.State, id); reason != "" {
				a.Messages = append([]string{reason}, a.Messages...)
			}
		}
		l, err = j.prepare(t, p, a)
		if err != nil {
			return nil, refusedError{err.Error()}
		}
		// Export SPINDLE_TASK_PRIORITY and machine-sized SPINDLE_WORKERS into
		// the session subprocess environment.
		budget := jobs.DefaultBudget(jobs.NormalizePriority(string(t.Priority)))
		if l.Env == nil {
			l.Env = map[string]string{}
		}
		l.Env[jobs.EnvTaskPriority] = string(budget.Priority)
		l.Env[jobs.EnvWorkers] = strconv.Itoa(budget.Workers)
		if j.record.Resume == (lifecycle.Session{}) {
			if guidance := j.pluginBuilderGuidance(ctx, t, a.Base, head); guidance != "" {
				l.Prompt = strings.TrimRight(l.Prompt, "\n") + "\n\n" + guidance + "\n"
			}
		}
		break
	}
	err = j.outside("write the attempt", func() error {
		return writeFile(dir, attemptFile, attempt{
			Task: id, Attempt: j.record.Attempt, Harness: j.record.Harness, Role: roleBuilder, Nonce: j.record.Nonce,
		})
	})
	if err != nil {
		return nil, err
	}
	started, err := j.startSession(ctx, h, l, a.Messages)
	if err != nil {
		return nil, err
	}
	_ = j.outside("name the session", func() error {
		if !j.nameSession(j.record, started.ID) {
			j.Log("the id of the session could not be written into " + inWorkspace(dir, attemptFile))
		}
		return nil
	})
	return lifecycle.Started{Run: j.effect.Run, Session: lifecycle.Session{Harness: j.record.Harness, ID: started.ID}}, nil
}

// branchHead reads the tip of the task's builder branch (matching
// view.builders[id]), falling back to HEAD in dir.
func (j *job) branchHead(ctx context.Context, id, dir string) (string, error) {
	if tip, err := j.git().Git(ctx, "rev-parse", "--verify", "--quiet", "refs/heads/"+trunk.BuilderBranch(id)); err == nil && tip != "" {
		return tip, nil
	}
	return (&gitx.Repo{Root: dir}).Git(ctx, "rev-parse", "HEAD")
}

// previewMessages returns the messages that the upcoming attempt will carry,
// without mutating r.
func previewMessages(r lifecycle.Record, now time.Time) []lifecycle.Message {
	fresh := r.Resume == (lifecycle.Session{})
	var out []lifecycle.Message
	for _, m := range slices.Concat(r.Corrections, r.Notes) {
		if !m.Delivered {
			m.Repeated = m.Attempt != 0
			out = append(out, m)
		} else if fresh {
			out = append(out, m)
		}
	}
	if len(out) == 0 && !fresh {
		out = append(out, lifecycle.Message{Kind: lifecycle.GoOn, Text: "go on", At: now})
	}
	return out
}

// startSession starts a fresh session with l, or resumes the old one with the
// messages.
func (j *job) startSession(ctx context.Context, h session.Harness, l session.Launch, messages []string) (session.Ref, error) {
	ctx, cancel := j.within(ctx, j.Limits.StartWait)
	defer cancel()
	var got session.Ref
	old := j.record.Resume
	err := j.outside("start the session", func() (err error) {
		if old == (lifecycle.Session{}) {
			got, err = h.Start(ctx, l)
		} else {
			got, err = h.Send(ctx, session.Ref{Harness: old.Harness, ID: old.ID, Dir: l.Dir}, strings.Join(messages, "\n\n"))
		}
		return err
	})
	fault := (*session.SetupError)(nil)
	switch {
	case err == nil && got.ID == "":
		return got, errors.New("the harness started a session and did not name it")
	case err == nil || errors.As(err, &fault):
		return got, err
	case late(ctx):
		// The session may have come up all the same. The loop knows whether its
		// hook proof is there, and ends the wait.
		return got, errNoReport
	case old != (lifecycle.Session{}):
		return got, fmt.Errorf("the session %s could not be resumed: %w; a new one starts with: spindle task reply %s \"<text>\" --fresh", old.ID, err, j.record.Task)
	}
	return got, err
}

// words writes the messages for the agent.
func words(messages []lifecycle.Message) []string {
	var out []string
	for _, m := range messages {
		text := strings.TrimSpace(m.Text)
		switch m.Kind {
		case lifecycle.FromReply:
			text = "The user says: " + text
		case lifecycle.ClaimRefused:
			text = "Your claim to be finished was refused: " + text
		case lifecycle.SpecChanged, lifecycle.Nudge, lifecycle.MergeTrunk, lifecycle.GateReport, lifecycle.ReviewFindings, lifecycle.GoOn:
		}
		if m.Repeated {
			text += "\n(You may have got this message before.)"
		}
		out = append(out, text)
	}
	return out
}

// prepare asks the executor of the profile for the launch.
func (r *Repo) prepare(t task.Task, p Profile, a executor.Assignment) (session.Launch, error) {
	a.Task = t
	return r.Executors[p.Executor](p).Prepare(a) // readControl refuses an unknown one
}

// sample is an assignment with which prepare can be tried before a launch.
func (s *server) sample(t task.Task) executor.Assignment {
	return executor.Assignment{
		Task: t, TaskDir: taskDir, Worktree: s.worktreeOf(s.view.control, t.ID), Branch: trunk.BuilderBranch(t.ID),
		Trunk: trunkName(s.trunk), Base: s.view.Commit, Attempt: 1,
	}
}

// assignment gathers all but the messages.
func (j *job) assignment(ctx context.Context, t task.Task, dir string) (executor.Assignment, error) {
	a := executor.Assignment{Task: t, TaskDir: taskDir, Worktree: dir, Branch: trunk.BuilderBranch(t.ID), Trunk: trunkName(j.trunk)}
	base, err := j.git().Git(ctx, "merge-base", j.view.Commit, a.Branch)
	if err != nil && ctx.Err() == nil {
		base, err = j.view.Commit, nil // no common commit; a claim tells what to do
	}
	a.Base = base
	for _, need := range t.Needs {
		taskID, condName, isCond := task.SplitID(need)
		message, err := j.trunk.ClosingMessage(ctx, j.view.Commit, need)
		if err != nil {
			return a, err
		}
		inp := executor.Input{Task: need, Interface: land.ReadBack(taskID, message).Interface}
		if isCond {
			inp.Files = j.approvedPartFiles(ctx, j.trunk, j.view, taskID, condName)
			if inp.Interface == "" {
				inp.Interface = "None"
			}
		}
		a.Inputs = append(a.Inputs, inp)
	}
	return a, err
}

// childLock is the lock of the commands that prepare the worktree.
func (r *Repo) childLock(id string) string { return filepath.Join(r.dir, "children", id+".lock") }

// makeWorktree finds the worktree of the task, or creates it.
func (j *job) makeWorktree(ctx context.Context) (string, error) {
	id := j.record.Task
	branch, dir := trunk.BuilderBranch(id), cmp.Or(j.record.Worktree, j.worktreeOf(j.view.control, id))
	git := j.git()
	at := lifecycle.Worktree{Run: j.effect.Run, Branch: branch, Dir: dir}
	trees, err := listWorktrees(ctx, git)
	if err != nil {
		return "", err
	}
	if t, ok := findTree(trees, dir); ok && !t.initializing && exists(dir) {
		at.New = j.record.Worktree == ""
		return dir, j.noteWorktree(at)
	}
	// The record forgets the setup of an older worktree before there is a new one.
	at.New = true
	if err := j.noteWorktree(at); err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(j.childLock(id)), 0o755); err != nil {
		return "", err
	}
	// A git that an earlier process left behind may still work on it.
	if err := endChild(ctx, j.childLock(id)); err != nil {
		return "", err
	}
	if trees, err = listWorktrees(ctx, git); err != nil {
		return "", err
	}
	if _, ok := findTree(trees, dir); ok {
		err := j.outside("remove the broken worktree", func() error {
			return removeWorktreeAtomic(ctx, git, dir, true)
		})
		if err != nil {
			return "", err
		}
	}
	args := []string{"git", "worktree", "add", "--quiet"}
	if _, err := git.Git(ctx, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch); err == nil {
		args = append(args, dir, branch)
	} else {
		args = append(args, "--no-track", "-b", branch, dir, j.view.Commit)
	}
	err = j.outside("create the worktree", func() error {
		said, err := j.child(ctx, j.main, "worktree", args, func(int) {})
		var exit *exec.ExitError
		if errors.As(err, &exit) && ctx.Err() == nil {
			return refusedError{"git cannot create the worktree " + dir + ": " + said}
		}
		return err
	})
	return dir, err
}

func (j *job) noteWorktree(w lifecycle.Worktree) error {
	res, ok := j.apply(w)
	if !ok {
		return errNoReport
	}
	j.record = res.Record
	return nil
}

// maxOutput is how much of the end of an output a reason shows.
const maxOutput = 2000

// child runs a command whose output goes to the raw records, and returns the
// end of it. A file takes it, because a pipe would break with this process.
func (j *job) child(ctx context.Context, dir, name string, args []string, started func(group int)) (said string, err error) {
	folder := filepath.Join(j.dir, "records", j.record.Task)
	lock := j.childLock(j.record.Task)
	if err := errors.Join(os.MkdirAll(folder, 0o755), os.MkdirAll(filepath.Dir(lock), 0o755)); err != nil {
		return "", err
	}
	path := filepath.Join(folder, fmt.Sprintf("%s-%d.txt", name, j.effect.Run))
	out, err := os.Create(path)
	if err != nil {
		return "", err
	}
	defer out.Close()
	err = runChild(ctx, lock, dir, out, args, started)
	info, statErr := out.Stat()
	if statErr != nil {
		return "", errors.Join(err, statErr)
	}
	tail, readErr := io.ReadAll(io.NewSectionReader(out, max(0, info.Size()-maxOutput), maxOutput))
	if info.Size() == 0 {
		return "it printed nothing", errors.Join(err, readErr, os.Remove(path))
	}
	return strings.TrimSpace(strings.ToValidUTF8(string(tail), "?")) + "\nall of it: " + path, errors.Join(err, readErr)
}

// setUp runs the setup command until it has succeeded once in the worktree.
func (j *job) setUp(ctx context.Context, dir string) error {
	if _, err := workspace.Ensure(dir); err != nil {
		return err
	}
	command, done := j.view.control.Setup, j.record.Setup
	if command == "" || done.Ended && done.Exit == 0 {
		return nil
	}
	limited, cancel := j.within(ctx, j.Limits.Setup)
	defer cancel()
	report := func(s lifecycle.Setup) error {
		if _, ok := j.apply(lifecycle.SetupReport{Run: j.effect.Run, Setup: s}); !ok {
			return errNoReport
		}
		return nil
	}
	return j.outside("set up", func() error {
		group := 0
		said, err := j.child(limited, dir, "setup", shell(command), func(g int) {
			group = g
			_ = report(lifecycle.Setup{Group: g}) // only for the status
		})
		var exit *exec.ExitError
		switch {
		case ctx.Err() != nil:
			return errNoReport
		case late(limited):
			return setupError{fmt.Sprintf("`%s` ran for more than %s: %s", command, j.Limits.Setup, said)}
		case errors.As(err, &exit):
			return errors.Join(report(lifecycle.Setup{Group: group, Ended: true, Exit: cmp.Or(exit.ExitCode(), 1)}),
				setupError{fmt.Sprintf("`%s` ended with %s: %s", command, exit.ProcessState, said)})
		case err != nil:
			return setupError{fmt.Sprintf("`%s` could not run: %v", command, err)}
		}
		return report(lifecycle.Setup{Group: group, Ended: true})
	})
}

// writeTask puts the task as it is on trunk into the worktree.
func (j *job) writeTask(dir string) error {
	folder := inWorkspace(dir, taskCopy)
	if err := os.MkdirAll(folder, 0o755); err != nil {
		return err
	}
	for _, f := range j.view.Folders {
		if f.ID() == j.record.Task {
			return errors.Join(atomicfile.Write(folder, "task.toml", f.TOML, 0o644), atomicfile.Write(folder, "spec.md", f.Spec, 0o644))
		}
	}
	return refusedError{j.record.Task + " has no folder on trunk"}
}

// claimed reports whether a claim waits that counts, or will once its hook proof
// is read. It is dealt with before a new session starts. One without a proof
// holds nothing up, because nobody may ever prove it.
func claimed(r lifecycle.Record) (bool, error) {
	if r.Worktree == "" {
		return false, nil
	}
	c, ok, err := readClaim(r.Worktree)
	if err != nil || !ok {
		return false, err
	}
	switch r.ClaimState(c.Claim) {
	case lifecycle.ClaimCounts:
		return true, nil
	case lifecycle.ClaimWaits:
		proofs, err := readProofs(r.Worktree, c.Nonce)
		return slices.Contains(proofs, lifecycle.Proof{Nonce: c.Nonce, Session: c.Session}), err
	case lifecycle.ClaimOutdated, lifecycle.ClaimDealt:
	}
	return false, nil
}

func (j *job) stop(ctx context.Context) []lifecycle.Change {
	run := j.effect.Run
	dir := j.worktreeFor(ctx)
	if err := j.endSessions(ctx, dir); err != nil {
		return []lifecycle.Change{lifecycle.TryAgain{Kind: lifecycle.Stop, Run: run, Reason: err.Error()}}
	}
	j.recordBuilderMetrics(ctx, dir)
	return []lifecycle.Change{lifecycle.Finished{Kind: lifecycle.Stop, Run: run}}
}

// worktreeFor returns the task's worktree path from the record, or finds it
// from git worktree list / worktreeOf when the record has none (e.g. after
// starting over from an unreadable record).
func (j *job) worktreeFor(ctx context.Context) string {
	if j.record.Worktree != "" {
		return j.record.Worktree
	}
	branch := trunk.BuilderBranch(j.record.Task)
	if trees, err := listWorktrees(ctx, j.git()); err == nil {
		for _, t := range trees {
			if t.branch == branch && !samePath(t.dir, j.main) {
				return t.dir
			}
		}
	}
	if d := j.worktreeOf(j.view.control, j.record.Task); exists(d) || exists(d+removingSuffix) {
		return d
	}
	return ""
}

// stopStep is the wait between two looks at sessions that are being stopped.
const stopStep = 200 * time.Millisecond

// endSessions ends every session of the worktree and returns when none is left,
// including leftover background child processes tagged with stopped session IDs.
// The error is a busyError when a session or child does not end. All background
// sessions are stopped before returning any ErrInTerminal busyError.
func (j *job) endSessions(ctx context.Context, dir string) error {
	return j.stopWorktreeSessions(ctx, dir, true, true)
}

// stopWorktreeSessions stops every non-terminal session in dir (and any bound
// session, resume target, or last recorded attempt session), records any
// ErrInTerminal sessions without killing their children, and terminates
// leftover background child processes of stopped/observed non-terminal sessions.
func (j *job) stopWorktreeSessions(ctx context.Context, dir string, waitUnproven, useProbes bool) error {
	r := j.record
	dirExists := dir != "" && exists(dir)
	if r.Session.ID == "" && r.Resume.ID == "" && !dirExists {
		return nil
	}
	var last attempt
	var wrote bool
	if dirExists {
		var err error
		last, wrote, err = readFile[attempt](dir, attemptFile)
		if damaged(err) {
			wrote, err = true, nil
		}
		if err != nil {
			return err
		}
	}
	// An earlier start may still bring up a session that no list shows yet.
	unproven := waitUnproven && !r.Proven && (r.Attempt > 0 || wrote)

	limited, cancel := j.within(ctx, j.Limits.Stop)
	defer cancel()
	left := map[session.Ref]namedHarness{}
	if r.Session.ID != "" {
		h, err := j.harness(r.Session.Harness)
		if err != nil {
			return refusedError{err.Error()}
		}
		left[session.Ref{Harness: r.Session.Harness, ID: r.Session.ID, Dir: dir}] = namedHarness{name: r.Session.Harness, harness: h}
	}
	seedOptional := func(name, id string) {
		if id == "" || name == "" {
			return
		}
		if h, err := j.harness(name); err == nil {
			ref := session.Ref{Harness: name, ID: id, Dir: dir}
			if _, ok := left[ref]; !ok {
				left[ref] = namedHarness{name: name, harness: h}
			}
		}
	}
	seedOptional(cmp.Or(r.Resume.Harness, r.Harness), r.Resume.ID)
	seedOptional(cmp.Or(last.Harness, r.Harness), last.Session)

	var harnesses []namedHarness
	seen := map[string]bool{}
	for _, name := range distinct(r.Harness, r.Session.Harness) {
		h, err := j.harness(name)
		if err != nil {
			return refusedError{err.Error()}
		}
		harnesses = append(harnesses, namedHarness{name: name, harness: h})
		seen[name] = true
	}
	if r.Resume.Harness != "" && !seen[r.Resume.Harness] {
		if h, err := j.harness(r.Resume.Harness); err == nil {
			harnesses = append(harnesses, namedHarness{name: r.Resume.Harness, harness: h})
			seen[r.Resume.Harness] = true
		}
	}
	// last.Harness comes from agent-writable attempt.json; an unknown name
	// there must not wedge launches or cleanup forever.
	if last.Harness != "" && !seen[last.Harness] {
		if h, err := j.harness(last.Harness); err == nil {
			harnesses = append(harnesses, namedHarness{name: last.Harness, harness: h})
			seen[last.Harness] = true
		} else {
			j.Log(fmt.Sprintf("task %s: ignoring unknown harness %q in %s", r.Task, last.Harness, attemptFile))
		}
	}
	// After starting over from an unreadable record, r.Harness may be empty.
	// Check all registered harnesses so no live session in dir is missed.
	if len(harnesses) == 0 && dirExists {
		for _, name := range slices.Sorted(maps.Keys(j.Harnesses)) {
			if h := j.Harnesses[name]; h != nil {
				harnesses = append(harnesses, namedHarness{name: name, harness: h})
			}
		}
	}
	callOutside := func(name string, fn func() error) error {
		if useProbes {
			return j.outside(name, fn)
		}
		return fn()
	}
	stopped := map[session.Ref]namedHarness{}
	terminal := map[session.Ref]busyError{}
	var firstTerminal error
	empty := false // a good poll has shown no non-terminal session
	for {
		var fault error
		for ref, nh := range left {
			err := callOutside("stop the session", func() error { return nh.harness.Stop(limited, ref) })
			if errors.Is(err, session.ErrInTerminal) {
				b := busyError{fmt.Sprintf("%v; end it, then reply. It opens with: %s", err, nh.harness.OpenCommand(ref))}
				terminal[ref] = b
				if firstTerminal == nil {
					firstTerminal = b
				}
				delete(left, ref)
				continue
			}
			if err == nil {
				stopped[ref] = nh
				delete(left, ref)
			}
			fault = errors.Join(fault, err)
		}
		found := 0
		if dirExists {
			for _, nh := range harnesses {
				err := callOutside("list the sessions", func() error {
					refs, err := nh.harness.Find(limited, dir)
					for _, ref := range refs {
						if _, isTerm := terminal[ref]; isTerm {
							continue
						}
						left[ref] = nh
						found++
					}
					return err
				})
				fault = errors.Join(fault, err)
			}
		}
		wait := stopStep
		switch {
		case found > 0:
			empty = false
		case fault == nil && len(left) == 0 && (empty || !unproven || firstTerminal != nil):
			groups := j.sessionGroups(dir, last, harnesses, stopped, terminal)
			if err := endSessionChildren(limited, groups, j.childStop); err != nil {
				if ctx.Err() != nil {
					return errNoReport
				}
				if firstTerminal != nil {
					return firstTerminal
				}
				return err
			}
			return firstTerminal
		case fault == nil && len(left) == 0:
			empty, wait = true, j.Limits.Gap
		}
		if pause(limited, wait) == nil {
			continue
		}
		if ctx.Err() != nil {
			return errNoReport
		}
		if firstTerminal != nil {
			return firstTerminal
		}
		for ref, nh := range left {
			return busyError{fmt.Sprintf("the session %s did not end within %s. It opens with: %s", ref.ID, j.Limits.Stop, nh.harness.OpenCommand(ref))}
		}
		return fmt.Errorf("nobody can tell whether a session still works in %s: %w", dir, cmp.Or(fault, errLate))
	}
}

// distinct returns the names that are not empty, each once.
func distinct(names ...string) []string {
	var out []string
	for _, n := range names {
		if n != "" && !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	return out
}
