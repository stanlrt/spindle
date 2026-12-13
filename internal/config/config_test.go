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

func findSource(t *testing.T, sources []Source, harness string, role model.Role) Source {
	t.Helper()
	for _, s := range sources {
		if s.Harness == harness && s.Role == role {
			return s
		}
	}
	t.Fatalf("no source for %s.%s", harness, role)
	return Source{}
}

func TestDefaultsLoad(t *testing.T) {
	setUser(t, "")
	cfg, sources := mustLoad(t, repoWith(t, ""))

	if cfg.Harness != "claude-code" {
		t.Errorf("Harness = %q, want claude-code", cfg.Harness)
	}
	wantImpl := ModelChoice{Model: "haiku", EscalateTo: []string{"advisor", "sonnet", "opus"}}
	if got := cfg.Models["claude-code"]["implementer"]; !reflect.DeepEqual(got, wantImpl) {
		t.Errorf("implementer = %+v, want %+v", got, wantImpl)
	}
	wantThresholds := Thresholds{MaxFiles: 3, MaxModules: 1, MaxBriefLines: 150, MaxDiffLines: 300,
		MaxDepth: 3, MaxChildren: 7, MaxLeaves: 40, MaxFixRounds: 5, MaxFixWaves: 3, MaxContextRounds: 2}
	if cfg.Thresholds != wantThresholds {
		t.Errorf("Thresholds = %+v, want %+v", cfg.Thresholds, wantThresholds)
	}
	if cfg.Deadlines != (Deadlines{AgentMinutes: 30, JobMinutes: 20, QueueMinutes: 30, IdleMinutes: 10}) {
		t.Errorf("Deadlines = %+v", cfg.Deadlines)
	}
	if cfg.Capabilities != (Capabilities{NestedSearch: true}) {
		t.Errorf("Capabilities = %+v, want only nested_search true", cfg.Capabilities)
	}
	if cfg.Review.ContextCap != 400 {
		t.Errorf("ContextCap = %d, want 400", cfg.Review.ContextCap)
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
	if got, want := cfg.Ladder(model.RoleImplementer, nil), []string{"haiku", "sonnet", "opus"}; !reflect.DeepEqual(got, want) {
		t.Errorf("Ladder = %v, want %v (advisor off)", got, want)
	}
	if s := findSource(t, sources, "claude-code", model.RoleImplementer); s.Layer != builtinLayer {
		t.Errorf("implementer source = %q, want %q", s.Layer, builtinLayer)
	}
}

func TestHarnessDefaults(t *testing.T) {
	cases := []struct {
		harness string
		role    model.Role
		want    ModelChoice
	}{
		{"codex", model.RoleImplementer, ModelChoice{Model: "gpt-6.1-terra", Effort: "high", EscalateTo: []string{}}},
		{"codex", model.RoleTaskReviewer, ModelChoice{Model: "gpt-6.2-sol", Effort: "max"}},
		{"codex", model.RoleUIText, ModelChoice{Model: "gpt-6.1-terra", Effort: "medium"}},
		{"agy", model.RoleFixer, ModelChoice{Model: "flash", EscalateTo: []string{}}},
		{"agy", model.RolePlanReviewer, ModelChoice{Model: "pro"}},
	}
	for _, tc := range cases {
		t.Run(tc.harness+"/"+string(tc.role), func(t *testing.T) {
			setUser(t, "")
			cfg, _ := mustLoad(t, repoWith(t, "harness = \""+tc.harness+"\"\n"))
			if got := cfg.ModelFor(tc.role, nil); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("ModelFor = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestChoiceForms(t *testing.T) {
	cases := []struct {
		name string
		line string
		want ModelChoice
	}{
		{"bare string", `implementer = "opus"`, ModelChoice{Model: "opus"}},
		{"inline table", `implementer = { model = "sonnet", effort = "high", escalate_to = ["opus"] }`,
			ModelChoice{Model: "sonnet", Effort: "high", EscalateTo: []string{"opus"}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setUser(t, "[models.claude-code]\n"+tc.line+"\n")
			cfg, _ := mustLoad(t, repoWith(t, ""))
			if got := cfg.Models["claude-code"]["implementer"]; !reflect.DeepEqual(got, tc.want) {
				t.Errorf("implementer = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestLayering(t *testing.T) {
	user := setUser(t, "[models.claude-code]\nimplementer = \"sonnet\"\ntask_reviewer = \"sonnet\"\n[thresholds]\nmax_files = 5\n")
	root := repoWith(t, "[models.claude-code]\nimplementer = \"opus\"\n")
	cfg, sources := mustLoad(t, root)

	if got := cfg.Models["claude-code"]["implementer"].Model; got != "opus" {
		t.Errorf("implementer = %q, want opus (repo layer wins)", got)
	}
	if got := cfg.Models["claude-code"]["task_reviewer"].Model; got != "sonnet" {
		t.Errorf("task_reviewer = %q, want sonnet (user layer kept)", got)
	}
	if got := cfg.Models["claude-code"]["plan_reviewer"].Model; got != "opus" {
		t.Errorf("plan_reviewer = %q, want default opus kept", got)
	}
	if got := cfg.Models["claude-code"]["fixer"].Model; got != "haiku" {
		t.Errorf("fixer = %q, want default haiku kept", got)
	}
	if cfg.Thresholds.MaxFiles != 5 || cfg.Thresholds.MaxDepth != 3 {
		t.Errorf("thresholds max_files=%d max_depth=%d, want 5 and 3", cfg.Thresholds.MaxFiles, cfg.Thresholds.MaxDepth)
	}
	if s := findSource(t, sources, "claude-code", model.RoleImplementer); s.Layer != filepath.Join(root, "spindle.toml") {
		t.Errorf("implementer source = %q, want the repo file", s.Layer)
	}
	if s := findSource(t, sources, "claude-code", model.RoleTaskReviewer); s.Layer != user {
		t.Errorf("task_reviewer source = %q, want the user file %q", s.Layer, user)
	}
}

func TestUnknownKeyNamesFile(t *testing.T) {
	cases := []struct {
		name, user, want string
	}{
		{"table key", "[thresholds]\nmax_file = 2\n", "unknown key thresholds.max_file"},
		{"inline table key", "[models.claude-code]\nimplementer = { model = \"opus\", efort = \"high\" }\n",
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
		{"models table", "[models.claude-code]\nimplementr = \"opus\"\n", ""},
		{"override", "", "[[models.override]]\npaths = [\"src/**\"]\nimplementr = \"opus\"\n"},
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
	base := []string{"advisor", "sonnet", "opus"}
	cases := []struct {
		name, repo, path string
		want             ModelChoice
	}{
		{
			name: "matching path",
			repo: "[[models.override]]\npaths = [\"src/payments/**\"]\nimplementer = { model = \"sonnet\" }\n",
			path: "src/payments/a.go",
			want: ModelChoice{Model: "sonnet", EscalateTo: base},
		},
		{
			name: "other path keeps base",
			repo: "[[models.override]]\npaths = [\"src/payments/**\"]\nimplementer = { model = \"sonnet\" }\n",
			path: "src/other.go",
			want: ModelChoice{Model: "haiku", EscalateTo: base},
		},
		{
			name: "model only keeps base effort",
			repo: "harness = \"codex\"\n[[models.override]]\npaths = [\"src/**\"]\nimplementer = { model = \"gpt-6.2-sol\" }\n",
			path: "src/a.go",
			want: ModelChoice{Model: "gpt-6.2-sol", Effort: "high", EscalateTo: []string{}},
		},
		{
			name: "empty escalate_to clears base",
			repo: "[[models.override]]\npaths = [\"src/**\"]\nimplementer = { model = \"sonnet\", escalate_to = [] }\n",
			path: "src/a.go",
			want: ModelChoice{Model: "sonnet", EscalateTo: []string{}},
		},
		{
			name: "last matching override wins",
			repo: "[[models.override]]\npaths = [\"src/**\"]\nimplementer = \"sonnet\"\n" +
				"[[models.override]]\npaths = [\"src/**\"]\nimplementer = \"opus\"\n",
			path: "src/a.go",
			want: ModelChoice{Model: "opus", EscalateTo: base},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setUser(t, "")
			cfg, _ := mustLoad(t, repoWith(t, tc.repo))
			if got := cfg.ModelFor(model.RoleImplementer, []string{tc.path}); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("ModelFor = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestOverridesMergeAcrossLayers(t *testing.T) {
	setUser(t, "[[models.override]]\npaths = [\"src/**\"]\nimplementer = \"sonnet\"\n")
	cfg, _ := mustLoad(t, repoWith(t, "[[models.override]]\npaths = [\"docs/**\"]\nimplementer = \"opus\"\n"))
	if got := cfg.ModelFor(model.RoleImplementer, []string{"src/a.go"}).Model; got != "sonnet" {
		t.Errorf("user override lost: model = %q, want sonnet", got)
	}
	if got := cfg.ModelFor(model.RoleImplementer, []string{"docs/a.md"}).Model; got != "opus" {
		t.Errorf("repo override: model = %q, want opus", got)
	}
}

func TestLadder(t *testing.T) {
	cases := []struct {
		name, repo string
		role       model.Role
		want       []string
	}{
		{"advisor off drops rung", "", model.RoleImplementer, []string{"haiku", "sonnet", "opus"}},
		{"advisor on keeps rung", "[capabilities]\nadvisor = true\n", model.RoleImplementer,
			[]string{"haiku", "advisor", "sonnet", "opus"}},
		{"reviewer has no escalation", "", model.RolePlanReviewer, []string{"opus"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setUser(t, "")
			cfg, _ := mustLoad(t, repoWith(t, tc.repo))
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
		{"unknown harness table", "[models.claud-code]\nimplementer = \"opus\"\n", `unknown harness "claud-code"`},
		{"harness without table", "harness = \"nope\"\n", `harness "nope" has no models table`},
		{"override without paths", "[[models.override]]\nimplementer = \"opus\"\n", "paths required"},
		{"second override names its index", "[[models.override]]\npaths = [\"a/**\"]\nimplementer = \"opus\"\n[[models.override]]\npaths = [\"b/**\"]\ntask_reviewer = { model = \"opus\", escalate_to = [\"sonnet\"] }\n",
			"override 2: task_reviewer cannot escalate"},
		{"bad choice keeps the decoder error", "[models.claude-code]\nimplementer = 3\n", "toml:"},
		{"reviewer escalates", "[models.claude-code]\ntask_reviewer = { model = \"opus\", escalate_to = [\"sonnet\"] }\n",
			"escalate_to is only for implementer and fixer"},
		{"bad choice type", "[models.claude-code]\nimplementer = 3\n", "want a model name or { model, effort, escalate_to } table"},
		{"negative queue minutes", "[deadlines]\nqueue_minutes = -1\n", "deadlines.queue_minutes must be positive"},
		{"negative min free", "[machine]\nmin_free_mb = -5\n", "machine.min_free_mb must be positive"},
		{"cpu pressure over 100", "[machine]\nmax_cpu_pressure = 150\n", "machine.max_cpu_pressure must be in (0, 100]"},
		{"zero cpu pressure", "[machine]\nmax_cpu_pressure = 0\n", "machine.max_cpu_pressure must be in (0, 100]"},
		{"empty class glob", "[classes]\nbackend = [\"src/**\", \"\"]\n", "classes.backend: empty pattern"},
		{"empty override path", "[[models.override]]\npaths = [\"\"]\nimplementer = \"opus\"\n", "paths: empty pattern"},
		{"empty marker", "[modules]\nmarkers = [\"go.mod\", \"\"]\n", "modules.markers: empty pattern"},
		{"unknown risk tag", "[escalation.start]\nsecrity = \"opus\"\n", `escalation.start: unknown risk tag "secrity" (allowed: concurrency, process-control, security, parsing-semantics, cross-module-invariant, platform-specific, data-migration)`},
		{"rung not in implementer ladder", "[escalation.start]\nsecurity = \"gpt-6.2-sol\"\n",
			`escalation.start.security: rung "gpt-6.2-sol" is not in the implementer ladder (haiku>advisor>sonnet>opus)`},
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
	user := setUser(t, "[escalation.start]\nsecurity = \"opus\"\n")
	cfg, _ := mustLoad(t, repoWith(t, "[escalation.start]\nconcurrency = \"sonnet\"\n"))
	want := map[model.RiskTag]string{model.RiskSecurity: "opus", model.RiskConcurrency: "sonnet"}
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
	root := repoWith(t, "[escalation.start]\nsecurity = \"opus\"\nconcurrency = \"sonnet\"\n")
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
	setUser(t, "[capabilities]\nadvisor = true\n")
	cfg, _ := mustLoad(t, repoWith(t, ""))
	var buf bytes.Buffer
	writeStarts(&buf, cfg)
	if want := "start concurrency: advisor (default)\n"; !strings.HasPrefix(buf.String(), want) {
		t.Errorf("start lines = %q, want prefix %q", buf.String(), want)
	}
}

func TestMachineSystemdScopeUnsetIsNil(t *testing.T) {
	setUser(t, "")
	cfg, _ := mustLoad(t, repoWith(t, ""))
	if cfg.Machine.SystemdScope != nil {
		t.Errorf("SystemdScope = %v, want nil (probe at job start)", *cfg.Machine.SystemdScope)
	}
}

func TestMachineSystemdScopeUserLayer(t *testing.T) {
	for body, want := range map[string]bool{"true": true, "false": false} {
		setUser(t, "[machine]\nsystemd_scope = "+body+"\n")
		cfg, _ := mustLoad(t, repoWith(t, ""))
		if cfg.Machine.SystemdScope == nil || *cfg.Machine.SystemdScope != want {
			t.Errorf("systemd_scope = %s: got %v, want %v", body, cfg.Machine.SystemdScope, want)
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
	if rows[0].Role != "implementer" || rows[0].Model != "haiku" || rows[0].Source != builtinLayer {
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

func TestThresholdsPlanLimits(t *testing.T) {
	th := Thresholds{MaxDepth: 3, MaxChildren: 5, MaxLeaves: 7}
	if got, want := th.PlanLimits(), (plan.Limits{MaxDepth: 3, MaxChildren: 5, MaxLeaves: 7}); got != want {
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
