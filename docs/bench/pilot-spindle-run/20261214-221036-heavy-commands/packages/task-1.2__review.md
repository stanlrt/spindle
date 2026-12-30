# Review package: 42369fd9d3556f7588bc1bbaa642ceabc96e8601..61a0cf66648ff44398f06e1ed5abc068019b29a5
# Scoped to: :(literal)internal/config/config.go :(literal)internal/config/load.go :(literal)internal/config/heavy_test.go
# (no-commit model: changes are uncommitted in the working tree)
# Context: each hunk shows its whole enclosing function (cap: 400 lines per file)

## Files changed
 internal/config/config.go     | 27 +++++++++++++++
 internal/config/heavy_test.go | 76 +++++++++++++++++++++++++++++++++++++++++++
 internal/config/load.go       | 31 +++++++++++++++++-
 3 files changed, 133 insertions(+), 1 deletion(-)

## Diff
diff --git a/internal/config/config.go b/internal/config/config.go
index 3db8ee8..add9e1f 100644
--- a/internal/config/config.go
+++ b/internal/config/config.go
@@ -1,15 +1,16 @@
 // Package config loads spindle's layered configuration and answers which model
 // a role runs on.
 package config
 
 import (
+	"maps"
 	"slices"
 
 	"github.com/stanlrt/spindle/internal/glob"
 	"github.com/stanlrt/spindle/internal/model"
 	"github.com/stanlrt/spindle/internal/pathclass"
 	"github.com/stanlrt/spindle/internal/workspace"
 )
 
 // Config is the effective configuration after every layer has been applied.
 type Config struct {
@@ -155,22 +156,48 @@ func (c *Config) WritersCap() int {
 // Machine holds the host limits that admission checks before starting work. A
 // nil field means the layers did not set it.
 type Machine struct {
 	MinFreeMB      *int     `toml:"min_free_mb"`
 	MaxCPUPressure *float64 `toml:"max_cpu_pressure"`
 	// MaxWriters caps how many writers run at once. Only the built-in and user
 	// layers may set it; it must be positive.
 	MaxWriters *int `toml:"max_writers"`
 	// Contain controls whether a job runs in a resource-contained scope:
 	// auto probes at job start, on probes and warns when containment is
 	// unavailable, off skips it. Only the built-in and user layers may set it.
 	Contain string `toml:"contain"`
+	// Heavy is the load policy for heavy commands. Only the built-in and user
+	// layers may set it.
+	Heavy Heavy `toml:"heavy"`
+}
+
+// Heavy is the machine's load policy for heavy commands: spindle run
+// --heavy applies it. The zero value is no policy.
+type Heavy struct {
+	// Env sets variables in a heavy job's command, replacing inherited values.
+	Env map[string]string `toml:"env"`
+	// Exclusive names the locks a heavy job holds while it runs, in the
+	// forms spindle run --exclusive takes (model.ValidExclusive).
+	Exclusive []string `toml:"exclusive"`
+}
+
+// EnvList returns one NAME=value entry per Env key, sorted by name; nil when
+// Env is empty.
+func (h Heavy) EnvList() []string {
+	if len(h.Env) == 0 {
+		return nil
+	}
+	out := make([]string, 0, len(h.Env))
+	for _, name := range slices.Sorted(maps.Keys(h.Env)) {
+		out = append(out, name+"="+h.Env[name])
+	}
+	return out
 }
 
 // Escalation holds the writer start rungs. Start maps a risk tag to the rung a
 // writer on a leaf with that tag starts at; layers holds the config file that
 // set each entry.
 type Escalation struct {
 	Start  map[model.RiskTag]string
 	layers map[model.RiskTag]string
 }
 
diff --git a/internal/config/heavy_test.go b/internal/config/heavy_test.go
new file mode 100644
index 0000000..1ad9c90
--- /dev/null
+++ b/internal/config/heavy_test.go
@@ -0,0 +1,76 @@
+package config
+
+import (
+	"path/filepath"
+	"reflect"
+	"strings"
+	"testing"
+
+	"github.com/stanlrt/spindle/internal/workspace"
+)
+
+func TestHeavyUserLayerLoads(t *testing.T) {
+	setUser(t, "[machine.heavy]\nenv = { ZETA = \"z\", ALPHA = \"a\" }\nexclusive = [\"gpu\", \"/run/lock/x\"]\n")
+	cfg, _ := mustLoad(t, repoWith(t, ""))
+	h := cfg.Machine.Heavy
+	if got, want := h.EnvList(), []string{"ALPHA=a", "ZETA=z"}; !reflect.DeepEqual(got, want) {
+		t.Errorf("EnvList = %q, want %q", got, want)
+	}
+	if want := []string{"gpu", "/run/lock/x"}; !reflect.DeepEqual(h.Exclusive, want) {
+		t.Errorf("Exclusive = %q, want %q", h.Exclusive, want)
+	}
+}
+
+func TestHeavyDefaultIsNoPolicy(t *testing.T) {
+	setUser(t, "")
+	cfg, _ := mustLoad(t, repoWith(t, ""))
+	if got := cfg.Machine.Heavy.EnvList(); got != nil {
+		t.Errorf("EnvList = %q, want nil", got)
+	}
+	if cfg.Machine.Heavy.Exclusive != nil {
+		t.Errorf("Exclusive = %q, want nil", cfg.Machine.Heavy.Exclusive)
+	}
+}
+
+func TestHeavyRepoFileIsError(t *testing.T) {
+	setUser(t, "")
+	body := "[machine.heavy]\nexclusive = [\"gpu\"]\n"
+	for name, root := range map[string]string{
+		"spindle.toml": repoWith(t, body),
+		"workspace": func() string {
+			r := repoWith(t, "")
+			writeFile(t, filepath.Join(r, workspace.Dir, "spindle.toml"), body)
+			return r
+		}(),
+	} {
+		_, _, err := Load(root)
+		if err == nil || !strings.Contains(err.Error(), "machine.heavy: user config only") {
+			t.Errorf("%s: error = %v, want it to contain %q", name, err, "machine.heavy: user config only")
+		}
+	}
+}
+
+func TestHeavyEnvNameErrors(t *testing.T) {
+	cases := []struct{ body, want string }{
+		{"env = { \"1X\" = \"a\" }", "machine.heavy.env: \"1X\" is not a variable name"},
+		{"env = { SPINDLE_RUN = \"x\" }", "machine.heavy.env: \"SPINDLE_RUN\": SPINDLE_ variables are reserved"},
+		// Names are checked in sorted order, so the first error is stable.
+		{"env = { \"b-x\" = \"1\", \"1A\" = \"2\" }", "machine.heavy.env: \"1A\" is not a variable name"},
+	}
+	for _, c := range cases {
+		setUser(t, "[machine.heavy]\n"+c.body+"\n")
+		_, _, err := Load(repoWith(t, ""))
+		if err == nil || !strings.Contains(err.Error(), c.want) {
+			t.Errorf("%s: error = %v, want it to contain %q", c.body, err, c.want)
+		}
+	}
+}
+
+func TestHeavyExclusiveErrors(t *testing.T) {
+	setUser(t, "[machine.heavy]\nexclusive = [\"rel/x.lock\"]\n")
+	_, _, err := Load(repoWith(t, ""))
+	want := "machine.heavy.exclusive: \"rel/x.lock\": want a name of 1-64 characters of [a-z0-9._-] or an absolute path"
+	if err == nil || !strings.Contains(err.Error(), want) {
+		t.Errorf("error = %v, want it to contain %q", err, want)
+	}
+}
diff --git a/internal/config/load.go b/internal/config/load.go
index d0a15b2..d9e89db 100644
--- a/internal/config/load.go
+++ b/internal/config/load.go
@@ -2,20 +2,21 @@ package config
 
 import (
 	"cmp"
 	_ "embed"
 	"errors"
 	"fmt"
 	"io/fs"
 	"maps"
 	"os"
 	"path/filepath"
+	"regexp"
 	"slices"
 	"strings"
 
 	"github.com/BurntSushi/toml"
 	"github.com/stanlrt/spindle/internal/model"
 	"github.com/stanlrt/spindle/internal/workspace"
 )
 
 //go:embed defaults.toml
 var defaultsTOML []byte
@@ -52,20 +53,21 @@ type layer struct {
 	Capabilities CapOverrides              `toml:"capabilities"`
 }
 
 // layerMachine decodes [machine], with the legacy systemd_scope key.
 type layerMachine struct {
 	MinFreeMB      *int     `toml:"min_free_mb"`
 	MaxCPUPressure *float64 `toml:"max_cpu_pressure"`
 	MaxWriters     *int     `toml:"max_writers"`
 	Contain        string   `toml:"contain"`
 	SystemdScope   *bool    `toml:"systemd_scope"`
+	Heavy          Heavy    `toml:"heavy"`
 }
 
 // layerStatusline decodes [[statusline.wrapped]] and statusline.embedded.
 type layerStatusline struct {
 	Wrapped  []WrappedStatusline `toml:"wrapped"`
 	Embedded bool                `toml:"embedded"`
 }
 
 // layerEscalation decodes [escalation]. Tags stay strings until apply checks
 // them against model.RiskTags.
@@ -320,165 +322,192 @@ func (ld *loader) applyData(idx int, name string, data []byte) error {
 // apply warns once per layer, naming the replacement.
 var ignoredKeys = map[string]string{"thresholds.max_fix_waves": "thresholds.fix_wave_ceiling"}
 
 // pick copies src into dst when the layer set the key path.
 func pick[T any](md *toml.MetaData, dst *T, src T, key ...string) {
 	if md.IsDefined(key...) {
 		*dst = src
 	}
 }
 
+// heavyEnvName is a variable name a heavy job may set.
+var heavyEnvName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
+
+// checkHeavy validates one layer's [machine.heavy] values. Env names are
+// checked in sorted order so the first error is stable.
+func checkHeavy(h Heavy) error {
+	for _, name := range slices.Sorted(maps.Keys(h.Env)) {
+		if !heavyEnvName.MatchString(name) {
+			return fmt.Errorf("machine.heavy.env: %q is not a variable name", name)
+		}
+		if strings.HasPrefix(name, "SPINDLE_") {
+			return fmt.Errorf("machine.heavy.env: %q: SPINDLE_ variables are reserved", name)
+		}
+	}
+	for _, arg := range h.Exclusive {
+		if !model.ValidExclusive(arg) {
+			return fmt.Errorf("machine.heavy.exclusive: %q: want a name of 1-64 characters of [a-z0-9._-] or an absolute path", arg)
+		}
+	}
+	return nil
+}
+
 // capKeys names the capability keys and reaches each field of a CapOverrides.
 var capKeys = []struct {
 	key   string
 	field func(*CapOverrides) **bool
 }{
 	{"advisor", func(o *CapOverrides) **bool { return &o.Advisor }},
 	{"resume", func(o *CapOverrides) **bool { return &o.Resume }},
 	{"nested_search", func(o *CapOverrides) **bool { return &o.NestedSearch }},
 }
 
 func capKey(harness, key string) string {
 	return "harnesses." + harness + ".capabilities." + key
 }
 
 func (ld *loader) apply(idx int, name string, l *layer, md *toml.MetaData) error {
 	c := ld.c
 	if idx > 1 {
-		for _, key := range [][]string{{"processes"}, {"machine", "systemd_scope"}, {"machine", "contain"}, {"machine", "max_writers"}, {"statusline"}, {"harness"}} {
+		for _, key := range [][]string{{"processes"}, {"machine", "systemd_scope"}, {"machine", "contain"}, {"machine", "max_writers"}, {"machine", "heavy"}, {"statusline"}, {"harness"}} {
 			if md.IsDefined(key...) {
 				return fmt.Errorf("%s: user config only", strings.Join(key, "."))
 			}
 		}
 	}
 	if err := checkWrapped(l.Statusline.Wrapped); err != nil {
 		return err
 	}
 	if md.IsDefined("harness") {
 		c.Harness = l.Harness
 		ld.harnessFile = name
 	}
 
 	if err := ld.applyRoles(idx, name, l, md); err != nil {
 		return err
 	}
 	if err := ld.applyHarnesses(idx, l, md); err != nil {
 		return err
 	}
 	if err := ld.collectLegacy(idx, name, l, md); err != nil {
 		return err
 	}
 
 	for _, key := range slices.Sorted(maps.Keys(ignoredKeys)) {
 		if md.IsDefined(strings.Split(key, ".")...) {
 			c.Warnings = append(c.Warnings, fmt.Sprintf("%s: %s is ignored; use %s (its meaning changed; the value does not carry)", name, key, ignoredKeys[key]))
 		}
 	}
 	pick(md, &c.Thresholds.MaxFiles, l.Thresholds.MaxFiles, "thresholds", "max_files")
 	pick(md, &c.Thresholds.MaxModules, l.Thresholds.MaxModules, "thresholds", "max_modules")
 	pick(md, &c.Thresholds.MaxBriefLines, l.Thresholds.MaxBriefLines, "thresholds", "max_brief_lines")
 	pick(md, &c.Thresholds.MaxDiffLines, l.Thresholds.MaxDiffLines, "thresholds", "max_diff_lines")
 	pick(md, &c.Thresholds.MaxDepth, l.Thresholds.MaxDepth, "thresholds", "max_depth")
 	pick(md, &c.Thresholds.MaxChildren, l.Thresholds.MaxChildren, "thresholds", "max_children")
 	pick(md, &c.Thresholds.MaxLeaves, l.Thresholds.MaxLeaves, "thresholds", "max_leaves")
 	pick(md, &c.Thresholds.MaxFixRounds, l.Thresholds.MaxFixRounds, "thresholds", "max_fix_rounds")
 	pick(md, &c.Thresholds.MaxFixWaves, l.Thresholds.MaxFixWaves, "thresholds", "fix_wave_ceiling")
 	pick(md, &c.Thresholds.MaxContextRounds, l.Thresholds.MaxContextRounds, "thresholds", "max_context_rounds")
 
 	pick(md, &c.Deadlines.AgentMinutes, l.Deadlines.AgentMinutes, "deadlines", "agent_minutes")
 	pick(md, &c.Deadlines.JobMinutes, l.Deadlines.JobMinutes, "deadlines", "job_minutes")
 	pick(md, &c.Deadlines.QueueMinutes, l.Deadlines.QueueMinutes, "deadlines", "queue_minutes")
 	pick(md, &c.Deadlines.IdleMinutes, l.Deadlines.IdleMinutes, "deadlines", "idle_minutes")
 
+	if err := checkHeavy(l.Machine.Heavy); err != nil {
+		return err
+	}
+	pick(md, &c.Machine.Heavy.Env, l.Machine.Heavy.Env, "machine", "heavy", "env")
+	pick(md, &c.Machine.Heavy.Exclusive, l.Machine.Heavy.Exclusive, "machine", "heavy", "exclusive")
 	pick(md, &c.Machine.MinFreeMB, l.Machine.MinFreeMB, "machine", "min_free_mb")
 	pick(md, &c.Machine.MaxCPUPressure, l.Machine.MaxCPUPressure, "machine", "max_cpu_pressure")
 	pick(md, &c.Machine.MaxWriters, l.Machine.MaxWriters, "machine", "max_writers")
 	if md.IsDefined("machine", "contain") {
 		switch l.Machine.Contain {
 		case ContainAuto, ContainOn, ContainOff:
 		default:
 			return fmt.Errorf("machine.contain must be %s, %s or %s, got %q", ContainAuto, ContainOn, ContainOff, l.Machine.Contain)
 		}
 		c.Machine.Contain = l.Machine.Contain
 		ld.mark("machine.contain", idx)
 	}
 
 	for _, tag := range slices.Sorted(maps.Keys(l.Escalation.Start)) {
 		if !model.RiskTag(tag).Valid() {
 			return fmt.Errorf("escalation.start: unknown risk tag %q (allowed: %s)", tag, model.RiskTagList())
 		}
 		c.Escalation.Start[model.RiskTag(tag)] = l.Escalation.Start[tag]
 		c.Escalation.layers[model.RiskTag(tag)] = name
 	}
 
 	if md.IsDefined("modules", "markers") && slices.Contains(l.Modules.Markers, "") {
 		return errors.New("modules.markers: empty pattern")
 	}
 	pick(md, &c.Modules.Markers, l.Modules.Markers, "modules", "markers")
 
 	if err := ld.applyClasses(l, md); err != nil {
 		return err
 	}
 	for class, gates := range l.Gates {
 		c.Gates[class] = gates
 	}
 
 	pick(md, &c.Review.ContextCap, l.Review.ContextCap, "review", "context_cap")
 	for _, f := range l.Review.InstructionFiles {
 		if err := CheckInstructionFile(f); err != nil {
 			return err
 		}
 	}
 	pick(md, &c.Review.InstructionFiles, l.Review.InstructionFiles, "review", "instruction_files")
 	if md.IsDefined("review", "plan") {
 		switch l.Review.Plan {
 		case PlanReviewAlways, PlanReviewInitial, PlanReviewNever:
 		default:
 			return fmt.Errorf("review.plan must be %s, %s or %s, got %q", PlanReviewAlways, PlanReviewInitial, PlanReviewNever, l.Review.Plan)
 		}
 	}
 	pick(md, &c.Review.Plan, l.Review.Plan, "review", "plan")
 
 	pick(md, &c.Commit.Trailers, l.Commit.Trailers, "commit", "trailers")
 	if md.IsDefined("commit", "subject") {
 		if err := CheckTemplate("commit.subject", l.Commit.Subject, []string{"type", "slug", "title"}, []string{"title"}); err != nil {
 			return err
 		}
 		c.Commit.Subject = l.Commit.Subject
 	}
 	pick(md, &c.Commit.Types, l.Commit.Types, "commit", "types")
 
 	if md.IsDefined("branch", "name") {
 		if err := CheckTemplate("branch.name", l.Branch.Name, []string{"type", "slug"}, []string{"slug"}); err != nil {
 			return err
 		}
 		c.Branch.Name = l.Branch.Name
 	}
 	pick(md, &c.Branch.Protected, l.Branch.Protected, "branch", "protected")
 
 	if slices.Contains(l.Commands.Shell, "") {
 		return errors.New("commands.shell: empty word")
 	}
 	pick(md, &c.Commands.Shell, l.Commands.Shell, "commands", "shell")
 
 	for key, price := range l.Prices {
 		c.Prices[key] = price
 	}
 
 	pick(md, &c.Artifacts.Mode, l.Artifacts.Mode, "artifacts", "mode")
 	pick(md, &c.Artifacts.Dir, l.Artifacts.Dir, "artifacts", "dir")
 	for _, e := range l.Processes.Spare {
 		if !filepath.IsAbs(e.Exe) {
 			return errors.New("processes.spare: exe must be an absolute path")
 		}
 	}
 	pick(md, &c.Processes.Spare, l.Processes.Spare, "processes", "spare")
 	for i, h := range l.Processes.Shared {
 		if err := CheckSharedHelper(i, h); err != nil {
 			return err
 		}
 	}
 	pick(md, &c.Processes.Shared, l.Processes.Shared, "processes", "shared")
 	return nil
 }
 
 // applyRoles merges [roles] and [[roles.override]].
