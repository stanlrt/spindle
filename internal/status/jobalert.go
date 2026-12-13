package status

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/stanlrt/spindle/internal/config"
	"github.com/stanlrt/spindle/internal/flock"
	"github.com/stanlrt/spindle/internal/gitx"
	"github.com/stanlrt/spindle/internal/graph"
	"github.com/stanlrt/spindle/internal/jobs"
	"github.com/stanlrt/spindle/internal/state"
	"github.com/stanlrt/spindle/internal/workspace"
)

// patchLockWait bounds how long PatchJobAlert waits for the status lock, so
// a supervisor never blocks on a pass that writes the file.
const patchLockWait = 500 * time.Millisecond

// writeLockWait bounds how long Write waits for the status lock.
const writeLockWait = 2 * time.Second

// lockPath is the lock file that serializes every write of status.json.
func lockPath(root string) string { return workspace.StatusFile(root) + ".lock" }

// PatchJobAlert sets or clears the idle alert of run in status.json without
// a pass, changing only the alert key. It does nothing when the file is
// missing, belongs to another run or is not active. With a non-nil a it
// writes nothing when the alert already equals *a or is needs-you. With a
// nil a it clears the alert only when it is idle and names step. It returns
// an error when the status lock stays busy past 500 ms.
func PatchJobAlert(root, run, step string, a *Alert) error {
	if s, err := Read(root); err == nil && s == nil {
		return nil
	}
	unlock, err := flock.Lock(lockPath(root), patchLockWait)
	if err != nil {
		return fmt.Errorf("status: patch alert: %w", err)
	}
	defer unlock()
	s, err := Read(root)
	if err != nil {
		return err
	}
	if s == nil || s.Run != run || !s.Active {
		return nil
	}
	if a != nil {
		if s.Alert != nil && (*s.Alert == *a || s.Alert.Kind == alertNeeds) {
			return nil
		}
		c := *a
		s.Alert = &c
	} else {
		if s.Alert == nil || s.Alert.Kind != graph.AlertIdle || s.Alert.Step != step {
			return nil
		}
		s.Alert = nil
	}
	s.Updated = time.Now().UTC().Truncate(time.Second)
	return writeFile(root, *s)
}

// writeFile stores s atomically. The caller holds the status lock.
func writeFile(root string, s Snapshot) error {
	path := workspace.StatusFile(root)
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return fmt.Errorf("status: encode: %w", err)
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("status: create %s: %w", dir, err)
	}
	return state.WriteFileAtomic(dir, filepath.Base(path), append(b, '\n'))
}

// InstallJobAlerts sets jobs.IdleAfter and jobs.OnIdle, so a supervisor
// reports an idle job in status.json between passes. The job record stays
// the source of truth: the next pass derives the same alert from Job.Idle.
func InstallJobAlerts() {
	jobs.IdleAfter = idleAfter
	jobs.OnIdle = onIdle
}

// idleAfter is the quiet time after which job j counts as idle. Any error
// gives 0: the job is not watched.
func idleAfter(j *jobs.Job) time.Duration {
	repo, err := gitx.Open(j.Dir)
	if err != nil {
		return 0
	}
	cfg, _, err := config.Load(repo.Root)
	if err != nil || cfg == nil {
		return 0
	}
	return time.Duration(cfg.Deadlines.IdleMinutes) * time.Minute
}

// onIdle patches the run's alert for job j: an idle alert while j.Idle is
// set, a clear when it is nil. Jobs outside a run raise nothing.
func onIdle(j *jobs.Job) {
	root, runID, ok := state.RunOfJobsDir(filepath.Dir(j.Log))
	if !ok {
		return
	}
	step := j.Step
	if step == "" {
		step = "job-" + j.ID
	}
	var a *Alert
	if j.Idle != nil {
		a = &Alert{Kind: graph.AlertIdle, Step: step, Reason: graph.IdleReason(*j)}
	}
	if err := PatchJobAlert(root, runID, step, a); err != nil {
		logAlertError(j.Log, err)
	}
}

// logAlertError appends the error to the job log. A missing log is skipped.
func logAlertError(log string, err error) {
	f, openErr := os.OpenFile(log, os.O_APPEND|os.O_WRONLY, 0)
	if openErr != nil {
		return
	}
	defer f.Close()
	fmt.Fprintf(f, "spindle: idle alert: %v\n", err)
}
