package harness

import (
	"slices"
	"testing"

	"github.com/stanlrt/spindle/internal/jobs"
)

func TestInstallRegistersWithJobs(t *testing.T) {
	Install()
	Install()
	got := jobs.OwnerEnv()
	for _, n := range OwnerEnv() {
		if !slices.Contains(got, n) {
			t.Errorf("jobs.OwnerEnv() = %v, missing %q", got, n)
		}
	}
}

func TestOwnerEnvHasClaudeCode(t *testing.T) {
	got := OwnerEnv()
	if !slices.Contains(got, "CLAUDE_PID") {
		t.Errorf("OwnerEnv() = %v, want CLAUDE_PID", got)
	}
	if !slices.IsSorted(got) {
		t.Errorf("OwnerEnv() = %v, not sorted", got)
	}
	if len(slices.Compact(slices.Clone(got))) != len(got) {
		t.Errorf("OwnerEnv() = %v, has repeats", got)
	}
}
