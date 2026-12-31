package dispatch

import (
	"context"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/executor"
	"github.com/stanlrt/spindle/internal/session"
)

func TestAutoMaxTasks(t *testing.T) {
	t.Parallel()
	const gib = uint64(1 << 30)
	for _, tc := range []struct {
		name   string
		cpus   int
		ram    uint64
		hasRAM bool
		want   int
	}{
		{"4 cpu 16 GiB", 4, 16 * gib, true, 2},
		{"4 cpu 4 GiB ram capped", 4, 4 * gib, true, 1},
		{"8 cpu 12 GiB ram capped", 8, 12 * gib, true, 3},
		{"16 cpu 64 GiB clamped at 6", 16, 64 * gib, true, 6},
		{"16 cpu unreadable ram clamped at 6", 16, 0, false, 6},
		{"6 cpu unreadable ram", 6, 0, false, 3},
		{"1 cpu 2 GiB floored at 1", 1, 2 * gib, true, 1},
		{"0 cpu unreadable ram floored at 1", 0, 0, false, 1},
		{"12 cpu 24 GiB", 12, 24 * gib, true, 6},
		{"8 cpu 20 GiB cpu capped", 8, 20 * gib, true, 4},
		{"huge uint64 ram does not overflow", 16, math.MaxUint64, true, 6},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := MachineEnv{
				NumCPU:   func() int { return tc.cpus },
				RAMBytes: func() (uint64, bool) { return tc.ram, tc.hasRAM },
			}
			if got := env.AutoMaxTasks(); got != tc.want {
				t.Errorf("AutoMaxTasks(%d CPU, %d bytes, %v) = %d, want %d", tc.cpus, tc.ram, tc.hasRAM, got, tc.want)
			}
		})
	}
}

func TestParseMeminfoTotalBytes(t *testing.T) {
	t.Parallel()
	meminfo := []byte("MemTotal:       16384000 kB\nMemFree:         1024000 kB\n")
	got, ok := parseMeminfoTotalBytes(meminfo)
	if !ok || got != 16384000*1024 {
		t.Errorf("parseMeminfoTotalBytes = (%d, %v), want (%d, true)", got, ok, uint64(16384000*1024))
	}
	if _, ok := parseMeminfoTotalBytes([]byte("MemFree: 100 kB\n")); ok {
		t.Error("missing MemTotal unexpectedly succeeded")
	}
	if _, ok := parseMeminfoTotalBytes([]byte("MemTotal: bad kB\n")); ok {
		t.Error("malformed MemTotal unexpectedly succeeded")
	}
	if _, ok := parseMeminfoTotalBytes([]byte("MemTotal: 16384000 TB\n")); ok {
		t.Error("unrecognized unit unexpectedly succeeded")
	}
	if _, ok := parseMeminfoTotalBytes([]byte("MemTotal: 18446744073709551615 kB\n")); ok {
		t.Error("overflowing MemTotal unexpectedly succeeded")
	}
}

func TestLoadLocalConfig(t *testing.T) {
	t.Parallel()

	t.Run("missing file returns empty config without error", func(t *testing.T) {
		cfg, err := LoadLocalConfig(t.TempDir())
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if cfg.MaxTasksSet || cfg.ProfileSet {
			t.Errorf("expected empty config, got %+v", cfg)
		}
	})

	t.Run("valid local.toml", func(t *testing.T) {
		dir := t.TempDir()
		write(t, filepath.Join(dir, ".spindle", "local.toml"), "max_tasks = 4\nprofile = \"codex\"\n")
		cfg, err := LoadLocalConfig(dir)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !cfg.MaxTasksSet || cfg.MaxTasks != 4 || !cfg.ProfileSet || cfg.Profile != "codex" {
			t.Errorf("got %+v, want MaxTasks=4 Profile=codex", cfg)
		}
	})

	for name, tc := range map[string]struct {
		body, want string
	}{
		"zero max_tasks":     {"max_tasks = 0\n", "max_tasks: 0 lets no task start"},
		"negative max_tasks": {"max_tasks = -2\n", "max_tasks: -2 lets no task start"},
		"empty profile":      {"profile = \"\"\n", "profile: cannot be empty"},
		"control char":       {"profile = \"a\\nb\"\n", "has a control character"},
		"unknown key":        {"threads = 4\n", "threads: is not a known key"},
		"syntax error":       {"max_tasks = \"two\"\n", "syntax:"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			write(t, filepath.Join(dir, ".spindle", "local.toml"), tc.body)
			if _, err := LoadLocalConfig(dir); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("LoadLocalConfig(%q) = %v, want substring %q", tc.body, err, tc.want)
			}
		})
	}
}

func TestResolveMaxTasksPrecedence(t *testing.T) {
	t.Parallel()
	const gib = uint64(1 << 30)
	baseEnv := func(envVars map[string]string) MachineEnv {
		return MachineEnv{
			NumCPU:   func() int { return 8 },                         // cpu budget 4
			RAMBytes: func() (uint64, bool) { return 24 * gib, true }, // ram budget 6 -> auto = 4
			Getenv:   func(k string) string { return envVars[k] },
			LookPath: func(string) (string, error) { return "", errors.New("not found") },
		}
	}

	ctrlNoMax, err := ParseControl([]byte("[profiles.big]\nharness = \"fake\"\n"))
	if err != nil {
		t.Fatal(err)
	}
	ctrlWithMax, err := ParseControl([]byte("max_tasks = 3\n\n[profiles.big]\nharness = \"fake\"\n"))
	if err != nil {
		t.Fatal(err)
	}

	// 5. AutoMaxTasks() when nothing else is set.
	dir := t.TempDir()
	got, err := ResolveMachineConfig(ctrlNoMax, dir, 0, baseEnv(nil))
	if err != nil || got.MaxTasks != 4 || got.MaxTasksSource != "auto" {
		t.Fatalf("auto: got (%d, %q, %v), want (4, auto, nil)", got.MaxTasks, got.MaxTasksSource, err)
	}

	// 4. Repo .spindle.toml max_tasks overrides AutoMaxTasks().
	got, err = ResolveMachineConfig(ctrlWithMax, dir, 0, baseEnv(nil))
	if err != nil || got.MaxTasks != 3 || got.MaxTasksSource != ControlFile {
		t.Fatalf("repo config: got (%d, %q, %v), want (3, %s, nil)", got.MaxTasks, got.MaxTasksSource, err, ControlFile)
	}

	// 3. .spindle/local.toml overrides repo .spindle.toml.
	write(t, filepath.Join(dir, ".spindle", "local.toml"), "max_tasks = 5\n")
	got, err = ResolveMachineConfig(ctrlWithMax, dir, 0, baseEnv(nil))
	if err != nil || got.MaxTasks != 5 || got.MaxTasksSource != LocalConfigFile {
		t.Fatalf("local.toml: got (%d, %q, %v), want (5, %s, nil)", got.MaxTasks, got.MaxTasksSource, err, LocalConfigFile)
	}

	// 2. SPINDLE_MAX_TASKS overrides .spindle/local.toml.
	got, err = ResolveMachineConfig(ctrlWithMax, dir, 0, baseEnv(map[string]string{"SPINDLE_MAX_TASKS": "6"}))
	if err != nil || got.MaxTasks != 6 || got.MaxTasksSource != "SPINDLE_MAX_TASKS" {
		t.Fatalf("env: got (%d, %q, %v), want (6, SPINDLE_MAX_TASKS, nil)", got.MaxTasks, got.MaxTasksSource, err)
	}

	// 1. CLI --max-tasks overrides SPINDLE_MAX_TASKS.
	got, err = ResolveMachineConfig(ctrlWithMax, dir, 1, baseEnv(map[string]string{"SPINDLE_MAX_TASKS": "6"}))
	if err != nil || got.MaxTasks != 1 || got.MaxTasksSource != "--max-tasks" {
		t.Fatalf("cli: got (%d, %q, %v), want (1, --max-tasks, nil)", got.MaxTasks, got.MaxTasksSource, err)
	}

	// Invalid SPINDLE_MAX_TASKS values produce clear errors.
	if _, err := ResolveMachineConfig(ctrlNoMax, t.TempDir(), 0, baseEnv(map[string]string{"SPINDLE_MAX_TASKS": "0"})); err == nil || !strings.Contains(err.Error(), "max_tasks: 0 lets no task start") {
		t.Errorf("SPINDLE_MAX_TASKS=0: got %v", err)
	}
	if _, err := ResolveMachineConfig(ctrlNoMax, t.TempDir(), 0, baseEnv(map[string]string{"SPINDLE_MAX_TASKS": "abc"})); err == nil || !strings.Contains(err.Error(), "is not a number") {
		t.Errorf("SPINDLE_MAX_TASKS=abc: got %v", err)
	}
}

func TestResolveProfilePrecedenceAndAutoDetect(t *testing.T) {
	t.Parallel()
	multiTOML := `
[profiles.agy]
harness = "agy"

[profiles.claude]
harness = "claude-code"

[profiles.codex]
harness = "codex"
`
	multiCtrl, err := ParseControl([]byte(multiTOML))
	if err != nil {
		t.Fatal(err)
	}
	pinnedCtrl, err := ParseControl([]byte("profile = \"agy\"\n" + multiTOML))
	if err != nil {
		t.Fatal(err)
	}
	hasBins := func(bins ...string) func(string) (string, error) {
		set := map[string]bool{}
		for _, b := range bins {
			set[b] = true
		}
		return func(name string) (string, error) {
			if set[name] {
				return "/usr/bin/" + name, nil
			}
			return "", errors.New("not found")
		}
	}
	envMap := func(m map[string]string) func(string) string {
		return func(k string) string { return m[k] }
	}

	t.Run("invoking env hint selects matching installed profile", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			env  map[string]string
			bins []string
			want string
		}{
			{"CLAUDECODE", map[string]string{"CLAUDECODE": "1"}, []string{"claude", "codex", "agy"}, "claude"},
			{"CLAUDE_CODE_ENTRYPOINT", map[string]string{"CLAUDE_CODE_ENTRYPOINT": "cli"}, []string{"claude", "codex"}, "claude"},
			{"ANTIGRAVITY_CONVERSATION_ID", map[string]string{"ANTIGRAVITY_CONVERSATION_ID": "conv-1"}, []string{"claude", "agy"}, "agy"},
			{"CODEX_THREAD_ID", map[string]string{"CODEX_THREAD_ID": "thr-1"}, []string{"claude", "codex"}, "codex"},
			{"CODEX_CI", map[string]string{"CODEX_CI": "1"}, []string{"claude", "codex"}, "codex"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				got, err := ResolveMachineConfig(multiCtrl, t.TempDir(), 0, MachineEnv{
					NumCPU:   func() int { return 4 },
					RAMBytes: func() (uint64, bool) { return 0, false },
					Getenv:   envMap(tc.env),
					LookPath: hasBins(tc.bins...),
				})
				if err != nil || got.Profile != tc.want || got.ProfileSource != "auto (env)" {
					t.Errorf("got (%q, %q, %v), want (%q, auto (env), nil)", got.Profile, got.ProfileSource, err, tc.want)
				}
			})
		}
	})

	t.Run("env hint ignored when hinted binary is not on PATH", func(t *testing.T) {
		got, err := ResolveMachineConfig(multiCtrl, t.TempDir(), 0, MachineEnv{
			NumCPU:   func() int { return 4 },
			RAMBytes: func() (uint64, bool) { return 0, false },
			Getenv:   envMap(map[string]string{"ANTIGRAVITY_CONVERSATION_ID": "conv-1"}),
			LookPath: hasBins("codex"),
		})
		if err != nil || got.Profile != "codex" || got.ProfileSource != "auto (PATH)" {
			t.Errorf("got (%q, %q, %v), want (codex, auto (PATH), nil)", got.Profile, got.ProfileSource, err)
		}
	})

	t.Run("PATH priority order is claude-code then codex then agy", func(t *testing.T) {
		for _, tc := range []struct {
			bins []string
			want string
		}{
			{[]string{"claude", "codex", "agy"}, "claude"},
			{[]string{"codex", "agy"}, "codex"},
			{[]string{"agy"}, "agy"},
		} {
			got, err := ResolveMachineConfig(multiCtrl, t.TempDir(), 0, MachineEnv{
				NumCPU:   func() int { return 4 },
				RAMBytes: func() (uint64, bool) { return 0, false },
				Getenv:   envMap(nil),
				LookPath: hasBins(tc.bins...),
			})
			if err != nil || got.Profile != tc.want || got.ProfileSource != "auto (PATH)" {
				t.Errorf("bins=%v: got (%q, %q, %v), want (%q, auto (PATH), nil)", tc.bins, got.Profile, got.ProfileSource, err, tc.want)
			}
		}
	})

	t.Run("precedence SPINDLE_PROFILE > local.toml > repo .spindle.toml > auto", func(t *testing.T) {
		dir := t.TempDir()
		env := MachineEnv{
			NumCPU:   func() int { return 4 },
			RAMBytes: func() (uint64, bool) { return 0, false },
			Getenv:   envMap(nil),
			LookPath: hasBins("claude", "codex", "agy"),
		}
		// Repo pinned profile beats PATH auto-detect.
		got, err := ResolveMachineConfig(pinnedCtrl, dir, 0, env)
		if err != nil || got.Profile != "agy" || got.ProfileSource != ControlFile {
			t.Fatalf("repo pinned: got (%q, %q, %v), want (agy, %s, nil)", got.Profile, got.ProfileSource, err, ControlFile)
		}
		// .spindle/local.toml beats repo pinned profile.
		write(t, filepath.Join(dir, ".spindle", "local.toml"), "profile = \"codex\"\n")
		got, err = ResolveMachineConfig(pinnedCtrl, dir, 0, env)
		if err != nil || got.Profile != "codex" || got.ProfileSource != LocalConfigFile {
			t.Fatalf("local.toml: got (%q, %q, %v), want (codex, %s, nil)", got.Profile, got.ProfileSource, err, LocalConfigFile)
		}
		// SPINDLE_PROFILE beats .spindle/local.toml.
		envWithProf := env
		envWithProf.Getenv = envMap(map[string]string{"SPINDLE_PROFILE": "claude"})
		got, err = ResolveMachineConfig(pinnedCtrl, dir, 0, envWithProf)
		if err != nil || got.Profile != "claude" || got.ProfileSource != "SPINDLE_PROFILE" {
			t.Fatalf("SPINDLE_PROFILE: got (%q, %q, %v), want (claude, SPINDLE_PROFILE, nil)", got.Profile, got.ProfileSource, err)
		}
		// Unknown SPINDLE_PROFILE fails cleanly.
		envBad := env
		envBad.Getenv = envMap(map[string]string{"SPINDLE_PROFILE": "missing"})
		if _, err := ResolveMachineConfig(pinnedCtrl, dir, 0, envBad); err == nil || !strings.Contains(err.Error(), `no profile "missing"`) {
			t.Errorf("bad SPINDLE_PROFILE: got %v", err)
		}
		// Unknown local.toml profile fails cleanly.
		write(t, filepath.Join(dir, ".spindle", "local.toml"), "profile = \"missing\"\n")
		if _, err := ResolveMachineConfig(pinnedCtrl, dir, 0, env); err == nil || !strings.Contains(err.Error(), `no profile "missing"`) {
			t.Errorf("bad local.toml profile: got %v", err)
		}
	})

	t.Run("fake harness preserves default big profile", func(t *testing.T) {
		fakeCtrl, err := ParseControl([]byte("[profiles.big]\nharness = \"fake\"\n\n[profiles.alpha]\nharness = \"fake-b\"\n"))
		if err != nil {
			t.Fatal(err)
		}
		got, err := ResolveMachineConfig(fakeCtrl, t.TempDir(), 0, MachineEnv{
			NumCPU:   func() int { return 4 },
			RAMBytes: func() (uint64, bool) { return 0, false },
			Getenv:   envMap(map[string]string{"CLAUDECODE": "1"}),
			LookPath: hasBins("claude"),
		})
		if err != nil || got.Profile != "big" {
			t.Errorf("fake harness: got (%q, %v), want (big, nil)", got.Profile, err)
		}
	})
}

func TestSelectReviewerProfilesAvailabilityFallback(t *testing.T) {
	t.Parallel()
	pClaude := Profile{Name: "claude", Harness: "claude-code", Executor: "big"}
	pCodex := Profile{Name: "codex", Harness: "codex", Executor: "big"}
	pAgy := Profile{Name: "agy", Harness: "agy", Executor: "big"}

	availBins := func(bins ...string) func(Profile) bool {
		set := map[string]bool{}
		for _, b := range bins {
			set[b] = true
		}
		return func(p Profile) bool {
			return isHarnessBinaryAvailable(p.Harness, func(name string) (string, error) {
				if set[name] {
					return "/usr/bin/" + name, nil
				}
				return "", os.ErrNotExist
			})
		}
	}

	cPrefer := Control{
		Profiles: map[string]Profile{"claude": pClaude, "codex": pCodex, "agy": pAgy},
		Review:   DefaultReviewConfig(), // cross_vendor = "prefer"
	}

	t.Run("prefer picks installed cross-vendor harness when 2 installed", func(t *testing.T) {
		profs, same, err := selectReviewerProfilesWith(cPrefer, pClaude, false, availBins("claude", "codex"))
		if err != nil || same || len(profs) != 1 || profs[0].Name != "codex" {
			t.Fatalf("got (%+v, same=%v, err=%v), want codex", profs, same, err)
		}
	})

	t.Run("prefer falls back to builder when only builder harness is installed", func(t *testing.T) {
		profs, same, err := selectReviewerProfilesWith(cPrefer, pClaude, false, availBins("claude"))
		if err != nil || !same || len(profs) != 1 || profs[0].Name != "claude" {
			t.Fatalf("got (%+v, same=%v, err=%v), want same-vendor claude fallback", profs, same, err)
		}
	})

	t.Run("prefer falls back when explicit reviewer harness is not installed", func(t *testing.T) {
		pExplicit := pClaude
		pExplicit.Reviewer = "codex"
		c := Control{
			Profiles: map[string]Profile{"claude": pExplicit, "codex": pCodex, "agy": pAgy},
			Review:   DefaultReviewConfig(),
		}
		// codex not installed, agy IS installed -> falls back to agy (cross-vendor).
		profs, same, err := selectReviewerProfilesWith(c, pExplicit, false, availBins("claude", "agy"))
		if err != nil || same || len(profs) != 1 || profs[0].Name != "agy" {
			t.Fatalf("with alt cross-vendor: got (%+v, same=%v, err=%v), want agy", profs, same, err)
		}
		// neither codex nor agy installed -> falls back to builder (same-vendor).
		profs, same, err = selectReviewerProfilesWith(c, pExplicit, false, availBins("claude"))
		if err != nil || !same || len(profs) != 1 || profs[0].Name != "claude" {
			t.Fatalf("no cross-vendor installed: got (%+v, same=%v, err=%v), want claude same-vendor", profs, same, err)
		}
	})

	t.Run("require fails with actionable error when cross-vendor harness is not installed", func(t *testing.T) {
		cReq := cPrefer
		cReq.Review.CrossVendor = CrossVendorRequire
		_, _, err := selectReviewerProfilesWith(cReq, pClaude, false, availBins("claude"))
		if err == nil || !strings.Contains(err.Error(), `cross_vendor = "require"`) || !strings.Contains(err.Error(), "is installed on PATH") {
			t.Fatalf("require auto: got err=%v, want missing cross-vendor harness error", err)
		}

		pExplicit := pClaude
		pExplicit.Reviewer = "codex"
		cReqExp := Control{
			Profiles: map[string]Profile{"claude": pExplicit, "codex": pCodex},
			Review:   ReviewConfig{CrossVendor: CrossVendorRequire},
		}
		_, _, err = selectReviewerProfilesWith(cReqExp, pExplicit, false, availBins("claude"))
		if err == nil || !strings.Contains(err.Error(), `cross_vendor = "require"`) || !strings.Contains(err.Error(), "codex") || strings.Contains(err.Error(), "codex (codex)") {
			t.Fatalf("require explicit reviewer: got err=%v, want concise missing codex error", err)
		}

		// When harness name differs from CLI binary (claude-code -> claude), hint includes binary.
		pCodexExp := pCodex
		pCodexExp.Reviewer = "claude"
		cReqClaude := Control{
			Profiles: map[string]Profile{"claude": pClaude, "codex": pCodexExp},
			Review:   ReviewConfig{CrossVendor: CrossVendorRequire},
		}
		_, _, err = selectReviewerProfilesWith(cReqClaude, pCodexExp, false, availBins("codex"))
		if err == nil || !strings.Contains(err.Error(), "claude-code (claude)") {
			t.Fatalf("require claude reviewer: got err=%v, want claude-code (claude) hint", err)
		}
	})

	t.Run("small builder never falls back to small self-review or another small profile", func(t *testing.T) {
		pSmall := Profile{Name: "small", Harness: "claude-code", Executor: "small", Reviewer: "codex"}
		pOtherSmall := Profile{Name: "small-agy", Harness: "agy", Executor: "small"}

		// When explicit reviewer is unavailable and only another small profile is available,
		// return no end reviewer rather than small self-review or small-to-small review.
		cNoBig := Control{
			Profiles: map[string]Profile{"small": pSmall, "codex": pCodex, "small-agy": pOtherSmall},
			Review:   DefaultReviewConfig(),
		}
		profs, same, err := selectReviewerProfilesWith(cNoBig, pSmall, false, availBins("claude", "agy"))
		if err != nil || same || len(profs) != 0 {
			t.Fatalf("small without available non-small reviewer: got (%+v, same=%v, err=%v), want (nil, false, nil)", profs, same, err)
		}

		// When a non-small cross-vendor profile IS available, pick it instead of small.
		cWithBig := Control{
			Profiles: map[string]Profile{"small": pSmall, "codex": pCodex, "small-agy": pOtherSmall, "agy": pAgy},
			Review:   DefaultReviewConfig(),
		}
		profs, same, err = selectReviewerProfilesWith(cWithBig, pSmall, false, availBins("claude", "agy"))
		if err != nil || same || len(profs) != 1 || profs[0].Name != "agy" {
			t.Fatalf("small with available non-small cross-vendor: got (%+v, same=%v, err=%v), want agy", profs, same, err)
		}
	})

	t.Run("fake harnesses remain available regardless of PATH", func(t *testing.T) {
		pFakeA := Profile{Name: "big", Harness: "fake", Vendor: "vendor-a", Executor: "big"}
		pFakeB := Profile{Name: "other", Harness: "fake-b", Vendor: "vendor-b", Executor: "big"}
		cFake := Control{
			Profiles: map[string]Profile{"big": pFakeA, "other": pFakeB},
			Review:   ReviewConfig{CrossVendor: CrossVendorRequire},
		}
		profs, same, err := selectReviewerProfilesWith(cFake, pFakeA, false, availBins())
		if err != nil || same || len(profs) != 1 || profs[0].Name != "other" {
			t.Fatalf("fake harness require: got (%+v, same=%v, err=%v), want other", profs, same, err)
		}
	})
}

func TestRepoReadControlMachineConfig(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	write(t, filepath.Join(dir, ".spindle", "local.toml"), "max_tasks = 3\nprofile = \"codex\"\n")

	r := &Repo{
		main: dir,
		dir:  filepath.Join(dir, ".git", "spindle"),
		Options: Options{
			Harnesses: map[string]session.Harness{"claude-code": nil, "codex": nil},
			Executors: map[string]func(Profile) executor.Executor{},
			Machine: MachineEnv{
				NumCPU:   func() int { return 8 },
				RAMBytes: func() (uint64, bool) { return 32 << 30, true },
				Getenv:   func(string) string { return "" },
				LookPath: func(string) (string, error) { return "", os.ErrNotExist },
			},
		},
	}
	// Even before adapter check fails (nil map entries), readControl returns the
	// resolved Control so callers can inspect MaxTasks and Profile.
	ctrl, _ := r.readControl([]byte("[profiles.claude]\nharness = \"claude-code\"\n\n[profiles.codex]\nharness = \"codex\"\n"))
	if ctrl.MaxTasks != 3 || ctrl.MaxTasksSource != LocalConfigFile {
		t.Errorf("MaxTasks = (%d, %q), want (3, %s)", ctrl.MaxTasks, ctrl.MaxTasksSource, LocalConfigFile)
	}
	if ctrl.Profile != "codex" || ctrl.ProfileSource != LocalConfigFile {
		t.Errorf("Profile = (%q, %q), want (codex, %s)", ctrl.Profile, ctrl.ProfileSource, LocalConfigFile)
	}
}

func TestReadViewReloadsLocalConfigWithoutTrunkMove(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	r := w.open()
	ctx := context.Background()
	tr, err := r.openTrunk(ctx)
	if err != nil {
		t.Fatal(err)
	}

	v1, err := r.readView(ctx, tr, nil)
	if err != nil || v1.controlErr != nil || v1.control.MaxTasks != 2 {
		t.Fatalf("initial view: max=%d err=%v controlErr=%v", v1.control.MaxTasks, err, v1.controlErr)
	}

	// Editing .spindle/local.toml reloads immediately even when trunk SHA is unchanged.
	localPath := filepath.Join(w.Repo, ".spindle", "local.toml")
	write(t, localPath, "max_tasks = 5\n")
	v2, err := r.readView(ctx, tr, v1)
	if err != nil || v2.controlErr != nil || v2.Commit != v1.Commit || v2.control.MaxTasks != 5 || v2.control.MaxTasksSource != LocalConfigFile {
		t.Fatalf("reloaded local.toml: commit=%s/%s max=%d src=%q err=%v controlErr=%v",
			v2.Commit, v1.Commit, v2.control.MaxTasks, v2.control.MaxTasksSource, err, v2.controlErr)
	}

	// Breaking .spindle/local.toml reports controlErr while preserving the last valid Control.
	write(t, localPath, "max_tasks = 0\n")
	v3, err := r.readView(ctx, tr, v2)
	if err != nil || v3.controlErr == nil || !strings.Contains(v3.controlErr.Error(), "max_tasks: 0 lets no task start") {
		t.Fatalf("broken local.toml: err=%v controlErr=%v", err, v3.controlErr)
	}
	if v3.control.MaxTasks != 5 {
		t.Errorf("broken local.toml did not preserve last valid MaxTasks=5, got %d", v3.control.MaxTasks)
	}

	// Fixing .spindle/local.toml clears controlErr and applies the new value without trunk moving.
	write(t, localPath, "max_tasks = 4\n")
	v4, err := r.readView(ctx, tr, v3)
	if err != nil || v4.controlErr != nil || v4.control.MaxTasks != 4 {
		t.Fatalf("recovered local.toml: max=%d err=%v controlErr=%v", v4.control.MaxTasks, err, v4.controlErr)
	}

	// Removing .spindle/local.toml reverts cleanly to .spindle.toml.
	if err := os.Remove(localPath); err != nil {
		t.Fatal(err)
	}
	v5, err := r.readView(ctx, tr, v4)
	if err != nil || v5.controlErr != nil || v5.control.MaxTasks != 2 || v5.control.MaxTasksSource != ControlFile {
		t.Fatalf("removed local.toml: max=%d src=%q err=%v controlErr=%v", v5.control.MaxTasks, v5.control.MaxTasksSource, err, v5.controlErr)
	}
}
