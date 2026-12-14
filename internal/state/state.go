// Package state owns a run's persisted state under .spindle/runs/<id>/:
// state.json, the lock that guards it, and the ledger.
package state

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/workspace"
)

// ErrNoRun means the workspace has no current run.
var ErrNoRun = errors.New("state: no active run")

const (
	stateFile = "state.json"
	// schema1File is the copy of a schema-1 state.json kept before its first
	// schema-2 save, so a rollback to an older binary can restore it (S17.8).
	schema1File = "state.schema1.json"
	runsDir     = "runs"
)

// StepState is the lifecycle state of a step record.
type StepState string

const (
	// StepRunning is a step that was emitted and has no result yet.
	StepRunning StepState = "running"
	// StepDone is a finished step.
	StepDone StepState = "done"
	// StepStale is a step that ended without a result, as when a replan
	// archives it.
	StepStale StepState = "stale"
)

// ArchiveMarker joins a step id and its archive number in the key of a record
// the engine moved out of the live set (`<step id>@r<n>`).
const ArchiveMarker = "@r"

// Archived reports a Steps key that holds an archived record.
func Archived(key string) bool { return strings.Contains(key, ArchiveMarker) }

// Unarchived is the step id of a Steps key: the key without its archive
// suffix, so an archived record of step s has the key s@r<n> and id s.
func Unarchived(key string) string {
	if i := strings.Index(key, ArchiveMarker); i >= 0 {
		return key[:i]
	}
	return key
}

// Schema is the run-state format this binary writes. Load also reads
// schema 1 (and a missing schema, read as 1).
const Schema = 2

// SchemaError reports a run whose state.json uses a schema this binary does
// not read. Writer is the version of the binary that last saved it, when the
// file names one.
type SchemaError struct {
	Run       string
	Got, Want int
	Writer    string
}

func (e *SchemaError) Error() string {
	if e.Got > e.Want {
		by := "a newer spindle"
		if e.Writer != "" {
			by = "spindle " + e.Writer
		}
		return fmt.Sprintf("run %s was last written by %s (schema %d); use that version or later", e.Run, by, e.Got)
	}
	return fmt.Sprintf("run %s uses state schema %d; this spindle reads schema %d: finish or abandon the run with the spindle binary that started it", e.Run, e.Got, e.Want)
}

// RunState is the content of state.json.
type RunState struct {
	Schema int `json:"schema"`
	// Writer is the version of the binary that last saved the state. The
	// engine sets it; SchemaError names it.
	Writer        string                      `json:"writer,omitempty"`
	ID            string                      `json:"id"`
	PlanPath      string                      `json:"plan_path"`
	Mode          string                      `json:"mode"`
	Label         string                      `json:"label"`
	BaseCommit    string                      `json:"base_commit"`
	Branch        string                      `json:"branch"`
	Created       time.Time                   `json:"created"`
	Finished      *time.Time                  `json:"finished,omitempty"`
	Outcome       string                      `json:"outcome"`
	Steps         map[string]*StepRecord      `json:"steps"`
	Items         map[model.TaskID]*ItemState `json:"items"`
	Batches       [][]model.TaskID            `json:"batches"`
	Jobs          []string                    `json:"jobs"`
	FixWaves      int                         `json:"fix_waves"`
	PlanReviews   int                         `json:"plan_reviews"`
	MinorFindings []string                    `json:"minor_findings"`
	// StartDirty lists paths dirty when the run started; the clean-tree
	// check at finish excludes them.
	StartDirty  []string          `json:"start_dirty"`
	PlanHash    string            `json:"plan_hash"`
	PlanVersion int               `json:"plan_version"`
	Answers     map[string]string `json:"answers"`
	// AutoFailures maps an auto step id to the error its last run ended
	// with. Decide turns such a step into human/auto-<step>.
	AutoFailures map[string]string `json:"auto_failures,omitempty"`
	// PendingBases maps each file that holds uncommitted work of a task that
	// stopped being a plan leaf (dropped or split) to the tree that work
	// started from. The first leaf that declares the file starts its review
	// base there; the entry goes when a leaf declaring the file commits.
	PendingBases map[string]string `json:"pending_bases,omitempty"`
	// StalePlanReview is true while the latest plan-review was archived as it
	// ran (D2) and no plan-review has started since.
	StalePlanReview bool `json:"stale_plan_review,omitempty"`
	// Version counts successful Update calls. The engine compares it to
	// detect changes made while it worked unlocked.
	Version int64 `json:"version"`
	// Chart is the stored statechart configuration. A schema-1 state loads
	// with Chart nil, and recovery derives it (S17.8).
	Chart *ChartState `json:"chart,omitempty"`
	// Findings and Waves are report-derived facts, kept outside Chart so no
	// recovery loses them (S17.8).
	Findings []Finding `json:"findings,omitempty"`
	Waves    []Wave    `json:"waves,omitempty"`
}

// StepRecord is one step's record. A finished record with Tree and Scope is
// the stamped result.
type StepRecord struct {
	ID       string         `json:"id"`
	Kind     model.StepKind `json:"kind"`
	Role     model.Role     `json:"role"`
	Task     model.TaskID   `json:"task"`
	State    StepState      `json:"state"`
	Status   model.Status   `json:"status"`
	Statuses []model.Status `json:"statuses"`
	Model    string         `json:"model"`
	Tier     int            `json:"tier"`
	Round    int            `json:"round"`
	Attempt  int            `json:"attempt"`
	AgentID  string         `json:"agent_id"`
	BaseTree string         `json:"base_tree"`
	Tree     string         `json:"tree"`
	Scope    []string       `json:"scope"`
	// Inputs are the report and log paths the step was given.
	Inputs   []string  `json:"inputs"`
	Started  time.Time `json:"started"`
	Ended    time.Time `json:"ended"`
	Deadline time.Time `json:"deadline"`
	Report   string    `json:"report"`
	// Reason is the step's reason text: why it was emitted (copied from
	// graph Step.Reason when it starts), or the question text of a human step.
	Reason string `json:"reason,omitempty"`
	// Blocks lists the step ids or task ids a pending question holds.
	Blocks []string `json:"blocks,omitempty"`
	// Question is the path of the question file copied by spindle ask
	// (QuestionPath).
	Question     string `json:"question,omitempty"`
	InputTokens  *int   `json:"input_tokens,omitempty"`
	OutputTokens *int   `json:"output_tokens,omitempty"`
	Tokens       *int   `json:"tokens,omitempty"`
	JobID        string `json:"job_id"`
	// Accept is set on a finished human step whose answer file said
	// accept = true.
	Accept bool `json:"accept,omitempty"`
	// Effort, Advisor and Resume are the dispatch facts the step was emitted
	// with. Zero values are omitted, so an older state.json reads back unchanged.
	Effort  string `json:"effort,omitempty"`
	Advisor bool   `json:"advisor,omitempty"`
	Resume  string `json:"resume,omitempty"`
	// Dispatched is when the harness dispatched the step's agent (S17.8).
	Dispatched *time.Time `json:"dispatched,omitempty"`
	// PlanAtStart is the live plan's hash when a plan review started. A live
	// edit is a fix of that review only when the hash moved since (S17.4).
	PlanAtStart string `json:"plan_at_start,omitempty"`
	// Actions are the answer actions a human step offers; Action is the
	// one its answer chose.
	Actions []string `json:"actions,omitempty"`
	Action  string   `json:"action,omitempty"`
}

// ItemState tracks one plan task through tiers, rounds and commit.
type ItemState struct {
	Tier           int    `json:"tier"`
	FailedAtTier   int    `json:"failed_at_tier"`
	Rounds         int    `json:"rounds"`
	ContextRounds  int    `json:"context_rounds"`
	Committed      bool   `json:"committed"`
	CommitSHA      string `json:"commit_sha"`
	LastWriter     string `json:"last_writer"`
	LastWriterTier int    `json:"last_writer_tier"`
	// BaseTree is set when the first implement step is emitted (see
	// RunState.PendingBases for the files it inherits) and cleared on commit,
	// or when the task stops being a plan leaf and its uncommitted work moves
	// to PendingBases.
	BaseTree string `json:"base_tree"`
	// Replan is the reason for a replan; empty means none.
	Replan string `json:"replan"`
	// Kept lists files a plan edit removed from this writing leaf while they
	// hold its pending changes.
	Kept []string `json:"kept,omitempty"`
	// Phase is the item's or parent's chart state (S17.8).
	Phase string `json:"phase,omitempty"`
}

// Store addresses one run. Root is the repository root; Dir is the run
// directory.
type Store struct {
	Root string
	Dir  string
}

// Open returns the store for runID under repoRoot. It creates nothing.
func Open(repoRoot, runID string) *Store {
	root := absOr(repoRoot)
	return &Store{Root: root, Dir: filepath.Join(root, workspace.Dir, runsDir, runID)}
}

// Active returns the store of the current run under repoRoot, or ErrNoRun.
func Active(repoRoot string) (*Store, error) {
	dir, ok, err := workspace.CurrentRunDir(repoRoot)
	if err != nil {
		return nil, fmt.Errorf("state: active run: %w", err)
	}
	if !ok {
		return nil, ErrNoRun
	}
	return &Store{Root: absOr(repoRoot), Dir: dir}, nil
}

// NewRun creates the run (see CreateRun) and makes rs.ID the current run.
func NewRun(repoRoot string, rs *RunState) (*Store, error) {
	s, err := CreateRun(repoRoot, rs)
	if err != nil {
		return nil, err
	}
	return s, s.MakeCurrent()
}

// MakeCurrent makes the store's run the current run.
func (s *Store) MakeCurrent() error {
	wsDir, err := workspace.Ensure(s.Root)
	if err != nil {
		return fmt.Errorf("state: %w", err)
	}
	return WriteFileAtomic(wsDir, workspace.CurrentFile, []byte(filepath.Base(s.Dir)+"\n"))
}

// CreateRun creates the run directory tree under repoRoot and writes
// state.json, without making the run current. The run id must not exist yet.
func CreateRun(repoRoot string, rs *RunState) (*Store, error) {
	if !ValidRunID(rs.ID) {
		return nil, fmt.Errorf("state: invalid run id %q", rs.ID)
	}
	wsDir, err := workspace.Ensure(repoRoot)
	if err != nil {
		return nil, fmt.Errorf("state: %w", err)
	}
	s := Open(repoRoot, rs.ID)
	if err := os.MkdirAll(filepath.Join(wsDir, runsDir), 0o755); err != nil {
		return nil, fmt.Errorf("state: create runs dir: %w", err)
	}
	if err := os.Mkdir(s.Dir, 0o755); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return nil, fmt.Errorf("state: run %s already exists", rs.ID)
		}
		return nil, fmt.Errorf("state: create run dir: %w", err)
	}
	for _, sub := range []string{"plans", "briefs", "reports", "packages", "jobs"} {
		if err := os.Mkdir(filepath.Join(s.Dir, sub), 0o755); err != nil {
			return nil, fmt.Errorf("state: create %s: %w", sub, err)
		}
	}
	initMaps(rs)
	if err := s.save(rs); err != nil {
		return nil, err
	}
	return s, nil
}

// Load reads state.json. It does not take the lock: writes are atomic renames.
func (s *Store) Load() (*RunState, error) {
	b, err := os.ReadFile(s.File())
	if err != nil {
		return nil, fmt.Errorf("state: load: %w", err)
	}
	// The header first: a newer schema may change field types, so its
	// message must not depend on parsing the whole state.
	var head struct {
		ID     string `json:"id"`
		Schema int    `json:"schema"`
		Writer string `json:"writer"`
	}
	if err := json.Unmarshal(b, &head); err != nil {
		return nil, fmt.Errorf("state: parse %s: %w", stateFile, err)
	}
	schema := head.Schema
	if schema == 0 {
		// A state written before the field existed is schema 1.
		schema = 1
	}
	if schema != 1 && schema != Schema {
		return nil, &SchemaError{Run: head.ID, Got: schema, Want: Schema, Writer: head.Writer}
	}
	var rs RunState
	if err := json.Unmarshal(b, &rs); err != nil {
		return nil, fmt.Errorf("state: parse %s: %w", stateFile, err)
	}
	rs.Schema = schema
	initMaps(&rs)
	return &rs, nil
}

// Update locks the run, loads its state, calls fn and writes the result
// atomically. When fn returns an error nothing is written.
func (s *Store) Update(fn func(*RunState) error) error {
	unlock, err := s.lock()
	if err != nil {
		return err
	}
	defer unlock()
	rs, err := s.Load()
	if err != nil {
		return err
	}
	if err := fn(rs); err != nil {
		return err
	}
	rs.Version++
	return s.save(rs)
}

func (s *Store) save(rs *RunState) error {
	// Only a run loaded from schema 1 (or one with no schema) can have a
	// schema-1 file to back up; a schema-2 run skips the read.
	if rs.Schema != Schema {
		if err := s.backupSchema1(); err != nil {
			return err
		}
	}
	rs.Schema = Schema
	b, err := json.MarshalIndent(rs, "", "  ")
	if err != nil {
		return fmt.Errorf("state: encode: %w", err)
	}
	return WriteFileAtomic(s.Dir, stateFile, append(b, '\n'))
}

// backupSchema1 copies a schema-1 state.json (or one with no schema) to
// state.schema1.json before it is overwritten. An existing backup is never
// replaced: the copy is linked into place, which fails when the target
// exists, so the first schema-1 bytes stay.
func (s *Store) backupSchema1() error {
	b, err := os.ReadFile(s.File())
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("state: read for backup: %w", err)
	}
	var head struct {
		Schema int `json:"schema"`
	}
	if json.Unmarshal(b, &head) != nil || (head.Schema != 0 && head.Schema != 1) {
		return nil
	}
	target := filepath.Join(s.Dir, schema1File)
	if _, err := os.Lstat(target); err == nil {
		return nil
	}
	tmp, err := os.CreateTemp(s.Dir, schema1File+TempMark+"*")
	if err != nil {
		return fmt.Errorf("state: backup %s: %w", schema1File, err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	_, werr := tmp.Write(b)
	if werr == nil {
		werr = tmp.Sync()
	}
	if cerr := tmp.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		return fmt.Errorf("state: backup %s: %w", schema1File, werr)
	}
	if err := os.Link(tmpName, target); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return nil
		}
		// A filesystem without hard links: create the target exclusively.
		if err := createOnce(target, b); err != nil {
			return fmt.Errorf("state: backup %s: %w", schema1File, err)
		}
	}
	return nil
}

// createOnce writes b to a new file at target. An existing target is kept and
// no error is returned, so the first bytes written under that name stay.
func createOnce(target string, b []byte) error {
	f, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if errors.Is(err, fs.ErrExist) {
		return nil
	}
	if err != nil {
		return err
	}
	_, werr := f.Write(b)
	if werr == nil {
		werr = f.Sync()
	}
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	return werr
}

// FileName maps a step id to a file name stem: "/" becomes "__", and
// attempt 2 and later add "__a<n>". Callers add the extension.
func FileName(step string, attempt int) string {
	name := strings.ReplaceAll(step, "/", "__")
	if attempt >= 2 {
		name += fmt.Sprintf("__a%d", attempt)
	}
	return name
}

// File is the path of the run's state.json.
func (s *Store) File() string { return filepath.Join(s.Dir, stateFile) }

// QuestionPath is questions/<id>.toml. It creates nothing.
func (s *Store) QuestionPath(id string) string {
	return filepath.Join(s.Dir, "questions", id+".toml")
}

// AnswerPath is answers/<step>.md for the given attempt, named as FileName
// does, so a re-emitted human step keeps its earlier answer. It creates nothing.
func (s *Store) AnswerPath(step string, attempt int) string {
	return filepath.Join(s.Dir, "answers", FileName(step, attempt)+".md")
}

// BriefPath is briefs/<step>.md for the given attempt.
func (s *Store) BriefPath(step string, attempt int) string {
	return filepath.Join(s.Dir, "briefs", FileName(step, attempt)+".md")
}

// ReportPath is reports/<step>.md for the given attempt.
func (s *Store) ReportPath(step string, attempt int) string {
	return filepath.Join(s.Dir, "reports", FileName(step, attempt)+".md")
}

// PackagePath is packages/<step>.md for the given attempt.
func (s *Store) PackagePath(step string, attempt int) string {
	return filepath.Join(s.Dir, "packages", FileName(step, attempt)+".md")
}

// DispatchPath is dispatch/<step> for the given attempt, named as FileName
// does. It creates nothing.
func (s *Store) DispatchPath(step string, attempt int) string {
	return filepath.Join(s.Dir, "dispatch", FileName(step, attempt))
}

// ProposedPlanPath is steps/<step>/plan.proposed.md for the given attempt:
// the plan a step proposes, in its S11.1 step directory. It creates nothing.
func (s *Store) ProposedPlanPath(step string, attempt int) string {
	return filepath.Join(s.Dir, "steps", FileName(step, attempt), "plan.proposed.md")
}

// PlanCopyPath is plans/plan-<n>.md.
func (s *Store) PlanCopyPath(n int) string {
	return filepath.Join(s.Dir, "plans", fmt.Sprintf("plan-%d.md", n))
}

// JobsDir is the job record and log directory.
func (s *Store) JobsDir() string {
	return filepath.Join(s.Dir, "jobs")
}

// RunOfJobsDir is the inverse of Open(root, runID).JobsDir(). It returns ok
// only when runID is valid and the layout round-trips to the cleaned jobsDir.
func RunOfJobsDir(jobsDir string) (root, runID string, ok bool) {
	if jobsDir == "" {
		return "", "", false
	}
	d := absOr(filepath.Clean(jobsDir))
	runID = filepath.Base(filepath.Dir(d))
	if !ValidRunID(runID) {
		return "", "", false
	}
	ws := filepath.Dir(filepath.Dir(filepath.Dir(d)))
	suffix := string(filepath.Separator) + workspace.Dir
	if !strings.HasSuffix(ws, suffix) {
		return "", "", false
	}
	root = strings.TrimSuffix(ws, suffix)
	if root == "" {
		root = string(filepath.Separator)
	}
	if Open(root, runID).JobsDir() != d {
		return "", "", false
	}
	return root, runID, true
}

func initMaps(rs *RunState) {
	if rs.Steps == nil {
		rs.Steps = map[string]*StepRecord{}
	}
	if rs.Items == nil {
		rs.Items = map[model.TaskID]*ItemState{}
	}
	if rs.Answers == nil {
		rs.Answers = map[string]string{}
	}
}

// ValidRunID accepts one path element that is not "." or "..".
func ValidRunID(id string) bool {
	return id != "" && id != "." && id != ".." && filepath.Base(id) == id && !strings.ContainsAny(id, `/\`)
}

func absOr(p string) string {
	if abs, err := filepath.Abs(p); err == nil {
		return abs
	}
	return p
}

// WriteFileAtomic writes data to dir/name with mode 0644; see WriteFileAtomicMode.
func WriteFileAtomic(dir, name string, data []byte) error {
	return WriteFileAtomicMode(dir, name, data, 0o644)
}

// TempMark is in the name of the temp files WriteFileAtomicMode leaves while
// it writes; readers skip them.
const TempMark = ".tmp-"

// WriteFileAtomicMode writes data to dir/name through a temp file in the same
// directory and a rename. The temp file gets perm before any data is written,
// so the content is never wider than perm. On Windows the rename is retried
// 3 times at 20 ms before the error is returned, because a reader may hold
// the file open.
func WriteFileAtomicMode(dir, name string, data []byte, perm os.FileMode) error {
	tmp, err := os.CreateTemp(dir, name+TempMark+"*")
	if err != nil {
		return fmt.Errorf("state: write %s: %w", name, err)
	}
	tmpName := tmp.Name()
	fail := func(err error) error {
		tmp.Close()
		os.Remove(tmpName)
		return fmt.Errorf("state: write %s: %w", name, err)
	}
	if err := tmp.Chmod(perm); err != nil {
		return fail(err)
	}
	if _, err := tmp.Write(data); err != nil {
		return fail(err)
	}
	if err := tmp.Sync(); err != nil {
		return fail(err)
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return fmt.Errorf("state: write %s: %w", name, err)
	}
	if err := renameReplace(tmpName, filepath.Join(dir, name)); err != nil {
		os.Remove(tmpName)
		return fmt.Errorf("state: write %s: %w", name, err)
	}
	// Best effort: persist the rename. Directories cannot be synced on every platform.
	if d, err := os.Open(dir); err == nil {
		d.Sync()
		d.Close()
	}
	return nil
}

// renameReplace renames from over to. Windows can refuse the rename while a
// reader has the target open, so it retries before it gives up.
func renameReplace(from, to string) error {
	err := os.Rename(from, to)
	if runtime.GOOS != "windows" {
		return err
	}
	for i := 0; i < 3 && err != nil; i++ {
		time.Sleep(20 * time.Millisecond)
		err = os.Rename(from, to)
	}
	return err
}
