//go:build linux

package jobs

import (
	"os"
	"strconv"
	"strings"
)

// treeRSSKB sums the resident set sizes in KB of the job's process tree: the
// processes of group pgid plus pid and its descendants by parent PID.
func treeRSSKB(pid, pgid int) (int64, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return 0, err
	}
	var procs []procInfo
	for _, e := range entries {
		n, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		f, err := readStat(n)
		if err != nil || len(f) < 3 || f[0] == "Z" || f[0] == "X" {
			continue
		}
		ppid, err1 := strconv.Atoi(f[1])
		grp, err2 := strconv.Atoi(f[2])
		if err1 != nil || err2 != nil {
			continue
		}
		procs = append(procs, procInfo{pid: n, ppid: ppid, pgid: grp})
	}
	members := treeMembers(procs, pid, pgid)
	page := int64(os.Getpagesize())
	var sum int64
	for _, p := range members {
		b, err := os.ReadFile("/proc/" + strconv.Itoa(p.pid) + "/statm")
		if err != nil {
			continue // exited since the scan
		}
		f := strings.Fields(string(b))
		if len(f) < 2 {
			continue
		}
		pages, err := strconv.ParseInt(f[1], 10, 64)
		if err != nil {
			continue
		}
		sum += pages * page / 1024
	}
	return sum, nil
}
