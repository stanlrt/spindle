//go:build linux

package jobs

import (
	"os"
	"slices"
	"strconv"
	"strings"
)

// WaitsOn returns one line naming what the processes wait on: a lock and its
// holder when one of them blocks on a lock, else the kernel wait channel of
// the leaf processes. It returns "" when nothing is readable. It only reads
// /proc; it signals nothing and never fails.
func WaitsOn(pids []int) string {
	if len(pids) == 0 {
		return ""
	}
	var locks []lockEntry
	if b, err := os.ReadFile("/proc/locks"); err == nil {
		locks = parseLocks(string(b))
	}
	in := make(map[int]bool, len(pids))
	for _, pid := range pids {
		in[pid] = true
	}
	return describeWaits(locks, in, waitLeaves(pids, in), procView{
		Comm:      procName,
		Wchan:     procWchan,
		LockPath:  procLockPath,
		Alive:     pidAlive,
		FDHolders: lockFDHolders,
	})
}

// waitLeaves returns the live pids that have no child among pids.
func waitLeaves(pids []int, in map[int]bool) []int {
	parents := make(map[int]bool, len(pids))
	for _, pid := range pids {
		// A zombie child does not make its parent a non-leaf: it is dropped
		// below, and its parent would be lost with it.
		if !pidAlive(pid) {
			continue
		}
		if ppid, ok := procParent(pid); ok && in[ppid] {
			parents[ppid] = true
		}
	}
	var out []int
	for _, pid := range pids {
		if !parents[pid] && pidAlive(pid) {
			out = append(out, pid)
		}
	}
	return out
}

// procWchan reads the kernel function pid sleeps in; "" when unreadable.
func procWchan(pid int) string {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/wchan")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// procLockPath returns the path of the descriptor of pid open on inode ino,
// or "".
func procLockPath(pid int, ino uint64) string {
	path := ""
	scanFdinfo(pid, func(fd, text string) bool {
		if got, ok := fdinfoIno(text); ok && got == ino {
			if p, err := os.Readlink("/proc/" + strconv.Itoa(pid) + "/fd/" + fd); err == nil {
				path = p
				return false
			}
		}
		return true
	})
	return path
}

// lockFDHolders lists the user's processes that hold a lock through a
// descriptor open on inode ino: the fdinfo matches the inode and carries a
// `lock:` line.
func lockFDHolders(ino uint64) []int {
	procs, err := listProcs()
	if err != nil {
		return nil
	}
	var out []int
	for _, pr := range procs {
		scanFdinfo(pr.PID, func(_, text string) bool {
			if got, ok := fdinfoIno(text); ok && got == ino && fdinfoHasLock(text) {
				out = append(out, pr.PID)
				return false
			}
			return true
		})
	}
	slices.Sort(out)
	return out
}

// scanFdinfo calls visit with each fd number and fdinfo text of pid until
// visit returns false. Unreadable entries are skipped.
func scanFdinfo(pid int, visit func(fd, text string) bool) {
	dir := "/proc/" + strconv.Itoa(pid) + "/fdinfo/"
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		b, err := os.ReadFile(dir + e.Name())
		if err != nil {
			continue
		}
		if !visit(e.Name(), string(b)) {
			return
		}
	}
}

// treeCPUTicks sums utime+stime+cutime+cstime (stat fields 14-17) over pids,
// in clock ticks. A pid that is gone adds 0.
func treeCPUTicks(pids []int) (ticks uint64, ok bool) {
	for _, pid := range pids {
		f, err := readStat(pid)
		if err != nil || len(f) < 15 {
			continue
		}
		for _, v := range f[11:15] {
			if n, err := strconv.ParseUint(v, 10, 64); err == nil {
				ticks += n
			}
		}
	}
	return ticks, true
}
