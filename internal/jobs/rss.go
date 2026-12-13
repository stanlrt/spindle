package jobs

import (
	"slices"
	"time"
)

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
	return startSamplerFunc(func() (int64, error) { return treeRSSKB(pid, pgid) })
}

// startSupervisorSampler samples the tree below the supervisor self, which
// is the subreaper of the job's descendants. With a scope (sc not nil) every
// sample also reads the scope's memory files, and the peak is the larger of
// the tree's RSS and the scope's anon + shmem. sc is read only after stop.
// stop returns two peaks: the job's own (nested jobs' trees left out) and the
// total (nested jobs' trees counted), which is what the job's reservation
// must cover.
func startSupervisorSampler(self int, jobID string, sc *scopeStats) (stop func() (own, total int64)) {
	var totalPeak int64
	inner := startSamplerFunc(func() (int64, error) {
		kb, all, err := supervisorTreeRSSKB(self, jobID)
		if sc != nil {
			sc.sample()
			if sc.peakKB > kb {
				all += sc.peakKB - kb
				kb = sc.peakKB
			}
		}
		// Only the sampler goroutine writes it, and stop joins it first.
		totalPeak = max(totalPeak, all)
		return kb, err
	})
	return func() (int64, int64) {
		own := inner()
		return own, max(own, totalPeak)
	}
}

// startSamplerFunc calls measure at start and every rssSampleEvery, and
// keeps the peak.
func startSamplerFunc(measure func() (int64, error)) (stop func() int64) {
	quit := make(chan struct{})
	done := make(chan struct{})
	var peak int64
	every := rssSampleEvery
	go func() {
		defer close(done)
		t := time.NewTicker(every)
		defer t.Stop()
		sample := func() {
			if kb, err := measure(); err == nil && kb > peak {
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

// splitTree splits the tree below the supervisor self for the sampler:
// include lists the direct children whose subtrees count, nested the
// topmost processes inside those subtrees that carry another job's tag
// (a nested job's supervisor), whose subtrees must not count twice. A direct
// child of another job is in neither list.
func splitTree(procs []TagProc, self int, jobID string) (include, nested []int) {
	children := map[int][]TagProc{}
	for _, p := range procs {
		children[p.PPID] = append(children[p.PPID], p)
	}
	other := func(p TagProc) bool { return p.Job != "" && p.Job != jobID }
	seen := map[int]bool{self: true}
	for _, c := range children[self] {
		if other(c) {
			continue
		}
		include = append(include, c.PID)
		queue := []int{c.PID}
		seen[c.PID] = true
		for len(queue) > 0 {
			cur := queue[0]
			queue = queue[1:]
			for _, d := range children[cur] {
				if seen[d.PID] {
					continue
				}
				seen[d.PID] = true
				if other(d) {
					nested = append(nested, d.PID)
					continue
				}
				queue = append(queue, d.PID)
			}
		}
	}
	slices.Sort(include)
	slices.Sort(nested)
	return include, nested
}

// supervisorTreeRSSKB sums the resident sizes of everything below the
// supervisor self: its child and the descendants that reparented to it. The
// supervisor's own RSS is left out. own leaves the trees of nested jobs out
// too; total counts them.
func supervisorTreeRSSKB(self int, jobID string) (own, total int64, err error) {
	procs, err := listBelow(self)
	if err != nil {
		return 0, 0, err
	}
	return sumTreeRSSBoth(procs, self, jobID, func(pid int) (int64, error) { return treeRSSKB(pid, 0) })
}

// sumTreeRSS adds rss(subtree) of every counted direct child of self and
// subtracts the nested jobs' subtrees inside them.
func sumTreeRSS(procs []TagProc, self int, jobID string, rss func(pid int) (int64, error)) (int64, error) {
	own, _, err := sumTreeRSSBoth(procs, self, jobID, rss)
	return own, err
}

// sumTreeRSSBoth is sumTreeRSS that also returns the total with the nested
// jobs' subtrees counted.
func sumTreeRSSBoth(procs []TagProc, self int, jobID string, rss func(pid int) (int64, error)) (own, total int64, err error) {
	include, nested := splitTree(procs, self, jobID)
	for _, pid := range include {
		kb, err := rss(pid)
		if err != nil {
			return 0, 0, err
		}
		total += kb
	}
	own = total
	// A nested job's supervisor whose CLI exited is adopted by self: a direct
	// child of another job. Its tree is in the total only.
	for _, p := range procs {
		if p.PPID == self && p.Job != "" && p.Job != jobID {
			kb, err := rss(p.PID)
			if err != nil {
				return 0, 0, err
			}
			total += kb
		}
	}
	for _, pid := range nested {
		kb, err := rss(pid)
		if err != nil {
			return 0, 0, err
		}
		own -= kb
	}
	return max(own, 0), total, nil
}
