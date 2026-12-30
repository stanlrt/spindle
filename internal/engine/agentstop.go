package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/stanlrt/spindle/internal/config"
	"github.com/stanlrt/spindle/internal/flock"
	"github.com/stanlrt/spindle/internal/jobs"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/report"
	"github.com/stanlrt/spindle/internal/state"
)

// StopDecoder decodes the agent-stop payload of one harness. step is the step
// id the agent ran, f the facts the harness knows, background the background
// work the agent left running. ok is false when the payload cannot be read.
type StopDecoder func(payload []byte) (step, agentID string, f state.StepFacts, background []string, ok bool)

var (
	stopDecoderMu sync.Mutex
	stopDecoder   StopDecoder
	stopHarness   string
)

// RegisterStopDecoder sets the decoder AgentStopMain uses and name, the
// harness whose agent-stop payload it decodes. That harness's agent-stop hook
// records each agent's token counts in the step's facts, which spindle done
// merges, so its done line has no --tokens (R13). A nil d registers no
// harness.
func RegisterStopDecoder(name string, d StopDecoder) {
	stopDecoderMu.Lock()
	defer stopDecoderMu.Unlock()
	stopHarness, stopDecoder = name, d
}

// currentStopHarness returns the registered harness name and decoder.
func currentStopHarness() (string, StopDecoder) {
	stopDecoderMu.Lock()
	defer stopDecoderMu.Unlock()
	return stopHarness, stopDecoder
}

func currentStopDecoder() StopDecoder {
	_, d := currentStopHarness()
	return d
}

// StopHarnessRegistered reports whether harness name has the registered stop
// decoder: its agent-stop hook records the tokens.
func StopHarnessRegistered(name string) bool {
	n, d := currentStopHarness()
	return d != nil && name != "" && n == name
}

// DecodeStop decodes payload with the registered stop decoder. ok is false
// when no decoder is registered.
func DecodeStop(payload []byte) (step, agentID string, f state.StepFacts, background []string, ok bool) {
	dec := currentStopDecoder()
	if dec == nil {
		return "", "", state.StepFacts{}, nil, false
	}
	return dec(payload)
}

const (
	// maxStopPayload bounds the agent-stop payload read from stdin.
	maxStopPayload = 1 << 20
	// stopGuardDir is the run subdirectory that holds the stop counts and
	// the markers the next marking pass turns into ledger notes.
	stopGuardDir = "stop-guard"
	// stopGuardBlocks is how many stops of one step the guard blocks; the
	// next one is allowed and recorded as a give-up.
	stopGuardBlocks = 2
	gaveUpSuffix    = ".gaveup"
	noStepPrefix    = "no-step-"
	// stopCountLock bounds the wait for another stop of the same step.
	stopCountLock = 10 * time.Second
)

// AgentStopMain is the agent-stop guard. It reads the harness payload from
// stdin and returns 2 with the reasons on stderr when the agent's step is not
// ready to end: its report is missing or does not parse, a job or tagged
// process of the step is alive, or the agent left background work. It
// returns 0 (allow) on any error, with no run, no decoder, or a step that is
// not a running agent step, and on the third stop of a step. It takes no
// engine lock.
func AgentStopMain(ctx context.Context, stdin io.Reader, stderr io.Writer) int {
	dec := currentStopDecoder()
	if dec == nil || stdin == nil {
		return 0
	}
	payload, err := io.ReadAll(io.LimitReader(stdin, maxStopPayload+1))
	if err != nil || len(payload) > maxStopPayload {
		return 0
	}
	root, err := cwdRoot()
	if err != nil {
		return 0
	}
	store, err := state.Active(root)
	if err != nil {
		return 0
	}
	rs, err := store.Load()
	if err != nil || rs.Finished != nil {
		return 0
	}
	step, agentID, f, background, ok := dec(payload)
	if !ok || step == "" {
		if agentStepsRunning(rs) {
			markNoStep(store)
		}
		return 0
	}
	rec := rs.Steps[step]
	if state.Archived(step) || rec == nil || rec.State != state.StepRunning || rec.Kind != model.StepKindAgent {
		return 0
	}
	if f.AgentID == "" {
		f.AgentID = agentID
	}
	if err := store.WriteFacts(step, f); err != nil {
		fmt.Fprintf(stderr, "spindle: agent stop: %v\n", err)
	}

	var reasons []string
	if rec.Role != model.RoleController && rec.Role != "" {
		path := rec.Report
		if path == "" {
			path = store.ReportPath(rec.ID, rec.Attempt)
		}
		if rep, err := report.ParseFile(path); err != nil {
			reasons = append(reasons, fmt.Sprintf("report: write %s as your template says, front matter first; %v", path, err))
		} else if err := report.Validate(rep, rec.Role, rec.Statuses); err != nil {
			reasons = append(reasons, fmt.Sprintf("report: %v; fix %s as your template says", err, path))
		}
	}
	cfg, _, err := config.Load(root)
	if err != nil {
		return 0
	}
	jobIDs, pids, err := stepLiveWork(&jobs.Options{}, store, root, rs.ID, cfg, step)
	if err != nil {
		return 0
	}
	if len(jobIDs) > 0 || len(pids) > 0 {
		reasons = append(reasons, liveWorkReason(step, jobIDs, pids))
	}
	if len(background) > 0 {
		reasons = append(reasons, fmt.Sprintf("background work still runs: %s; stop it or wait for it before you stop", strings.Join(background, ", ")))
	}
	return stopVerdict(ctx, store, step, rec.Attempt, reasons, stderr)
}

// liveWorkReason names the alive jobs and processes of step and how to end
// them.
func liveWorkReason(step string, jobIDs []string, pids []int) string {
	var parts []string
	if len(jobIDs) > 0 {
		parts = append(parts, "jobs "+strings.Join(jobIDs, ", "))
	}
	if len(pids) > 0 {
		s := make([]string, len(pids))
		for i, p := range pids {
			s[i] = strconv.Itoa(p)
		}
		parts = append(parts, "processes "+strings.Join(s, ", "))
	}
	hint := "run spindle stop --step " + step
	if len(jobIDs) > 0 {
		hint += " or spindle wait " + strings.Join(jobIDs, " ")
	}
	return fmt.Sprintf("step %s still has live work: %s; %s", step, strings.Join(parts, "; "), hint)
}

// stopVerdict counts a blocked stop under a per-step file lock, so two stops
// at once count twice. With no reasons the count is cleared. The stop after
// stopGuardBlocks blocks is allowed and leaves a .gaveup marker. A done ctx
// allows the stop; the lock wait is stopCountLock, cut to ctx's deadline.
func stopVerdict(ctx context.Context, store *state.Store, step string, attempt int, reasons []string, stderr io.Writer) int {
	dir := filepath.Join(store.Dir, stopGuardDir)
	count := filepath.Join(dir, state.FileName(step, attempt))
	if len(reasons) == 0 {
		_ = os.Remove(count)
		return 0
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return 0
	}
	if ctx.Err() != nil {
		return 0
	}
	wait := stopCountLock
	if dl, ok := ctx.Deadline(); ok {
		wait = min(wait, time.Until(dl))
	}
	if wait <= 0 {
		return 0
	}
	unlock, err := flock.Lock(count+".lock", wait)
	if err != nil {
		return 0
	}
	defer unlock()
	n := 0
	if b, err := os.ReadFile(count); err == nil {
		n, _ = strconv.Atoi(strings.TrimSpace(string(b)))
	}
	if n >= stopGuardBlocks {
		_ = state.WriteFileAtomic(dir, filepath.Base(count)+gaveUpSuffix, []byte(step+"\n"))
		_ = os.Remove(count)
		return 0
	}
	if err := state.WriteFileAtomic(dir, filepath.Base(count), []byte(strconv.Itoa(n+1)+"\n")); err != nil {
		return 0
	}
	fmt.Fprintf(stderr, "spindle: do not stop yet (block %d of %d):\n", n+1, stopGuardBlocks)
	for _, r := range reasons {
		fmt.Fprintf(stderr, "- %s\n", r)
	}
	return 2
}

// agentStepsRunning reports whether any live record is a running agent step.
func agentStepsRunning(rs *state.RunState) bool {
	for key, r := range rs.Steps {
		if !state.Archived(key) && r.State == state.StepRunning && r.Kind == model.StepKindAgent {
			return true
		}
	}
	return false
}

// markNoStep leaves a no-step marker for the next marking pass.
func markNoStep(store *state.Store) {
	dir := filepath.Join(store.Dir, stopGuardDir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return
	}
	f, err := os.OpenFile(filepath.Join(dir, fmt.Sprintf("%s%d", noStepPrefix, time.Now().UnixNano())), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err == nil {
		f.Close()
	}
}

// stepAliveJobs lists the ids of the alive jobs of step in jobsDir.
func stepAliveJobs(jobsDir, step string) ([]string, error) {
	all, err := jobs.List(jobsDir)
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, j := range all {
		if j.Step == step && jobs.Alive(j) {
			ids = append(ids, j.ID)
		}
	}
	return ids, nil
}

// stepLiveWork lists the alive jobs of step and its tagged processes that
// no spare rule covers. The shared helpers come from o: the agent-stop guard
// passes none, so it reports them.
func stepLiveWork(o *jobs.Options, store *state.Store, root, runID string, cfg *config.Config, step string) (jobIDs []string, pids []int, err error) {
	jobIDs, err = stepAliveJobs(store.JobsDir(), step)
	if err != nil {
		return nil, nil, err
	}
	procs, err := jobs.Tagged(store.JobsDir(), jobs.Selector{Run: jobs.RunToken(root, runID), Step: step})
	if err != nil {
		return nil, nil, err
	}
	for _, p := range o.Unspared(procs, sparesOf(cfg)) {
		pids = append(pids, p.PID)
	}
	return jobIDs, pids, nil
}

// stopGuardNotes turns each .gaveup and no-step marker under
// <run dir>/stop-guard/ into one ledger note and removes it, and removes the
// count lock files whose count file is gone. It runs only in a marking pass.
func (p *pass) stopGuardNotes() {
	if !p.mark {
		return
	}
	dir := filepath.Join(p.store.Dir, stopGuardDir)
	entries, err := os.ReadDir(dir)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			fmt.Fprintf(os.Stderr, "spindle: stop guard: %v\n", err)
		}
		return
	}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() {
			continue
		}
		path := filepath.Join(dir, name)
		switch {
		case strings.HasSuffix(name, gaveUpSuffix):
			step, subject := "", name
			if b, err := os.ReadFile(path); err == nil && strings.TrimSpace(string(b)) != "" {
				step = strings.TrimSpace(string(b))
				subject = step
			}
			if os.Remove(path) == nil {
				p.note(step, stepTask(step), "stop guard gave up on %s after %d blocks", subject, stopGuardBlocks)
			}
		case strings.HasSuffix(name, ".lock"):
			reapCountLock(dir, name)
		case strings.HasPrefix(name, noStepPrefix):
			if os.Remove(path) == nil {
				p.note("", "", "an agent stopped with no step id while agent steps ran")
			}
		}
	}
}

// reapCountLock removes the count lock file name in dir when its count file
// is gone and no stop holds the lock; a held lock is left alone. Trade-off:
// a stop that opened the old inode just before the removal locks it while
// the next stop locks a fresh file, so both can read the same count and write
// it. At most one uncounted block (the agent gets one extra block), never a
// lost block.
func reapCountLock(dir, name string) {
	if _, err := os.Stat(filepath.Join(dir, strings.TrimSuffix(name, ".lock"))); !errors.Is(err, fs.ErrNotExist) {
		return
	}
	path := filepath.Join(dir, name)
	unlock, ok, err := flock.TryLock(path)
	if err != nil || !ok {
		return
	}
	_ = os.Remove(path)
	unlock()
}
