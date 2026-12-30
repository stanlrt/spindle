//go:build unix

package jobs

import (
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"syscall"
	"testing"
	"time"
)

// memHolderMain runs in a re-executed test binary. SPINDLE_TEST_MEM is the
// MB to hold. With SPINDLE_TEST_KIDS=k it forks k holders and waits for them
// instead of holding memory itself; SPINDLE_TEST_SETSID=1 puts each kid in
// its own session. SPINDLE_TEST_HOLD_MS is how long to live.
func memHolderMain() {
	mb, _ := strconv.Atoi(os.Getenv("SPINDLE_TEST_MEM"))
	kids, _ := strconv.Atoi(os.Getenv("SPINDLE_TEST_KIDS"))
	hold, _ := strconv.Atoi(os.Getenv("SPINDLE_TEST_HOLD_MS"))
	if kids > 0 {
		var cmds []*exec.Cmd
		for i := 0; i < kids; i++ {
			c := exec.Command(os.Args[0], "-test.run=^$")
			c.Env = append(os.Environ(), "SPINDLE_TEST_KIDS=0")
			if os.Getenv("SPINDLE_TEST_SETSID") == "1" {
				c.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
			}
			if err := c.Start(); err != nil {
				os.Exit(3)
			}
			cmds = append(cmds, c)
		}
		for _, c := range cmds {
			_ = c.Wait()
		}
		os.Exit(0)
	}
	buf := make([]byte, mb<<20)
	for i := 0; i < len(buf); i += 4096 {
		buf[i] = 1
	}
	time.Sleep(time.Duration(hold) * time.Millisecond)
	runtime.KeepAlive(buf)
	os.Exit(0)
}

// memJob runs the holder as a supervised job and returns the recorded peak.
func memJob(t *testing.T, kids int, setsid bool) int64 {
	t.Helper()
	jobsDir := newJobsDir(t)
	argv := []string{"env", "SPINDLE_TEST_MEM=60", "SPINDLE_TEST_HOLD_MS=2000",
		"SPINDLE_TEST_KIDS=" + strconv.Itoa(kids)}
	if setsid {
		argv = append(argv, "SPINDLE_TEST_SETSID=1")
	}
	argv = append(argv, os.Args[0], "-test.run=^$")
	id, done := superviseInProcess(t, jobsDir, argv, time.Minute)
	t.Cleanup(func() { checkGroupGone(t, jobsDir, id) })
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("supervise did not return")
	}
	j := waitEnded(t, jobsDir, id)
	if j.ExitCode == nil || *j.ExitCode != 0 {
		t.Fatalf("job exit = %v, want 0", j.ExitCode)
	}
	return j.PeakRSSKB
}

// checkGroupGone fails when the job's recorded process group still has a
// member, and kills that group. The supervisor is this process, so it is
// never signalled.
func checkGroupGone(t *testing.T, jobsDir, id string) {
	job, err := Get(jobsDir, id)
	if err != nil || job.PGID <= 1 {
		return
	}
	if !waitUntil(3*time.Second, func() bool { return !groupAlive(job.PGID) }) {
		t.Errorf("job %s left process group %d alive", id, job.PGID)
		_ = syscall.Kill(-job.PGID, syscall.SIGKILL)
	}
}

func fastSampling(t *testing.T) {
	old := rssSampleEvery
	rssSampleEvery = 100 * time.Millisecond
	t.Cleanup(func() { rssSampleEvery = old })
}

func requireSampler(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("no tree sampler on this OS")
	}
}

func TestPeakRSSCountsProcessTree(t *testing.T) {
	requireSampler(t)
	fastSampling(t)
	single := memJob(t, 0, false)
	tree := memJob(t, 3, false)
	t.Logf("single=%d KB tree=%d KB", single, tree)
	if single <= 0 {
		t.Fatalf("single peak = %d", single)
	}
	if float64(tree) < 1.7*float64(single) {
		t.Errorf("tree peak %d KB < 1.7 x single %d KB", tree, single)
	}
}

// A kid that calls setsid leaves the job's group; the ppid walk still counts it.
func TestPeakRSSCountsSetsidChildren(t *testing.T) {
	requireSampler(t)
	fastSampling(t)
	single := memJob(t, 0, false)
	tree := memJob(t, 3, true)
	t.Logf("single=%d KB setsid tree=%d KB", single, tree)
	if float64(tree) < 1.7*float64(single) {
		t.Errorf("setsid tree peak %d KB < 1.7 x single %d KB", tree, single)
	}
}

func TestSamplerStopsWithSupervise(t *testing.T) {
	fastSampling(t)
	before := runtime.NumGoroutine()
	jobsDir := newJobsDir(t)
	id, done := superviseInProcess(t, jobsDir, []string{"sleep", "0.5"}, time.Minute)
	t.Cleanup(func() { checkGroupGone(t, jobsDir, id) })
	<-done
	if !waitUntil(5*time.Second, func() bool { return runtime.NumGoroutine() <= before }) {
		t.Errorf("goroutines: %d before, %d after Supervise", before, runtime.NumGoroutine())
	}
}

func TestSamplerStopJoins(t *testing.T) {
	requireSampler(t)
	fastSampling(t)
	stop := startSampler(os.Getpid(), 0)
	time.Sleep(250 * time.Millisecond)
	if peak := stop(); peak <= 0 {
		t.Errorf("peak of own process = %d KB, want > 0", peak)
	}
}

func TestTreeMembers(t *testing.T) {
	procs := []procInfo{
		{pid: 10, ppid: 1, pgid: 10, rssKB: 1},   // job child
		{pid: 11, ppid: 10, pgid: 10, rssKB: 2},  // same group
		{pid: 12, ppid: 10, pgid: 12, rssKB: 4},  // left the group
		{pid: 13, ppid: 12, pgid: 13, rssKB: 8},  // its child
		{pid: 14, ppid: 1, pgid: 10, rssKB: 16},  // reparented, same group
		{pid: 15, ppid: 11, pgid: 15, rssKB: 64}, // setsid under an in-group child
		{pid: 20, ppid: 1, pgid: 20, rssKB: 32},  // unrelated
	}
	if got := sumRSSKB(procs, 10, 10); got != 95 {
		t.Errorf("sum = %d, want 95", got)
	}
}
