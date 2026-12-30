package config

import (
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/workspace"
)

func loadWith(t *testing.T, user, repo string) *Config {
	t.Helper()
	setUser(t, user)
	cfg, _ := mustLoad(t, repoWith(t, repo))
	return cfg
}

func loadErr(t *testing.T, user, repo string) error {
	t.Helper()
	setUser(t, user)
	_, _, err := Load(repoWith(t, repo))
	return err
}

func wantResolved(t *testing.T, cfg *Config, role model.Role, rung int, want Resolved) {
	t.Helper()
	if got := cfg.Resolve(role, nil, rung); got != want {
		t.Errorf("Resolve(%s, %d) = %+v, want %+v", role, rung, got, want)
	}
}

func TestDefaultsResolveToday(t *testing.T) {
	cfg := loadWith(t, "", "")
	if got, want := cfg.Ladder(model.RoleImplementer, nil), []string{"fast", "mid", "strong"}; !reflect.DeepEqual(got, want) {
		t.Errorf("implementer ladder = %v, want %v", got, want)
	}
	wantResolved(t, cfg, model.RoleImplementer, 0, Resolved{Tier: "fast", Model: "haiku"})
	wantResolved(t, cfg, model.RoleImplementer, 1, Resolved{Tier: "mid", Model: "sonnet"})
	wantResolved(t, cfg, model.RoleImplementer, 2, Resolved{Tier: "strong", Model: "opus"})
	wantResolved(t, cfg, model.RoleTaskReviewer, 0, Resolved{Tier: "strong", Model: "opus"})
	wantResolved(t, cfg, model.RoleImplementer, 9, Resolved{Tier: "strong", Model: "opus"})
	wantResolved(t, cfg, model.RoleController, 0, Resolved{})
	if len(cfg.Warnings) != 0 {
		t.Errorf("Warnings = %v, want none", cfg.Warnings)
	}
}

func TestCodexKeepsEffortRung(t *testing.T) {
	cfg := loadWith(t, "harness = \"codex\"\n", "")
	if got, want := cfg.Ladder(model.RoleImplementer, nil), []string{"fast", "mid", "strong"}; !reflect.DeepEqual(got, want) {
		t.Errorf("ladder = %v, want %v", got, want)
	}
	wantResolved(t, cfg, model.RoleImplementer, 2, Resolved{Tier: "strong", Model: "gpt-6.2-sol", Effort: "max"})
}

func TestAgyCollapsesMidAndStrong(t *testing.T) {
	cfg := loadWith(t, "harness = \"agy\"\n", "")
	if got, want := cfg.Ladder(model.RoleImplementer, nil), []string{"fast", "mid"}; !reflect.DeepEqual(got, want) {
		t.Errorf("ladder = %v, want %v", got, want)
	}
	wantResolved(t, cfg, model.RoleImplementer, 1, Resolved{Tier: "mid", Model: "pro"})
	if tm, ok := cfg.TierModel("mid"); !ok || tm.Model != "pro" {
		t.Errorf("TierModel(mid) = %+v, %v, want pro", tm, ok)
	}
	if _, ok := cfg.TierModel("huge"); ok {
		t.Error("TierModel(huge) ok, want false")
	}
}

func TestAdvisorRungResolvesToBase(t *testing.T) {
	cfg := loadWith(t, "[harnesses.claude-code.capabilities]\nadvisor = true\n", "")
	if got, want := cfg.Ladder(model.RoleFixer, nil), []string{"fast", "advisor", "mid", "strong"}; !reflect.DeepEqual(got, want) {
		t.Errorf("fixer ladder = %v, want %v", got, want)
	}
	wantResolved(t, cfg, model.RoleFixer, 1, Resolved{Tier: "fast", Model: "haiku", Advisor: true})
}

func TestRoleEffortOnlyOnBaseTier(t *testing.T) {
	cfg := loadWith(t, "harness = \"codex\"\n",
		"[roles]\nimplementer = { tier = \"fast\", effort = \"medium\", escalate_to = [\"strong\"] }\n")
	wantResolved(t, cfg, model.RoleImplementer, 0, Resolved{Tier: "fast", Model: "gpt-6.1-terra", Effort: "medium"})
	wantResolved(t, cfg, model.RoleImplementer, 1, Resolved{Tier: "strong", Model: "gpt-6.2-sol", Effort: "max"})
}

func TestRoleEffortOnAdvisorRung(t *testing.T) {
	cfg := loadWith(t, "[harnesses.claude-code.capabilities]\nadvisor = true\n",
		"[roles]\nimplementer = { tier = \"fast\", effort = \"low\", escalate_to = [\"advisor\", \"strong\"] }\n")
	wantResolved(t, cfg, model.RoleImplementer, 1, Resolved{Tier: "fast", Model: "haiku", Effort: "low", Advisor: true})
	wantResolved(t, cfg, model.RoleImplementer, 2, Resolved{Tier: "strong", Model: "opus"})
}

func TestAnyHarnessWithTiers(t *testing.T) {
	cfg := loadWith(t, "harness = \"opencode\"\n[harnesses.opencode.tiers]\nfast = \"small\"\nstrong = { model = \"big\", effort = \"high\" }\n", "")
	if got, want := cfg.Ladder(model.RoleImplementer, nil), []string{"fast", "mid"}; !reflect.DeepEqual(got, want) {
		t.Errorf("ladder = %v, want %v", got, want)
	}
	wantResolved(t, cfg, model.RoleImplementer, 1, Resolved{Tier: "mid", Model: "big", Effort: "high"})

	err := loadErr(t, "harness = \"opencode\"\n", "")
	if err == nil || !strings.Contains(err.Error(), `harness "opencode" has no tiers table`) {
		t.Errorf("no tiers: error = %v", err)
	}
	err = loadErr(t, "", "harness = \"codex\"\n")
	if err == nil || !strings.Contains(err.Error(), "harness: user config only") {
		t.Errorf("repo harness: error = %v", err)
	}
	err = loadErr(t, "", "[harnesses.Bad_Name.tiers]\nfast = \"x\"\n")
	if err == nil || !strings.Contains(err.Error(), `harnesses: "Bad_Name" is not a valid harness name`) {
		t.Errorf("bad harness name: error = %v", err)
	}
}

func TestStrongOverrideAndStartTier(t *testing.T) {
	cfg := loadWith(t, "", "[[roles.override]]\npaths = [\"internal/engine/**\"]\nimplementer = { tier = \"strong\" }\n"+
		"[escalation.start]\nconcurrency = \"strong\"\nsecurity = \"mid\"\n")
	engine := []string{"internal/engine/engine.go"}
	if got, want := cfg.Ladder(model.RoleImplementer, engine), []string{"strong"}; !reflect.DeepEqual(got, want) {
		t.Errorf("engine ladder = %v, want %v", got, want)
	}
	sec := []model.RiskTag{model.RiskSecurity}
	if got := cfg.StartTier(sec, engine); got != 0 {
		t.Errorf("security start on [strong] = %d, want 0", got)
	}
	for _, tc := range []struct {
		tag  model.RiskTag
		want int
	}{
		{model.RiskConcurrency, 2}, {model.RiskSecurity, 1}, {model.RiskProcessControl, 1},
	} {
		if got := cfg.StartTier([]model.RiskTag{tc.tag}, nil); got != tc.want {
			t.Errorf("%s start = %d, want %d", tc.tag, got, tc.want)
		}
	}
	if got := cfg.StartTier(nil, nil); got != 0 {
		t.Errorf("no tags start = %d, want 0", got)
	}
	both := []model.RiskTag{model.RiskSecurity, model.RiskConcurrency}
	if got := cfg.StartTier(both, nil); got != 2 {
		t.Errorf("highest over tags = %d, want 2", got)
	}
}

func TestStartTierAdvisor(t *testing.T) {
	user := "[harnesses.claude-code.capabilities]\nadvisor = true\n"
	cfg := loadWith(t, user, "[escalation.start]\nsecurity = \"advisor\"\nconcurrency = \"mid\"\n")
	if got := cfg.StartTier([]model.RiskTag{model.RiskSecurity}, nil); got != 1 {
		t.Errorf("advisor start = %d, want 1", got)
	}
	if got := cfg.StartTier([]model.RiskTag{model.RiskConcurrency}, nil); got != 2 {
		t.Errorf("mid start on [fast advisor mid strong] = %d, want 2", got)
	}
	cfg = loadWith(t, "", "[escalation.start]\nsecurity = \"advisor\"\n")
	if got := cfg.StartTier([]model.RiskTag{model.RiskSecurity}, nil); got != 1 {
		t.Errorf("advisor off the ladder = %d, want 1", got)
	}
}

func TestCapabilityOverrides(t *testing.T) {
	cfg := loadWith(t, "", "[harnesses.claude-code.capabilities]\nnested_search = false\nresume = true\n")
	if got := cfg.HarnessCaps("claude-code"); got != (HarnessCaps{Resume: true}) {
		t.Errorf("claude-code caps = %+v, want only Resume", got)
	}
	if got := cfg.HarnessCaps("agy"); got != (HarnessCaps{NestedSearch: true}) {
		t.Errorf("agy caps = %+v, want only NestedSearch", got)
	}
	if got := cfg.HarnessCaps("codex"); got != (HarnessCaps{}) {
		t.Errorf("codex caps = %+v, want none", got)
	}
	if cfg.Capabilities != cfg.HarnessCaps("claude-code") {
		t.Errorf("Capabilities = %+v, want HarnessCaps(claude-code)", cfg.Capabilities)
	}
}

func TestLegacyKeysMigrate(t *testing.T) {
	user := "[capabilities]\nadvisor = true\n[machine]\nsystemd_scope = false\n"
	repo := "[models.claude-code]\ntask_reviewer = \"sonnet\"\n" +
		"[[models.override]]\npaths = [\"src/**\"]\nimplementer = { model = \"opus\" }\n" +
		"[[models.override]]\npaths = [\"lib/**\"]\nfixer = { escalate_to = [\"opus\"] }\n" +
		"[escalation.start]\nsecurity = \"sonnet\"\n"
	cfg := loadWith(t, user, repo)

	wantResolved(t, cfg, model.RoleTaskReviewer, 0, Resolved{Tier: "mid", Model: "sonnet"})
	if got := cfg.Resolve(model.RoleImplementer, []string{"src/a.go"}, 0); got.Model != "opus" {
		t.Errorf("src/a.go implementer = %+v, want opus", got)
	}
	if got, want := cfg.Ladder(model.RoleFixer, []string{"lib/a.go"}), []string{"fast", "strong"}; !reflect.DeepEqual(got, want) {
		t.Errorf("fixer ladder on lib/a.go = %v, want %v", got, want)
	}
	if got := cfg.Escalation.Start[model.RiskSecurity]; got != "mid" {
		t.Errorf("start security = %q, want mid", got)
	}
	if !cfg.Capabilities.Advisor {
		t.Errorf("Capabilities = %+v, want Advisor", cfg.Capabilities)
	}
	if cfg.Machine.Contain != "off" {
		t.Errorf("Contain = %q, want off", cfg.Machine.Contain)
	}
	joined := strings.Join(cfg.Warnings, "\n")
	for _, want := range []string{
		"models.claude-code is deprecated; use roles",
		"models.override is deprecated; use roles.override",
		"capabilities is deprecated; use harnesses.claude-code.capabilities",
		"machine.systemd_scope is deprecated; use machine.contain",
		"escalation.start.security model name is deprecated; use a tier",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("warnings lack %q:\n%s", want, joined)
		}
	}
	if len(cfg.Warnings) != 5 {
		t.Errorf("got %d warnings, want 5:\n%s", len(cfg.Warnings), joined)
	}

	err := loadErr(t, "", "[models.claude-code]\nimplementer = \"gpt-x\"\n")
	if err == nil || !strings.Contains(err.Error(), "add it to [harnesses.claude-code.tiers] or use a tier name") {
		t.Errorf("unknown legacy model: error = %v", err)
	}
}

func TestLegacySourceRecordsItsFile(t *testing.T) {
	setUser(t, "")
	root := repoWith(t, "[models.claude-code]\ntask_reviewer = \"sonnet\"\n")
	_, sources := mustLoad(t, root)
	if s := findSource(t, sources, model.RoleTaskReviewer); s.Layer != filepath.Join(root, "spindle.toml") {
		t.Errorf("task_reviewer source = %q, want the repo file", s.Layer)
	}
}

func TestLegacyInactiveHarness(t *testing.T) {
	cfg := loadWith(t, "", "[models.claud-code]\nimplementer = \"opus\"\n")
	if len(cfg.Warnings) != 1 || !strings.Contains(cfg.Warnings[0],
		"models.claud-code is deprecated; use roles (ignored: claud-code is not the active harness)") {
		t.Errorf("Warnings = %v", cfg.Warnings)
	}
	wantResolved(t, cfg, model.RoleImplementer, 0, Resolved{Tier: "fast", Model: "haiku"})
}

func TestLegacyPrecedence(t *testing.T) {
	cases := []struct {
		name, user, repo, wantModel, wantWarn string
	}{
		{"later new key beats earlier legacy",
			"[models.claude-code]\ntask_reviewer = \"sonnet\"\n", "[roles]\ntask_reviewer = \"strong\"\n", "opus", ""},
		{"later legacy beats earlier new key",
			"[roles]\ntask_reviewer = \"strong\"\n", "[models.claude-code]\ntask_reviewer = \"sonnet\"\n", "sonnet", ""},
		{"same file: new key wins", "",
			"[models.claude-code]\ntask_reviewer = \"sonnet\"\n[roles]\ntask_reviewer = \"strong\"\n", "opus", "in the same file wins"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := loadWith(t, tc.user, tc.repo)
			if got := cfg.Resolve(model.RoleTaskReviewer, nil, 0).Model; got != tc.wantModel {
				t.Errorf("task_reviewer model = %q, want %q", got, tc.wantModel)
			}
			joined := strings.Join(cfg.Warnings, "\n")
			if tc.wantWarn == "" && strings.Contains(joined, "same file") {
				t.Errorf("unexpected same-file note: %s", joined)
			}
			if tc.wantWarn != "" && !strings.Contains(joined, tc.wantWarn) {
				t.Errorf("warnings lack %q: %s", tc.wantWarn, joined)
			}
			if len(cfg.Warnings) != 1 {
				t.Errorf("got %d warnings, want 1: %s", len(cfg.Warnings), joined)
			}
		})
	}
}

func TestLegacyCapabilitiesAndContainPrecedence(t *testing.T) {
	cfg := loadWith(t, "[machine]\ncontain = \"on\"\n[harnesses.claude-code.capabilities]\nadvisor = true\n",
		"[capabilities]\nadvisor = false\n")
	if cfg.Capabilities.Advisor {
		t.Error("later legacy capabilities.advisor = false lost")
	}
	cfg = loadWith(t, "[machine]\nsystemd_scope = false\ncontain = \"on\"\n", "")
	if cfg.Machine.Contain != "on" {
		t.Errorf("Contain = %q, want on (new key wins in one file)", cfg.Machine.Contain)
	}
	if len(cfg.Warnings) != 1 || !strings.Contains(cfg.Warnings[0], "machine.contain in the same file wins") {
		t.Errorf("Warnings = %v", cfg.Warnings)
	}
}

func TestLegacyOverrideSplice(t *testing.T) {
	// user legacy override, repo new override on the same path: repo wins.
	cfg := loadWith(t, "[[models.override]]\npaths = [\"src/**\"]\nimplementer = \"opus\"\n",
		"[[roles.override]]\npaths = [\"src/**\"]\nimplementer = \"mid\"\n")
	if got := cfg.RoleFor(model.RoleImplementer, []string{"src/a.go"}).Tier; got != "mid" {
		t.Errorf("tier = %q, want mid (repo layer later)", got)
	}
	// same file: the new override wins over the legacy one.
	cfg = loadWith(t, "", "[[roles.override]]\npaths = [\"src/**\"]\nimplementer = \"mid\"\n"+
		"[[models.override]]\npaths = [\"src/**\"]\nimplementer = \"opus\"\n")
	if got := cfg.RoleFor(model.RoleImplementer, []string{"src/a.go"}).Tier; got != "mid" {
		t.Errorf("tier = %q, want mid (new key wins in one file)", got)
	}
	// repo legacy override after a user new override: repo wins.
	cfg = loadWith(t, "[[roles.override]]\npaths = [\"src/**\"]\nimplementer = \"mid\"\n",
		"[[models.override]]\npaths = [\"src/**\"]\nimplementer = \"opus\"\n")
	if got := cfg.RoleFor(model.RoleImplementer, []string{"src/a.go"}).Tier; got != "strong" {
		t.Errorf("tier = %q, want strong (repo legacy is later)", got)
	}
}

func TestNewSections(t *testing.T) {
	setUser(t, "[[processes.shared]]\nhelper = \"crashpad\"\nusers = [\"app\"]\n")
	root := repoWith(t, "[commit]\nsubject = \"{title} [{type}]\"\ntypes = [\"build\"]\n"+
		"[classes.migrations]\nglobs = [\"db/**\"]\ntraits = [\"schema\"]\n"+
		"[classes.schema]\nglobs = [\"sql/**\"]\ntraits = []\n"+
		"[classes.notes]\nglobs = [\"notes/**\"]\n"+
		"[review]\ninstruction_files = [\"GEMINI.md\"]\n")
	cfg, _ := mustLoad(t, root)

	if got := cfg.Commit.Render("build", "s", "Add x"); got != "Add x [build]" {
		t.Errorf("Commit.Render = %q", got)
	}
	if !reflect.DeepEqual(cfg.Commit.Types, []string{"build"}) {
		t.Errorf("Commit.Types = %v", cfg.Commit.Types)
	}
	if got := cfg.Branch.Render("build", "s"); got != "build/s" {
		t.Errorf("Branch.Render = %q", got)
	}
	if got := cfg.TraitClasses("schema"); !reflect.DeepEqual(got, []string{"migrations"}) {
		t.Errorf("TraitClasses(schema) = %v, want [migrations]", got)
	}
	if got := cfg.TraitClasses("docs"); !reflect.DeepEqual(got, []string{"docs"}) {
		t.Errorf("TraitClasses(docs) = %v, want [docs]", got)
	}
	if got := cfg.TraitClasses("notes"); !reflect.DeepEqual(got, []string{"notes"}) {
		t.Errorf("TraitClasses(notes) = %v, want [notes]", got)
	}
	if !reflect.DeepEqual(cfg.Processes.Shared, []SharedHelper{{Helper: "crashpad", Users: []string{"app"}}}) {
		t.Errorf("Processes.Shared = %+v", cfg.Processes.Shared)
	}
	if !reflect.DeepEqual(cfg.Review.InstructionFiles, []string{"GEMINI.md"}) {
		t.Errorf("InstructionFiles = %v", cfg.Review.InstructionFiles)
	}
	if !reflect.DeepEqual(cfg.Classes["migrations"], []string{"db/**"}) {
		t.Errorf("classes.migrations = %v", cfg.Classes["migrations"])
	}

	// A later list-form class drops the earlier table's traits.
	writeFile(t, filepath.Join(root, workspace.Dir, "spindle.toml"), "[classes]\nmigrations = [\"db/**\"]\n")
	cfg, _ = mustLoad(t, root)
	if got := cfg.TraitClasses("schema"); len(got) != 0 {
		t.Errorf("after list form: TraitClasses(schema) = %v, want none", got)
	}
	if got := cfg.TraitClasses("migrations"); !reflect.DeepEqual(got, []string{"migrations"}) {
		t.Errorf("after list form: TraitClasses(migrations) = %v", got)
	}

	def := Defaults()
	if def.Machine.Contain != "auto" || len(def.Processes.Shared) != 1 || def.Processes.Shared[0].Helper != "chrome_crashpad_handler" {
		t.Errorf("Defaults: Contain %q, Shared %+v", def.Machine.Contain, def.Processes.Shared)
	}
	if def.Commit.Subject != "{type}: {title}" || def.Branch.Name != "{type}/{slug}" {
		t.Errorf("Defaults templates: %q, %q", def.Commit.Subject, def.Branch.Name)
	}
	if got := def.Review.InstructionFiles; !reflect.DeepEqual(got, []string{"AGENTS.md", "CLAUDE.md"}) {
		t.Errorf("Defaults instruction files = %v", got)
	}
	if got := def.Commands.ShellArgv("linux"); !reflect.DeepEqual(got, []string{"sh", "-c"}) {
		t.Errorf("Defaults shell = %v", got)
	}
}

func TestNewSectionsRejected(t *testing.T) {
	cases := []struct {
		name, user, repo, want string
	}{
		{"repo processes.shared", "", "[[processes.shared]]\nhelper = \"x\"\nusers = [\"y\"]\n", "processes: user config only"},
		{"repo contain", "", "[machine]\ncontain = \"on\"\n", "machine.contain: user config only"},
		{"bad contain", "[machine]\ncontain = \"maybe\"\n", "", `machine.contain must be auto, on or off, got "maybe"`},
		{"bad subject", "", "[commit]\nsubject = \"{type}\"\n", "commit.subject: template needs {title}"},
		{"unknown subject placeholder", "", "[commit]\nsubject = \"{title} {nope}\"\n", "commit.subject: unknown placeholder {nope}"},
		{"bad branch name", "", "[branch]\nname = \"{type}\"\n", "branch.name: template needs {slug}"},
		{"empty shell word", "", "[commands]\nshell = [\"sh\", \"\"]\n", "commands.shell: empty word"},
		{"bad instruction file", "", "[review]\ninstruction_files = [\"a/b.md\"]\n", "review.instruction_files"},
		{"bad trait", "", "[classes.x]\nglobs = [\"x/**\"]\ntraits = [\"loud\"]\n", `classes.x: unknown trait "loud"`},
		{"bad shared helper", "[[processes.shared]]\nhelper = \"a/b\"\nusers = [\"y\"]\n", "", "processes.shared[0]: helper must be an executable base name"},
		{"empty tiers", "", "[harnesses.claude-code.tiers]\n", "harnesses.claude-code.tiers: no tier is mapped"},
		{"bad tier name", "", "[harnesses.claude-code.tiers]\nhuge = \"x\"\n", `harnesses.claude-code.tiers: "huge" is not one of fast, mid, strong`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := loadErr(t, tc.user, tc.repo)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error = %v, want it to contain %q", err, tc.want)
			}
		})
	}
}

func TestTraitClassesHandBuilt(t *testing.T) {
	c := &Config{}
	if got := c.TraitClasses("docs"); !reflect.DeepEqual(got, []string{"docs"}) {
		t.Errorf("empty config: TraitClasses(docs) = %v, want [docs]", got)
	}
	c.Traits = map[string][]string{"b": {"schema"}, "a": {"schema", "docs"}}
	if got := c.TraitClasses("schema"); !reflect.DeepEqual(got, []string{"a", "b", "schema"}) {
		t.Errorf("TraitClasses(schema) = %v, want sorted [a b schema] (no entry of its own)", got)
	}
}
