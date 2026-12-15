package config

import (
	"cmp"
	_ "embed"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/workspace"
)

//go:embed defaults.toml
var defaultsTOML []byte

// builtinLayer is the Source.Layer name of the embedded defaults.
const builtinLayer = "built-in defaults"

// layer is one decoded config file. Every section is decoded as its real type
// so unset keys stay zero; apply uses md.IsDefined to tell unset from zero.
// Roles, Harnesses, Classes and Models stay Primitive maps: each entry has
// more than one accepted form.
type layer struct {
	Harness    string                    `toml:"harness"`
	Roles      map[string]toml.Primitive `toml:"roles"`
	Harnesses  map[string]toml.Primitive `toml:"harnesses"`
	Thresholds Thresholds                `toml:"thresholds"`
	Deadlines  Deadlines                 `toml:"deadlines"`
	Machine    layerMachine              `toml:"machine"`
	Escalation layerEscalation           `toml:"escalation"`
	Modules    Modules                   `toml:"modules"`
	Classes    map[string]toml.Primitive `toml:"classes"`
	Gates      map[string][]Gate         `toml:"gates"`
	Review     Review                    `toml:"review"`
	Commit     Commit                    `toml:"commit"`
	Branch     Branch                    `toml:"branch"`
	Commands   Commands                  `toml:"commands"`
	Prices     map[string]model.Price    `toml:"prices"`
	Artifacts  workspace.Artifacts       `toml:"artifacts"`
	Processes  Processes                 `toml:"processes"`
	Statusline layerStatusline           `toml:"statusline"`

	// Legacy keys: translated to the keys above in finalize.
	Models       map[string]toml.Primitive `toml:"models"`
	Capabilities CapOverrides              `toml:"capabilities"`
}

// layerMachine decodes [machine], with the legacy systemd_scope key.
type layerMachine struct {
	MinFreeMB      *int     `toml:"min_free_mb"`
	MaxCPUPressure *float64 `toml:"max_cpu_pressure"`
	MaxWriters     *int     `toml:"max_writers"`
	MinFreeDiskMB  *int     `toml:"min_free_disk_mb"`
	Contain        string   `toml:"contain"`
	SystemdScope   *bool    `toml:"systemd_scope"`
}

// layerStatusline decodes [[statusline.wrapped]] and statusline.embedded.
type layerStatusline struct {
	Wrapped  []WrappedStatusline `toml:"wrapped"`
	Embedded bool                `toml:"embedded"`
}

// layerEscalation decodes [escalation]. Tags stay strings until apply checks
// them against model.RiskTags.
type layerEscalation struct {
	Start map[string]string `toml:"start"`
}

// legacyLayer holds the legacy keys one layer used, until finalize can
// translate them for the final active harness.
type legacyLayer struct {
	idx  int
	file string
	// models maps harness, then role, to the old choice.
	models    map[string]map[string]legacyChoice
	overrides []rawOverride[legacyChoice]
	// caps is the old global [capabilities] table; nil when unused.
	caps *CapOverrides
	// scope is the old machine.systemd_scope; used says it was set.
	scope     *bool
	scopeUsed bool
}

// loader accumulates the layers into one Config. setBy records which layers
// set each new key, so finalize can tell whether a legacy key is shadowed.
type loader struct {
	c           *Config
	chosen      map[string]string
	setBy       map[string][]int
	overrideIdx []int
	harnessFile string
	legacy      []legacyLayer
}

func newLoader() *loader {
	return &loader{
		c: &Config{
			Harnesses: map[string]HarnessEntry{},
			Roles:     map[string]RoleChoice{},
			Classes:   map[string][]string{},
			Traits:    map[string][]string{},
			Gates:     map[string][]Gate{},
			Prices:    map[string]model.Price{},
			Escalation: Escalation{
				Start:  map[model.RiskTag]string{},
				layers: map[model.RiskTag]string{},
			},
		},
		chosen: map[string]string{},
		setBy:  map[string][]int{},
	}
}

// mark records that layer idx set key.
func (ld *loader) mark(key string, idx int) {
	ld.setBy[key] = append(ld.setBy[key], idx)
}

// last returns the highest layer index that set key, or -1.
func (ld *loader) last(key string) int {
	if s := ld.setBy[key]; len(s) > 0 {
		return s[len(s)-1]
	}
	return -1
}

// setIn reports whether layer idx set key.
func (ld *loader) setIn(key string, idx int) bool {
	return slices.Contains(ld.setBy[key], idx)
}

// Defaults returns the built-in layer alone. It panics only if defaults.toml
// is invalid.
func Defaults() *Config {
	ld := newLoader()
	if err := ld.applyData(0, builtinLayer, defaultsTOML); err != nil {
		panic(fmt.Sprintf("config: built-in defaults: %v", err))
	}
	if err := ld.finalize(); err != nil {
		panic(fmt.Sprintf("config: built-in defaults: %v", err))
	}
	return ld.c
}

// Load reads the layers, last wins: the embedded defaults, then the user file
// ($XDG_CONFIG_HOME/spindle/config.toml, falling back to
// ~/.config/spindle/config.toml), then <repoRoot>/spindle.toml, then
// <repoRoot>/<workspace.Dir>/spindle.toml. Missing files are skipped. It also
// returns the layer that last set each roles.<role>. Maps and
// [[roles.override]] tables merge across layers; later layers' overrides come
// after earlier ones and so win on a clash. Legacy keys are translated after
// the last layer; Config.Warnings holds one warning per legacy key use.
func Load(repoRoot string) (*Config, []Source, error) {
	ld := newLoader()
	if err := ld.applyData(0, builtinLayer, defaultsTOML); err != nil {
		return nil, nil, err
	}

	user, err := UserFile()
	if err != nil {
		return nil, nil, err
	}
	paths := []string{
		user,
		filepath.Join(repoRoot, "spindle.toml"),
		filepath.Join(repoRoot, workspace.Dir, "spindle.toml"),
	}
	for i, path := range paths {
		data, err := os.ReadFile(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, nil, fmt.Errorf("config: read %s: %w", path, err)
		}
		if err := ld.applyData(i+1, path, data); err != nil {
			return nil, nil, err
		}
	}
	if err := ld.finalize(); err != nil {
		return nil, nil, err
	}
	return ld.c, ld.sources(), nil
}

// UserFile returns the path of the user config file:
// $XDG_CONFIG_HOME/spindle/config.toml, falling back to
// ~/.config/spindle/config.toml.
func UserFile() (string, error) {
	dir := os.Getenv("XDG_CONFIG_HOME")
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("config: find home: %w", err)
		}
		dir = filepath.Join(home, ".config")
	}
	return filepath.Join(dir, "spindle", "config.toml"), nil
}

// WrappedCommand returns the command of the last user-file
// [[statusline.wrapped]] entry for settings. ok is false when there is none;
// err is the error reading the user file.
func WrappedCommand(settings string) (command string, ok bool, err error) {
	entries, err := UserStatusline()
	if err != nil {
		return "", false, err
	}
	for i := len(entries) - 1; i >= 0; i-- {
		if entries[i].Settings == settings {
			return entries[i].Command, true, nil
		}
	}
	return "", false, nil
}

// UserStatusline returns the [[statusline.wrapped]] entries of the user file
// in file order; readers take the last match. A missing file returns nil, nil.
// It reads no other layer and ignores every other key (Load checks those).
func UserStatusline() ([]WrappedStatusline, error) {
	sl, path, err := userStatuslineLayer()
	if err != nil {
		return nil, err
	}
	if err := checkWrapped(sl.Wrapped); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return sl.Wrapped, nil
}

// StatuslineEmbedded reports statusline.embedded in the user file: the user's
// own status line already embeds the spindle segment. A missing file or an
// absent key returns false, nil. It reads no other layer.
func StatuslineEmbedded() (bool, error) {
	sl, _, err := userStatuslineLayer()
	if err != nil {
		return false, err
	}
	return sl.Embedded, nil
}

// decodeUserFile decodes the user file into v and returns its path. found is
// false when the file is missing, and v is left as it was.
func decodeUserFile(v any) (path string, found bool, err error) {
	path, err = UserFile()
	if err != nil {
		return "", false, err
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return path, false, nil
	}
	if err != nil {
		return path, false, fmt.Errorf("config: read %s: %w", path, err)
	}
	if _, err := toml.Decode(string(data), v); err != nil {
		return path, false, fmt.Errorf("%s: %w", path, err)
	}
	return path, true, nil
}

// userStatuslineLayer reads and decodes the [statusline] table of the user
// file, returning the file path too. A missing file returns the zero layer.
func userStatuslineLayer() (layerStatusline, string, error) {
	var l struct {
		Statusline layerStatusline `toml:"statusline"`
	}
	path, _, err := decodeUserFile(&l)
	if err != nil {
		return layerStatusline{}, path, err
	}
	return l.Statusline, path, nil
}

// UserMinFreeDiskMB returns machine.min_free_disk_mb from the user file and
// the file's path. set is false when the file or the key is missing. It reads
// no other layer and checks no other key (Load checks those), so a broken
// repo config does not block `spindle run`.
func UserMinFreeDiskMB() (mb int, set bool, path string, err error) {
	var l struct {
		Machine struct {
			MinFreeDiskMB *int `toml:"min_free_disk_mb"`
		} `toml:"machine"`
	}
	path, found, err := decodeUserFile(&l)
	if err != nil {
		return 0, false, path, err
	}
	if !found {
		return 0, false, path, nil
	}
	if err := checkMinFreeDiskMB(l.Machine.MinFreeDiskMB); err != nil {
		return 0, false, path, fmt.Errorf("%s: %w", path, err)
	}
	if l.Machine.MinFreeDiskMB == nil {
		return 0, false, path, nil
	}
	return *l.Machine.MinFreeDiskMB, true, path, nil
}

// checkMinFreeDiskMB refuses a set machine.min_free_disk_mb that is not
// positive.
func checkMinFreeDiskMB(v *int) error {
	if v != nil && *v <= 0 {
		return fmt.Errorf("machine.min_free_disk_mb must be positive, got %d", *v)
	}
	return nil
}

// checkWrapped validates [[statusline.wrapped]] entries.
func checkWrapped(entries []WrappedStatusline) error {
	for i, e := range entries {
		if !filepath.IsAbs(e.Settings) {
			return fmt.Errorf("statusline.wrapped[%d]: settings must be an absolute path", i)
		}
		if e.Command == "" {
			return fmt.Errorf("statusline.wrapped[%d]: command is empty", i)
		}
	}
	return nil
}

func (ld *loader) sources() []Source {
	out := make([]Source, 0, len(ld.chosen))
	for role, layer := range ld.chosen {
		out = append(out, Source{Role: model.Role(role), Layer: layer})
	}
	slices.SortFunc(out, func(a, b Source) int { return cmp.Compare(a.Role, b.Role) })
	return out
}

// applyData decodes one layer, merges it into the loader, and rejects keys
// nothing consumed, then validates the merged result. idx is the layer index:
// 0 built-in, 1 user, 2 repo, 3 workspace. Only layers 0 and 1 may set the
// user-only keys.
func (ld *loader) applyData(idx int, name string, data []byte) error {
	var l layer
	md, err := toml.Decode(string(data), &l)
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	if err := ld.apply(idx, name, &l, &md); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	for _, k := range md.Undecoded() {
		if _, ok := ignoredKeys[k.String()]; !ok {
			return fmt.Errorf("%s: unknown key %s", name, k.String())
		}
	}
	if err := ld.c.validate(); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
}

// ignoredKeys maps each retired key whose meaning changed to the key that
// replaces it: a layer that sets one loads, the value does not carry, and
// apply warns once per layer, naming the replacement.
var ignoredKeys = map[string]string{"thresholds.max_fix_waves": "thresholds.fix_wave_ceiling"}

// pick copies src into dst when the layer set the key path.
func pick[T any](md *toml.MetaData, dst *T, src T, key ...string) {
	if md.IsDefined(key...) {
		*dst = src
	}
}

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
		for _, key := range [][]string{{"processes"}, {"machine", "systemd_scope"}, {"machine", "contain"}, {"machine", "max_writers"}, {"machine", "min_free_disk_mb"}, {"statusline"}, {"harness"}} {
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

	pick(md, &c.Machine.MinFreeMB, l.Machine.MinFreeMB, "machine", "min_free_mb")
	pick(md, &c.Machine.MaxCPUPressure, l.Machine.MaxCPUPressure, "machine", "max_cpu_pressure")
	pick(md, &c.Machine.MaxWriters, l.Machine.MaxWriters, "machine", "max_writers")
	pick(md, &c.Machine.MinFreeDiskMB, l.Machine.MinFreeDiskMB, "machine", "min_free_disk_mb")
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
func (ld *loader) applyRoles(idx int, name string, l *layer, md *toml.MetaData) error {
	for _, role := range slices.Sorted(maps.Keys(l.Roles)) {
		prim := l.Roles[role]
		if role == "override" {
			tables, err := decodeOverrideTables(md, prim, decodeChoice)
			if err != nil {
				return fmt.Errorf("roles.override: %w", err)
			}
			for i, t := range tables {
				for _, r := range slices.Sorted(maps.Keys(t.Roles)) {
					if err := CheckRoleChoice(r, t.Roles[r], true); err != nil {
						return fmt.Errorf("roles.override: override %d: %w", i+1, err)
					}
				}
				ld.c.RoleOverrides = append(ld.c.RoleOverrides, RoleOverride{Paths: t.Paths, Roles: t.Roles})
				ld.overrideIdx = append(ld.overrideIdx, idx)
			}
			if len(tables) > 0 {
				ld.mark("roles.override", idx)
			}
			continue
		}
		rc, err := decodeChoice(md, prim)
		if err != nil {
			return fmt.Errorf("roles.%s: %w", role, err)
		}
		if err := CheckRoleChoice(role, rc, false); err != nil {
			return err
		}
		ld.c.Roles[role] = rc
		ld.chosen[role] = name
		ld.mark("roles."+role, idx)
	}
	return nil
}

// applyHarnesses merges [harnesses.<h>]: tiers key by key, capabilities per
// key a layer set.
func (ld *loader) applyHarnesses(idx int, l *layer, md *toml.MetaData) error {
	for _, h := range slices.Sorted(maps.Keys(l.Harnesses)) {
		if !model.ValidTagName(h) {
			return fmt.Errorf("harnesses: %q is not a valid harness name", h)
		}
		var raw struct {
			Tiers        map[string]toml.Primitive `toml:"tiers"`
			Capabilities CapOverrides              `toml:"capabilities"`
			AgentType    string                    `toml:"agent_type"`
		}
		if err := md.PrimitiveDecode(l.Harnesses[h], &raw); err != nil {
			return fmt.Errorf("harnesses.%s: %w", h, err)
		}
		tiers := map[string]TierModel{}
		for _, tier := range slices.Sorted(maps.Keys(raw.Tiers)) {
			tm, err := decodeTier(md, raw.Tiers[tier])
			if err != nil {
				return fmt.Errorf("harnesses.%s.tiers.%s: %w", h, tier, err)
			}
			tiers[tier] = tm
		}
		if md.IsDefined("harnesses", h, "tiers") {
			if err := CheckTiers(h, tiers); err != nil {
				return err
			}
		}
		entry := ld.c.Harnesses[h]
		if entry.Tiers == nil {
			entry.Tiers = map[string]TierModel{}
		}
		maps.Copy(entry.Tiers, tiers)
		if md.IsDefined("harnesses", h, "agent_type") {
			entry.AgentType = raw.AgentType
		}
		for _, ck := range capKeys {
			if v := *ck.field(&raw.Capabilities); v != nil {
				*ck.field(&entry.Capabilities) = v
				ld.mark(capKey(h, ck.key), idx)
			}
		}
		ld.c.Harnesses[h] = entry
	}
	return nil
}

// applyClasses merges [classes]: a class is a glob list or a table with globs
// and traits. A list drops the class's traits entry.
func (ld *loader) applyClasses(l *layer, md *toml.MetaData) error {
	for _, class := range slices.Sorted(maps.Keys(l.Classes)) {
		prim := l.Classes[class]
		var globs []string
		if err := md.PrimitiveDecode(prim, &globs); err == nil {
			if slices.Contains(globs, "") {
				return fmt.Errorf("classes.%s: empty pattern", class)
			}
			ld.c.Classes[class] = globs
			delete(ld.c.Traits, class)
			continue
		}
		var tbl struct {
			Globs  []string `toml:"globs"`
			Traits []string `toml:"traits"`
		}
		if err := md.PrimitiveDecode(prim, &tbl); err != nil {
			return fmt.Errorf("classes.%s: want a glob list or { globs, traits } table: %w", class, err)
		}
		if slices.Contains(tbl.Globs, "") {
			return fmt.Errorf("classes.%s: empty pattern", class)
		}
		ld.c.Classes[class] = tbl.Globs
		if !md.IsDefined("classes", class, "traits") {
			delete(ld.c.Traits, class)
			continue
		}
		if err := CheckTraits(class, tbl.Traits); err != nil {
			return err
		}
		if tbl.Traits == nil {
			tbl.Traits = []string{}
		}
		ld.c.Traits[class] = tbl.Traits
	}
	return nil
}

// collectLegacy decodes the legacy keys of one layer and queues them for
// finalize. It checks only what needs no tier table.
func (ld *loader) collectLegacy(idx int, name string, l *layer, md *toml.MetaData) error {
	lg := legacyLayer{idx: idx, file: name, models: map[string]map[string]legacyChoice{}}
	used := false
	for _, h := range slices.Sorted(maps.Keys(l.Models)) {
		used = true
		prim := l.Models[h]
		if h == "override" {
			tables, err := decodeOverrideTables(md, prim, decodeLegacyChoice)
			if err != nil {
				return fmt.Errorf("models.override: %w", err)
			}
			lg.overrides = tables
			continue
		}
		var roles map[string]toml.Primitive
		if err := md.PrimitiveDecode(prim, &roles); err != nil {
			return fmt.Errorf("models.%s: %w", h, err)
		}
		lg.models[h] = map[string]legacyChoice{}
		for _, role := range slices.Sorted(maps.Keys(roles)) {
			if !model.Role(role).Valid() {
				return fmt.Errorf("unknown role %q in models.%s", role, h)
			}
			choice, err := decodeLegacyChoice(md, roles[role])
			if err != nil {
				return fmt.Errorf("models.%s.%s: %w", h, role, err)
			}
			lg.models[h][role] = choice
		}
	}
	if md.IsDefined("capabilities") {
		used = true
		lg.caps = &l.Capabilities
	}
	if md.IsDefined("machine", "systemd_scope") {
		used = true
		lg.scope, lg.scopeUsed = l.Machine.SystemdScope, true
	}
	if used {
		ld.legacy = append(ld.legacy, lg)
	}
	return nil
}

// decodeNameOrTable reads a value given either as a bare name or as an inline
// table. fromName builds the value from a name; the table decodes into T.
// hint names both forms in the error for a value that is neither.
func decodeNameOrTable[T any](md *toml.MetaData, prim toml.Primitive, fromName func(string) T, hint string) (T, error) {
	var name string
	if err := md.PrimitiveDecode(prim, &name); err == nil {
		return fromName(name), nil
	}
	var v T
	if err := md.PrimitiveDecode(prim, &v); err != nil {
		var zero T
		return zero, fmt.Errorf("want %s: %w", hint, err)
	}
	return v, nil
}

// decodeChoice reads a role choice given either as a bare tier name or as an
// inline table with tier, effort and escalate_to.
func decodeChoice(md *toml.MetaData, prim toml.Primitive) (RoleChoice, error) {
	return decodeNameOrTable(md, prim, func(name string) RoleChoice {
		return RoleChoice{Tier: name}
	}, "a tier name or { tier, effort, escalate_to } table")
}

// decodeLegacyChoice reads an old model choice given either as a bare model
// name or as an inline table with model, effort and escalate_to.
func decodeLegacyChoice(md *toml.MetaData, prim toml.Primitive) (legacyChoice, error) {
	return decodeNameOrTable(md, prim, func(name string) legacyChoice {
		return legacyChoice{Model: name}
	}, "a model name or { model, effort, escalate_to } table")
}

// decodeTier reads a tier mapping given either as a bare model name or as an
// inline table with model and effort.
func decodeTier(md *toml.MetaData, prim toml.Primitive) (TierModel, error) {
	return decodeNameOrTable(md, prim, func(name string) TierModel {
		return TierModel{Model: name}
	}, "a model name or { model, effort } table")
}

// rawOverride is one override table: paths and one choice per role.
type rawOverride[T any] struct {
	Paths []string
	Roles map[string]T
}

// decodeOverrideTables reads [[roles.override]] or [[models.override]]: each
// table holds paths and one choice per role.
func decodeOverrideTables[T any](md *toml.MetaData, prim toml.Primitive,
	decode func(*toml.MetaData, toml.Primitive) (T, error)) ([]rawOverride[T], error) {
	var tables []map[string]toml.Primitive
	if err := md.PrimitiveDecode(prim, &tables); err != nil {
		return nil, err
	}
	out := make([]rawOverride[T], 0, len(tables))
	for i, table := range tables {
		at := func(err error) error { return fmt.Errorf("override %d: %w", i+1, err) }
		o := rawOverride[T]{Roles: map[string]T{}}
		for _, key := range slices.Sorted(maps.Keys(table)) {
			if key == "paths" {
				if err := md.PrimitiveDecode(table[key], &o.Paths); err != nil {
					return nil, at(fmt.Errorf("paths: %w", err))
				}
				continue
			}
			if !model.Role(key).Valid() {
				return nil, at(fmt.Errorf("unknown role %q", key))
			}
			choice, err := decode(md, table[key])
			if err != nil {
				return nil, at(fmt.Errorf("%s: %w", key, err))
			}
			o.Roles[key] = choice
		}
		if len(o.Paths) == 0 {
			return nil, at(errors.New("paths required"))
		}
		if slices.Contains(o.Paths, "") {
			return nil, at(errors.New("paths: empty pattern"))
		}
		out = append(out, o)
	}
	return out, nil
}

// warn records a deprecation warning. same adds the note that the new key set
// in the same file wins.
func (ld *loader) warn(file, old, use string, same bool) {
	msg := fmt.Sprintf("%s: %s is deprecated; use %s", file, old, use)
	if same {
		msg += fmt.Sprintf(" (%s in the same file wins)", use)
	}
	ld.c.Warnings = append(ld.c.Warnings, msg)
}

// finalize runs after the last layer. It checks the active harness, translates
// the legacy keys for it, checks escalation.start and sets Capabilities.
// Errors name the file that set the key.
func (ld *loader) finalize() error {
	c := ld.c
	h := c.Harness
	tiers := c.Harnesses[h].Tiers
	if len(tiers) == 0 {
		return fmt.Errorf("%s: harness %q has no tiers table; add [harnesses.%s.tiers]", ld.harnessFile, h, h)
	}

	var legacyOverrides []RoleOverride
	var legacyOverrideIdx []int
	for _, lg := range ld.legacy {
		overrides, err := ld.applyLegacy(lg, h, tiers)
		if err != nil {
			return fmt.Errorf("%s: %w", lg.file, err)
		}
		for _, o := range overrides {
			legacyOverrides = append(legacyOverrides, o)
			legacyOverrideIdx = append(legacyOverrideIdx, lg.idx)
		}
	}
	ld.spliceOverrides(legacyOverrides, legacyOverrideIdx)

	for _, tag := range slices.Sorted(maps.Keys(c.Escalation.Start)) {
		value := c.Escalation.Start[tag]
		if value == AdvisorRung || TierRank(value) >= 0 {
			continue
		}
		file := c.Escalation.layers[tag]
		tier, err := migrateRung(h, tiers, value)
		if err != nil {
			return fmt.Errorf("%s: escalation.start.%s: %q is not a tier or advisor", file, tag, value)
		}
		c.Escalation.Start[tag] = tier
		ld.warn(file, "escalation.start."+string(tag)+" model name", "a tier", false)
	}

	c.Capabilities = c.HarnessCaps(h)
	return nil
}

// applyLegacy translates one layer's legacy keys for harness h. It returns the
// translated overrides; finalize splices them in.
func (ld *loader) applyLegacy(lg legacyLayer, h string, tiers map[string]TierModel) ([]RoleOverride, error) {
	c := ld.c
	for _, other := range slices.Sorted(maps.Keys(lg.models)) {
		if other != h {
			ld.warn(lg.file, "models."+other, fmt.Sprintf("roles (ignored: %s is not the active harness)", other), false)
			continue
		}
		same := false
		roles := lg.models[other]
		for _, role := range slices.Sorted(maps.Keys(roles)) {
			key := "roles." + role
			same = same || ld.setIn(key, lg.idx)
			if ld.last(key) >= lg.idx {
				continue
			}
			rc, err := migrateChoice(h, tiers, roles[role])
			if err != nil {
				return nil, fmt.Errorf("models.%s.%s: %w", other, role, err)
			}
			if err := CheckRoleChoice(role, rc, false); err != nil {
				return nil, fmt.Errorf("models.%s.%s: %w", other, role, err)
			}
			c.Roles[role] = rc
			ld.chosen[role] = lg.file
			ld.mark(key, lg.idx)
		}
		ld.warn(lg.file, "models."+other, "roles", same)
	}

	var overrides []RoleOverride
	for i, t := range lg.overrides {
		o := RoleOverride{Paths: t.Paths, Roles: map[string]RoleChoice{}}
		for _, role := range slices.Sorted(maps.Keys(t.Roles)) {
			rc, err := migrateChoice(h, tiers, t.Roles[role])
			if err != nil {
				return nil, fmt.Errorf("models.override: override %d: %s: %w", i+1, role, err)
			}
			if err := CheckRoleChoice(role, rc, true); err != nil {
				return nil, fmt.Errorf("models.override: override %d: %w", i+1, err)
			}
			o.Roles[role] = rc
		}
		overrides = append(overrides, o)
	}
	if len(lg.overrides) > 0 {
		ld.warn(lg.file, "models.override", "roles.override", ld.setIn("roles.override", lg.idx))
	}

	if lg.caps != nil {
		same := false
		for _, ck := range capKeys {
			v := *ck.field(lg.caps)
			if v == nil {
				continue
			}
			key := capKey(h, ck.key)
			same = same || ld.setIn(key, lg.idx)
			if ld.last(key) >= lg.idx {
				continue
			}
			entry := c.Harnesses[h]
			*ck.field(&entry.Capabilities) = v
			c.Harnesses[h] = entry
			ld.mark(key, lg.idx)
		}
		ld.warn(lg.file, "capabilities", "harnesses."+h+".capabilities", same)
	}

	if lg.scopeUsed {
		same := ld.setIn("machine.contain", lg.idx)
		if ld.last("machine.contain") < lg.idx {
			c.Machine.Contain = legacyContain(lg.scope)
			ld.mark("machine.contain", lg.idx)
		}
		ld.warn(lg.file, "machine.systemd_scope", "machine.contain", same)
	}
	return overrides, nil
}

// spliceOverrides merges the translated legacy overrides into RoleOverrides at
// their layers' positions. In one layer a legacy override comes before the new
// ones, so the new key wins.
func (ld *loader) spliceOverrides(legacy []RoleOverride, legacyIdx []int) {
	if len(legacy) == 0 {
		return
	}
	c := ld.c
	merged := make([]RoleOverride, 0, len(c.RoleOverrides)+len(legacy))
	mergedIdx := make([]int, 0, cap(merged))
	i, j := 0, 0
	for i < len(c.RoleOverrides) || j < len(legacy) {
		if j < len(legacy) && (i >= len(c.RoleOverrides) || legacyIdx[j] <= ld.overrideIdx[i]) {
			merged = append(merged, legacy[j])
			mergedIdx = append(mergedIdx, legacyIdx[j])
			j++
			continue
		}
		merged = append(merged, c.RoleOverrides[i])
		mergedIdx = append(mergedIdx, ld.overrideIdx[i])
		i++
	}
	c.RoleOverrides, ld.overrideIdx = merged, mergedIdx
}

// validate checks the merged config. It runs after every layer, so an error
// names the file that broke the rule.
func (c *Config) validate() error {
	thresholds := []struct {
		key   string
		value int
	}{
		{"max_files", c.Thresholds.MaxFiles},
		{"max_modules", c.Thresholds.MaxModules},
		{"max_brief_lines", c.Thresholds.MaxBriefLines},
		{"max_diff_lines", c.Thresholds.MaxDiffLines},
		{"max_depth", c.Thresholds.MaxDepth},
		{"max_children", c.Thresholds.MaxChildren},
		{"max_leaves", c.Thresholds.MaxLeaves},
		{"max_fix_rounds", c.Thresholds.MaxFixRounds},
		{"fix_wave_ceiling", c.Thresholds.MaxFixWaves},
		{"max_context_rounds", c.Thresholds.MaxContextRounds},
	}
	for _, t := range thresholds {
		if t.value <= 0 {
			return fmt.Errorf("thresholds.%s must be positive, got %d", t.key, t.value)
		}
	}

	if len(c.Commit.Types) == 0 {
		return errors.New("commit.types is empty: every plan would fail")
	}
	for _, t := range c.Commit.Types {
		if !model.ValidTagName(t) {
			return fmt.Errorf("commit.types: %q is not a kebab-case tag", t)
		}
	}

	if c.Deadlines.QueueMinutes <= 0 {
		return fmt.Errorf("deadlines.queue_minutes must be positive, got %d", c.Deadlines.QueueMinutes)
	}
	if c.Deadlines.IdleMinutes < 0 {
		return fmt.Errorf("deadlines.idle_minutes must be >= 0, got %d", c.Deadlines.IdleMinutes)
	}
	if v := c.Machine.MinFreeMB; v != nil && *v <= 0 {
		return fmt.Errorf("machine.min_free_mb must be positive, got %d", *v)
	}
	if err := checkMinFreeDiskMB(c.Machine.MinFreeDiskMB); err != nil {
		return err
	}
	if v := c.Machine.MaxWriters; v != nil && *v <= 0 {
		return fmt.Errorf("machine.max_writers must be positive, got %d", *v)
	}
	if v := c.Machine.MaxCPUPressure; v != nil && (*v <= 0 || *v > 100) {
		return fmt.Errorf("machine.max_cpu_pressure must be in (0, 100], got %v", *v)
	}

	if mode := c.Artifacts.Mode; mode != "commit" && mode != "local" {
		return fmt.Errorf("artifacts.mode must be commit or local, got %q", mode)
	}

	seen := map[string]bool{}
	for _, class := range slices.Sorted(maps.Keys(c.Gates)) {
		if _, ok := c.Classes[class]; !ok && class != "always" {
			return fmt.Errorf("gates.%s: unknown class, want a class or always", class)
		}
		for _, g := range c.Gates[class] {
			if g.Name == "" {
				return fmt.Errorf("gates.%s: a gate needs a name", class)
			}
			if g.Cmd == "" {
				return fmt.Errorf("gates.%s: gate %q needs a cmd", class, g.Name)
			}
			if g.Scoped != "" && !strings.Contains(g.Scoped, "{dirs}") {
				return fmt.Errorf("gates.%s: gate %q: scoped must contain {dirs}", class, g.Name)
			}
			if seen[g.Name] {
				return fmt.Errorf("gate name %q is not unique", g.Name)
			}
			seen[g.Name] = true
		}
	}
	return nil
}
