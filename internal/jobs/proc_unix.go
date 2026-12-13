//go:build unix

package jobs

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const groupPoll = 50 * time.Millisecond

// stopGrace is how long Stop waits after SIGTERM before it sends SIGKILL.
const stopGrace = 5 * time.Second

// detach starts the supervisor in a new session, so it survives the spindle
// command that started it.
func detach(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}

// ownGroup gives the child its own process group, whose ID is its PID.
func ownGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

// exitStatus maps a finished child to an exit code. A signal exit becomes
// 128+signal.
func exitStatus(ps *os.ProcessState) int {
	if ps == nil {
		return 1
	}
	if ws, ok := ps.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		return 128 + int(ws.Signal())
	}
	return ps.ExitCode()
}

// readStat returns the fields of /proc/<pid>/stat after the command name.
// Index 0 is the state (field 3), index 2 the process group (field 5) and
// index 19 the start time (field 22).
func readStat(pid int) ([]string, error) {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return nil, err
	}
	i := bytes.LastIndexByte(b, ')')
	if i < 0 {
		return nil, errors.New("jobs: malformed stat file")
	}
	return strings.Fields(string(b[i+1:])), nil
}

// procStart returns a token that is stable for the life of pid, or "" when
// it is unknown.
func procStart(pid int) string {
	if pid <= 0 {
		return ""
	}
	if runtime.GOOS == "linux" {
		f, err := readStat(pid)
		if err != nil || len(f) < 20 {
			return ""
		}
		return f[19]
	}
	return startOther(pid)
}

// startOther is the start token on platforms without /proc. darwin replaces it
// with the kernel's microsecond start time; the others read `ps`, which has
// one-second resolution.
var startOther = func(pid int) string {
	out, err := exec.Command("ps", "-o", "lstart=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// zombie reports whether pid has exited but is not yet reaped. Linux only:
// elsewhere the check reads nothing and reports false.
func zombie(pid int) bool {
	f, err := readStat(pid)
	return err == nil && len(f) > 0 && (f[0] == "Z" || f[0] == "X")
}

// pidAlive reports whether pid is a running process. Zombies count as gone.
func pidAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	if err != nil && !errors.Is(err, syscall.EPERM) {
		return false
	}
	return !zombie(pid)
}

// groupAlive reports whether the process group pgid has a live (non-zombie)
// member.
func groupAlive(pgid int) bool {
	if pgid <= 1 {
		return false
	}
	err := syscall.Kill(-pgid, 0)
	if errors.Is(err, syscall.ESRCH) {
		return false
	}
	if runtime.GOOS != "linux" {
		return true
	}
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return true
	}
	want := strconv.Itoa(pgid)
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		f, err := readStat(pid)
		if err != nil || len(f) < 3 {
			continue
		}
		if f[2] == want && f[0] != "Z" && f[0] != "X" {
			return true
		}
	}
	return false
}

// signalGroup sends sig to the process group pgid. Signal 0 is never sent to
// our own group: pgid must be above 1.
func signalGroup(pgid int, sig syscall.Signal) error {
	if pgid <= 1 {
		return fmt.Errorf("jobs: refusing to signal process group %d", pgid)
	}
	err := syscall.Kill(-pgid, sig)
	if err != nil && !errors.Is(err, syscall.ESRCH) {
		return err
	}
	return nil
}

// usage returns the peak resident set size in KB and the user plus system CPU
// seconds of a finished child. Linux reports Maxrss in KB and darwin in bytes.
func usage(ps *os.ProcessState) (peakRSSKB int64, cpuSeconds float64) {
	if ps == nil {
		return 0, 0
	}
	ru, ok := ps.SysUsage().(*syscall.Rusage)
	if !ok || ru == nil {
		return 0, 0
	}
	peak := int64(ru.Maxrss)
	if runtime.GOOS == "darwin" {
		peak /= 1024
	}
	return peak, timevalSeconds(ru.Utime) + timevalSeconds(ru.Stime)
}

func timevalSeconds(t syscall.Timeval) float64 {
	return float64(t.Sec) + float64(t.Usec)/1e6
}

// terminateSupervisor sends SIGTERM to the recorded supervisor PID. The caller
// has checked that it is alive.
func terminateSupervisor(job Job) error {
	if job.SupervisorPID <= 1 {
		return fmt.Errorf("jobs: refusing to signal supervisor pid %d", job.SupervisorPID)
	}
	err := syscall.Kill(job.SupervisorPID, syscall.SIGTERM)
	if err != nil && !errors.Is(err, syscall.ESRCH) {
		return err
	}
	return nil
}

// terminateChild ends the process group recorded for job: SIGTERM, then
// SIGKILL after the grace period. It refuses when the child's start time was
// never recorded, because then the PID cannot be checked.
func terminateChild(job Job) error {
	if job.ChildStart == "" {
		return errors.New("child start time not recorded; refusing to signal")
	}
	if err := signalGroup(job.PGID, syscall.SIGTERM); err != nil {
		return err
	}
	if waitGroupGone(job.PGID, stopGrace) {
		return nil
	}
	if err := signalGroup(job.PGID, syscall.SIGKILL); err != nil {
		return err
	}
	if waitGroupGone(job.PGID, stopGrace) {
		return nil
	}
	return fmt.Errorf("process group %d still alive after SIGKILL", job.PGID)
}

func waitGroupGone(pgid int, limit time.Duration) bool {
	deadline := time.Now().Add(limit)
	for groupAlive(pgid) {
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(groupPoll)
	}
	return true
}

// setSubreaper marks this process as a child subreaper (on) or clears the
// mark (off), so double-forked and setsid descendants reparent to it. Only
// Linux has the mechanism; tag_linux.go replaces this no-op.
var setSubreaper = func(on bool) error { return nil }

// reapZombies reaps every zombie child of self except mainPID, by pid. It
// never waits on -1: the main child's status belongs to the supervisor's own
// wait, which records the exit code and peak memory. Linux only.
func reapZombies(self, mainPID int) {
	if runtime.GOOS != "linux" {
		return
	}
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return
	}
	want := strconv.Itoa(self)
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid == mainPID || pid == self {
			continue
		}
		f, err := readStat(pid)
		if err != nil || len(f) < 2 || f[0] != "Z" || f[1] != want {
			continue
		}
		var ws syscall.WaitStatus
		for {
			_, err := syscall.Wait4(pid, &ws, syscall.WNOHANG, nil)
			if err != syscall.EINTR {
				break
			}
		}
	}
}

// reapRest reaps every remaining zombie child until none is left. Call it
// only after the main child's wait has returned.
func reapRest() {
	var ws syscall.WaitStatus
	for {
		pid, err := syscall.Wait4(-1, &ws, syscall.WNOHANG, nil)
		if err == syscall.EINTR {
			continue
		}
		if err != nil || pid <= 0 {
			return
		}
	}
}

// startReaper reaps reparented zombies on every SIGCHLD while the main child
// runs, never touching mainPID. The returned stop function ends the
// goroutine and waits for it.
func startReaper(mainPID int) (stop func()) {
	if runtime.GOOS != "linux" {
		return func() {}
	}
	self := os.Getpid()
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, syscall.SIGCHLD)
	quit := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		reapZombies(self, mainPID)
		for {
			select {
			case <-quit:
				return
			case <-ch:
				reapZombies(self, mainPID)
			}
		}
	}()
	return func() {
		signal.Stop(ch)
		close(quit)
		<-done
	}
}
