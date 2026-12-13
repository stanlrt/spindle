//go:build linux

package admit

import (
	"os"
	"path/filepath"
	"strings"
)

const (
	// earlyoomHeadroomKB is kept above earlyoom's own threshold (256 MB).
	earlyoomHeadroomKB = 256 * 1024
	// earlyoomDefaultPercent is earlyoom's default -m value.
	earlyoomDefaultPercent = 10.0
)

// oomThreshold finds a running earlyoom through <root>/proc/*/comm (read
// only) and returns its -m and -M settings, or its default percentage when
// it sets neither. Other out-of-memory killers are not modelled: users set
// [machine] min_free_mb.
func oomThreshold(root string) (threshold, bool) {
	dirs, _ := filepath.Glob(filepath.Join(root, "proc", "[0-9]*"))
	for _, d := range dirs {
		comm, err := os.ReadFile(filepath.Join(d, "comm"))
		if err != nil || strings.TrimSpace(string(comm)) != "earlyoom" {
			continue
		}
		cmd, _ := os.ReadFile(filepath.Join(d, "cmdline"))
		args := strings.Split(string(cmd), "\x00")
		th := threshold{percent: -1, sizeKB: -1, headroomKB: earlyoomHeadroomKB}
		for i, a := range args {
			flag, ok := "", false
			if len(a) >= 2 && (a[:2] == "-m" || a[:2] == "-M") {
				flag, ok = a[:2], true
			}
			if !ok {
				continue
			}
			val := a[2:]
			if val == "" && i+1 < len(args) {
				val = args[i+1]
			}
			v, ok := leadingNumber(val)
			if !ok {
				continue
			}
			if flag == "-m" && th.percent < 0 {
				th.percent = v
			} else if flag == "-M" && th.sizeKB < 0 {
				th.sizeKB = int64(v)
			}
		}
		if th.percent < 0 && th.sizeKB < 0 {
			th.percent = earlyoomDefaultPercent
		}
		return th, true
	}
	return threshold{}, false
}
