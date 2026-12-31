package land

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strings"
	"sync"

	"github.com/stanlrt/spindle/internal/gitx"
	"github.com/stanlrt/spindle/internal/task"
	"github.com/stanlrt/spindle/internal/trunk"
)

// DefaultBatchSize is the default maximum number of disjoint candidates landed
// together behind a single full verification run.
const DefaultBatchSize = 4

// maxRecords caps the in-memory outcome cache retained for Lookup so a
// long-lived BatchBackend has bounded memory usage.
const maxRecords = 1024

// VerifyFunc runs the full verification suite against a combined batch commit
// created in the git object database (without modifying any checkout). A nil
// error means the batch commit is green and safe to push to trunk.
type VerifyFunc func(ctx context.Context, commit string) error

// Stats tracks verification runs, batch attempts, bisections, and candidate
// outcomes across batch landing operations.
type Stats struct {
	VerifyRuns       int
	BatchesAttempted int
	Bisections       int
	LandedCount      int
	RejectedCount    int
	DeferredCount    int
}

func (s *Stats) add(other Stats) {
	s.VerifyRuns += other.VerifyRuns
	s.BatchesAttempted += other.BatchesAttempted
	s.Bisections += other.Bisections
	s.LandedCount += other.LandedCount
	s.RejectedCount += other.RejectedCount
	s.DeferredCount += other.DeferredCount
}

// CandidateOutcome records the landing result for one candidate in a batch.
type CandidateOutcome struct {
	Candidate Candidate
	Outcome   Outcome
	// Commit is the trunk commit that landed this candidate when Outcome is
	// OutcomeLanded, or the observed trunk tip when Outcome is OutcomeMoved.
	Commit string
	// Detail describes why a candidate was rejected, deferred, or moved.
	Detail string
	// Err holds the underlying error when Outcome is OutcomeRejected,
	// OutcomeMoved, or a conflict/missing/unrelated deferral.
	Err error
}

// storedRecord is the compact per-(ID, Commit) record cached in BatchBackend
// for Lookup. It omits Candidate.Title, Candidate.Body, and Err so long-lived
// backends do not retain large report payloads.
type storedRecord struct {
	Outcome Outcome
	Commit  string
	Detail  string
}

// BatchResult summarizes the outcome of a SubmitBatch call.
type BatchResult struct {
	// Outcomes maps Candidate.ID to its final outcome in this batch call.
	Outcomes map[string]CandidateOutcome
	// Ordered holds the outcomes in the same order as the input candidates.
	Ordered []CandidateOutcome
	// Landed lists candidates that landed on trunk.
	Landed []Candidate
	// Rejected lists candidates proven to fail verification.
	Rejected []Candidate
	// Deferred lists candidates that conflicted with trunk/batch tree, had
	// missing or unrelated commits, duplicated an earlier task ID, or exceeded
	// BatchSize and were left pending without tainting the batch.
	Deferred []Candidate
	// Moved lists candidates whose push could not complete because trunk moved.
	Moved []Candidate
	// TrunkTip is the latest trunk commit observed or pushed during this call.
	TrunkTip string
	// Stats summarizes the work performed during this SubmitBatch call.
	Stats Stats
}

// BatchBackend lands 1..BatchSize disjoint accepted candidates behind a single
// verification run using git merge-tree --write-tree, automatically bisecting
// on verification failure so only culprit candidate(s) are rejected while clean
// candidates still land.
//
// BatchBackend implements Backend so callers can either aggregate candidates
// and call SubmitBatch directly, or drive single candidates through the
// standard Backend interface.
type BatchBackend struct {
	// Trunk is the repository trunk to assemble commits on and push to.
	Trunk *trunk.Trunk
	// BatchSize is the maximum number of disjoint candidates combined into one
	// batch commit. A zero value defaults to DefaultBatchSize (4); negative
	// values are clamped to 1.
	BatchSize int
	// Verify runs the full verification suite on the assembled batch commit.
	// When nil, verification is treated as passing.
	Verify VerifyFunc

	// landMu serializes SubmitBatch (and Submit) calls on this BatchBackend so
	// concurrent callers do not race on PushTrunk while Lookup and Stats remain
	// non-blocking under mu.
	landMu sync.Mutex

	mu          sync.Mutex
	stats       Stats
	records     map[string]storedRecord
	recordOrder []string
}

var _ Backend = (*BatchBackend)(nil)

// NewBatchBackend returns a BatchBackend configured with tr, batchSize, and
// verify. When batchSize is 0, DefaultBatchSize (4) is used; negative values
// are clamped to 1.
func NewBatchBackend(tr *trunk.Trunk, batchSize int, verify VerifyFunc) *BatchBackend {
	return &BatchBackend{
		Trunk:     tr,
		BatchSize: clampBatchSize(batchSize),
		Verify:    verify,
		records:   map[string]storedRecord{},
	}
}

// BatchLand executes a single batch landing pass using a temporary BatchBackend.
func BatchLand(ctx context.Context, tr *trunk.Trunk, batchSize int, verify VerifyFunc, candidates []Candidate) (BatchResult, error) {
	return NewBatchBackend(tr, batchSize, verify).SubmitBatch(ctx, candidates)
}

func clampBatchSize(n int) int {
	switch {
	case n == 0:
		return DefaultBatchSize
	case n < 0:
		return 1
	default:
		return n
	}
}

func (b *BatchBackend) batchSize() int {
	b.mu.Lock()
	n := b.BatchSize
	b.mu.Unlock()
	return clampBatchSize(n)
}

// SetBatchSize updates the configured batch width safely for concurrent callers.
func (b *BatchBackend) SetBatchSize(n int) {
	b.mu.Lock()
	b.BatchSize = clampBatchSize(n)
	b.mu.Unlock()
}

// Lanes returns the configured batch width (at least 1). It advertises how
// many accepted candidates a caller may aggregate into a single SubmitBatch
// call; callers using the single-candidate Backend.Submit compatibility path
// are serialized internally and do not coalesce across goroutines.
func (b *BatchBackend) Lanes() int {
	return b.batchSize()
}

// Base returns the currently fetched trunk tip.
func (b *BatchBackend) Base(ctx context.Context) (string, error) {
	if b.Trunk == nil {
		return "", errors.New("land: batch backend has nil trunk")
	}
	tips, err := b.Trunk.Tips(ctx)
	if err != nil {
		return "", err
	}
	return tips.Trunk, nil
}

// Current reports whether p was verified for base.
func (*BatchBackend) Current(p Proof, base string) bool {
	return base != "" && p.Base == base && p.Commit != ""
}

// Stats returns a snapshot of the cumulative statistics across all submissions
// made through this BatchBackend.
func (b *BatchBackend) Stats() Stats {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.stats
}

// Submit is the single-candidate Backend compatibility path. It submits c
// through SubmitBatch (serialized with other submissions on this BatchBackend).
// Callers that want multi-task batching should aggregate candidates and call
// SubmitBatch directly.
func (b *BatchBackend) Submit(ctx context.Context, c Candidate) error {
	res, err := b.SubmitBatch(ctx, []Candidate{c})
	if err != nil {
		return err
	}
	out, ok := res.Outcomes[c.ID]
	if !ok {
		return fmt.Errorf("land: no outcome recorded for candidate %s", c.ID)
	}
	switch out.Outcome {
	case OutcomeLanded:
		return nil
	case OutcomeMoved:
		if out.Err != nil {
			return out.Err
		}
		return trunk.ErrMoved
	case OutcomeRejected:
		if out.Err != nil {
			return fmt.Errorf("land: verification rejected %s: %w", c.ID, out.Err)
		}
		return fmt.Errorf("land: verification rejected %s: %s", c.ID, out.Detail)
	case OutcomePending:
		if out.Err != nil {
			return fmt.Errorf("land: candidate %s deferred: %w", c.ID, out.Err)
		}
		return fmt.Errorf("land: candidate %s deferred: %s", c.ID, out.Detail)
	default:
		return fmt.Errorf("land: unexpected outcome %s for candidate %s", out.Outcome, c.ID)
	}
}

// Lookup fetches trunk and determines whether c landed, was rejected by
// verification, became stale because trunk moved, or is still pending.
func (b *BatchBackend) Lookup(ctx context.Context, c Candidate) (Outcome, string, error) {
	if b.Trunk == nil {
		return OutcomePending, "", errors.New("land: batch backend has nil trunk")
	}
	commit := strings.TrimSpace(c.Commit)
	if strings.HasPrefix(commit, "-") {
		return OutcomePending, "", fmt.Errorf("land: candidate %q has invalid commit %q", c.ID, c.Commit)
	}
	if err := b.Trunk.Fetch(ctx); err != nil {
		return OutcomePending, "", err
	}
	tips, err := b.Trunk.Tips(ctx)
	if err != nil {
		return OutcomePending, "", err
	}
	if commit != "" {
		onTrunk, err := b.Trunk.IsAncestor(ctx, commit, tips.Trunk)
		if err != nil && !isMissingCommitErr(err) {
			return OutcomePending, "", err
		}
		if err == nil && onTrunk {
			return OutcomeLanded, tips.Trunk, nil
		}
	}
	state, err := b.Trunk.Read(ctx, tips.Trunk)
	if err != nil {
		return OutcomePending, "", err
	}
	if isClosedDone(state, c.ID) {
		return OutcomeLanded, tips.Trunk, nil
	}
	if rec, ok := b.recorded(c); ok {
		switch rec.Outcome {
		case OutcomeRejected:
			return OutcomeRejected, rec.Detail, nil
		case OutcomeMoved:
			return OutcomeMoved, tips.Trunk, nil
		case OutcomeLanded:
			if rec.Commit != "" {
				if onTrunk, err := b.Trunk.IsAncestor(ctx, rec.Commit, tips.Trunk); err == nil && onTrunk {
					return OutcomeLanded, rec.Commit, nil
				}
			}
		case OutcomePending:
			// Fall through to parent check in case trunk moved while deferred.
		}
	}
	if commit != "" {
		parent, err := b.Trunk.Parent(ctx, commit)
		if err == nil && parent != "" && parent != tips.Trunk {
			return OutcomeMoved, tips.Trunk, nil
		}
	}
	return OutcomePending, tips.Trunk, nil
}

// SubmitBatch assembles up to BatchSize disjoint candidates on top of the
// current trunk tip via git merge-tree --write-tree, runs Verify once on the
// combined commit, pushes non-force on green, and automatically bisects on red
// so only failing candidate(s) are rejected while clean candidates still land.
//
// Conflicting candidates, stale candidates whose open task folder gained files
// on trunk, missing/unrelated commits, duplicate task IDs, and candidates
// beyond BatchSize are cleanly deferred (OutcomePending, listed in
// BatchResult.Deferred) without tainting the batch.
func (b *BatchBackend) SubmitBatch(ctx context.Context, candidates []Candidate) (BatchResult, error) {
	res := BatchResult{
		Outcomes: make(map[string]CandidateOutcome, len(candidates)),
	}
	if b.Trunk == nil {
		return res, errors.New("land: batch backend has nil trunk")
	}
	if err := ctx.Err(); err != nil {
		return res, err
	}
	if len(candidates) == 0 {
		return res, nil
	}
	for i, c := range candidates {
		if strings.TrimSpace(c.ID) == "" {
			return res, fmt.Errorf("land: candidate[%d] has empty ID", i)
		}
		commit := strings.TrimSpace(c.Commit)
		if commit == "" {
			return res, fmt.Errorf("land: candidate %q has empty commit", c.ID)
		}
		if strings.HasPrefix(commit, "-") {
			return res, fmt.Errorf("land: candidate %q has invalid commit %q", c.ID, c.Commit)
		}
	}

	b.landMu.Lock()
	defer b.landMu.Unlock()

	if err := ctx.Err(); err != nil {
		return res, err
	}
	if err := b.Trunk.Fetch(ctx); err != nil {
		return res, err
	}
	tips, err := b.Trunk.Tips(ctx)
	if err != nil {
		return res, err
	}
	currentBase := tips.Trunk
	res.TrunkTip = currentBase

	state, err := b.Trunk.Read(ctx, currentBase)
	if err != nil {
		return res, err
	}

	repo := &gitx.Repo{Root: b.Trunk.Dir()}
	maxBatch := b.batchSize()

	// Replay candidates sequentially on top of currentBase via git merge-tree.
	var (
		active      []Candidate
		accCommit   = currentBase
		accTree     string
		seenID      = map[string]bool{}
		byIndex     = make([]CandidateOutcome, len(candidates))
		decided     = make([]bool, len(candidates))
		isDuplicate = make([]bool, len(candidates))
		preLanded   = make([]bool, len(candidates))
	)
	indexOf := make(map[string]int, len(candidates))

	setOutcome := func(idx int, co CandidateOutcome) {
		byIndex[idx] = co
		decided[idx] = true
		if !isDuplicate[idx] {
			res.Outcomes[co.Candidate.ID] = co
		}
	}

	for i, c := range candidates {
		if err := ctx.Err(); err != nil {
			b.finalize(&res, candidates, byIndex, decided, isDuplicate, preLanded)
			return res, err
		}
		if seenID[c.ID] {
			isDuplicate[i] = true
			setOutcome(i, CandidateOutcome{
				Candidate: c,
				Outcome:   OutcomePending,
				Detail:    "duplicate task ID in batch",
			})
			continue
		}
		seenID[c.ID] = true
		indexOf[c.ID] = i

		already, err := b.alreadyLanded(ctx, repo, state, currentBase, c)
		if err != nil {
			b.finalize(&res, candidates, byIndex, decided, isDuplicate, preLanded)
			return res, err
		}
		if already {
			preLanded[i] = true
			setOutcome(i, CandidateOutcome{
				Candidate: c,
				Outcome:   OutcomeLanded,
				Commit:    currentBase,
			})
			continue
		}
		if len(active) >= maxBatch {
			setOutcome(i, CandidateOutcome{
				Candidate: c,
				Outcome:   OutcomePending,
				Detail:    fmt.Sprintf("batch size limit (%d) reached", maxBatch),
			})
			continue
		}
		againstTrunk := len(active) == 0
		step, err := mergeTreeStep(ctx, repo, currentBase, accCommit, c.Commit)
		if err != nil {
			b.finalize(&res, candidates, byIndex, decided, isDuplicate, preLanded)
			return res, err
		}
		if deferred, ok := deferredFromMergeStep(c, step, againstTrunk); ok {
			setOutcome(i, deferred)
			continue
		}
		// Ensure a stale candidate built on an older base does not leave newly
		// added files under docs/spindle/tasks/<id> alongside its closing file.
		remaining, err := taskFolderRemaining(ctx, repo, step.tree, c.ID)
		if err != nil {
			b.finalize(&res, candidates, byIndex, decided, isDuplicate, preLanded)
			return res, err
		}
		if len(remaining) > 0 {
			setOutcome(i, staleTaskFolderOutcome(c, remaining))
			continue
		}

		active = append(active, c)
		accTree = step.tree
		// Create a lightweight intermediate commit on currentBase only when
		// more candidates remain to be merged against the accumulated tree.
		if len(active) < maxBatch && i+1 < len(candidates) {
			nextAcc, err := commitTree(ctx, repo, accTree, currentBase, "spindle batch intermediate", scratchCommitEnv)
			if err != nil {
				b.finalize(&res, candidates, byIndex, decided, isDuplicate, preLanded)
				return res, err
			}
			accCommit = nextAcc
		}
	}

	var runErr error
	if len(active) > 0 {
		record := func(co CandidateOutcome) {
			if idx, ok := indexOf[co.Candidate.ID]; ok {
				setOutcome(idx, co)
			} else {
				res.Outcomes[co.Candidate.ID] = co
			}
		}
		_, runErr = b.landGroup(ctx, repo, &currentBase, active, accTree, &res, record)
	}

	b.finalize(&res, candidates, byIndex, decided, isDuplicate, preLanded)
	return res, runErr
}

// landGroup verifies and pushes group on top of *currentBase. When verification
// fails on a multi-candidate batch, it automatically bisects into left and
// right halves; if the left half lands, *currentBase advances and the right
// half is rebuilt on top of the new trunk tip before verification.
func (b *BatchBackend) landGroup(
	ctx context.Context,
	repo *gitx.Repo,
	currentBase *string,
	group []Candidate,
	prebuiltTree string,
	res *BatchResult,
	record func(CandidateOutcome),
) (moved bool, err error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if len(group) == 0 {
		return false, nil
	}

	tree := prebuiltTree
	if tree == "" {
		clean, deferred, assembledTree, err := assembleGroup(ctx, repo, *currentBase, group)
		if err != nil {
			return false, err
		}
		for _, d := range deferred {
			record(d)
		}
		if len(clean) == 0 {
			return false, nil
		}
		group = clean
		tree = assembledTree
	}

	res.Stats.BatchesAttempted++

	msg := batchCommitMessage(group)
	batchCommit, err := commitTree(ctx, repo, tree, *currentBase, msg, nil)
	if err != nil {
		return false, err
	}

	var verifyErr error
	if b.Verify != nil {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		res.Stats.VerifyRuns++
		verifyErr = b.Verify(ctx, batchCommit)
		// Abort only when the caller's context is done or VerifyFunc reported
		// cancellation. A per-verify context.DeadlineExceeded while ctx is
		// still active indicates a hanging candidate under test and must be
		// bisected so the culprit is isolated and rejected.
		if ctx.Err() != nil || errors.Is(verifyErr, context.Canceled) {
			return false, cmp.Or(ctx.Err(), verifyErr)
		}
	}

	if verifyErr == nil {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		pushErr := b.Trunk.PushTrunk(ctx, batchCommit)
		if pushErr == nil {
			_ = b.Trunk.Fetch(ctx)
			*currentBase = batchCommit
			res.TrunkTip = batchCommit
			for _, c := range group {
				record(CandidateOutcome{
					Candidate: c,
					Outcome:   OutcomeLanded,
					Commit:    batchCommit,
				})
			}
			return false, nil
		}
		if isCtxError(ctx, pushErr) {
			return false, cmp.Or(ctx.Err(), pushErr)
		}
		if errors.Is(pushErr, trunk.ErrMoved) {
			tip := b.refreshTip(ctx, *currentBase)
			res.TrunkTip = tip
			for _, c := range group {
				record(CandidateOutcome{
					Candidate: c,
					Outcome:   OutcomeMoved,
					Commit:    tip,
					Detail:    pushErr.Error(),
					Err:       pushErr,
				})
			}
			return true, nil
		}
		return false, pushErr
	}

	// Verification failed on a single candidate: proven culprit, never push.
	if len(group) == 1 {
		record(CandidateOutcome{
			Candidate: group[0],
			Outcome:   OutcomeRejected,
			Detail:    verifyErr.Error(),
			Err:       verifyErr,
		})
		return false, nil
	}

	// Automatic bisection: split into left and right halves.
	res.Stats.Bisections++
	mid := len(group) / 2
	left, right := group[:mid], group[mid:]

	leftMoved, err := b.landGroup(ctx, repo, currentBase, left, "", res, record)
	if err != nil {
		return false, err
	}
	if leftMoved {
		for _, c := range right {
			record(CandidateOutcome{
				Candidate: c,
				Outcome:   OutcomeMoved,
				Commit:    res.TrunkTip,
				Detail:    trunk.ErrMoved.Error(),
				Err:       trunk.ErrMoved,
			})
		}
		return true, nil
	}

	return b.landGroup(ctx, repo, currentBase, right, "", res, record)
}

func (b *BatchBackend) finalize(
	res *BatchResult,
	candidates []Candidate,
	byIndex []CandidateOutcome,
	decided []bool,
	isDuplicate []bool,
	preLanded []bool,
) {
	res.Ordered = make([]CandidateOutcome, 0, len(candidates))
	res.Landed = nil
	res.Rejected = nil
	res.Deferred = nil
	res.Moved = nil
	res.Stats.LandedCount = 0
	res.Stats.RejectedCount = 0
	res.Stats.DeferredCount = 0

	b.mu.Lock()
	for i, c := range candidates {
		co := byIndex[i]
		if !decided[i] {
			co = CandidateOutcome{Candidate: c, Outcome: OutcomePending}
		}
		res.Ordered = append(res.Ordered, co)
		if !isDuplicate[i] {
			if _, exists := res.Outcomes[c.ID]; !exists {
				res.Outcomes[c.ID] = co
			}
		}
		if !decided[i] {
			continue
		}
		switch co.Outcome {
		case OutcomeLanded:
			res.Landed = append(res.Landed, c)
			if !preLanded[i] {
				res.Stats.LandedCount++
			}
		case OutcomeRejected:
			res.Rejected = append(res.Rejected, c)
			res.Stats.RejectedCount++
		case OutcomePending:
			res.Deferred = append(res.Deferred, c)
			res.Stats.DeferredCount++
		case OutcomeMoved:
			res.Moved = append(res.Moved, c)
		}
		if !isDuplicate[i] {
			b.putRecordLocked(recordKey(c), storedRecord{
				Outcome: co.Outcome,
				Commit:  co.Commit,
				Detail:  co.Detail,
			})
		}
	}
	b.stats.add(res.Stats)
	b.mu.Unlock()
}

func (b *BatchBackend) putRecordLocked(key string, rec storedRecord) {
	if b.records == nil {
		b.records = map[string]storedRecord{}
	}
	if existing, exists := b.records[key]; exists {
		// Never let a deferral or trunk-move overwrite a proven verification
		// rejection for the same (ID, Commit) candidate.
		if existing.Outcome == OutcomeRejected && (rec.Outcome == OutcomePending || rec.Outcome == OutcomeMoved) {
			return
		}
		b.records[key] = rec
		return
	}
	if len(b.recordOrder) >= maxRecords {
		oldest := b.recordOrder[0]
		b.recordOrder = b.recordOrder[1:]
		delete(b.records, oldest)
	}
	b.recordOrder = append(b.recordOrder, key)
	b.records[key] = rec
}

func (b *BatchBackend) recorded(c Candidate) (storedRecord, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.records == nil {
		return storedRecord{}, false
	}
	rec, ok := b.records[recordKey(c)]
	return rec, ok
}

func recordKey(c Candidate) string {
	if c.Commit != "" {
		return c.ID + "\x00" + c.Commit
	}
	return c.ID
}

func (b *BatchBackend) alreadyLanded(ctx context.Context, repo *gitx.Repo, state trunk.State, base string, c Candidate) (bool, error) {
	if isClosedDone(state, c.ID) {
		return true, nil
	}
	_, err := repo.Run(ctx, []string{"LC_ALL=C"}, "merge-base", "--is-ancestor", c.Commit, base)
	if err == nil {
		return true, nil
	}
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return false, nil
	}
	if isMissingCommitErr(err) {
		// Let mergeTreeStep classify this as a per-candidate trunk.ErrMissing
		// deferral so healthy siblings in the same batch can still land.
		return false, nil
	}
	return false, err
}

func isMissingCommitErr(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "Not a valid commit name") ||
		strings.Contains(msg, "Not a valid object name") ||
		strings.Contains(msg, "not something we can merge")
}

func (b *BatchBackend) refreshTip(ctx context.Context, fallback string) string {
	if err := b.Trunk.Fetch(ctx); err != nil {
		return fallback
	}
	tips, err := b.Trunk.Tips(ctx)
	if err != nil || tips.Trunk == "" {
		return fallback
	}
	return tips.Trunk
}

func isClosedDone(state trunk.State, id string) bool {
	for _, f := range state.Closed {
		if f.ID == id {
			if lines, err := f.Closings(); err == nil && len(lines) > 0 && lines[len(lines)-1].Outcome == task.Done {
				return true
			}
		}
	}
	return false
}

func isCtxError(ctx context.Context, err error) bool {
	if ctx.Err() != nil {
		return true
	}
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

type mergeStep struct {
	tree          string
	conflict      bool
	conflictFiles []string
	missing       bool
	unrelated     bool
}

func deferredFromMergeStep(c Candidate, step mergeStep, againstTrunk bool) (CandidateOutcome, bool) {
	switch {
	case step.missing:
		return CandidateOutcome{
			Candidate: c,
			Outcome:   OutcomePending,
			Detail:    trunk.ErrMissing.Error(),
			Err:       trunk.ErrMissing,
		}, true
	case step.unrelated:
		return CandidateOutcome{
			Candidate: c,
			Outcome:   OutcomePending,
			Detail:    trunk.ErrUnrelated.Error(),
			Err:       trunk.ErrUnrelated,
		}, true
	case step.conflict:
		return CandidateOutcome{
			Candidate: c,
			Outcome:   OutcomePending,
			Detail:    conflictDetail(step.conflictFiles, againstTrunk),
			Err:       &trunk.ConflictError{Files: step.conflictFiles},
		}, true
	default:
		return CandidateOutcome{}, false
	}
}

func staleTaskFolderOutcome(c Candidate, remaining []string) CandidateOutcome {
	return CandidateOutcome{
		Candidate: c,
		Outcome:   OutcomePending,
		Detail:    fmt.Sprintf("stale candidate leaves open task files in %q", remaining),
		Err:       &trunk.ConflictError{Files: remaining},
	}
}

// mergeTreeStep performs an in-memory 3-way merge of accCommit and candCommit
// using git merge-tree --write-tree without touching any checkout or index.
func mergeTreeStep(ctx context.Context, repo *gitx.Repo, base, accCommit, candCommit string) (mergeStep, error) {
	env := []string{"GIT_ATTR_SOURCE=" + base, "LC_ALL=C"}
	out, err := repo.Run(ctx, env, "merge-tree", "--write-tree", "--name-only", "--no-messages", "-z", accCommit, candCommit)
	parts := strings.Split(string(out), "\x00")
	tree := strings.TrimSpace(parts[0])
	if err == nil {
		if tree == "" {
			return mergeStep{}, fmt.Errorf("land: git merge-tree produced empty tree for %s", candCommit)
		}
		return mergeStep{tree: tree}, nil
	}
	if ctx.Err() != nil {
		return mergeStep{}, ctx.Err()
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 && tree != "" {
		var files []string
		for _, p := range parts[1:] {
			if p != "" {
				files = append(files, p)
			}
		}
		slices.Sort(files)
		files = slices.Compact(files)
		return mergeStep{tree: tree, conflict: true, conflictFiles: files}, nil
	}
	msg := err.Error()
	switch {
	case strings.Contains(msg, "not something we can merge"):
		return mergeStep{missing: true}, nil
	case strings.Contains(msg, "refusing to merge unrelated histories"):
		return mergeStep{unrelated: true}, nil
	}
	return mergeStep{}, err
}

// taskFolderRemaining returns any files still present under
// docs/spindle/tasks/<id> in tree. A valid closing candidate removes the
// entire task folder; remaining entries mean trunk added files to the task
// folder after the candidate was built.
func taskFolderRemaining(ctx context.Context, repo *gitx.Repo, tree, id string) ([]string, error) {
	out, err := repo.Run(ctx, nil, "ls-tree", "-r", "-z", "--name-only", tree, "--", "docs/spindle/tasks/"+id)
	if err != nil {
		return nil, err
	}
	var files []string
	for _, p := range strings.Split(string(out), "\x00") {
		if p != "" {
			files = append(files, p)
		}
	}
	return files, nil
}

// assembleGroup replays group onto base using git merge-tree --write-tree,
// returning the cleanly merged subset, any conflicting/stale candidates
// deferred out, and the resulting tree OID.
func assembleGroup(ctx context.Context, repo *gitx.Repo, base string, group []Candidate) ([]Candidate, []CandidateOutcome, string, error) {
	accCommit := base
	var (
		clean    []Candidate
		deferred []CandidateOutcome
		accTree  string
	)
	for i, c := range group {
		if err := ctx.Err(); err != nil {
			return nil, nil, "", err
		}
		againstTrunk := len(clean) == 0
		step, err := mergeTreeStep(ctx, repo, base, accCommit, c.Commit)
		if err != nil {
			return nil, nil, "", err
		}
		if d, ok := deferredFromMergeStep(c, step, againstTrunk); ok {
			deferred = append(deferred, d)
			continue
		}
		remaining, err := taskFolderRemaining(ctx, repo, step.tree, c.ID)
		if err != nil {
			return nil, nil, "", err
		}
		if len(remaining) > 0 {
			deferred = append(deferred, staleTaskFolderOutcome(c, remaining))
			continue
		}
		clean = append(clean, c)
		accTree = step.tree
		if i+1 < len(group) {
			nextAcc, err := commitTree(ctx, repo, accTree, base, "spindle batch intermediate", scratchCommitEnv)
			if err != nil {
				return nil, nil, "", err
			}
			accCommit = nextAcc
		}
	}
	return clean, deferred, accTree, nil
}

var scratchCommitEnv = []string{
	"GIT_AUTHOR_NAME=spindle",
	"GIT_AUTHOR_EMAIL=spindle@example.invalid",
	"GIT_COMMITTER_NAME=spindle",
	"GIT_COMMITTER_EMAIL=spindle@example.invalid",
}

func commitTree(ctx context.Context, repo *gitx.Repo, tree, parent, message string, env []string) (string, error) {
	msg := strings.TrimRight(message, "\n") + "\n"
	out, err := repo.RunInput(ctx, env, []byte(msg), "commit-tree", tree, "-p", parent, "-F", "-")
	if err != nil {
		return "", err
	}
	commit := strings.TrimSpace(string(out))
	if commit == "" {
		return "", errors.New("land: git commit-tree returned empty commit")
	}
	return commit, nil
}

func conflictDetail(files []string, againstTrunk bool) string {
	target := "accumulated batch tree"
	if againstTrunk {
		target = "trunk"
	}
	if len(files) == 0 {
		return "conflicts with " + target
	}
	return fmt.Sprintf("conflicts with %s in %q", target, files)
}

// batchCommitMessage formats a combined commit message referencing all included
// task IDs and candidate commits, preserving Describe sections so ReadBack
// resolves each task's BuiltFrom and Interface independently.
func batchCommitMessage(batch []Candidate) string {
	var b strings.Builder
	if len(batch) == 1 {
		c := batch[0]
		title := singleLine(c.Title)
		if title == "" {
			title = "land: " + c.ID
		}
		b.WriteString(title)
		b.WriteString("\n\n")
		writeCandidateSection(&b, c)
		return b.String()
	}

	ids := make([]string, len(batch))
	for i, c := range batch {
		ids[i] = c.ID
	}
	fmt.Fprintf(&b, "batch land (%d tasks): %s\n", len(batch), strings.Join(ids, ", "))
	for _, c := range batch {
		b.WriteString("\n")
		writeCandidateSection(&b, c)
	}
	return b.String()
}

func writeCandidateSection(b *strings.Builder, c Candidate) {
	body := strings.TrimSpace(strings.ReplaceAll(c.Body, "\r\n", "\n"))
	first, rest, hasRest := strings.Cut(body, "\n")
	if first == "Task: "+c.ID {
		b.WriteString(first)
		if hasRest {
			b.WriteString("\n")
			b.WriteString(escapeTaskLines(rest))
		}
		// Blank line preserves "\n## Not done\n\n" for ReadBack even when
		// NotDone was empty and trimmed from body.
		fmt.Fprintf(b, "\n\nCandidate: %s\n", c.Commit)
		return
	}
	fmt.Fprintf(b, "Task: %s\nCandidate: %s\n", c.ID, c.Commit)
	if title := singleLine(c.Title); title != "" {
		fmt.Fprintf(b, "Title: %s\n", title)
	}
	if body != "" {
		b.WriteString("\n")
		b.WriteString(escapeTaskLines(body))
		b.WriteString("\n")
	}
}

func singleLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// escapeTaskLines indents any line matching taskLine so free-form text inside
// a candidate's body cannot split or hijack ReadBack's taskSection lookup.
func escapeTaskLines(s string) string {
	if s == "" {
		return ""
	}
	lines := strings.Split(s, "\n")
	for i, line := range lines {
		if taskLine.MatchString(line) {
			lines[i] = "  " + line
		}
	}
	return strings.Join(lines, "\n")
}
