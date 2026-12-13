//go:build darwin

package jobs

import (
	"os"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// zombieState is the kinfo_proc p_stat of a process that has exited but is
// not reaped (SZOMB).
const zombieState = 5

// listProcs lists the live processes of the current user. Argv and the
// environment come from kern.procargs2, never from `ps eww`. Every process gets
// its start token from the same kernel record, so a process that scrubbed its
// environment can still be matched and signalled by pid plus start token.
func listProcs() ([]TagProc, error) {
	kps, err := unix.SysctlKinfoProcSlice("kern.proc.all")
	if err != nil {
		return nil, err
	}
	uid := uint32(os.Getuid())
	var out []TagProc
	for _, kp := range kps {
		pid := int(kp.Proc.P_pid)
		if kp.Eproc.Ucred.Uid != uid || kp.Proc.P_stat == zombieState || pid <= 0 {
			continue
		}
		p := TagProc{PID: pid, PPID: int(kp.Eproc.Ppid)}
		p.Start = timevalToken(int64(kp.Proc.P_starttime.Sec), int64(kp.Proc.P_starttime.Usec))
		p.started = time.Unix(int64(kp.Proc.P_starttime.Sec), int64(kp.Proc.P_starttime.Usec)*1000)
		if buf, err := unix.SysctlRaw("kern.procargs2", pid); err == nil {
			exe, argv, env := parseProcArgs2(buf)
			p.Exe, p.Argv = exe, argv
			applyEnv(&p, env)
		}
		out = append(out, p)
	}
	return out, nil
}

func init() { startOther = darwinStart }

// darwinStart is the start token of pid, from kern.proc.pid.
func darwinStart(pid int) string {
	kp, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil || int(kp.Proc.P_pid) != pid {
		return ""
	}
	return timevalToken(int64(kp.Proc.P_starttime.Sec), int64(kp.Proc.P_starttime.Usec))
}

func procParent(pid int) (int, bool) {
	kp, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil || int(kp.Proc.P_pid) != pid {
		return 0, false
	}
	return int(kp.Eproc.Ppid), true
}

func procName(pid int) string {
	kp, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil {
		return ""
	}
	b := make([]byte, 0, len(kp.Proc.P_comm))
	for _, c := range kp.Proc.P_comm {
		if c == 0 {
			break
		}
		b = append(b, byte(c))
	}
	return strings.TrimSpace(string(b))
}

func procUID(pid int) (int, bool) {
	kp, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil || int(kp.Proc.P_pid) != pid {
		return 0, false
	}
	return int(kp.Eproc.Ucred.Uid), true
}

// sessionLeader returns the session ID of the current process, which is the
// pid of its session leader.
func sessionLeader() (int, bool) {
	sid, err := unix.Getsid(0)
	return sid, err == nil
}
