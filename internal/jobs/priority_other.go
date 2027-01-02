//go:build !linux && !darwin && !windows

package jobs

import "os/exec"

func applyPreStartBudget(_ *exec.Cmd, _ Budget) {}

func applyPlatformBudget(_ int, _ Budget) (func(), error) {
	return func() {}, nil
}

func applyProcessPriority(_ int, _ Budget) error {
	return nil
}

func probeHostRAMBytes() (uint64, bool) {
	return 0, false
}
