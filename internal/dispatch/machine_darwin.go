//go:build darwin

package dispatch

import (
	"os/exec"
	"strconv"
	"strings"
)

func hostRAMBytes() (uint64, bool) {
	out, err := exec.Command("sysctl", "-n", "hw.memsize").Output()
	if err != nil {
		return 0, false
	}
	n, err := strconv.ParseUint(strings.TrimSpace(string(out)), 10, 64)
	if err != nil || n == 0 {
		return 0, false
	}
	return n, true
}
