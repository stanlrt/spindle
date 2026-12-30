//go:build !linux

package jobs

import (
	"context"
	"io"
	"os/exec"
)

// Only Linux has systemd scopes and cgroups: elsewhere a job runs plain.

func scopeUnit(run, id string) string { return "" }

func buildChild(ctx context.Context, job Job, mode string, memKB int64, log io.Writer) (*exec.Cmd, string) {
	cmd := exec.Command(job.Argv[0], job.Argv[1:]...)
	cmd.Dir = job.Dir
	return cmd, ""
}

func scopePathViaSystemd(unit string) string { return "" }

func scopePathOf(pid int, unit string) string { return "" }

func killScopePath(jobsDir string, rec Job, path string) error { return nil }

type scopeStats struct{ peakKB, oomKill int64 }

func newScopeStats(pid int, unit string) *scopeStats { return &scopeStats{} }

func (s *scopeStats) sample() {}

func finishScope(unit string, oomKill, memKB int64, log io.Writer) bool { return false }
