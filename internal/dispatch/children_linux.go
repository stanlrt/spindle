//go:build linux

package dispatch

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	// defaultChildSettle is how long endSessionChildren waits for leftover
	// background commands to finish on their own before sending SIGTERM.
	defaultChildSettle = 500 * time.Millisecond
	// defaultChildTermGrace is how long leftover background commands get to
	// clean up after SIGTERM before SIGKILL is sent.
	defaultChildTermGrace = 5 * time.Second
	// defaultChildKillGrace is how long endSessionChildren waits after SIGKILL
	// before declaring an unkillable process (e.g. D-state or EPERM) busy.
	defaultChildKillGrace = 2 * time.Second
	// defaultChildPoll is the polling interval while waiting for leftover
	// background commands to exit.
	defaultChildPoll = 50 * time.Millisecond
)

func (c childStopConfig) withDefaults() childStopConfig {
	if c.settle <= 0 {
		c.settle = defaultChildSettle
	}
	if c.termGrace <= 0 {
		c.termGrace = defaultChildTermGrace
	}
	if c.killGrace <= 0 {
		c.killGrace = defaultChildKillGrace
	}
	if c.poll <= 0 {
		c.poll = defaultChildPoll
	}
	return c
}

// filterSessionGroups drops empty groups and harnesses that do not read a
// session ID from process environment variables (or that report an ID even on
// an empty environment).
func filterSessionGroups(groups []sessionGroup) []sessionGroup {
	var out []sessionGroup
	for _, g := range groups {
		if g.harness == nil || len(g.ids) == 0 {
			continue
		}
		asked := false
		if g.harness.SessionID(func(string) string { asked = true; return "" }) != "" || !asked {
			continue
		}
		out = append(out, g)
	}
	return out
}

// procStat is the subset of /proc/<pid>/stat needed to identify and safely
// signal a live process without hitting a reused PID.
type procStat struct {
	pid   int
	comm  string
	state string
	ppid  int
	pgrp  int
	start string // field 22: start time in clock ticks since boot
}

type sessionProc struct {
	procStat
	sessionID string
}

type procKey struct {
	pid   int
	start string
}

// childProcOps abstracts process discovery and signaling for unit tests of
// unkillable (D-state / EPERM) processes.
type childProcOps struct {
	ancestors func() (pids, pgrps map[int]struct{})
	scan      func(groups []sessionGroup, exclude map[int]struct{}) ([]sessionProc, error)
	signal    func(p sessionProc, sig syscall.Signal, ancestorPgrps map[int]struct{}) error
}

func defaultChildProcOps() childProcOps {
	return childProcOps{
		ancestors: selfAndAncestors,
		scan:      scanSessionProcs,
		signal:    signalSessionProc,
	}
}

// endSessionChildren waits for and, if needed, terminates leftover background
// child processes whose environment carries any stopped session ID in groups.
// It returns a busyError if any matching process survives past SIGKILL or the
// stop deadline.
func endSessionChildren(ctx context.Context, groups []sessionGroup, cfg childStopConfig) error {
	return endSessionChildrenWith(ctx, groups, cfg, defaultChildProcOps())
}

func endSessionChildrenWith(ctx context.Context, groups []sessionGroup, cfg childStopConfig, ops childProcOps) error {
	groups = filterSessionGroups(groups)
	if len(groups) == 0 {
		return nil
	}
	cfg = cfg.withDefaults()
	ancestors, ancestorPgrps := ops.ancestors()
	scan := func() ([]sessionProc, error) {
		return ops.scan(groups, ancestors)
	}

	procs, err := scan()
	if err != nil {
		return err
	}
	if len(procs) == 0 {
		return nil
	}

	// Phase 1: wait briefly for children that are already exiting on their own.
	procs, err = waitSessionChildren(ctx, cfg.settle, cfg.poll, scan, nil)
	if err != nil || len(procs) == 0 {
		return childStopResult(ctx, procs, err, nil)
	}

	// Phase 2: send SIGTERM and wait the grace period for clean shutdown.
	termed := map[procKey]bool{}
	sigErrs := map[procKey]error{}
	sendNew := func(list []sessionProc, sig syscall.Signal, sent map[procKey]bool) {
		for _, p := range list {
			k := procKey{pid: p.pid, start: p.start}
			if sent[k] {
				continue
			}
			sent[k] = true
			if err := ops.signal(p, sig, ancestorPgrps); err != nil {
				sigErrs[k] = err
			} else {
				delete(sigErrs, k)
			}
		}
	}
	sendNew(procs, syscall.SIGTERM, termed)
	procs, err = waitSessionChildren(ctx, cfg.termGrace, cfg.poll, scan, func(list []sessionProc) {
		sendNew(list, syscall.SIGTERM, termed)
	})
	if err != nil || len(procs) == 0 {
		return childStopResult(ctx, procs, err, sigErrs)
	}

	// Phase 3: send SIGKILL to stragglers and wait for the kernel to reap them.
	killed := map[procKey]bool{}
	sendNew(procs, syscall.SIGKILL, killed)
	procs, err = waitSessionChildren(ctx, cfg.killGrace, cfg.poll, scan, func(list []sessionProc) {
		sendNew(list, syscall.SIGKILL, killed)
	})
	if err != nil || len(procs) == 0 {
		return childStopResult(ctx, procs, err, sigErrs)
	}

	return busyChildrenError(procs, sigErrs)
}

func childStopResult(ctx context.Context, procs []sessionProc, err error, sigErrs map[procKey]error) error {
	if err == nil {
		return nil
	}
	if late(ctx) && len(procs) > 0 {
		return busyChildrenError(procs, sigErrs)
	}
	return err
}

func waitSessionChildren(
	ctx context.Context,
	dur, poll time.Duration,
	scan func() ([]sessionProc, error),
	onLive func([]sessionProc),
) ([]sessionProc, error) {
	deadline := time.Now().Add(dur)
	for {
		procs, err := scan()
		if err != nil || len(procs) == 0 {
			return procs, err
		}
		if onLive != nil {
			onLive(procs)
		}
		rem := time.Until(deadline)
		if rem <= 0 {
			return procs, nil
		}
		if err := pause(ctx, min(poll, rem)); err != nil {
			return procs, err
		}
	}
}

func busyChildrenError(procs []sessionProc, sigErrs map[procKey]error) error {
	var parts []string
	for _, p := range procs {
		desc := fmt.Sprintf("pid %d", p.pid)
		if p.comm != "" {
			desc += " (" + p.comm
			if p.state != "" {
				desc += ", state " + p.state
			}
			desc += ")"
		} else if p.state != "" {
			desc += " (state " + p.state + ")"
		}
		if p.sessionID != "" {
			desc += " of session " + p.sessionID
		}
		if err := sigErrs[procKey{pid: p.pid, start: p.start}]; err != nil {
			desc += fmt.Sprintf(" (%v)", err)
		}
		parts = append(parts, desc)
	}
	return busyError{fmt.Sprintf("background child processes did not end: %s", strings.Join(parts, ", "))}
}

// scanSessionProcs scans /proc for live, current-user processes (excluding self
// and ancestors) whose environment matches any harness+session ID in groups.
func scanSessionProcs(groups []sessionGroup, exclude map[int]struct{}) ([]sessionProc, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	uid := uint32(os.Geteuid())
	var out []sessionProc
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid <= 1 {
			continue
		}
		if _, skip := exclude[pid]; skip {
			continue
		}
		if !procOwnedBy(pid, uid) {
			continue
		}
		st, ok := readProcStat(pid)
		if !ok {
			continue
		}
		env, err := os.ReadFile("/proc/" + e.Name() + "/environ")
		if err != nil || len(env) == 0 {
			continue
		}
		for _, g := range groups {
			id := g.harness.SessionID(func(name string) string {
				return envLookup(env, name)
			})
			if id == "" {
				continue
			}
			if _, match := g.ids[id]; match {
				out = append(out, sessionProc{procStat: st, sessionID: id})
				break
			}
		}
	}
	return out, nil
}

// selfAndAncestors returns the PIDs and process groups of the current process
// and all of its ancestors up to PID 1, so we never signal ourselves or any
// parent process/group.
func selfAndAncestors() (pids, pgrps map[int]struct{}) {
	pids = map[int]struct{}{os.Getpid(): {}}
	pgrps = map[int]struct{}{}
	if pg := syscall.Getpgrp(); pg > 0 {
		pgrps[pg] = struct{}{}
	}
	pid := os.Getpid()
	for range 128 {
		st, ok := readProcStat(pid)
		if !ok {
			break
		}
		if st.pgrp > 0 {
			pgrps[st.pgrp] = struct{}{}
		}
		if st.ppid <= 1 {
			break
		}
		if _, seen := pids[st.ppid]; seen {
			break
		}
		pids[st.ppid] = struct{}{}
		pid = st.ppid
	}
	return pids, pgrps
}

func procOwnedBy(pid int, uid uint32) bool {
	fi, err := os.Stat("/proc/" + strconv.Itoa(pid))
	if err != nil {
		return false
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	return ok && st.Uid == uid
}

// readProcStat reads and parses /proc/<pid>/stat. It returns false for zombies,
// dead processes, or processes that have already exited.
func readProcStat(pid int) (procStat, bool) {
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return procStat{}, false
	}
	return parseProcStat(pid, data)
}

// parseProcStat parses the contents of /proc/<pid>/stat.
func parseProcStat(pid int, data []byte) (procStat, bool) {
	open := bytes.IndexByte(data, '(')
	close := bytes.LastIndexByte(data, ')')
	if open < 0 || close <= open {
		return procStat{}, false
	}
	comm := string(data[open+1 : close])
	fields := strings.Fields(string(data[close+1:]))
	if len(fields) < 20 || fields[0] == "Z" || fields[0] == "X" {
		return procStat{}, false
	}
	ppid, err1 := strconv.Atoi(fields[1])
	pgrp, err2 := strconv.Atoi(fields[2])
	if err1 != nil || err2 != nil {
		return procStat{}, false
	}
	return procStat{
		pid:   pid,
		comm:  comm,
		state: fields[0],
		ppid:  ppid,
		pgrp:  pgrp,
		start: fields[19],
	}, true
}

// envLookup finds the value of name in a NUL-separated /proc/<pid>/environ
// buffer without allocating a map.
func envLookup(environ []byte, name string) string {
	if name == "" || len(environ) == 0 {
		return ""
	}
	for len(environ) > 0 {
		var entry []byte
		if i := bytes.IndexByte(environ, 0); i >= 0 {
			entry, environ = environ[:i], environ[i+1:]
		} else {
			entry, environ = environ, nil
		}
		if len(entry) > len(name) && entry[len(name)] == '=' && string(entry[:len(name)]) == name {
			return string(entry[len(name)+1:])
		}
	}
	return ""
}

// signalSessionProc sends sig to p after re-verifying its start time to guard
// against PID reuse. It signals the whole process group only when p leads its
// own group and that group is not shared with this process or any ancestor.
func signalSessionProc(p sessionProc, sig syscall.Signal, ancestorPgrps map[int]struct{}) error {
	cur, ok := readProcStat(p.pid)
	if !ok || cur.start != p.start {
		return nil
	}
	if cur.pid == cur.pgrp && cur.pgrp == p.pgrp && cur.pgrp > 1 {
		if _, unsafe := ancestorPgrps[p.pgrp]; !unsafe {
			if err := syscall.Kill(-p.pgrp, sig); err != nil && !errors.Is(err, syscall.ESRCH) {
				return err
			}
			return nil
		}
	}
	if err := syscall.Kill(p.pid, sig); err != nil && !errors.Is(err, syscall.ESRCH) {
		return err
	}
	return nil
}
