package jobs

import (
	"slices"
	"strconv"
	"strings"
)

// lockEntry is one line of /proc/locks. Blocked marks a request that waits
// (the "->" lines); Dev is MAJ:MIN as printed and Ino the inode in decimal. A
// PID of -1 is an open file description lock, which has no owning process.
type lockEntry struct {
	Blocked bool
	Type    string
	PID     int
	Dev     string
	Ino     uint64
}

// parseLocks parses the text of /proc/locks. Each line reads
// `N: [->] TYPE ADVISORY|MANDATORY READ|WRITE PID MAJ:MIN:INO START END`.
// Malformed lines are skipped.
func parseLocks(text string) []lockEntry {
	var out []lockEntry
	for _, line := range strings.Split(text, "\n") {
		f := strings.Fields(line)
		if len(f) == 0 || !strings.HasSuffix(f[0], ":") {
			continue
		}
		f = f[1:]
		var e lockEntry
		if len(f) > 0 && f[0] == "->" {
			e.Blocked = true
			f = f[1:]
		}
		if len(f) < 7 {
			continue
		}
		pid, err := strconv.Atoi(f[3])
		if err != nil {
			continue
		}
		i := strings.LastIndexByte(f[4], ':')
		if i <= 0 || strings.Count(f[4], ":") != 2 {
			continue
		}
		ino, err := strconv.ParseUint(f[4][i+1:], 10, 64)
		if err != nil {
			continue
		}
		e.Type, e.PID, e.Dev, e.Ino = f[0], pid, f[4][:i], ino
		out = append(out, e)
	}
	return out
}

// fdinfoIno returns the inode from the `ino:` line of a /proc/<pid>/fdinfo/<fd>
// file.
func fdinfoIno(text string) (uint64, bool) {
	for _, line := range strings.Split(text, "\n") {
		if v, ok := strings.CutPrefix(line, "ino:"); ok {
			ino, err := strconv.ParseUint(strings.TrimSpace(v), 10, 64)
			return ino, err == nil
		}
	}
	return 0, false
}

// fdinfoHasLock reports whether a fdinfo file carries a `lock:` line, which
// the kernel prints for a descriptor that holds a lock.
func fdinfoHasLock(text string) bool {
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, "lock:") {
			return true
		}
	}
	return false
}

// procView is what describeWaits reads about processes. Each function returns
// the empty value when the field cannot be read.
type procView struct {
	Comm      func(pid int) string
	Wchan     func(pid int) string
	LockPath  func(pid int, ino uint64) string
	Alive     func(pid int) bool
	FDHolders func(ino uint64) []int
}

// maxWaitLeaves caps how many leaf processes describeWaits names.
const maxWaitLeaves = 3

// describeWaits names what the job's processes (in) wait on. A lock wait of a
// process in the set wins; otherwise it names the kernel wait channel of up
// to maxWaitLeaves leaves. Parts are joined with "; ".
func describeWaits(locks []lockEntry, in map[int]bool, leaves []int, p procView) string {
	var waiters []lockEntry
	for _, e := range locks {
		if e.Blocked && in[e.PID] {
			waiters = append(waiters, e)
		}
	}
	slices.SortStableFunc(waiters, func(a, b lockEntry) int { return a.PID - b.PID })
	var parts []string
	for _, w := range waiters {
		parts = append(parts, describeLockWait(w, locks, in, p))
	}
	if len(parts) == 0 {
		sorted := slices.Clone(leaves)
		slices.Sort(sorted)
		if len(sorted) > maxWaitLeaves {
			sorted = sorted[:maxWaitLeaves]
		}
		for _, pid := range sorted {
			name := procLabel(pid, p)
			if wc := p.Wchan(pid); wc == "" || wc == "0" {
				parts = append(parts, name+" is running")
			} else {
				parts = append(parts, name+" waits in "+wc)
			}
		}
	}
	return strings.Join(parts, "; ")
}

// describeLockWait names one blocked lock request and the process that holds
// the lock it waits for.
func describeLockWait(w lockEntry, locks []lockEntry, in map[int]bool, p procView) string {
	path := p.LockPath(w.PID, w.Ino)
	if path == "" {
		path = "inode " + w.Dev + ":" + strconv.FormatUint(w.Ino, 10)
	}
	s := procLabel(w.PID, p) + " waits for " + strings.ToLower(w.Type) + " lock on " + path
	holder := -1
	for i, e := range locks {
		if !e.Blocked && e.Dev == w.Dev && e.Ino == w.Ino {
			holder = i
			break
		}
	}
	if holder < 0 {
		return s + " held by an unknown process"
	}
	h := locks[holder].PID
	if p.Alive(h) {
		return s + " held by " + procLabel(h, p) + ", " + jobSide(h, in)
	}
	s += " held by pid " + strconv.Itoa(h) + " (gone)"
	var open []string
	for _, fd := range p.FDHolders(w.Ino) {
		open = append(open, procLabel(fd, p)+", "+jobSide(fd, in))
	}
	if len(open) > 0 {
		s += ", lock still open in " + strings.Join(open, ", ")
	}
	return s
}

func procLabel(pid int, p procView) string {
	return "pid " + strconv.Itoa(pid) + " (" + p.Comm(pid) + ")"
}

func jobSide(pid int, in map[int]bool) string {
	if in[pid] {
		return "inside this job"
	}
	return "outside this job"
}
