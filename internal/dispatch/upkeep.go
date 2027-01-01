package dispatch

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/stanlrt/spindle/internal/atomicfile"
	"github.com/stanlrt/spindle/internal/flock"
	"github.com/stanlrt/spindle/internal/gate"
	"github.com/stanlrt/spindle/internal/lifecycle"
	"github.com/stanlrt/spindle/internal/task"
	"github.com/stanlrt/spindle/internal/trunk"
)

// UpkeepKind identifies why an upkeep task was opened.
type UpkeepKind string

const (
	UpkeepTrunkBroken UpkeepKind = "trunk-broken"
	UpkeepProofFailed UpkeepKind = "proof-failed"
	UpkeepFlakyGate   UpkeepKind = "flaky-gate"
	UpkeepRecheck     UpkeepKind = "recheck"
)

type upkeepTrigger struct {
	Kind    UpkeepKind `json:"kind"`
	Gate    string     `json:"gate"`
	Commit  string     `json:"commit"`
	Detail  string     `json:"detail,omitempty"`
	Key     string     `json:"key,omitempty"`
	Touches []string   `json:"touches,omitempty"`
}

func (u upkeepTrigger) triggerKey() string {
	return string(u.Kind) + ":" + u.Gate
}

type upkeepState struct {
	// Pending holds triggers observed that do not yet have an open upkeep task.
	Pending map[string]upkeepTrigger `json:"pending,omitempty"`
	// Cleared holds trigger keys explicitly confirmed resolved on a trunk commit.
	Cleared map[string]string `json:"cleared,omitempty"`
	// Verified holds open upkeep task ID -> last trunk commit where its trigger
	// was verified still active (so unchanged commits are not re-tested).
	Verified map[string]string `json:"verified,omitempty"`
	// LastDailyCheck records when the last daily full-gate trunk check ran.
	LastDailyCheck time.Time `json:"last_daily_check,omitzero"`
	// FastTier holds the latest measured slow full-gate runtime pending plugin
	// fast-tier proposal evaluation.
	FastTier *fastTierObservation `json:"fast_tier,omitempty"`
}

const (
	upkeepStateFile          = "upkeep.json"
	upkeepLockFile           = "upkeep.lock"
	maxGateOutcomeCacheEntry = 512
)

type gateOutcomeHistory struct {
	gateName string
	sawPass  bool
	sawFail  bool
}

// gateOutcomeCache tracks pass/fail outcomes per gate.ResultKey so a gate that
// both passes and fails for the exact same ResultKey is detected as flaky.
type gateOutcomeCache struct {
	mu    sync.Mutex
	byKey map[string]gateOutcomeHistory
	order []string
}

func newGateOutcomeCache() *gateOutcomeCache {
	return &gateOutcomeCache{byKey: map[string]gateOutcomeHistory{}}
}

// computeGateResultKey computes gate.ResultKey for both unversioned and
// versioned gates by capturing versions stdout via gate.Versions when needed.
func computeGateResultKey(ctx context.Context, runner gate.Runner, c gate.Checkout, g gate.Gate, entries []trunk.Entry, setup, versionsLog string) string {
	if len(entries) == 0 {
		return ""
	}
	versions := ""
	if g.Versions != "" {
		if err := os.MkdirAll(filepath.Dir(versionsLog), 0o700); err != nil {
			return ""
		}
		v, err := gate.Versions(ctx, runner, c, g, versionsLog)
		if err != nil {
			return ""
		}
		versions = v
	}
	return g.ResultKey(gate.Facts{Entries: entries, Setup: setup, Versions: versions, Env: os.LookupEnv})
}

// RecordGateOutcome records a gate run outcome for resKey and opens a flaky-gate
// upkeep trigger if the exact same result key has both passed and failed.
func (r *Repo) RecordGateOutcome(g gate.Gate, resKey string, outcome gate.Outcome, trunkCommit string) bool {
	if resKey == "" || g.Name == "" || (outcome != gate.Passed && outcome != gate.Failed) {
		return false
	}
	if r.gateOutcomes == nil {
		return false
	}
	r.gateOutcomes.mu.Lock()
	h, exists := r.gateOutcomes.byKey[resKey]
	if !exists {
		if len(r.gateOutcomes.order) >= maxGateOutcomeCacheEntry {
			evict := r.gateOutcomes.order[0]
			r.gateOutcomes.order = r.gateOutcomes.order[1:]
			delete(r.gateOutcomes.byKey, evict)
		}
		r.gateOutcomes.order = append(r.gateOutcomes.order, resKey)
		h.gateName = g.Name
	}
	if outcome == gate.Passed {
		h.sawPass = true
	} else {
		h.sawFail = true
	}
	r.gateOutcomes.byKey[resKey] = h
	flaky := h.sawPass && h.sawFail
	r.gateOutcomes.mu.Unlock()

	if flaky {
		r.recordUpkeepTrigger(upkeepTrigger{
			Kind:   UpkeepFlakyGate,
			Gate:   g.Name,
			Commit: trunkCommit,
			Key:    resKey,
			Detail: fmt.Sprintf("gate %q both passed and failed for identical result key %s", g.Name, shortCommit(resKey)),
		})
	}
	return flaky
}

// lockUpkeep serializes read-modify-write updates to upkeep.json both
// in-process and across processes (e.g., concurrent `spindle serve` and
// `spindle gate prove`), returning the underlying error if the lock cannot be
// acquired.
func (r *Repo) lockUpkeep() (func(), error) {
	if r.upkeepMu != nil {
		r.upkeepMu.Lock()
	}
	var fileUnlock func()
	if r.dir != "" {
		if err := os.MkdirAll(r.dir, 0o755); err != nil {
			if r.upkeepMu != nil {
				r.upkeepMu.Unlock()
			}
			r.Log(fmt.Sprintf("upkeep lock dir: %v", err))
			return func() {}, fmt.Errorf("upkeep lock dir: %w", err)
		}
		wait := r.Limits.LockWait
		if wait <= 0 {
			wait = 5 * time.Second
		}
		u, err := flock.Lock(filepath.Join(r.dir, upkeepLockFile), wait)
		if err != nil {
			if r.upkeepMu != nil {
				r.upkeepMu.Unlock()
			}
			r.Log(fmt.Sprintf("upkeep lock: %v", err))
			return func() {}, fmt.Errorf("upkeep lock: %w", err)
		}
		fileUnlock = u
	}
	return func() {
		if fileUnlock != nil {
			fileUnlock()
		}
		if r.upkeepMu != nil {
			r.upkeepMu.Unlock()
		}
	}, nil
}

// lockUpkeepChecked serializes read-modify-write updates to upkeep.json both
// in-process and across processes. Callers must check ok before mutating
// upkeep.json.
func (r *Repo) lockUpkeepChecked() (unlock func(), ok bool) {
	u, err := r.lockUpkeep()
	if err != nil {
		return func() {}, false
	}
	return u, true
}

func emptyUpkeepState() upkeepState {
	return upkeepState{
		Pending:  map[string]upkeepTrigger{},
		Cleared:  map[string]string{},
		Verified: map[string]string{},
	}
}

func (r *Repo) loadUpkeepStateStrictLocked() (upkeepState, error) {
	st := emptyUpkeepState()
	if r.dir == "" {
		return st, nil
	}
	data, err := os.ReadFile(filepath.Join(r.dir, upkeepStateFile))
	if errors.Is(err, os.ErrNotExist) {
		return st, nil
	}
	if err != nil {
		return st, err
	}
	if err := json.Unmarshal(data, &st); err != nil {
		return emptyUpkeepState(), err
	}
	if st.Pending == nil {
		st.Pending = map[string]upkeepTrigger{}
	}
	if st.Cleared == nil {
		st.Cleared = map[string]string{}
	}
	if st.Verified == nil {
		st.Verified = map[string]string{}
	}
	return st, nil
}

func (r *Repo) loadUpkeepStateLocked() upkeepState {
	st, err := r.loadUpkeepStateStrictLocked()
	if err != nil {
		r.Log(fmt.Sprintf("upkeep state read: %v", err))
	}
	return st
}

func (r *Repo) saveUpkeepStateLockedErr(st upkeepState) error {
	if r.dir == "" {
		return nil
	}
	if err := os.MkdirAll(r.dir, 0o755); err != nil {
		r.Log(fmt.Sprintf("upkeep state dir: %v", err))
		return fmt.Errorf("upkeep state dir: %w", err)
	}
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		r.Log(fmt.Sprintf("upkeep state marshal: %v", err))
		return fmt.Errorf("upkeep state marshal: %w", err)
	}
	if err := atomicfile.Write(r.dir, upkeepStateFile, append(data, '\n'), 0o644); err != nil {
		r.Log(fmt.Sprintf("upkeep state write: %v", err))
		return fmt.Errorf("upkeep state write: %w", err)
	}
	return nil
}

func (r *Repo) saveUpkeepStateLocked(st upkeepState) {
	_ = r.saveUpkeepStateLockedErr(st)
}

func (r *Repo) mutateUpkeepState(fn func(*upkeepState) bool) error {
	var (
		unlock func()
		err    error
	)
	for try := range 3 {
		unlock, err = r.lockUpkeep()
		if err == nil {
			break
		}
		if try < 2 {
			time.Sleep(time.Duration(try+1) * 50 * time.Millisecond)
		}
	}
	if err != nil {
		return err
	}
	defer unlock()
	st, err := r.loadUpkeepStateStrictLocked()
	if err != nil {
		r.Log(fmt.Sprintf("upkeep state read: %v", err))
		return fmt.Errorf("upkeep state read: %w", err)
	}
	if fn(&st) {
		return r.saveUpkeepStateLockedErr(st)
	}
	return nil
}

func (r *Repo) recordUpkeepTrigger(trig upkeepTrigger) error {
	if trig.Gate == "" || trig.Kind == "" {
		return nil
	}
	key := trig.triggerKey()
	return r.mutateUpkeepState(func(st *upkeepState) bool {
		delete(st.Cleared, key)
		st.Pending[key] = trig
		return true
	})
}

func (r *Repo) clearUpkeepTrigger(kind UpkeepKind, gateName, commit string) {
	if gateName == "" || kind == "" {
		return
	}
	key := string(kind) + ":" + gateName
	r.mutateUpkeepState(func(st *upkeepState) bool {
		// Do not let a lagging clear from an older commit erase a newer pending trigger.
		if pend, ok := st.Pending[key]; ok {
			if pend.Commit == "" || commit == "" || pend.Commit == commit || !r.isStrictAncestorCommit(commit, pend.Commit) {
				delete(st.Pending, key)
			}
		}
		if commit != "" {
			if prev := st.Cleared[key]; prev == "" || prev == commit || !r.isStrictAncestorCommit(commit, prev) {
				st.Cleared[key] = commit
			}
		}
		return true
	})
}

// isStrictAncestorCommit reports whether a is a strict ancestor of b (a != b
// and a is reachable from b). Returns false on missing/invalid commits.
func (r *Repo) isStrictAncestorCommit(a, b string) bool {
	if a == "" || b == "" || a == b || r.main == "" {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ok, err := isAncestor(ctx, r.git(), a, b)
	return err == nil && ok
}

// isCommitAtOrAfter reports whether commit >= base in git ancestry (commit == base
// or base is an ancestor of commit).
func (r *Repo) isCommitAtOrAfter(ctx context.Context, commit, base string) bool {
	if commit == "" || base == "" {
		return false
	}
	if commit == base {
		return true
	}
	if r.main == "" {
		return false
	}
	ok, err := isAncestor(ctx, r.git(), base, commit)
	return err == nil && ok
}

// noteBlockingGateProof caches a gate proof and updates upkeep triggers ONLY
// when g is a blocking gate (g.Blocks == gate.Yes). Non-blocking proposed gates
// never open upkeep tasks.
func (r *Repo) noteBlockingGateProof(commit string, g gate.Gate, p gate.Proof) {
	r.saveCachedGateProof(commit, g.Name, p)
	if g.Blocks != gate.Yes {
		return
	}
	r.noteGateProofForUpkeep(commit, g.Name, p)
}

func (r *Repo) noteGateProofForUpkeep(commit, gateName string, p gate.Proof) {
	if gateName == "" {
		return
	}
	if p.Proven() {
		r.clearUpkeepTrigger(UpkeepProofFailed, gateName, commit)
		return
	}
	if len(p.Faults) == 0 {
		return
	}
	// If the proof failed solely because the gate fails on unmodified trunk,
	// classify it as trunk-broken rather than a broken plant/proof definition.
	onlyUnmodified := true
	for _, f := range p.Faults {
		if !strings.HasPrefix(f, "on the unmodified commit") {
			onlyUnmodified = false
			break
		}
	}
	if onlyUnmodified {
		r.recordUpkeepTrigger(upkeepTrigger{
			Kind:   UpkeepTrunkBroken,
			Gate:   gateName,
			Commit: commit,
			Detail: strings.Join(p.Faults, "; "),
		})
		return
	}
	r.recordUpkeepTrigger(upkeepTrigger{
		Kind:   UpkeepProofFailed,
		Gate:   gateName,
		Commit: commit,
		Key:    p.Key,
		Detail: strings.Join(p.Faults, "; "),
	})
}

func shortCommit(commit string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(commit) {
		if (r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') {
			b.WriteRune(r)
			if b.Len() == 7 {
				break
			}
		}
	}
	if b.Len() == 0 {
		return "0000000"
	}
	return b.String()
}

// upkeepTaskID constructs a deterministic, collision-resistant kebab-case task
// ID matching `upkeep-<subject>-<short7>` within task.Parse's 5-word and
// 60-character limits.
func upkeepTaskID(kind UpkeepKind, gateName, commit string) string {
	return upkeepTaskIDWithSalt(kind, gateName, commit, "")
}

func upkeepTaskIDWithSalt(kind UpkeepKind, gateName, commit, salt string) string {
	short7 := shortCommit(commit)
	rawSubject := gateName
	switch kind {
	case UpkeepProofFailed:
		rawSubject = "proof-" + gateName
	case UpkeepFlakyGate:
		rawSubject = "flaky-" + gateName
	case UpkeepRecheck:
		dep, _, _ := strings.Cut(gateName, "@")
		rawSubject = "recheck-" + dep
	case UpkeepTrunkBroken:
	}

	// Normalize into lowercase alphanumeric words separated by single hyphens.
	var words []string
	var cur strings.Builder
	flush := func() {
		if cur.Len() > 0 {
			words = append(words, cur.String())
			cur.Reset()
		}
	}
	for _, r := range strings.ToLower(rawSubject) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			cur.WriteRune(r)
		} else {
			flush()
		}
	}
	flush()

	// Detect any lossy transformation or cross-kind prefix ambiguity that could
	// make two distinct (kind, gateName) triggers produce the same ID.
	lowerGate := strings.ToLower(gateName)
	prefixAmbiguous := kind == UpkeepTrunkBroken && (strings.HasPrefix(lowerGate, "proof-") || strings.HasPrefix(lowerGate, "flaky-"))
	lostChars := len(words) == 0 || strings.Join(words, "-") != strings.ToLower(rawSubject)
	collapsed := len(words) > 3
	if len(words) == 0 {
		words = []string{"gate"}
	}

	// task.Parse allows at most 5 hyphen-separated words total:
	// "upkeep" (1) + subject (<=3) + short7 (1) <= 5.
	if len(words) > 3 {
		words = append(words[:2], strings.Join(words[2:], ""))
	}
	subject := strings.Join(words, "-")
	// Total length must be <= 60: len("upkeep-") + len(subject) + len("-") + len(short7) <= 60.
	maxSubj := 60 - len("upkeep-") - 1 - len(short7)
	truncated := len(subject) > maxSubj

	needsHash := prefixAmbiguous || lostChars || collapsed || truncated || salt != ""
	if needsHash {
		sum := sha256.Sum256([]byte(string(kind) + ":" + gateName + "\x00" + salt))
		hash6 := hex.EncodeToString(sum[:3])
		// Keep <=3 subject words and <=maxSubj bytes with hash6 as the suffix.
		if len(words) < 3 && len(subject)+1+len(hash6) <= maxSubj {
			subject = subject + "-" + hash6
		} else {
			room := maxSubj - len(hash6)
			if len(subject) > room {
				subject = strings.TrimRight(subject[:room], "-")
			}
			if subject == "" {
				subject = hash6
			} else if len(subject)+1+len(hash6) <= maxSubj && strings.Count(subject, "-") < 2 {
				subject = subject + "-" + hash6
			} else {
				subject = subject + hash6
			}
		}
	}
	return "upkeep-" + subject + "-" + short7
}

type upkeepSpecMeta struct {
	ID          string
	Kind        UpkeepKind
	Gate        string
	TrunkCommit string
	Priority    string
	ResultKey   string
}

func (m upkeepSpecMeta) triggerKey() string {
	return string(m.Kind) + ":" + m.Gate
}

func parseUpkeepSpec(f task.Folder) (upkeepSpecMeta, bool) {
	id := f.ID()
	if !strings.HasPrefix(id, "upkeep-") || !f.HasSpec || len(f.Spec) == 0 {
		return upkeepSpecMeta{}, false
	}
	meta := upkeepSpecMeta{ID: id}
	inFence := false
	for line := range strings.Lines(string(f.Spec)) {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			inFence = !inFence
			continue
		}
		if inFence {
			continue
		}
		if strings.HasPrefix(trimmed, "## ") {
			break
		}
		switch {
		case strings.HasPrefix(trimmed, "Trigger:"):
			val := strings.Trim(strings.TrimSpace(strings.TrimPrefix(trimmed, "Trigger:")), "`")
			if kind, g, ok := strings.Cut(val, ":"); ok && g != "" {
				meta.Kind = UpkeepKind(kind)
				meta.Gate = g
			}
		case strings.HasPrefix(trimmed, "Trunk commit:"):
			meta.TrunkCommit = strings.Trim(strings.TrimSpace(strings.TrimPrefix(trimmed, "Trunk commit:")), "`")
		case strings.HasPrefix(trimmed, "Priority:"):
			meta.Priority = strings.Trim(strings.TrimSpace(strings.TrimPrefix(trimmed, "Priority:")), "`")
		case strings.HasPrefix(trimmed, "Result key:"):
			meta.ResultKey = strings.Trim(strings.TrimSpace(strings.TrimPrefix(trimmed, "Result key:")), "`")
		}
	}
	if meta.Kind == "" || meta.Gate == "" {
		return upkeepSpecMeta{}, false
	}
	return meta, true
}

func buildUpkeepDraft(trig upkeepTrigger, gates []gate.Gate, trunkCommit string) trunk.Draft {
	return buildUpkeepDraftWithID(upkeepTaskID(trig.Kind, trig.Gate, trunkCommit), trig, gates, trunkCommit)
}

func buildUpkeepDraftWithID(id string, trig upkeepTrigger, gates []gate.Gate, trunkCommit string) trunk.Draft {
	dir := tasksDir + id

	var matchedGate gate.Gate
	hasGate := false
	for _, g := range gates {
		if g.Name == trig.Gate {
			matchedGate = g
			hasGate = true
			break
		}
	}

	var touches []string
	addTouch := func(globs ...string) {
		for _, gl := range globs {
			if gl != "" && !slices.Contains(touches, gl) {
				touches = append(touches, gl)
			}
		}
	}

	var title, acceptRule, acceptJudgeKey, acceptJudgeVal, specHeading, goalText, priorityLine string
	var needs []string
	switch trig.Kind {
	case UpkeepTrunkBroken:
		if hasGate {
			addTouch(matchedGate.Inputs...)
			addTouch(matchedGate.Owns...)
		}
		if len(touches) == 0 {
			touches = []string{"**"}
		}
		title = fmt.Sprintf("Repair broken gate %s on trunk", trig.Gate)
		specHeading = fmt.Sprintf("# Upkeep: repair broken gate `%s` on trunk", trig.Gate)
		priorityLine = "Priority: `trunk-repair`\n"
		goalText = fmt.Sprintf("Repair trunk so gate `%s` passes cleanly without weakening the gate rule.", trig.Gate)
		if hasGate {
			acceptRule = fmt.Sprintf("Gate %s passes on trunk", trig.Gate)
			acceptJudgeKey, acceptJudgeVal = "gate", trig.Gate
		} else {
			acceptRule = fmt.Sprintf("Full gate check %s passes on trunk", trig.Gate)
			acceptJudgeKey = "question"
			acceptJudgeVal = fmt.Sprintf("Does gate check %s pass cleanly on trunk without weakening checks?", trig.Gate)
		}
	case UpkeepProofFailed:
		addTouch(gate.Dir + "/" + trig.Gate + "/**")
		if hasGate {
			addTouch(matchedGate.Owns...)
		}
		title = fmt.Sprintf("Repair proof for gate %s", trig.Gate)
		specHeading = fmt.Sprintf("# Upkeep: repair proof for gate `%s`", trig.Gate)
		goalText = fmt.Sprintf("Restore a valid proof for gate `%s` so unmodified trunk passes and every plant causes it to fail.", trig.Gate)
		acceptRule = fmt.Sprintf("Gate %s proof passes on trunk", trig.Gate)
		acceptJudgeKey = "question"
		acceptJudgeVal = fmt.Sprintf("Does every plant for gate %s fail the gate while unmodified trunk passes?", trig.Gate)
	case UpkeepFlakyGate:
		addTouch(gate.Dir + "/" + trig.Gate + "/**")
		if hasGate {
			addTouch(matchedGate.Owns...)
			addTouch(matchedGate.Inputs...)
		}
		if len(touches) == 0 {
			touches = []string{"**"}
		}
		title = fmt.Sprintf("Fix flaky gate %s", trig.Gate)
		specHeading = fmt.Sprintf("# Upkeep: fix flaky gate `%s`", trig.Gate)
		goalText = fmt.Sprintf("Eliminate nondeterminism in gate `%s` so identical inputs always produce the same result.", trig.Gate)
		acceptRule = fmt.Sprintf("Gate %s is deterministic for identical inputs", trig.Gate)
		acceptJudgeKey = "question"
		acceptJudgeVal = fmt.Sprintf("What caused gate %s to both pass and fail for the same result key, and how is it fixed?", trig.Gate)
	case UpkeepRecheck:
		depID, condRef, _ := strings.Cut(trig.Gate, "@")
		if condRef != "" {
			needs = append(needs, condRef)
		}
		addTouch(trig.Touches...)
		if len(touches) == 0 {
			touches = []string{"**"}
		}
		title = fmt.Sprintf("Recheck %s after %s reopened", depID, condRef)
		specHeading = fmt.Sprintf("# Upkeep: recheck `%s` after `%s` reopened", depID, condRef)
		goalText = fmt.Sprintf("Verify and update the work of `%s` against the re-approved `%s`.", depID, condRef)
		acceptRule = fmt.Sprintf("%s holds with the updated %s", depID, condRef)
		acceptJudgeKey = "question"
		acceptJudgeVal = fmt.Sprintf("Does %s still hold and pass tests against the updated %s?", depID, condRef)
	}

	title = strings.Join(strings.Fields(title), " ")
	var quotedTouches []string
	for _, gl := range touches {
		quotedTouches = append(quotedTouches, fmt.Sprintf("%q", gl))
	}
	needsLine := ""
	if len(needs) > 0 {
		var quotedNeeds []string
		for _, n := range needs {
			quotedNeeds = append(quotedNeeds, fmt.Sprintf("%q", n))
		}
		needsLine = fmt.Sprintf("needs = [%s]\n", strings.Join(quotedNeeds, ", "))
	}
	taskTOML := fmt.Sprintf(
		"title = %q\n%stouches = [%s]\n\n[[accept]]\nrule = %q\n%s = %q\ndeliverable = true\n",
		title, needsLine, strings.Join(quotedTouches, ", "), acceptRule, acceptJudgeKey, acceptJudgeVal,
	)

	var spec strings.Builder
	spec.WriteString(specHeading + "\n\n")
	fmt.Fprintf(&spec, "Trigger: `%s`\n", trig.triggerKey())
	fmt.Fprintf(&spec, "Trunk commit: `%s`\n", trunkCommit)
	if priorityLine != "" {
		spec.WriteString(priorityLine)
	}
	if trig.Key != "" {
		fmt.Fprintf(&spec, "Result key: `%s`\n", trig.Key)
	}
	spec.WriteString("\n## Problem\n\n")
	if strings.TrimSpace(trig.Detail) != "" {
		spec.WriteString(strings.TrimSpace(trig.Detail) + "\n")
	} else {
		fmt.Fprintf(&spec, "Automated upkeep trigger `%s` fired on trunk commit `%s`.\n", trig.triggerKey(), shortCommit(trunkCommit))
	}
	spec.WriteString("\n## Goal\n\n" + goalText + "\n")

	return trunk.Draft{
		ID: id,
		Files: []trunk.File{
			{Path: dir + "/task.toml", Data: []byte(taskTOML)},
			{Path: dir + "/spec.md", Data: []byte(spec.String())},
		},
	}
}

// carryForwardGateProofs propagates commit-level gate proof cache entries
// across task-only commits (upkeep add/cancel, closed.tsv packing) that never
// touch any gate or repository files, so unproven blocking gates remain visible
// in Board() / spindle status without re-running proofs.
func (s *server) carryForwardGateProofs(baseCommit, newCommit string, gates []gate.Gate) {
	if baseCommit == "" || newCommit == "" || baseCommit == newCommit {
		return
	}
	for _, g := range gates {
		if p, ok := s.lookupCommitGateProof(baseCommit, g.Name); ok {
			s.saveCachedGateProof(newCommit, g.Name, p)
		}
	}
}

// reconcileUpkeep checks whether daily trunk gate checks, upkeep task creation,
// or upkeep task auto-cancellation needs work, and runs it in the background
// without blocking the serve pass loop or spawning extra git processes when idle.
func (s *server) reconcileUpkeep(records []lifecycle.Record) {
	if !s.looks.asked || s.view == nil || s.view.controlErr != nil || s.upkeepBusy {
		return
	}
	now := s.now
	if now.IsZero() {
		now = s.Now()
	}
	if !s.upkeepRetryAfter.IsZero() && now.Before(s.upkeepRetryAfter) {
		return
	}

	unlock, locked := s.lockUpkeepChecked()
	if !locked {
		return
	}
	st := s.loadUpkeepStateLocked()
	unlock()

	dailyDue := s.dailyGateCheckDue(now, st.LastDailyCheck)

	openUpkeep := map[string]upkeepSpecMeta{} // triggerKey -> open upkeep metadata
	var openList []upkeepSpecMeta
	for _, f := range s.view.Folders {
		if meta, ok := parseUpkeepSpec(f); ok {
			openUpkeep[meta.triggerKey()] = meta
			openList = append(openList, meta)
		}
	}

	var recordsByID map[string]lifecycle.Record
	if len(openList) > 0 {
		recordsByID = make(map[string]lifecycle.Record, len(records))
		for _, rec := range records {
			recordsByID[rec.Task] = rec
		}
	}

	// Check whether any open upkeep task needs cancellation or trunk-move re-verification.
	needsCancelOrVerify := false
	for _, meta := range openList {
		if rec, ok := recordsByID[meta.ID]; ok && rec.State == lifecycle.Merging {
			continue
		}
		if len(neededBy(s.view.State, meta.ID)) > 0 {
			continue
		}
		tKey := meta.triggerKey()
		if clearedAt := st.Cleared[tKey]; clearedAt != "" && s.isCommitAtOrAfter(s.ctx, clearedAt, meta.TrunkCommit) {
			needsCancelOrVerify = true
			break
		}
		if !s.upkeepGateActive(meta.Gate, meta.Kind) {
			needsCancelOrVerify = true
			break
		}
		if meta.TrunkCommit != "" && meta.TrunkCommit != s.view.Commit && st.Verified[meta.ID] != s.view.Commit {
			lastChecked := cmp.Or(st.Verified[meta.ID], meta.TrunkCommit)
			if s.onlyTaskFilesChanged(lastChecked, s.view.Commit) {
				// Task-only trunk moves (including adding this upkeep task or
				// packing closed.tsv) cannot change any gate or proof result.
				s.mutateUpkeepState(func(cur *upkeepState) bool {
					cur.Verified[meta.ID] = s.view.Commit
					return true
				})
				continue
			}
			needsCancelOrVerify = true
			break
		}
	}

	// Check whether any pending trigger can open a new upkeep task.
	needsCreate := false
	for tKey, trig := range st.Pending {
		if _, exists := openUpkeep[tKey]; exists {
			// Already have an open upkeep task for this trigger; drop redundant pending entry.
			s.mutateUpkeepState(func(cur *upkeepState) bool {
				if p, ok := cur.Pending[tKey]; ok && (p.Commit == trig.Commit || p.Commit == "") {
					delete(cur.Pending, tKey)
					return true
				}
				return false
			})
			continue
		}
		candID := upkeepTaskID(trig.Kind, trig.Gate, s.view.Commit)
		if s.view.closed[candID] != "" {
			// Already closed an upkeep task for this exact trigger+commit; wait
			// for a newer trunk commit if the problem persists.
			if trig.Commit != "" && trig.Commit != s.view.Commit && !s.isCommitAtOrAfter(s.ctx, s.view.Commit, trig.Commit) {
				if s.upkeepWakeView != s.view.Commit {
					s.upkeepWakeView = s.view.Commit
					s.upkeepWakeTrigs = map[string]bool{}
				}
				if !s.upkeepWakeTrigs[trig.Commit] {
					s.upkeepWakeTrigs[trig.Commit] = true
					s.looks.server.next = time.Time{}
				}
			}
			continue
		}
		needsCreate = true
		break
	}

	// Check whether a measured slow full-gate run awaits fast-tier proposal evaluation.
	needsFastTier := false
	if st.FastTier != nil {
		if len(s.view.control.Plugins.Dirs) == 0 ||
			strings.TrimSpace(s.view.control.Gates.Edited) != "" ||
			strings.TrimSpace(s.view.control.Gates.Affected) != "" ||
			st.FastTier.Duration <= s.view.control.Plugins.FastTierThreshold {
			s.mutateUpkeepState(func(cur *upkeepState) bool {
				if cur.FastTier != nil && cur.FastTier.Commit == st.FastTier.Commit && cur.FastTier.Duration <= st.FastTier.Duration {
					cur.FastTier = nil
					return true
				}
				return false
			})
		} else {
			needsFastTier = true
		}
	}

	if !dailyDue && !needsCancelOrVerify && !needsCreate && !needsFastTier {
		return
	}

	v := s.view
	s.upkeepBusy = true
	s.beside(func() func() {
		// Pass s.ctx (not Limits.ServerRun) so daily full-gate checks and
		// trigger re-verification obey each gate/full/setup timeout; trunk
		// commits inside createUpkeepTask/cancelUpkeepTask bound themselves
		// with Limits.ServerRun.
		changed, err := s.runUpkeepPass(s.ctx, v, now, dailyDue, recordsByID)
		return func() {
			s.upkeepBusy = false
			if dailyDue && err == nil {
				s.lastDailyCheckCompleted = now
			}
			s.fault("upkeep", err)
			if err != nil {
				if errors.Is(err, trunk.ErrMoved) {
					s.upkeepRetryAfter = time.Time{}
					s.looks.server.next = time.Time{}
					return
				}
				s.upkeepRetryAfter = s.Now().Add(s.Limits.Retry)
				return
			}
			s.upkeepRetryAfter = time.Time{}
			if changed {
				s.looks.server.next = time.Time{}
			}
		}
	})
}

func (s *server) dailyGateCheckDue(now, persistedLast time.Time) bool {
	if s.Limits.DailyGateCheck <= 0 || s.view == nil {
		return false
	}
	hasRunnableGate := strings.TrimSpace(s.view.control.Gates.Full) != ""
	if !hasRunnableGate {
		for _, g := range s.view.gates {
			if g.Blocks == gate.Yes && g.Cmd != "" {
				hasRunnableGate = true
				break
			}
		}
	}
	if !hasRunnableGate {
		return false
	}
	// Honor persisted LastDailyCheck across serve restarts; only fall back to
	// process boot time when no prior daily check has ever been recorded.
	last := persistedLast
	if s.lastDailyCheckCompleted.After(last) {
		last = s.lastDailyCheckCompleted
	}
	if last.IsZero() {
		last = s.startedAt
	}
	if last.IsZero() {
		return false
	}
	return now.Sub(last) >= s.Limits.DailyGateCheck
}

func (s *server) upkeepGateActive(gateName string, kind UpkeepKind) bool {
	return upkeepGateActiveInView(s.view, gateName, kind)
}

func (s *server) runUpkeepPass(ctx context.Context, v *view, now time.Time, dailyDue bool, recordsByID map[string]lifecycle.Record) (changed bool, err error) {
	if dailyDue {
		if derr := s.runDailyTrunkGateCheck(ctx, v, now); derr != nil {
			if ctx.Err() != nil {
				return false, nil
			}
			return false, derr
		}
	}

	unlock, locked := s.lockUpkeepChecked()
	if !locked {
		return false, errors.New("upkeep lock unavailable")
	}
	st := s.loadUpkeepStateLocked()
	unlock()

	openUpkeep := map[string]upkeepSpecMeta{}
	openIDs := map[string]bool{}
	var openList []upkeepSpecMeta
	for _, f := range v.Folders {
		if meta, ok := parseUpkeepSpec(f); ok {
			openUpkeep[meta.triggerKey()] = meta
			openIDs[meta.ID] = true
			openList = append(openList, meta)
		}
	}

	// Prune stale Verified entries for upkeep tasks that already closed.
	staleVerified := false
	for id := range st.Verified {
		if !openIDs[id] {
			staleVerified = true
			break
		}
	}
	if staleVerified {
		s.mutateUpkeepState(func(cur *upkeepState) bool {
			for id := range cur.Verified {
				if !openIDs[id] {
					delete(cur.Verified, id)
				}
			}
			st.Verified = cur.Verified
			return true
		})
	}

	// Step 1: auto-cancel open upkeep tasks whose trigger has disappeared.
	for _, meta := range openList {
		if rec, ok := recordsByID[meta.ID]; ok && rec.State == lifecycle.Merging {
			continue
		}
		if len(neededBy(v.State, meta.ID)) > 0 {
			continue
		}
		tKey := meta.triggerKey()
		disappeared := false
		switch {
		case st.Cleared[tKey] != "" && s.isCommitAtOrAfter(ctx, st.Cleared[tKey], meta.TrunkCommit):
			disappeared = true
		case !upkeepGateActiveInView(v, meta.Gate, meta.Kind):
			disappeared = true
		case meta.TrunkCommit != "" && meta.TrunkCommit != v.Commit && st.Verified[meta.ID] != v.Commit:
			lastChecked := cmp.Or(st.Verified[meta.ID], meta.TrunkCommit)
			if s.onlyTaskFilesChanged(lastChecked, v.Commit) {
				s.mutateUpkeepState(func(cur *upkeepState) bool {
					cur.Verified[meta.ID] = v.Commit
					return true
				})
				continue
			}
			resolved, verr := s.verifyUpkeepTriggerResolved(ctx, v, meta)
			if verr != nil {
				if ctx.Err() != nil {
					return changed, nil
				}
				return changed, verr
			}
			if resolved {
				disappeared = true
			} else {
				s.mutateUpkeepState(func(cur *upkeepState) bool {
					cur.Verified[meta.ID] = v.Commit
					return true
				})
			}
		}
		if !disappeared {
			continue
		}
		cancelled, notOpen, cerr := s.cancelUpkeepTask(ctx, v, meta.ID)
		if cerr != nil {
			if ctx.Err() != nil {
				return changed, nil
			}
			return changed, cerr
		}
		if cancelled {
			changed = true
		}
		if cancelled || notOpen {
			delete(openUpkeep, tKey)
			s.mutateUpkeepState(func(cur *upkeepState) bool {
				delete(cur.Cleared, tKey)
				delete(cur.Pending, tKey)
				delete(cur.Verified, meta.ID)
				return true
			})
		}
	}

	// Step 2: create at most one open upkeep task per remaining active trigger.
	u, locked := s.lockUpkeepChecked()
	if !locked {
		return changed, errors.New("upkeep lock unavailable")
	}
	st = s.loadUpkeepStateLocked()
	var keys []string
	for k := range st.Pending {
		keys = append(keys, k)
	}
	u()
	slices.Sort(keys)

	for _, tKey := range keys {
		trig := st.Pending[tKey]
		if _, alreadyOpen := openUpkeep[tKey]; alreadyOpen {
			s.mutateUpkeepState(func(cur *upkeepState) bool {
				if p, ok := cur.Pending[tKey]; ok && (p.Commit == trig.Commit || p.Commit == "") {
					delete(cur.Pending, tKey)
					return true
				}
				return false
			})
			continue
		}
		created, cerr := s.createUpkeepTask(ctx, v, trig)
		if cerr != nil {
			if ctx.Err() != nil {
				return changed, nil
			}
			return changed, cerr
		}
		if created {
			changed = true
			openUpkeep[tKey] = upkeepSpecMeta{Kind: trig.Kind, Gate: trig.Gate, TrunkCommit: v.Commit}
			if merr := s.mutateUpkeepState(func(cur *upkeepState) bool {
				if p, ok := cur.Pending[tKey]; ok && (p.Commit == trig.Commit || p.Commit == "") {
					delete(cur.Pending, tKey)
				}
				delete(cur.Cleared, tKey)
				return true
			}); merr != nil {
				return changed, merr
			}
		}
	}

	// Step 3: evaluate any pending slow full-gate observation via configured plugins.
	u, locked = s.lockUpkeepChecked()
	if !locked {
		return changed, errors.New("upkeep lock unavailable")
	}
	st, serr := s.loadUpkeepStateStrictLocked()
	u()
	if serr != nil {
		return changed, serr
	}
	pendingFastTier := st.FastTier
	if pendingFastTier != nil {
		proposed, perr := s.reconcileFastTierProposals(ctx, v, *pendingFastTier)
		if perr != nil {
			if ctx.Err() != nil {
				return changed, nil
			}
			return changed, perr
		}
		if proposed {
			changed = true
		}
		s.mutateUpkeepState(func(cur *upkeepState) bool {
			if cur.FastTier != nil && cur.FastTier.Commit == pendingFastTier.Commit && cur.FastTier.Duration <= pendingFastTier.Duration {
				cur.FastTier = nil
				return true
			}
			return false
		})
	}

	return changed, nil
}

func upkeepGateActiveInView(v *view, gateName string, kind UpkeepKind) bool {
	if kind == UpkeepRecheck {
		_, condRef, _ := strings.Cut(gateName, "@")
		parentID, _, _ := task.SplitID(condRef)
		if parentID == "" {
			return false
		}
		if v.closed[parentID] == task.Cancelled && !v.open(parentID) {
			return false
		}
		return true
	}
	if gateName == "full" {
		return strings.TrimSpace(v.control.Gates.Full) != ""
	}
	for _, g := range v.gates {
		if g.Name == gateName {
			if kind == UpkeepTrunkBroken || kind == UpkeepProofFailed {
				return g.Blocks == gate.Yes
			}
			return g.Blocks != gate.No
		}
	}
	return false
}

func (s *server) runDailyTrunkGateCheck(ctx context.Context, v *view, now time.Time) error {
	var blocking []gate.Gate
	for _, g := range v.gates {
		if g.Blocks == gate.Yes && g.Cmd != "" {
			blocking = append(blocking, g)
		}
	}
	fullCmd := strings.TrimSpace(v.control.Gates.Full)
	if len(blocking) == 0 && fullCmd == "" {
		s.mutateUpkeepState(func(st *upkeepState) bool {
			st.LastDailyCheck = now
			return true
		})
		return nil
	}

	logsDir := filepath.Join(s.dir, "daily-gates", shortCommit(v.Commit))
	if err := os.MkdirAll(logsDir, 0o700); err != nil {
		return err
	}
	j := &job{Repo: s.Repo, trunk: s.trunk, view: v}
	runner := s.gateRunner()
	failedOnTrunk := map[string]bool{}
	var measuredDailyFull time.Duration
	err := j.inCleanCheckout(ctx, v.Commit, v.control.Setup, filepath.Join(logsDir, "setup.log"), func(c gate.Checkout) error {
		for _, g := range blocking {
			resKey := computeGateResultKey(ctx, runner, c, g, v.gateEntries, v.control.Setup, filepath.Join(logsDir, "versions-"+g.Name+".log"))
			res, rerr := gate.Run(ctx, runner, c, g, filepath.Join(logsDir, "gate-"+g.Name+".log"))
			if rerr != nil {
				return rerr
			}
			measuredDailyFull += res.Took
			s.RecordGateOutcome(g, resKey, res.Outcome, v.Commit)
			switch res.Outcome {
			case gate.Passed:
				s.clearUpkeepTrigger(UpkeepTrunkBroken, g.Name, v.Commit)
			case gate.Failed:
				failedOnTrunk[g.Name] = true
				s.recordUpkeepTrigger(upkeepTrigger{
					Kind:   UpkeepTrunkBroken,
					Gate:   g.Name,
					Commit: v.Commit,
					Detail: fmt.Sprintf("daily trunk check failed for gate %q: %s", g.Name, res.Why),
				})
			case gate.CouldNotRun:
			}
		}
		if fullCmd != "" {
			res, rerr := runFullGateCmd(ctx, runner, c, fullCmd, filepath.Join(logsDir, "gate-full.log"))
			if rerr != nil {
				return rerr
			}
			measuredDailyFull += res.Took
			switch res.Outcome {
			case gate.Passed:
				s.clearUpkeepTrigger(UpkeepTrunkBroken, "full", v.Commit)
			case gate.Failed:
				s.recordUpkeepTrigger(upkeepTrigger{
					Kind:   UpkeepTrunkBroken,
					Gate:   "full",
					Commit: v.Commit,
					Detail: fmt.Sprintf("daily trunk check failed for [gates].full (%q): %s", fullCmd, res.Why),
				})
			case gate.CouldNotRun:
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	if len(v.control.Plugins.Dirs) > 0 &&
		strings.TrimSpace(v.control.Gates.Edited) == "" &&
		strings.TrimSpace(v.control.Gates.Affected) == "" &&
		measuredDailyFull > v.control.Plugins.FastTierThreshold {
		s.recordFastTierObservation(v.Commit, measuredDailyFull)
	}

	// Prove blocking cmd gates whose proof is not yet cached for this commit,
	// skipping gates that just failed on unmodified trunk above.
	prover := gate.Prover{
		Trunk:  s.trunk,
		Runner: runner,
		Setup:  v.control.Setup,
		Logs:   filepath.Join(s.dir, "gate-proofs"),
	}
	for _, g := range blocking {
		if failedOnTrunk[g.Name] {
			continue
		}
		if _, ok := s.lookupCommitGateProof(v.Commit, g.Name); ok {
			continue
		}
		p, perr := prover.Prove(ctx, g, v.Commit)
		if perr != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			p = gate.Proof{Faults: []string{perr.Error()}}
		}
		s.noteBlockingGateProof(v.Commit, g, p)
	}

	s.mutateUpkeepState(func(st *upkeepState) bool {
		st.LastDailyCheck = now
		return true
	})
	return nil
}

func (s *server) verifyUpkeepTriggerResolved(ctx context.Context, v *view, meta upkeepSpecMeta) (bool, error) {
	switch meta.Kind {
	case UpkeepTrunkBroken:
		j := &job{Repo: s.Repo, trunk: s.trunk, view: v}
		runner := s.gateRunner()
		logsDir := filepath.Join(s.dir, "upkeep-verify", meta.ID, shortCommit(v.Commit))
		if err := os.MkdirAll(logsDir, 0o700); err != nil {
			return false, err
		}
		if meta.Gate == "full" {
			fullCmd := strings.TrimSpace(v.control.Gates.Full)
			if fullCmd == "" {
				return true, nil
			}
			var passed bool
			err := j.inCleanCheckout(ctx, v.Commit, v.control.Setup, filepath.Join(logsDir, "setup.log"), func(c gate.Checkout) error {
				res, rerr := runFullGateCmd(ctx, runner, c, fullCmd, filepath.Join(logsDir, "full.log"))
				if rerr != nil {
					return rerr
				}
				passed = res.Outcome == gate.Passed
				return nil
			})
			return passed, err
		}
		var target gate.Gate
		found := false
		for _, g := range v.gates {
			if g.Name == meta.Gate && g.Blocks == gate.Yes {
				target = g
				found = true
				break
			}
		}
		if !found {
			return true, nil
		}
		if target.Cmd == "" {
			return false, nil
		}
		var passed bool
		err := j.inCleanCheckout(ctx, v.Commit, v.control.Setup, filepath.Join(logsDir, "setup.log"), func(c gate.Checkout) error {
			res, rerr := gate.Run(ctx, runner, c, target, filepath.Join(logsDir, "gate.log"))
			if rerr != nil {
				return rerr
			}
			passed = res.Outcome == gate.Passed
			return nil
		})
		return passed, err

	case UpkeepProofFailed:
		var target gate.Gate
		found := false
		for _, g := range v.gates {
			if g.Name == meta.Gate && g.Blocks == gate.Yes {
				target = g
				found = true
				break
			}
		}
		if !found {
			return true, nil
		}
		if p, ok := s.lookupCommitGateProof(v.Commit, target.Name); ok {
			return p.Proven(), nil
		}
		prover := gate.Prover{
			Trunk:  s.trunk,
			Runner: s.gateRunner(),
			Setup:  v.control.Setup,
			Logs:   filepath.Join(s.dir, "gate-proofs"),
		}
		p, err := prover.Prove(ctx, target, v.Commit)
		if err != nil {
			if ctx.Err() != nil {
				return false, err
			}
			return false, nil
		}
		s.noteBlockingGateProof(v.Commit, target, p)
		return p.Proven(), nil

	case UpkeepFlakyGate:
		var target gate.Gate
		found := false
		for _, g := range v.gates {
			if g.Name == meta.Gate && g.Blocks != gate.No {
				target = g
				found = true
				break
			}
		}
		if !found {
			return true, nil
		}
		// If the gate definition or any of its owns files changed on trunk since
		// the flaky observation commit, treat the flaky trigger as addressed.
		out, err := s.git().Run(ctx, nil, "diff-tree", "-r", "--name-only", "-z", meta.TrunkCommit, v.Commit)
		if err != nil {
			return false, nil
		}
		gatePrefix := gate.Dir + "/" + target.Name + "/"
		for _, p := range strings.Split(string(out), "\x00") {
			if p == "" {
				continue
			}
			if strings.HasPrefix(p, gatePrefix) {
				return true, nil
			}
			for _, own := range target.Owns {
				if task.Matches(own, p) {
					return true, nil
				}
			}
		}
		return false, nil
	case UpkeepRecheck:
		return false, nil
	}
	return false, nil
}

func (s *server) createUpkeepTask(ctx context.Context, v *view, trig upkeepTrigger) (bool, error) {
	commitCtx, cancel := s.within(ctx, s.Limits.ServerRun)
	defer cancel()

	created := false
	baseCommit := ""
	var gatesUsed []gate.Gate
	commit, err := s.trunk.Commit(commitCtx, func(st trunk.State) (trunk.Change, error) {
		// Re-check against latest trunk: enforce at most one open task per trigger.
		tKey := trig.triggerKey()
		openIDs := make(map[string]bool, len(st.Folders))
		for _, f := range st.Folders {
			openIDs[f.ID()] = true
			if meta, ok := parseUpkeepSpec(f); ok && meta.triggerKey() == tKey {
				created = false
				return trunk.Change{}, nil
			}
		}
		gates := v.gates
		if st.Commit != v.Commit {
			if cached, gerr := s.loadTrunkGates(commitCtx, s.trunk, st.Commit); gerr == nil {
				gates = cached.gates
			}
		}
		gatesUsed = gates
		// Never open proof-failed or trunk-broken upkeep tasks for non-blocking gates.
		if trig.Gate != "full" && (trig.Kind == UpkeepProofFailed || trig.Kind == UpkeepTrunkBroken) {
			blocking := false
			for _, g := range gates {
				if g.Name == trig.Gate && g.Blocks == gate.Yes {
					blocking = true
					break
				}
			}
			if !blocking {
				created = false
				return trunk.Change{}, nil
			}
		}

		// Pick a non-colliding ID: never reuse a closed ID on the same commit,
		// and NEVER overwrite an unrelated open task folder on trunk.
		id := upkeepTaskID(trig.Kind, trig.Gate, st.Commit)
		if closedOutcome(st, id) != "" {
			created = false
			return trunk.Change{}, nil
		}
		if openIDs[id] {
			disambiguated := ""
			for attempt := 1; attempt <= 8; attempt++ {
				cand := upkeepTaskIDWithSalt(trig.Kind, trig.Gate, st.Commit, fmt.Sprintf("open-%d", attempt))
				if !openIDs[cand] && closedOutcome(st, cand) == "" {
					disambiguated = cand
					break
				}
			}
			if disambiguated == "" {
				created = false
				return trunk.Change{}, nil
			}
			id = disambiguated
		}

		draft := buildUpkeepDraftWithID(id, trig, gates, st.Commit)
		if _, probs := task.Parse(draft.Folder()); len(probs) > 0 {
			return trunk.Change{}, fmt.Errorf("upkeep draft %s invalid: %s", draft.ID, probs[0].Error())
		}
		baseCommit = st.Commit
		created = true
		return trunk.Add("chore(spindle): open upkeep "+draft.ID, draft), nil
	})
	if err == nil && created && commit != "" {
		s.carryForwardGateProofs(baseCommit, commit, gatesUsed)
	}
	return created, err
}

func (s *server) cancelUpkeepTask(ctx context.Context, v *view, id string) (cancelled, notOpen bool, err error) {
	commitCtx, cancel := s.within(ctx, s.Limits.ServerRun)
	defer cancel()

	baseCommit := ""
	commit, err := s.trunk.Commit(commitCtx, func(st trunk.State) (trunk.Change, error) {
		cancelled, notOpen = false, false
		if len(neededBy(st, id)) > 0 {
			return trunk.Change{}, nil
		}
		ch, cerr := st.Close(id, task.Cancelled, s.Now())
		if errors.Is(cerr, trunk.ErrNotOpen) {
			notOpen = true
			return trunk.Change{}, nil
		}
		if cerr != nil {
			return trunk.Change{}, cerr
		}
		ch.Message = "chore(spindle): cancel upkeep " + id + " (trigger resolved)"
		baseCommit = st.Commit
		cancelled = true
		return ch, nil
	})
	if err == nil && cancelled && commit != "" {
		s.carryForwardGateProofs(baseCommit, commit, v.gates)
	}
	return cancelled, notOpen, err
}
