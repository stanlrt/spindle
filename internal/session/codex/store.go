package codex

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/stanlrt/spindle/internal/atomicfile"
	"github.com/stanlrt/spindle/internal/gitx"
	"github.com/stanlrt/spindle/internal/jobs"
	"github.com/stanlrt/spindle/internal/session"
)

const sessionRecordVersion = 1

// sessionRecord persists per-session metadata under
// <git-common-dir>/spindle/codex/<worktree-hash>/sessions/<id>.json so Find,
// Observe, Stop and Send work across process restarts and keep Launch options
// for resume outside the agent-writable worktree.
type sessionRecord struct {
	Version    int               `json:"version"`
	ID         string            `json:"id"`
	JobID      string            `json:"job_id"`
	Dir        string            `json:"dir"`
	Name       string            `json:"name,omitempty"`
	Model      string            `json:"model,omitempty"`
	Permission string            `json:"permission,omitempty"`
	Env        map[string]string `json:"env,omitempty"`
}

func jobsDirOf(stateDir string) string {
	return filepath.Join(stateDir, "jobs")
}

func sessionsDirOf(stateDir string) string {
	return filepath.Join(stateDir, "sessions")
}

// stateDirFor resolves the trusted control-plane directory for workDir:
// <git-common-dir>/spindle/codex/<sha256(workDir)[:16]>.
//
// It returns ok=false (with err=nil) when workDir does not exist or is not
// inside a git repository, so read-only calls (Find, Observe, Stop) treat
// non-git folders as having no sessions while respecting ctx cancellation.
func stateDirFor(ctx context.Context, workDir string) (dir string, ok bool, err error) {
	if err := ctx.Err(); err != nil {
		return "", false, err
	}
	if workDir == "" {
		return "", false, nil
	}
	info, statErr := os.Stat(workDir)
	if errors.Is(statErr, fs.ErrNotExist) || (statErr == nil && !info.IsDir()) {
		return "", false, nil
	}
	if statErr != nil {
		return "", false, fmt.Errorf("codex: stat %s: %w", workDir, statErr)
	}
	common, gitErr := (&gitx.Repo{Root: workDir}).Git(ctx, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if gitErr != nil {
		if ctx.Err() != nil {
			return "", false, ctx.Err()
		}
		if strings.Contains(gitErr.Error(), "not a git repository") {
			return "", false, nil
		}
		return "", false, fmt.Errorf("codex: find git common dir for %s: %w", workDir, gitErr)
	}
	common = filepath.FromSlash(strings.TrimSpace(common))
	if common == "" {
		return "", false, fmt.Errorf("codex: empty git common dir for %s", workDir)
	}
	sum := sha256.Sum256([]byte(workDir))
	hash := hex.EncodeToString(sum[:16])
	return filepath.Join(common, "spindle", Name, hash), true, nil
}

// ensureStateDirs creates the trusted 0o700 directory hierarchy under
// <git-common-dir>/spindle/codex/<hash>/.
func ensureStateDirs(ctx context.Context, workDir string) (stateDir, jDir, sDir string, err error) {
	stateDir, ok, err := stateDirFor(ctx, workDir)
	if err != nil {
		return "", "", "", err
	}
	if !ok {
		return "", "", "", fmt.Errorf("codex: %s is not inside a git repository; trusted session state requires a git repository", workDir)
	}
	codexRoot := filepath.Dir(stateDir)
	jDir = jobsDirOf(stateDir)
	sDir = sessionsDirOf(stateDir)
	if err := os.MkdirAll(filepath.Dir(codexRoot), 0o755); err != nil {
		return "", "", "", fmt.Errorf("codex: create spindle dir: %w", err)
	}
	for _, d := range []string{codexRoot, stateDir, jDir, sDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return "", "", "", fmt.Errorf("codex: create %s: %w", d, err)
		}
		if err := os.Chmod(d, 0o700); err != nil {
			return "", "", "", fmt.Errorf("codex: chmod %s: %w", d, err)
		}
	}
	return stateDir, jDir, sDir, nil
}

// validSessionID reports whether id is a safe, non-empty session identifier:
// 1-128 ASCII characters starting with [A-Za-z0-9] followed by [A-Za-z0-9_-].
// Disallowing leading '-' prevents CLI flag injection; disallowing '.'
// prevents path traversal and atomicfile.TempMark (".tmp-") collisions.
func validSessionID(id string) bool {
	if id == "" || len(id) > 128 {
		return false
	}
	first := id[0]
	if !((first >= 'a' && first <= 'z') || (first >= 'A' && first <= 'Z') || (first >= '0' && first <= '9')) {
		return false
	}
	for i := 1; i < len(id); i++ {
		c := id[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

// jobLogPath verifies that job.Log points strictly to <jDir>/<job.ID>.log,
// guarding against tampered job records referencing arbitrary files.
func jobLogPath(jDir string, job jobs.Job) (string, error) {
	want := filepath.Clean(filepath.Join(jDir, job.ID+".log"))
	got := filepath.Clean(job.Log)
	if got != want {
		return "", fmt.Errorf("codex: job %s log path %q escapes %s", job.ID, job.Log, jDir)
	}
	return got, nil
}

func writeSession(sDir string, rec sessionRecord) error {
	if !validSessionID(rec.ID) {
		return fmt.Errorf("codex: invalid session id %q", rec.ID)
	}
	data, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return fmt.Errorf("codex: encode session %s: %w", rec.ID, err)
	}
	return atomicfile.Write(sDir, rec.ID+".json", append(data, '\n'), 0o600)
}

func readSession(sDir, id string) (sessionRecord, bool, error) {
	path := filepath.Join(sDir, id+".json")
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return sessionRecord{}, false, nil
	}
	if err != nil {
		return sessionRecord{}, false, fmt.Errorf("codex: read session %s: %w", id, err)
	}
	var rec sessionRecord
	if err := json.Unmarshal(data, &rec); err != nil {
		return sessionRecord{}, false, fmt.Errorf("codex: parse session %s: %w", id, err)
	}
	if rec.ID != id || rec.JobID == "" {
		return sessionRecord{}, false, fmt.Errorf("codex: session record %s is incomplete", id)
	}
	return rec, true, nil
}

// listSessions reads every session record in sDir. A missing directory yields
// an empty map; any corrupt or unreadable record returns an error.
func listSessions(sDir string) (map[string]sessionRecord, error) {
	entries, err := os.ReadDir(sDir)
	if errors.Is(err, fs.ErrNotExist) {
		return map[string]sessionRecord{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("codex: read sessions dir: %w", err)
	}
	out := make(map[string]sessionRecord, len(entries))
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || strings.Contains(name, atomicfile.TempMark) || !strings.HasSuffix(name, ".json") {
			continue
		}
		id := strings.TrimSuffix(name, ".json")
		if !validSessionID(id) {
			return nil, fmt.Errorf("codex: unexpected session file %q", name)
		}
		rec, ok, err := readSession(sDir, id)
		if err != nil {
			return nil, err
		}
		if ok {
			out[id] = rec
		}
	}
	return out, nil
}

// dirState is a consistent snapshot of one directory's codex jobs and sessions.
type dirState struct {
	stateDir string
	jDir     string
	sessions map[string]sessionRecord // sessionID -> record
	jobByID  map[string]jobs.Job      // jobID -> job
	jobsList []jobs.Job               // oldest first, as jobs.List returns them
	byJobID  map[string]string        // jobID -> sessionID
}

func loadDirState(stateDir string) (*dirState, error) {
	jDir := jobsDirOf(stateDir)
	st := &dirState{
		stateDir: stateDir,
		jDir:     jDir,
		sessions: map[string]sessionRecord{},
		jobByID:  map[string]jobs.Job{},
		byJobID:  map[string]string{},
	}
	if _, err := os.Stat(stateDir); errors.Is(err, fs.ErrNotExist) {
		return st, nil
	} else if err != nil {
		return nil, fmt.Errorf("codex: stat %s: %w", stateDir, err)
	}

	jList, err := jobs.List(jDir)
	if err != nil {
		return nil, fmt.Errorf("codex: list jobs: %w", err)
	}
	sessions, err := listSessions(sessionsDirOf(stateDir))
	if err != nil {
		return nil, err
	}
	st.sessions = sessions
	st.jobsList = jList
	for _, j := range jList {
		st.jobByID[j.ID] = j
	}
	for id, rec := range sessions {
		st.byJobID[rec.JobID] = id
	}
	return st, nil
}

// hasAnyJobForSession checks whether any job in stateDir belongs to id (used
// to distinguish a crash-recovered session lacking metadata from an unknown id).
func hasAnyJobForSession(stateDir, workDir, id string) (bool, error) {
	st, err := loadDirState(stateDir)
	if err != nil {
		return false, err
	}
	wantStep := resumeStep(id)
	for _, job := range st.jobsList {
		if !sameDir(job.Dir, workDir) {
			continue
		}
		if owner, ok := st.byJobID[job.ID]; ok && owner != id {
			continue
		}
		if job.Step == wantStep {
			return true, nil
		}
		tid, err := threadIDFromJob(st.jDir, job)
		if err != nil {
			return false, err
		}
		if tid == id {
			return true, nil
		}
	}
	return false, nil
}

// sessionHasLiveJob checks whether session id has any currently alive job
// (its recorded JobID, an in-flight resume job, or a crash-recovered live job).
// Historical dead jobs are never opened.
func sessionHasLiveJob(stateDir, workDir, id, recordedJobID string) (bool, error) {
	st, err := loadDirState(stateDir)
	if err != nil {
		return false, err
	}
	if recordedJobID != "" {
		job, ok := st.jobByID[recordedJobID]
		if !ok {
			return false, fmt.Errorf("codex: session %s references missing job %s", id, recordedJobID)
		}
		if jobs.Alive(job) {
			return true, nil
		}
	}
	wantStep := resumeStep(id)
	for _, job := range st.jobsList {
		if !jobs.Alive(job) || !sameDir(job.Dir, workDir) {
			continue
		}
		if job.ID == recordedJobID {
			continue
		}
		if owner, ok := st.byJobID[job.ID]; ok && owner != id {
			continue
		}
		if job.Step == wantStep {
			return true, nil
		}
		tid, err := threadIDFromJob(st.jDir, job)
		if err != nil {
			return false, err
		}
		if tid == id {
			return true, nil
		}
	}
	return false, nil
}

// liveJobsForSession returns every currently live job belonging to session id
// in stateDir. Historical dead jobs are skipped without reading their logs.
func liveJobsForSession(stateDir, workDir, id string) ([]jobs.Job, error) {
	st, err := loadDirState(stateDir)
	if err != nil {
		return nil, err
	}
	var out []jobs.Job
	seen := map[string]bool{}
	if rec, ok := st.sessions[id]; ok {
		job, ok := st.jobByID[rec.JobID]
		if !ok {
			return nil, fmt.Errorf("codex: session %s references missing job %s", id, rec.JobID)
		}
		if jobs.Alive(job) {
			out = append(out, job)
			seen[job.ID] = true
		}
	}
	wantStep := resumeStep(id)
	for _, job := range st.jobsList {
		if seen[job.ID] || !jobs.Alive(job) || !sameDir(job.Dir, workDir) {
			continue
		}
		if owner, ok := st.byJobID[job.ID]; ok && owner != id {
			continue
		}
		if job.Step == wantStep {
			out = append(out, job)
			seen[job.ID] = true
			continue
		}
		tid, err := threadIDFromJob(st.jDir, job)
		if err != nil {
			return nil, err
		}
		if tid == id {
			out = append(out, job)
			seen[job.ID] = true
		}
	}
	return out, nil
}

func threadIDFromJob(jDir string, job jobs.Job) (string, error) {
	logPath, err := jobLogPath(jDir, job)
	if err != nil {
		return "", err
	}
	tid, err := readThreadIDFromLog(logPath, !jobs.Alive(job))
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("codex: read log of job %s: %w", job.ID, err)
	}
	return tid, nil
}

// Find implements session.Harness. It lists every live supervised Codex
// session running in dir (whichever path/symlink spells dir), without creating
// any files.
func (h *harness) Find(ctx context.Context, dir string) ([]session.Ref, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if dir == "" {
		return nil, errors.New("codex: working directory is empty")
	}
	workDir := resolve(dir)
	stateDir, ok, err := stateDirFor(ctx, workDir)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, nil
	}
	st, err := loadDirState(stateDir)
	if err != nil {
		return nil, err
	}
	var refs []session.Ref
	for _, job := range st.jobsList {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !sameDir(job.Dir, workDir) || !jobs.Alive(job) {
			continue
		}
		id, ok := st.byJobID[job.ID]
		if !ok {
			// Crash recovery: caller may have died after thread.started and
			// before writing sessions/<id>.json.
			var err error
			id, err = threadIDFromJob(st.jDir, job)
			if err != nil {
				return nil, err
			}
			if id == "" {
				continue
			}
		}
		r := session.Ref{Harness: Name, ID: id, Dir: dir}
		if !slices.Contains(refs, r) {
			refs = append(refs, r)
		}
	}
	return refs, nil
}

// Observe implements session.Harness. Corrupt records or an exit-0 log with
// corrupt/incomplete JSONL return an error rather than reporting a clean end.
func (h *harness) Observe(ctx context.Context, refs []session.Ref) (map[session.Ref]session.Observation, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	out := make(map[session.Ref]session.Observation, len(refs))
	if len(refs) == 0 {
		return out, nil
	}

	type cached struct {
		st *dirState
		ok bool
	}
	cache := map[string]cached{}
	stateFor := func(workDir string) (*dirState, bool, error) {
		if c, hit := cache[workDir]; hit {
			return c.st, c.ok, nil
		}
		stateDir, ok, err := stateDirFor(ctx, workDir)
		if err != nil {
			return nil, false, err
		}
		if !ok {
			cache[workDir] = cached{}
			return nil, false, nil
		}
		st, err := loadDirState(stateDir)
		if err != nil {
			return nil, false, err
		}
		cache[workDir] = cached{st: st, ok: true}
		return st, true, nil
	}

	for _, r := range refs {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if (r.Harness != "" && r.Harness != Name) || !validSessionID(r.ID) || r.Dir == "" {
			out[r] = session.Observation{State: session.Missing}
			continue
		}
		workDir := resolve(r.Dir)
		st, ok, err := stateFor(workDir)
		if err != nil {
			return nil, err
		}
		if !ok {
			out[r] = session.Observation{State: session.Missing}
			continue
		}
		job, found, err := latestJobForSession(st, workDir, r.ID)
		if err != nil {
			return nil, err
		}
		if !found {
			out[r] = session.Observation{State: session.Missing}
			continue
		}
		obs, err := observeJob(st.jDir, job)
		if err != nil {
			return nil, fmt.Errorf("codex: observe session %s: %w", r.ID, err)
		}
		out[r] = obs
	}
	return out, nil
}

// latestJobForSession finds the newest job for session id, preferring any
// newer live/recovered job over a stale session record without re-reading
// older dead historical logs.
func latestJobForSession(st *dirState, workDir, id string) (jobs.Job, bool, error) {
	var best jobs.Job
	found := false
	if rec, ok := st.sessions[id]; ok {
		j, ok := st.jobByID[rec.JobID]
		if !ok {
			return jobs.Job{}, false, fmt.Errorf("codex: session %s references missing job %s", id, rec.JobID)
		}
		best, found = j, true
	}
	// Jobs in st.jobsList are ordered oldest-first; only inspect jobs that are
	// alive or strictly newer than best.
	for _, j := range st.jobsList {
		if !sameDir(j.Dir, workDir) {
			continue
		}
		if found && j.ID == best.ID {
			continue
		}
		if owner, ok := st.byJobID[j.ID]; ok && owner != id {
			continue
		}
		if found && !jobs.Alive(j) && !jobNewer(j, best) {
			continue
		}
		tid, err := threadIDFromJob(st.jDir, j)
		if err != nil {
			return jobs.Job{}, false, err
		}
		if tid == id {
			if !found || jobs.Alive(j) || jobNewer(j, best) {
				best, found = j, true
			}
		}
	}
	return best, found, nil
}

func jobNewer(a, b jobs.Job) bool {
	if !a.Started.Equal(b.Started) {
		return a.Started.After(b.Started)
	}
	return a.ID > b.ID
}

// observeJob turns a supervised Codex job and its JSONL event stream into a
// session.Observation.
//
// Invariant: no unreadable/corrupt stream or exit-0 stream missing
// `turn.completed` is ever reported as a clean end.
func observeJob(jDir string, job jobs.Job) (session.Observation, error) {
	if jobs.Alive(job) {
		return session.Observation{State: session.Working}, nil
	}
	if job.Stopped {
		return session.Observation{State: session.Ended, Detail: "stopped"}, nil
	}
	if job.Ended == nil {
		return session.Observation{State: session.Ended, Detail: "lost"}, nil
	}
	if job.OOMKilled {
		return session.Observation{State: session.Ended, Detail: "oom killed"}, nil
	}

	logPath, err := jobLogPath(jDir, job)
	if err != nil {
		return session.Observation{}, err
	}
	s, err := parseLogFile(logPath, true)
	if err != nil {
		return session.Observation{}, fmt.Errorf("read event stream %s: %w", logPath, err)
	}

	exitCode := -1
	if job.ExitCode != nil {
		exitCode = *job.ExitCode
	}

	if exitCode == 0 {
		if s.corruptErr != nil {
			return session.Observation{}, fmt.Errorf("codex exited 0 with corrupt JSONL at line %d: %w", s.corruptLine, s.corruptErr)
		}
		if s.hasTurnFailed {
			return session.Observation{State: session.Ended, Detail: turnFailedDetail(s)}, nil
		}
		if !s.hasTurnCompleted {
			return session.Observation{}, errors.New("codex exited 0 without emitting turn.completed; event format may have changed")
		}
		return session.Observation{State: session.Ended, Detail: "completed"}, nil
	}

	// Non-zero exit (failure, signal, or crash). The OS process has exited;
	// report Ended with an honest failure/interruption detail.
	if s.hasTurnFailed {
		return session.Observation{State: session.Ended, Detail: turnFailedDetail(s)}, nil
	}
	if s.hasTurnCompleted {
		return session.Observation{State: session.Ended, Detail: fmt.Sprintf("exited %d after turn.completed", exitCode)}, nil
	}
	detail := fmt.Sprintf("exited %d without turn.completed", exitCode)
	if s.topErrorMsg != "" {
		detail += ": " + s.topErrorMsg
	} else if s.corruptErr != nil {
		detail += fmt.Sprintf(" (stream truncated at line %d)", s.corruptLine)
	}
	return session.Observation{State: session.Ended, Detail: detail}, nil
}

func turnFailedDetail(s streamSummary) string {
	if s.turnFailMsg != "" {
		return "turn failed: " + s.turnFailMsg
	}
	if s.topErrorMsg != "" {
		return "turn failed: " + s.topErrorMsg
	}
	return "turn failed"
}

// sameDir reports whether two paths refer to the same directory on disk.
func sameDir(a, b string) bool {
	infoA, errA := os.Stat(a)
	infoB, errB := os.Stat(b)
	if errA != nil || errB != nil {
		return filepath.Clean(a) == filepath.Clean(b)
	}
	return os.SameFile(infoA, infoB)
}

func resolve(dir string) string {
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		return real
	}
	return filepath.Clean(dir)
}
