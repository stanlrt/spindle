package config

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/pathclass"
	"github.com/stanlrt/spindle/internal/plan"
	"github.com/stanlrt/spindle/internal/testutil"
	"github.com/stanlrt/spindle/internal/workspace"
)

var update = flag.Bool("update", false, "rewrite golden files")

// setUser points HOME and XDG_CONFIG_HOME at a temp dir and writes the user
// config when content is not empty.
func setUser(t *testing.T, content string) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "xdg"))
	path := filepath.Join(home, "xdg", "spindle", "config.toml")
	if content != "" {
		writeFile(t, path, content)
	}
	return path
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// repoWith returns a repo root whose spindle.toml holds content. Empty content
// writes no file.
func repoWith(t *testing.T, content string) string {
	t.Helper()
	root := t.TempDir()
	if content != "" {
		writeFile(t, filepath.Join(root, "spindle.toml"), content)
	}
	return root
}

func mustLoad(t *testing.T, root string) (*Config, []Source) {
	t.Helper()
	cfg, sources, err := Load(root)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	return cfg, sources
}

func findSource(t *testing.T, sources []Source, role model.Role) Source {
	t.Helper()
	for _, s := range sources {
		if s.Role == role {
			return s
		}
	}
	t.Fatalf("no source for %s", role)
	return Source{}
}

func TestDefaultsLoad(t *testing.T) {
	setUser(t, "")
	cfg, sources := mustLoad(t, repoWith(t, ""))

	if cfg.Harness != "claude-code" {
		t.Errorf("Harness = %q, want claude-code", cfg.Harness)
	}
	wantImpl := RoleChoice{Tier: "fast", EscalateTo: []string{"advisor", "mid", "strong"}}
	if got := cfg.Roles["implementer"]; !reflect.DeepEqual(got, wantImpl) {
		t.Errorf("implementer = %+v, want %+v", got, wantImpl)
	}
	wantThresholds := Thresholds{MaxFiles: 3, MaxModules: 1, MaxBriefLines: 150, MaxDiffLines: 300,
		MaxDepth: 3, MaxChildren: 7, MaxLeaves: 40, MaxFixRounds: 5, MaxFixWaves: 5, MaxContextRounds: 2}
	if cfg.Thresholds != wantThresholds {
		t.Errorf("Thresholds = %+v, want %+v", cfg.Thresholds, wantThresholds)
	}
	if cfg.Deadlines != (Deadlines{AgentMinutes: 30, JobMinutes: 20, QueueMinutes: 30, IdleMinutes: 10}) {
		t.Errorf("Deadlines = %+v", cfg.Deadlines)
	}
	if cfg.Capabilities != (HarnessCaps{NestedSearch: true}) {
		t.Errorf("Capabilities = %+v, want only nested_search true", cfg.Capabilities)
	}
	if cfg.Review.ContextCap != 400 {
		t.Errorf("ContextCap = %d, want 400", cfg.Review.ContextCap)
	}
	if cfg.Review.Plan != PlanReviewAlways {
		t.Errorf("Review.Plan = %q, want always", cfg.Review.Plan)
	}
	if cfg.Artifacts != (workspace.Artifacts{Mode: "commit", Dir: "docs/spindle"}) {
		t.Errorf("Artifacts = %+v", cfg.Artifacts)
	}
	if got, want := cfg.Classes["docs"], []string{"docs/**", "**/*.md"}; !reflect.DeepEqual(got, want) {
		t.Errorf("classes.docs = %v, want %v", got, want)
	}
	if len(cfg.Modules.Markers) != 10 {
		t.Errorf("modules.markers has %d entries, want 10", len(cfg.Modules.Markers))
	}
	if got, want := cfg.Ladder(model.RoleImplementer, nil), []string{"fast", "mid", "strong"}; !reflect.DeepEqual(got, want) {
		t.Errorf("Ladder = %v, want %v (advisor off)", got, want)
	}
	if s := findSource(t, sources, model.RoleImplementer); s.Layer != builtinLayer {
		t.Errorf("implementer source = %q, want %q", s.Layer, builtinLayer)
	}
	if len(cfg.Warnings) != 0 {
		t.Errorf("Warnings = %v, want none", cfg.Warnings)
	}
}

func TestHarnessDefaults(t *testing.T) {
	cases := []struct {
		harness string
		role    model.Role
		want    Resolved
	}{
		{"codex", model.RoleImplementer, Resolved{Tier: "fast", Model: "gpt-6.1-terra", Effort: "high"}},
		{"codex", model.RoleTaskReviewer, Resolved{Tier: "strong", Model: "gpt-6.2-sol", Effort: "max"}},
		{"codex", model.RoleUIText, Resolved{Tier: "fast", Model: "gpt-6.1-terra", Effort: "high"}},
		{"agy", model.RoleFixer, Resolved{Tier: "fast", Model: "flash"}},
		{"agy", model.RolePlanReviewer, Resolved{Tier: "strong", Model: "pro"}},
	}
	for _, tc := range cases {
		t.Run(tc.harness+"/"+string(tc.role), func(t *testing.T) {
			setUser(t, "harness = \""+tc.harness+"\"\n")
			cfg, _ := mustLoad(t, repoWith(t, ""))
			if got := cfg.Resolve(tc.role, nil, 0); got != tc.want {
				t.Errorf("Resolve = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestChoiceForms(t *testing.T) {
	cases := []struct {
		name string
		line string
		want RoleChoice
	}{
		{"bare string", `implementer = "strong"`, RoleChoice{Tier: "strong"}},
		{"inline table", `implementer = { tier = "mid", effort = "high", escalate_to = ["strong"] }`,
			RoleChoice{Tier: "mid", Effort: "high", EscalateTo: []string{"strong"}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setUser(t, "[roles]\n"+tc.line+"\n")
			cfg, _ := mustLoad(t, repoWith(t, ""))
			if got := cfg.Roles["implementer"]; !reflect.DeepEqual(got, tc.want) {
				t.Errorf("implementer = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestLayering(t *testing.T) {
	user := setUser(t, "[roles]\nimplementer = \"mid\"\ntask_reviewer = \"mid\"\n[thresholds]\nmax_files = 5\n")
	root := repoWith(t, "[roles]\nimplementer = \"strong\"\n")
	cfg, sources := mustLoad(t, root)

	if got := cfg.Roles["implementer"].Tier; got != "strong" {
		t.Errorf("implementer = %q, want strong (repo layer wins)", got)
	}
	if got := cfg.Roles["task_reviewer"].Tier; got != "mid" {
		t.Errorf("task_reviewer = %q, want mid (user layer kept)", got)
	}
	if got := cfg.Roles["plan_reviewer"].Tier; got != "strong" {
		t.Errorf("plan_reviewer = %q, want default strong kept", got)
	}
	if got := cfg.Roles["fixer"].Tier; got != "fast" {
		t.Errorf("fixer = %q, want default fast kept", got)
	}
	if cfg.Thresholds.MaxFiles != 5 || cfg.Thresholds.MaxDepth != 3 {
		t.Errorf("thresholds max_files=%d max_depth=%d, want 5 and 3", cfg.Thresholds.MaxFiles, cfg.Thresholds.MaxDepth)
	}
	if s := findSource(t, sources, model.RoleImplementer); s.Layer != filepath.Join(root, "spindle.toml") {
		t.Errorf("implementer source = %q, want the repo file", s.Layer)
	}
	if s := findSource(t, sources, model.RoleTaskReviewer); s.Layer != user {
		t.Errorf("task_reviewer source = %q, want the user file %q", s.Layer, user)
	}
}

func TestUnknownKeyNamesFile(t *testing.T) {
	cases := []struct {
		name, user, want string
	}{
		{"table key", "[thresholds]\nmax_file = 2\n", "unknown key thresholds.max_file"},
		{"inline table key", "[roles]\nimplementer = { tier = \"strong\", efort = \"high\" }\n",
			"unknown key roles.implementer.efort"},
		{"legacy inline table key", "[models.claude-code]\nimplementer = { model = \"opus\", efort = \"high\" }\n",
			"unknown key models.claude-code.implementer.efort"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			user := setUser(t, tc.user)
			_, _, err := Load(repoWith(t, ""))
			if err == nil {
				t.Fatal("Load succeeded, want unknown key error")
			}
			if want := user + ": " + tc.want; !strings.Contains(err.Error(), want) {
				t.Errorf("error = %q, want it to contain %q", err, want)
			}
		})
	}
}

func TestInvalidRole(t *testing.T) {
	cases := []struct {
		name, user, repo string
	}{
		{"roles table", "[roles]\nimplementr = \"strong\"\n", ""},
		{"override", "", "[[roles.override]]\npaths = [\"src/**\"]\nimplementr = \"strong\"\n"},
		{"legacy models table", "[models.claude-code]\nimplementr = \"opus\"\n", ""},
		{"legacy override", "", "[[models.override]]\npaths = [\"src/**\"]\nimplementr = \"opus\"\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setUser(t, tc.user)
			_, _, err := Load(repoWith(t, tc.repo))
			if err == nil || !strings.Contains(err.Error(), `unknown role "implementr"`) {
				t.Errorf("error = %v, want unknown role \"implementr\"", err)
			}
		})
	}
}

func TestOverrides(t *testing.T) {
	base := []string{"advisor", "mid", "strong"}
	cases := []struct {
		name, user, repo, path string
		want                   RoleChoice
	}{
		{
			name: "matching path",
			repo: "[[roles.override]]\npaths = [\"src/payments/**\"]\nimplementer = { tier = \"mid\" }\n",
			path: "src/payments/a.go",
			want: RoleChoice{Tier: "mid", EscalateTo: base},
		},
		{
			name: "other path keeps base",
			repo: "[[roles.override]]\npaths = [\"src/payments/**\"]\nimplementer = { tier = \"mid\" }\n",
			path: "src/other.go",
			want: RoleChoice{Tier: "fast", EscalateTo: base},
		},
		{
			name: "tier only keeps base effort",
			user: "[roles]\nimplementer = { tier = \"fast\", effort = \"high\", escalate_to = [\"strong\"] }\n",
			repo: "[[roles.override]]\npaths = [\"src/**\"]\nimplementer = { tier = \"mid\" }\n",
			path: "src/a.go",
			want: RoleChoice{Tier: "mid", Effort: "high", EscalateTo: []string{"strong"}},
		},
		{
			name: "effort only keeps base tier",
			repo: "[[roles.override]]\npaths = [\"src/**\"]\nimplementer = { effort = \"max\" }\n",
			path: "src/a.go",
			want: RoleChoice{Tier: "fast", Effort: "max", EscalateTo: base},
		},
		{
			name: "empty escalate_to clears base",
			repo: "[[roles.override]]\npaths = [\"src/**\"]\nimplementer = { tier = \"mid\", escalate_to = [] }\n",
			path: "src/a.go",
			want: RoleChoice{Tier: "mid", EscalateTo: []string{}},
		},
		{
			name: "last matching override wins",
			repo: "[[roles.override]]\npaths = [\"src/**\"]\nimplementer = \"mid\"\n" +
				"[[roles.override]]\npaths = [\"src/**\"]\nimplementer = \"strong\"\n",
			path: "src/a.go",
			want: RoleChoice{Tier: "strong", EscalateTo: base},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setUser(t, tc.user)
			cfg, _ := mustLoad(t, repoWith(t, tc.repo))
			if got := cfg.RoleFor(model.RoleImplementer, []string{tc.path}); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("RoleFor = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestOverridesMergeAcrossLayers(t *testing.T) {
	setUser(t, "[[roles.override]]\npaths = [\"src/**\"]\nimplementer = \"mid\"\n")
	cfg, _ := mustLoad(t, repoWith(t, "[[roles.override]]\npaths = [\"docs/**\"]\nimplementer = \"strong\"\n"))
	if got := cfg.RoleFor(model.RoleImplementer, []string{"src/a.go"}).Tier; got != "mid" {
		t.Errorf("user override lost: tier = %q, want mid", got)
	}
	if got := cfg.RoleFor(model.RoleImplementer, []string{"docs/a.md"}).Tier; got != "strong" {
		t.Errorf("repo override: tier = %q, want strong", got)
	}
}

func TestLadder(t *testing.T) {
	cases := []struct {
		name, user string
		role       model.Role
		want       []string
	}{
		{"advisor off drops rung", "", model.RoleImplementer, []string{"fast", "mid", "strong"}},
		{"advisor on keeps rung", "[harnesses.claude-code.capabilities]\nadvisor = true\n", model.RoleImplementer,
			[]string{"fast", "advisor", "mid", "strong"}},
		{"reviewer has no escalation", "", model.RolePlanReviewer, []string{"strong"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setUser(t, tc.user)
			cfg, _ := mustLoad(t, repoWith(t, ""))
			if got := cfg.Ladder(tc.role, nil); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("Ladder = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestValidation(t *testing.T) {
	cases := []struct {
		name, repo, wantErr string
	}{
		{"zero threshold", "[thresholds]\nmax_files = 0\n", "thresholds.max_files must be positive"},
		{"gate without cmd", "[[gates.ui]]\nname = \"lint\"\n", `gate "lint" needs a cmd`},
		{"gate without name", "[[gates.ui]]\ncmd = \"make lint\"\n", "needs a name"},
		{"duplicate gate name", "[[gates.ui]]\nname = \"lint\"\ncmd = \"a\"\n[[gates.backend]]\nname = \"lint\"\ncmd = \"b\"\n",
			`gate name "lint" is not unique`},
		{"bad artifacts mode", "[artifacts]\nmode = \"branch\"\n", "artifacts.mode must be commit or local"},
		{"gate unknown class", "[[gates.backnd]]\nname = \"a\"\ncmd = \"b\"\n", "gates.backnd: unknown class"},
		{"override without paths", "[[roles.override]]\nimplementer = \"strong\"\n", "paths required"},
		{"second override names its index", "[[roles.override]]\npaths = [\"a/**\"]\nimplementer = \"strong\"\n[[roles.override]]\npaths = [\"b/**\"]\ntask_reviewer = { tier = \"strong\", escalate_to = [\"mid\"] }\n",
			"override 2: task_reviewer cannot escalate"},
		{"bad choice keeps the decoder error", "[roles]\nimplementer = 3\n", "toml:"},
		{"reviewer escalates", "[roles]\ntask_reviewer = { tier = \"strong\", escalate_to = [\"mid\"] }\n",
			"escalate_to is only for implementer and fixer"},
		{"bad choice type", "[roles]\nimplementer = 3\n", "want a tier name or { tier, effort, escalate_to } table"},
		{"unknown tier", "[roles]\nimplementer = \"huge\"\n", `roles.implementer: tier "huge" is not one of fast, mid, strong`},
		{"negative queue minutes", "[deadlines]\nqueue_minutes = -1\n", "deadlines.queue_minutes must be positive"},
		{"negative min free", "[machine]\nmin_free_mb = -5\n", "machine.min_free_mb must be positive"},
		{"cpu pressure over 100", "[machine]\nmax_cpu_pressure = 150\n", "machine.max_cpu_pressure must be in (0, 100]"},
		{"zero cpu pressure", "[machine]\nmax_cpu_pressure = 0\n", "machine.max_cpu_pressure must be in (0, 100]"},
		{"empty class glob", "[classes]\nbackend = [\"src/**\", \"\"]\n", "classes.backend: empty pattern"},
		{"empty override path", "[[roles.override]]\npaths = [\"\"]\nimplementer = \"strong\"\n", "paths: empty pattern"},
		{"empty marker", "[modules]\nmarkers = [\"go.mod\", \"\"]\n", "modules.markers: empty pattern"},
		{"unknown risk tag", "[escalation.start]\nsecrity = \"opus\"\n", `escalation.start: unknown risk tag "secrity" (allowed: concurrency, process-control, security, parsing-semantics, cross-module-invariant, platform-specific, data-migration)`},
		{"unknown review plan", "[review]\nplan = \"sometimes\"\n", `review.plan must be always, initial or never, got "sometimes"`},
		{"start value is no tier", "[escalation.start]\nsecurity = \"gpt-6.2-sol\"\n",
			`escalation.start.security: "gpt-6.2-sol" is not a tier or advisor`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setUser(t, "")
			_, _, err := Load(repoWith(t, tc.repo))
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("error = %v, want it to contain %q", err, tc.wantErr)
			}
		})
	}
}

func TestQueueMinutesRepoLayer(t *testing.T) {
	setUser(t, "")
	cfg, _ := mustLoad(t, repoWith(t, "[deadlines]\nqueue_minutes = 45\n"))
	if want := (Deadlines{AgentMinutes: 30, JobMinutes: 20, QueueMinutes: 45, IdleMinutes: 10}); cfg.Deadlines != want {
		t.Errorf("Deadlines = %+v, want %+v", cfg.Deadlines, want)
	}
}

func TestReviewPlanRepoLayer(t *testing.T) {
	setUser(t, "[review]\nplan = \"never\"\n")
	cfg, _ := mustLoad(t, repoWith(t, "[review]\nplan = \"initial\"\n"))
	if cfg.Review.Plan != PlanReviewInitial {
		t.Errorf("Review.Plan = %q, want initial from the repo layer", cfg.Review.Plan)
	}
}

func TestMachineAbsentIsNil(t *testing.T) {
	setUser(t, "")
	cfg, _ := mustLoad(t, repoWith(t, ""))
	if cfg.Machine.MinFreeMB != nil || cfg.Machine.MaxCPUPressure != nil {
		t.Errorf("Machine = %+v, want nil fields", cfg.Machine)
	}
}

func TestMachineSetAndLayered(t *testing.T) {
	setUser(t, "[machine]\nmin_free_mb = 1024\n")
	cfg, _ := mustLoad(t, repoWith(t, "[machine]\nmax_cpu_pressure = 80.5\n"))
	if cfg.Machine.MinFreeMB == nil || *cfg.Machine.MinFreeMB != 1024 {
		t.Errorf("MinFreeMB = %v, want 1024 from user layer", cfg.Machine.MinFreeMB)
	}
	if cfg.Machine.MaxCPUPressure == nil || *cfg.Machine.MaxCPUPressure != 80.5 {
		t.Errorf("MaxCPUPressure = %v, want 80.5 from repo layer", cfg.Machine.MaxCPUPressure)
	}
}

func TestEscalationStartDefaultEmpty(t *testing.T) {
	setUser(t, "")
	cfg, _ := mustLoad(t, repoWith(t, ""))
	if len(cfg.Escalation.Start) != 0 {
		t.Errorf("Escalation.Start = %v, want empty", cfg.Escalation.Start)
	}
}

func TestEscalationStartLayersMerge(t *testing.T) {
	user := setUser(t, "[escalation.start]\nsecurity = \"strong\"\n")
	cfg, _ := mustLoad(t, repoWith(t, "[escalation.start]\nconcurrency = \"mid\"\n"))
	want := map[model.RiskTag]string{model.RiskSecurity: "strong", model.RiskConcurrency: "mid"}
	if !reflect.DeepEqual(cfg.Escalation.Start, want) {
		t.Errorf("Escalation.Start = %v, want %v", cfg.Escalation.Start, want)
	}
	if got := cfg.Escalation.layers[model.RiskSecurity]; got != user {
		t.Errorf("security layer = %q, want user layer %q", got, user)
	}
}

func TestEscalationStartAdvisorAllowed(t *testing.T) {
	setUser(t, "")
	cfg, _ := mustLoad(t, repoWith(t, "[escalation.start]\nsecurity = \"advisor\"\n"))
	if cfg.Escalation.Start[model.RiskSecurity] != "advisor" {
		t.Errorf("Escalation.Start = %v, want security = advisor", cfg.Escalation.Start)
	}
}

func TestEscalationStartLines(t *testing.T) {
	setUser(t, "")
	root := repoWith(t, "[escalation.start]\nsecurity = \"strong\"\nconcurrency = \"mid\"\n")
	cfg, _ := mustLoad(t, root)
	var buf bytes.Buffer
	writeStarts(&buf, cfg)
	layer := filepath.Join(root, "spindle.toml")
	want := "start concurrency: sonnet (" + layer + ")\n" +
		"start process-control: sonnet (default)\n" +
		"start security: opus (" + layer + ")\n" +
		"start parsing-semantics: sonnet (default)\n" +
		"start cross-module-invariant: sonnet (default)\n" +
		"start platform-specific: sonnet (default)\n" +
		"start data-migration: sonnet (default)\n"
	if buf.String() != want {
		t.Errorf("start lines = %q, want %q", buf.String(), want)
	}
}

func TestEscalationStartLinesAdvisorRung(t *testing.T) {
	setUser(t, "[harnesses.claude-code.capabilities]\nadvisor = true\n")
	cfg, _ := mustLoad(t, repoWith(t, ""))
	var buf bytes.Buffer
	writeStarts(&buf, cfg)
	if want := "start concurrency: advisor (default)\n"; !strings.HasPrefix(buf.String(), want) {
		t.Errorf("start lines = %q, want prefix %q", buf.String(), want)
	}
}

func TestMachineContainDefaultAuto(t *testing.T) {
	setUser(t, "")
	cfg, _ := mustLoad(t, repoWith(t, ""))
	if cfg.Machine.Contain != "auto" {
		t.Errorf("Contain = %q, want auto", cfg.Machine.Contain)
	}
}

func TestMachineSystemdScopeUserLayer(t *testing.T) {
	for body, want := range map[string]string{"true": "on", "false": "off"} {
		setUser(t, "[machine]\nsystemd_scope = "+body+"\n")
		cfg, _ := mustLoad(t, repoWith(t, ""))
		if cfg.Machine.Contain != want {
			t.Errorf("systemd_scope = %s: Contain = %q, want %q", body, cfg.Machine.Contain, want)
		}
		if len(cfg.Warnings) != 1 || !strings.Contains(cfg.Warnings[0], "machine.systemd_scope is deprecated; use machine.contain") {
			t.Errorf("systemd_scope = %s: Warnings = %v", body, cfg.Warnings)
		}
	}
}

func TestMachineSystemdScopeRepoFileIsError(t *testing.T) {
	setUser(t, "")
	body := "[machine]\nsystemd_scope = true\n"
	for name, root := range map[string]string{
		"spindle.toml": repoWith(t, body),
		".superpowers/spindle.toml": func() string {
			r := repoWith(t, "")
			writeFile(t, filepath.Join(r, workspace.Dir, "spindle.toml"), body)
			return r
		}(),
	} {
		_, _, err := Load(root)
		if err == nil || !strings.Contains(err.Error(), "machine.systemd_scope: user config only") {
			t.Errorf("%s: error = %v, want it to contain %q", name, err, "machine.systemd_scope: user config only")
		}
	}
}

func TestArtifactsRepoOverridesUser(t *testing.T) {
	setUser(t, "[artifacts]\nmode = \"commit\"\ndir = \"user-docs\"\n")
	cfg, _ := mustLoad(t, repoWith(t, "[artifacts]\nmode = \"local\"\n"))
	if want := (workspace.Artifacts{Mode: "local", Dir: "user-docs"}); cfg.Artifacts != want {
		t.Errorf("Artifacts = %+v, want %+v", cfg.Artifacts, want)
	}
}

func TestGateScopedLoads(t *testing.T) {
	setUser(t, "[[gates.ui]]\nname = \"lint\"\ncmd = \"make lint\"\nscoped = \"golint {dirs}\"\n")
	cfg, _ := mustLoad(t, repoWith(t, ""))
	want := []Gate{{Name: "lint", Cmd: "make lint", Scoped: "golint {dirs}"}}
	if got := cfg.Gates["ui"]; !reflect.DeepEqual(got, want) {
		t.Errorf("user gates.ui = %+v, want %+v", got, want)
	}

	// A repo layer replaces the user's gate list for the class and keeps the
	// scoped template of the gate it names.
	setUser(t, "[[gates.ui]]\nname = \"lint\"\ncmd = \"make lint\"\n")
	cfg, _ = mustLoad(t, repoWith(t, "[[gates.ui]]\nname = \"lint\"\ncmd = \"make lint --fast\"\nscoped = \"golint {dirs}\"\n"))
	want = []Gate{{Name: "lint", Cmd: "make lint --fast", Scoped: "golint {dirs}"}}
	if got := cfg.Gates["ui"]; !reflect.DeepEqual(got, want) {
		t.Errorf("repo over user gates.ui = %+v, want %+v", got, want)
	}

	// The reverse layering: a repo gate without scoped replaces the user's
	// scoped gate, so the gate is unscoped (1.5).
	setUser(t, "[[gates.ui]]\nname = \"lint\"\ncmd = \"make lint\"\nscoped = \"golint {dirs}\"\n")
	cfg, _ = mustLoad(t, repoWith(t, "[[gates.ui]]\nname = \"lint\"\ncmd = \"make lint --fast\"\n"))
	if got := cfg.Gates["ui"]; !reflect.DeepEqual(got, []Gate{{Name: "lint", Cmd: "make lint --fast"}}) {
		t.Errorf("repo over user gates.ui without scoped = %+v, want unscoped", got)
	}

	// An empty scoped is no template: the gate stays unscoped.
	setUser(t, "")
	cfg, _ = mustLoad(t, repoWith(t, "[[gates.ui]]\nname = \"lint\"\ncmd = \"make lint\"\nscoped = \"\"\n"))
	if got := cfg.Gates["ui"]; !reflect.DeepEqual(got, []Gate{{Name: "lint", Cmd: "make lint"}}) {
		t.Errorf("empty scoped gates.ui = %+v, want unscoped gate", got)
	}
}

func TestGateScopedNeedsDirs(t *testing.T) {
	cases := []struct {
		name, repo, wantErr string
	}{
		{"scoped without dirs", "[[gates.ui]]\nname = \"lint\"\ncmd = \"make lint\"\nscoped = \"golint ./...\"\n",
			`gates.ui: gate "lint": scoped must contain {dirs}`},
		{"scoped with dirs passes", "[[gates.ui]]\nname = \"lint\"\ncmd = \"make lint\"\nscoped = \"golint {dirs}\"\n", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setUser(t, "")
			_, _, err := Load(repoWith(t, tc.repo))
			if tc.wantErr == "" {
				if err != nil {
					t.Errorf("Load: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("error = %v, want it to contain %q", err, tc.wantErr)
			}
		})
	}
}

func TestPricesAndGates(t *testing.T) {
	setUser(t, "")
	cfg, _ := mustLoad(t, repoWith(t, "[prices]\n\"gpt-6.1-terra\" = { input = 1.25, output = 10.0 }\n"+
		"[[gates.ui]]\nname = \"lint\"\ncmd = \"make lint\"\n"))
	if got, want := cfg.Prices["gpt-6.1-terra"], (model.Price{Input: 1.25, Output: 10}); got != want {
		t.Errorf("price = %+v, want %+v", got, want)
	}
	if got := cfg.Gates["ui"]; !reflect.DeepEqual(got, []Gate{{Name: "lint", Cmd: "make lint"}}) {
		t.Errorf("gates.ui = %+v", got)
	}
}

func TestModelsGolden(t *testing.T) {
	setUser(t, "")
	cfg, sources := mustLoad(t, repoWith(t, ""))
	var buf bytes.Buffer
	writeText(&buf, modelRows(cfg, sources))
	writeStarts(&buf, cfg)

	golden := filepath.Join("testdata", "models.golden")
	if *update {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(golden, buf.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(buf.Bytes(), want) {
		t.Errorf("models output differs from %s:\n%s", golden, buf.String())
	}
}

func TestModelsCommand(t *testing.T) {
	setUser(t, "")
	root := t.TempDir()
	if out, err := exec.Command("git", "init", "-q", root).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	t.Chdir(root)
	testutil.GitEnv(t)

	var stdout, stderr bytes.Buffer
	if code := modelsMain(context.Background(), []string{"--json"}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d, stderr %q", code, stderr.String())
	}
	var doc modelsOutput
	if err := json.Unmarshal(stdout.Bytes(), &doc); err != nil {
		t.Fatalf("json: %v\n%s", err, stdout.String())
	}
	rows := doc.Roles
	if len(doc.Starts) != len(model.RiskTags()) || doc.Starts[0].Tag != string(model.RiskTags()[0]) || doc.Starts[0].Rung == "" {
		t.Errorf("starts = %+v, want one row per risk tag", doc.Starts)
	}
	if len(rows) != len(allRoles) {
		t.Fatalf("got %d rows, want %d", len(rows), len(allRoles))
	}
	if rows[0].Role != "implementer" || rows[0].Tier != "fast" || rows[0].Model != "haiku" || rows[0].Source != builtinLayer {
		t.Errorf("first row = %+v", rows[0])
	}

	stdout.Reset()
	stderr.Reset()
	if code := modelsMain(context.Background(), []string{"--yaml"}, &stdout, &stderr); code != 2 {
		t.Errorf("bad flag exit = %d, want 2", code)
	}
}

func TestProcessesSpareDefaultEmpty(t *testing.T) {
	setUser(t, "")
	cfg, _ := mustLoad(t, repoWith(t, ""))
	if len(cfg.Processes.Spare) != 0 {
		t.Errorf("Processes.Spare = %v, want empty", cfg.Processes.Spare)
	}
}

func TestProcessesSpareUserFile(t *testing.T) {
	setUser(t, `
[[processes.spare]]
exe = "/usr/bin/java"
arg = "org.gradle.launcher.daemon"

[[processes.spare]]
exe = "/usr/bin/sccache"
`)
	cfg, _ := mustLoad(t, repoWith(t, ""))
	want := []SpareEntry{
		{Exe: "/usr/bin/java", Arg: "org.gradle.launcher.daemon"},
		{Exe: "/usr/bin/sccache"},
	}
	if !reflect.DeepEqual(cfg.Processes.Spare, want) {
		t.Errorf("Processes.Spare = %+v, want %+v", cfg.Processes.Spare, want)
	}
}

func TestProcessesSpareRepoFileIsError(t *testing.T) {
	setUser(t, "")
	body := "[[processes.spare]]\nexe = \"/usr/bin/java\"\n"
	for name, root := range map[string]string{
		"spindle.toml": repoWith(t, body),
		".superpowers/spindle.toml": func() string {
			r := repoWith(t, "")
			writeFile(t, filepath.Join(r, workspace.Dir, "spindle.toml"), body)
			return r
		}(),
	} {
		_, _, err := Load(root)
		if err == nil || !strings.Contains(err.Error(), "processes: user config only") {
			t.Errorf("%s: error = %v, want it to contain %q", name, err, "processes: user config only")
		}
	}
}

func TestProcessesSpareExeMustBeAbsolute(t *testing.T) {
	for name, body := range map[string]string{
		"relative": "[[processes.spare]]\nexe = \"java\"\n",
		"empty":    "[[processes.spare]]\nexe = \"\"\n",
		"missing":  "[[processes.spare]]\narg = \"x\"\n",
	} {
		setUser(t, body)
		_, _, err := Load(repoWith(t, ""))
		if err == nil || !strings.Contains(err.Error(), "processes.spare: exe must be an absolute path") {
			t.Errorf("%s: error = %v, want %q", name, err, "processes.spare: exe must be an absolute path")
		}
	}
}

func TestPlanBounds(t *testing.T) {
	th := Thresholds{MaxDepth: 3, MaxChildren: 5, MaxLeaves: 7}
	if got, want := th.planBounds(), (plan.Limits{MaxDepth: 3, MaxChildren: 5, MaxLeaves: 7}); got != want {
		t.Errorf("PlanLimits = %+v, want %+v", got, want)
	}
}

func TestDefaultsDefineSchemaClass(t *testing.T) {
	setUser(t, "")
	cfg, _ := mustLoad(t, repoWith(t, ""))
	for _, class := range []string{pathclass.Schema, pathclass.Docs} {
		if _, ok := cfg.Classes[class]; !ok {
			t.Errorf("default classes lack %q", class)
		}
	}
}

func writeUser(t *testing.T, body string) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", home)
	user := filepath.Join(home, "spindle", "config.toml")
	if err := os.MkdirAll(filepath.Dir(user), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(user, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return user
}

// TestFixWaveCeilingDefault: the built-in fix_wave_ceiling is 5, Defaults()
// prints it, and a layer sets it through the new key (S17.11, D13).
func TestFixWaveCeilingDefault(t *testing.T) {
	if got := Defaults().Thresholds.MaxFixWaves; got != 5 {
		t.Fatalf("Defaults() MaxFixWaves = %d, want 5", got)
	}
	setUser(t, "")
	cfg, _ := mustLoad(t, repoWith(t, "[thresholds]\nfix_wave_ceiling = 2\n"))
	if cfg.Thresholds.MaxFixWaves != 2 {
		t.Fatalf("fix_wave_ceiling = 2: MaxFixWaves = %d", cfg.Thresholds.MaxFixWaves)
	}
	if len(cfg.Warnings) != 0 {
		t.Fatalf("Warnings = %v, want none", cfg.Warnings)
	}
	if _, _, err := Load(repoWith(t, "[thresholds]\nfix_wave_ceiling = 0\n")); err == nil || !strings.Contains(err.Error(), "thresholds.fix_wave_ceiling must be positive") {
		t.Fatalf("fix_wave_ceiling = 0: err = %v", err)
	}
}

// TestMaxFixWavesIgnoredWithWarning: max_fix_waves in a layer loads, its
// value does not carry, and one warning per layer names fix_wave_ceiling.
func TestMaxFixWavesIgnoredWithWarning(t *testing.T) {
	setUser(t, "[thresholds]\nmax_fix_waves = 9\n")
	repo := repoWith(t, "[thresholds]\nmax_fix_waves = 7\n")
	cfg, _ := mustLoad(t, repo)
	if cfg.Thresholds.MaxFixWaves != 5 {
		t.Fatalf("MaxFixWaves = %d, want the default 5", cfg.Thresholds.MaxFixWaves)
	}
	if len(cfg.Warnings) != 2 {
		t.Fatalf("Warnings = %v, want one per layer", cfg.Warnings)
	}
	for i, file := range []string{"config.toml", filepath.Join(repo, "spindle.toml")} {
		w := cfg.Warnings[i]
		if !strings.Contains(w, file+": thresholds.max_fix_waves is ignored") || !strings.Contains(w, "fix_wave_ceiling") {
			t.Errorf("warning %d = %q, want it to name %s and fix_wave_ceiling", i, w, file)
		}
	}

	// The new key in the same file wins; the old one still warns.
	setUser(t, "")
	cfg, _ = mustLoad(t, repoWith(t, "[thresholds]\nmax_fix_waves = 7\nfix_wave_ceiling = 4\n"))
	if cfg.Thresholds.MaxFixWaves != 4 || len(cfg.Warnings) != 1 {
		t.Fatalf("MaxFixWaves = %d, Warnings = %v", cfg.Thresholds.MaxFixWaves, cfg.Warnings)
	}
}

func TestIdleMinutesDefault(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	cfg, _, err := Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Deadlines.IdleMinutes != 10 {
		t.Fatalf("IdleMinutes = %d, want 10", cfg.Deadlines.IdleMinutes)
	}
}

func TestStatuslineWrappedUserOnly(t *testing.T) {
	body := "# keep me\n[[statusline.wrapped]]\nsettings = \"/h/a.json\"\ncommand = \"old\"\n\n" +
		"[[statusline.wrapped]]\nsettings = \"/h/a.json\"\ncommand = \"node /h/line.js\"\n"
	user := writeUser(t, body)
	repo := t.TempDir()
	if _, _, err := Load(repo); err != nil {
		t.Fatal(err)
	}
	got, err := UserStatusline()
	want := []WrappedStatusline{{Settings: "/h/a.json", Command: "old"}, {Settings: "/h/a.json", Command: "node /h/line.js"}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("UserStatusline = %+v, %v", got, err)
	}
	if p, _ := UserFile(); p != user {
		t.Fatalf("UserFile = %q, want %q", p, user)
	}
	if err := os.WriteFile(filepath.Join(repo, "spindle.toml"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Load(repo); err == nil || !strings.Contains(err.Error(), "statusline: user config only") {
		t.Fatalf("repo statusline err = %v", err)
	}
}

func TestUserStatuslineIgnoresBrokenRepo(t *testing.T) {
	writeUser(t, "[[statusline.wrapped]]\nsettings = \"/h/a.json\"\ncommand = \"x\"\n")
	repo := t.TempDir()
	if err := os.WriteFile(filepath.Join(repo, "spindle.toml"), []byte("not = [valid"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, err := UserStatusline(); err != nil || len(got) != 1 {
		t.Fatalf("got %+v, %v", got, err)
	}
}

func TestUserStatuslineMissingFile(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	if got, err := UserStatusline(); err != nil || got != nil {
		t.Fatalf("got %+v, %v", got, err)
	}
}

func TestStatuslineEmbedded(t *testing.T) {
	t.Run("missing file", func(t *testing.T) {
		t.Setenv("XDG_CONFIG_HOME", t.TempDir())
		if got, err := StatuslineEmbedded(); err != nil || got {
			t.Fatalf("got %v, %v", got, err)
		}
	})
	t.Run("true", func(t *testing.T) {
		writeUser(t, "[statusline]\nembedded = true\n")
		if _, _, err := Load(t.TempDir()); err != nil {
			t.Fatalf("Load: %v", err)
		}
		if got, err := StatuslineEmbedded(); err != nil || !got {
			t.Fatalf("got %v, %v", got, err)
		}
	})
	t.Run("absent", func(t *testing.T) {
		writeUser(t, "[[statusline.wrapped]]\nsettings = \"/h/a.json\"\ncommand = \"x\"\n")
		if got, err := StatuslineEmbedded(); err != nil || got {
			t.Fatalf("got %v, %v", got, err)
		}
	})
	t.Run("repo layer rejected", func(t *testing.T) {
		writeUser(t, "")
		repo := t.TempDir()
		if err := os.WriteFile(filepath.Join(repo, "spindle.toml"), []byte("[statusline]\nembedded = true\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, _, err := Load(repo); err == nil || !strings.Contains(err.Error(), "statusline: user config only") {
			t.Fatalf("repo err = %v", err)
		}
	})
	t.Run("with wrapped", func(t *testing.T) {
		writeUser(t, "[statusline]\nembedded = true\n\n[[statusline.wrapped]]\nsettings = \"/h/a.json\"\ncommand = \"x\"\n")
		if got, err := StatuslineEmbedded(); err != nil || !got {
			t.Fatalf("embedded = %v, %v", got, err)
		}
		if got, err := UserStatusline(); err != nil || len(got) != 1 {
			t.Fatalf("wrapped = %+v, %v", got, err)
		}
	})
	t.Run("decode error", func(t *testing.T) {
		writeUser(t, "[statusline]\nembedded = \"yes\"\n")
		if _, err := StatuslineEmbedded(); err == nil {
			t.Fatal("want error")
		}
	})
}

func TestStatuslineWrappedValidation(t *testing.T) {
	for _, tc := range []struct{ body, want string }{
		{"[[statusline.wrapped]]\nsettings = \"rel.json\"\ncommand = \"x\"\n", "statusline.wrapped[0]: settings must be an absolute path"},
		{"[[statusline.wrapped]]\nsettings = \"/a.json\"\ncommand = \"\"\n", "statusline.wrapped[0]: command is empty"},
		{"[deadlines]\nidle_minutes = -1\n", "deadlines.idle_minutes must be >= 0"},
	} {
		writeUser(t, tc.body)
		if _, _, err := Load(t.TempDir()); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("body %q: err = %v, want %q", tc.body, err, tc.want)
		}
	}
	writeUser(t, "[[statusline.wrapped]]\nsettings = \"rel.json\"\ncommand = \"x\"\n")
	if _, err := UserStatusline(); err == nil || !strings.Contains(err.Error(), "statusline.wrapped[0]: settings must be an absolute path") {
		t.Errorf("UserStatusline err = %v", err)
	}
}

func TestHarnessCapsNestedSearch(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	repo := t.TempDir()
	cfg, _, err := Load(repo)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.HarnessCaps(cfg.Harness).NestedSearch {
		t.Fatal("default NestedSearch is false")
	}
	if err := os.WriteFile(filepath.Join(repo, "spindle.toml"), []byte("[capabilities]\nnested_search = false\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if cfg, _, err = Load(repo); err != nil || cfg.HarnessCaps(cfg.Harness).NestedSearch {
		t.Fatalf("explicit false ignored: %v", err)
	}
	if len(cfg.Warnings) != 1 {
		t.Fatalf("Warnings = %v, want one", cfg.Warnings)
	}
}

func TestWrappedCommandLastMatch(t *testing.T) {
	setUser(t, "[[statusline.wrapped]]\nsettings = \"/h/a.json\"\ncommand = \"old\"\n\n"+
		"[[statusline.wrapped]]\nsettings = \"/h/b.json\"\ncommand = \"other\"\n\n"+
		"[[statusline.wrapped]]\nsettings = \"/h/a.json\"\ncommand = \"new\"\n")
	if cmd, ok, err := WrappedCommand("/h/a.json"); cmd != "new" || !ok || err != nil {
		t.Fatalf("a: %q %v %v", cmd, ok, err)
	}
	if _, ok, err := WrappedCommand("/h/c.json"); ok || err != nil {
		t.Fatalf("c: %v %v", ok, err)
	}
	setUser(t, "[[statusline.wrapped]\n")
	if _, ok, err := WrappedCommand("/h/a.json"); ok || err == nil {
		t.Fatalf("broken file: %v %v", ok, err)
	}
}

func TestMinFreeDiskMBUserOnly(t *testing.T) {
	setUser(t, "[machine]\nmin_free_disk_mb = 4096\n")
	cfg, _ := mustLoad(t, repoWith(t, ""))
	if v := cfg.Machine.MinFreeDiskMB; v == nil || *v != 4096 {
		t.Fatalf("MinFreeDiskMB = %v, want 4096", v)
	}
	if v := Defaults().Machine.MinFreeDiskMB; v != nil {
		t.Errorf("Defaults MinFreeDiskMB = %d, want unset", *v)
	}

	setUser(t, "")
	body := "[machine]\nmin_free_disk_mb = 4096\n"
	for name, root := range map[string]string{
		"spindle.toml": repoWith(t, body),
		".superpowers/spindle.toml": func() string {
			r := repoWith(t, "")
			writeFile(t, filepath.Join(r, workspace.Dir, "spindle.toml"), body)
			return r
		}(),
	} {
		if _, _, err := Load(root); err == nil || !strings.Contains(err.Error(), "machine.min_free_disk_mb: user config only") {
			t.Errorf("%s: error = %v, want user config only", name, err)
		}
	}
}

func TestMinFreeDiskMBMustBePositive(t *testing.T) {
	for _, v := range []string{"0", "-5"} {
		setUser(t, "[machine]\nmin_free_disk_mb = "+v+"\n")
		if _, _, err := Load(repoWith(t, "")); err == nil || !strings.Contains(err.Error(), "machine.min_free_disk_mb must be positive, got "+v) {
			t.Errorf("min_free_disk_mb = %s: error = %v", v, err)
		}
		if _, _, _, err := UserMinFreeDiskMB(); err == nil || !strings.Contains(err.Error(), "machine.min_free_disk_mb must be positive, got "+v) {
			t.Errorf("UserMinFreeDiskMB with %s: error = %v", v, err)
		}
	}
}

func TestUserMinFreeDiskMB(t *testing.T) {
	setUser(t, "")
	if mb, set, _, err := UserMinFreeDiskMB(); err != nil || set || mb != 0 {
		t.Errorf("no user file: %d %v %v, want unset", mb, set, err)
	}
	path := setUser(t, "[machine]\nmin_free_mb = 100\n")
	if _, set, got, err := UserMinFreeDiskMB(); err != nil || set || got != path {
		t.Errorf("file without key: set %v path %q err %v", set, got, err)
	}
	path = setUser(t, "[machine]\nmin_free_disk_mb = 512\n")
	if mb, set, got, err := UserMinFreeDiskMB(); err != nil || !set || mb != 512 || got != path {
		t.Errorf("file with key: %d %v %q %v", mb, set, got, err)
	}
	setUser(t, "[machine\n")
	if _, _, _, err := UserMinFreeDiskMB(); err == nil {
		t.Error("malformed user file: no error")
	}
}
