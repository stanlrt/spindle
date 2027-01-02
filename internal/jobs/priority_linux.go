//go:build linux

package jobs

import (
	"errors"
	"os"
	"os/exec"

	"golang.org/x/sys/unix"
)

const (
	linuxIOPrioWhoProcess = 1
	linuxIOPrioClassBE    = 2
	linuxIOPrioClassShift = 13
)

func linuxNiceFor(p PriorityHint) int {
	switch p {
	case PriorityNormal:
		return 10
	case PriorityHigh:
		return 5
	case PriorityUrgent:
		return 0
	default:
		return 10
	}
}

func linuxIOPrioFor(p PriorityHint) int {
	level := 6
	switch p {
	case PriorityNormal:
		level = 6
	case PriorityHigh:
		level = 4
	case PriorityUrgent:
		level = 1
	}
	return (linuxIOPrioClassBE << linuxIOPrioClassShift) | level
}

func applyPreStartBudget(_ *exec.Cmd, _ Budget) {}

func applyPlatformBudget(pid int, b Budget) (func(), error) {
	return func() {}, applyProcessPriority(pid, b)
}

func applyProcessPriority(pid int, b Budget) error {
	if err := unix.Setpriority(unix.PRIO_PROCESS, pid, linuxNiceFor(b.Priority)); err != nil {
		if !isIgnorableLinuxPrioErr(err) {
			return err
		}
	}
	_, _, errno := unix.Syscall(unix.SYS_IOPRIO_SET, linuxIOPrioWhoProcess, uintptr(pid), uintptr(linuxIOPrioFor(b.Priority)))
	if errno != 0 && !isIgnorableLinuxPrioErr(errno) {
		return errno
	}
	return nil
}

func isIgnorableLinuxPrioErr(err error) bool {
	return errors.Is(err, unix.EACCES) ||
		errors.Is(err, unix.EPERM) ||
		errors.Is(err, unix.ESRCH) ||
		errors.Is(err, unix.ENOSYS) ||
		errors.Is(err, unix.EINVAL)
}

func probeHostRAMBytes() (uint64, bool) {
	data, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0, false
	}
	return parseMeminfoTotalBytes(data)
}
