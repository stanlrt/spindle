package dispatch

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/mergepolicy"
)

func TestParseControl(t *testing.T) {
	defaultPolicy, _ := mergepolicy.Read(nil)
	standard := Control{
		MaxTasks: 2, Shared: []string{"go.sum"}, Profile: "big",
		Profiles: map[string]Profile{"big": {Name: "big", Executor: "big", Harness: "claude-code", Permission: "auto", Lease: time.Hour, ResolveConflicts: true}},
		Policy:   defaultPolicy,
		Review:   DefaultReviewConfig(),
	}
	if got, err := parseControl(nil); err != nil || !reflect.DeepEqual(got, standard) {
		t.Errorf("without a file: %+v, %v", got, err)
	}
	// The file of the spec holds the defaults.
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
	if err != nil || !reflect.DeepEqual(got, standard) {
		t.Errorf("the file of the spec: %+v, %v", got, err)
	}
	got, err = parseControl([]byte("shared = []\nprofile = \"x\"\n[profiles.x]\nmodel = \"m\"\nlease = \"5m\"\n"))
	want := Control{
		MaxTasks: 2, Shared: []string{}, Profile: "x",
		Profiles: map[string]Profile{"x": {Name: "x", Executor: "big", Harness: "claude-code", Model: "m", Permission: "auto", Lease: 5 * time.Minute, ResolveConflicts: true}},
		Policy:   defaultPolicy,
		Review:   DefaultReviewConfig(),
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("another profile: %+v, %v", got, err)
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
	if p := pr5.Profiles["big"]; p.EffectiveVendor() != "vendor-a" || p.Reviewer != "other" || p.Merge != mergepolicy.ByType || p.ResolveConflicts {
		t.Errorf("pr5 profile big = %+v", p)
	}
	for text, want := range map[string]string{
		"max_tasks = 0":                     "max_tasks: 0 lets no task start; write 1 or more",
		"max_task = 1":                      "max_task: is not a known key; remove it, or update spindle",
		"Merge = \"ask\"":                   `Merge: is not a known key; write "merge" in lower case`,
		"[review]\ncross_vendor = \"bad\"":  `review.cross_vendor: "bad" is not a known word`,
		"[review]\nshard_lines = -1":        "review.shard_lines: -1 cannot be negative",
		"[review.fast_path]\nmax_lines = 0": "review.fast_path.max_lines: 0 must be above zero",
		"[profiles.big]\nreviewer = \"no\"": `profiles.big.reviewer: there is no profile "no"`,
		"[profiles.big]\nmerge = \"bad\"":   `profiles.big.merge: "bad" is not a known word`,
		"[profiles.big]\nspeed = 1":         "profiles.big.speed: is not a known key",
		"max_tasks = ":                      "syntax: ",
		"max_tasks = \"2\"":                 "syntax: ",
		"shared = [\"a[\"]":                 `shared: the glob "a[" is malformed`,
		"profile = \"x\"":                   `profile: there is no profile "x"`,
		"[profiles.big]\nlease = \"soon\"":  `profiles.big.lease: "soon" is not a time above zero`,
		"[profiles.big]\nlease = \"-1m\"":   `"-1m" is not a time above zero`,
		"profile = \"\"":                    `profile: cannot be empty`,
		"[profiles.\"\"]\nmodel = \"x\"":    `profiles: a profile name cannot be empty`,
		"[profiles.big]\npermission = \"\"": `profiles.big.permission: cannot be empty`,
		"[profiles.big]\nexecutor = \"\"":   `profiles.big.executor: cannot be empty`,
		"[profiles.big]\nharness = \"\"":    `profiles.big.harness: cannot be empty`,
		"worktrees = \"/tmp/wt\"":           `worktrees: "/tmp/wt" must be relative to the main checkout`,
		"worktrees = \"../bad\\tdir\"":      `has a control character`,
	} {
		if _, err := parseControl([]byte(text)); err == nil || !strings.Contains(err.Error(), "docs/spindle/control.toml: "+want) && !strings.Contains(err.Error(), want) {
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
