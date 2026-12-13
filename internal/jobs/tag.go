package jobs

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Environment tags every job's processes carry (spec 3.5).
const (
	envRun   = "SPINDLE_RUN"
	envStep  = "SPINDLE_STEP"
	envJob   = "SPINDLE_JOB"
	envOwner = "SPINDLE_OWNER"
	// envParent names the alive job a nested job was started from.
	envParent = "SPINDLE_PARENT_JOB"
)

// registryMu guards ownerVars and sharedHelpers.
var registryMu sync.RWMutex

// ownerVars lists the harness owner variables: each names the pid of the
// harness process that owns the jobs started under it. Harness adapters
// register theirs with RegisterOwnerEnv. It starts empty. Guarded by registryMu.
var ownerVars []string

// RegisterOwnerEnv adds harness owner variables: each names the pid of the
// harness process that owns jobs started under it. Harness adapters call it
// at init. Empty names and repeats are ignored. Safe for concurrent use.
func RegisterOwnerEnv(names ...string) {
	registryMu.Lock()
	defer registryMu.Unlock()
	for _, n := range names {
		if n != "" && !slices.Contains(ownerVars, n) {
			ownerVars = append(ownerVars, n)
		}
	}
}

// OwnerEnv returns a copy of the registered owner variables, sorted.
func OwnerEnv() []string {
	registryMu.RLock()
	out := slices.Clone(ownerVars)
	registryMu.RUnlock()
	slices.Sort(out)
	return out
}

// SetSharedHelpers replaces the shared-helper table the sweep and Unspared
// read. The engine calls it with the configured list at the start of each
// pass. Entries only spare, never select. Safe for concurrent use.
func SetSharedHelpers(list []SharedHelper) {
	cp := make([]SharedHelper, len(list))
	for i, h := range list {
		cp[i] = SharedHelper{Helper: h.Helper, Users: slices.Clone(h.Users)}
	}
	registryMu.Lock()
	sharedHelpers = cp
	registryMu.Unlock()
}

// sweepGrace is how long the sweep waits after SIGTERM before SIGKILL.
var sweepGrace = 3 * time.Second

// guardLog receives the guard's refusals.
var guardLog io.Writer = os.Stderr

// procLister lists the processes of the current user. Tests replace it with
// a fake table.
var procLister = listProcs

// sendSignal signals p by pid after re-checking its start token, so a reused
// pid is never signalled. A process that is already gone returns nil.
// Tests replace it; production code never reassigns it.
var sendSignal = signalProc

// procAlive reports whether p still runs with its start token. Tests replace
// it together with sendSignal.
var procAlive = func(p TagProc) bool { return PIDAlive(p.PID, p.Start) }

// errNotSignalled is what sendSignal returns when the process is gone or its
// pid was reused: nothing was delivered. A caller counts only nil returns.
var errNotSignalled = errors.New("jobs: process not signalled")

// ProcRef names one process by pid and start token.
type ProcRef struct {
	PID   int    `json:"pid"`
	Start string `json:"start"`
}

// TagProc is one process of the current user with its spindle tags.
type TagProc struct {
	PID, PPID                         int
	Start, Run, Step, Job, Owner, Exe string
	Argv                              []string
	// started is the wall-clock start time, zero when unknown.
	started time.Time
	// cgroup is the process's unified cgroup path (Linux), empty when unknown.
	cgroup string
}

// ownScopePath reports whether path is the cgroup of scope unit: absolute,
// clean, and its last element exactly <unit>.scope.
func ownScopePath(path, unit string) bool {
	if unit == "" || !strings.HasPrefix(path, "/") || filepath.Clean(path) != path {
		return false
	}
	return filepath.Base(path) == unit+".scope"
}

// inScope reports whether p runs in job j's systemd scope. The unit is
// recomputed from the run token and job id, so a record cannot name a
// foreign unit. Scope membership only selects: every kill still goes through
// the per-pid guard.
func inScope(p TagProc, j Job) bool {
	return j.Scope != "" && j.Scope == scopeUnit(j.Run, j.ID) && ownScopePath(p.cgroup, j.Scope)
}

// Selector picks processes: by run token and step, or by job. A selector
// with neither Step nor Job is an error.
type Selector struct{ Run, Step, Job string }

// StepEnd is what the sweep knows about a step's latest record.
type StepEnd struct {
	Running bool
	Ended   time.Time
}

// Spare names processes the sweep and `done` spare. Arg is optional: a
// substring of one argv word.
type Spare struct{ Exe, Arg string }

// SharedHelper is an executable that several programs share: the sweep spares
// a Helper process of a finished step while a process of an unfinished step
// runs one of Users, all given as executable base names. Names here only
// spare, never select.
type SharedHelper struct {
	Helper string
	Users  []string
}

// sharedHelpers is the registered helper table. It starts empty and is
// replaced whole by SetSharedHelpers; readers copy under registryMu.
var sharedHelpers []SharedHelper

// RunToken returns the run token for the worktree root: "run-<runID>-<h>", or
// "scratch-<h>" without a run, h being the first 12 hex of sha256 of the
// root with symlinks resolved (of the absolute path when that fails). The
// "run-" prefix keeps a run named "scratch" apart from the scratch token.
func RunToken(root, runID string) string {
	abs, err := filepath.Abs(root)
	if err != nil {
		abs = root
	}
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		abs = real
	}
	sum := sha256.Sum256([]byte(abs))
	h := hex.EncodeToString(sum[:])[:12]
	if runID == "" {
		return "scratch-" + h
	}
	return "run-" + runID + "-" + h
}

// tagEnv returns base with the job's tags set. Inherited tags are replaced (a
// nested `spindle run`); the owner tag is dropped when the job has no owner.
func tagEnv(base []string, j Job) []string {
	out := make([]string, 0, len(base)+4)
	for _, kv := range base {
		switch name, _, _ := strings.Cut(kv, "="); name {
		case envRun, envStep, envJob, envOwner, envParent:
		default:
			out = append(out, kv)
		}
	}
	out = append(out, envRun+"="+j.Run, envStep+"="+j.Step, envJob+"="+j.ID)
	if j.Owner != "" {
		out = append(out, envOwner+"="+j.Owner)
	}
	// Only the job's own verified parent is exported; a value inherited from
	// the caller never passes through.
	if j.Parent != "" {
		out = append(out, envParent+"="+j.Parent)
	}
	return out
}

// applyEnv reads the spindle tags out of an environment into p.
func applyEnv(p *TagProc, env []string) {
	for _, kv := range env {
		name, val, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		switch name {
		case envRun:
			p.Run = val
		case envStep:
			p.Step = val
		case envJob:
			p.Job = val
		case envOwner:
			p.Owner = val
		}
	}
}

// parseProcArgs2 splits a darwin kern.procargs2 buffer into the executable
// path, argv and environment.
func parseProcArgs2(buf []byte) (exe string, argv, env []string) {
	if len(buf) < 4 {
		return "", nil, nil
	}
	argc := int(int32(binary.NativeEndian.Uint32(buf)))
	rest := buf[4:]
	next := func() (string, bool) {
		if len(rest) == 0 {
			return "", false
		}
		i := slices.Index(rest, 0)
		if i < 0 {
			s := string(rest)
			rest = nil
			return s, true
		}
		s := string(rest[:i])
		rest = rest[i+1:]
		return s, true
	}
	exe, _ = next()
	for len(rest) > 0 && rest[0] == 0 {
		rest = rest[1:]
	}
	for i := 0; i < argc; i++ {
		s, ok := next()
		if !ok {
			return exe, argv, env
		}
		argv = append(argv, s)
	}
	for {
		s, ok := next()
		if !ok || s == "" {
			return exe, argv, env
		}
		env = append(env, s)
	}
}

// parseOwner splits "<pid>:<start>". The start token may contain colons.
func parseOwner(s string) (pid int, start string, ok bool) {
	p, start, found := strings.Cut(s, ":")
	if !found {
		return 0, "", false
	}
	pid, err := strconv.Atoi(p)
	if err != nil || pid <= 0 {
		return 0, "", false
	}
	return pid, start, true
}

func ownerString(pid int, start string) string {
	if pid <= 0 {
		return ""
	}
	return fmt.Sprintf("%d:%s", pid, start)
}

// ownerDead reports whether an owner string names a process that is gone or
// whose start token differs. No owner is never dead.
func ownerDead(owner string) bool {
	pid, start, ok := parseOwner(owner)
	return ok && !PIDAlive(pid, start)
}

// Owner returns the process that owns jobs started from here, with its start
// token, or 0 and "" when there is none. In order: SPINDLE_OWNER from the
// environment, when that process still runs; a harness owner variable
// naming an ancestor; the parent of the session leader. PID 1, the user's
// systemd and a session leader that is this process give none. The name
// check only refuses an owner, it never selects a kill.
func Owner() (pid int, start string) {
	pid = ownerCandidate()
	if pid <= 1 || ownerRefused(pid) {
		return 0, ""
	}
	start = ProcStart(pid)
	if start == "" {
		return 0, ""
	}
	return pid, start
}

func ownerCandidate() int {
	if pid, start, ok := parseOwner(os.Getenv(envOwner)); ok && PIDAlive(pid, start) {
		return pid
	}
	for _, name := range OwnerEnv() {
		pid, err := strconv.Atoi(os.Getenv(name))
		if err == nil && pid > 0 && slices.Contains(ancestors(os.Getpid()), pid) {
			return pid
		}
	}
	sid, ok := sessionLeader()
	if !ok || sid == os.Getpid() {
		return 0
	}
	if ppid, ok := procParent(sid); ok {
		return ppid
	}
	return 0
}

// ownerRefused reports whether pid can never be an owner: PID 1, or the
// user's systemd (the user manager adopts orphans).
func ownerRefused(pid int) bool {
	if pid <= 1 {
		return true
	}
	if procName(pid) != "systemd" {
		return false
	}
	uid, ok := procUID(pid)
	return ok && uid == os.Getuid()
}

// ancestors returns the parents of pid, nearest first, without pid itself.
var ancestorsOf = ancestors

func ancestors(pid int) []int {
	var out []int
	for i := 0; i < 1024; i++ {
		ppid, ok := procParent(pid)
		if !ok || ppid <= 0 || slices.Contains(out, ppid) {
			return out
		}
		out = append(out, ppid)
		pid = ppid
	}
	return out
}

// guard refuses to signal the current process, the owner and their
// ancestors, whatever the tags say.
type guard struct{ protected map[int]bool }

func newGuard() guard {
	g := guard{protected: map[int]bool{}}
	g.add(os.Getpid())
	if pid, _ := Owner(); pid > 0 {
		g.add(pid)
	}
	return g
}

func (g guard) add(pid int) {
	g.protected[pid] = true
	for _, a := range ancestors(pid) {
		g.protected[a] = true
	}
}

// refuses reports whether signalling pid is forbidden. owner is the recorded
// owner of the process being signalled: that owner and its ancestors are
// protected too, so a wrong tag never reaches the agent.
func (g guard) refuses(pid int, owner string) bool {
	if g.protected[pid] {
		return true
	}
	opid, ostart, ok := parseOwner(owner)
	if !ok || !PIDAlive(opid, ostart) {
		return false
	}
	return pid == opid || slices.Contains(ancestors(opid), pid)
}

// refusesPID is refuses for a caller that has no owner string.
func (g guard) refusesPID(pid int) bool { return g.refuses(pid, "") }

func (g guard) log(pid int) {
	fmt.Fprintf(guardLog, "refused to signal %d (owner or ancestor)\n", pid)
}

// signalProc is the real sendSignal. It returns errNotSignalled when nothing
// was delivered.
func signalProc(p TagProc, sig syscall.Signal) error {
	if p.PID <= 1 || p.Start == "" {
		return errors.New("jobs: refusing to signal a process without a pid and start token")
	}
	proc, err := os.FindProcess(p.PID)
	if err != nil {
		return errNotSignalled
	}
	defer proc.Release()
	// With a pidfd (Linux) the handle already pins the process, so the check
	// after FindProcess is exact.
	if procStart(p.PID) != p.Start {
		return errNotSignalled
	}
	if err := proc.Signal(sig); err != nil {
		if errors.Is(err, os.ErrProcessDone) {
			return errNotSignalled
		}
		return err
	}
	return nil
}

// startOf returns p's start token, computing it when the platform lister left
// it out.
func startOf(p *TagProc) string {
	if p.Start == "" {
		p.Start = procStart(p.PID)
	}
	return p.Start
}

// jobLive reports whether job id's record exists and is alive, deciding under
// the job's lock so a starting child is either not started or recorded. A lock
// that cannot be taken counts as alive.
func jobLive(jobsDir, id string) (rec Job, found, alive bool) {
	if !validID(id) {
		return Job{}, false, false
	}
	// A job of another worktree has no record here: never create its lock.
	if _, err := os.Stat(recordPath(jobsDir, id)); err != nil {
		return Job{}, false, false
	}
	unlock, err := lockJob(jobsDir, id)
	if err != nil {
		rec, rerr := readRecord(jobsDir, id)
		return rec, rerr == nil, true
	}
	defer unlock()
	rec, err = readRecord(jobsDir, id)
	if err != nil {
		return Job{}, false, false
	}
	return rec, true, Alive(rec)
}

// selectProcs returns the processes of sel judged from the records in
// jobsDir, and the ids of the jobs of the selection.
func selectProcs(jobsDir string, sel Selector) ([]TagProc, map[string]bool, error) {
	if sel.Step == "" && sel.Job == "" {
		return nil, nil, errors.New("jobs: selector needs a step or a job")
	}
	if sel.Job == "" && sel.Run == "" {
		return nil, nil, errors.New("jobs: a step selector needs a run")
	}
	// The process table is read before the records: a job that ends in
	// between has then recorded its leftovers, and one still running has
	// its descendants in the table.
	procs, err := procLister()
	if err != nil {
		return nil, nil, err
	}
	all, err := List(jobsDir)
	if err != nil {
		return nil, nil, err
	}
	var chosen []Job
	ids := map[string]bool{}
	for _, j := range all {
		if (sel.Job != "" && j.ID != sel.Job) || (sel.Step != "" && j.Step != sel.Step) || (sel.Run != "" && j.Run != sel.Run) {
			continue
		}
		chosen = append(chosen, j)
		ids[j.ID] = true
	}
	desc := map[string]map[int]bool{}
	for _, j := range chosen {
		if roots := snapshotRoots(procs, j); len(roots) > 0 {
			desc[j.ID] = descendantsOf(procs, roots, j)
		}
	}
	var out []TagProc
	for _, p := range procs {
		if belongsTo(&p, sel, chosen, desc) {
			out = append(out, p)
		}
	}
	return out, ids, nil
}

// belongsTo reports whether p is one of sel's processes. desc holds, per job
// id, the pids that descend from the job's alive supervisor or live leftovers.
func belongsTo(p *TagProc, sel Selector, chosen []Job, desc map[string]map[int]bool) bool {
	for _, j := range chosen {
		if p.Job == j.ID && p.Run == j.Run {
			return true
		}
		// A readable tag naming another job or run wins over a recorded
		// leftover: a nested job's processes are not the outer job's.
		if (p.Job != "" && p.Job != j.ID) || (p.Run != "" && p.Run != j.Run) {
			continue
		}
		if inScope(*p, j) {
			return true
		}
		for _, ref := range j.Leftovers {
			if ref.PID == p.PID && startOf(p) == ref.Start {
				return true
			}
		}
		if desc[j.ID][p.PID] {
			return true
		}
	}
	return sel.Job == "" && sel.Run != "" && p.Run == sel.Run && p.Step == sel.Step
}

// Tagged returns the processes of the current user that belong to sel,
// judged from the job records in jobsDir (see the package notes on tags,
// leftovers and the env tag).
func Tagged(jobsDir string, sel Selector) ([]TagProc, error) {
	procs, _, err := selectProcs(jobsDir, sel)
	return procs, err
}

// KillTagged sends SIGTERM to every process of Tagged(jobsDir, sel) by pid
// (re-checking its start token, applying the guard, and skipping a process
// whose job is alive and outside the selection), waits up to grace, then
// sends SIGKILL. It returns how many processes it signalled.
func KillTagged(jobsDir string, sel Selector, grace time.Duration) (int, error) {
	return killTagged(jobsDir, sel, grace, nil)
}

// killTagged is KillTagged that also spares the processes skip accepts.
func killTagged(jobsDir string, sel Selector, grace time.Duration, skip func(TagProc) bool) (int, error) {
	procs, ids, err := selectProcs(jobsDir, sel)
	if err != nil {
		return 0, err
	}
	var targets []TagProc
	for _, p := range procs {
		if skip != nil && skip(p) {
			continue
		}
		if p.Job != "" && !ids[p.Job] {
			if _, found, alive := jobLive(jobsDir, p.Job); found && alive {
				continue
			}
		}
		targets = append(targets, p)
	}
	return len(terminate(targets, grace)), nil
}

// terminate signals targets (not the ones the guard refuses): SIGTERM, a wait
// of up to grace, then SIGKILL for those left. It returns the processes it
// signalled.
func terminate(targets []TagProc, grace time.Duration) []TagProc {
	g := newGuard()
	var sent []TagProc
	for _, p := range targets {
		if g.refuses(p.PID, p.Owner) {
			g.log(p.PID)
			continue
		}
		if err := sendSignal(p, syscall.SIGTERM); err == nil {
			sent = append(sent, p)
		}
	}
	deadline := time.Now().Add(grace)
	for {
		left := false
		for _, p := range sent {
			if procAlive(p) {
				left = true
				break
			}
		}
		if !left || time.Now().After(deadline) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	for _, p := range sent {
		if procAlive(p) {
			_ = sendSignal(p, syscall.SIGKILL)
		}
	}
	return sent
}

// Unspared drops the processes a spare entry matches, their live
// descendants among procs, and every shared-helper process, keeping the rest.
func Unspared(procs []TagProc, spare []Spare) []TagProc {
	var out []TagProc
	spared := sparedPIDs(procs, spare)
	for _, p := range procs {
		if spared[p.PID] || helperOf(p) != nil {
			continue
		}
		out = append(out, p)
	}
	return out
}

// sparedPIDs returns the pids of the processes of all that a spare entry
// matches, with every live descendant of them (parent chain through all, a
// child never older than its parent).
func sparedPIDs(all []TagProc, spare []Spare) map[int]bool {
	out := map[int]bool{}
	byPID := map[int]TagProc{}
	for _, p := range all {
		byPID[p.PID] = p
		if matchesSpare(p, spare) {
			out[p.PID] = true
		}
	}
	for changed := true; changed; {
		changed = false
		for _, p := range all {
			if out[p.PID] || !out[p.PPID] {
				continue
			}
			if parent := byPID[p.PPID]; !p.started.IsZero() && p.started.Before(parent.started) {
				continue
			}
			out[p.PID] = true
			changed = true
		}
	}
	return out
}

func matchesSpare(p TagProc, spare []Spare) bool {
	for _, s := range spare {
		if p.Exe != s.Exe {
			continue
		}
		if s.Arg == "" {
			return true
		}
		for _, w := range p.Argv {
			if strings.Contains(w, s.Arg) {
				return true
			}
		}
	}
	return false
}

func helperOf(p TagProc) *SharedHelper {
	base := filepath.Base(p.Exe)
	if p.Exe == "" {
		return nil
	}
	registryMu.RLock()
	defer registryMu.RUnlock()
	for _, h := range sharedHelpers {
		if h.Helper == base {
			return &SharedHelper{Helper: h.Helper, Users: slices.Clone(h.Users)}
		}
	}
	return nil
}

// SweepTagged kills the leftovers of run: the processes of ended or lost jobs
// that carry the run's tag (or are recorded leftovers). It is never
// age-based, and it never touches a process of an alive job. A leftover dies
// when runFinished; or its step is in steps with Running false, no job of
// the step is alive, its job started before the step's record ended, and
// neither spare nor the shared-helper rule spares it; or its owner is dead.
// It returns the kills per step ("" for processes without a step).
func SweepTagged(jobsDir, run string, steps map[string]StepEnd, runFinished bool, spare []Spare) (map[string]int, error) {
	if run == "" {
		return nil, errors.New("jobs: sweep needs a run token")
	}
	recs, err := List(jobsDir)
	if err != nil {
		return nil, err
	}
	// Liveness is decided first, under each job's lock, so a starting child
	// is either not started or recorded. A job created after the listing is
	// looked up on demand.
	type state struct {
		rec         Job
		found, live bool
	}
	states := map[string]state{}
	lookup := func(id string) state {
		if s, ok := states[id]; ok {
			return s
		}
		rec, found, live := jobLive(jobsDir, id)
		s := state{rec, found, live}
		states[id] = s
		return s
	}
	liveSteps := map[string]bool{}
	// scopeOf maps a scope's cgroup name to the record that owns it.
	scopeOf := map[string]Job{}
	type leftRef struct{ id, run, start string }
	leftovers := map[int][]leftRef{}
	for _, r := range recs {
		if s := lookup(r.ID); s.live {
			liveSteps[s.rec.Step] = true
		}
		if r.Scope != "" && r.Run == run {
			scopeOf[r.Scope+".scope"] = r
		}
		for _, ref := range r.Leftovers {
			leftovers[ref.PID] = append(leftovers[ref.PID], leftRef{r.ID, r.Run, ref.Start})
		}
	}
	procs, err := procLister()
	if err != nil {
		return nil, err
	}
	// The later descendants of a recorded leftover belong to its job too,
	// judged from this one table (a child that clears its environment).
	descJob := map[int]leftRef{}
	for _, r := range recs {
		for pid := range descendantsOf(procs, snapshotLeftoverRoots(procs, r), r) {
			if _, ok := descJob[pid]; !ok {
				descJob[pid] = leftRef{id: r.ID, run: r.Run}
			}
		}
	}

	type member struct {
		p     TagProc
		step  string
		job   *Job
		owner string
		live  bool
	}
	var members []member
	for _, p := range procs {
		m := member{p: p, step: p.Step, owner: p.Owner}
		belongs := p.Run == run
		if belongs && p.Job != "" {
			if s := lookup(p.Job); s.found {
				rec := s.rec
				m.job, m.live = &rec, s.live
			}
		} else if p.Job != "" {
			// Another run's tag on a job of this directory: the job record
			// still decides whether the process is alive.
			if s := lookup(p.Job); s.found && s.live {
				rec := s.rec
				m.job, m.live, belongs = &rec, true, true
			}
		}
		if m.job == nil && p.Job == "" {
			for _, l := range leftovers[p.PID] {
				// The process's own run tag wins, like belongsTo.
				if startOf(&p) != l.start || l.run != run || (p.Run != "" && p.Run != run) {
					continue
				}
				s := lookup(l.id)
				rec := s.rec
				m.p, m.job, m.live, belongs = p, &rec, s.live, true
				break
			}
		}
		if m.job == nil && p.Job == "" {
			if l, ok := descJob[p.PID]; ok && l.run == run && (p.Run == "" || p.Run == run) {
				s := lookup(l.id)
				rec := s.rec
				m.job, m.live, belongs = &rec, s.live, true
			}
		}
		if m.job == nil && p.Job == "" && (p.Run == "" || p.Run == run) {
			if r, ok := scopeOf[filepath.Base(p.cgroup)]; ok && inScope(p, r) {
				if s := lookup(r.ID); s.found {
					rec := s.rec
					m.job, m.live, belongs = &rec, s.live, true
				}
			}
		}
		if !belongs {
			continue
		}
		if m.job != nil {
			m.step = m.job.Step
			if m.owner == "" {
				m.owner = m.job.Owner
			}
		}
		members = append(members, m)
	}

	finished := func(step string) bool {
		end, ok := steps[step]
		return ok && !end.Running && !liveSteps[step]
	}
	// helperSpared: a shared helper of a finished step stays while a live
	// process of another unfinished step runs one of the helper's users.
	helperSpared := func(m member) bool {
		h := helperOf(m.p)
		if h == nil {
			return false
		}
		for _, q := range members {
			if q.step != m.step && !finished(q.step) && slices.Contains(h.Users, filepath.Base(q.p.Exe)) {
				return true
			}
		}
		return false
	}
	spared := sparedPIDs(procs, spare)
	var targets []TagProc
	stepOf := map[int]string{}
	for _, m := range members {
		if m.live {
			continue
		}
		// An ownerless job has no owner-dead clause: its own end (it is not
		// live here) replaces it, unless a step record in steps governs it.
		_, governed := steps[m.step]
		kill := runFinished || ownerDead(m.owner) || (m.job != nil && m.owner == "" && !governed)
		if !kill && finished(m.step) {
			started := m.p.started
			if m.job != nil {
				started = m.job.Started
			}
			if !started.IsZero() && started.Before(steps[m.step].Ended) {
				kill = !spared[m.p.PID] && !helperSpared(m)
			}
		}
		if kill {
			t := m.p
			t.Owner = m.owner // the job's owner guards an untagged leftover too
			targets = append(targets, t)
			stepOf[m.p.PID] = m.step
		}
	}
	out := map[string]int{}
	for _, p := range terminate(targets, sweepGrace) {
		out[stepOf[p.PID]]++
	}
	return out, nil
}

// snapshotRoots returns the pids of j's supervisor and recorded leftovers
// that are in the table snapshot with their recorded start tokens. Taking
// the roots from the snapshot, not from a later liveness check, keeps a job
// that ends between the two from losing its descendants.
func snapshotRoots(procs []TagProc, j Job) []int {
	var roots []int
	for _, p := range procs {
		start := ""
		if p.PID == j.SupervisorPID || slices.ContainsFunc(j.Leftovers, func(r ProcRef) bool { return r.PID == p.PID }) {
			start = startOf(&p)
		}
		if start == "" {
			continue
		}
		if p.PID == j.SupervisorPID && start == j.SupervisorStart {
			roots = append(roots, p.PID)
			continue
		}
		if slices.Contains(j.Leftovers, ProcRef{PID: p.PID, Start: start}) {
			roots = append(roots, p.PID)
		}
	}
	return roots
}

// snapshotLeftoverRoots is snapshotRoots for the recorded leftovers only.
func snapshotLeftoverRoots(procs []TagProc, j Job) []int {
	j.SupervisorPID = 0
	return snapshotRoots(procs, j)
}

// otherJob reports whether p carries the tag of a job or run other than j.
func otherJob(p TagProc, j Job) bool {
	return (p.Job != "" && p.Job != j.ID) || (p.Run != "" && p.Run != j.Run)
}

// descendantsOf returns the pids that descend from roots by parent chain
// through procs, roots excluded. The walk never enters a process that carries
// another job's or run's tag (a nested job's processes are not j's).
func descendantsOf(procs []TagProc, roots []int, j Job) map[int]bool {
	children := map[int][]TagProc{}
	for _, p := range procs {
		children[p.PPID] = append(children[p.PPID], p)
	}
	out := map[int]bool{}
	queue := slices.Clone(roots)
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, c := range children[cur] {
			if out[c.PID] || slices.Contains(roots, c.PID) || otherJob(c, j) {
				continue
			}
			out[c.PID] = true
			queue = append(queue, c.PID)
		}
	}
	return out
}

// leftoverRefs lists the live descendants of the supervisor self, except the
// main child, that can be named by pid and start token. Processes of another
// job are not included.
func leftoverRefs(procs []TagProc, self, mainPID int, j Job) []ProcRef {
	var out []ProcRef
	desc := descendantsOf(procs, []int{self}, j)
	for _, p := range procs {
		if !desc[p.PID] || p.PID == mainPID {
			continue
		}
		if start := startOf(&p); start != "" {
			out = append(out, ProcRef{PID: p.PID, Start: start})
		}
	}
	slices.SortFunc(out, func(a, b ProcRef) int { return a.PID - b.PID })
	return out
}

// listBelow lists the live processes that descend from self. Linux replaces
// it with a lister that reads the environment of those processes only.
var listBelow = func(self int) ([]TagProc, error) {
	procs, err := listProcs()
	if err != nil {
		return nil, err
	}
	return procsBelow(procs, self), nil
}

// procsBelow returns the processes of procs that descend from self by plain
// parent links, self excluded. It applies no tag filter: the job's own tagged
// main child and a nested job's processes are both listed, so the sampler can
// subtract a nested subtree it sees. splitTree and leftoverRefs apply the
// job-aware rule to the result.
func procsBelow(procs []TagProc, self int) []TagProc {
	rows := make([]procRow, len(procs))
	for i, p := range procs {
		rows[i] = procRow{pid: p.PID, ppid: p.PPID}
	}
	below := map[int]bool{}
	for _, pid := range walkBelow(rows, self, 0) {
		below[pid] = true
	}
	var out []TagProc
	for _, p := range procs {
		if below[p.PID] {
			out = append(out, p)
		}
	}
	return out
}

// procRow is one process of a table walk: its pid, parent and owner uid.
type procRow struct {
	pid, ppid int
	uid       uint32
}

// walkBelow returns the pids that descend from self by parent links through
// the rows owned by uid, self excluded, in breadth-first order. A process of
// another user is neither listed nor walked through, like listProcs, which
// keeps only the user's processes: those are the ones that can be signalled.
func walkBelow(rows []procRow, self int, uid uint32) []int {
	children := map[int][]int{}
	for _, r := range rows {
		if r.uid == uid {
			children[r.ppid] = append(children[r.ppid], r.pid)
		}
	}
	var out []int
	seen := map[int]bool{self: true}
	queue := []int{self}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, c := range children[cur] {
			if seen[c] {
				continue
			}
			seen[c] = true
			out = append(out, c)
			queue = append(queue, c)
		}
	}
	return out
}

// supervisorAdopts says whether a supervisor adopts and reaps orphaned
// descendants. It is true except in the test binary, whose own children an
// in-process supervisor must leave alone.
var supervisorAdopts = true
