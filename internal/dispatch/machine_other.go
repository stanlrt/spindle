//go:build !linux && !darwin

package dispatch

func hostRAMBytes() (uint64, bool) {
	return 0, false
}
