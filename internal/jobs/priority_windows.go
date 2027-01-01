//go:build windows

package jobs

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

const windowsPriorityClassMask = uint32(
	windows.IDLE_PRIORITY_CLASS |
		windows.BELOW_NORMAL_PRIORITY_CLASS |
		windows.NORMAL_PRIORITY_CLASS |
		windows.ABOVE_NORMAL_PRIORITY_CLASS |
		windows.HIGH_PRIORITY_CLASS |
		windows.REALTIME_PRIORITY_CLASS,
)

func windowsPriorityClassFor(p PriorityHint) uint32 {
	switch p {
	case PriorityNormal:
		return windows.BELOW_NORMAL_PRIORITY_CLASS
	case PriorityHigh:
		return windows.NORMAL_PRIORITY_CLASS
	case PriorityUrgent:
		return windows.ABOVE_NORMAL_PRIORITY_CLASS
	default:
		return windows.BELOW_NORMAL_PRIORITY_CLASS
	}
}

func applyPreStartBudget(cmd *exec.Cmd, b Budget) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.CreationFlags &^= windowsPriorityClassMask
	cmd.SysProcAttr.CreationFlags |= windowsPriorityClassFor(b.Priority)
}

func applyPlatformBudget(pid int, b Budget) (func(), error) {
	if err := applyProcessPriority(pid, b); err != nil {
		return func() {}, err
	}
	if pid <= 0 || pid == os.Getpid() {
		return func() {}, nil
	}
	proc, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(pid))
	if err != nil {
		return func() {}, nil
	}
	defer windows.CloseHandle(proc)

	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return func() {}, nil
	}
	var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	_, _ = windows.SetInformationJobObject(
		job,
		windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)),
		uint32(unsafe.Sizeof(info)),
	)
	if err := windows.AssignProcessToJobObject(job, proc); err != nil {
		_ = windows.CloseHandle(job)
		return func() {}, nil
	}
	return func() { _ = windows.CloseHandle(job) }, nil
}

func applyProcessPriority(pid int, b Budget) error {
	var h windows.Handle
	var closeHandle bool
	if pid == 0 || pid == os.Getpid() {
		h = windows.CurrentProcess()
	} else {
		var err error
		h, err = windows.OpenProcess(windows.PROCESS_SET_INFORMATION|windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
		if err != nil {
			if isIgnorableWindowsPrioErr(err) {
				return nil
			}
			return err
		}
		closeHandle = true
	}
	if closeHandle {
		defer windows.CloseHandle(h)
	}
	if err := windows.SetPriorityClass(h, windowsPriorityClassFor(b.Priority)); err != nil {
		if !isIgnorableWindowsPrioErr(err) {
			return err
		}
	}
	return nil
}

func isIgnorableWindowsPrioErr(err error) bool {
	return errors.Is(err, windows.ERROR_ACCESS_DENIED) ||
		errors.Is(err, windows.ERROR_INVALID_PARAMETER)
}

type memoryStatusEx struct {
	length               uint32
	memoryLoad           uint32
	totalPhys            uint64
	availPhys            uint64
	totalPageFile        uint64
	availPageFile        uint64
	totalVirtual         uint64
	availVirtual         uint64
	availExtendedVirtual uint64
}

var procGlobalMemoryStatusEx = windows.NewLazySystemDLL("kernel32.dll").NewProc("GlobalMemoryStatusEx")

func probeHostRAMBytes() (uint64, bool) {
	var status memoryStatusEx
	status.length = uint32(unsafe.Sizeof(status))
	r1, _, _ := procGlobalMemoryStatusEx.Call(uintptr(unsafe.Pointer(&status)))
	if r1 == 0 || status.totalPhys == 0 {
		return 0, false
	}
	return status.totalPhys, true
}
