//go:build darwin

package jobs

import (
	"errors"
	"os"
	"os/exec"
	"unsafe"

	"golang.org/x/sys/unix"
)

const (
	darwinIOPolCmdSet       = 1
	darwinIOPolScopeProcess = 0
	darwinIOPolTypeDisk     = 0
	darwinIOPolThrottle     = 3
	darwinIOPolStandard     = 5
)

type darwinIOPolParam struct {
	scope  int32
	iotype int32
	policy int32
}

func darwinNiceFor(p PriorityHint) int {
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

func darwinIOPolicyFor(p PriorityHint) int32 {
	switch p {
	case PriorityHigh, PriorityUrgent:
		return darwinIOPolStandard
	case PriorityNormal:
		return darwinIOPolThrottle
	default:
		return darwinIOPolThrottle
	}
}

func applyPreStartBudget(_ *exec.Cmd, _ Budget) {}

func applyPlatformBudget(pid int, b Budget) (func(), error) {
	return func() {}, applyProcessPriority(pid, b)
}

func applyProcessPriority(pid int, b Budget) error {
	if err := unix.Setpriority(unix.PRIO_PROCESS, pid, darwinNiceFor(b.Priority)); err != nil {
		if !isIgnorableDarwinPrioErr(err) {
			return err
		}
	}
	// Darwin's iopolicysys applies to the calling process scope.
	if pid == 0 || pid == os.Getpid() {
		param := darwinIOPolParam{
			scope:  darwinIOPolScopeProcess,
			iotype: darwinIOPolTypeDisk,
			policy: darwinIOPolicyFor(b.Priority),
		}
		_, _, errno := unix.Syscall(unix.SYS_IOPOLICYSYS, darwinIOPolCmdSet, uintptr(unsafe.Pointer(&param)), 0)
		if errno != 0 && !isIgnorableDarwinPrioErr(errno) {
			return errno
		}
	}
	return nil
}

func isIgnorableDarwinPrioErr(err error) bool {
	return errors.Is(err, unix.EACCES) ||
		errors.Is(err, unix.EPERM) ||
		errors.Is(err, unix.ESRCH) ||
		errors.Is(err, unix.ENOSYS) ||
		errors.Is(err, unix.EINVAL) ||
		errors.Is(err, unix.ENOTSUP)
}

func probeHostRAMBytes() (uint64, bool) {
	n, err := unix.SysctlUint64("hw.memsize")
	if err != nil || n == 0 {
		return 0, false
	}
	return n, true
}
