//go:build unix && !linux

package gate

import (
	"os/exec"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

// processes lists the processes in the session of the command that have not
// ended. A dead one that nobody collected does not count.
func (s session) processes() ([]int, error) {
	out, err := exec.Command("ps", "-A", "-o", "pid=", "-o", "stat=").Output()
	if err != nil {
		return nil, err
	}
	var pids []int
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 || strings.HasPrefix(fields[1], "Z") {
			continue
		}
		pid, err := strconv.Atoi(fields[0])
		if err != nil {
			continue
		}
		if id, err := unix.Getsid(pid); err == nil && id == s.leader {
			pids = append(pids, pid)
		}
	}
	return pids, nil
}
