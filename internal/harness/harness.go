// Package harness is the harness adapter registry; adapter packages live
// below it.
package harness

import (
	"slices"

	"github.com/stanlrt/spindle/internal/engine"
	"github.com/stanlrt/spindle/internal/harness/claudecode"
	"github.com/stanlrt/spindle/internal/runbind"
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

// Install registers OwnerEnv with the run bindings (runbind.RegisterOwnerEnv), the
// Claude Code shell call decoder with the shell check
// (shellcheck.RegisterCallDecoder), the Claude Code agent-stop decoder under
// its harness name with the engine (engine.RegisterStopDecoder), the Claude
// Code agent-call decoder with the shell check
// (shellcheck.RegisterAgentDecoder) and the Claude Code dispatch feature with
// the engine (engine.RegisterDispatchHarness). cmd/spindle calls it at init.
// It loads no config: the owner of a run must not depend on a config file
// that may be broken.
func Install() {
	runbind.RegisterOwnerEnv(OwnerEnv()...)
	shellcheck.RegisterCallDecoder(claudecode.ShellCall)
	engine.RegisterStopDecoder(claudecode.Name, claudecode.AgentStop)
	shellcheck.RegisterAgentDecoder(claudecode.Name, claudecode.AgentCall)
	engine.RegisterDispatchHarness(claudecode.Name)
}
