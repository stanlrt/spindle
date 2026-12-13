// Package config loads spindle's layered configuration and answers which model
// a role runs on.
package config

import (
	"github.com/stanlrt/spindle/internal/glob"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/workspace"
)

// advisorRung is the escalation rung that retries on the same model with the
// harness advisor on. It is dropped from ladders unless Capabilities.Advisor.
const advisorRung = "advisor"

// Config is the effective configuration after every layer has been applied.
type Config struct {
	Harness      string
	Capabilities Capabilities
	// Models maps harness, then role name, to the model choice.
	Models     map[string]map[string]ModelChoice
	Overrides  []Override
	Thresholds Thresholds
	Deadlines  Deadlines
	Machine    Machine
	Escalation Escalation
	Modules    Modules
	// Classes maps a path class to its path globs.
	Classes map[string][]string
	// Gates maps a path class (or "always") to its gate commands.
	Gates     map[string][]Gate
	Review    Review
	Commit    Commit
	Prices    map[string]model.Price
	Artifacts workspace.Artifacts
	Processes Processes
}

// WrappedStatusline names the status-line command a settings file used before
// spindle took the slot, so the wrapper can still run it. Settings is the
// absolute path of that settings file.
type WrappedStatusline struct {
	Settings string `toml:"settings"`
	Command  string `toml:"command"`
}

// HarnessCaps is what one harness supports.
type HarnessCaps struct {
	NestedSearch bool
}

// HarnessCaps is the single read point for harness capabilities. It ignores
// harness until per-harness capability tables exist; then only this body
// changes.
func (c *Config) HarnessCaps(harness string) HarnessCaps {
	return HarnessCaps{NestedSearch: c.Capabilities.NestedSearch}
}

// SpareEntry names a process the step-end sweep and `spindle done` spare. Exe
// is an absolute executable path; Arg, when set, must be a substring of one
// argv word (a daemon on a shared interpreter is named by its main class).
type SpareEntry struct {
	Exe string `toml:"exe"`
	Arg string `toml:"arg"`
}

// Processes holds process-sweep settings. They come from the user file only.
type Processes struct {
	Spare []SpareEntry `toml:"spare"`
}

// Capabilities records what the harness supports. Advisor and Resume default
// to false until spindle init confirms them; NestedSearch defaults to true.
type Capabilities struct {
	Advisor bool `toml:"advisor"`
	Resume  bool `toml:"resume"`
	// NestedSearch decides whether dispatched agents keep a read-only search
	// subagent (spec section 10.3). Read it through HarnessCaps.
	NestedSearch bool `toml:"nested_search"`
}

// Thresholds are the size limits that send work to plan mode or promote it.
type Thresholds struct {
	MaxFiles         int `toml:"max_files"`
	MaxModules       int `toml:"max_modules"`
	MaxBriefLines    int `toml:"max_brief_lines"`
	MaxDiffLines     int `toml:"max_diff_lines"`
	MaxDepth         int `toml:"max_depth"`
	MaxChildren      int `toml:"max_children"`
	MaxLeaves        int `toml:"max_leaves"`
	MaxFixRounds     int `toml:"max_fix_rounds"`
	MaxFixWaves      int `toml:"max_fix_waves"`
	MaxContextRounds int `toml:"max_context_rounds"`
}

// Deadlines are the time limits for agents, background jobs and queued work, in
// minutes, plus the idle limit for running jobs.
type Deadlines struct {
	AgentMinutes int `toml:"agent_minutes"`
	JobMinutes   int `toml:"job_minutes"`
	QueueMinutes int `toml:"queue_minutes"`
	// IdleMinutes is the time without CPU use and without output after which a
	// running job counts as idle. 0 disables the check.
	IdleMinutes int `toml:"idle_minutes"`
}

// Machine holds the host limits that admission checks before starting work. A
// nil field means the layers did not set it.
type Machine struct {
	MinFreeMB      *int     `toml:"min_free_mb"`
	MaxCPUPressure *float64 `toml:"max_cpu_pressure"`
	// SystemdScope controls the systemd user scope a job runs in: nil probes
	// at job start, true probes and warns when the scope is unavailable,
	// false skips it. Only the user config file may set it.
	SystemdScope *bool `toml:"systemd_scope"`
}

// Escalation holds the writer start rungs. Start maps a risk tag to the rung a
// writer on a leaf with that tag starts at; layers holds the config file that
// set each entry.
type Escalation struct {
	Start  map[model.RiskTag]string
	layers map[model.RiskTag]string
}

// Modules lists the files that mark a module root.
type Modules struct {
	Markers []string `toml:"markers"`
}

// Review holds review package settings.
type Review struct {
	ContextCap int `toml:"context_cap"`
}

// Commit holds commit message settings.
type Commit struct {
	Trailers []string `toml:"trailers"`
}

// Gate is one command that must pass for a path class.
type Gate struct {
	Name string `toml:"name"`
	Cmd  string `toml:"cmd"`
}

// ModelChoice is the model a role runs on, with its effort and the rungs it
// escalates to. EscalateTo is nil when the choice names no escalation, and
// empty (non-nil) when the choice explicitly clears it.
type ModelChoice struct {
	Model      string   `toml:"model"`
	Effort     string   `toml:"effort"`
	EscalateTo []string `toml:"escalate_to"`
}

// Override changes the models of some roles for the paths its globs match.
type Override struct {
	Paths []string
	Roles map[string]ModelChoice
}

// Source records the config layer that last set models.<harness>.<role>.
type Source struct {
	Role    model.Role
	Harness string
	Layer   string
}

// ModelFor returns the choice for role when work touches paths. It starts from
// Models[Harness][role], then applies the last override whose globs match one
// of paths and that names role. Fields the override does not set keep the base
// values.
func (c *Config) ModelFor(role model.Role, paths []string) ModelChoice {
	base := c.Models[c.Harness][string(role)]
	for i := len(c.Overrides) - 1; i >= 0; i-- {
		o := c.Overrides[i]
		choice, ok := o.Roles[string(role)]
		if !ok || !matchesAny(o.Paths, paths) {
			continue
		}
		return mergeChoice(base, choice)
	}
	return base
}

// Ladder returns the escalation ladder for role when work touches paths: the
// model, then its EscalateTo rungs. The advisor rung is dropped unless
// Capabilities.Advisor is set.
func (c *Config) Ladder(role model.Role, paths []string) []string {
	choice := c.ModelFor(role, paths)
	var ladder []string
	if choice.Model != "" {
		ladder = append(ladder, choice.Model)
	}
	for _, rung := range choice.EscalateTo {
		if rung == advisorRung && !c.Capabilities.Advisor {
			continue
		}
		ladder = append(ladder, rung)
	}
	return ladder
}

func mergeChoice(base, over ModelChoice) ModelChoice {
	if over.Model != "" {
		base.Model = over.Model
	}
	if over.Effort != "" {
		base.Effort = over.Effort
	}
	if over.EscalateTo != nil {
		base.EscalateTo = over.EscalateTo
	}
	return base
}

func matchesAny(patterns, paths []string) bool {
	for _, pattern := range patterns {
		for _, p := range paths {
			if glob.Match(pattern, p) {
				return true
			}
		}
	}
	return false
}
