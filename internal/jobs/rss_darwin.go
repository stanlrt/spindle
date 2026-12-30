//go:build darwin

package jobs

import (
	"context"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// treeRSSKB sums the resident set sizes in KB of the job's process tree: the
// processes of group pgid plus pid and its descendants by parent PID. It runs
// one ps per call; ps reports rss in KB.
func treeRSSKB(pid, pgid int) (int64, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "ps", "-A", "-o", "pid=,ppid=,pgid=,rss=").Output()
	if err != nil {
		return 0, err
	}
	return sumRSSKB(parsePS(string(out)), pid, pgid), nil
}

func parsePS(out string) []procInfo {
	var procs []procInfo
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) < 4 {
			continue
		}
		var v [4]int64
		ok := true
		for i := range v {
			n, err := strconv.ParseInt(f[i], 10, 64)
			if err != nil {
				ok = false
				break
			}
			v[i] = n
		}
		if ok {
			procs = append(procs, procInfo{pid: int(v[0]), ppid: int(v[1]), pgid: int(v[2]), rssKB: v[3]})
		}
	}
	return procs
}
