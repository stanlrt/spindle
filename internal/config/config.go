// Package config loads spindle's layered configuration and answers which model
// a role runs on.
package config

import (
	"slices"

	"github.com/stanlrt/spindle/internal/glob"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/pathclass"
	"github.com/stanlrt/spindle/internal/workspace"
)

// Config is the effective configuration after every layer has been applied.
type Config struct {
	Harness string
	// Harnesses maps a harness name to its tiers and capability overrides.
	// The built-in entries are the defaults.
	Harnesses map[string]HarnessEntry
	// Capabilities is HarnessCaps(Harness), set at the end of Load.
	Capabilities HarnessCaps
	// Roles maps a role name to its tier choice.
	Roles         map[string]RoleChoice
	RoleOverrides []RoleOverride
	Thresholds    Thresholds
	Deadlines     Deadlines
	Machine       Machine
	Escalation    Escalation
	Modules       Modules
	// Classes maps a path class to its path globs.
	Classes map[string][]string
	// Traits maps a path class to the traits its table set. A class with no
	// entry has the trait of its own name.
	Traits map[string][]string
	// Gates maps a path class (or "always") to its gate commands.
	Gates     map[string][]Gate
	Review    Review
	Commit    Commit
	Branch    Branch
	Commands  Commands
	Prices    map[string]model.Price
	Artifacts workspace.Artifacts
	Processes Processes
	// Warnings holds one deprecation warning per use of a legacy key.
	Warnings []string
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
	// Advisor reports whether the harness has an advisor tool.
	Advisor bool
	// Resume reports whether the harness resumes sessions.
	Resume bool
	// NestedSearch decides whether dispatched agents keep a read-only search
	// subagent (spec section 10.3).
	NestedSearch bool
}

// AgentType returns the dispatch agent type for harness, from its merged
// [harnesses.<harness>] agent_type. An unknown harness returns "".
func (c *Config) AgentType(harness string) string {
	return c.Harnesses[harness].AgentType
}

// HarnessCaps is the single read point for harness capabilities: all false,
// then each key a layer set in [harnesses.<harness>.capabilities], in layer
// order. The built-in layer is the adapter's declaration.
func (c *Config) HarnessCaps(harness string) HarnessCaps {
	var caps HarnessCaps
	over := c.Harnesses[harness].Capabilities
	if over.Advisor != nil {
		caps.Advisor = *over.Advisor
	}
	if over.Resume != nil {
		caps.Resume = *over.Resume
	}
	if over.NestedSearch != nil {
		caps.NestedSearch = *over.NestedSearch
	}
	return caps
}

// SpareEntry names a process the step-end sweep and `spindle done` spare. Exe
// is an absolute executable path; Arg, when set, must be a substring of one
// argv word (a daemon on a shared interpreter is named by its main class).
type SpareEntry struct {
	Exe string `toml:"exe"`
	Arg string `toml:"arg"`
}

// Processes holds process-sweep settings. They come from the built-in and
// user layers only.
type Processes struct {
	Spare []SpareEntry `toml:"spare"`
	// Shared lists helper executables that several executables share.
	Shared []SharedHelper `toml:"shared"`
}

// Thresholds are the size limits that send work to plan mode or promote it.
// MaxFixWaves keeps its Go name; its key is fix_wave_ceiling: the ceiling on
// final fix waves while every wave converges; a stalled wave escalates
// earlier (S17.11).
type Thresholds struct {
	MaxFiles         int `toml:"max_files"`
	MaxModules       int `toml:"max_modules"`
	MaxBriefLines    int `toml:"max_brief_lines"`
	MaxDiffLines     int `toml:"max_diff_lines"`
	MaxDepth         int `toml:"max_depth"`
	MaxChildren      int `toml:"max_children"`
	MaxLeaves        int `toml:"max_leaves"`
	MaxFixRounds     int `toml:"max_fix_rounds"`
	MaxFixWaves      int `toml:"fix_wave_ceiling"`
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

// Values of [machine] contain: auto probes at job start, on requires
// containment, off skips it.
const (
	ContainAuto = "auto"
	ContainOn   = "on"
	ContainOff  = "off"
)

// DefaultMaxWriters is the writer cap when no layer sets machine.max_writers.
const DefaultMaxWriters = 2

// DefaultMinFreeDiskMB is the free-disk floor in MiB when the user file does
// not set machine.min_free_disk_mb.
const DefaultMinFreeDiskMB = 2048

// WritersCap returns the writer cap: machine.max_writers when a layer sets
// it, else DefaultMaxWriters. A nil Config gives the default.
func (c *Config) WritersCap() int {
	if c != nil && c.Machine.MaxWriters != nil {
		return *c.Machine.MaxWriters
	}
	return DefaultMaxWriters
}

// Machine holds the host limits that admission checks before starting work. A
// nil field means the layers did not set it.
type Machine struct {
	MinFreeMB      *int     `toml:"min_free_mb"`
	MaxCPUPressure *float64 `toml:"max_cpu_pressure"`
	// MinFreeDiskMB is the free-disk floor in MiB that `spindle run` checks
	// on the file system of a job's working directory. Only the built-in and
	// user layers may set it; it must be positive. Unset means
	// DefaultMinFreeDiskMB.
	MinFreeDiskMB *int `toml:"min_free_disk_mb"`
	// MaxWriters caps how many writers run at once. Only the built-in and user
	// layers may set it; it must be positive.
	MaxWriters *int `toml:"max_writers"`
	// Contain controls whether a job runs in a resource-contained scope:
	// auto probes at job start, on probes and warns when containment is
	// unavailable, off skips it. Only the built-in and user layers may set it.
	Contain string `toml:"contain"`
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
	// InstructionFiles lists the instruction file base names reviewers read.
	InstructionFiles []string `toml:"instruction_files"`
	// Plan says which plan reviews run: PlanReviewAlways, PlanReviewInitial
	// or PlanReviewNever.
	Plan string `toml:"plan"`
}

// Values of [review] plan: always reviews the plan at run start and after
// every edit or fix that is not bookkeeping, prose or grantable files; initial
// reviews it at run start only; never skips every plan review.
const (
	PlanReviewAlways  = "always"
	PlanReviewInitial = "initial"
	PlanReviewNever   = "never"
)

// Commit holds commit message settings.
type Commit struct {
	Trailers []string `toml:"trailers"`
	// Subject is the subject template, with {type}, {slug} and {title}.
	Subject string `toml:"subject"`
	// Types lists the allowed commit types.
	Types []string `toml:"types"`
}

// Render returns the commit subject for a type, slug and title.
func (c Commit) Render(typ, slug, title string) string {
	return RenderTemplate(c.Subject, map[string]string{"type": typ, "slug": slug, "title": title})
}

// Gate is one command that must pass for a path class.
type Gate struct {
	Name string `toml:"name"`
	Cmd  string `toml:"cmd"`
	// Scoped is an optional command template for a leaf's changed directories.
	// {dirs} expands to the shell-quoted, ./-prefixed directories of the
	// leaf's files, for every scoped gate whatever its class: a per-class
	// template must accept the directories of other classes. Empty means the
	// gate is not scoped. A non-empty template must contain {dirs}.
	Scoped string `toml:"scoped"`
}

// Source records the config layer that last set roles.<role>.
type Source struct {
	Role  model.Role
	Layer string
}

// Resolved is a role's model at one escalation rung.
type Resolved struct {
	Tier   string
	Model  string
	Effort string
	// Advisor reports that the rung runs the base model with the advisor on.
	Advisor bool
}

// RoleFor returns the choice for role when work touches paths. It starts from
// Roles[role], then applies the last override whose globs match one of paths
// and that names role. Fields the override does not set keep the base values.
func (c *Config) RoleFor(role model.Role, paths []string) RoleChoice {
	base := c.Roles[string(role)]
	for i := len(c.RoleOverrides) - 1; i >= 0; i-- {
		o := c.RoleOverrides[i]
		choice, ok := o.Roles[string(role)]
		if !ok || !matchesAny(o.Paths, paths) {
			continue
		}
		return mergeChoice(base, choice)
	}
	return base
}

// Ladder returns the escalation ladder for role when work touches paths: the
// base tier, then each EscalateTo rung in order. The advisor rung is kept only
// when Capabilities.Advisor is set and it is not yet on the ladder. A tier
// rung is kept only when it ranks above every tier already on the ladder and
// its harness model and effort differ from the last tier rung's. An empty
// base tier gives nil.
func (c *Config) Ladder(role model.Role, paths []string) []string {
	choice := c.RoleFor(role, paths)
	if choice.Tier == "" {
		return nil
	}
	ladder := []string{choice.Tier}
	top := TierRank(choice.Tier)
	last, lastOK := c.TierModel(choice.Tier)
	advisor := false
	for _, rung := range choice.EscalateTo {
		if rung == AdvisorRung {
			if c.Capabilities.Advisor && !advisor {
				ladder = append(ladder, rung)
				advisor = true
			}
			continue
		}
		rank := TierRank(rung)
		if rank <= top {
			continue
		}
		tm, ok := c.TierModel(rung)
		if ok && lastOK && tm == last {
			continue
		}
		ladder = append(ladder, rung)
		top, last, lastOK = rank, tm, ok
	}
	return ladder
}

// TierModel returns the model and effort the active harness uses for tier. A
// tier the harness leaves unmapped uses the first mapped stronger tier, else
// the nearest mapped weaker one. ok is false when no tier is mapped.
func (c *Config) TierModel(tier string) (TierModel, bool) {
	rank := TierRank(tier)
	if rank < 0 {
		return TierModel{}, false
	}
	tiers := c.Harnesses[c.Harness].Tiers
	all := Tiers()
	for i := rank; i < len(all); i++ {
		if tm, ok := tiers[all[i]]; ok {
			return tm, true
		}
	}
	for i := rank - 1; i >= 0; i-- {
		if tm, ok := tiers[all[i]]; ok {
			return tm, true
		}
	}
	return TierModel{}, false
}

// Resolve returns the model role runs on at ladder rung when work touches
// paths. The rung is clamped to the ladder. The advisor rung resolves to the
// base tier with Advisor set. A role effort replaces the tier effort on the
// base tier's rungs only. An empty ladder gives the zero Resolved.
func (c *Config) Resolve(role model.Role, paths []string, rung int) Resolved {
	ladder := c.Ladder(role, paths)
	if len(ladder) == 0 {
		return Resolved{}
	}
	choice := c.RoleFor(role, paths)
	name := ladder[max(0, min(rung, len(ladder)-1))]
	out := Resolved{Tier: name}
	if name == AdvisorRung {
		out.Tier, out.Advisor = ladder[0], true
	}
	tm, _ := c.TierModel(out.Tier)
	out.Model, out.Effort = tm.Model, tm.Effort
	if choice.Effort != "" && out.Tier == choice.Tier {
		out.Effort = choice.Effort
	}
	return out
}

// StartTier returns the ladder index a writer starts at on a leaf with the
// risk tags and paths. Each tag starts at rung 1 unless Escalation.Start names
// a rung: its index when on the ladder; for a tier not on it, the first rung
// whose tier ranks at least as high (the last rung when none does); advisor
// not on the ladder gives 1. The result is the highest over the tags, clamped
// to the ladder.
func (c *Config) StartTier(risk []model.RiskTag, paths []string) int {
	ladder := c.Ladder(model.RoleImplementer, paths)
	if len(ladder) == 0 {
		return 0
	}
	start := 0
	for _, tag := range risk {
		idx := 1
		if name, ok := c.Escalation.Start[tag]; ok {
			idx = startIndex(ladder, name)
		}
		start = max(start, idx)
	}
	return min(start, len(ladder)-1)
}

// startIndex places the rung name on ladder for StartTier.
func startIndex(ladder []string, name string) int {
	if i := slices.Index(ladder, name); i >= 0 {
		return i
	}
	rank := TierRank(name)
	if rank < 0 {
		return 1
	}
	for i, rung := range ladder {
		if rung != AdvisorRung && TierRank(rung) >= rank {
			return i
		}
	}
	return len(ladder) - 1
}

// DocsClasses returns the classes that carry the docs trait (TraitClasses).
func (c *Config) DocsClasses() []string {
	return c.TraitClasses(pathclass.Docs)
}

// SchemaPaths returns the paths in files that fall in a schema-trait class.
func (c *Config) SchemaPaths(files []string) []string {
	return pathclass.InClasses(pathclass.Classify(c.Classes, files), c.TraitClasses(pathclass.Schema))
}

// TraitClasses returns the sorted names of the classes that carry trait: those
// whose Traits entry holds it, plus trait itself when Traits has no entry for
// it.
func (c *Config) TraitClasses(trait string) []string {
	var out []string
	for class, traits := range c.Traits {
		if slices.Contains(traits, trait) {
			out = append(out, class)
		}
	}
	if _, ok := c.Traits[trait]; !ok {
		out = append(out, trait)
	}
	slices.Sort(out)
	return out
}

func mergeChoice(base, over RoleChoice) RoleChoice {
	if over.Tier != "" {
		base.Tier = over.Tier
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
