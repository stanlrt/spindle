package dispatch

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/BurntSushi/toml"

	"github.com/stanlrt/spindle/internal/gitx"
	"github.com/stanlrt/spindle/internal/trunk"
)

// ControlFile names the canonical control-plane config at the repository root.
const ControlFile = trunk.ControlFile

// LocalConfigFile names the optional, gitignored machine-local overrides file
// under the repository root.
const LocalConfigFile = ".spindle/local.toml"

const (
	envMaxTasks = "SPINDLE_MAX_TASKS"
	envProfile  = "SPINDLE_PROFILE"

	ramBytesPerTaskSlot = 4 << 30 // 4 GiB per concurrent agent slot
	minAutoMaxTasks     = 1
	maxAutoMaxTasks     = 6
)

// MachineEnv supplies host-environment probes for resolving machine-derived
// max_tasks, default profile auto-detection, and reviewer harness availability.
// Zero fields use the live host defaults.
type MachineEnv struct {
	NumCPU   func() int
	RAMBytes func() (uint64, bool)
	Getenv   func(string) string
	LookPath func(string) (string, error)
}

func (e MachineEnv) numCPU() int {
	if e.NumCPU != nil {
		return e.NumCPU()
	}
	return runtime.NumCPU()
}

func (e MachineEnv) ramBytes() (uint64, bool) {
	if e.RAMBytes != nil {
		return e.RAMBytes()
	}
	return hostRAMBytes()
}

func (e MachineEnv) getenv() func(string) string {
	if e.Getenv != nil {
		return e.Getenv
	}
	return os.Getenv
}

func (e MachineEnv) lookPath() func(string) (string, error) {
	if e.LookPath != nil {
		return e.LookPath
	}
	return exec.LookPath
}

// AutoMaxTasks computes the default concurrent task limit for this host from
// CPU count (numCPU/2) and total RAM (4 GiB per slot), clamped to [1, 6].
func AutoMaxTasks() int {
	return (MachineEnv{}).AutoMaxTasks()
}

// AutoMaxTasks computes the host concurrency limit using e's probes.
func (e MachineEnv) AutoMaxTasks() int {
	ram, ok := e.ramBytes()
	return autoMaxTasks(e.numCPU(), ram, ok)
}

func autoMaxTasks(numCPU int, totalRAMBytes uint64, hasRAM bool) int {
	budget := min(max(numCPU/2, minAutoMaxTasks), maxAutoMaxTasks)
	if hasRAM && totalRAMBytes > 0 {
		slots := totalRAMBytes / ramBytesPerTaskSlot
		if slots < uint64(minAutoMaxTasks) {
			slots = uint64(minAutoMaxTasks)
		}
		if slots < uint64(budget) {
			budget = int(slots)
		}
	}
	return budget
}

// parseMeminfoTotalBytes extracts MemTotal in bytes from Linux /proc/meminfo
// contents. Unrecognized units or overflowing values return (0, false).
func parseMeminfoTotalBytes(data []byte) (uint64, bool) {
	for line := range strings.Lines(string(data)) {
		rest, ok := strings.CutPrefix(line, "MemTotal:")
		if !ok {
			continue
		}
		fields := strings.Fields(rest)
		if len(fields) == 0 {
			return 0, false
		}
		n, err := strconv.ParseUint(fields[0], 10, 64)
		if err != nil || n == 0 {
			return 0, false
		}
		unit := "kb"
		if len(fields) >= 2 {
			unit = strings.ToLower(fields[1])
		}
		var mult uint64
		switch unit {
		case "b":
			mult = 1
		case "kb":
			mult = 1 << 10
		case "mb":
			mult = 1 << 20
		case "gb":
			mult = 1 << 30
		default:
			return 0, false
		}
		if n > math.MaxUint64/mult {
			return 0, false
		}
		return n * mult, true
	}
	return 0, false
}

// localConfigStamp fingerprints .spindle/local.toml so Serve reloads machine
// overrides immediately when the file changes even if trunk has not moved.
type localConfigStamp struct {
	exists  bool
	digest  [32]byte
	errText string
}

func stampLocalConfig(repoRoot string) localConfigStamp {
	if strings.TrimSpace(repoRoot) == "" {
		return localConfigStamp{}
	}
	data, err := os.ReadFile(filepath.Join(repoRoot, filepath.FromSlash(LocalConfigFile)))
	if errors.Is(err, fs.ErrNotExist) {
		return localConfigStamp{}
	}
	if err != nil {
		return localConfigStamp{errText: err.Error()}
	}
	return localConfigStamp{exists: true, digest: sha256.Sum256(data)}
}

// MainCheckoutRoot resolves the main git checkout directory for repoRoot so
// callers running inside a linked worktree locate the repository's shared
// .spindle/local.toml (matching dispatch.Repo). In a normal checkout or
// non-git directory, it returns repoRoot without spawning git.
func MainCheckoutRoot(ctx context.Context, repoRoot string) string {
	if strings.TrimSpace(repoRoot) == "" {
		return repoRoot
	}
	fi, err := os.Stat(filepath.Join(repoRoot, ".git"))
	if err != nil || fi.IsDir() {
		return repoRoot
	}
	if ctx == nil {
		ctx = context.Background()
	}
	out, err := (&gitx.Repo{Root: repoRoot}).Git(ctx, "worktree", "list", "--porcelain")
	if err != nil {
		return repoRoot
	}
	first, _, _ := strings.Cut(out, "\n")
	if root, ok := strings.CutPrefix(strings.TrimSpace(first), "worktree "); ok && root != "" {
		return filepath.FromSlash(root)
	}
	return repoRoot
}

// LocalConfig holds optional machine-local overrides loaded from
// .spindle/local.toml under the repository root.
type LocalConfig struct {
	MaxTasks    int
	MaxTasksSet bool
	Profile     string
	ProfileSet  bool
}

type localTOML struct {
	MaxTasks *int    `toml:"max_tasks"`
	Profile  *string `toml:"profile"`
}

// LoadLocalConfig reads <repoRoot>/.spindle/local.toml when present. A missing
// file is normal and returns an empty LocalConfig with a nil error.
func LoadLocalConfig(repoRoot string) (LocalConfig, error) {
	if strings.TrimSpace(repoRoot) == "" {
		return LocalConfig{}, nil
	}
	data, err := os.ReadFile(filepath.Join(repoRoot, filepath.FromSlash(LocalConfigFile)))
	if errors.Is(err, fs.ErrNotExist) {
		return LocalConfig{}, nil
	}
	if err != nil {
		return LocalConfig{}, fmt.Errorf("%s: %w", LocalConfigFile, err)
	}
	return parseLocalConfig(data)
}

func parseLocalConfig(data []byte) (LocalConfig, error) {
	bad := func(key, rule, fix string) (LocalConfig, error) {
		return LocalConfig{}, fmt.Errorf("%s: %s: %s; %s", LocalConfigFile, key, rule, fix)
	}
	var f localTOML
	md, err := toml.Decode(string(data), &f)
	if err != nil {
		return bad("syntax", strings.TrimPrefix(err.Error(), "toml: "), "write valid TOML")
	}
	for _, unknown := range md.Undecoded() {
		return bad(unknown.String(), "is not a known key", "remove it, or update spindle")
	}
	var cfg LocalConfig
	if f.MaxTasks != nil {
		if *f.MaxTasks < 1 {
			return bad("max_tasks", fmt.Sprintf("%d lets no task start", *f.MaxTasks), "write 1 or more")
		}
		cfg.MaxTasks = *f.MaxTasks
		cfg.MaxTasksSet = true
	}
	if f.Profile != nil {
		if hasControlChar(*f.Profile) {
			return bad("profile", fmt.Sprintf("%q has a control character", *f.Profile), "name a profile")
		}
		p := strings.TrimSpace(*f.Profile)
		if p == "" {
			return bad("profile", "cannot be empty", "name a profile")
		}
		cfg.Profile = p
		cfg.ProfileSet = true
	}
	return cfg, nil
}

// ResolveMachineConfig applies machine-local overrides (.spindle/local.toml),
// environment variables (SPINDLE_MAX_TASKS, SPINDLE_PROFILE), CLI --max-tasks,
// host CPU/RAM auto-derived max_tasks, and auto-detected default profile to c.
func ResolveMachineConfig(c Control, repoRoot string, cliMaxTasks int, env MachineEnv) (Control, error) {
	local, err := LoadLocalConfig(repoRoot)
	if err != nil {
		return c, err
	}
	getenv := env.getenv()

	switch {
	case cliMaxTasks > 0:
		c.MaxTasks = cliMaxTasks
		c.MaxTasksSource = "--max-tasks"
	case strings.TrimSpace(getenv(envMaxTasks)) != "":
		raw := strings.TrimSpace(getenv(envMaxTasks))
		n, err := strconv.Atoi(raw)
		if err != nil {
			return c, fmt.Errorf("%s: max_tasks: %q is not a number; write a positive integer like 2", envMaxTasks, raw)
		}
		if n < 1 {
			return c, fmt.Errorf("%s: max_tasks: %d lets no task start; write 1 or more", envMaxTasks, n)
		}
		c.MaxTasks = n
		c.MaxTasksSource = envMaxTasks
	case local.MaxTasksSet:
		c.MaxTasks = local.MaxTasks
		c.MaxTasksSource = LocalConfigFile
	case c.MaxTasksSet:
		c.MaxTasksSource = ControlFile
	default:
		c.MaxTasks = env.AutoMaxTasks()
		c.MaxTasksSource = "auto"
	}

	prof, source, err := resolveDefaultProfile(c, local, env)
	if err != nil {
		return c, err
	}
	c.Profile = prof
	c.ProfileSource = source
	return c, nil
}

// ResolveProfile resolves the default profile name for c without probing host
// CPU/RAM, following SPINDLE_PROFILE > .spindle/local.toml > .spindle.toml >
// auto-detection.
func ResolveProfile(c Control, repoRoot string, env MachineEnv) (name, source string, err error) {
	local, err := LoadLocalConfig(repoRoot)
	if err != nil {
		return "", "", err
	}
	return resolveDefaultProfile(c, local, env)
}

func resolveDefaultProfile(c Control, local LocalConfig, env MachineEnv) (name, source string, err error) {
	getenv := env.getenv()
	known := plural(slices.Sorted(maps.Keys(c.Profiles)))

	if envProf := strings.TrimSpace(getenv(envProfile)); envProf != "" {
		if _, ok := c.Profiles[envProf]; !ok {
			return "", "", fmt.Errorf("%s: there is no profile %q in %s; choose one of %s", envProfile, envProf, ControlFile, known)
		}
		return envProf, envProfile, nil
	}
	if local.ProfileSet {
		if _, ok := c.Profiles[local.Profile]; !ok {
			return "", "", fmt.Errorf("%s: profile: there is no profile %q in %s; choose one of %s", LocalConfigFile, local.Profile, ControlFile, known)
		}
		return local.Profile, LocalConfigFile, nil
	}
	if c.ProfileSet {
		return c.Profile, ControlFile, nil
	}
	prof, src := autoDetectProfile(c.Profiles, getenv, env.lookPath())
	return prof, src, nil
}

// harnessBinary returns the CLI executable name for a built-in real harness.
// Non-real / test fake harnesses return ("", false) so PATH checks never break
// fake-harness unit tests.
func harnessBinary(harness string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(harness)) {
	case "claude-code":
		return "claude", true
	case "codex":
		return "codex", true
	case "agy":
		return "agy", true
	default:
		return "", false
	}
}

// isHarnessBinaryAvailable reports whether harness's CLI binary is on PATH.
// Test/fake harnesses not in the real binary map are treated as available.
func isHarnessBinaryAvailable(harness string, lookPath func(string) (string, error)) bool {
	bin, isReal := harnessBinary(harness)
	if !isReal {
		return true
	}
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	_, err := lookPath(bin)
	return err == nil
}

func envHintedHarnesses(getenv func(string) string) []string {
	var hints []string
	if strings.TrimSpace(getenv("CLAUDECODE")) != "" || strings.TrimSpace(getenv("CLAUDE_CODE_ENTRYPOINT")) != "" {
		hints = append(hints, "claude-code")
	}
	if strings.TrimSpace(getenv("ANTIGRAVITY_CONVERSATION_ID")) != "" {
		hints = append(hints, "agy")
	}
	if strings.TrimSpace(getenv("CODEX_THREAD_ID")) != "" || strings.TrimSpace(getenv("CODEX_CI")) != "" {
		hints = append(hints, "codex")
	}
	return hints
}

// autoDetectProfile selects a default profile from configured [profiles.*]
// when neither env, .spindle/local.toml, nor .spindle.toml explicitly pinned
// one:
//  1. Invoking environment hint whose harness is configured and binary on PATH.
//  2. First configured profile whose harness binary is on PATH in deterministic
//     priority order: claude-code, codex, agy, then alphabetical profile name.
//  3. Fallback (e.g. fake/test harnesses or no real binaries installed): "big"
//     if present, otherwise first alphabetical profile name.
func autoDetectProfile(profiles map[string]Profile, getenv func(string) string, lookPath func(string) (string, error)) (name, source string) {
	sortedNames := slices.Sorted(maps.Keys(profiles))
	if len(sortedNames) == 0 {
		return defaultProfile, "default"
	}
	pickForHarness := func(harness string) (string, bool) {
		bin, isReal := harnessBinary(harness)
		if !isReal {
			return "", false
		}
		if _, err := lookPath(bin); err != nil {
			return "", false
		}
		var firstNonSmall, firstSmall string
		for _, n := range sortedNames {
			p := profiles[n]
			if !strings.EqualFold(p.Harness, harness) {
				continue
			}
			if p.Executor == "small" {
				if firstSmall == "" {
					firstSmall = n
				}
				continue
			}
			if n == defaultProfile {
				return n, true
			}
			if firstNonSmall == "" {
				firstNonSmall = n
			}
		}
		if firstNonSmall != "" {
			return firstNonSmall, true
		}
		if firstSmall != "" {
			return firstSmall, true
		}
		return "", false
	}

	for _, h := range envHintedHarnesses(getenv) {
		if n, ok := pickForHarness(h); ok {
			return n, "auto (env)"
		}
	}
	for _, h := range []string{"claude-code", "codex", "agy"} {
		if n, ok := pickForHarness(h); ok {
			return n, "auto (PATH)"
		}
	}
	if _, ok := profiles[defaultProfile]; ok {
		return defaultProfile, "default"
	}
	return sortedNames[0], "default"
}
