//go:build linux

package jobs

import (
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// clockTicks is USER_HZ, the unit of /proc/<pid>/stat start times. It is 100
// on every Linux platform.
const clockTicks = 100

// listProcs lists the live processes of the current user with their tags,
// executable, argv and parent. Zombies are skipped, and a process whose
// environment cannot be read keeps empty tags.
func listProcs() ([]TagProc, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	uid := uint32(os.Getuid())
	btime := bootTime()
	var out []TagProc
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		if u, ok := procUID(pid); !ok || uint32(u) != uid {
			continue
		}
		f, err := readStat(pid)
		if err != nil || len(f) < 20 || f[0] == "Z" || f[0] == "X" {
			continue
		}
		ppid, _ := strconv.Atoi(f[1])
		p := TagProc{PID: pid, PPID: ppid, Start: f[19]}
		if ticks, err := strconv.ParseUint(f[19], 10, 64); err == nil && !btime.IsZero() {
			p.started = btime.Add(time.Duration(ticks) * time.Second / clockTicks)
		}
		p.Exe, _ = os.Readlink("/proc/" + e.Name() + "/exe")
		if b, err := os.ReadFile("/proc/" + e.Name() + "/cmdline"); err == nil && len(b) > 0 {
			p.Argv = strings.Split(strings.TrimSuffix(string(b), "\x00"), "\x00")
		}
		if b, err := os.ReadFile("/proc/" + e.Name() + "/environ"); err == nil {
			applyEnv(&p, strings.Split(string(b), "\x00"))
		}
		out = append(out, p)
	}
	return out, nil
}

// bootTime reads btime from /proc/stat; zero when unknown.
func bootTime() time.Time {
	b, err := os.ReadFile("/proc/stat")
	if err != nil {
		return time.Time{}
	}
	for _, line := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(line, "btime "); ok {
			if sec, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64); err == nil {
				return time.Unix(sec, 0)
			}
		}
	}
	return time.Time{}
}

func procParent(pid int) (int, bool) {
	f, err := readStat(pid)
	if err != nil || len(f) < 2 {
		return 0, false
	}
	ppid, err := strconv.Atoi(f[1])
	return ppid, err == nil
}

func procName(pid int) string {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/comm")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func procUID(pid int) (int, bool) {
	fi, err := os.Stat("/proc/" + strconv.Itoa(pid))
	if err != nil {
		return 0, false
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false
	}
	return int(st.Uid), true
}

// sessionLeader returns the session ID of the current process, which is the
// pid of its session leader.
func sessionLeader() (int, bool) {
	sid, err := unix.Getsid(0)
	return sid, err == nil
}
