package dispatch

import (
	"cmp"
	"fmt"
	"maps"
	"math"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/BurntSushi/toml"

	"github.com/stanlrt/spindle/internal/gate"
	"github.com/stanlrt/spindle/internal/glob"
	"github.com/stanlrt/spindle/internal/land"
	"github.com/stanlrt/spindle/internal/mergepolicy"
	"github.com/stanlrt/spindle/internal/metrics"
	"github.com/stanlrt/spindle/internal/nudge"
	"github.com/stanlrt/spindle/internal/plugin"
)

// controlFile names the settings of the control plane on trunk.
const controlFile = ControlFile

// CrossVendorMode configures whether the end reviewer must come from a
// different vendor than the builder.
type CrossVendorMode string

const (
	CrossVendorPrefer  CrossVendorMode = "prefer"
	CrossVendorRequire CrossVendorMode = "require"
	CrossVendorOff     CrossVendorMode = "off"
)

// FastPathConfig controls the optional zero-LLM-review fast path for tiny,
// low-risk, tested changes. Off by default.
type FastPathConfig struct {
	Enabled     bool
	MaxLines    int  // default 35
	RequireTest bool // default true
}

// ReviewConfig holds repository-level end-review settings from [review].
type ReviewConfig struct {
	CrossVendor CrossVendorMode // default "prefer"
	ShardLines  int             // default 3000; 0 disables sharding
	DualVendor  bool            // default false
	FastPath    FastPathConfig
}

// DefaultReviewConfig returns the safe defaults for [review].
func DefaultReviewConfig() ReviewConfig {
	return ReviewConfig{
		CrossVendor: CrossVendorPrefer,
		ShardLines:  3000,
		FastPath: FastPathConfig{
			Enabled:     false,
			MaxLines:    35,
			RequireTest: true,
		},
	}
}

// PluginsConfig holds optional plugin discovery and execution settings from
// [plugins]. Empty Dirs keeps zero plugin overhead for repositories that do
// not configure plugins.
type PluginsConfig struct {
	Dirs              []string
	Timeout           time.Duration
	FastTierThreshold time.Duration
}

// DefaultPluginsConfig returns the zero-overhead defaults for [plugins].
func DefaultPluginsConfig() PluginsConfig {
	return PluginsConfig{
		Timeout:           plugin.DefaultTimeout,
		FastTierThreshold: plugin.DefaultFastTierThreshold,
	}
}

// DefaultCITimeout is the default maximum duration to wait for remote CI checks
// when [land].watch_pr_ci or [land].watch_main_ci is enabled.
const DefaultCITimeout = 15 * time.Minute

// LandConfig holds optional landing settings from [land].
type LandConfig struct {
	// BatchSize is the maximum number of disjoint MergeReady tasks combined into
	// a single verified batch commit. Defaults to land.DefaultBatchSize (4);
	// 1 disables multi-task batching and lands one task at a time.
	BatchSize int
	// WatchPRCI polls remote GitHub Actions CI checks on published pull requests
	// before considering them ready/mergeable. Defaults to false.
	WatchPRCI bool
	// WatchMainCI polls remote GitHub Actions CI checks on the landed commit SHA
	// on main before finalizing worktree cleanup. Defaults to false.
	WatchMainCI bool
	// CITimeout bounds how long Spindle waits for remote CI checks before timing
	// out. Defaults to DefaultCITimeout (15m); must be > 0 when set.
	CITimeout time.Duration
}

// DefaultLandConfig returns the defaults for [land].
func DefaultLandConfig() LandConfig {
	return LandConfig{
		BatchSize:   land.DefaultBatchSize,
		WatchPRCI:   false,
		WatchMainCI: false,
		CITimeout:   DefaultCITimeout,
	}
}

// ScheduleConfig holds optional scheduling and anti-abuse guardrail settings
// from [schedule].
type ScheduleConfig struct {
	MaxHighPerAuthor int           // default 1; 0 disables cap
	AgingWindow      time.Duration // default 30m; 0 disables aging
	FairShare        bool          // default true
	UrgentAuthors    []string      // optional allowlist (case-insensitive email or name)
	MaxUrgentFiles   int           // default 5; 0 disables file cap
}

// DefaultScheduleConfig returns the defaults for [schedule].
func DefaultScheduleConfig() ScheduleConfig {
	return ScheduleConfig{
		MaxHighPerAuthor: 1,
		AgingWindow:      30 * time.Minute,
		FairShare:        true,
		MaxUrgentFiles:   5,
	}
}

// LeakLintConfig holds optional draft leak-scanning settings from [leak_lint].
type LeakLintConfig struct {
	Enabled  bool   // default true
	Required bool   // default false
	Only     string // optional category filter passed as --only <value>
}

// DefaultLeakLintConfig returns the safe defaults for [leak_lint].
func DefaultLeakLintConfig() LeakLintConfig {
	return LeakLintConfig{
		Enabled:  true,
		Required: false,
	}
}

// TelemetryConfig holds optional anonymized telemetry sharing settings from
// [telemetry]. Sharing is strictly opt-in and defaults to false.
type TelemetryConfig struct {
	Share bool // default false
}

// DefaultTelemetryConfig returns the privacy-first defaults for [telemetry].
func DefaultTelemetryConfig() TelemetryConfig {
	return TelemetryConfig{
		Share: false,
	}
}

// Control is the content of .spindle.toml.
type Control struct {
	// MaxTasks is the number of tasks that may work at once.
	MaxTasks int
	// MaxTasksSet reports whether max_tasks was explicitly written in .spindle.toml.
	MaxTasksSet bool
	// MaxTasksSource names where MaxTasks came from after machine resolution.
	MaxTasksSource string
	// Shared holds globs of files that never hold a task back.
	Shared []string
	// Setup is the command that prepares a new worktree. Empty: none.
	Setup string
	// Worktrees is the folder of the task worktrees, relative to the main
	// checkout. Empty: <name of the checkout>.spindle beside it.
	Worktrees string
	// Profile is the one of a task that names none.
	Profile string
	// ProfileSet reports whether profile was explicitly written in .spindle.toml.
	ProfileSet bool
	// ProfileSource names where Profile came from after machine resolution.
	ProfileSource string
	Profiles      map[string]Profile
	// Gates holds optional repo-configured tier commands from [gates].
	Gates gate.TierCommands
	// Policy is the merge policy by type of change from merge and [types.*].
	Policy mergepolicy.Policy
	// Review holds [review] and [review.fast_path] settings.
	Review ReviewConfig
	// Plugins holds optional [plugins] settings.
	Plugins PluginsConfig
	// Land holds optional [land] batch landing settings.
	Land LandConfig
	// Schedule holds optional [schedule] priority, fair-share, aging, and
	// admission guardrail settings.
	Schedule ScheduleConfig
	// LeakLint holds optional [leak_lint] draft leak-scanning settings.
	LeakLint LeakLintConfig
	// Telemetry holds optional [telemetry] opt-in sharing settings.
	Telemetry TelemetryConfig
	// Capabilities holds optional repository-level capability bindings from
	// [capabilities], mapping kebab-case capability names to tool/command names.
	Capabilities map[string]string
	// Prices holds optional per-model USD per 1M token pricing from
	// [prices.<model>]. Never populated with hardcoded model names.
	Prices map[string]metrics.Price
}

// Profile holds the choices that depend on the strength of a model.
type Profile struct {
	Name             string
	Executor         string
	Harness          string
	Model            string // empty: the harness's default
	Permission       string
	Lease            time.Duration
	Vendor           string           // optional; inferred from Harness when empty
	Reviewer         string           // optional profile name for end review
	Merge            mergepolicy.Mode // optional override: "", "auto", "ask", "by-type"
	ResolveConflicts bool             // default true
	NudgeTokens      int              // per-user-message orchestrator read-token threshold; 0 disables
}

// EffectiveVendor returns the normalized vendor identifier for cross-vendor
// comparison. Uses Profile.Vendor when explicitly configured; otherwise infers
// the vendor family from the harness name without hardcoding any model names.
func (p Profile) EffectiveVendor() string {
	if v := strings.TrimSpace(p.Vendor); v != "" {
		return strings.ToLower(v)
	}
	switch strings.ToLower(strings.TrimSpace(p.Harness)) {
	case "claude-code":
		return "anthropic"
	case "codex":
		return "openai"
	case "agy":
		return "google"
	case "copilot":
		return "github"
	case "fake":
		return "fake"
	default:
		return strings.ToLower(strings.TrimSpace(p.Harness))
	}
}

const (
	defaultProfile           = "big"
	maxCapabilityValueLength = 120
)

// controlTOML is the file. A nil value is missing and gets its default.
type controlTOML struct {
	MaxTasks  *int     `toml:"max_tasks"`
	Shared    []string `toml:"shared"`
	Setup     string   `toml:"setup"`
	Worktrees string   `toml:"worktrees"`
	Profile   *string  `toml:"profile"`
	Merge     any      `toml:"merge"`
	Types     any      `toml:"types"`
	Profiles  map[string]struct {
		Executor         *string `toml:"executor"`
		Harness          *string `toml:"harness"`
		Model            string  `toml:"model"`
		Permission       *string `toml:"permission"`
		Lease            *string `toml:"lease"`
		Vendor           string  `toml:"vendor"`
		Reviewer         string  `toml:"reviewer"`
		Merge            string  `toml:"merge"`
		ResolveConflicts *bool   `toml:"resolve_conflicts"`
		NudgeTokens      *int    `toml:"nudge_tokens"`
	} `toml:"profiles"`
	Gates struct {
		Edited   string `toml:"edited"`
		Affected string `toml:"affected"`
		Full     string `toml:"full"`
	} `toml:"gates"`
	Review struct {
		CrossVendor *string `toml:"cross_vendor"`
		ShardLines  *int    `toml:"shard_lines"`
		DualVendor  bool    `toml:"dual_vendor"`
		FastPath    struct {
			Enabled     bool  `toml:"enabled"`
			MaxLines    *int  `toml:"max_lines"`
			RequireTest *bool `toml:"require_test"`
		} `toml:"fast_path"`
	} `toml:"review"`
	Plugins struct {
		Dirs              []string `toml:"dirs"`
		Timeout           *string  `toml:"timeout"`
		FastTierThreshold *string  `toml:"fast_tier_threshold"`
	} `toml:"plugins"`
	Land struct {
		BatchSize   *int    `toml:"batch_size"`
		WatchPRCI   *bool   `toml:"watch_pr_ci"`
		WatchMainCI *bool   `toml:"watch_main_ci"`
		CITimeout   *string `toml:"ci_timeout"`
	} `toml:"land"`
	Schedule struct {
		MaxHighPerAuthor *int     `toml:"max_high_per_author"`
		AgingWindow      *string  `toml:"aging_window"`
		FairShare        *bool    `toml:"fair_share"`
		UrgentAuthors    []string `toml:"urgent_authors"`
		MaxUrgentFiles   *int     `toml:"max_urgent_files"`
	} `toml:"schedule"`
	LeakLint struct {
		Enabled  *bool   `toml:"enabled"`
		Required *bool   `toml:"required"`
		Only     *string `toml:"only"`
	} `toml:"leak_lint"`
	Telemetry struct {
		Share *bool `toml:"share"`
	} `toml:"telemetry"`
	Capabilities map[string]string `toml:"capabilities"`
	Prices       map[string]struct {
		Input  *float64 `toml:"input"`
		Output *float64 `toml:"output"`
	} `toml:"prices"`
}

// ParseControl parses .spindle.toml bytes without applying machine-local
// overrides or host auto-detection. An empty slice gives the defaults.
func ParseControl(data []byte) (Control, error) {
	return parseControl(data)
}

// parsePluginDirs extracts [plugins].dirs from .spindle.toml bytes in a
// fail-open manner for advisory SessionStart surfacing.
func parsePluginDirs(data []byte) []string {
	if len(data) == 0 {
		return nil
	}
	if ctrl, err := parseControl(data); err == nil {
		return ctrl.Plugins.Dirs
	}
	var doc struct {
		Plugins struct {
			Dirs []string `toml:"dirs"`
		} `toml:"plugins"`
	}
	if _, err := toml.Decode(string(data), &doc); err != nil {
		return nil
	}
	var out []string
	for _, d := range doc.Plugins.Dirs {
		trimmed := strings.TrimSpace(d)
		if trimmed == "" || strings.Contains(trimmed, `\`) || hasControlChar(trimmed) || strings.ContainsRune(trimmed, '\u2028') || strings.ContainsRune(trimmed, '\u2029') {
			continue
		}
		out = append(out, trimmed)
	}
	return out
}

// parseControl reads the file. An empty one gives the defaults.
func parseControl(data []byte) (Control, error) {
	bad := func(key, rule, fix string) (Control, error) {
		return Control{}, fmt.Errorf("%s: %s: %s; %s", controlFile, key, rule, fix)
	}
	var raw map[string]any
	if len(data) > 0 {
		if _, err := toml.Decode(string(data), &raw); err != nil {
			return bad("syntax", strings.TrimPrefix(err.Error(), "toml: "), "write valid TOML")
		}
	}
	policy, policyProblems := mergepolicy.Read(raw)
	if len(policyProblems) > 0 {
		var msgs []string
		for _, p := range policyProblems {
			msgs = append(msgs, p.Error())
		}
		return Control{}, fmt.Errorf("%s", strings.Join(msgs, "\n"))
	}

	f := controlTOML{Shared: []string{"go.sum"}}
	md, err := toml.Decode(string(data), &f)
	if err != nil {
		return bad("syntax", strings.TrimPrefix(err.Error(), "toml: "), "write valid TOML")
	}
	for _, unknown := range md.Undecoded() {
		if len(unknown) > 0 && unknown[0] == "types" {
			continue // validated strictly by mergepolicy.Read above
		}
		return bad(unknown.String(), "is not a known key", "remove it, or update spindle")
	}

	revCfg := DefaultReviewConfig()
	if f.Review.CrossVendor != nil {
		mode := CrossVendorMode(*f.Review.CrossVendor)
		switch mode {
		case CrossVendorPrefer, CrossVendorRequire, CrossVendorOff:
			revCfg.CrossVendor = mode
		default:
			return bad("review.cross_vendor", fmt.Sprintf("%q is not a known word", *f.Review.CrossVendor), `write one of "prefer", "require", "off"`)
		}
	}
	if f.Review.ShardLines != nil {
		if *f.Review.ShardLines < 0 {
			return bad("review.shard_lines", fmt.Sprintf("%d cannot be negative", *f.Review.ShardLines), "write 0 to disable sharding or a positive line limit")
		}
		revCfg.ShardLines = *f.Review.ShardLines
	}
	revCfg.DualVendor = f.Review.DualVendor
	revCfg.FastPath.Enabled = f.Review.FastPath.Enabled
	if f.Review.FastPath.MaxLines != nil {
		if *f.Review.FastPath.MaxLines <= 0 {
			return bad("review.fast_path.max_lines", fmt.Sprintf("%d must be above zero", *f.Review.FastPath.MaxLines), "write a positive line limit such as 35")
		}
		revCfg.FastPath.MaxLines = *f.Review.FastPath.MaxLines
	}
	if f.Review.FastPath.RequireTest != nil {
		revCfg.FastPath.RequireTest = *f.Review.FastPath.RequireTest
	}

	plugCfg := DefaultPluginsConfig()
	if f.Plugins.Dirs != nil {
		plugCfg.Dirs = make([]string, len(f.Plugins.Dirs))
		for i, d := range f.Plugins.Dirs {
			if hasControlChar(d) || strings.ContainsRune(d, '\u2028') || strings.ContainsRune(d, '\u2029') {
				return bad("plugins.dirs", fmt.Sprintf("%q has a control character", d), "write a plain directory path")
			}
			if strings.TrimSpace(d) == "" {
				return bad("plugins.dirs", "cannot contain an empty path", "remove the empty entry or name a plugin directory")
			}
			if strings.TrimSpace(d) != d {
				return bad("plugins.dirs", fmt.Sprintf("%q starts or ends with whitespace", d), fmt.Sprintf("write %q", strings.TrimSpace(d)))
			}
			if strings.Contains(d, `\`) {
				return bad("plugins.dirs", fmt.Sprintf("%q holds a backslash", d), `use "/" as the path separator`)
			}
			plugCfg.Dirs[i] = d
		}
	}
	if f.Plugins.Timeout != nil {
		rawTimeout := *f.Plugins.Timeout
		if hasControlChar(rawTimeout) {
			return bad("plugins.timeout", fmt.Sprintf("%q has a control character", rawTimeout), `write a positive duration like "30s"`)
		}
		d, err := time.ParseDuration(rawTimeout)
		if err != nil || d <= 0 {
			return bad("plugins.timeout", fmt.Sprintf("%q is not a time above zero", rawTimeout), `write it like "30s"`)
		}
		plugCfg.Timeout = d
	}
	if f.Plugins.FastTierThreshold != nil {
		rawThresh := *f.Plugins.FastTierThreshold
		if hasControlChar(rawThresh) {
			return bad("plugins.fast_tier_threshold", fmt.Sprintf("%q has a control character", rawThresh), `write a positive duration like "60s"`)
		}
		d, err := time.ParseDuration(rawThresh)
		if err != nil || d <= 0 {
			return bad("plugins.fast_tier_threshold", fmt.Sprintf("%q is not a time above zero", rawThresh), `write it like "60s"`)
		}
		plugCfg.FastTierThreshold = d
	}

	landCfg := DefaultLandConfig()
	if f.Land.BatchSize != nil {
		if *f.Land.BatchSize < 1 {
			return bad("land.batch_size", fmt.Sprintf("%d must be at least 1", *f.Land.BatchSize), "write 1 to land one task at a time or a larger batch width such as 4")
		}
		landCfg.BatchSize = *f.Land.BatchSize
	}
	if f.Land.WatchPRCI != nil {
		landCfg.WatchPRCI = *f.Land.WatchPRCI
	}
	if f.Land.WatchMainCI != nil {
		landCfg.WatchMainCI = *f.Land.WatchMainCI
	}
	if f.Land.CITimeout != nil {
		rawTimeout := *f.Land.CITimeout
		if hasControlChar(rawTimeout) {
			return bad("land.ci_timeout", fmt.Sprintf("%q has a control character", rawTimeout), `write a positive duration like "15m"`)
		}
		d, err := time.ParseDuration(rawTimeout)
		if err != nil || d <= 0 {
			return bad("land.ci_timeout", fmt.Sprintf("%q is not a time above zero", rawTimeout), `write it like "15m"`)
		}
		landCfg.CITimeout = d
	}

	schedCfg := DefaultScheduleConfig()
	if f.Schedule.MaxHighPerAuthor != nil {
		if *f.Schedule.MaxHighPerAuthor < 0 {
			return bad("schedule.max_high_per_author", fmt.Sprintf("%d cannot be negative", *f.Schedule.MaxHighPerAuthor), "write 0 to disable the cap or a positive limit such as 1")
		}
		schedCfg.MaxHighPerAuthor = *f.Schedule.MaxHighPerAuthor
	}
	if f.Schedule.AgingWindow != nil {
		rawAging := *f.Schedule.AgingWindow
		if hasControlChar(rawAging) {
			return bad("schedule.aging_window", fmt.Sprintf("%q has a control character", rawAging), `write "0s" to disable aging or a duration like "30m"`)
		}
		d, err := time.ParseDuration(rawAging)
		if err != nil || d < 0 {
			return bad("schedule.aging_window", fmt.Sprintf("%q is not a non-negative duration", rawAging), `write "0s" to disable aging or a duration like "30m"`)
		}
		schedCfg.AgingWindow = d
	}
	if f.Schedule.FairShare != nil {
		schedCfg.FairShare = *f.Schedule.FairShare
	}
	if f.Schedule.UrgentAuthors != nil {
		authors := make([]string, 0, len(f.Schedule.UrgentAuthors))
		for _, a := range f.Schedule.UrgentAuthors {
			if hasControlChar(a) || strings.ContainsRune(a, '\u2028') || strings.ContainsRune(a, '\u2029') {
				return bad("schedule.urgent_authors", fmt.Sprintf("%q has a control character", a), "write plain author emails or names")
			}
			trimmed := strings.TrimSpace(a)
			if trimmed == "" {
				return bad("schedule.urgent_authors", "cannot contain an empty author", "remove the empty entry or name an author email or name")
			}
			authors = append(authors, trimmed)
		}
		schedCfg.UrgentAuthors = authors
	}
	if f.Schedule.MaxUrgentFiles != nil {
		if *f.Schedule.MaxUrgentFiles < 0 {
			return bad("schedule.max_urgent_files", fmt.Sprintf("%d cannot be negative", *f.Schedule.MaxUrgentFiles), "write 0 to disable the file cap or a positive limit such as 5")
		}
		schedCfg.MaxUrgentFiles = *f.Schedule.MaxUrgentFiles
	}

	leakLintCfg := DefaultLeakLintConfig()
	if f.LeakLint.Enabled != nil {
		leakLintCfg.Enabled = *f.LeakLint.Enabled
	}
	if f.LeakLint.Required != nil {
		leakLintCfg.Required = *f.LeakLint.Required
	}
	if f.LeakLint.Only != nil {
		val := *f.LeakLint.Only
		if hasControlChar(val) || strings.ContainsRune(val, '\u2028') || strings.ContainsRune(val, '\u2029') {
			return bad("leak_lint.only", fmt.Sprintf("%q has a control character", val), `write a plain category name such as "secrets"`)
		}
		trimmed := strings.TrimSpace(val)
		if trimmed != val {
			return bad("leak_lint.only", fmt.Sprintf("%q starts or ends with whitespace", val), fmt.Sprintf("write %q", trimmed))
		}
		if strings.HasPrefix(val, "-") {
			return bad("leak_lint.only", fmt.Sprintf("%q cannot start with a hyphen", val), `write a leak-lint category such as "secrets"`)
		}
		leakLintCfg.Only = val
	}

	telemetryCfg := DefaultTelemetryConfig()
	if f.Telemetry.Share != nil {
		telemetryCfg.Share = *f.Telemetry.Share
	}

	var caps map[string]string
	if len(f.Capabilities) > 0 {
		caps = make(map[string]string, len(f.Capabilities))
		for _, k := range slices.Sorted(maps.Keys(f.Capabilities)) {
			if !plugin.ValidCapabilityName(k) {
				return bad("capabilities."+k, fmt.Sprintf("%q is not kebab-case with at most 60 characters", k), `use lowercase letters, digits, and hyphens, for example "browser"`)
			}
			val := f.Capabilities[k]
			if hasControlChar(val) || strings.ContainsRune(val, '\u2028') || strings.ContainsRune(val, '\u2029') {
				return bad("capabilities."+k, fmt.Sprintf("%q has a control character", val), "write a single-line tool name or command")
			}
			trimmed := strings.TrimSpace(val)
			if trimmed == "" {
				return bad("capabilities."+k, "cannot be empty", "name the tool or command providing this capability, or remove the key")
			}
			if trimmed != val {
				return bad("capabilities."+k, fmt.Sprintf("%q starts or ends with whitespace", val), fmt.Sprintf("write %q", trimmed))
			}
			if strings.ContainsRune(val, '`') {
				return bad("capabilities."+k, fmt.Sprintf("%q holds a backtick", val), "write a plain tool name or command without backticks")
			}
			if len(val) > maxCapabilityValueLength {
				return bad("capabilities."+k, fmt.Sprintf("has %d characters, but at most %d are allowed", len(val), maxCapabilityValueLength), "write a shorter tool name or command")
			}
			caps[k] = val
		}
	}

	var prices map[string]metrics.Price
	if len(f.Prices) > 0 {
		prices = make(map[string]metrics.Price, len(f.Prices))
		for _, model := range slices.Sorted(maps.Keys(f.Prices)) {
			if strings.TrimSpace(model) == "" || hasControlChar(model) {
				return bad("prices."+model, "model name cannot be empty or contain control characters", "name a model under [prices.<model>]")
			}
			p := f.Prices[model]
			var in, out float64
			if p.Input != nil {
				if math.IsNaN(*p.Input) || math.IsInf(*p.Input, 0) || *p.Input < 0 {
					return bad("prices."+model+".input", fmt.Sprintf("%v must be a non-negative finite number", *p.Input), "write USD per 1M input tokens such as 3.0")
				}
				in = *p.Input
			}
			if p.Output != nil {
				if math.IsNaN(*p.Output) || math.IsInf(*p.Output, 0) || *p.Output < 0 {
					return bad("prices."+model+".output", fmt.Sprintf("%v must be a non-negative finite number", *p.Output), "write USD per 1M output tokens such as 15.0")
				}
				out = *p.Output
			}
			prices[model] = metrics.Price{Input: in, Output: out}
		}
	}

	c := Control{
		MaxTasks:    orDefault(f.MaxTasks, 2),
		MaxTasksSet: f.MaxTasks != nil,
		Shared:      f.Shared,
		Setup:       strings.TrimSpace(f.Setup),
		Worktrees:   f.Worktrees,
		Profile:     orDefault(f.Profile, defaultProfile),
		ProfileSet:  f.Profile != nil,
		Gates: gate.TierCommands{
			Edited:   strings.TrimSpace(f.Gates.Edited),
			Affected: strings.TrimSpace(f.Gates.Affected),
			Full:     strings.TrimSpace(f.Gates.Full),
		},
		Policy:       policy,
		Review:       revCfg,
		Plugins:      plugCfg,
		Land:         landCfg,
		Schedule:     schedCfg,
		LeakLint:     leakLintCfg,
		Telemetry:    telemetryCfg,
		Capabilities: caps,
		Prices:       prices,
	}
	for name, cmd := range map[string]string{"gates.edited": f.Gates.Edited, "gates.affected": f.Gates.Affected, "gates.full": f.Gates.Full} {
		if hasControlChar(cmd) {
			return bad(name, fmt.Sprintf("%q has a control character", cmd), "write a plain shell command")
		}
	}
	if c.MaxTasks < 1 {
		return bad("max_tasks", fmt.Sprintf("%d lets no task start", c.MaxTasks), "write 1 or more")
	}
	if hasControlChar(c.Worktrees) {
		return bad("worktrees", fmt.Sprintf("%q has a control character", c.Worktrees), "write a plain relative path")
	}
	if c.Worktrees != "" && (filepath.IsAbs(c.Worktrees) || strings.HasPrefix(c.Worktrees, "/") || strings.HasPrefix(c.Worktrees, `\`)) {
		return bad("worktrees", fmt.Sprintf("%q must be relative to the main checkout", c.Worktrees), `write a relative path like "../repo.spindle"`)
	}
	if c.Profile == "" {
		return bad("profile", "cannot be empty", "name a profile")
	}
	for _, g := range c.Shared {
		if g == "" || !glob.Valid(g) {
			return bad("shared", fmt.Sprintf("the glob %q is malformed", g), "correct it, or remove it")
		}
	}
	c.Profiles = map[string]Profile{}
	for _, name := range slices.Sorted(maps.Keys(f.Profiles)) {
		if name == "" {
			return bad("profiles", "a profile name cannot be empty", "give the profile a name")
		}
		p := f.Profiles[name]
		execName := orDefault(p.Executor, "big")
		if execName == "" {
			return bad("profiles."+name+".executor", "cannot be empty", "name an executor")
		}
		if execName == "small" {
			return bad("profiles."+name+".executor", `the legacy "small" executor has been removed`, `use executor = "big"`)
		}
		harnessName := orDefault(p.Harness, "claude-code")
		if harnessName == "" {
			return bad("profiles."+name+".harness", "cannot be empty", "name a harness")
		}
		perm := orDefault(p.Permission, defaultPermissionForHarness(harnessName))
		if perm == "" {
			return bad("profiles."+name+".permission", "cannot be empty", `write a permission mode such as "auto"`)
		}
		lease, err := time.ParseDuration(orDefault(p.Lease, "60m"))
		if err != nil || lease <= 0 {
			return bad("profiles."+name+".lease", fmt.Sprintf("%q is not a time above zero", *p.Lease), `write it like "60m"`)
		}
		if hasControlChar(p.Vendor) {
			return bad("profiles."+name+".vendor", fmt.Sprintf("%q has a control character", p.Vendor), "write a plain vendor name")
		}
		var mergeMode mergepolicy.Mode
		if p.Merge != "" {
			switch mergepolicy.Mode(p.Merge) {
			case mergepolicy.Auto, mergepolicy.Ask, mergepolicy.ByType:
				mergeMode = mergepolicy.Mode(p.Merge)
			default:
				return bad("profiles."+name+".merge", fmt.Sprintf("%q is not a known word", p.Merge), `write one of "by-type", "auto", "ask"`)
			}
		}
		nudgeTokens := nudge.DefaultNudgeTokens
		if p.NudgeTokens != nil {
			if *p.NudgeTokens < 0 {
				return bad("profiles."+name+".nudge_tokens", fmt.Sprintf("%d cannot be negative", *p.NudgeTokens), "write 0 to disable nudges or a positive token limit")
			}
			nudgeTokens = *p.NudgeTokens
		}
		c.Profiles[name] = Profile{
			Name: name, Executor: execName, Harness: harnessName,
			Model: p.Model, Permission: perm, Lease: lease,
			Vendor: strings.TrimSpace(p.Vendor), Reviewer: strings.TrimSpace(p.Reviewer),
			Merge: mergeMode, ResolveConflicts: orDefault(p.ResolveConflicts, true),
			NudgeTokens: nudgeTokens,
		}
	}
	if c.ProfileSet {
		if _, ok := c.Profiles[c.Profile]; !ok {
			if c.Profile != defaultProfile {
				return bad("profile", fmt.Sprintf("there is no profile %q", c.Profile), "add [profiles."+c.Profile+"], or name another one")
			}
			c.Profiles[defaultProfile] = Profile{
				Name: defaultProfile, Executor: "big", Harness: "claude-code",
				Permission: "auto", Lease: time.Hour, ResolveConflicts: true,
				NudgeTokens: nudge.DefaultNudgeTokens,
			}
		}
	} else {
		if len(c.Profiles) == 0 {
			c.Profiles[defaultProfile] = Profile{
				Name: defaultProfile, Executor: "big", Harness: "claude-code",
				Permission: "auto", Lease: time.Hour, ResolveConflicts: true,
				NudgeTokens: nudge.DefaultNudgeTokens,
			}
			c.Profile = defaultProfile
		} else if _, ok := c.Profiles[defaultProfile]; ok {
			c.Profile = defaultProfile
		} else {
			c.Profile = slices.Sorted(maps.Keys(c.Profiles))[0]
		}
	}
	for _, name := range slices.Sorted(maps.Keys(c.Profiles)) {
		p := c.Profiles[name]
		if p.Reviewer != "" {
			if _, ok := c.Profiles[p.Reviewer]; !ok {
				return bad("profiles."+name+".reviewer", fmt.Sprintf("there is no profile %q", p.Reviewer), "add [profiles."+p.Reviewer+"], or name an existing profile")
			}
		}
	}
	return c, nil
}

func defaultPermissionForHarness(harness string) string {
	switch harness {
	case "codex":
		return "workspace-write"
	case "agy":
		return "dangerously-skip-permissions"
	default:
		return "auto"
	}
}

func orDefault[T any](v *T, other T) T {
	if v == nil {
		return other
	}
	return *v
}

func hasControlChar(s string) bool {
	for _, r := range s {
		if unicode.IsControl(r) {
			return true
		}
	}
	return false
}

// readControl parses .spindle.toml, resolves machine-local overrides and
// host defaults, checks worktrees placement against the repository, and refuses
// adapters that this binary cannot run. When parseControl itself succeeds, the
// parsed Control is returned alongside any resolution, placement, or adapter
// error so callers like `task add` can still validate profile names.
func (r *Repo) readControl(data []byte) (Control, error) {
	c, err := parseControl(data)
	if err != nil {
		return Control{}, err
	}
	c, err = ResolveMachineConfig(c, r.main, r.MaxTasks, r.Machine)
	if err != nil {
		return c, err
	}
	if err := r.checkWorktrees(c); err != nil {
		return c, err
	}
	for _, name := range slices.Sorted(maps.Keys(c.Profiles)) {
		p := c.Profiles[name]
		if r.Harnesses[p.Harness] == nil {
			return c, unsupported(name, "harness", p.Harness, slices.Sorted(maps.Keys(r.Harnesses)))
		}
		if r.Executors[p.Executor] == nil {
			return c, unsupported(name, "executor", p.Executor, slices.Sorted(maps.Keys(r.Executors)))
		}
	}
	return c, nil
}

// checkWorktrees ensures task worktrees sit outside the main checkout, are not
// an ancestor of it (which could collide with the checkout name), and do not
// overlap the spindle store.
func (r *Repo) checkWorktrees(c Control) error {
	folder := realPath(r.worktreeDir(c))
	mainDir := realPath(r.main)
	storeDir := realPath(r.dir)
	switch {
	case pathWithin(folder, mainDir):
		return fmt.Errorf("%s: worktrees: %q lies inside the main checkout; put task worktrees in a folder beside it", controlFile, c.Worktrees)
	case pathWithin(mainDir, folder):
		return fmt.Errorf("%s: worktrees: %q is a parent of the main checkout, so a task could collide with it; use a dedicated folder beside the checkout", controlFile, c.Worktrees)
	case pathWithin(folder, storeDir) || pathWithin(storeDir, folder):
		return fmt.Errorf("%s: worktrees: %q overlaps the spindle store; choose another folder", controlFile, c.Worktrees)
	}
	return nil
}

func unsupported(profile, kind, value string, known []string) error {
	return fmt.Errorf("%s: profiles.%s.%s: this version of spindle does not support %q; it supports %s",
		controlFile, profile, kind, value, cmp.Or(plural(known), "none yet"))
}

// profile returns the profile of a task.
func (c Control) profile(name string) (Profile, error) {
	name = cmp.Or(name, c.Profile)
	p, ok := c.Profiles[name]
	if !ok {
		return p, fmt.Errorf("%s has no profile %q; add it there, or name one of %s in the task",
			controlFile, name, plural(slices.Sorted(maps.Keys(c.Profiles))))
	}
	return p, nil
}
