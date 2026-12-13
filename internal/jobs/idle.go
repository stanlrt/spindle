package jobs

import (
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
)

// IdleState marks a job whose processes have been quiet: no CPU time, no
// output and no process started or ended since Since. WaitsOn names what
// they wait on (see WaitsOn).
type IdleState struct {
	Since   time.Time `json:"since"`
	WaitsOn string    `json:"waits_on"`
}

// IdleAfter, when non-nil, gives the quiet time after which the supervisor
// marks job j idle. It is called once, when the child has started; nil, a
// non-positive result or a panic means the job is not watched. Nil by
// default.
var IdleAfter func(j *Job) time.Duration

// OnIdle, when non-nil, is called with a copy of the job record after its
// Idle field is set or cleared: on every sample while Idle is set, and once
// when it is cleared (Idle nil). A panic in it is recovered. At most one
// call per job runs at a time: a sample skips its call while the last one
// still runs, and the clear call waits for it (up to hookWait, then runs
// after it), so a "set" call never ends after the clear. Nil by default.
var OnIdle func(j *Job)

// idleSampleEvery is how often the idle watch samples the job's processes.
var idleSampleEvery = 30 * time.Second

// idleKey is what the idle watch compares between samples: any change means
// the job is active.
type idleKey struct {
	ticks   uint64
	logSize int64
	pids    string
}

// startIdleWatch watches the processes below the supervisor self and the log
// at logPath, and records Idle in the record of job id when they stay quiet
// for IdleAfter. It only reads and records: it never signals a process. stop
// ends and joins the watch and clears an Idle the record still carries.
func startIdleWatch(jobsDir, id string, self int, logPath string) (stop func()) {
	job, err := Get(jobsDir, id)
	if err != nil {
		return func() {}
	}
	after := idleAfterOf(&job)
	if after <= 0 {
		return func() {}
	}
	w := &idleWatch{jobsDir: jobsDir, id: id, hook: OnIdle}
	every := idleSampleEvery
	quit := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		t := time.NewTicker(every)
		defer t.Stop()
		var key idleKey
		var quietStart time.Time
		seen, idle := false, false
		// sample reports false when the watch cannot go on (no CPU times).
		sample := func() bool {
			procs, err := listBelow(self)
			if err != nil {
				return true
			}
			pids := make([]int, 0, len(procs))
			for _, p := range procs {
				pids = append(pids, p.PID)
			}
			slices.Sort(pids)
			ticks, ok := treeCPUTicks(pids)
			if !ok {
				return false
			}
			k := idleKey{ticks: ticks, logSize: fileSize(logPath), pids: joinPIDs(pids)}
			now := time.Now()
			if !seen || k != key {
				key, quietStart, seen = k, now, true
				if idle {
					w.clear()
					idle = false
				}
				return true
			}
			if !idle && now.Sub(quietStart) >= after {
				idle = w.markIdle(quietStart, idleWaitsOn(pids, &job))
			}
			if idle {
				w.fireIdle()
			}
			return true
		}
		if !sample() {
			return
		}
		for {
			select {
			case <-quit:
				return
			case <-t.C:
				if !sample() {
					return
				}
			}
		}
	}()
	return func() {
		close(quit)
		<-done
		w.clear()
	}
}

// idleWatch is the state of one job's idle watch that the OnIdle calls
// share. Only the watch goroutine uses it, and stop after joining it.
type idleWatch struct {
	jobsDir, id string
	hook        func(*Job)
	// inflight is closed when the last OnIdle call returns; nil before the
	// first call.
	inflight <-chan struct{}
}

// busy reports whether the last OnIdle call still runs.
func (w *idleWatch) busy() bool {
	if w.inflight == nil {
		return false
	}
	select {
	case <-w.inflight:
		return false
	default:
		return true
	}
}

// markIdle records Idle in the job record: quiet since since, waiting on
// waitsOn. It reports whether the record was written.
func (w *idleWatch) markIdle(since time.Time, waitsOn string) bool {
	st := &IdleState{Since: since, WaitsOn: waitsOn}
	return update(w.jobsDir, w.id, func(j *Job) { j.Idle = st }) == nil
}

// fireIdle calls the hook with a copy of the record, unless no hook is set
// or the last call still runs.
func (w *idleWatch) fireIdle() {
	if w.hook == nil || w.busy() {
		return
	}
	if j, err := Get(w.jobsDir, w.id); err == nil && j.Idle != nil {
		w.inflight = callHookAsync("OnIdle", w.hook, j)
	}
}

// clear removes Idle from the record, if set, and then calls the hook once
// with a copy of the cleared record. It first waits up to hookWait for a
// running call; a call still running then gets the clear call queued after
// it, so the clear is always the last call. It waits up to hookWait for
// the clear call too.
func (w *idleWatch) clear() {
	if j, err := Get(w.jobsDir, w.id); err != nil || j.Idle == nil {
		return
	}
	var cleared Job
	was := false
	err := update(w.jobsDir, w.id, func(j *Job) {
		if j.Idle != nil {
			j.Idle = nil
			was = true
			cleared = *j
		}
	})
	if err != nil || !was || w.hook == nil {
		return
	}
	if prev := w.inflight; w.busy() {
		select {
		case <-prev:
		case <-time.After(hookWait):
		}
	}
	if !w.busy() {
		w.inflight = callHookAsync("OnIdle", w.hook, cleared)
	} else {
		prev, done := w.inflight, make(chan struct{})
		hook := w.hook
		go func() {
			defer close(done)
			<-prev
			<-callHookAsync("OnIdle", hook, cleared)
		}()
		w.inflight = done
	}
	select {
	case <-w.inflight:
	case <-time.After(hookWait):
	}
}

// idleAfterOf calls IdleAfter, recovering a panic as 0 (no watch).
func idleAfterOf(job *Job) (d time.Duration) {
	if IdleAfter == nil {
		return 0
	}
	defer func() {
		if r := recover(); r != nil {
			fmt.Fprintf(hookLog, "spindle: IdleAfter panicked for %s: %v\n", job.ID, r)
			d = 0
		}
	}()
	return IdleAfter(job)
}

// fileSize returns the size of path, or -1 when it cannot be read.
func fileSize(path string) int64 {
	fi, err := os.Stat(path)
	if err != nil {
		return -1
	}
	return fi.Size()
}

func joinPIDs(pids []int) string {
	parts := make([]string, len(pids))
	for i, p := range pids {
		parts[i] = strconv.Itoa(p)
	}
	return strings.Join(parts, ",")
}

// idleWaitsOn is WaitsOn(pids) plus a note naming the exclusive locks the
// job holds.
func idleWaitsOn(pids []int, job *Job) string {
	w := WaitsOn(pids)
	if len(job.Exclusive) == 0 {
		return w
	}
	quoted := make([]string, len(job.Exclusive))
	for i, n := range job.Exclusive {
		quoted[i] = strconv.Quote(n)
	}
	note := "holds exclusive " + strings.Join(quoted, ", ")
	if w == "" {
		return note
	}
	return w + "; " + note
}
