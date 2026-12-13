//go:build unix

package jobs

import (
	"os"
	"strconv"
	"syscall"
)

// fdScanLimit caps the fallback scan when no descriptor directory exists.
const fdScanLimit = 65536

// MarkCloseOnExec marks every open file descriptor from 3 up close-on-exec,
// so no process spindle starts (a supervisor, a job's child, a git child)
// inherits a descriptor the caller handed down. The usual case is a lock file
// from `flock LOCK spindle run -- CMD`: a job that kept it would hold the
// caller's lock for the job's whole life. Call it first thing in a process
// entry point.
func MarkCloseOnExec() {
	for _, dir := range []string{"/proc/self/fd", "/dev/fd"} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if fd, err := strconv.Atoi(e.Name()); err == nil && fd >= 3 {
				syscall.CloseOnExec(fd)
			}
		}
		return
	}
	limit := fdScanLimit
	var rl syscall.Rlimit
	if syscall.Getrlimit(syscall.RLIMIT_NOFILE, &rl) == nil && uint64(rl.Cur) < uint64(limit) {
		limit = int(rl.Cur)
	}
	for fd := 3; fd < limit; fd++ {
		syscall.CloseOnExec(fd)
	}
}
