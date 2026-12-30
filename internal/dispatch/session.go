package dispatch

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/stanlrt/spindle/internal/gitx"
	"github.com/stanlrt/spindle/internal/lifecycle"
	"github.com/stanlrt/spindle/internal/session"
	"github.com/stanlrt/spindle/internal/task"
)

// The functions in this file run inside the session of a builder. They write
// files in its worktree, and never the store.

// ErrNoTask means that a folder is in no task worktree.
var ErrNoTask = errors.New("this folder is in no task worktree")

// InTask reports whether this Repo was opened inside a task worktree.
func (r *Repo) InTask() bool {
	_, err := r.attemptHere()
	return err == nil
}

// attemptHere returns the attempt whose worktree the command runs in, or
// ErrNoTask.
func (r *Repo) attemptHere() (attempt, error) {
	a, ok, err := readFile[attempt](r.here, attemptFile)
	if err == nil && !ok {
		err = ErrNoTask
	}
	return a, err
}

// refuse says no to a command, with the state of the task and what it takes now.
func (r *Repo) refuse(id string, by lifecycle.Role, why string) error {
	rec, err := r.store.Record(id)
	if err != nil {
		return err
	}
	return &lifecycle.Refusal{Task: id, State: rec.State, Why: why, Valid: lifecycle.ValidCommands(rec, by, lifecycle.Situation{})}
}

// speaker returns the attempt here if its session runs this command, and a
// *lifecycle.Refusal otherwise.
func (r *Repo) speaker(getenv func(string) string) (attempt, error) {
	a, err := r.attemptHere()
	if err != nil {
		return a, err
	}
	h, err := r.harness(a.Harness)
	if err != nil {
		return a, err
	}
	switch id := h.SessionID(getenv); {
	case id == "":
		return a, r.refuse(a.Task, lifecycle.Builder, "only the session of the builder can claim, and this command runs in no session of "+a.Harness)
	case a.Session == "":
		return a, r.refuse(a.Task, lifecycle.Builder, "spindle does not know this session yet; run the command again in a few seconds")
	case a.Session != id:
		return a, r.refuse(a.Task, lifecycle.Builder, fmt.Sprintf("the session %s has taken over this task, so stop working on it", a.Session))
	}
	return a, nil
}

// Finish is `task finish`: the session claims that the task is done (or, for a
// reviewer session, submits the validated review report).
func (r *Repo) Finish(ctx context.Context, getenv func(string) string, reportFile string) error {
	a, err := r.speaker(getenv)
	if err != nil {
		return err
	}
	report, err := os.ReadFile(reportFile)
	if err != nil {
		return r.refuse(a.Task, lifecycle.Builder, "the report cannot be read: "+err.Error())
	}
	if a.Role == roleReviewer {
		return r.finishReviewer(ctx, a, reportFile, report)
	}
	rec, err := r.store.Record(a.Task)
	if err != nil {
		return err
	}
	if err := lifecycle.Check(rec, lifecycle.Request{Command: lifecycle.CommandFinish, By: lifecycle.Builder}, lifecycle.Situation{}); err != nil {
		return err
	}
	c, err := r.newClaim(ctx, a, finishes)
	if err != nil {
		return err
	}
	c.Report = string(report)
	t, err := r.openTrunk(ctx)
	if err != nil {
		return err
	}
	v, err := r.readView(ctx, t, nil)
	if err != nil {
		return err
	}
	if outcome := v.closed[a.Task]; outcome != "" && !v.open(a.Task) {
		return r.refuse(a.Task, lifecycle.Builder, "the task is closed on trunk as "+string(outcome)+", so stop working on it")
	}
	why, err := r.checkFinish(ctx, t, v, rec, r.here, c)
	if err != nil {
		return err
	}
	if why != "" {
		return r.refuse(a.Task, lifecycle.Builder, why)
	}
	_ = os.Remove(inWorkspace(r.here, waitingFile))
	return writeFile(r.here, claimFile, c)
}

func (r *Repo) finishReviewer(ctx context.Context, a attempt, reportFile string, report []byte) error {
	spec, ok, err := readFile[reviewSpec](r.here, reviewQuestionsFile)
	if err != nil {
		return err
	}
	if !ok {
		return r.refuse(a.Task, lifecycle.Builder, "reviewer questions file is missing from "+inWorkspace(r.here, reviewQuestionsFile))
	}
	parsed, problems := task.ParseReview(reportFile, report, spec.Questions)
	if len(problems) == 0 {
		problems = parsed.CheckCoverage(reportFile, spec.ExpectedFiles)
	}
	if len(problems) > 0 {
		var all []string
		for _, p := range problems {
			all = append(all, p.Error())
		}
		return r.refuse(a.Task, lifecycle.Builder, strings.Join(all, "\n"))
	}
	c, err := r.newClaim(ctx, a, finishes)
	if err != nil {
		return err
	}
	c.Report = string(report)
	_ = os.Remove(inWorkspace(r.here, waitingFile))
	return writeFile(r.here, claimFile, c)
}

// Block is `task block`: the session cannot go on without a person.
func (r *Repo) Block(ctx context.Context, getenv func(string) string, text string) error {
	a, err := r.speaker(getenv)
	if err != nil {
		return err
	}
	if a.Role == roleReviewer {
		return r.refuse(a.Task, lifecycle.Builder, "reviewers cannot run task block; write your TOML review report and run `spindle task finish --report .spindle/review.toml`")
	}
	if strings.TrimSpace(text) == "" {
		return r.refuse(a.Task, lifecycle.Builder, "the reason or question is missing")
	}
	rec, err := r.store.Record(a.Task)
	if err != nil {
		return err
	}
	if err := lifecycle.Check(rec, lifecycle.Request{Command: lifecycle.CommandBlock, By: lifecycle.Builder}, lifecycle.Situation{}); err != nil {
		return err
	}
	c, err := r.newClaim(ctx, a, blocks)
	if err != nil {
		return err
	}
	c.Text = text
	_ = os.Remove(inWorkspace(r.here, waitingFile))
	return writeFile(r.here, claimFile, c)
}

func (r *Repo) newClaim(ctx context.Context, a attempt, k claimKind) (claim, error) {
	head, err := (&gitx.Repo{Root: r.here}).Git(ctx, "rev-parse", "HEAD")
	return claim{
		Claim: lifecycle.Claim{ID: rand.Text(), Nonce: a.Nonce, Session: a.Session, Commit: head},
		Kind:  k, At: r.Now(),
	}, err
}

// SessionStart is the session-start hook. In a task worktree it writes the hook
// proof and returns a text for the session. Elsewhere the error is ErrNoTask.
func (r *Repo) SessionStart(_ context.Context, payload []byte) (string, error) {
	a, in, err := r.hook(session.HookStart, payload)
	if err != nil {
		return "", err
	}
	if in.SessionID == "" {
		return "", errors.New("the session-start hook payload has no session id")
	}
	proofs, err := readProofs(r.here, a.Nonce)
	if err != nil {
		return "", err
	}
	if !slices.ContainsFunc(proofs, func(existing lifecycle.Proof) bool { return existing.Session == in.SessionID }) {
		p := proof{Proof: lifecycle.Proof{Nonce: a.Nonce, Session: in.SessionID}, Source: in.Source, At: r.Now()}
		if err := appendProof(r.here, p); err != nil {
			return "", err
		}
	}
	role := cmp.Or(a.Role, roleBuilder)
	state := ""
	if rec, err := r.store.Record(a.Task); err == nil {
		state = fmt.Sprintf(" (%s)", rec.State)
	}
	text := fmt.Sprintf("You are the %s of the task %s%s, attempt %d. Its files are in %s/.\n", role, a.Task, state, a.Attempt, taskDir)
	if role == roleReviewer {
		return text + reviewerHowToEnd, nil
	}
	return text + howToEnd, nil
}

const howToEnd = `Work only in this worktree and on the branch that is checked out.
A turn ends with one of these commands, unless a command still runs in the background:
  spindle task finish --report <file>
  spindle task block "<reason or question>"
`

const reviewerHowToEnd = `This is a read-only end review checkout. Do not modify tracked files.
End your turn by writing your TOML review report and running:
  spindle task finish --report .spindle/review.toml
`

// Stop is the stop hook. A text that is not empty refuses the end of the turn.
// Outside a task worktree the error is ErrNoTask.
func (r *Repo) Stop(ctx context.Context, payload []byte) (refusal string, err error) {
	a, in, err := r.hook(session.HookStop, payload)
	if err != nil {
		return "", err
	}
	bound := a.Session == in.SessionID
	if a.Session == "" {
		// The harness has not reported the session yet. Its hook proof tells.
		proofs, err := readProofs(r.here, a.Nonce)
		if err != nil {
			return "", err
		}
		for _, p := range proofs {
			bound = bound || p.Session == in.SessionID
		}
	}
	if !bound {
		return "", nil
	}
	if len(in.Background) > 0 {
		return "", writeFile(r.here, waitingFile, waiting{Nonce: a.Nonce, Background: in.Background})
	}
	if err := os.Remove(inWorkspace(r.here, waitingFile)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	c, ok, err := readClaim(r.here)
	if err != nil {
		return "", err
	}
	if ok && c.Nonce == a.Nonce {
		if a.Role == roleReviewer {
			if c.Kind == finishes {
				return "", nil
			}
			return fmt.Sprintf("The review of task %s needs a finish report, not a block claim.\n", a.Task) + reviewerHowToEnd, nil
		}
		head, err := (&gitx.Repo{Root: r.here}).Git(ctx, "rev-parse", "HEAD")
		if err != nil || head == c.Commit {
			return "", err
		}
		return "You committed after your claim, so it no longer counts. Claim again:\n" + howToEnd, nil
	}
	if a.Role == roleReviewer {
		return fmt.Sprintf("The review of task %s has no report yet, so your turn must not end.\n", a.Task) + reviewerHowToEnd, nil
	}
	return fmt.Sprintf("The task %s has no claim yet, so your turn must not end.\n", a.Task) + howToEnd, nil
}

// hook reads the payload with the adapter that the attempt names.
func (r *Repo) hook(event string, payload []byte) (attempt, session.HookInput, error) {
	a, err := r.attemptHere()
	if err != nil {
		return a, session.HookInput{}, err
	}
	h, err := r.harness(a.Harness)
	if err != nil {
		return a, session.HookInput{}, err
	}
	in, err := h.DecodeHook(event, payload)
	return a, in, err
}
