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
type layer struct {
	Harness      string                    `toml:"harness"`
	Capabilities Capabilities              `toml:"capabilities"`
	Models       map[string]toml.Primitive `toml:"models"`
	Thresholds   Thresholds                `toml:"thresholds"`
	Deadlines    Deadlines                 `toml:"deadlines"`
	Machine      Machine                   `toml:"machine"`
	Escalation   layerEscalation           `toml:"escalation"`
	Modules      Modules                   `toml:"modules"`
	Classes      map[string][]string       `toml:"classes"`
	Gates        map[string][]Gate         `toml:"gates"`
	Review       Review                    `toml:"review"`
	Commit       Commit                    `toml:"commit"`
	Prices       map[string]model.Price    `toml:"prices"`
	Artifacts    workspace.Artifacts       `toml:"artifacts"`
	Processes    Processes                 `toml:"processes"`
	Statusline   layerStatusline           `toml:"statusline"`
}

// layerStatusline decodes [[statusline.wrapped]].
type layerStatusline struct {
	Wrapped []WrappedStatusline `toml:"wrapped"`
}

// layerEscalation decodes [escalation]. Tags stay strings until apply checks
// them against model.RiskTags.
type layerEscalation struct {
	Start map[string]string `toml:"start"`
}

type srcKey struct {
	harness string
	role    string
}

// Load reads the layers, last wins: the embedded defaults, then the user file
// ($XDG_CONFIG_HOME/spindle/config.toml, falling back to
// ~/.config/spindle/config.toml), then <repoRoot>/spindle.toml, then
// <repoRoot>/<workspace.Dir>/spindle.toml. Missing files are skipped. It also returns
// the layer that last set each models.<harness>.<role>. Maps and
// [[models.override]] tables merge across layers; later layers' overrides
// come after earlier ones and so win on a clash.
func Load(repoRoot string) (*Config, []Source, error) {
	c := &Config{
		Models:  map[string]map[string]ModelChoice{},
		Classes: map[string][]string{},
		Gates:   map[string][]Gate{},
		Prices:  map[string]model.Price{},
		Escalation: Escalation{
			Start:  map[model.RiskTag]string{},
			layers: map[model.RiskTag]string{},
		},
	}
	chosen := map[srcKey]string{}

	if err := c.applyData(builtinLayer, defaultsTOML, chosen, false); err != nil {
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
		if err := c.applyData(path, data, chosen, i == 0); err != nil {
			return nil, nil, err
		}
	}
	return c, sources(chosen), nil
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
	path, err := UserFile()
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("config: read %s: %w", path, err)
	}
	var l struct {
		Statusline layerStatusline `toml:"statusline"`
	}
	if _, err := toml.Decode(string(data), &l); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if err := checkWrapped(l.Statusline.Wrapped); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return l.Statusline.Wrapped, nil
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

func sources(chosen map[srcKey]string) []Source {
	out := make([]Source, 0, len(chosen))
	for k, layer := range chosen {
		out = append(out, Source{Role: model.Role(k.role), Harness: k.harness, Layer: layer})
	}
	slices.SortFunc(out, func(a, b Source) int {
		return cmp.Or(cmp.Compare(a.Harness, b.Harness), cmp.Compare(a.Role, b.Role))
	})
	return out
}

// applyData decodes one layer, merges it into c, rejects keys nothing
// consumed, and validates the merged result. user is true only for the user
// file layer, the one layer allowed to set [processes], machine.systemd_scope
// and [statusline].
func (c *Config) applyData(name string, data []byte, chosen map[srcKey]string, user bool) error {
	var l layer
	md, err := toml.Decode(string(data), &l)
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	if err := c.apply(name, &l, &md, chosen, user); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	if undecoded := md.Undecoded(); len(undecoded) > 0 {
		return fmt.Errorf("%s: unknown key %s", name, undecoded[0].String())
	}
	if err := c.validate(); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
}

// pick copies src into dst when the layer set the key path.
func pick[T any](md *toml.MetaData, dst *T, src T, key ...string) {
	if md.IsDefined(key...) {
		*dst = src
	}
}

func (c *Config) apply(name string, l *layer, md *toml.MetaData, chosen map[srcKey]string, user bool) error {
	if !user && md.IsDefined("processes") {
		return errors.New("processes: user config only")
	}
	if !user && md.IsDefined("machine", "systemd_scope") {
		return errors.New("machine.systemd_scope: user config only")
	}
	if !user && md.IsDefined("statusline") {
		return errors.New("statusline: user config only")
	}
	if err := checkWrapped(l.Statusline.Wrapped); err != nil {
		return err
	}
	pick(md, &c.Harness, l.Harness, "harness")

	pick(md, &c.Capabilities.Advisor, l.Capabilities.Advisor, "capabilities", "advisor")
	pick(md, &c.Capabilities.Resume, l.Capabilities.Resume, "capabilities", "resume")
	pick(md, &c.Capabilities.NestedSearch, l.Capabilities.NestedSearch, "capabilities", "nested_search")

	for _, harness := range slices.Sorted(maps.Keys(l.Models)) {
		prim := l.Models[harness]
		if harness == "override" {
			overrides, err := decodeOverrides(md, prim)
			if err != nil {
				return fmt.Errorf("models.override: %w", err)
			}
			c.Overrides = append(c.Overrides, overrides...)
			continue
		}
		// The built-in defaults define the harness tables spindle accepts.
		if _, known := c.Models[harness]; !known && name != builtinLayer {
			return fmt.Errorf("unknown harness %q in models", harness)
		}
		var roles map[string]toml.Primitive
		if err := md.PrimitiveDecode(prim, &roles); err != nil {
			return fmt.Errorf("models.%s: %w", harness, err)
		}
		if c.Models[harness] == nil {
			c.Models[harness] = map[string]ModelChoice{}
		}
		for _, role := range slices.Sorted(maps.Keys(roles)) {
			if !model.Role(role).Valid() {
				return fmt.Errorf("unknown role %q in models.%s", role, harness)
			}
			choice, err := decodeChoice(md, roles[role])
			if err != nil {
				return fmt.Errorf("models.%s.%s: %w", harness, role, err)
			}
			if err := checkEscalation(role, choice); err != nil {
				return fmt.Errorf("models.%s: %w", harness, err)
			}
			c.Models[harness][role] = choice
			chosen[srcKey{harness: harness, role: role}] = name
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
	pick(md, &c.Thresholds.MaxFixWaves, l.Thresholds.MaxFixWaves, "thresholds", "max_fix_waves")
	pick(md, &c.Thresholds.MaxContextRounds, l.Thresholds.MaxContextRounds, "thresholds", "max_context_rounds")

	pick(md, &c.Deadlines.AgentMinutes, l.Deadlines.AgentMinutes, "deadlines", "agent_minutes")
	pick(md, &c.Deadlines.JobMinutes, l.Deadlines.JobMinutes, "deadlines", "job_minutes")
	pick(md, &c.Deadlines.QueueMinutes, l.Deadlines.QueueMinutes, "deadlines", "queue_minutes")
	pick(md, &c.Deadlines.IdleMinutes, l.Deadlines.IdleMinutes, "deadlines", "idle_minutes")

	pick(md, &c.Machine.MinFreeMB, l.Machine.MinFreeMB, "machine", "min_free_mb")
	pick(md, &c.Machine.MaxCPUPressure, l.Machine.MaxCPUPressure, "machine", "max_cpu_pressure")
	pick(md, &c.Machine.SystemdScope, l.Machine.SystemdScope, "machine", "systemd_scope")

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

	for _, class := range slices.Sorted(maps.Keys(l.Classes)) {
		if slices.Contains(l.Classes[class], "") {
			return fmt.Errorf("classes.%s: empty pattern", class)
		}
		c.Classes[class] = l.Classes[class]
	}
	for class, gates := range l.Gates {
		c.Gates[class] = gates
	}
	pick(md, &c.Review.ContextCap, l.Review.ContextCap, "review", "context_cap")
	pick(md, &c.Commit.Trailers, l.Commit.Trailers, "commit", "trailers")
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
	return nil
}

// decodeChoice reads a model choice given either as a bare model name or as an
// inline table with model, effort and escalate_to.
func decodeChoice(md *toml.MetaData, prim toml.Primitive) (ModelChoice, error) {
	var name string
	if err := md.PrimitiveDecode(prim, &name); err == nil {
		return ModelChoice{Model: name}, nil
	}
	var choice ModelChoice
	if err := md.PrimitiveDecode(prim, &choice); err != nil {
		return ModelChoice{}, fmt.Errorf("want a model name or { model, effort, escalate_to } table: %w", err)
	}
	return choice, nil
}

// checkEscalation rejects escalate_to on any role but the writers: reviewers
// and the other roles never escalate (spec 4.5).
func checkEscalation(role string, choice ModelChoice) error {
	if len(choice.EscalateTo) == 0 || role == string(model.RoleImplementer) || role == string(model.RoleFixer) {
		return nil
	}
	return fmt.Errorf("%s cannot escalate: escalate_to is only for implementer and fixer", role)
}

// decodeOverrides reads [[models.override]]: each table holds paths and one
// choice per role.
func decodeOverrides(md *toml.MetaData, prim toml.Primitive) ([]Override, error) {
	var tables []map[string]toml.Primitive
	if err := md.PrimitiveDecode(prim, &tables); err != nil {
		return nil, err
	}
	out := make([]Override, 0, len(tables))
	for i, table := range tables {
		at := func(err error) error { return fmt.Errorf("override %d: %w", i+1, err) }
		o := Override{Roles: map[string]ModelChoice{}}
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
			choice, err := decodeChoice(md, table[key])
			if err != nil {
				return nil, at(fmt.Errorf("%s: %w", key, err))
			}
			if err := checkEscalation(key, choice); err != nil {
				return nil, at(err)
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

// validate checks the merged config. It runs after every layer, so an error
// names the file that broke the rule.
func (c *Config) validate() error {
	if _, ok := c.Models[c.Harness]; !ok {
		return fmt.Errorf("harness %q has no models table", c.Harness)
	}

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
		{"max_fix_waves", c.Thresholds.MaxFixWaves},
		{"max_context_rounds", c.Thresholds.MaxContextRounds},
	}
	for _, t := range thresholds {
		if t.value <= 0 {
			return fmt.Errorf("thresholds.%s must be positive, got %d", t.key, t.value)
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
	if v := c.Machine.MaxCPUPressure; v != nil && (*v <= 0 || *v > 100) {
		return fmt.Errorf("machine.max_cpu_pressure must be in (0, 100], got %v", *v)
	}

	implementer := c.Models[c.Harness][string(model.RoleImplementer)]
	var ladder []string
	if implementer.Model != "" {
		ladder = append(ladder, implementer.Model)
	}
	ladder = append(ladder, implementer.EscalateTo...)
	for _, tag := range slices.Sorted(maps.Keys(c.Escalation.Start)) {
		rung := c.Escalation.Start[tag]
		if rung == advisorRung || slices.Contains(ladder, rung) {
			continue
		}
		return fmt.Errorf("escalation.start.%s: rung %q is not in the implementer ladder (%s)",
			tag, rung, strings.Join(ladder, ">"))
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
			if seen[g.Name] {
				return fmt.Errorf("gate name %q is not unique", g.Name)
			}
			seen[g.Name] = true
		}
	}
	return nil
}
