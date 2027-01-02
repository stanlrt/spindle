// Package dispatch runs the tasks of one repository. Serve reads trunk, the
// worktrees and the harnesses, steps the record of each task and starts the
// effects that the records ask for. The commands and hooks in the sessions of
// people and agents run in processes of their own. They share only files with
// Serve: the store, trunk, and the folder .spindle/ of each task worktree.
//
// One goroutine, the loop, decides everything. Whatever takes long runs beside
// it and hands its result back: a look reads something, a run does an effect.
// A run writes its progress to the store itself, where it counts only while
// the record names that run. So the loop may give up a run at any time.
package dispatch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/stanlrt/spindle/internal/atomicfile"
	"github.com/stanlrt/spindle/internal/executor"
	"github.com/stanlrt/spindle/internal/flock"
	"github.com/stanlrt/spindle/internal/gate"
	"github.com/stanlrt/spindle/internal/gitx"
	"github.com/stanlrt/spindle/internal/land"
	"github.com/stanlrt/spindle/internal/lifecycle"
	"github.com/stanlrt/spindle/internal/session"
	"github.com/stanlrt/spindle/internal/task"
	"github.com/stanlrt/spindle/internal/telemetry"
	"github.com/stanlrt/spindle/internal/trunk"
)

// Options is what the binary gives to this package.
type Options struct {
	// Harnesses and Executors hold what .spindle.toml may name.
	Harnesses map[string]session.Harness
	Executors map[string]func(Profile) executor.Executor
	// Publisher makes the one that shows candidates to people. Optional when
	// Backend is set.
	Publisher func(context.Context, *trunk.Trunk) (land.Publisher, error)
	// Backend makes the landing backend that lands verified candidates onto
	// trunk. When nil, tasks wait in merge_ready for manual merge via Publisher.
	Backend func(context.Context, *trunk.Trunk) (land.Backend, error)
	// GateRunner runs gates and milestone checks. Nil uses gate.Shell{} when
	// trunk has gates or a task has checks/.
	GateRunner gate.Runner
	Limits     Limits
	Now        func() time.Time
	// MaxTasks replaces max_tasks of .spindle.toml / .spindle/local.toml / env.
	// 0: let machine resolution decide.
	MaxTasks int
	// Machine overrides host probes (CPU, RAM, env, PATH) for tests.
	Machine MachineEnv
	// Log takes what goes wrong while Serve goes on.
	Log func(string)
	// Ready is called by Serve and Once once startup checks pass and serve.lock
	// is held, right before the first pass.
	Ready func()

	// probe is called before and after each outside call of an effect. The crash
	// test ends the process there.
	probe func(point string)
	// childStop overrides the wait durations for ending leftover background
	// children of stopped sessions in tests. Zero fields use the defaults.
	childStop childStopConfig
	// disableReview skips end review in PR 1-4 test worlds that only script
	// builder sessions. Production callers always run reviews.
	disableReview bool
}

// Limits holds every limit of the dispatcher. All are starting values, not
// measurements.
type Limits struct {
	lifecycle.Limits
	Pass      time.Duration // between two passes
	Server    time.Duration // between two looks at the server
	ClosedGap time.Duration // between two Lookups that must agree a pull request is closed
	Poll      time.Duration // between two looks at a harness
	Gap       time.Duration // between two polls that must agree that a session is gone
	Idle      time.Duration // after the end of a turn, before it counts as one without a claim
	Look      time.Duration // for a look at a harness or a worktree
	Stop      time.Duration // for the old sessions of a worktree to end
	Setup     time.Duration // for the setup command
	ServerRun time.Duration // for one try to publish or withdraw a candidate
	// PackClosedThreshold is how many unpacked closed/<id>.tsv files trigger
	// packing into docs/spindle/closed.tsv (default 200).
	PackClosedThreshold int
	// PruneRecordsEvery is the cadence for 90-day raw-record pruning (default 24h).
	PruneRecordsEvery time.Duration
	// RawRecordRetention is how long raw records under records/ are kept (default 90d).
	RawRecordRetention time.Duration
	// DailyGateCheck is the cadence for full-gate trunk verification (default 24h).
	DailyGateCheck time.Duration
}

// DefaultLimits returns the limits of the spec.
func DefaultLimits() Limits {
	return Limits{
		Limits: lifecycle.DefaultLimits(),
		Pass:   2 * time.Second, Server: time.Minute, ClosedGap: time.Minute, Poll: 15 * time.Second,
		Gap: 30 * time.Second, Idle: 2 * time.Minute, Look: time.Minute,
		Stop: 3 * time.Minute, Setup: 30 * time.Minute, ServerRun: 5 * time.Minute,
		PackClosedThreshold: task.DefaultPackClosedThreshold,
		PruneRecordsEvery:   24 * time.Hour,
		RawRecordRetention:  telemetry.DefaultRawRecordRetention,
		DailyGateCheck:      24 * time.Hour,
	}
}

const (
	maxTrunkGateCacheEntries    = 32
	maxReviewKeyCacheEntries    = 256
	maxPartKeyCacheEntries      = 256
	maxGateProofCacheEntries    = 256
	maxGateResultCacheEntries   = 256
	maxTaskOnlyCacheEntries     = 128
	maxTaskMetaCacheEntries     = 32
	maxPriorityDiffCacheEntries = 256
)

// taskMetaCache caches trunk.TaskMeta per immutable trunk commit SHA.
type taskMetaCache struct {
	mu       sync.Mutex
	byCommit map[string]map[string]task.TaskMeta
	order    []string
}

// priorityDiffCache caches whether two task.toml blob OIDs differ ONLY in their
// priority field, so followSpec and review currency checks avoid re-reading git.
type priorityDiffCache struct {
	mu    sync.Mutex
	byKey map[[2]string]bool
	order [][2]string
}

// trunkGateCache caches gate.LoadFromTrunk and trunk entries per immutable
// trunk commit SHA so idle passes and repeated lookups avoid re-reading git.
// Bounded in size so long-running daemons never leak memory.
type trunkGateCache struct {
	mu       sync.Mutex
	byCommit map[string]cachedTrunkGates
	order    []string
}

type cachedTrunkGates struct {
	gates    []gate.Gate
	folders  []gate.Folder
	problems []gate.Problem
	entries  []trunk.Entry
	gateKey  string
}

type reviewKeyLookup struct {
	base, commit, taskID, policyKey string
}

type cachedReviewKey struct {
	key   string
	stats []trunk.DiffStat
}

// reviewKeyCache caches immutable (base, commit, taskID) -> (ReviewKey, stats)
// so idle passes and board views do not spawn git diff-tree repeatedly.
type reviewKeyCache struct {
	mu    sync.Mutex
	byKey map[reviewKeyLookup]cachedReviewKey
	order []reviewKeyLookup
}

type partKeyLookup struct {
	tree, partName, globs string
}

// partKeyCache caches immutable (tree, partName, globs) -> PartKey so idle
// passes and board views do not spawn git ls-tree repeatedly.
type partKeyCache struct {
	mu    sync.Mutex
	byKey map[partKeyLookup]string
	order []partKeyLookup
}

type commitGateKey struct {
	commit, gateName string
}

// gateProofCache stores proven/unproven gate.Proof results by ProofKey (also
// persisted under <store>/gate-proofs/cache/) and by (commit, gateName) (also
// persisted under <store>/gate-proofs/commits/) with bounded in-memory maps.
type gateProofCache struct {
	mu           sync.Mutex
	byProofKey   map[string]gate.Proof
	proofOrder   []string
	byCommitGate map[commitGateKey]gate.Proof
	commitOrder  []commitGateKey
}

// gateResultCache caches passing gate.Result entries keyed by gate.ResultKey
// so task-only trunk moves reuse valid results without re-running gates.
type gateResultCache struct {
	mu    sync.Mutex
	byKey map[string]gate.Result
	order []string
}

type taskOnlyLookup struct {
	base, tip string
}

// taskOnlyCache caches whether all diffs between (base, tip) touch only
// trunk.TaskFile paths.
type taskOnlyCache struct {
	mu    sync.Mutex
	byKey map[taskOnlyLookup]bool
	order []taskOnlyLookup
}

// Repo is one repository with its store.
type Repo struct {
	Options
	// here is the working tree in which the command runs, main the main checkout.
	here, main string
	// dir is spindle/ in the git folder that all worktrees share.
	dir               string
	store             *lifecycle.Store
	gateCache         *trunkGateCache
	reviewKeyCache    *reviewKeyCache
	partKeyCache      *partKeyCache
	gateProofCache    *gateProofCache
	gateResultCache   *gateResultCache
	treeHashCache     *treeHashCache
	gateReceiptCache  *gateReceiptCache
	taskOnlyCache     *taskOnlyCache
	taskMetaCache     *taskMetaCache
	priorityDiffCache *priorityDiffCache
	pluginEnrichCache *pluginEnrichCache
	gateOutcomes      *gateOutcomeCache
	metricsMu         *sync.Mutex
	upkeepMu          *sync.Mutex
	groupMu           *sync.Mutex
	groupLocks        map[string]*sync.Mutex
}

// Open finds the repository around a folder. It creates nothing.
func Open(ctx context.Context, dir string, o Options) (*Repo, error) {
	here, err := gitx.Open(dir)
	if err != nil {
		return nil, err
	}
	common, err := here.Git(ctx, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return nil, err
	}
	trees, err := listWorktrees(ctx, here)
	if err != nil {
		return nil, err
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	o.Limits = fillLimits(o.Limits)
	if o.Log == nil {
		o.Log = func(string) {}
	}
	if o.probe == nil {
		o.probe = func(string) {}
	}
	store := filepath.Join(common, "spindle")
	return &Repo{
		Options: o, here: here.Root, main: trees[0].dir, dir: store,
		store:             lifecycle.Open(store, o.Limits.Limits, o.Now),
		gateCache:         &trunkGateCache{byCommit: map[string]cachedTrunkGates{}},
		reviewKeyCache:    &reviewKeyCache{byKey: map[reviewKeyLookup]cachedReviewKey{}},
		partKeyCache:      &partKeyCache{byKey: map[partKeyLookup]string{}},
		gateProofCache:    &gateProofCache{byProofKey: map[string]gate.Proof{}, byCommitGate: map[commitGateKey]gate.Proof{}},
		gateResultCache:   &gateResultCache{byKey: map[string]gate.Result{}},
		treeHashCache:     &treeHashCache{byCommit: map[string]string{}},
		gateReceiptCache:  &gateReceiptCache{byKey: map[string]gateReceipt{}},
		taskOnlyCache:     &taskOnlyCache{byKey: map[taskOnlyLookup]bool{}},
		taskMetaCache:     &taskMetaCache{byCommit: map[string]map[string]task.TaskMeta{}},
		priorityDiffCache: &priorityDiffCache{byKey: map[[2]string]bool{}},
		pluginEnrichCache: newPluginEnrichCache(),
		gateOutcomes:      newGateOutcomeCache(),
		metricsMu:         &sync.Mutex{},
		upkeepMu:          &sync.Mutex{},
		groupMu:           &sync.Mutex{},
		groupLocks:        map[string]*sync.Mutex{},
	}, nil
}

// lockGroup serializes concurrent grouped PR operations for the same group.
func (r *Repo) lockGroup(group string) func() {
	if r.groupMu == nil {
		return func() {}
	}
	r.groupMu.Lock()
	if r.groupLocks == nil {
		r.groupLocks = map[string]*sync.Mutex{}
	}
	m := r.groupLocks[group]
	if m == nil {
		m = &sync.Mutex{}
		r.groupLocks[group] = m
	}
	r.groupMu.Unlock()
	m.Lock()
	return m.Unlock
}

// loadTrunkGates reads trunk gates and entries for commit, caching results by
// commit SHA since git commits are immutable.
func (r *Repo) loadTrunkGates(ctx context.Context, t *trunk.Trunk, commit string) (cachedTrunkGates, error) {
	if commit != "" && r.gateCache != nil {
		r.gateCache.mu.Lock()
		if c, ok := r.gateCache.byCommit[commit]; ok {
			r.gateCache.mu.Unlock()
			return c, nil
		}
		r.gateCache.mu.Unlock()
	}
	gates, folders, problems, err := gate.LoadFromTrunk(ctx, t, commit)
	if err != nil {
		return cachedTrunkGates{}, err
	}
	var entries []trunk.Entry
	if hasBlockingGate(gates) {
		entries, err = t.Entries(ctx, commit)
		if err != nil {
			return cachedTrunkGates{}, err
		}
	}
	c := cachedTrunkGates{
		gates:    gates,
		folders:  folders,
		problems: problems,
		entries:  entries,
		gateKey:  blockingGatesKey(gates, entries),
	}
	if commit != "" && r.gateCache != nil {
		r.gateCache.mu.Lock()
		if _, exists := r.gateCache.byCommit[commit]; !exists {
			if len(r.gateCache.order) >= maxTrunkGateCacheEntries {
				evict := r.gateCache.order[0]
				r.gateCache.order = r.gateCache.order[1:]
				delete(r.gateCache.byCommit, evict)
			}
			r.gateCache.order = append(r.gateCache.order, commit)
		}
		r.gateCache.byCommit[commit] = c
		r.gateCache.mu.Unlock()
	}
	return c, nil
}

// loadTaskMeta reads git-derived author and queued timestamps for openIDs at
// commit, caching by commit SHA so idle passes make zero git calls.
func (r *Repo) loadTaskMeta(ctx context.Context, t *trunk.Trunk, commit string, openIDs []string) (map[string]task.TaskMeta, error) {
	if len(openIDs) == 0 || commit == "" || t == nil {
		return map[string]task.TaskMeta{}, nil
	}
	if r.taskMetaCache != nil {
		r.taskMetaCache.mu.Lock()
		if cached, ok := r.taskMetaCache.byCommit[commit]; ok {
			r.taskMetaCache.mu.Unlock()
			return maps.Clone(cached), nil
		}
		r.taskMetaCache.mu.Unlock()
	}
	meta, err := t.TaskMeta(ctx, commit, openIDs)
	if err != nil {
		return nil, err
	}
	if r.taskMetaCache != nil {
		r.taskMetaCache.mu.Lock()
		if _, exists := r.taskMetaCache.byCommit[commit]; !exists {
			if len(r.taskMetaCache.order) >= maxTaskMetaCacheEntries {
				evict := r.taskMetaCache.order[0]
				r.taskMetaCache.order = r.taskMetaCache.order[1:]
				delete(r.taskMetaCache.byCommit, evict)
			}
			r.taskMetaCache.order = append(r.taskMetaCache.order, commit)
		}
		r.taskMetaCache.byCommit[commit] = maps.Clone(meta)
		r.taskMetaCache.mu.Unlock()
	}
	return meta, nil
}

// onlyPriorityChanged reports whether oldTaskBlob and newTaskBlob parse to
// identical valid task.Task structs once Priority is ignored. Results are
// cached by blob OID pair.
func (r *Repo) onlyPriorityChanged(ctx context.Context, tr *trunk.Trunk, taskID, oldTaskBlob, newTaskBlob string) bool {
	if oldTaskBlob == "" || newTaskBlob == "" {
		return false
	}
	if oldTaskBlob == newTaskBlob {
		return true
	}
	key := [2]string{oldTaskBlob, newTaskBlob}
	if r.priorityDiffCache != nil {
		r.priorityDiffCache.mu.Lock()
		if res, ok := r.priorityDiffCache.byKey[key]; ok {
			r.priorityDiffCache.mu.Unlock()
			return res
		}
		r.priorityDiffCache.mu.Unlock()
	}
	var oldBytes, newBytes []byte
	if tr != nil {
		blobs, err := tr.CatBlobs(ctx, []string{oldTaskBlob, newTaskBlob})
		if err != nil || len(blobs) != 2 {
			return false
		}
		oldBytes, newBytes = blobs[0], blobs[1]
	} else {
		var err error
		oldBytes, err = r.git().Run(ctx, nil, "cat-file", "blob", oldTaskBlob)
		if err != nil {
			return false
		}
		newBytes, err = r.git().Run(ctx, nil, "cat-file", "blob", newTaskBlob)
		if err != nil {
			return false
		}
	}
	// Supply a placeholder non-empty spec so checkSpec does not add noise; we
	// only compare task.toml semantics.
	placeholderSpec := []byte("# spec\n")
	oldTask, oldProbs := task.Parse(task.Folder{Dir: tasksDir + taskID, TOML: oldBytes, HasSpec: true, Spec: placeholderSpec})
	newTask, newProbs := task.Parse(task.Folder{Dir: tasksDir + taskID, TOML: newBytes, HasSpec: true, Spec: placeholderSpec})
	same := len(oldProbs) == 0 && len(newProbs) == 0 && oldTask.EqualIgnoringPriority(newTask)
	if r.priorityDiffCache != nil {
		r.priorityDiffCache.mu.Lock()
		if _, exists := r.priorityDiffCache.byKey[key]; !exists {
			if len(r.priorityDiffCache.order) >= maxPriorityDiffCacheEntries {
				evict := r.priorityDiffCache.order[0]
				r.priorityDiffCache.order = r.priorityDiffCache.order[1:]
				delete(r.priorityDiffCache.byKey, evict)
			}
			r.priorityDiffCache.order = append(r.priorityDiffCache.order, key)
		}
		r.priorityDiffCache.byKey[key] = same
		r.priorityDiffCache.mu.Unlock()
	}
	return same
}

// effectiveReviewBlobs adjusts blobs.Task when only task.toml's priority
// changed since rec.Review was recorded, so changing priority never
// invalidates a passing review.
func (r *Repo) effectiveReviewBlobs(ctx context.Context, tr *trunk.Trunk, rec lifecycle.Record, blobs lifecycle.Blobs) lifecycle.Blobs {
	if rec.Review != nil && rec.Review.TaskBlob != "" && rec.Review.TaskBlob != blobs.Task &&
		r.onlyPriorityChanged(ctx, tr, rec.Task, rec.Review.TaskBlob, blobs.Task) {
		blobs.Task = rec.Review.TaskBlob
	}
	return blobs
}

// cachedReviewKey returns the immutable (ReviewKey, DiffStat) pair for
// (base, commit, taskID, sharedPolicy(v)), caching results so idle passes spawn
// zero extra git processes per MergeReady task.
func (r *Repo) cachedReviewKey(ctx context.Context, t *trunk.Trunk, v *view, base, commit, taskID string) (string, []trunk.DiffStat, error) {
	policyKey, usePatchHash := sharedPatchHashPolicy(v)
	k := reviewKeyLookup{base: base, commit: commit, taskID: taskID, policyKey: policyKey}
	if base != "" && commit != "" && r.reviewKeyCache != nil {
		r.reviewKeyCache.mu.Lock()
		if c, ok := r.reviewKeyCache.byKey[k]; ok {
			r.reviewKeyCache.mu.Unlock()
			return c.key, slices.Clone(c.stats), nil
		}
		r.reviewKeyCache.mu.Unlock()
	}
	key, stats, err := t.ReviewKeyWithPatchHash(ctx, base, commit, taskID, usePatchHash)
	if err != nil {
		return "", nil, err
	}
	if base != "" && commit != "" && r.reviewKeyCache != nil {
		r.reviewKeyCache.mu.Lock()
		if _, exists := r.reviewKeyCache.byKey[k]; !exists {
			if len(r.reviewKeyCache.order) >= maxReviewKeyCacheEntries {
				evict := r.reviewKeyCache.order[0]
				r.reviewKeyCache.order = r.reviewKeyCache.order[1:]
				delete(r.reviewKeyCache.byKey, evict)
			}
			r.reviewKeyCache.order = append(r.reviewKeyCache.order, k)
		}
		r.reviewKeyCache.byKey[k] = cachedReviewKey{key: key, stats: slices.Clone(stats)}
		r.reviewKeyCache.mu.Unlock()
	}
	return key, stats, nil
}

func (r *Repo) gateProofCacheDir() string {
	return filepath.Join(r.dir, "gate-proofs", "cache")
}

func (r *Repo) gateProofCommitDir() string {
	return filepath.Join(r.dir, "gate-proofs", "commits")
}

func (r *Repo) putProofKeyLocked(key string, p gate.Proof) {
	if _, exists := r.gateProofCache.byProofKey[key]; !exists {
		if len(r.gateProofCache.proofOrder) >= maxGateProofCacheEntries {
			evict := r.gateProofCache.proofOrder[0]
			r.gateProofCache.proofOrder = r.gateProofCache.proofOrder[1:]
			delete(r.gateProofCache.byProofKey, evict)
		}
		r.gateProofCache.proofOrder = append(r.gateProofCache.proofOrder, key)
	}
	r.gateProofCache.byProofKey[key] = p
}

func (r *Repo) putCommitGateLocked(k commitGateKey, p gate.Proof) {
	if _, exists := r.gateProofCache.byCommitGate[k]; !exists {
		if len(r.gateProofCache.commitOrder) >= maxGateProofCacheEntries {
			evict := r.gateProofCache.commitOrder[0]
			r.gateProofCache.commitOrder = r.gateProofCache.commitOrder[1:]
			delete(r.gateProofCache.byCommitGate, evict)
		}
		r.gateProofCache.commitOrder = append(r.gateProofCache.commitOrder, k)
	}
	r.gateProofCache.byCommitGate[k] = p
}

func (r *Repo) loadCachedGateProof(proofKey string) (gate.Proof, bool) {
	if proofKey == "" {
		return gate.Proof{}, false
	}
	if r.gateProofCache != nil {
		r.gateProofCache.mu.Lock()
		p, ok := r.gateProofCache.byProofKey[proofKey]
		r.gateProofCache.mu.Unlock()
		if ok {
			return p, true
		}
	}
	data, err := os.ReadFile(filepath.Join(r.gateProofCacheDir(), proofKey+".json"))
	if err != nil {
		return gate.Proof{}, false
	}
	var p gate.Proof
	if err := json.Unmarshal(data, &p); err != nil || p.Key == "" {
		return gate.Proof{}, false
	}
	if r.gateProofCache != nil {
		r.gateProofCache.mu.Lock()
		r.putProofKeyLocked(proofKey, p)
		r.gateProofCache.mu.Unlock()
	}
	return p, true
}

func (r *Repo) saveCachedGateProof(commit, gateName string, p gate.Proof) {
	if r.gateProofCache != nil {
		r.gateProofCache.mu.Lock()
		if p.Key != "" {
			r.putProofKeyLocked(p.Key, p)
		}
		if commit != "" && gateName != "" {
			r.putCommitGateLocked(commitGateKey{commit: commit, gateName: gateName}, p)
		}
		r.gateProofCache.mu.Unlock()
	}
	if r.dir == "" {
		return
	}
	data, err := json.Marshal(p)
	if err != nil {
		return
	}
	if p.Key != "" {
		dir := r.gateProofCacheDir()
		if os.MkdirAll(dir, 0o700) == nil {
			_ = atomicfile.Write(dir, p.Key+".json", data, 0o600)
		}
	}
	if commit != "" && gateName != "" {
		dir := r.gateProofCommitDir()
		if os.MkdirAll(dir, 0o700) == nil {
			_ = atomicfile.Write(dir, commit+"-"+gateName+".json", data, 0o600)
		}
	}
}

func (r *Repo) lookupCommitGateProof(commit, gateName string) (gate.Proof, bool) {
	if commit == "" || gateName == "" {
		return gate.Proof{}, false
	}
	k := commitGateKey{commit: commit, gateName: gateName}
	if r.gateProofCache != nil {
		r.gateProofCache.mu.Lock()
		p, ok := r.gateProofCache.byCommitGate[k]
		r.gateProofCache.mu.Unlock()
		if ok {
			return p, true
		}
	}
	if r.dir == "" {
		return gate.Proof{}, false
	}
	data, err := os.ReadFile(filepath.Join(r.gateProofCommitDir(), commit+"-"+gateName+".json"))
	if err != nil {
		return gate.Proof{}, false
	}
	var p gate.Proof
	if err := json.Unmarshal(data, &p); err != nil {
		return gate.Proof{}, false
	}
	if r.gateProofCache != nil {
		r.gateProofCache.mu.Lock()
		r.putCommitGateLocked(k, p)
		r.gateProofCache.mu.Unlock()
	}
	return p, true
}

func (r *Repo) lookupGateResult(key string) (gate.Result, bool) {
	if key == "" || r.gateResultCache == nil {
		return gate.Result{}, false
	}
	r.gateResultCache.mu.Lock()
	res, ok := r.gateResultCache.byKey[key]
	r.gateResultCache.mu.Unlock()
	return res, ok
}

func (r *Repo) saveGateResult(key string, res gate.Result) {
	if key == "" || r.gateResultCache == nil || res.Outcome != gate.Passed {
		return
	}
	r.gateResultCache.mu.Lock()
	if _, exists := r.gateResultCache.byKey[key]; !exists {
		if len(r.gateResultCache.order) >= maxGateResultCacheEntries {
			evict := r.gateResultCache.order[0]
			r.gateResultCache.order = r.gateResultCache.order[1:]
			delete(r.gateResultCache.byKey, evict)
		}
		r.gateResultCache.order = append(r.gateResultCache.order, key)
	}
	r.gateResultCache.byKey[key] = res
	r.gateResultCache.mu.Unlock()
}

func fillLimits(l Limits) Limits {
	d := DefaultLimits()
	if l.Limits == (lifecycle.Limits{}) {
		l.Limits = d.Limits
	}
	if l.Pass <= 0 {
		l.Pass = d.Pass
	}
	if l.Server <= 0 {
		l.Server = d.Server
	}
	if l.ClosedGap <= 0 {
		l.ClosedGap = d.ClosedGap
	}
	if l.Poll <= 0 {
		l.Poll = d.Poll
	}
	if l.Gap <= 0 {
		l.Gap = d.Gap
	}
	if l.Idle <= 0 {
		l.Idle = d.Idle
	}
	if l.Look <= 0 {
		l.Look = d.Look
	}
	if l.Stop <= 0 {
		l.Stop = d.Stop
	}
	if l.Setup <= 0 {
		l.Setup = d.Setup
	}
	if l.ServerRun <= 0 {
		l.ServerRun = d.ServerRun
	}
	if l.PackClosedThreshold <= 0 {
		l.PackClosedThreshold = d.PackClosedThreshold
	}
	if l.PruneRecordsEvery <= 0 {
		l.PruneRecordsEvery = d.PruneRecordsEvery
	}
	if l.RawRecordRetention <= 0 {
		l.RawRecordRetention = d.RawRecordRetention
	}
	if l.DailyGateCheck <= 0 {
		l.DailyGateCheck = d.DailyGateCheck
	}
	return l
}

// Store holds the records of the tasks.
func (r *Repo) Store() *lifecycle.Store { return r.store }

// StoreDir returns the absolute path of the shared local Spindle store directory.
func (r *Repo) StoreDir() string { return r.dir }

// HasControl reports whether .spindle.toml exists in this checkout.
func (r *Repo) HasControl() bool {
	_, err := os.Stat(filepath.Join(r.here, ControlFile))
	return err == nil
}

// Root returns the absolute path of the working tree in which the command runs.
func (r *Repo) Root() string { return r.here }

// MainRoot returns the absolute path of the repository's main git checkout.
func (r *Repo) MainRoot() string { return r.main }

func (r *Repo) openTrunk(ctx context.Context) (*trunk.Trunk, error) {
	return trunk.Open(ctx, r.git())
}

// git runs in the main checkout, because the worktree of a task may go at any
// time.
func (r *Repo) git() *gitx.Repo { return &gitx.Repo{Root: r.main} }

// ErrServed means that another process serves the repository.
var ErrServed = errors.New("another spindle serve runs in this repository")

// server is Serve at work. Only the loop touches its fields, except for the
// values that it hands to a goroutine.
type server struct {
	*Repo
	// ctx ends with Serve, and with it every look and run.
	ctx       context.Context
	trunk     *trunk.Trunk
	publisher land.Publisher
	backend   land.Backend
	// mail takes the results of looks and runs. pending counts those that are
	// still to come, looking those of looks.
	mail             chan func()
	pending, looking int

	// now is the time of the present pass. All that a pass compares with the
	// clock goes by it, or a hook proof could come too early for one step and too
	// late for the next.
	now    time.Time
	view   *view
	merges map[string]trunk.Merge // with the trunk of view, by commit

	// trunkMoved, prevGates, prevGraph record the previous trunk state across
	// one pass when trunk moved, so followGates and followSpec can detect
	// changed gates/checks.
	trunkMoved bool
	prevGates  []gate.Gate
	prevGraph  *task.Graph
	gateKeys   map[string]string // cached blockingGatesKey by commit

	looks looks
	runs  map[line]*run
	// ended holds the last run of each line that left no report.
	ended map[line]endedRun
	// launches holds the last launch run of each task that this process began.
	launches map[string]int
	// faults holds what was logged last about each subject.
	faults map[string]string

	// batchBusy is true while a multi-task SubmitBatch goroutine is running.
	// customBatchVerify is true when the caller supplied its own VerifyFunc or
	// custom batchSubmitter rather than Spindle's verifyBatchCommit.
	// batchSizeFromControl is true when BatchBackend started with BatchSize == 0
	// so live updates to [land].batch_size on trunk are synchronized automatically.
	batchBusy            bool
	customBatchVerify    bool
	batchSizeFromControl bool

	// PR 8 background maintenance state (closed.tsv packing, 90-day raw-record
	// pruning, daily full-gate check, and upkeep reconciliation).
	packBusy                bool
	packLastCommit          string
	packRetryAfter          time.Time
	pruneBusy               bool
	lastPrune               time.Time
	upkeepBusy              bool
	upkeepRetryAfter        time.Time
	upkeepWakeView          string
	upkeepWakeTrigs         map[string]bool
	startedAt               time.Time
	lastDailyCheckCompleted time.Time
}

// newServer opens the repository for one server. done gives the lock back.
func (r *Repo) newServer(ctx context.Context) (s *server, done func(), err error) {
	if err := os.MkdirAll(r.dir, 0o755); err != nil {
		return nil, nil, err
	}
	unlock, ok, err := flock.TryLock(filepath.Join(r.dir, "serve.lock"))
	if err != nil {
		return nil, nil, err
	}
	if !ok {
		return nil, nil, ErrServed
	}
	defer func() {
		if err != nil {
			unlock()
		}
	}()
	s = &server{
		Repo: r, mail: make(chan func()), looks: newLooks(),
		runs: map[line]*run{}, ended: map[line]endedRun{}, launches: map[string]int{}, faults: map[string]string{},
		gateKeys: map[string]string{}, startedAt: r.Now(),
	}
	if r.Publisher == nil && r.Backend == nil {
		return nil, nil, errors.New("dispatch: Publisher or Backend option is required")
	}
	if s.trunk, err = r.openTrunk(ctx); err != nil {
		return nil, nil, err
	}
	if r.Publisher != nil {
		if s.publisher, err = r.Publisher(ctx, s.trunk); err != nil {
			return nil, nil, err
		}
	}
	if r.Backend != nil {
		if s.backend, err = r.Backend(ctx, s.trunk); err != nil {
			return nil, nil, err
		}
	}
	if err = s.readTrunk(ctx); err != nil {
		return nil, nil, err
	}
	if s.view.controlErr != nil {
		return nil, nil, &ControlError{s.view.controlErr}
	}
	if bb, ok := s.backend.(*land.BatchBackend); ok {
		if bb.BatchSize == 0 {
			s.batchSizeFromControl = true
			bb.SetBatchSize(s.view.control.Land.BatchSize)
		}
		tr := s.trunk
		repo := s.Repo
		if bb.Verify == nil {
			bb.Verify = func(vctx context.Context, commit string) error {
				return repo.verifyBatchCommit(vctx, tr, commit)
			}
		} else {
			s.customBatchVerify = true
			customFn := bb.Verify
			bb.Verify = func(vctx context.Context, commit string) error {
				if err := repo.verifyBatchCommit(vctx, tr, commit); err != nil {
					return err
				}
				return customFn(vctx, commit)
			}
		}
	} else if _, ok := s.backend.(batchSubmitter); ok {
		s.customBatchVerify = true
	}
	var cancel context.CancelFunc
	s.ctx, cancel = context.WithCancel(ctx)
	return s, func() {
		cancel()
		for s.pending > 0 {
			(<-s.mail)()
		}
		unlock()
	}, nil
}

// Serve repeats passes until ctx ends.
func (r *Repo) Serve(ctx context.Context) error {
	s, done, err := r.newServer(ctx)
	if err != nil {
		return err
	}
	defer done()
	if r.Ready != nil {
		r.Ready()
	}
	tick := time.NewTicker(r.Limits.Pass)
	defer tick.Stop()
	for ctx.Err() == nil {
		s.pass()
		select {
		case <-ctx.Done():
		case report := <-s.mail:
			report()
			s.drainMail()
		case <-tick.C:
		}
	}
	return nil
}

// ServeUntilDone runs passes like Serve and exits with nil once the repository
// settles with zero runnable or active work remaining (every open task is
// closed or waiting on a person/external action, such as Published PRs,
// Blocked tasks, Stubs, or launch refusals).
func (r *Repo) ServeUntilDone(ctx context.Context) error {
	s, done, err := r.newServer(ctx)
	if err != nil {
		return err
	}
	defer done()
	if r.Ready != nil {
		r.Ready()
	}
	tick := time.NewTicker(r.Limits.Pass)
	defer tick.Stop()
	for ctx.Err() == nil {
		s.pass()
		if s.settled() {
			return nil
		}
		select {
		case <-ctx.Done():
		case report := <-s.mail:
			report()
			s.drainMail()
		case <-tick.C:
		}
	}
	return nil
}

// settled reports whether ServeUntilDone has no active runs, background looks,
// pending effects, landing lanes, or runnable tasks left to execute.
func (s *server) settled() bool {
	if !s.looks.asked || s.view == nil {
		return false
	}
	if s.pending > 0 || s.looking > 0 || len(s.runs) > 0 || s.batchBusy || s.packBusy || s.pruneBusy || s.upkeepBusy {
		return false
	}
	records := s.records()
	f, err := s.store.Facts()
	if err != nil {
		return false
	}
	for _, r := range records {
		if !s.recordSettled(r, f) {
			return false
		}
	}
	if s.view.controlErr == nil {
		entries := s.view.graph.Views(s.live(records))
		for _, e := range entries {
			if e.View != task.Ready {
				continue
			}
			r, rerr := s.store.Record(e.ID)
			if rerr != nil {
				return false
			}
			if r.Refusal.Reason != "" {
				continue
			}
			_, p, perr := s.plan(s.view, e.ID)
			if perr != nil {
				continue
			}
			h := f.Harnesses[p.Harness]
			if h.Refusal.Reason != "" || h.Stopped() {
				continue
			}
			// A ready task has no refusal and can still start.
			return false
		}
	}
	return true
}

func (s *server) recordSettled(r lifecycle.Record, f lifecycle.Facts) bool {
	switch r.State {
	case lifecycle.Building, lifecycle.Checking, lifecycle.Merging:
		return false
	case lifecycle.Done, lifecycle.Cancelled:
		return len(r.Effects) == 0
	case lifecycle.Blocked:
		return len(r.Effects) == 0
	case lifecycle.MergeReady:
		if !r.RetryAfter.IsZero() && s.now.Before(r.RetryAfter) {
			return false
		}
		if r.Lane {
			return false
		}
		if s.backend != nil {
			if allowed, _, _ := s.isAllowedToLand(r); allowed {
				return false
			}
		}
		for _, e := range r.Effects {
			if e.Kind == lifecycle.Publish && s.publisher == nil {
				continue
			}
			return false
		}
		return true
	case lifecycle.Starting, lifecycle.Reviewing:
		if len(r.Effects) > 0 {
			return false
		}
		w := r.Waiting(f)
		return w.For == lifecycle.ForPerson || w.For == lifecycle.ForHarness || w.For == lifecycle.ForNobody
	case lifecycle.Planned:
		return len(r.Effects) == 0
	}
	return false
}

func (s *server) drainMail() {
	for {
		select {
		case report := <-s.mail:
			report()
		default:
			return
		}
	}
}

// Once makes one pass and waits for the effects that it started. A pass that
// needs an answer of the server or a harness is made again with it.
func (r *Repo) Once(ctx context.Context) error {
	once := *r
	const never = 1 << 62
	once.Limits.Server, once.Limits.Poll = never, never // after the first time
	s, done, err := once.newServer(ctx)
	if err != nil {
		return err
	}
	defer done()
	if once.Ready != nil {
		once.Ready()
	}
	if s.ctx.Err() == nil {
		s.pass()
	}
	for s.looking > 0 {
		(<-s.mail)()
		s.drainMail()
		if s.ctx.Err() == nil {
			s.pass()
		}
	}
	for s.pending > 0 {
		(<-s.mail)()
	}
	if s.ctx.Err() == nil {
		// If a CheckGates or Review effect completed and transitioned a task to
		// MergeReady, run lane assignment/completion and any due Publish/Land
		// within the same --once.
		s.note()
		for s.pending > 0 {
			(<-s.mail)()
		}
		for _, rec := range s.records() {
			if e, ok := rec.Effect(lifecycle.Land); ok && slices.Contains(rec.Due(s.Now()), e) {
				s.startEffects()
				for s.pending > 0 {
					(<-s.mail)()
				}
				break
			}
			if e, ok := rec.Effect(lifecycle.Publish); ok && slices.Contains(rec.Due(s.Now()), e) && s.publisher != nil {
				s.startEffects()
				for s.pending > 0 {
					(<-s.mail)()
				}
				break
			}
		}
		s.note() // what the effects left to read
	}
	return ctx.Err()
}

// beside does work in a goroutine of its own. The loop calls what it returns.
func (s *server) beside(work func() func()) {
	s.pending++
	go func() {
		report := work()
		s.mail <- func() {
			s.pending--
			report()
		}
	}()
}

// fault logs an error, but not again and again while it stays the same.
func (s *server) fault(subject string, err error) {
	if err == nil {
		delete(s.faults, subject)
		return
	}
	if s.ctx != nil && s.ctx.Err() != nil {
		return // the end of Serve is no fault
	}
	if text := err.Error(); s.faults[subject] != text {
		s.faults[subject] = text
		s.Log(subject + ": " + text)
	}
}

// errLate ends a context whose limit has passed on the clock of the options.
var errLate = errors.New("the time is up")

// clockStep is how often a limit looks at the clock.
const clockStep = 100 * time.Millisecond

// within ends the context after d. It goes by the clock of the options, so that
// a test can reach a long limit.
func (r *Repo) within(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancelCause(ctx)
	end := r.Now().Add(d)
	go func() {
		tick := time.NewTicker(clockStep)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				if !r.Now().Before(end) {
					cancel(errLate)
					return
				}
			}
		}
	}()
	return ctx, func() { cancel(nil) }
}

func late(ctx context.Context) bool { return errors.Is(context.Cause(ctx), errLate) }

// pause waits, but not longer than ctx.
func pause(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return context.Cause(ctx)
	case <-time.After(d):
		return nil
	}
}

// harness returns the adapter with this name.
func (r *Repo) harness(name string) (session.Harness, error) {
	if h := r.Harnesses[name]; h != nil {
		return h, nil
	}
	return nil, fmt.Errorf("this spindle has no adapter for the harness %q", name)
}

func plural(names []string) string { return strings.Join(names, ", ") }
