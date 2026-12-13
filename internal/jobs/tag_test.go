//go:build unix

package jobs

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/flock"
	"github.com/stanlrt/spindle/internal/workspace"
)

// proc is a process this test started: it is signalled by its recorded pid
// only, and the cleanup checks that none remains.
type proc struct {
	pid   int
	start string
	exe   string
	done  chan struct{}
}

var sleepSeq int

// uniqueSleep returns a sleep duration argument no other process uses.
// It is short (30 s), so a leak can never outlive a session.
func uniqueSleep() string {
	sleepSeq++
	return fmt.Sprintf("30.%d%03d", os.Getpid(), sleepSeq)
}

// spawned records every process spawn started; TestMain fails when one is
// still alive after the tests.
var (
	spawnedMu sync.Mutex
	spawned   []*proc
)

// leakedSpawns kills (by recorded pid and group, start token checked) and
// returns the pids of recorded test processes that are still alive.
func leakedSpawns() []int {
	spawnedMu.Lock()
	defer spawnedMu.Unlock()
	var leaked []int
	for _, p := range spawned {
		if p.alive() {
			leaked = append(leaked, p.pid)
			p.killGroup()
		}
	}
	return leaked
}

// killGroup kills the process group the test created for p, only while p's
// pid still has its recorded start token.
func (p *proc) killGroup() {
	if p.pid > 1 && procStart(p.pid) == p.start {
		syscall.Kill(-p.pid, syscall.SIGKILL)
	}
}

// reapJobProcs kills, by recorded pid and start token, every process tagged
// with job id (leftovers that escaped the job's own group, such as setsid
// children). It is a cleanup, so it works even when the test failed early.
// A job id is millisecond-derived and other worktrees reuse it, so the match
// needs the run token as well.
func reapJobProcs(t *testing.T, run, id string) {
	t.Helper()
	procs, _ := procLister()
	for _, p := range procs {
		if p.Job == id && p.Run == run && p.PID > 1 && procStart(p.PID) == p.Start {
			syscall.Kill(p.PID, syscall.SIGKILL)
			if !waitPIDGone(p.PID, 5*time.Second) {
				t.Errorf("tagged process %d of %s remains", p.PID, id)
			}
		}
	}
}

// spawn starts argv with extra environment and registers a cleanup that kills
// the recorded pid and fails when it outlives the test.
func spawn(t *testing.T, env []string, argv ...string) *proc {
	t.Helper()
	cmd := exec.Command(argv[0], argv[1:]...)
	// The tag variables a surrounding spindle job exports are dropped, so a
	// process spawned without tags is untagged whatever runs the tests.
	var base []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "SPINDLE_RUN=") && !strings.HasPrefix(kv, "SPINDLE_STEP=") && !strings.HasPrefix(kv, "SPINDLE_JOB=") && !strings.HasPrefix(kv, "SPINDLE_OWNER=") {
			base = append(base, kv)
		}
	}
	cmd.Env = append(base, env...)
	// Own process group, so cleanup kills the child and its descendants.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	p := &proc{pid: cmd.Process.Pid, done: make(chan struct{})}
	spawnedMu.Lock()
	spawned = append(spawned, p)
	spawnedMu.Unlock()
	p.start = procStart(p.pid)
	if exe, err := os.Readlink("/proc/" + strconv.Itoa(p.pid) + "/exe"); err == nil {
		p.exe = exe
	} else if path, err := exec.LookPath(argv[0]); err == nil {
		p.exe, _ = filepath.EvalSymlinks(path)
	}
	go func() { cmd.Wait(); close(p.done) }()
	t.Cleanup(func() {
		select {
		case <-p.done:
		default:
			p.killGroup()
			cmd.Process.Kill()
		}
		select {
		case <-p.done:
		case <-time.After(5 * time.Second):
			t.Errorf("process %d outlived the test", p.pid)
		}
	})
	return p
}

// stop kills the recorded pid and waits for it.
func (p *proc) stop() {
	if procStart(p.pid) == p.start {
		syscall.Kill(p.pid, syscall.SIGKILL)
	}
	<-p.done
}

func (p *proc) alive() bool { return PIDAlive(p.pid, p.start) }

func (p *proc) ref() ProcRef { return ProcRef{PID: p.pid, Start: p.start} }

func tags(run, step, job, owner string) []string {
	return []string{"SPINDLE_RUN=" + run, "SPINDLE_STEP=" + step, "SPINDLE_JOB=" + job, "SPINDLE_OWNER=" + owner}
}

func uniqueRun(t *testing.T) string {
	return fmt.Sprintf("t-%d-%d", os.Getpid(), time.Now().UnixNano())
}

// endedJob writes an ended job record.
func endedJob(t *testing.T, dir, id, run, step string, started time.Time, leftovers ...ProcRef) Job {
	t.Helper()
	ended := started.Add(time.Second)
	code := 0
	j := Job{ID: id, Run: run, Step: step, Started: started, Ended: &ended, ExitCode: &code, Leftovers: leftovers, Log: filepath.Join(dir, id+".log")}
	writeJob(t, dir, j)
	return j
}

// aliveJob writes a record of a running job whose supervisor is a sleep
// process of this test.
func aliveJob(t *testing.T, dir, id, run, step string) (Job, *proc) {
	t.Helper()
	sup := spawn(t, nil, "sleep", uniqueSleep())
	j := Job{ID: id, Run: run, Step: step, Started: time.Now(), SupervisorPID: sup.pid, SupervisorStart: sup.start, Log: filepath.Join(dir, id+".log")}
	writeJob(t, dir, j)
	return j, sup
}

func gone(p *proc) bool { return waitUntil(5*time.Second, func() bool { return !p.alive() }) }

func TestRunToken(t *testing.T) {
	a, b := t.TempDir(), t.TempDir()
	if RunToken(a, "r1") == RunToken(b, "r1") {
		t.Error("two roots with one run id share a token")
	}
	if tok := RunToken(a, "r1"); !strings.HasPrefix(tok, "run-r1-") || len(tok) != len("run-r1-")+12 {
		t.Errorf("token = %q", tok)
	}
	if !strings.HasPrefix(RunToken(a, ""), "scratch-") {
		t.Errorf("scratch token = %q", RunToken(a, ""))
	}
	if RunToken(a, "scratch") == RunToken(a, "") {
		t.Error("run id scratch equals the scratch token")
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(a, link); err != nil {
		t.Fatal(err)
	}
	if RunToken(link, "r1") != RunToken(a, "r1") {
		t.Error("symlinked root gives a different token")
	}
}

func TestTagEnvReplacesInherited(t *testing.T) {
	env := tagEnv([]string{"A=1", "SPINDLE_RUN=old", "SPINDLE_JOB=oldj", "SPINDLE_STEP=olds", "SPINDLE_OWNER=1:x"},
		Job{ID: "jn", Run: "r", Step: ""})
	got := strings.Join(env, "|")
	if got != "A=1|SPINDLE_RUN=r|SPINDLE_STEP=|SPINDLE_JOB=jn" {
		t.Errorf("env = %q (stale owner must be dropped when the job has none)", got)
	}
}

func TestParseProcArgs2(t *testing.T) {
	var b bytes.Buffer
	b.Write([]byte{2, 0, 0, 0}) // little-endian argc on the test hosts
	if nativeBig() {
		b.Reset()
		b.Write([]byte{0, 0, 0, 2})
	}
	b.WriteString("/bin/sleep\x00\x00\x00sleep\x0030\x00SPINDLE_RUN=r\x00A=b\x00\x00")
	exe, argv, env := parseProcArgs2(b.Bytes())
	if exe != "/bin/sleep" || !slices.Equal(argv, []string{"sleep", "30"}) || !slices.Equal(env, []string{"SPINDLE_RUN=r", "A=b"}) {
		t.Errorf("got %q %q %q", exe, argv, env)
	}
	var p TagProc
	applyEnv(&p, env)
	if p.Run != "r" {
		t.Errorf("run tag = %q", p.Run)
	}
}

func nativeBig() bool {
	return binary.NativeEndian.Uint16([]byte{0, 1}) == 1
}

func TestStartTagsSupervisorAndChild(t *testing.T) {
	dir := newJobsDir(t)
	t.Setenv("SPINDLE_RUN", "old")
	t.Setenv("SPINDLE_JOB", "oldjob")
	out := filepath.Join(t.TempDir(), "env")
	old := SupervisorCommand
	SupervisorCommand = func(jobsDir, id string) (*exec.Cmd, error) {
		return exec.Command("sh", "-c", "env > "+out), nil
	}
	t.Cleanup(func() { SupervisorCommand = old })
	job, err := Start(dir, "run-x", "stepA", []string{"true"}, dir, "tree", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "supervisor env file", func() bool { b, _ := os.ReadFile(out); return bytes.Contains(b, []byte("SPINDLE_JOB=")) })
	b, _ := os.ReadFile(out)
	for _, want := range []string{"SPINDLE_RUN=run-x", "SPINDLE_STEP=stepA", "SPINDLE_JOB=" + job.ID} {
		if !bytes.Contains(b, []byte(want+"\n")) {
			t.Errorf("supervisor env lacks %q:\n%s", want, b)
		}
	}
	if bytes.Contains(b, []byte("SPINDLE_RUN=old")) || bytes.Contains(b, []byte("oldjob")) {
		t.Errorf("inherited tags survived:\n%s", b)
	}
}

func TestChildEnvCarriesTags(t *testing.T) {
	dir := newJobsDir(t)
	t.Setenv("SPINDLE_RUN", "old")
	job := startJob(t, dir, time.Minute, "sh", "-c", `echo "$SPINDLE_RUN|$SPINDLE_STEP|$SPINDLE_JOB"`)
	ended := waitEnded(t, dir, job.ID)
	b, _ := os.ReadFile(ended.Log)
	if want := "run-x|step|" + job.ID + "\n"; string(b) != want {
		t.Errorf("child saw %q, want %q", b, want)
	}
	if ended.Owner != job.Owner || ended.Run != "run-x" {
		t.Errorf("record owner/run = %q/%q", ended.Owner, ended.Run)
	}
}

func TestTaggedFindsSetsidLeftover(t *testing.T) {
	if _, err := exec.LookPath("setsid"); err != nil {
		t.Skip("setsid missing")
	}
	dir := newJobsDir(t)
	arg := uniqueSleep()
	job := startJob(t, dir, time.Minute, "sh", "-c", "setsid sleep "+arg+" </dev/null >/dev/null 2>&1 &")
	t.Cleanup(func() { reapJobProcs(t, "run-x", job.ID) })
	var found TagProc
	waitFor(t, "leftover sleeper in Tagged", func() bool {
		procs, err := Tagged(dir, Selector{Run: "run-x", Step: "step"})
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range procs {
			if len(p.Argv) == 2 && p.Argv[1] == arg {
				found = p
				return true
			}
		}
		return false
	})
	t.Cleanup(func() {
		if procStart(found.PID) == found.Start {
			syscall.Kill(found.PID, syscall.SIGKILL)
		}
		if !waitPIDGone(found.PID, 5*time.Second) {
			t.Errorf("sleeper %d remains", found.PID)
		}
	})
	if found.Job != job.ID || found.Run != "run-x" || found.Step != "step" || found.Owner != job.Owner {
		t.Errorf("tags = %+v, want job %s owner %q", found, job.ID, job.Owner)
	}
}

func TestTaggedSelectors(t *testing.T) {
	dir := newJobsDir(t)
	run := uniqueRun(t)
	endedJob(t, dir, "ja1", run, "s", time.Now())
	endedJob(t, dir, "jb1", run, "s", time.Now())
	a := spawn(t, tags(run, "s", "ja1", ""), "sleep", uniqueSleep())
	b := spawn(t, tags(run, "s", "jb1", ""), "sleep", uniqueSleep())
	pids := func(sel Selector) []int {
		procs, err := Tagged(dir, sel)
		if err != nil {
			t.Fatal(err)
		}
		var out []int
		for _, p := range procs {
			out = append(out, p.PID)
		}
		return out
	}
	if got := pids(Selector{Run: run, Job: "ja1"}); !slices.Equal(got, []int{a.pid}) {
		t.Errorf("job a selection = %v, want [%d]", got, a.pid)
	}
	got := pids(Selector{Run: run, Step: "s"})
	if !slices.Contains(got, a.pid) || !slices.Contains(got, b.pid) || len(got) != 2 {
		t.Errorf("step selection = %v, want %d and %d", got, a.pid, b.pid)
	}
	if _, err := Tagged(dir, Selector{Run: run}); err == nil || !strings.Contains(err.Error(), "selector needs a step or a job") {
		t.Errorf("empty selector error = %v", err)
	}
}

func TestTaggedLeftoverByStartToken(t *testing.T) {
	dir := newJobsDir(t)
	run := uniqueRun(t)
	untagged := spawn(t, nil, "sleep", uniqueSleep())
	endedJob(t, dir, "jl1", run, "s", time.Now(), untagged.ref())
	endedJob(t, dir, "jl2", run, "s", time.Now(), ProcRef{PID: untagged.pid, Start: "wrong"})
	if procs, _ := Tagged(dir, Selector{Run: run, Job: "jl1"}); len(procs) != 1 || procs[0].PID != untagged.pid {
		t.Errorf("leftover with its token not found: %+v", procs)
	}
	if procs, _ := Tagged(dir, Selector{Run: run, Job: "jl2"}); len(procs) != 0 {
		t.Errorf("leftover with a wrong token found: %+v", procs)
	}
}

// ownerOf runs the test binary in owner mode with a clean environment.
func ownerOf(t *testing.T, extra []string, wrap ...string) int {
	t.Helper()
	var env []string
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(name, "SPINDLE_") {
			continue
		}
		env = append(env, kv)
	}
	env = append(env, "SPINDLE_TEST_PRINT_OWNER=1", "SPINDLE_TEST_OWNER_ENV=SPINDLE_TEST_HARNESS_PID")
	env = append(env, extra...)
	argv := append(slices.Clone(wrap), os.Args[0], "-test.run=^$")
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env = env
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("owner helper: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil {
		t.Fatalf("owner helper output %q", out)
	}
	return pid
}

func TestOwnerHarnessVarAncestorWins(t *testing.T) {
	if got := ownerOf(t, []string{"SPINDLE_TEST_HARNESS_PID=" + strconv.Itoa(os.Getpid())}); got != os.Getpid() {
		t.Errorf("owner = %d, want ancestor %d", got, os.Getpid())
	}
}

func TestOwnerHarnessVarNonAncestorIgnored(t *testing.T) {
	other := spawn(t, nil, "sleep", uniqueSleep())
	base := ownerOf(t, nil)
	if got := ownerOf(t, []string{"SPINDLE_TEST_HARNESS_PID=" + strconv.Itoa(other.pid)}); got == other.pid || got != base {
		t.Errorf("owner = %d, want baseline %d (non-ancestor must be ignored)", got, base)
	}
}

func TestOwnerSessionLeaderParent(t *testing.T) {
	for _, tool := range []string{"flock", "setsid"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(tool + " missing")
		}
	}
	lock := filepath.Join(t.TempDir(), "lock")
	got := ownerOf(t, nil, "setsid", "sh", "-c", `exec flock "$0" "$@"`, lock)
	if got != os.Getpid() {
		t.Errorf("owner = %d, want the session leader's parent %d (not flock)", got, os.Getpid())
	}
}

func TestOwnerSessionLeaderIsSelfGivesNone(t *testing.T) {
	var env []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "SPINDLE_") {
			env = append(env, kv)
		}
	}
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	cmd.Env = append(env, "SPINDLE_TEST_PRINT_OWNER=1")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(out)) != "0" {
		t.Errorf("owner = %q, want none", out)
	}
}

func TestOwnerInheritedLiveAndStale(t *testing.T) {
	live := spawn(t, nil, "sleep", uniqueSleep())
	if got := ownerOf(t, []string{"SPINDLE_OWNER=" + ownerString(live.pid, live.start)}); got != live.pid {
		t.Errorf("live inherited owner: got %d want %d", got, live.pid)
	}
	dead := spawn(t, nil, "true")
	<-dead.done
	stale := ownerString(dead.pid, dead.start)
	if got := ownerOf(t, []string{"SPINDLE_OWNER=" + stale, "SPINDLE_TEST_HARNESS_PID=" + strconv.Itoa(os.Getpid())}); got != os.Getpid() {
		t.Errorf("stale inherited owner not ignored: got %d, want %d", got, os.Getpid())
	}
}

func TestSweepScenarios(t *testing.T) {
	now := time.Now()
	ended := now // the step record's end
	steps := func(running bool) map[string]StepEnd {
		return map[string]StepEnd{"s1": {Running: running, Ended: ended}}
	}
	deadOwner := func() string {
		d := spawn(t, nil, "true")
		<-d.done
		return ownerString(d.pid, d.start)
	}

	t.Run("kills a process of an ended job that started before the step ended", func(t *testing.T) {
		dir, run := newJobsDir(t), uniqueRun(t)
		endedJob(t, dir, "jk1", run, "s1", now.Add(-10*time.Second))
		p := spawn(t, tags(run, "s1", "jk1", ""), "sleep", uniqueSleep())
		got, err := SweepTagged(dir, run, steps(false), false, nil)
		if err != nil || got["s1"] != 1 || !gone(p) {
			t.Errorf("got %v, %v; alive=%v", got, err, p.alive())
		}
	})
	t.Run("spares a re-run job started after the step ended", func(t *testing.T) {
		dir, run := newJobsDir(t), uniqueRun(t)
		endedJob(t, dir, "jk2", run, "s1", ended.Add(time.Second))
		p := spawn(t, tags(run, "s1", "jk2", ""), "sleep", uniqueSleep())
		got, _ := SweepTagged(dir, run, steps(false), false, nil)
		if len(got) != 0 || !p.alive() {
			t.Errorf("got %v, alive=%v", got, p.alive())
		}
	})
	t.Run("spares every process of an alive job, dead owner, run finished", func(t *testing.T) {
		dir, run := newJobsDir(t), uniqueRun(t)
		aliveJob(t, dir, "jk3", run, "s1")
		p := spawn(t, tags(run, "s1", "jk3", deadOwner()), "sleep", uniqueSleep())
		got, _ := SweepTagged(dir, run, steps(false), true, nil)
		if len(got) != 0 || !p.alive() {
			t.Errorf("got %v, alive=%v", got, p.alive())
		}
	})
	t.Run("kills a process of an ended job with a dead owner", func(t *testing.T) {
		dir, run := newJobsDir(t), uniqueRun(t)
		endedJob(t, dir, "jk4", run, "s1", now)
		p := spawn(t, tags(run, "s1", "jk4", deadOwner()), "sleep", uniqueSleep())
		got, _ := SweepTagged(dir, run, steps(true), false, nil)
		if got["s1"] != 1 || !gone(p) {
			t.Errorf("got %v, alive=%v", got, p.alive())
		}
	})
	t.Run("ownerless job: leftovers survive while it is alive, die once it ended", func(t *testing.T) {
		dir, run := newJobsDir(t), "scratch-"+uniqueRun(t)
		alive, sup := aliveJob(t, dir, "jk5", run, "")
		p := spawn(t, tags(run, "", "jk5", ""), "sleep", uniqueSleep())
		got, _ := SweepTagged(dir, run, nil, false, nil)
		if len(got) != 0 || !p.alive() {
			t.Errorf("process of an alive ownerless job swept: %v alive=%v", got, p.alive())
		}
		// The job ends: supervisor gone, record ended.
		sup.stop()
		_ = alive
		endedJob(t, dir, "jk5", run, "", now.Add(-time.Hour))
		got, _ = SweepTagged(dir, run, nil, false, nil)
		if got[""] != 1 || !gone(p) {
			t.Errorf("ownerless leftover of an ended job not swept: %v alive=%v", got, p.alive())
		}
	})
	t.Run("spare entry spares until the run finishes; arg mismatch is killed", func(t *testing.T) {
		dir, run := newJobsDir(t), uniqueRun(t)
		endedJob(t, dir, "jk7", run, "s1", now.Add(-10*time.Second))
		arg := uniqueSleep()
		keep := spawn(t, tags(run, "s1", "jk7", ""), "sleep", arg)
		other := spawn(t, tags(run, "s1", "jk7", ""), "sleep", uniqueSleep())
		spare := []Spare{{Exe: keep.exe, Arg: arg}}
		got, _ := SweepTagged(dir, run, steps(false), false, spare)
		if !gone(other) || !keep.alive() || got["s1"] != 1 {
			t.Errorf("got %v keepAlive=%v otherAlive=%v", got, keep.alive(), other.alive())
		}
		got, _ = SweepTagged(dir, run, steps(false), true, spare)
		if !gone(keep) || got["s1"] != 1 {
			t.Errorf("run finished: got %v keepAlive=%v", got, keep.alive())
		}
	})
	t.Run("a spared daemon's descendants are spared too", func(t *testing.T) {
		dir, run := newJobsDir(t), uniqueRun(t)
		endedJob(t, dir, "jk8", run, "s1", now.Add(-10*time.Second))
		arg := uniqueSleep()
		// The daemon: a shell named by its argument, with a worker child.
		daemon := spawn(t, tags(run, "s1", "jk8", ""), "sh", "-c", "sleep "+arg+" & wait", "daemon-"+arg)
		var worker TagProc
		waitFor(t, "worker", func() bool {
			procs, _ := Tagged(dir, Selector{Run: run, Job: "jk8"})
			for _, p := range procs {
				if p.PPID == daemon.pid && len(p.Argv) == 2 && p.Argv[0] == "sleep" {
					worker = p
					return true
				}
			}
			return false
		})
		t.Cleanup(func() {
			if procStart(worker.PID) == worker.Start {
				syscall.Kill(worker.PID, syscall.SIGKILL)
			}
		})
		spare := []Spare{{Exe: daemon.exe, Arg: "daemon-" + arg}}
		all, _ := Tagged(dir, Selector{Run: run, Job: "jk8"})
		if left := Unspared(all, spare); len(left) != 0 {
			t.Errorf("Unspared kept %+v", left)
		}
		got, _ := SweepTagged(dir, run, steps(false), false, spare)
		if len(got) != 0 || !daemon.alive() || procStart(worker.PID) != worker.Start {
			t.Errorf("got %v daemonAlive=%v", got, daemon.alive())
		}
		SweepTagged(dir, run, steps(false), true, spare)
		if !gone(daemon) || !waitPIDGone(worker.PID, 5*time.Second) {
			t.Error("run finished did not end daemon and worker")
		}
	})
}

func TestNestedJobSurvivesOuterSweepAndKill(t *testing.T) {
	dir, run := newJobsDir(t), uniqueRun(t)
	// Inner job: alive; its supervisor and child carry the inner tag.
	inner, sup := aliveJob(t, dir, "jin1", run, "Y")
	child := spawn(t, tags(run, "Y", inner.ID, ""), "sleep", uniqueSleep())
	supTagged := spawn(t, tags(run, "Y", inner.ID, ""), "sleep", uniqueSleep())
	_ = sup
	// Outer job ended and recorded both as leftovers (reparented to its
	// subreaper), then its step ended.
	endedJob(t, dir, "jout1", run, "X", time.Now().Add(-10*time.Second), child.ref(), supTagged.ref())
	got, err := SweepTagged(dir, run, map[string]StepEnd{"X": {Ended: time.Now()}}, false, nil)
	if err != nil || len(got) != 0 || !child.alive() || !supTagged.alive() {
		t.Fatalf("sweep: %v %v child=%v sup=%v", got, err, child.alive(), supTagged.alive())
	}
	if procs, _ := Tagged(dir, Selector{Run: run, Job: "jout1"}); len(procs) != 0 {
		t.Errorf("outer job selection took the inner job's processes: %+v", procs)
	}
	if n, _ := KillTagged(dir, Selector{Run: run, Job: "jout1"}, time.Second); n != 0 || !child.alive() {
		t.Errorf("KillTagged signalled %d, child alive=%v", n, child.alive())
	}
}

func TestKillTaggedSkipsAliveJobOutsideSelection(t *testing.T) {
	dir, run := newJobsDir(t), uniqueRun(t)
	endedJob(t, dir, "jks1", run, "build", time.Now())
	aliveJob(t, dir, "jks2", run, "other")
	victim := spawn(t, tags(run, "build", "jks1", ""), "sleep", uniqueSleep())
	keep := spawn(t, tags(run, "build", "jks2", ""), "sleep", uniqueSleep())
	n, err := KillTagged(dir, Selector{Run: run, Step: "build"}, time.Second)
	if err != nil || n != 1 || !gone(victim) || !keep.alive() {
		t.Errorf("n=%d err=%v victimAlive=%v keepAlive=%v", n, err, victim.alive(), keep.alive())
	}
}

func TestUnsparedDropsSpareAndHelper(t *testing.T) {
	useCrashpadHelper(t)
	procs := []TagProc{
		{PID: 1001, Exe: "/usr/bin/java", Argv: []string{"java", "org.GradleDaemon"}},
		{PID: 1002, Exe: "/usr/bin/java", Argv: []string{"java", "Other"}},
		{PID: 1003, Exe: "/opt/c/chrome_crashpad_handler"},
		{PID: 1004, Exe: "/usr/bin/sleep"},
	}
	got := Unspared(procs, []Spare{{Exe: "/usr/bin/java", Arg: "GradleDaemon"}})
	var pids []int
	for _, p := range got {
		pids = append(pids, p.PID)
	}
	if !slices.Equal(pids, []int{1002, 1004}) {
		t.Errorf("kept %v, want [1002 1004]", pids)
	}
}

// fakeTable replaces the process lister and the signal path. It returns the
// signals sent.
type sent struct {
	mu   sync.Mutex
	list []string
}

func (s *sent) add(p TagProc, sig syscall.Signal) {
	s.mu.Lock()
	s.list = append(s.list, fmt.Sprintf("%d:%d", p.PID, sig))
	s.mu.Unlock()
}

func fakeTable(t *testing.T, table *[]TagProc) (*sent, *bytes.Buffer) {
	t.Helper()
	oldList, oldSend, oldAlive, oldLog := procLister, sendSignal, procAlive, guardLog
	s := &sent{}
	logBuf := &bytes.Buffer{}
	procLister = func() ([]TagProc, error) { return slices.Clone(*table), nil }
	sendSignal = func(p TagProc, sig syscall.Signal) error { s.add(p, sig); return nil }
	procAlive = func(TagProc) bool { return false }
	guardLog = logBuf
	t.Cleanup(func() { procLister, sendSignal, procAlive, guardLog = oldList, oldSend, oldAlive, oldLog })
	return s, logBuf
}

func TestGuardRefusesOwnerAndSelf(t *testing.T) {
	dir, run := newJobsDir(t), uniqueRun(t)
	endedJob(t, dir, "jg1", run, "a", time.Now())
	owner := spawn(t, nil, "sleep", uniqueSleep())
	self := TagProc{PID: os.Getpid(), Start: procStart(os.Getpid()), Run: run, Step: "a", Job: "jg1"}
	own := TagProc{PID: owner.pid, Start: owner.start, Run: run, Step: "a", Job: "jg1", Owner: ownerString(owner.pid, owner.start)}
	table := []TagProc{self, own}
	s, logBuf := fakeTable(t, &table)
	n, err := KillTagged(dir, Selector{Run: run, Step: "a"}, time.Millisecond)
	if err != nil || n != 0 || len(s.list) != 0 {
		t.Errorf("n=%d err=%v signals=%v", n, err, s.list)
	}
	for _, pid := range []int{os.Getpid(), owner.pid} {
		if want := fmt.Sprintf("refused to signal %d (owner or ancestor)", pid); !strings.Contains(logBuf.String(), want) {
			t.Errorf("log lacks %q: %q", want, logBuf)
		}
	}
	got, _ := SweepTagged(dir, run, nil, true, nil)
	if len(got) != 0 || len(s.list) != 0 {
		t.Errorf("sweep signalled %v %v", got, s.list)
	}
}

func TestSharedHelperSparedWhileOtherStepRuns(t *testing.T) {
	useCrashpadHelper(t)
	dir, run := newJobsDir(t), uniqueRun(t)
	past := time.Now().Add(-time.Minute)
	handler := TagProc{PID: 4000001, Start: "1", Run: run, Step: "a", Job: "jgone", Exe: "/opt/x/chrome_crashpad_handler", started: past}
	chrome := TagProc{PID: 4000002, Start: "1", Run: run, Step: "b", Job: "jgone2", Exe: "/opt/x/chrome", started: past}
	untagged := TagProc{PID: 4000003, Start: "1", Exe: "/opt/x/chrome_crashpad_handler", started: past}
	table := []TagProc{handler, chrome, untagged}
	s, _ := fakeTable(t, &table)
	steps := map[string]StepEnd{"a": {Ended: time.Now()}, "b": {Running: true}}

	got, err := SweepTagged(dir, run, steps, false, nil)
	if err != nil || len(got) != 0 || len(s.list) != 0 {
		t.Fatalf("handler not spared: %v %v %v", got, err, s.list)
	}
	steps["b"] = StepEnd{Ended: time.Now()}
	got, _ = SweepTagged(dir, run, steps, false, nil)
	if got["a"] != 1 || got["b"] != 1 {
		t.Errorf("got %v, want a and b killed", got)
	}
	for _, e := range s.list {
		if strings.HasPrefix(e, "4000003:") {
			t.Errorf("untagged process signalled: %v", s.list)
		}
	}
}

func TestStopStepEndsTaggedLeftover(t *testing.T) {
	repo := newRepoHere(t)
	scratch, err := workspace.Scratch(repo)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(scratch, "jobs")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	run := RunToken(repo, "")
	endedJob(t, dir, "jst1", run, "build", time.Now())
	p := spawn(t, tags(run, "build", "jst1", ""), "sleep", uniqueSleep())
	var out, errOut bytes.Buffer
	if c := StopCommand().Run(t.Context(), []string{"--step", "build"}, &out, &errOut); c != 0 {
		t.Fatalf("exit %d: %s", c, errOut.String())
	}
	if !gone(p) || !strings.Contains(out.String(), "1 leftover") {
		t.Errorf("out=%q alive=%v", out.String(), p.alive())
	}
	if c := StopCommand().Run(t.Context(), []string{}, &out, &errOut); c != 2 {
		t.Errorf("stop without args exit %d, want 2", c)
	}
}

func TestGuardProtectsOwnerAndItsAncestors(t *testing.T) {
	dir, run := newJobsDir(t), uniqueRun(t)
	endedJob(t, dir, "jg2", run, "a", time.Now())
	arg := uniqueSleep()
	sh := spawn(t, nil, "sh", "-c", "sleep "+arg+" & wait")
	t.Setenv("SPINDLE_OWNER", ownerString(sh.pid, sh.start))
	if pid, _ := Owner(); pid != sh.pid {
		t.Fatalf("Owner() = %d, want %d", pid, sh.pid)
	}
	// Owner fields are empty: only Owner() of this process protects them.
	table := []TagProc{
		{PID: sh.pid, Start: sh.start, Run: run, Step: "a", Job: "jg2"},
		{PID: os.Getppid(), Start: procStart(os.Getppid()), Run: run, Step: "a", Job: "jg2"},
	}
	s, logBuf := fakeTable(t, &table)
	if n, _ := KillTagged(dir, Selector{Run: run, Step: "a"}, time.Millisecond); n != 0 {
		t.Errorf("KillTagged signalled %d", n)
	}
	SweepTagged(dir, run, nil, true, nil)
	if len(s.list) != 0 {
		t.Errorf("signals sent: %v", s.list)
	}
	if want := fmt.Sprintf("refused to signal %d", sh.pid); !strings.Contains(logBuf.String(), want) {
		t.Errorf("log lacks %q: %q", want, logBuf)
	}
}

func TestStartHoldsJobLockUntilSupervisorRecorded(t *testing.T) {
	dir := newJobsDir(t)
	var held bool
	old := startHook
	var wait chan struct{}
	startHook = func(jobsDir, id string) {
		// flock.Lock blocks while Start holds the job lock.
		wait = make(chan struct{})
		go func() {
			if unlock, err := flock.Lock(lockPath(jobsDir, id), 10*time.Second); err == nil {
				unlock()
			}
			close(wait)
		}()
		select {
		case <-wait:
			held = false
		case <-time.After(200 * time.Millisecond):
			held = true
		}
		rec, _ := readRecord(jobsDir, id)
		if rec.SupervisorPID != 0 {
			t.Error("hook runs before the supervisor is recorded")
		}
	}
	t.Cleanup(func() { startHook = old })
	job := startJob(t, dir, time.Minute, "sleep", uniqueSleep())
	<-wait
	if !held {
		t.Error("job lock was not held while the supervisor start was unrecorded")
	}
	if got, _ := Get(dir, job.ID); got.SupervisorPID == 0 {
		t.Error("supervisor not recorded")
	}
}

func TestStopRefusedByGuardIsAnErrorAndKeepsJob(t *testing.T) {
	dir := newJobsDir(t)
	// The protected pid is a sleeper of this test, named as the owner; the
	// real parent of the test is never a target.
	victim := spawn(t, nil, "sleep", uniqueSleep())
	t.Setenv("SPINDLE_OWNER", ownerString(victim.pid, victim.start))
	writeJob(t, dir, Job{ID: "jrf1", SupervisorPID: victim.pid, SupervisorStart: victim.start, PID: victim.pid, PGID: victim.pid, ChildStart: victim.start, Started: time.Now(), Log: filepath.Join(dir, "jrf1.log")})
	var buf bytes.Buffer
	old := guardLog
	guardLog = &buf
	t.Cleanup(func() { guardLog = old })
	err := Stop(dir, "jrf1")
	if err == nil || !strings.Contains(err.Error(), "refused") {
		t.Errorf("Stop error = %v, want a refusal", err)
	}
	if j, _ := Get(dir, "jrf1"); j.Stopped {
		t.Error("refused job was marked stopped")
	}
	if !victim.alive() {
		t.Error("guarded process was signalled")
	}
	// A child pid that changed owner is not a refusal.
	writeJob(t, dir, Job{ID: "jrf2", PID: victim.pid, PGID: victim.pid, ChildStart: "other", Started: time.Now(), Log: filepath.Join(dir, "jrf2.log")})
	if err := Stop(dir, "jrf2"); err != nil {
		t.Errorf("reused pid: %v", err)
	}
	if !victim.alive() {
		t.Error("reused pid was signalled")
	}
}

func TestReapJobProcsMatchesRunAndJob(t *testing.T) {
	mine := spawn(t, tags("run-a", "s", "jsame1", ""), "sleep", uniqueSleep())
	other := spawn(t, tags("run-b", "s", "jsame1", ""), "sleep", uniqueSleep())
	reapJobProcs(t, "run-a", "jsame1")
	if !gone(mine) {
		t.Error("process of the job's own run not reaped")
	}
	if !other.alive() {
		t.Error("process of another run with the same job id was killed")
	}
}

func TestSweepLeftoverRequiresOwnRun(t *testing.T) {
	dir, run := newJobsDir(t), uniqueRun(t)
	p := spawn(t, []string{"SPINDLE_RUN=" + run + "-other"}, "sleep", uniqueSleep())
	endedJob(t, dir, "jlr1", run, "s", time.Now().Add(-time.Minute), p.ref())
	got, _ := SweepTagged(dir, run, nil, true, nil)
	if len(got) != 0 || !p.alive() {
		t.Errorf("process of another run swept: %v", got)
	}
}

func TestSweepDoesNotLockForeignJobs(t *testing.T) {
	dir, run := newJobsDir(t), uniqueRun(t)
	spawn(t, tags(run, "s", "jforeign9", ""), "sleep", uniqueSleep())
	SweepTagged(dir, run, nil, false, nil)
	if _, err := os.Stat(lockPath(dir, "jforeign9")); err == nil {
		t.Error("lock file created for a job without a record")
	}
}

func TestSignalProcReportsUndelivered(t *testing.T) {
	live := spawn(t, nil, "sleep", uniqueSleep())
	if err := signalProc(TagProc{PID: live.pid, Start: "reused"}, syscall.SIGTERM); !errors.Is(err, errNotSignalled) || !live.alive() {
		t.Errorf("wrong start token: err=%v alive=%v", err, live.alive())
	}
	dead := spawn(t, nil, "true")
	<-dead.done
	if err := signalProc(TagProc{PID: dead.pid, Start: dead.start}, syscall.SIGTERM); !errors.Is(err, errNotSignalled) {
		t.Errorf("gone process: err=%v", err)
	}
}

func TestSweepGuardUsesJobOwnerForLeftovers(t *testing.T) {
	dir, run := newJobsDir(t), uniqueRun(t)
	owner := spawn(t, nil, "sleep", uniqueSleep())
	j := endedJob(t, dir, "jo1", run, "a", time.Now(), ProcRef{PID: owner.pid, Start: owner.start})
	j.Owner = ownerString(owner.pid, owner.start)
	writeJob(t, dir, j)
	table := []TagProc{{PID: owner.pid, Start: owner.start}} // untagged leftover
	s, _ := fakeTable(t, &table)
	SweepTagged(dir, run, nil, true, nil)
	if len(s.list) != 0 {
		t.Errorf("job owner signalled: %v", s.list)
	}
}

func TestSelectorStepNeedsRun(t *testing.T) {
	if _, err := Tagged(newJobsDir(t), Selector{Step: "s"}); err == nil {
		t.Error("step selector without a run accepted")
	}
}

func TestJobDirsAndTokenAgree(t *testing.T) {
	repo := newRepoHere(t)
	runDir := filepath.Join(repo, workspace.Dir, "runs", "r9")
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, workspace.Dir, workspace.CurrentFile), []byte("r9\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	dirs, tok, err := jobDirsAndToken(repo)
	if err != nil || !strings.HasPrefix(tok, "run-r9-") || !strings.Contains(dirs[0], "r9") {
		t.Errorf("dirs=%v tok=%q err=%v", dirs, tok, err)
	}
}

// adopt records a process a job started (a deliberate orphan): the cleanup
// kills it by recorded pid and start token, and TestMain fails the run when
// it is still alive after the tests.
func adopt(t *testing.T, pid int) *proc {
	t.Helper()
	p := &proc{pid: pid, start: procStart(pid), done: make(chan struct{})}
	spawnedMu.Lock()
	spawned = append(spawned, p)
	spawnedMu.Unlock()
	t.Cleanup(func() {
		if procStart(p.pid) == p.start {
			syscall.Kill(p.pid, syscall.SIGKILL)
		}
		if !gone(p) {
			t.Errorf("adopted process %d outlived the test", p.pid)
		}
	})
	return p
}

func pidsOf(procs []TagProc) []int {
	var out []int
	for _, p := range procs {
		out = append(out, p.PID)
	}
	slices.Sort(out)
	return out
}

func TestTaggedFindsDescendants(t *testing.T) {
	dir, run := newJobsDir(t), uniqueRun(t)
	alive, sup := aliveJob(t, dir, "jde1", run, "s")
	stale := alive
	stale.ID, stale.SupervisorStart = "jde2", "wrong"
	writeJob(t, dir, stale)
	lp := spawn(t, nil, "sleep", uniqueSleep())
	endedJob(t, dir, "jde3", run, "s2", time.Now(), lp.ref())
	table := []TagProc{
		{PID: sup.pid, PPID: 1, Start: sup.start},
		{PID: 9001, PPID: sup.pid, Start: "a"},
		{PID: 9002, PPID: 9001, Start: "b"},
		{PID: 9003, PPID: sup.pid, Start: "c", Run: run, Step: "Y", Job: "jother"}, // nested supervisor
		{PID: 9004, PPID: 9003, Start: "d"},
		{PID: 9005, PPID: 9999, Start: "e"},
		{PID: lp.pid, PPID: 1, Start: lp.start},
		{PID: 9011, PPID: lp.pid, Start: "f"}, // spawned by a leftover later
		{PID: 9012, PPID: 9011, Start: "g", Run: "other-run", Job: "jz"},
	}
	fakeTable(t, &table)
	got := func(id string) []int {
		procs, err := Tagged(dir, Selector{Run: run, Job: id})
		if err != nil {
			t.Fatal(err)
		}
		return pidsOf(procs)
	}
	if g := got("jde1"); !slices.Equal(g, []int{9001, 9002}) {
		t.Errorf("descendants of the alive supervisor = %v, want [9001 9002]", g)
	}
	if g := got("jde2"); len(g) != 0 {
		t.Errorf("descendants of a supervisor with another start token = %v, want none", g)
	}
	want := []int{lp.pid, 9011}
	slices.Sort(want)
	if g := got("jde3"); !slices.Equal(g, want) {
		t.Errorf("leftover and its descendants = %v, want %v", g, want)
	}
}

func TestLeftoverRefsSkipsOtherJobsAndMainChild(t *testing.T) {
	j := Job{ID: "jx", Run: "r"}
	procs := []TagProc{
		{PID: 101, PPID: 100, Start: "m"},
		{PID: 102, PPID: 100, Start: "s2"},
		{PID: 103, PPID: 102, Start: "s3", Job: "jx", Run: "r"},
		{PID: 104, PPID: 100, Start: "s4", Job: "jother", Run: "r"},
		{PID: 105, PPID: 104, Start: "s5"},
		{PID: 106, PPID: 1, Start: "s6"},
	}
	got := leftoverRefs(procs, 100, 101, j)
	want := []ProcRef{{PID: 102, Start: "s2"}, {PID: 103, Start: "s3"}}
	if !slices.Equal(got, want) {
		t.Errorf("leftovers = %+v, want %+v", got, want)
	}
}

func TestSplitTreeExcludesNestedJobs(t *testing.T) {
	procs := []TagProc{
		{PID: 101, PPID: 100},
		{PID: 102, PPID: 100, Job: "jn"},
		{PID: 103, PPID: 101},
		{PID: 104, PPID: 103, Job: "jn"},
		{PID: 105, PPID: 104},
		{PID: 106, PPID: 100},
		{PID: 107, PPID: 106, Job: "jn"},
		{PID: 108, PPID: 106, Job: "jx"},
		{PID: 109, PPID: 1},
	}
	include, nested := splitTree(procs, 100, "jx")
	if !slices.Equal(include, []int{101, 106}) || !slices.Equal(nested, []int{104, 107}) {
		t.Errorf("include=%v nested=%v, want [101 106] and [104 107]", include, nested)
	}
}

// The roots of the descent come from the table snapshot: a supervisor that
// died after the snapshot still has its descendants found.
func TestTaggedRootsComeFromSnapshot(t *testing.T) {
	dir, run := newJobsDir(t), uniqueRun(t)
	job, sup := aliveJob(t, dir, "jrs1", run, "s")
	table := []TagProc{
		{PID: sup.pid, PPID: 1, Start: sup.start},
		{PID: 9201, PPID: sup.pid, Start: "a"},
	}
	fakeTable(t, &table)
	procLister = func() ([]TagProc, error) {
		snap := slices.Clone(table)
		sup.stop() // the supervisor exits right after the snapshot
		return snap, nil
	}
	procs, err := Tagged(dir, Selector{Run: run, Job: job.ID})
	if err != nil || !slices.Equal(pidsOf(procs), []int{9201}) {
		t.Errorf("Tagged = %v, %v; want [9201]", pidsOf(procs), err)
	}
}

// A job that ends while the table is read has recorded its leftovers by the
// time the records are read, so the table must be read first.
func TestTaggedReadsTableBeforeRecords(t *testing.T) {
	dir, run := newJobsDir(t), uniqueRun(t)
	job, sup := aliveJob(t, dir, "jro1", run, "s")
	// The table is read after the supervisor exited: the child has been
	// reparented and no supervisor row remains.
	table := []TagProc{{PID: 9301, PPID: 1, Start: "k"}}
	fakeTable(t, &table)
	procLister = func() ([]TagProc, error) {
		sup.stop()
		endedJob(t, dir, job.ID, run, "s", time.Now(), ProcRef{PID: 9301, Start: "k"})
		return slices.Clone(table), nil
	}
	procs, err := Tagged(dir, Selector{Run: run, Job: job.ID})
	if err != nil || !slices.Equal(pidsOf(procs), []int{9301}) {
		t.Errorf("Tagged = %v, %v; want [9301]", pidsOf(procs), err)
	}
}

func TestSweepEndsDescendantsOfLeftover(t *testing.T) {
	dir, run := newJobsDir(t), uniqueRun(t)
	lp := spawn(t, nil, "sleep", uniqueSleep())
	endedJob(t, dir, "jsw1", run, "s", time.Now(), lp.ref())
	aliveJob(t, dir, "jother", run, "o") // a nested job: its subtree is not jsw1's
	table := []TagProc{
		{PID: lp.pid, PPID: 1, Start: lp.start},
		{PID: 9101, PPID: lp.pid, Start: "c"},
		{PID: 9103, PPID: 9101, Start: "e"},
		{PID: 9102, PPID: lp.pid, Start: "d", Run: run, Job: "jother"},
		{PID: 9104, PPID: 9102, Start: "f"},
	}
	s, _ := fakeTable(t, &table)
	if _, err := SweepTagged(dir, run, nil, true, nil); err != nil {
		t.Fatal(err)
	}
	slices.Sort(s.list)
	want := []string{fmt.Sprintf("%d:15", lp.pid), "9101:15", "9103:15"}
	slices.Sort(want)
	if !slices.Equal(s.list, want) {
		t.Errorf("signals = %v, want %v", s.list, want)
	}
}

// Stop spares the job's own supervisor, so it can record the end.
func TestKillJobProcsSparesSupervisor(t *testing.T) {
	dir, run := newJobsDir(t), uniqueRun(t)
	job, sup := aliveJob(t, dir, "jks9", run, "s")
	table := []TagProc{
		{PID: sup.pid, PPID: 1, Start: sup.start, Run: run, Step: "s", Job: job.ID},
		{PID: 9401, PPID: sup.pid, Start: "a"},
	}
	s, _ := fakeTable(t, &table)
	if err := killJobProcs(dir, job); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(s.list, []string{"9401:15"}) {
		t.Errorf("signals = %v, want only the descendant", s.list)
	}
}

// A group kill that fails still ends the job's other processes.
func TestStopEndsTaggedWhenGroupTermFails(t *testing.T) {
	dir, run := newJobsDir(t), uniqueRun(t)
	dead := exec.Command("true")
	if err := dead.Run(); err != nil {
		t.Fatal(err)
	}
	job, _ := aliveJob(t, dir, "jtf1", run, "s")
	job.PID, job.PGID, job.ChildStart = dead.Process.Pid, dead.Process.Pid, ""
	writeJob(t, dir, job)
	p := spawn(t, tags(run, "s", job.ID, ""), "sleep", uniqueSleep())
	if err := Stop(dir, job.ID); err == nil {
		t.Fatal("Stop succeeded, want the group kill error")
	}
	if !gone(p) {
		t.Error("tagged process survived a failed group kill")
	}
}

func TestSumTreeRSSSubtractsNestedJobs(t *testing.T) {
	procs := []TagProc{
		{PID: 101, PPID: 100},
		{PID: 102, PPID: 101, Job: "jn"},
		{PID: 103, PPID: 100},
	}
	rss := map[int]int64{101: 1000, 102: 400, 103: 50}
	got, err := sumTreeRSS(procs, 100, "jx", func(pid int) (int64, error) {
		if pid == 101 {
			return rss[101] + rss[102], nil // a tree sum includes its nested child
		}
		return rss[pid], nil
	})
	if err != nil || got != 1050 {
		t.Errorf("sum = %d, %v; want 1050", got, err)
	}
}

func TestSumTreeRSSBothKeepsNestedInTotal(t *testing.T) {
	procs := []TagProc{
		{PID: 101, PPID: 100},
		{PID: 102, PPID: 101, Job: "jn"},
	}
	own, total, err := sumTreeRSSBoth(procs, 100, "jx", func(pid int) (int64, error) {
		if pid == 101 {
			return 1400, nil // includes the nested 400
		}
		return 400, nil
	})
	if err != nil || own != 1000 || total != 1400 {
		t.Errorf("own %d total %d err %v; want 1000, 1400", own, total, err)
	}
}

// A nested job's supervisor whose CLI exited is adopted by the outer
// supervisor: a direct child of self with another job's tag. It counts toward
// the total, never toward own.
func TestSumTreeRSSBothCountsAdoptedNestedSupervisor(t *testing.T) {
	procs := []TagProc{
		{PID: 101, PPID: 100},
		{PID: 200, PPID: 100, Job: "jn"},
		{PID: 201, PPID: 200, Job: "jn"},
	}
	own, total, err := sumTreeRSSBoth(procs, 100, "jx", func(pid int) (int64, error) {
		if pid == 200 {
			return 500, nil // the adopted subtree
		}
		return 1000, nil
	})
	if err != nil || own != 1000 || total != 1500 {
		t.Errorf("own %d total %d err %v; want 1000, 1500", own, total, err)
	}
}

func TestListBelowReturnsOnlyDescendants(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("linux listing")
	}
	p := spawn(t, nil, "sleep", uniqueSleep())
	procs, err := listBelow(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	got := pidsOf(procs)
	if !slices.Contains(got, p.pid) || slices.Contains(got, 1) || slices.Contains(got, os.Getpid()) {
		t.Errorf("listBelow = %v", got)
	}
	for _, q := range procs {
		if q.PID != p.pid && q.PPID != os.Getpid() && !slices.Contains(got, q.PPID) {
			t.Errorf("process %d (parent %d) is not below the test process", q.PID, q.PPID)
		}
	}
}

// TestProcsBelowWalksOwnTaggedTree runs the default lister's walk over a
// synthetic table on every OS. The job's own tagged main child and its
// descendants are listed; a nested job's subtree is listed for the sampler
// but kept out of the leftovers and subtracted by splitTree.
func TestProcsBelowWalksOwnTaggedTree(t *testing.T) {
	const self = 100
	j := Job{ID: "j1", Run: "r1"}
	row := func(pid, ppid int, job string) TagProc {
		p := TagProc{PID: pid, PPID: ppid, Start: "s" + strconv.Itoa(pid), Job: job}
		if job != "" {
			p.Run = "r1"
		}
		return p
	}
	table := []TagProc{
		row(1, 0, ""),
		row(self, 1, "j1"),   // supervisor
		row(101, self, "j1"), // own main child
		row(102, 101, "j1"),  // descendant of the main child
		row(103, 102, ""),    // untagged descendant
		row(104, self, ""),   // reparented leftover
		row(105, 104, ""),
		row(200, 101, "j2"), // nested job's supervisor
		row(201, 200, "j2"),
		row(300, 1, "j1"), // not below self
	}
	got := pidsOf(procsBelow(table, self))
	slices.Sort(got)
	if want := []int{101, 102, 103, 104, 105, 200, 201}; !slices.Equal(got, want) {
		t.Fatalf("procsBelow = %v, want %v", got, want)
	}
	below := procsBelow(table, self)
	var left []int
	for _, r := range leftoverRefs(below, self, 101, j) {
		left = append(left, r.PID)
	}
	if want := []int{102, 103, 104, 105}; !slices.Equal(left, want) {
		t.Errorf("leftoverRefs = %v, want %v", left, want)
	}
	include, nested := splitTree(below, self, j.ID)
	if !slices.Equal(include, []int{101, 104}) || !slices.Equal(nested, []int{200}) {
		t.Errorf("splitTree = %v, %v; want [101 104], [200]", include, nested)
	}
}

// TestWalkBelowKeepsOnlyUserProcesses pins the uid filter of the Linux lister:
// a process of another user, and what hangs below it, is neither listed nor
// walked through, matching what listProcs keeps and what can be signalled.
func TestWalkBelowKeepsOnlyUserProcesses(t *testing.T) {
	rows := []procRow{
		{pid: 101, ppid: 100, uid: 1000},
		{pid: 102, ppid: 101, uid: 1000},
		{pid: 110, ppid: 100, uid: 0},    // setuid program
		{pid: 111, ppid: 110, uid: 1000}, // below it
		{pid: 120, ppid: 1, uid: 1000},
	}
	if got := walkBelow(rows, 100, 1000); !slices.Equal(got, []int{101, 102}) {
		t.Errorf("walkBelow = %v, want [101 102]", got)
	}
}

// A job of the same step name that belongs to another run (the scratch dir
// holds jobs of every run) is not stopped by `stop --step`.
func TestStopStepSparesOtherRunsJob(t *testing.T) {
	dir, run := newJobsDir(t), uniqueRun(t)
	_, mine := aliveJob(t, dir, "jm1", run, "build")
	_, theirs := aliveJob(t, dir, "jm2", uniqueRun(t), "build")
	var out, errOut bytes.Buffer
	if c := stopStep(run, []string{dir}, "build", &out, &errOut); c != 0 {
		t.Fatalf("exit %d: %s", c, errOut.String())
	}
	if !gone(mine) {
		t.Error("this run's job was not stopped")
	}
	if !theirs.alive() {
		t.Error("another run's job of the same step was stopped")
	}
	if !strings.Contains(out.String(), "1 jobs") {
		t.Errorf("out=%q", out.String())
	}
}

func TestInfraExit(t *testing.T) {
	code := func(c int) *int { return &c }
	now := time.Now()
	cases := []struct {
		name string
		j    Job
		want bool
	}{
		{"clean exit", Job{Ended: &now, ExitCode: code(0)}, false},
		{"failing exit", Job{Ended: &now, ExitCode: code(1)}, false},
		{"not found 127", Job{Ended: &now, ExitCode: code(127)}, true},
		{"abort 134", Job{Ended: &now, ExitCode: code(134)}, false},
		{"segfault 139", Job{Ended: &now, ExitCode: code(139)}, false},
		{"admission denied", Job{Ended: &now, ExitCode: code(125)}, true},
		{"killed", Job{Ended: &now, ExitCode: code(137)}, true},
		{"terminated", Job{Ended: &now, ExitCode: code(143)}, true},
		{"stale stop", Job{Ended: &now, ExitCode: code(143), Stopped: true}, false},
		{"stopped lost", Job{Stopped: true}, false},
		{"no exit code", Job{Ended: &now}, true},
		{"oom with code", Job{Ended: &now, ExitCode: code(1), OOMKilled: true}, true},
		{"lost", Job{SupervisorPID: 1 << 30, SupervisorStart: "x"}, true},
	}
	for _, c := range cases {
		if got := InfraExit(&c.j); got != c.want {
			t.Errorf("%s: InfraExit = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestStateConstantsMatchState(t *testing.T) {
	now := time.Now()
	code := 3
	if got := State(Job{Ended: &now, ExitCode: &code}, now); got != StateExited+" 3" {
		t.Errorf("exit state %q", got)
	}
	if got := State(Job{Ended: &now, Stopped: true}, now); got != StateStopped {
		t.Errorf("stopped %q", got)
	}
	if got := State(Job{SupervisorPID: 1 << 30, SupervisorStart: "x"}, now); got != StateLost {
		t.Errorf("lost %q", got)
	}
	j, _ := aliveJob(t, newJobsDir(t), "jsc1", uniqueRun(t), "s")
	if got := State(j, now); got != StateRunning {
		t.Errorf("running %q", got)
	}
	j.PID, j.QueuedAt = 0, &now
	if got := State(j, now); got != StateQueued {
		t.Errorf("queued %q", got)
	}
	j.QueuedAt, j.Deadline = nil, now.Add(-time.Second)
	if got := State(j, now); got != StateDeadlineMissed {
		t.Errorf("missed %q", got)
	}
}

func TestExportedExitCodes(t *testing.T) {
	if ExitAdmitDenied != 125 || ExitNotFound != 127 || ExitStopped != 143 {
		t.Errorf("codes %d %d %d", ExitAdmitDenied, ExitNotFound, ExitStopped)
	}
}

// useCrashpadHelper registers the browser helper table the tests rely on.
func useCrashpadHelper(t *testing.T) {
	t.Helper()
	SetSharedHelpers([]SharedHelper{{Helper: "chrome_crashpad_handler", Users: []string{"chrome"}}})
	t.Cleanup(func() { SetSharedHelpers(nil) })
}

func TestRegisterOwnerEnvIgnoresEmptyAndRepeats(t *testing.T) {
	t.Cleanup(func() {
		registryMu.Lock()
		ownerVars = nil
		registryMu.Unlock()
	})
	RegisterOwnerEnv("", "B_PID", "A_PID", "A_PID")
	if got := OwnerEnv(); !slices.Equal(got, []string{"A_PID", "B_PID"}) {
		t.Errorf("OwnerEnv() = %v, want [A_PID B_PID]", got)
	}
}

func TestOwnerEnvConcurrent(t *testing.T) {
	t.Cleanup(func() {
		registryMu.Lock()
		ownerVars = nil
		registryMu.Unlock()
	})
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				RegisterOwnerEnv("C_PID")
				_ = OwnerEnv()
			}
		}()
	}
	wg.Wait()
	if got := OwnerEnv(); !slices.Equal(got, []string{"C_PID"}) {
		t.Errorf("OwnerEnv() = %v, want [C_PID]", got)
	}
}

func TestUnregisteredOwnerVarIsIgnored(t *testing.T) {
	env := []string{"SPINDLE_TEST_HARNESS_PID=" + strconv.Itoa(os.Getpid()), "SPINDLE_TEST_OWNER_ENV="}
	if got, want := ownerOf(t, env), ownerOf(t, nil); got != want {
		t.Errorf("owner = %d, want the generic owner %d", got, want)
	}
}

func TestSharedHelpersDefaultEmpty(t *testing.T) {
	SetSharedHelpers(nil)
	if h := helperOf(TagProc{Exe: "/opt/x/chrome_crashpad_handler"}); h != nil {
		t.Errorf("helperOf with no table = %+v, want nil", h)
	}
	list := []SharedHelper{{Helper: "crashpad", Users: []string{"app"}}}
	SetSharedHelpers(list)
	t.Cleanup(func() { SetSharedHelpers(nil) })
	h := helperOf(TagProc{Exe: "/opt/app/crashpad"})
	if h == nil || !slices.Equal(h.Users, []string{"app"}) {
		t.Fatalf("helperOf = %+v, want users [app]", h)
	}
	list[0].Users[0] = "changed"
	list[0].Helper = "other"
	if h := helperOf(TagProc{Exe: "/opt/app/crashpad"}); h == nil || !slices.Equal(h.Users, []string{"app"}) {
		t.Errorf("caller mutation reached the table: %+v", h)
	}
}
