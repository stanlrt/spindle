package dispatch

import (
	"cmp"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/BurntSushi/toml"

	"github.com/stanlrt/spindle/internal/gate"
	"github.com/stanlrt/spindle/internal/glob"
)

// controlFile names the settings of the control plane on trunk.
const controlFile = "docs/spindle/control.toml"

// Control is the content of control.toml.
type Control struct {
	// MaxTasks is the number of tasks that may work at once.
	MaxTasks int
	// Shared holds globs of files that never hold a task back.
	Shared []string
	// Setup is the command that prepares a new worktree. Empty: none.
	Setup string
	// Worktrees is the folder of the task worktrees, relative to the main
	// checkout. Empty: <name of the checkout>.spindle beside it.
	Worktrees string
	// Profile is the one of a task that names none.
	Profile  string
	Profiles map[string]Profile
	// Gates holds optional repo-configured tier commands from [gates].
	Gates gate.TierCommands
}

// Profile holds the choices that depend on the strength of a model.
type Profile struct {
	Name       string
	Executor   string
	Harness    string
	Model      string // empty: the harness's default
	Permission string
	Lease      time.Duration
}

const defaultProfile = "big"

// controlTOML is the file. A nil value is missing and gets its default.
type controlTOML struct {
	MaxTasks  *int     `toml:"max_tasks"`
	Shared    []string `toml:"shared"`
	Setup     string   `toml:"setup"`
	Worktrees string   `toml:"worktrees"`
	Profile   *string  `toml:"profile"`
	Profiles  map[string]struct {
		Executor   *string `toml:"executor"`
		Harness    *string `toml:"harness"`
		Model      string  `toml:"model"`
		Permission *string `toml:"permission"`
		Lease      *string `toml:"lease"`
	} `toml:"profiles"`
	Gates struct {
		Edited   string `toml:"edited"`
		Affected string `toml:"affected"`
		Full     string `toml:"full"`
	} `toml:"gates"`
}

// parseControl reads the file. An empty one gives the defaults.
func parseControl(data []byte) (Control, error) {
	bad := func(key, rule, fix string) (Control, error) {
		return Control{}, fmt.Errorf("%s: %s: %s; %s", controlFile, key, rule, fix)
	}
	f := controlTOML{Shared: []string{"go.sum"}}
	md, err := toml.Decode(string(data), &f)
	if err != nil {
		return bad("syntax", strings.TrimPrefix(err.Error(), "toml: "), "write valid TOML")
	}
	if unknown := md.Undecoded(); len(unknown) > 0 {
		return bad(unknown[0].String(), "is not a known key", "remove it, or update spindle")
	}
	c := Control{
		MaxTasks:  orDefault(f.MaxTasks, 2),
		Shared:    f.Shared,
		Setup:     strings.TrimSpace(f.Setup),
		Worktrees: f.Worktrees,
		Profile:   orDefault(f.Profile, defaultProfile),
		Gates: gate.TierCommands{
			Edited:   strings.TrimSpace(f.Gates.Edited),
			Affected: strings.TrimSpace(f.Gates.Affected),
			Full:     strings.TrimSpace(f.Gates.Full),
		},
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
		harnessName := orDefault(p.Harness, "claude-code")
		if harnessName == "" {
			return bad("profiles."+name+".harness", "cannot be empty", "name a harness")
		}
		perm := orDefault(p.Permission, "auto")
		if perm == "" {
			return bad("profiles."+name+".permission", "cannot be empty", `write a permission mode such as "auto"`)
		}
		lease, err := time.ParseDuration(orDefault(p.Lease, "60m"))
		if err != nil || lease <= 0 {
			return bad("profiles."+name+".lease", fmt.Sprintf("%q is not a time above zero", *p.Lease), `write it like "60m"`)
		}
		c.Profiles[name] = Profile{
			Name: name, Executor: execName, Harness: harnessName,
			Model: p.Model, Permission: perm, Lease: lease,
		}
	}
	if _, ok := c.Profiles[c.Profile]; !ok {
		if c.Profile != defaultProfile {
			return bad("profile", fmt.Sprintf("there is no profile %q", c.Profile), "add [profiles."+c.Profile+"], or name another one")
		}
		c.Profiles[defaultProfile] = Profile{Name: defaultProfile, Executor: "big", Harness: "claude-code", Permission: "auto", Lease: time.Hour}
	}
	return c, nil
}

func orDefault[T any](v *T, other T) T {
	if v == nil {
		return other
	}
	return *v
}

func hasControlChar(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

// readControl parses control.toml, checks worktrees placement against the
// repository, and refuses adapters that this binary cannot run. When
// parseControl itself succeeds, the parsed Control is returned alongside any
// placement or adapter error so callers like `task add` can still validate
// profile names.
func (r *Repo) readControl(data []byte) (Control, error) {
	c, err := parseControl(data)
	if err != nil {
		return Control{}, err
	}
	if r.MaxTasks > 0 {
		c.MaxTasks = r.MaxTasks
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
