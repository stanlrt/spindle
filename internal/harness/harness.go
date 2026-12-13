// Package harness is the harness adapter registry; adapter packages live
// below it.
package harness

import (
	"slices"

	"github.com/stanlrt/spindle/internal/harness/claudecode"
	"github.com/stanlrt/spindle/internal/jobs"
	"github.com/stanlrt/spindle/internal/shellcheck"
)

// OwnerEnv returns the owner variables of every built-in harness adapter,
// sorted and unique. The union is safe: the owner rule accepts a pid only
// when it is an ancestor of the job.
func OwnerEnv() []string {
	out := []string{claudecode.OwnerEnv}
	slices.Sort(out)
	return slices.Compact(out)
}

// Install registers OwnerEnv with the job layer (jobs.RegisterOwnerEnv) and
// the Claude Code payload decoder with the shell check
// (shellcheck.RegisterDecoder). cmd/spindle calls it at init. It loads no
// config: the kill guard must not depend on a config file that may be broken.
func Install() {
	jobs.RegisterOwnerEnv(OwnerEnv()...)
	shellcheck.RegisterDecoder(claudecode.ShellCommand)
}
