package jobs

import "time"

// rssSampleEvery is how often the supervisor samples the job's process tree.
// One sample is also taken at start.
var rssSampleEvery = 500 * time.Millisecond

// procInfo is one row of a process table scan.
type procInfo struct {
	pid, ppid, pgid int
	rssKB           int64
}

// treeMembers returns the rows that belong to the job: every process in
// group pgid, plus pid and every descendant of pid by parent PID. The
// descendant walk keeps a child that left the group with setpgid or setsid.
func treeMembers(procs []procInfo, pid, pgid int) []procInfo {
	children := make(map[int][]int, len(procs))
	byPID := make(map[int]procInfo, len(procs))
	for _, p := range procs {
		byPID[p.pid] = p
		children[p.ppid] = append(children[p.ppid], p.pid)
	}
	in := map[int]bool{}
	if pgid > 1 {
		for _, p := range procs {
			if p.pgid == pgid {
				in[p.pid] = true
			}
		}
	}
	seen := map[int]bool{}
	queue := []int{pid}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		if seen[cur] {
			continue
		}
		seen[cur] = true
		if _, ok := byPID[cur]; ok {
			in[cur] = true
		}
		queue = append(queue, children[cur]...)
	}
	var out []procInfo
	for id := range in {
		out = append(out, byPID[id])
	}
	return out
}

// sumRSSKB totals the resident sizes of the tree's members.
func sumRSSKB(procs []procInfo, pid, pgid int) int64 {
	var sum int64
	for _, p := range treeMembers(procs, pid, pgid) {
		sum += p.rssKB
	}
	return sum
}

// startSampler samples the tree of pid and pgid every rssSampleEvery. The
// returned stop function ends the goroutine, waits for it and returns the
// peak sum in KB. Call it once, after the child has exited.
func startSampler(pid, pgid int) (stop func() int64) {
	quit := make(chan struct{})
	done := make(chan struct{})
	var peak int64
	every := rssSampleEvery
	go func() {
		defer close(done)
		t := time.NewTicker(every)
		defer t.Stop()
		sample := func() {
			if kb, err := treeRSSKB(pid, pgid); err == nil && kb > peak {
				peak = kb
			}
		}
		sample()
		for {
			select {
			case <-quit:
				return
			case <-t.C:
				sample()
			}
		}
	}()
	return func() int64 {
		close(quit)
		<-done
		return peak
	}
}
