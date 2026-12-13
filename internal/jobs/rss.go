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
func startSupervisorSampler(self int, jobID string, sc *scopeStats) (stop func() int64) {
	return startSamplerFunc(func() (int64, error) {
		kb, err := supervisorTreeRSSKB(self, jobID)
		if sc != nil {
			sc.sample()
			if sc.peakKB > kb {
				return sc.peakKB, nil
			}
		}
		return kb, err
	})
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
// supervisor's own RSS and the trees of nested jobs are left out.
func supervisorTreeRSSKB(self int, jobID string) (int64, error) {
	procs, err := listBelow(self)
	if err != nil {
		return 0, err
	}
	return sumTreeRSS(procs, self, jobID, func(pid int) (int64, error) { return treeRSSKB(pid, 0) })
}

// sumTreeRSS adds rss(subtree) of every counted direct child of self and
// subtracts the nested jobs' subtrees inside them.
func sumTreeRSS(procs []TagProc, self int, jobID string, rss func(pid int) (int64, error)) (int64, error) {
	include, nested := splitTree(procs, self, jobID)
	var sum int64
	for _, pid := range include {
		kb, err := rss(pid)
		if err != nil {
			return 0, err
		}
		sum += kb
	}
	for _, pid := range nested {
		kb, err := rss(pid)
		if err != nil {
			return 0, err
		}
		sum -= kb
	}
	return max(sum, 0), nil
}
