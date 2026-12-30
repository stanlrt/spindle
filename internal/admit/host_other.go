//go:build !linux && !darwin && !windows

package admit

import "runtime"

// Host reports the core count only; every other value is unknown.
func Host() (Sample, error) {
	return Sample{Cores: runtime.NumCPU(), Load1: -1, MemTotalKB: -1, MemAvailableKB: -1, CPUPressure10: -1, MemPressure10: -1}, nil
}
