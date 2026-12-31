//go:build linux

package dispatch

import "os"

func hostRAMBytes() (uint64, bool) {
	data, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0, false
	}
	return parseMeminfoTotalBytes(data)
}
