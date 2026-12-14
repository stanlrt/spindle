package config

import "slices"

// Capability tier names, weakest first, and the advisor escalation rung.
const (
	// TierFast is the cheapest tier.
	TierFast = "fast"
	// TierMid is the middle tier.
	TierMid = "mid"
	// TierStrong is the most capable tier.
	TierStrong = "strong"
	// AdvisorRung is the escalation rung that retries on the same model with
	// the advisor tool.
	AdvisorRung = "advisor"
)

// Tiers returns the tier names, weakest first.
func Tiers() []string {
	return []string{TierFast, TierMid, TierStrong}
}

// TierRank returns the index of name in Tiers, or -1 when it is not a tier.
func TierRank(name string) int {
	return slices.Index(Tiers(), name)
}

// TierModel is the model and effort a harness uses for one tier.
type TierModel struct {
	// Model is the harness model name.
	Model string `toml:"model"`
	// Effort is the reasoning effort for the model.
	Effort string `toml:"effort"`
}

// RoleChoice picks a tier, an effort and an escalation ladder for a role.
// EscalateTo is nil when unset and empty when cleared.
type RoleChoice struct {
	// Tier is the capability tier of the role.
	Tier string `toml:"tier"`
	// Effort overrides the tier's effort.
	Effort string `toml:"effort"`
	// EscalateTo lists the rungs to climb, each a tier or the advisor rung.
	EscalateTo []string `toml:"escalate_to"`
}

// RoleOverride changes role choices for tasks that touch Paths.
type RoleOverride struct {
	// Paths are the path globs that trigger the override.
	Paths []string `toml:"paths"`
	// Roles maps a role name to its replacement choice.
	Roles map[string]RoleChoice `toml:"roles"`
}

// CapOverrides overrides adapter capabilities. A nil field keeps the
// adapter's value.
type CapOverrides struct {
	// Advisor overrides advisor support.
	Advisor *bool `toml:"advisor"`
	// Resume overrides session resume support.
	Resume *bool `toml:"resume"`
	// NestedSearch overrides nested search subagent support.
	NestedSearch *bool `toml:"nested_search"`
}

// HarnessEntry is the config of one harness.
type HarnessEntry struct {
	// Tiers maps a tier name to the harness model for it.
	Tiers map[string]TierModel `toml:"tiers"`
	// Capabilities overrides the adapter's capabilities.
	Capabilities CapOverrides `toml:"capabilities"`
	// AgentType names the dispatch agent type the harness runs writers as.
	AgentType string `toml:"agent_type"`
}

// Branch configures branch naming and protection.
type Branch struct {
	// Name is the branch name template, with {type} and {slug}.
	Name string `toml:"name"`
	// Protected lists the branch names that work never lands on.
	Protected []string `toml:"protected"`
}

// Commands configures how spindle runs shell commands.
type Commands struct {
	// Shell is the shell argv that precedes the command string.
	Shell []string `toml:"shell"`
}

// ShellArgv returns a copy of Shell. For an empty Shell it returns
// ["cmd", "/C"] on goos "windows" and ["sh", "-c"] elsewhere.
func (c Commands) ShellArgv(goos string) []string {
	if len(c.Shell) > 0 {
		return slices.Clone(c.Shell)
	}
	if goos == "windows" {
		return []string{"cmd", "/C"}
	}
	return []string{"sh", "-c"}
}

// SharedHelper names a helper executable and the executables that share it.
type SharedHelper struct {
	// Helper is the base name of the shared helper executable.
	Helper string `toml:"helper"`
	// Users are the base names of the executables that use the helper.
	Users []string `toml:"users"`
}
