//go:build windows

package jobs

import (
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"syscall"
)

const (
	createNewProcessGroup          = 0x00000200
	detachedProcess                = 0x00000008
	processQueryLimitedInformation = 0x1000
	stillActive                    = 259
)

// detach starts the supervisor detached from the console that started it.
func detach(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: createNewProcessGroup | detachedProcess}
}

// ownGroup is a no-op here: terminateChild kills the whole tree with taskkill.
func ownGroup(cmd *exec.Cmd) {}

// exitStatus maps a finished child to its exit code.
func exitStatus(ps *os.ProcessState) int {
	if ps == nil {
		return 1
	}
	return ps.ExitCode()
}

// procStart is empty on Windows, so the PID-reuse guard compares "" with "".
func procStart(pid int) string {
	return ""
}

// pidAlive reports whether pid is a running process.
func pidAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	h, err := syscall.OpenProcess(processQueryLimitedInformation, false, uint32(pid))
	if err != nil {
		return false
	}
	defer syscall.CloseHandle(h)
	var code uint32
	if err := syscall.GetExitCodeProcess(h, &code); err != nil {
		return false
	}
	return code == stillActive
}

// usage reports no resource use on Windows.
func usage(ps *os.ProcessState) (peakRSSKB int64, cpuSeconds float64) {
	return 0, 0
}

// terminateSupervisor kills the recorded supervisor tree.
func terminateSupervisor(job Job) error {
	return taskkill(job.SupervisorPID)
}

// terminateChild kills the process tree rooted at the recorded PID. It acts
// only while the supervisor runs: the supervisor holds a handle to the child,
// so Windows cannot reuse the child's PID, and the recorded PID is still the
// child. Without a live supervisor nothing is killed.
func terminateChild(job Job) error {
	if job.PID <= 0 {
		return fmt.Errorf("no recorded pid")
	}
	if !supervisorAlive(job) {
		return nil
	}
	return taskkill(job.PID)
}

func taskkill(pid int) error {
	if pid <= 0 {
		return fmt.Errorf("refusing to taskkill pid %d", pid)
	}
	out, err := exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(pid)).CombinedOutput()
	if err != nil {
		return fmt.Errorf("taskkill %d: %w: %s", pid, err, out)
	}
	return nil
}

// Windows has no subreaper, so there is nothing to reap.
func setSubreaper(on bool) error { return nil }

func startReaper(mainPID int) (stop func()) { return func() {} }

func reapRest() {}
