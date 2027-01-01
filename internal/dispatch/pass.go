package dispatch

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/stanlrt/spindle/internal/gate"
	"github.com/stanlrt/spindle/internal/lifecycle"
	"github.com/stanlrt/spindle/internal/rounds"
	"github.com/stanlrt/spindle/internal/session"
	"github.com/stanlrt/spindle/internal/task"
	"github.com/stanlrt/spindle/internal/trunk"
)

// view is what one version of trunk says. Nothing changes it, so runs may read
// it.
type view struct {
	trunk.State
	graph *task.Graph
	// closed holds the last outcome of each closed task.
	closed map[string]task.Outcome
	// control is the last valid version of .spindle.toml, and controlErr what is
	// wrong with the present one.
	control    Control
	controlErr error
	localStamp localConfigStamp
	// builders holds the ends of the builder branches.
	builders map[string]string
	// taskMeta holds git-derived author and queued time for each open task.
	taskMeta map[string]task.TaskMeta
	// gates holds the valid gates read from trunk, gateProblems any parse
	// problems on trunk gates, and gateKey fingerprints all blocking gates.
	gates                []gate.Gate
	gateFolders          []gate.Folder
	gateProblems         []gate.Problem
	gateEntries          []trunk.Entry
	gateKey              string
	pluginProtectedGlobs []string
}

// readView reads trunk. old may be nil.
func (r *Repo) readView(ctx context.Context, t *trunk.Trunk, old *view) (*view, error) {
	tips, err := t.Tips(ctx)
	if err != nil {
		return nil, err
	}
	if old != nil && old.Commit == tips.Trunk {
		v := *old
		v.builders = tips.Builders
		stamp := stampLocalConfig(r.main)
		if stamp != old.localStamp || old.controlErr != nil {
			v.localStamp = stamp
			v.control, v.controlErr = r.readControl(old.State.Control)
			if v.controlErr != nil {
				v.control = old.control
				v.pluginProtectedGlobs = old.pluginProtectedGlobs
			} else {
				v.pluginProtectedGlobs = inRepoPluginGlobs(r.main, v.control.Plugins)
			}
		}
		if v.taskMeta == nil && len(v.Folders) > 0 {
			openIDs := make([]string, len(v.Folders))
			for i, f := range v.Folders {
				openIDs[i] = f.ID()
			}
			if meta, merr := r.loadTaskMeta(ctx, t, tips.Trunk, openIDs); merr == nil {
				v.taskMeta = meta
			}
		}
		return &v, nil
	}
	state, err := t.Read(ctx, tips.Trunk)
	if err != nil {
		return nil, err
	}
	v := r.newView(state)
	v.builders = tips.Builders
	cached, gerr := r.loadTrunkGates(ctx, t, tips.Trunk)
	if gerr != nil {
		return nil, fmt.Errorf("load gates from trunk: %w", gerr)
	}
	v.gates, v.gateFolders, v.gateProblems = cached.gates, cached.folders, cached.problems
	v.gateEntries, v.gateKey = cached.entries, cached.gateKey
	if len(state.Folders) > 0 {
		openIDs := make([]string, len(state.Folders))
		for i, f := range state.Folders {
			openIDs[i] = f.ID()
		}
		if meta, merr := r.loadTaskMeta(ctx, t, tips.Trunk, openIDs); merr == nil {
			v.taskMeta = meta
		}
	}
	if v.controlErr != nil && old != nil {
		v.control = old.control
		v.pluginProtectedGlobs = old.pluginProtectedGlobs
	}
	return v, nil
}

func (r *Repo) newView(state trunk.State) *view {
	v := &view{State: state, graph: task.NewGraph(state.Folders, state.Closed), closed: map[string]task.Outcome{}}
	for _, f := range state.Closed {
		if lines, err := f.Closings(); err == nil {
			if out := task.LastTaskOutcome(lines, f.ID); out == task.Done || out == task.Cancelled {
				v.closed[f.ID] = out
			}
		}
	}
	v.localStamp = stampLocalConfig(r.main)
	v.control, v.controlErr = r.readControl(state.Control)
	if v.controlErr == nil {
		v.pluginProtectedGlobs = inRepoPluginGlobs(r.main, v.control.Plugins)
	}
	return v
}

// blobs returns the files of an open task as a record keeps them.
func (v *view) blobs(id string) lifecycle.Blobs { return lifecycle.Blobs(v.Blobs[id]) }

// open reports whether the task has a folder on trunk.
func (v *view) open(id string) bool {
	_, ok := v.graph.Task(id)
	return ok
}

func (s *server) readTrunk(ctx context.Context) error {
	v, err := s.readView(ctx, s.trunk, s.view)
	if err != nil {
		return err
	}
	if s.view != nil && v.Commit != s.view.Commit {
		s.trunkMoved = true
		s.prevGates = s.view.gates
		s.prevGraph = s.view.graph
	}
	if s.view == nil || v.Commit != s.view.Commit {
		s.merges = map[string]trunk.Merge{}
	}
	if s.gateKeys != nil && v.Commit != "" {
		s.gateKeys[v.Commit] = v.gateKey
	}
	s.view = v
	if s.ctx != nil {
		s.fault(controlFile, s.view.controlErr)
		if len(s.view.gateProblems) > 0 {
			s.fault("gates on trunk", fmt.Errorf("%s", s.view.gateProblems[0].Error()))
		} else {
			s.fault("gates on trunk", nil)
		}
		if len(s.view.ClosedProblems) > 0 {
			s.fault("closed.tsv", fmt.Errorf("%s", s.view.ClosedProblems[0].Error()))
		} else {
			s.fault("closed.tsv", nil)
		}
	}
	return nil
}

// pass compares what is known with the records, steps them, and starts what is
// due. It waits for no look and no run.
func (s *server) pass() {
	records := s.note()
	s.recoverPendingTelemetry(records)
	s.lookAtServer(records)
	s.lookAtSessions(records)
	s.startSessions()
	s.startEffects()
	s.reconcilePackClosed()
	s.reconcilePruneRecords()
	s.reconcileUpkeep(records)
}

// note does the part of a pass that starts nothing. Phases run across all
// records in the order of the spec: trunk closures first (so closed tasks clear
// harness rows before other tasks report failures), then spec changes (so a
// spec change is queued before a claim in the same pass), then proofs and
// claims, and at last session states, timers and candidates.
func (s *server) note() []lifecycle.Record {
	s.now = s.Now()
	trunkErr := s.readTrunk(s.ctx)
	s.fault("read trunk", trunkErr)
	records := s.records()
	s.readMerges(records)
	records = s.phase(records, s.followTrunk)
	for _, id := range s.unreadable() {
		if !s.view.open(id) && s.view.closed[id] != "" {
			s.apply(id, lifecycle.Input{
				Event: lifecycle.EventClosed, Outcome: s.view.closed[id],
				Branch: trunk.BuilderBranch(id), Worktree: s.worktreeOf(s.view.control, id),
			})
		}
	}
	records = s.phase(records, s.followSpec)
	records = s.phase(records, s.adopt, s.noteProof, s.noteClaim)
	records = s.phase(records, s.noteSession, s.noteTime)
	if trunkErr == nil {
		records = s.phase(records, s.followCandidate)
		records = s.phase(records, s.followGates)
		s.followLanes(records)
		clear(s.looks.rejected)
	}
	s.trunkMoved, s.prevGates, s.prevGraph = false, nil, nil
	clear(s.looks.seen)
	return s.records()
}

func (s *server) phase(records []lifecycle.Record, notes ...func(lifecycle.Record) lifecycle.Record) []lifecycle.Record {
	out := make([]lifecycle.Record, 0, len(records))
	for _, r := range records {
		for _, note := range notes {
			r = note(r)
			if r.Task == "" {
				break
			}
		}
		if r.Task != "" {
			out = append(out, r)
		}
	}
	return out
}

func (s *server) records() []lifecycle.Record {
	records, err := s.store.Records()
	s.fault("read the records", err)
	return records
}

// readMerges joins trunk with every commit that a task has to offer.
func (s *server) readMerges(records []lifecycle.Record) {
	var missing []string
	want := func(commit string) {
		if _, ok := s.merges[commit]; !ok && commit != "" && !slices.Contains(missing, commit) {
			missing = append(missing, commit)
		}
	}
	for _, r := range records {
		if !r.Running() {
			continue
		}
		want(s.view.builders[r.Task])
		if r.Accepted != "" {
			want(r.Accepted)
		}
		if r.Candidate != nil {
			want(r.Candidate.Commit)
		}
	}
	if len(missing) == 0 {
		return
	}
	got, err := s.trunk.Merges(s.ctx, s.view.Commit, missing)
	s.fault("join trunk with the branches", err)
	for i, m := range got {
		if err == nil {
			s.merges[missing[i]] = m
		}
	}
}

// apply steps a record, unless that would change nothing. A pass finds the same
// thing again and again, which must not fill the log.
func (s *server) apply(id string, c lifecycle.Change) (lifecycle.Result, bool) {
	subject := "task " + id
	r, err := s.store.Record(id)
	unreadableClose := false
	if errors.As(err, new(*lifecycle.UnreadableError)) {
		if in, ok := c.(lifecycle.Input); ok && in.Event == lifecycle.EventClosed {
			unreadableClose = true
			err = nil
		}
	}
	if err != nil {
		s.fault(subject, err)
		return lifecycle.Result{}, false
	}
	if !unreadableClose {
		f, err := s.store.Facts()
		if err != nil {
			s.fault(subject, err)
			return lifecycle.Result{Record: r}, false
		}
		if would, err := lifecycle.Apply(r, f, c); err == nil && would.Row == "" && !would.Remove &&
			reflect.DeepEqual(would.Record, r) && reflect.DeepEqual(would.Harnesses, f.Harnesses) {
			return would, would.Dropped == ""
		}
	}
	res, err := s.store.Apply(id, c)
	if noLine := (*lifecycle.LogError)(nil); errors.As(err, &noLine) {
		s.Log(err.Error())
		err = nil
	}
	s.fault(subject, err)
	if err != nil {
		return lifecycle.Result{Record: r}, false
	}
	if res.Dropped == "" {
		s.emitTelemetryIfTerminal(s.ctx, s.trunk, s.view, s.prevGraph, res.From, res.PrevStep, res.Record)
	}
	return res, res.Dropped == ""
}

// missingFolderHelp tells the user how to recover when a running task's folder
// vanished from trunk without a closing line.
func missingFolderHelp(id string) string {
	return fmt.Sprintf("put %s%s/ back on trunk and reply, or run spindle task cancel %s", tasksDir, id, id)
}

// change applies c to r and returns the new record. It is empty after the
// record was removed.
func (s *server) change(r lifecycle.Record, c lifecycle.Change) lifecycle.Record {
	res, _ := s.apply(r.Task, c)
	if res.Remove {
		return lifecycle.Record{}
	}
	return res.Record
}

func (s *server) followTrunk(r lifecycle.Record) lifecycle.Record {
	open, outcome := s.view.open(r.Task), s.view.closed[r.Task]
	switch {
	case r.State.Final() && open:
		return s.change(r, lifecycle.Reopened{})
	case !r.State.Final() && !open && outcome != "":
		return s.change(r, lifecycle.Input{Event: lifecycle.EventClosed, Outcome: outcome})
	case r.Running() && r.State != lifecycle.Blocked && !open && outcome == "":
		return s.change(r, lifecycle.Input{Event: lifecycle.EventFolderGone, Text: missingFolderHelp(r.Task)})
	}
	return r
}

// adopt finds the session of a launch that another process left open. Its hook
// proof tells the id.
func (s *server) adopt(r lifecycle.Record) lifecycle.Record {
	e, open := r.Effect(lifecycle.Launch)
	if !open || e.Run == 0 || !r.Launched || s.alive(r.Task, e) {
		return r
	}
	proofs, err := readProofs(r.Worktree, r.Nonce)
	s.fault("hook proofs of "+r.Task, err)
	if len(proofs) == 0 || !s.nameSession(r, proofs[0].Session) {
		return r
	}
	return s.change(r, lifecycle.Started{Run: e.Run, Session: lifecycle.Session{Harness: r.Session.Harness, ID: proofs[0].Session}})
}

// nameSession writes the id of the session into attempt.json. It returns false
// when the file belongs to another attempt, or cannot be written.
func (r *Repo) nameSession(rec lifecycle.Record, id string) bool {
	a, ok, err := readFile[attempt](rec.Worktree, attemptFile)
	if err == nil && ok && a.Nonce == rec.Nonce {
		if a.Session == id {
			return true
		}
		a.Session = id
		if err = writeFile(rec.Worktree, attemptFile, a); err == nil {
			return true
		}
	}
	if err != nil {
		r.Log(fmt.Sprintf("the session of %s: %v", rec.Task, err))
	}
	return false
}

func (s *server) noteProof(r lifecycle.Record) lifecycle.Record {
	if r.State.Final() || r.Worktree == "" {
		return r
	}
	if !r.Proven {
		proofs, err := readProofs(r.Worktree, r.Nonce)
		s.fault("hook proofs of "+r.Task, err)
		for _, p := range proofs {
			if !r.ProofCounts(p, s.now) {
				continue
			}
			// Without its id in attempt.json, the session could never claim.
			// Also repairs attempt.json if tryLaunch transiently failed to write it.
			if !s.nameSession(r, p.Session) {
				continue
			}
			r = s.change(r, p)
			break
		}
	}
	if r.State == lifecycle.Starting && r.Launched && r.Proven {
		r = s.change(r, lifecycle.Input{Event: lifecycle.EventSessionSeen})
	}
	return r
}

// claimed is like the function of that name. A claim that cannot be read may
// count.
func (s *server) claimed(r lifecycle.Record) bool {
	waits, err := claimed(r)
	s.fault("claim of "+r.Task, err)
	return waits || err != nil
}

func (s *server) noteClaim(r lifecycle.Record) lifecycle.Record {
	if r.State.Final() || r.Worktree == "" {
		return r
	}
	c, ok, err := readClaim(r.Worktree)
	if s.fault("claim of "+r.Task, err); err != nil || !ok {
		return r
	}
	state := r.ClaimState(c.Claim)
	if state == lifecycle.ClaimWaits || state == lifecycle.ClaimDealt {
		return r
	}
	in := lifecycle.Input{Event: lifecycle.EventBlock, Claim: c.Claim, Text: c.Text}
	if c.Kind == finishes {
		in = lifecycle.Input{Event: lifecycle.EventFinish, Claim: c.Claim}
	}
	if state == lifecycle.ClaimCounts && c.Kind == finishes {
		why, err := s.checkFinish(s.ctx, s.trunk, s.view, r, r.Worktree, c)
		if s.fault("check the claim of "+r.Task, err); err != nil {
			return r // the claim stays, and the next pass checks it again
		}
		if why == "" {
			err = s.keepClaim(r, c)
			if s.fault("keep the report of "+r.Task, err); err != nil {
				return r
			}
		} else {
			in.Event, in.Text = lifecycle.EventRejected, why
		}
	}
	return s.change(r, in)
}

func (s *server) noteSession(r lifecycle.Record) lifecycle.Record {
	g, ok := s.looks.seen[r.Task]
	if !ok || !r.Launched || g.attempt != r.Attempt || g.ref != ref(r) {
		return r
	}
	w := s.looks.watched[r.Task]
	if w.attempt != r.Attempt {
		w = watch{attempt: r.Attempt}
	}
	defer func() { s.looks.watched[r.Task] = w }()
	claimed := s.claimed(r)
	in := lifecycle.Input{Attempt: r.Attempt, Text: g.Detail}
	starting, building := r.State == lifecycle.Starting && !r.Proven, r.State == lifecycle.Building

	if g.State == session.Missing {
		if w.missing.IsZero() {
			w.missing = g.at
		}
		if g.at.Sub(w.missing) < s.Limits.Gap {
			return r // it may be too new for the list
		}
		in.Text = "the harness no longer lists the session"
	} else {
		w.missing = time.Time{}
	}
	switch g.State {
	case session.Working:
		// The record tells that the session waited, also after a restart.
		rested := !w.resting.IsZero() || r.BlockedBy == lifecycle.EventNeedsInput
		w.resting = time.Time{}
		if r.State != lifecycle.Blocked || !rested {
			return r
		}
		in.Event = lifecycle.EventInputGiven
	case session.Idle, session.NeedsInput:
		if w.resting.IsZero() {
			w.resting = g.at
		}
		switch {
		case g.State == session.NeedsInput && (r.State == lifecycle.Starting || building):
			in.Event, in.NoPrompt = lifecycle.EventNeedsInput, strings.TrimSpace(g.Detail) == ""
			if open := s.openCommand(r); open != "" {
				in.Text = strings.TrimSpace(in.Text + "\nopen the session: " + open)
			}
		case g.State == session.Idle && building && !claimed && g.at.Sub(w.resting) >= s.Limits.Idle && !s.waitsForCommand(r):
			in.Event, in.Text = lifecycle.EventIdle, forgottenClaim
		default:
			return r
		}
	case session.Ended, session.Missing:
		switch {
		case starting:
			in.Event = lifecycle.EventLaunchFailed
			in.Text = cmp.Or(in.Text, "the session ended before its hook proof") + "; " + lookHere
		case building && !claimed:
			in.Event = lifecycle.EventSessionLost
		default:
			return r
		}
	default:
		return r
	}
	return s.change(r, in)
}

const (
	forgottenClaim = "Your turn ended without a claim. Go on with the task. When it is done, run `spindle task finish --report <file>`. " +
		"If you cannot go on without a person, run `spindle task block \"<reason or question>\"`."
	// lookHere ends the reason of a launch that failed.
	lookHere = "spindle doctor checks the harness and its hooks"
)

// waitsForCommand reports whether the turn ended only to wait for a command.
func (s *server) waitsForCommand(r lifecycle.Record) bool {
	w, ok, err := readFile[waiting](r.Worktree, waitingFile)
	s.fault("background commands of "+r.Task, err)
	return ok && w.Nonce == r.Nonce && len(w.Background) > 0
}

// openCommand is how a person opens the session of the task.
func (r *Repo) openCommand(rec lifecycle.Record) string {
	h, err := r.harness(rec.Session.Harness)
	if err != nil || rec.Session.ID == "" {
		return ""
	}
	return h.OpenCommand(ref(rec))
}

func (s *server) noteTime(r lifecycle.Record) lifecycle.Record {
	if head := s.view.builders[r.Task]; (r.State == lifecycle.Starting || r.State == lifecycle.Building) && r.Launched && head != "" && head != r.Head {
		r = s.change(r, lifecycle.Progress{Head: head})
	}
	ev := r.Timeout(s.now, s.launches[r.Task])
	expired := s.looks.expired[r.Task]
	delete(s.looks.expired, r.Task)
	fileFailed := s.looks.fileFailed[r.Task]
	delete(s.looks.fileFailed, r.Task)
	switch {
	case ev == lifecycle.EventLaunchFailed:
		why := "the session gave no hook proof in time"
		if r.Session.ID == "" {
			why = "the harness did not report the session in time"
		}
		return s.change(r, lifecycle.Input{Event: ev, Attempt: r.Attempt, Text: why + "; " + lookHere})
	case ev == lifecycle.EventLeaseExpired && fileFailed != "":
		return s.change(r, lifecycle.Input{Event: ev, Attempt: r.Attempt, Interrupted: true, Text: fileFailed})
	case ev == lifecycle.EventLeaseExpired && expired == r.Attempt:
		return s.change(r, lifecycle.Input{Event: ev, Attempt: r.Attempt})
	case ev == lifecycle.EventLeaseExpired:
		s.lookAtFiles(r)
	}
	return r
}

func (s *server) followSpec(r lifecycle.Record) lifecycle.Record {
	now := s.view.blobs(r.Task)
	if !r.Running() || !s.view.open(r.Task) || now == r.Told {
		return r
	}
	if now.Spec == r.Told.Spec && now.Checks == r.Told.Checks && now.Task != r.Told.Task &&
		s.onlyPriorityChanged(s.ctx, s.trunk, r.Task, r.Told.Task, now.Task) {
		return r
	}
	var changedRules []rounds.Rule
	if r.State == lifecycle.Blocked && (r.BlockedBy == lifecycle.EventGatesFailed || r.BlockedBy == lifecycle.EventFindings) {
		changedRules = s.changedSpecRules(r, now)
	}
	return s.change(r, lifecycle.Input{Event: lifecycle.EventSpecChanged, Blobs: now, Text: changedFiles(r, now), ChangedRules: changedRules})
}

// changedFiles tells the agent what is new in its task.
func changedFiles(r lifecycle.Record, now lifecycle.Blobs) string {
	var files []string
	if now.Task != r.Told.Task {
		files = append(files, "task.toml")
	}
	if now.Spec != r.Told.Spec {
		files = append(files, "spec.md")
	}
	var text string
	if len(files) > 0 {
		text = fmt.Sprintf("The user changed %s of this task. Read the new version in %s/, and fit your work to it.", strings.Join(files, " and "), taskDir)
	}
	if now.Checks != r.Told.Checks {
		text = strings.TrimSpace(text + " The user changed the checks of this task. ")
		if now.Checks == "" {
			text += "There are none any more."
		} else {
			text += fmt.Sprintf("`git ls-tree -r %s` lists them, and `git show <object>` prints one.", now.Checks)
		}
	}
	return text
}

func (s *server) followCandidate(r lifecycle.Record) lifecycle.Record {
	if r.State != lifecycle.MergeReady {
		return r
	}
	c := r.Candidate
	if c == nil || (c.Ref == "" && c.Commit == "") {
		if r.Accepted != "" {
			if m := s.merges[r.Accepted]; m.Conflict {
				noResolve := false
				if _, p, err := s.plan(s.view, r.Task); err == nil {
					noResolve = !p.ResolveConflicts
				}
				return s.change(r, lifecycle.Input{Event: lifecycle.EventConflict, Commit: r.Accepted, NoResolveConflicts: noResolve, Text: s.askToMerge(m)})
			}
		}
		return r
	}
	if m := s.merges[c.Commit]; m.Conflict {
		if s.isPriorityOnlyCandidateConflict(r, m) {
			return r
		}
		noResolve := false
		if _, p, err := s.plan(s.view, r.Task); err == nil {
			noResolve = !p.ResolveConflicts
		}
		return s.change(r, lifecycle.Input{Event: lifecycle.EventConflict, Commit: c.Commit, NoResolveConflicts: noResolve, Text: s.askToMerge(m)})
	}
	if c.Ref != "" && s.looks.rejected[r.Task] == c.Commit {
		return s.change(r, lifecycle.Input{
			Event: lifecycle.EventPublishFail, Commit: c.Commit,
			Text: c.Ref + " was closed without a merge. A reply with a text sends the agent back to work, and one without a text publishes the same work again",
		})
	}
	return r
}

// isPriorityOnlyCandidateConflict reports whether a MergeReady candidate's
// merge conflict with trunk is solely a modify/delete conflict on its own
// task.toml caused by a priority-only change on trunk (while the builder's
// accepted branch commit itself merges cleanly).
func (s *server) isPriorityOnlyCandidateConflict(r lifecycle.Record, m trunk.Merge) bool {
	taskTomlPath := tasksDir + r.Task + "/task.toml"
	if len(m.ConflictFiles) != 1 || m.ConflictFiles[0] != taskTomlPath {
		return false
	}
	if r.Accepted == "" {
		return false
	}
	am, ok := s.merges[r.Accepted]
	if !ok || am.Conflict || am.Err() != nil {
		return false
	}
	return s.onlyPriorityChanged(s.ctx, s.trunk, r.Task, r.Told.Task, s.view.blobs(r.Task).Task)
}

// askToMerge tells the agent how to get rid of a conflict.
func (s *server) askToMerge(m trunk.Merge) string {
	return "Trunk has moved, and your work conflicts with it. " + mergeCommand(s.trunk, m)
}

func mergeCommand(t *trunk.Trunk, m trunk.Merge) string {
	files := ""
	if len(m.ConflictFiles) > 0 {
		files = " in " + strings.Join(m.ConflictFiles, ", ")
	}
	return fmt.Sprintf("Run `git merge %s`, resolve the conflicts%s, commit, and claim again.", trunkName(t), files)
}

// trunkName is trunk as the worktrees know it.
func trunkName(t *trunk.Trunk) string { return t.Remote + "/" + t.Branch }
