package dispatch

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/land"
	"github.com/stanlrt/spindle/internal/mergepolicy"
	"github.com/stanlrt/spindle/internal/nudge"
)

func TestParseControl(t *testing.T) {
	defaultPolicy, _ := mergepolicy.Read(nil)
	standard := Control{
		MaxTasks: 2, Shared: []string{"go.sum"}, Profile: "big",
		Profiles: map[string]Profile{"big": {Name: "big", Executor: "big", Harness: "claude-code", Permission: "auto", Lease: time.Hour, ResolveConflicts: true, NudgeTokens: nudge.DefaultNudgeTokens}},
		Policy:   defaultPolicy,
		Review:   DefaultReviewConfig(),
		Plugins:  DefaultPluginsConfig(),
		Land:     DefaultLandConfig(),
		Schedule: DefaultScheduleConfig(),
		LeakLint: DefaultLeakLintConfig(),
	}
	if got, err := parseControl(nil); err != nil || !reflect.DeepEqual(got, standard) {
		t.Errorf("without a file: %+v, %v", got, err)
	}
	// The file of the spec holds the defaults with explicit flags set.
	explicitStandard := standard
	explicitStandard.MaxTasksSet = true
	explicitStandard.ProfileSet = true
	got, err := parseControl([]byte(`
max_tasks = 2
shared    = ["go.sum"]
setup     = ""
worktrees = ""
profile   = "big"

[profiles.big]
executor   = "big"
harness    = "claude-code"
model      = ""
permission = "auto"
lease      = "60m"
`))
	if err != nil || !reflect.DeepEqual(got, explicitStandard) {
		t.Errorf("the file of the spec: %+v, %v", got, err)
	}
	got, err = parseControl([]byte("shared = []\nprofile = \"x\"\n[profiles.x]\nmodel = \"m\"\nlease = \"5m\"\n"))
	want := Control{
		MaxTasks: 2, Shared: []string{}, Profile: "x", ProfileSet: true,
		Profiles: map[string]Profile{"x": {Name: "x", Executor: "big", Harness: "claude-code", Model: "m", Permission: "auto", Lease: 5 * time.Minute, ResolveConflicts: true, NudgeTokens: nudge.DefaultNudgeTokens}},
		Policy:   defaultPolicy,
		Review:   DefaultReviewConfig(),
		Plugins:  DefaultPluginsConfig(),
		Land:     DefaultLandConfig(),
		Schedule: DefaultScheduleConfig(),
		LeakLint: DefaultLeakLintConfig(),
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("another profile: %+v, %v", got, err)
	}
	// Multi-profile config without explicit profile does not synthesize a phantom "big" profile.
	multi, err := parseControl([]byte(`
[profiles.claude]
harness = "claude-code"

[profiles.codex]
harness = "codex"
`))
	if err != nil {
		t.Fatalf("multi-profile control failed: %v", err)
	}
	if multi.ProfileSet || multi.MaxTasksSet {
		t.Errorf("multi-profile flags: ProfileSet=%v MaxTasksSet=%v, want false/false", multi.ProfileSet, multi.MaxTasksSet)
	}
	if _, hasBig := multi.Profiles["big"]; hasBig {
		t.Errorf("multi-profile config unexpectedly synthesized big profile: %+v", multi.Profiles)
	}
	if len(multi.Profiles) != 2 {
		t.Errorf("multi-profile count = %d, want 2", len(multi.Profiles))
	}
	// PR 5 settings: merge, types, [review], [review.fast_path], profile vendor/reviewer/merge/resolve_conflicts.
	pr5, err := parseControl([]byte(`
merge = "by-type"

[types.payments]
paths = ["internal/billing/**"]
merge = "ask"
dual_vendor = true

[review]
cross_vendor = "require"
shard_lines = 1500

[review.fast_path]
enabled = true
max_lines = 25
require_test = false

[profiles.big]
harness = "claude-code"
vendor = "vendor-a"
reviewer = "other"
merge = "by-type"
resolve_conflicts = false

[profiles.other]
harness = "codex"
vendor = "vendor-b"
`))
	if err != nil {
		t.Fatalf("pr5 control failed: %v", err)
	}
	if pr5.Review.CrossVendor != CrossVendorRequire || pr5.Review.ShardLines != 1500 ||
		!pr5.Review.FastPath.Enabled || pr5.Review.FastPath.MaxLines != 25 || pr5.Review.FastPath.RequireTest {
		t.Errorf("pr5 review = %+v", pr5.Review)
	}
	if p := pr5.Profiles["big"]; p.EffectiveVendor() != "vendor-a" || p.Reviewer != "other" || p.Merge != mergepolicy.ByType || p.ResolveConflicts || p.NudgeTokens != nudge.DefaultNudgeTokens {
		t.Errorf("pr5 profile big = %+v", p)
	}
	if p := pr5.Profiles["other"]; p.Permission != "workspace-write" {
		t.Errorf("codex default permission = %q, want workspace-write", p.Permission)
	}
	// Harness-specific permission defaults and explicit overrides.
	permCfg, err := parseControl([]byte(`
[profiles.big]
harness = "claude-code"

[profiles.c]
harness = "codex"

[profiles.c-danger]
harness = "codex"
permission = "danger-full-access"

[profiles.a]
harness = "agy"

[profiles.a-mode]
harness = "agy"
permission = "accept-edits"
`))
	if err != nil {
		t.Fatalf("harness permission defaults failed: %v", err)
	}
	if got := permCfg.Profiles["big"].Permission; got != "auto" {
		t.Errorf("claude-code default permission = %q, want auto", got)
	}
	if got := permCfg.Profiles["c"].Permission; got != "workspace-write" {
		t.Errorf("codex default permission = %q, want workspace-write", got)
	}
	if got := permCfg.Profiles["c-danger"].Permission; got != "danger-full-access" {
		t.Errorf("codex explicit permission = %q, want danger-full-access", got)
	}
	if got := permCfg.Profiles["a"].Permission; got != "dangerously-skip-permissions" {
		t.Errorf("agy default permission = %q, want dangerously-skip-permissions", got)
	}
	if got := permCfg.Profiles["a-mode"].Permission; got != "accept-edits" {
		t.Errorf("agy explicit permission = %q, want accept-edits", got)
	}
	// PR 10: per-profile nudge_tokens defaults and overrides.
	nudgeCfg, err := parseControl([]byte(`
[profiles.big]
harness = "claude-code"
nudge_tokens = 15000

[profiles.quiet]
harness = "claude-code"
nudge_tokens = 0
`))
	if err != nil {
		t.Fatalf("nudge_tokens control failed: %v", err)
	}
	if got := nudgeCfg.Profiles["big"].NudgeTokens; got != 15000 {
		t.Errorf("big.NudgeTokens = %d, want 15000", got)
	}
	if got := nudgeCfg.Profiles["quiet"].NudgeTokens; got != 0 {
		t.Errorf("quiet.NudgeTokens = %d, want 0", got)
	}
	if _, err := parseControl([]byte("[profiles.legacy]\nexecutor = \"small\"\nharness = \"claude-code\"\n")); err == nil || !strings.Contains(err.Error(), `legacy "small" executor`) {
		t.Errorf("executor = small error = %v, want legacy small executor rejection", err)
	}
	// PR 12: optional [plugins] configuration.
	plugCfg, err := parseControl([]byte(`
[plugins]
dirs = ["plugins", "../shared-plugins"]
timeout = "15s"
fast_tier_threshold = "90s"
`))
	if err != nil {
		t.Fatalf("plugins control failed: %v", err)
	}
	if !reflect.DeepEqual(plugCfg.Plugins.Dirs, []string{"plugins", "../shared-plugins"}) {
		t.Errorf("plugins.dirs = %v, want [plugins ../shared-plugins]", plugCfg.Plugins.Dirs)
	}
	if plugCfg.Plugins.Timeout != 15*time.Second {
		t.Errorf("plugins.timeout = %v, want 15s", plugCfg.Plugins.Timeout)
	}
	if plugCfg.Plugins.FastTierThreshold != 90*time.Second {
		t.Errorf("plugins.fast_tier_threshold = %v, want 90s", plugCfg.Plugins.FastTierThreshold)
	}
	// Optional [land] batch_size and remote CI watching configuration.
	for _, tc := range []struct {
		text string
		want int
	}{
		{"", DefaultLandConfig().BatchSize},
		{"[land]\nbatch_size = 1\n", 1},
		{"[land]\nbatch_size = 4\n", 4},
		{"[land]\nbatch_size = 8\n", 8},
	} {
		lc, err := parseControl([]byte(tc.text))
		if err != nil {
			t.Fatalf("parseControl(%q) failed: %v", tc.text, err)
		}
		if lc.Land.BatchSize != tc.want {
			t.Errorf("parseControl(%q).Land.BatchSize = %d, want %d", tc.text, lc.Land.BatchSize, tc.want)
		}
		if lc.Land.WatchPRCI || lc.Land.WatchMainCI {
			t.Errorf("parseControl(%q).Land watch flags = (%v, %v), want (false, false)", tc.text, lc.Land.WatchPRCI, lc.Land.WatchMainCI)
		}
		if lc.Land.CITimeout != DefaultCITimeout {
			t.Errorf("parseControl(%q).Land.CITimeout = %v, want %v", tc.text, lc.Land.CITimeout, DefaultCITimeout)
		}
	}
	landCI, err := parseControl([]byte(`
[land]
batch_size = 2
watch_pr_ci = true
watch_main_ci = true
ci_timeout = "20m"
`))
	if err != nil {
		t.Fatalf("land CI watch control failed: %v", err)
	}
	if landCI.Land.BatchSize != 2 || !landCI.Land.WatchPRCI || !landCI.Land.WatchMainCI || landCI.Land.CITimeout != 20*time.Minute {
		t.Errorf("land CI watch = %+v, want batch_size=2 watch_pr_ci=true watch_main_ci=true ci_timeout=20m", landCI.Land)
	}
	// Optional [capabilities] bindings.
	capCfg, err := parseControl([]byte(`
[capabilities]
browser = "chrome-devtools-axi"
mobile-sim = "simctl"
`))
	if err != nil {
		t.Fatalf("capabilities control failed: %v", err)
	}
	wantCaps := map[string]string{
		"browser":    "chrome-devtools-axi",
		"mobile-sim": "simctl",
	}
	if !reflect.DeepEqual(capCfg.Capabilities, wantCaps) {
		t.Errorf("capabilities = %v, want %v", capCfg.Capabilities, wantCaps)
	}
	// Optional [schedule] priority, fair-share, aging, and admission guardrails.
	schedCfg, err := parseControl([]byte(`
[schedule]
max_high_per_author = 2
aging_window = "45m"
fair_share = false
urgent_authors = ["alice@example.com", "  Bob Maintainer  "]
max_urgent_files = 3
`))
	if err != nil {
		t.Fatalf("schedule control failed: %v", err)
	}
	wantSched := ScheduleConfig{
		MaxHighPerAuthor: 2,
		AgingWindow:      45 * time.Minute,
		FairShare:        false,
		UrgentAuthors:    []string{"alice@example.com", "Bob Maintainer"},
		MaxUrgentFiles:   3,
	}
	if !reflect.DeepEqual(schedCfg.Schedule, wantSched) {
		t.Errorf("schedule = %+v, want %+v", schedCfg.Schedule, wantSched)
	}
	schedZero, err := parseControl([]byte(`
[schedule]
max_high_per_author = 0
aging_window = "0s"
max_urgent_files = 0
`))
	if err != nil {
		t.Fatalf("schedule zero disable failed: %v", err)
	}
	if schedZero.Schedule.MaxHighPerAuthor != 0 || schedZero.Schedule.AgingWindow != 0 || schedZero.Schedule.MaxUrgentFiles != 0 || !schedZero.Schedule.FairShare {
		t.Errorf("schedule zero disable = %+v", schedZero.Schedule)
	}
	// Optional [leak_lint] draft leak scanning configuration.
	llCfg, err := parseControl([]byte(`
[leak_lint]
enabled = false
required = true
only = "secrets"
`))
	if err != nil {
		t.Fatalf("leak_lint control failed: %v", err)
	}
	wantLL := LeakLintConfig{
		Enabled:  false,
		Required: true,
		Only:     "secrets",
	}
	if !reflect.DeepEqual(llCfg.LeakLint, wantLL) {
		t.Errorf("leak_lint = %+v, want %+v", llCfg.LeakLint, wantLL)
	}
	llEmptyOnly, err := parseControl([]byte("[leak_lint]\nonly = \"\"\n"))
	if err != nil {
		t.Fatalf("leak_lint empty only failed: %v", err)
	}
	if !llEmptyOnly.LeakLint.Enabled || llEmptyOnly.LeakLint.Required || llEmptyOnly.LeakLint.Only != "" {
		t.Errorf("leak_lint empty only = %+v, want defaults", llEmptyOnly.LeakLint)
	}
	for text, want := range map[string]string{
		"max_tasks = 0":                                                  "max_tasks: 0 lets no task start; write 1 or more",
		"max_task = 1":                                                   "max_task: is not a known key; remove it, or update spindle",
		"nudge_tokens = 100":                                             "nudge_tokens: is not a known key; remove it, or update spindle",
		"[profiles.big]\nnudge_tokens = -1":                              "profiles.big.nudge_tokens: -1 cannot be negative",
		"Merge = \"ask\"":                                                `Merge: is not a known key; write "merge" in lower case`,
		"[review]\ncross_vendor = \"bad\"":                               `review.cross_vendor: "bad" is not a known word`,
		"[review]\nshard_lines = -1":                                     "review.shard_lines: -1 cannot be negative",
		"[review.fast_path]\nmax_lines = 0":                              "review.fast_path.max_lines: 0 must be above zero",
		"[plugins]\ndirs = [\"\"]":                                       "plugins.dirs: cannot contain an empty path",
		"[plugins]\ndirs = [\" plugins \"]":                              `plugins.dirs: " plugins " starts or ends with whitespace`,
		"[plugins]\ndirs = [\"bad\\tdir\"]":                              "plugins.dirs: ",
		"[plugins]\ndirs = [\"a\\\\b\"]":                                 `plugins.dirs: "a\\b" holds a backslash`,
		"[plugins]\ntimeout = \"0s\"":                                    `plugins.timeout: "0s" is not a time above zero`,
		"[plugins]\ntimeout = \"-5s\"":                                   `plugins.timeout: "-5s" is not a time above zero`,
		"[plugins]\ntimeout = \"soon\"":                                  `plugins.timeout: "soon" is not a time above zero`,
		"[plugins]\nfast_tier_threshold = \"0s\"":                        `plugins.fast_tier_threshold: "0s" is not a time above zero`,
		"[plugins]\nfast_tier_threshold = \"bad\"":                       `plugins.fast_tier_threshold: "bad" is not a time above zero`,
		"[plugins]\nunknown = true":                                      "plugins.unknown: is not a known key",
		"[land]\nbatch_size = 0":                                         "land.batch_size: 0 must be at least 1",
		"[land]\nbatch_size = -1":                                        "land.batch_size: -1 must be at least 1",
		"[land]\nci_timeout = \"0s\"":                                    `land.ci_timeout: "0s" is not a time above zero`,
		"[land]\nci_timeout = \"-5m\"":                                   `land.ci_timeout: "-5m" is not a time above zero`,
		"[land]\nci_timeout = \"soon\"":                                  `land.ci_timeout: "soon" is not a time above zero`,
		"[land]\nci_timeout = \"5m\\n\"":                                 "land.ci_timeout: ",
		"[land]\nunknown = true":                                         "land.unknown: is not a known key",
		"[schedule]\nmax_high_per_author = -1":                           "schedule.max_high_per_author: -1 cannot be negative",
		"[schedule]\naging_window = \"-5m\"":                             `schedule.aging_window: "-5m" is not a non-negative duration`,
		"[schedule]\naging_window = \"soon\"":                            `schedule.aging_window: "soon" is not a non-negative duration`,
		"[schedule]\naging_window = \"5m\\n\"":                           "schedule.aging_window: ",
		"[schedule]\nurgent_authors = [\"\"]":                            "schedule.urgent_authors: cannot contain an empty author",
		"[schedule]\nurgent_authors = [\"   \"]":                         "schedule.urgent_authors: cannot contain an empty author",
		"[schedule]\nurgent_authors = [\"a\\nb\"]":                       "schedule.urgent_authors: ",
		"[schedule]\nmax_urgent_files = -1":                              "schedule.max_urgent_files: -1 cannot be negative",
		"[schedule]\nunknown = true":                                     "schedule.unknown: is not a known key",
		"[leak_lint]\nunknown = true":                                    "leak_lint.unknown: is not a known key",
		"[leak_lint]\nenabled = \"yes\"":                                 "syntax: ",
		"[leak_lint]\nrequired = 1":                                      "syntax: ",
		"[leak_lint]\nonly = 42":                                         "syntax: ",
		"[leak_lint]\nonly = \" secrets \"":                              `leak_lint.only: " secrets " starts or ends with whitespace`,
		"[leak_lint]\nonly = \"   \"":                                    `leak_lint.only: "   " starts or ends with whitespace`,
		"[leak_lint]\nonly = \"secrets\\n\"":                             "leak_lint.only: ",
		"[leak_lint]\nonly = \"-secrets\"":                               `leak_lint.only: "-secrets" cannot start with a hyphen`,
		"[capabilities]\nBrowser = \"tool\"":                             `capabilities.Browser: "Browser" is not kebab-case`,
		"[capabilities]\nbad_cap = \"tool\"":                             `capabilities.bad_cap: "bad_cap" is not kebab-case`,
		"[capabilities]\nbrowser = \"\"":                                 "capabilities.browser: cannot be empty",
		"[capabilities]\nbrowser = \"   \"":                              "capabilities.browser: cannot be empty",
		"[capabilities]\nbrowser = \" tool \"":                           `capabilities.browser: " tool " starts or ends with whitespace`,
		"[capabilities]\nbrowser = \"a\\nb\"":                            "capabilities.browser: ",
		"[capabilities]\nbrowser = \"a\\u0085b\"":                        "has a control character",
		"[capabilities]\nbrowser = \"a\\u009bb\"":                        "has a control character",
		"[capabilities]\nbrowser = \"tool`id`\"":                         "holds a backtick",
		"[capabilities]\nbrowser = \"" + strings.Repeat("x", 121) + "\"": "at most 120 are allowed",
		"[capabilities]\nbrowser = 42":                                   "syntax: ",
		"[profiles.big]\nreviewer = \"no\"":                              `profiles.big.reviewer: there is no profile "no"`,
		"[profiles.big]\nmerge = \"bad\"":                                `profiles.big.merge: "bad" is not a known word`,
		"[profiles.big]\nspeed = 1":                                      "profiles.big.speed: is not a known key",
		"max_tasks = ":                                                   "syntax: ",
		"max_tasks = \"2\"":                                              "syntax: ",
		"shared = [\"a[\"]":                                              `shared: the glob "a[" is malformed`,
		"profile = \"x\"":                                                `profile: there is no profile "x"`,
		"[profiles.big]\nlease = \"soon\"":                               `profiles.big.lease: "soon" is not a time above zero`,
		"[profiles.big]\nlease = \"-1m\"":                                `"-1m" is not a time above zero`,
		"profile = \"\"":                                                 `profile: cannot be empty`,
		"[profiles.\"\"]\nmodel = \"x\"":                                 `profiles: a profile name cannot be empty`,
		"[profiles.big]\npermission = \"\"":                              `profiles.big.permission: cannot be empty`,
		"[profiles.big]\nexecutor = \"\"":                                `profiles.big.executor: cannot be empty`,
		"[profiles.big]\nharness = \"\"":                                 `profiles.big.harness: cannot be empty`,
		"worktrees = \"/tmp/wt\"":                                        `worktrees: "/tmp/wt" must be relative to the main checkout`,
		"worktrees = \"../bad\\tdir\"":                                   `has a control character`,
	} {
		if _, err := parseControl([]byte(text)); err == nil || !strings.Contains(err.Error(), ".spindle.toml: "+want) && !strings.Contains(err.Error(), want) {
			t.Errorf("%q gives %v, want %q", text, err, want)
		}
	}
}

func TestWorktreesValidation(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	r := w.open()
	for _, tc := range []struct {
		wt, want string
	}{
		{".", "lies inside the main checkout"},
		{".wt", "lies inside the main checkout"},
		{"sub/wt", "lies inside the main checkout"},
		{"..", "is a parent of the main checkout"},
		{".git/spindle", "lies inside the main checkout"},
		{"../custom.spindle", ""},
	} {
		data := []byte("worktrees = \"" + tc.wt + "\"\n" + control)
		_, err := r.readControl(data)
		if tc.want == "" {
			if err != nil {
				t.Errorf("worktrees=%q: unexpected error %v", tc.wt, err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("worktrees=%q: got %v, want %q", tc.wt, err, tc.want)
		}
	}
}

func TestParseControlPrices(t *testing.T) {
	t.Parallel()
	data := []byte(`
[prices."model-a"]
input = 3.0
output = 15.0

[prices."model-b"]
input = 0.0
output = 2.5
`)
	c, err := ParseControl(data)
	if err != nil {
		t.Fatalf("ParseControl: %v", err)
	}
	if len(c.Prices) != 2 {
		t.Fatalf("len(Prices) = %d, want 2", len(c.Prices))
	}
	if got := c.Prices["model-a"]; got.Input != 3.0 || got.Output != 15.0 {
		t.Errorf("Prices[model-a] = %+v, want {3.0, 15.0}", got)
	}
	if got := c.Prices["model-b"]; got.Input != 0.0 || got.Output != 2.5 {
		t.Errorf("Prices[model-b] = %+v, want {0.0, 2.5}", got)
	}

	// Default control has nil/empty Prices (zero hardcoded model names).
	def, err := ParseControl(nil)
	if err != nil {
		t.Fatalf("ParseControl(nil): %v", err)
	}
	if len(def.Prices) != 0 {
		t.Errorf("default Prices = %+v, want empty", def.Prices)
	}

	// Reject negative, NaN, Inf, and unknown keys under [prices.<model>].
	for _, bad := range []struct {
		text string
		want string
	}{
		{"[prices.\"model-a\"]\ninput = -1.0\noutput = 2.0\n", "non-negative finite number"},
		{"[prices.\"model-a\"]\ninput = 1.0\noutput = -0.5\n", "non-negative finite number"},
		{"[prices.\"model-a\"]\ninput = nan\noutput = 1.0\n", "non-negative finite number"},
		{"[prices.\"model-a\"]\ninput = inf\noutput = 1.0\n", "non-negative finite number"},
		{"[prices.\"model-a\"]\ncached = 1.0\n", "is not a known key"},
	} {
		if _, err := ParseControl([]byte(bad.text)); err == nil || !strings.Contains(err.Error(), bad.want) {
			t.Errorf("%q -> %v, want %q", bad.text, err, bad.want)
		}
	}
}

func TestParseControlTelemetry(t *testing.T) {
	t.Parallel()

	// Omitting [telemetry] defaults Share to false.
	def, err := ParseControl(nil)
	if err != nil {
		t.Fatalf("ParseControl(nil): %v", err)
	}
	if def.Telemetry.Share {
		t.Errorf("default Telemetry.Share = true, want false")
	}

	// Empty [telemetry] table also defaults Share to false.
	emptyTable, err := ParseControl([]byte("[telemetry]\n"))
	if err != nil {
		t.Fatalf("ParseControl([telemetry]): %v", err)
	}
	if emptyTable.Telemetry.Share {
		t.Errorf("empty [telemetry] Share = true, want false")
	}

	// Explicit share = false.
	off, err := ParseControl([]byte("[telemetry]\nshare = false\n"))
	if err != nil {
		t.Fatalf("ParseControl(share=false): %v", err)
	}
	if off.Telemetry.Share {
		t.Errorf("explicit share=false parsed as true")
	}

	// Explicit share = true.
	on, err := ParseControl([]byte("[telemetry]\nshare = true\n"))
	if err != nil {
		t.Fatalf("ParseControl(share=true): %v", err)
	}
	if !on.Telemetry.Share {
		t.Errorf("explicit share=true parsed as false")
	}

	// Unknown key under [telemetry] is rejected.
	if _, err := ParseControl([]byte("[telemetry]\nendpoint = \"https://example.invalid\"\n")); err == nil || !strings.Contains(err.Error(), "is not a known key") {
		t.Errorf("unknown [telemetry] key -> %v, want unknown key error", err)
	}
}

type fakeCheckPublisher struct {
	prChecks     func(context.Context, string) (land.CheckResult, error)
	commitChecks func(context.Context, string) (land.CheckResult, error)
}

func (fakeCheckPublisher) Publish(context.Context, land.Candidate) (string, error) { return "", nil }
func (fakeCheckPublisher) Lookup(context.Context) (map[string]land.Published, error) {
	return nil, nil
}
func (fakeCheckPublisher) Withdraw(context.Context, string) error { return nil }
func (f fakeCheckPublisher) PRChecks(ctx context.Context, prRef string) (land.CheckResult, error) {
	return f.prChecks(ctx, prRef)
}
func (f fakeCheckPublisher) CommitChecks(ctx context.Context, sha string) (land.CheckResult, error) {
	return f.commitChecks(ctx, sha)
}

func TestJobWatchPRAndMainCI(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repo := &Repo{Options: Options{Now: time.Now, probe: func(string) {}}}

	t.Run("disabled flags skip watcher", func(t *testing.T) {
		called := false
		j := &job{
			Repo: repo,
			publisher: fakeCheckPublisher{
				prChecks: func(context.Context, string) (land.CheckResult, error) {
					called = true
					return land.CheckResult{State: land.CheckFailed}, nil
				},
				commitChecks: func(context.Context, string) (land.CheckResult, error) {
					called = true
					return land.CheckResult{State: land.CheckFailed}, nil
				},
			},
		}
		v := &view{control: Control{Land: DefaultLandConfig()}}
		if err := j.watchPRCI(ctx, v, "https://github.com/o/r/pull/1"); err != nil {
			t.Fatalf("watchPRCI disabled: %v", err)
		}
		if err := j.watchMainCI(ctx, v, "abc123def456"); err != nil {
			t.Fatalf("watchMainCI disabled: %v", err)
		}
		if called {
			t.Error("watcher was called when watch_pr_ci and watch_main_ci were false")
		}
	})

	t.Run("watchPRCI failure surfaces check name and URL", func(t *testing.T) {
		j := &job{
			Repo: repo,
			publisher: fakeCheckPublisher{
				prChecks: func(context.Context, string) (land.CheckResult, error) {
					return land.CheckResult{
						State: land.CheckFailed,
						Total: 1,
						Failed: []land.FailedCheck{{
							Name:       "go-test",
							Conclusion: "failure",
							URL:        "https://github.com/o/r/actions/runs/77",
						}},
					}, nil
				},
			},
		}
		v := &view{control: Control{Land: LandConfig{WatchPRCI: true, CITimeout: 100 * time.Millisecond}}}
		err := j.watchPRCI(ctx, v, "https://github.com/o/r/pull/7")
		var ciErr *ciWatchError
		if !errors.As(err, &ciErr) {
			t.Fatalf("watchPRCI err = %v, want *ciWatchError", err)
		}
		for _, want := range []string{"go-test", "failure", "https://github.com/o/r/actions/runs/77", "pull/7"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("watchPRCI err = %q, want substring %q", err.Error(), want)
			}
		}
	})

	t.Run("watchPRCI timeout does not hang", func(t *testing.T) {
		j := &job{
			Repo: repo,
			publisher: fakeCheckPublisher{
				prChecks: func(context.Context, string) (land.CheckResult, error) {
					return land.CheckResult{State: land.CheckPending, Total: 1}, nil
				},
			},
		}
		v := &view{control: Control{Land: LandConfig{WatchPRCI: true, CITimeout: 30 * time.Millisecond}}}
		err := j.watchPRCI(ctx, v, "https://github.com/o/r/pull/8")
		var ciErr *ciWatchError
		if !errors.As(err, &ciErr) || !strings.Contains(err.Error(), "timed out") {
			t.Fatalf("watchPRCI timeout err = %v, want *ciWatchError mentioning timed out", err)
		}
	})

	t.Run("watchMainCI passed, failed, and timed out", func(t *testing.T) {
		v := &view{control: Control{Land: LandConfig{WatchMainCI: true, CITimeout: 30 * time.Millisecond}}}

		passJob := &job{
			Repo: repo,
			publisher: fakeCheckPublisher{
				commitChecks: func(context.Context, string) (land.CheckResult, error) {
					return land.CheckResult{State: land.CheckPassed, Total: 2}, nil
				},
			},
		}
		if err := passJob.watchMainCI(ctx, v, "0123456789abcdef"); err != nil {
			t.Fatalf("watchMainCI passed: %v", err)
		}

		failJob := &job{
			Repo: repo,
			publisher: fakeCheckPublisher{
				commitChecks: func(context.Context, string) (land.CheckResult, error) {
					return land.CheckResult{
						State: land.CheckFailed,
						Total: 1,
						Failed: []land.FailedCheck{{
							Name:       "main-build",
							Conclusion: "timed_out",
							URL:        "https://github.com/o/r/runs/88",
						}},
					}, nil
				},
			},
		}
		err := failJob.watchMainCI(ctx, v, "0123456789abcdef")
		var ciErr *ciWatchError
		if !errors.As(err, &ciErr) {
			t.Fatalf("watchMainCI fail err = %v, want *ciWatchError", err)
		}
		for _, want := range []string{"0123456789ab", "main-build", "timed_out", "https://github.com/o/r/runs/88"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("watchMainCI fail err = %q, want substring %q", err.Error(), want)
			}
		}

		timeoutJob := &job{
			Repo: repo,
			publisher: fakeCheckPublisher{
				commitChecks: func(context.Context, string) (land.CheckResult, error) {
					return land.CheckResult{State: land.CheckPending, Total: 1}, nil
				},
			},
		}
		err = timeoutJob.watchMainCI(ctx, v, "0123456789abcdef")
		if !errors.As(err, &ciErr) || !strings.Contains(err.Error(), "timed out") {
			t.Fatalf("watchMainCI timeout err = %v, want *ciWatchError mentioning timed out", err)
		}
	})
}
