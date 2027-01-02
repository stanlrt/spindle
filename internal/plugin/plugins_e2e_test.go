package plugin_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/gate"
	"github.com/stanlrt/spindle/internal/plugin"
	"github.com/stanlrt/spindle/internal/task"
	"github.com/stanlrt/spindle/internal/trunk"
)

func repoPluginsDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.Abs(filepath.Join("..", "..", "plugins"))
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func makeSyntheticGoRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	files := map[string]string{
		"go.mod": "module example.com/synth\n\ngo 1.22\n",
		"pkg/core/core.go": `package core

func Value() int { return 42 }
`,
		"pkg/svc/svc.go": `package svc

import "example.com/synth/pkg/core"

func Double() int { return core.Value() * 2 }
`,
		"pkg/unrelated/other.go": `package unrelated

func Hello() string { return "hi" }
`,
	}
	for rel, content := range files {
		full := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestFirstPartyPluginsDiscoveryAndEndToEnd(t *testing.T) {
	ctx := context.Background()
	plugins, problems, err := plugin.Discover(repoPluginsDir(t))
	if err != nil {
		t.Fatalf("Discover(plugins) error: %v", err)
	}
	if len(problems) > 0 {
		t.Fatalf("Discover(plugins) problems: %v", problems)
	}
	if len(plugins) != 5 {
		t.Fatalf("got %d first-party plugins, want 5", len(plugins))
	}
	var names []string
	byName := make(map[string]plugin.Plugin, len(plugins))
	for _, p := range plugins {
		names = append(names, p.Manifest.Name)
		byName[p.Manifest.Name] = p
	}
	wantNames := []string{"agent-skills", "ci-design", "frontend", "tui-ux", "ux"}
	if !slices.Equal(names, wantNames) {
		t.Fatalf("got plugins %v; want %v", names, wantNames)
	}
	if !slices.Equal(byName["frontend"].Manifest.Requires, []string{"browser"}) {
		t.Fatalf("frontend requires = %v, want [browser]", byName["frontend"].Manifest.Requires)
	}
	if !slices.Equal(byName["ux"].Manifest.Requires, []string{"browser"}) {
		t.Fatalf("ux requires = %v, want [browser]", byName["ux"].Manifest.Requires)
	}
	if len(byName["tui-ux"].Manifest.Requires) != 0 {
		t.Fatalf("tui-ux requires = %v, want empty", byName["tui-ux"].Manifest.Requires)
	}
	if len(byName["agent-skills"].Manifest.Requires) != 0 {
		t.Fatalf("agent-skills requires = %v, want empty", byName["agent-skills"].Manifest.Requires)
	}

	runner := plugin.Runner{}
	synthRepo := makeSyntheticGoRepo(t)

	t.Run("ci-design affected targets and fallback", func(t *testing.T) {
		res := runner.Affected(ctx, plugins, plugin.AffectedRequest{
			RepoRoot:     synthRepo,
			ChangedPaths: []string{"pkg/core/core.go"},
		})
		if res.FullFallback {
			t.Fatalf("unexpected FullFallback: reasons=%v warnings=%v", res.Reasons, res.Warnings)
		}
		if len(res.Warnings) != 0 {
			t.Fatalf("unexpected warnings: %v", res.Warnings)
		}
		wantTargets := []string{"./pkg/core", "./pkg/svc"}
		if !slices.Equal(res.Targets, wantTargets) {
			t.Fatalf("Targets = %v, want %v", res.Targets, wantTargets)
		}
		if len(res.Commands) != 1 || res.Commands[0] != "go test ./pkg/core ./pkg/svc" {
			t.Fatalf("Commands = %v, want [go test ./pkg/core ./pkg/svc]", res.Commands)
		}

		// Changing go.mod, nested sub/go.mod, or go.work forces full fallback cleanly.
		for _, manifest := range []string{"go.mod", "sub/go.mod", "go.work"} {
			modRes := runner.Affected(ctx, plugins, plugin.AffectedRequest{
				RepoRoot:     synthRepo,
				ChangedPaths: []string{manifest},
			})
			if !modRes.FullFallback {
				t.Fatalf("expected FullFallback when %s changes, got %+v", manifest, modRes)
			}
		}

		// Unclean repo-relative path normalizes cleanly without false fallback.
		normRes := runner.Affected(ctx, plugins, plugin.AffectedRequest{
			RepoRoot:     synthRepo,
			ChangedPaths: []string{"pkg/./core/core.go"},
		})
		if normRes.FullFallback || !slices.Equal(normRes.Targets, wantTargets) {
			t.Fatalf("expected normalized pkg/./core/core.go -> %v, got %+v", wantTargets, normRes)
		}

		// Hidden-dir path (.pkg/core/core.go) must not have leading dot stripped into pkg/core/core.go.
		hiddenRes := runner.Affected(ctx, plugins, plugin.AffectedRequest{
			RepoRoot:     synthRepo,
			ChangedPaths: []string{".pkg/core/core.go"},
		})
		if !hiddenRes.FullFallback {
			t.Fatalf("expected FullFallback for hidden-dir .pkg/core/core.go, got %+v", hiddenRes)
		}

		// Changing a file in a broken repo cleanly falls back to full.
		brokenRepo := t.TempDir()
		if err := os.WriteFile(filepath.Join(brokenRepo, "go.mod"), []byte("not valid go.mod\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		brokenRes := runner.Affected(ctx, plugins, plugin.AffectedRequest{
			RepoRoot:     brokenRepo,
			ChangedPaths: []string{"main.go"},
		})
		if !brokenRes.FullFallback {
			t.Fatalf("expected FullFallback on broken Go repo, got %+v", brokenRes)
		}
	})

	t.Run("ci-design fast-tier DAG task proposal", func(t *testing.T) {
		repoFiles := []string{"go.mod", "pkg/core/core.go"}

		// Slow full (> 60s) without edited or affected -> proposes valid DAG task.
		slowRes, err := runner.ProposeFastTiers(ctx, plugins, repoFiles, plugin.FastTierRequest{
			RepoRoot:            synthRepo,
			FullDurationSeconds: 95,
			HasEditedTier:       false,
			HasAffectedTier:     false,
		})
		if err != nil {
			t.Fatalf("ProposeFastTiers(slow) error: %v", err)
		}
		if len(slowRes.Warnings) > 0 {
			t.Fatalf("unexpected warnings: %v", slowRes.Warnings)
		}
		if len(slowRes.Proposals) != 1 {
			t.Fatalf("got %d proposals, want 1", len(slowRes.Proposals))
		}
		pt := slowRes.Proposals[0].Task

		// Cross-check proposed task against internal/task.Parse!
		taskTOML := pt.RenderTaskTOML()
		_, taskProblems := task.Parse(task.Folder{
			Dir:     "docs/spindle/tasks/" + pt.ID,
			TOML:    []byte(taskTOML),
			HasSpec: true,
			Spec:    []byte(pt.Spec),
		})
		if len(taskProblems) > 0 {
			t.Fatalf("internal/task.Parse rejected proposed task:\n%s\nproblems: %v", taskTOML, taskProblems)
		}

		// Cross-check any proposed gate template against internal/gate.Parse and ensure blocks = "proposed"!
		for _, tpl := range pt.GateTemplates {
			files := []trunk.File{
				{Path: gate.Dir + "/" + tpl.Name + "/gate.toml", Data: []byte(tpl.GateTOML)},
			}
			for _, pl := range tpl.Plants {
				if pl.Patch != "" {
					files = append(files, trunk.File{
						Path: gate.Dir + "/" + tpl.Name + "/plants/" + pl.Name + ".patch",
						Data: []byte(pl.Patch),
					})
				}
				for _, f := range pl.Files {
					files = append(files, trunk.File{
						Path: gate.Dir + "/" + tpl.Name + "/plants/" + pl.Name + "/" + f.Path,
						Data: []byte(f.Data),
						Exec: f.Exec,
					})
				}
			}
			parsedGate, gateProblems := gate.Parse(gate.Folder{Name: tpl.Name, Files: files})
			if len(gateProblems) > 0 {
				t.Fatalf("internal/gate.Parse rejected proposed gate template %q: %v", tpl.Name, gateProblems)
			}
			if parsedGate.Blocks != gate.Proposed {
				t.Fatalf("proposed gate %q has blocks=%q, want %q", tpl.Name, parsedGate.Blocks, gate.Proposed)
			}
		}

		// Fast full (<= 60s) -> proposes none.
		fastRes, err := runner.ProposeFastTiers(ctx, plugins, repoFiles, plugin.FastTierRequest{
			RepoRoot:            synthRepo,
			FullDurationSeconds: 45,
		})
		if err != nil {
			t.Fatalf("ProposeFastTiers(fast) error: %v", err)
		}
		if len(fastRes.Proposals) != 0 {
			t.Fatalf("expected 0 proposals for fast full suite, got %d", len(fastRes.Proposals))
		}

		// Slow full with edited tier configured -> proposes none.
		editedRes, err := runner.ProposeFastTiers(ctx, plugins, repoFiles, plugin.FastTierRequest{
			RepoRoot:            synthRepo,
			FullDurationSeconds: 120,
			HasEditedTier:       true,
		})
		if err != nil {
			t.Fatalf("ProposeFastTiers(edited) error: %v", err)
		}
		if len(editedRes.Proposals) != 0 {
			t.Fatalf("expected 0 proposals when edited tier exists, got %d", len(editedRes.Proposals))
		}

		// Slow full with affected tier configured -> proposes none.
		affectedRes, err := runner.ProposeFastTiers(ctx, plugins, repoFiles, plugin.FastTierRequest{
			RepoRoot:            synthRepo,
			FullDurationSeconds: 120,
			HasAffectedTier:     true,
		})
		if err != nil {
			t.Fatalf("ProposeFastTiers(affected) error: %v", err)
		}
		if len(affectedRes.Proposals) != 0 {
			t.Fatalf("expected 0 proposals when affected tier exists, got %d", len(affectedRes.Proposals))
		}
	})

	t.Run("ci-design enrich emits CI snippet matching landing gates and templates", func(t *testing.T) {
		res, err := runner.Enrich(ctx, plugins, plugin.EnrichRequest{
			RepoRoot:     synthRepo,
			ChangedPaths: []string{"pkg/core/core.go"},
			GateRuntime: &plugin.GateRuntimeInfo{
				FullDurationSeconds: 90,
				ThresholdSeconds:    60,
				ConfiguredGates:     []string{"go-vet", "unit-tests\ninjected: true"},
			},
		})
		if err != nil {
			t.Fatalf("Enrich(ci-design) error: %v", err)
		}
		if len(res.Warnings) > 0 {
			t.Fatalf("unexpected warnings: %v", res.Warnings)
		}
		if !slices.Equal(res.Invoked, []string{"ci-design"}) {
			t.Fatalf("Invoked = %v, want [ci-design] (ux must not activate on Go files)", res.Invoked)
		}
		if len(res.CISnippets) != 1 || !strings.Contains(res.CISnippets[0].Snippet.Content, "spindle gate run --tier full") {
			t.Fatalf("expected CI snippet running landing gates, got %+v", res.CISnippets)
		}
		if strings.Contains(res.CISnippets[0].Snippet.Content, "\ninjected: true") {
			t.Fatalf("CI snippet did not sanitize newline in configured_gates:\n%s", res.CISnippets[0].Snippet.Content)
		}
		if len(res.GateTemplates) != 1 {
			t.Fatalf("expected 1 gate template, got %d", len(res.GateTemplates))
		}
		// Prove the emitted gate template on a fresh synthetic Go repo by parsing
		// gate.toml and executing the declared cmd: clean tree must pass, planted
		// tree must fail.
		realProver := plugin.TemplateProverFunc(func(ctx context.Context, tpl plugin.GateTemplate) (plugin.ProofResult, error) {
			folderFiles := []trunk.File{
				{Path: gate.Dir + "/" + tpl.Name + "/gate.toml", Data: []byte(tpl.GateTOML)},
			}
			for _, pl := range tpl.Plants {
				for _, f := range pl.Files {
					folderFiles = append(folderFiles, trunk.File{
						Path: gate.Dir + "/" + tpl.Name + "/plants/" + pl.Name + "/" + f.Path,
						Data: []byte(f.Data),
						Exec: f.Exec,
					})
				}
			}
			parsedGate, gProblems := gate.Parse(gate.Folder{Name: tpl.Name, Files: folderFiles})
			if len(gProblems) > 0 {
				return plugin.ProofResult{Proven: false, Faults: []string{"gate.Parse failed"}}, nil
			}
			cleanRepo := makeSyntheticGoRepo(t)
			cleanCmd := exec.CommandContext(ctx, "sh", "-c", parsedGate.Cmd)
			cleanCmd.Dir = cleanRepo
			if out, err := cleanCmd.CombinedOutput(); err != nil {
				return plugin.ProofResult{Proven: false, Faults: []string{"clean repo failed: " + string(out)}}, nil
			}
			for _, pl := range tpl.Plants {
				plantedRepo := makeSyntheticGoRepo(t)
				for _, f := range pl.Files {
					if f.Path == "run" && f.Exec {
						runPath := filepath.Join(t.TempDir(), "run")
						if err := os.WriteFile(runPath, []byte(f.Data), 0o755); err != nil {
							return plugin.ProofResult{}, err
						}
						plantCmd := exec.CommandContext(ctx, runPath)
						plantCmd.Dir = plantedRepo
						if out, err := plantCmd.CombinedOutput(); err != nil {
							return plugin.ProofResult{Proven: false, Faults: []string{"plant failed to run: " + string(out)}}, nil
						}
					}
				}
				checkCmd := exec.CommandContext(ctx, "sh", "-c", parsedGate.Cmd)
				checkCmd.Dir = plantedRepo
				if err := checkCmd.Run(); err == nil {
					return plugin.ProofResult{Proven: false, Faults: []string{"plant " + pl.Name + " did not fail gate"}}, nil
				}
			}
			return plugin.ProofResult{Proven: true}, nil
		})
		if err := plugin.VerifyTemplate(ctx, res.GateTemplates[0].Template, realProver); err != nil {
			t.Fatalf("real VerifyTemplate failed for ci-design go-vet template: %v", err)
		}
		if len(res.Skills) != 4 {
			t.Fatalf("expected 4 skills (ci-design, metric-validity, debugging, test-first), got %+v", res.Skills)
		}
		var skillNames []string
		for _, sk := range res.Skills {
			skillNames = append(skillNames, sk.Skill.Name)
		}
		for _, want := range []string{"ci-design", "metric-validity", "debugging", "test-first"} {
			if !slices.Contains(skillNames, want) {
				t.Errorf("ci-design skills %v missing %q", skillNames, want)
			}
		}
		if len(res.ProposedTasks) != 1 || res.ProposedTasks[0].Task.ID != "add-fast-gate-tiers" {
			t.Fatalf("expected fast-tier proposed task from enrich, got %+v", res.ProposedTasks)
		}
	})

	t.Run("ux and frontend plugins activate on UI paths and consume browser capability", func(t *testing.T) {
		// Go path: neither UX nor frontend runs.
		goRes, err := runner.Enrich(ctx, plugins, plugin.EnrichRequest{
			RepoRoot:     synthRepo,
			ChangedPaths: []string{"pkg/core/core.go"},
			Capabilities: map[string]string{"browser": "chrome-devtools-axi"},
		})
		if err != nil {
			t.Fatalf("Enrich(go) error: %v", err)
		}
		if slices.Contains(goRes.Invoked, "ux") || slices.Contains(goRes.Invoked, "frontend") {
			t.Fatalf("UI plugins should not activate for Go paths: invoked=%v", goRes.Invoked)
		}

		// UI path: both frontend and ux run, ci-design does not.
		uiRes, err := runner.Enrich(ctx, plugins, plugin.EnrichRequest{
			RepoRoot:     synthRepo,
			ChangedPaths: []string{"web/components/Dialog.tsx", "web/styles/dialog.css"},
			Capabilities: map[string]string{
				"browser":   "chrome-devtools-axi",
				"unrelated": "should-not-leak",
			},
		})
		if err != nil {
			t.Fatalf("Enrich(ui) error: %v", err)
		}
		if len(uiRes.Warnings) > 0 {
			t.Fatalf("unexpected warnings: %v", uiRes.Warnings)
		}
		if !slices.Equal(uiRes.Invoked, []string{"frontend", "ux"}) {
			t.Fatalf("Invoked = %v, want [frontend ux]", uiRes.Invoked)
		}

		var (
			uxSections, feSections   []plugin.SpecSection
			uxQuestions, feQuestions []plugin.ReviewQuestion
			uxSkills, feSkills       []string
		)
		for _, s := range uiRes.SpecSections {
			if s.Plugin == "ux" {
				uxSections = append(uxSections, s.Section)
			} else if s.Plugin == "frontend" {
				feSections = append(feSections, s.Section)
			}
		}
		for _, q := range uiRes.ReviewQuestions {
			if q.Plugin == "ux" {
				uxQuestions = append(uxQuestions, q.Question)
			} else if q.Plugin == "frontend" {
				feQuestions = append(feQuestions, q.Question)
			}
		}
		for _, sk := range uiRes.Skills {
			if sk.Plugin == "ux" {
				uxSkills = append(uxSkills, sk.Skill.Name)
			} else if sk.Plugin == "frontend" {
				feSkills = append(feSkills, sk.Skill.Name)
			}
		}

		if len(uxSections) < 3 || len(uxQuestions) < 3 || len(uxSkills) != 2 {
			t.Fatalf("unexpected ux enrich outputs: sections=%d questions=%d skills=%v", len(uxSections), len(uxQuestions), uxSkills)
		}
		for _, want := range []string{"ux-review", "userflow-spec"} {
			if !slices.Contains(uxSkills, want) {
				t.Errorf("ux skills %v missing %q", uxSkills, want)
			}
		}
		if slices.Contains(uxSkills, "ui-brainstorming") {
			t.Errorf("ux enrich skills %v should not emit brainstorming-only skill ui-brainstorming", uxSkills)
		}
		// Verify ux manifest declares ui-brainstorming strictly for brainstorming (not building/reviewing).
		uxManifest := byName["ux"].Manifest
		var uxBrainNames, uxBuildNames, uxRevNames []string
		for _, sk := range uxManifest.SkillsForStage(plugin.StageBrainstorming) {
			uxBrainNames = append(uxBrainNames, sk.Name)
		}
		for _, sk := range uxManifest.SkillsForStage(plugin.StageBuilding) {
			uxBuildNames = append(uxBuildNames, sk.Name)
		}
		for _, sk := range uxManifest.SkillsForStage(plugin.StageReviewing) {
			uxRevNames = append(uxRevNames, sk.Name)
		}
		if !slices.Contains(uxBrainNames, "ui-brainstorming") || !slices.Contains(uxBrainNames, "userflow-spec") {
			t.Errorf("ux brainstorming skills = %v, want ui-brainstorming and userflow-spec", uxBrainNames)
		}
		if slices.Contains(uxBuildNames, "ui-brainstorming") {
			t.Errorf("ux building skills = %v, must not contain ui-brainstorming", uxBuildNames)
		}
		if slices.Contains(uxRevNames, "ui-brainstorming") || !slices.Contains(uxRevNames, "ux-review") || !slices.Contains(uxRevNames, "userflow-spec") {
			t.Errorf("ux reviewing skills = %v, want ux-review and userflow-spec without ui-brainstorming", uxRevNames)
		}
		hasMockupSection := false
		for _, sec := range uxSections {
			if strings.Contains(sec.Heading, "Visual Mockups") && strings.Contains(sec.Body, "docs/spindle/.../mocks/") {
				hasMockupSection = true
				if strings.Contains(strings.ToLower(sec.Body), "never edit product code") || strings.Contains(strings.ToLower(sec.Body), "without editing product code") {
					t.Errorf("ux Visual Mockups spec section should be builder-appropriate, got: %s", sec.Body)
				}
			}
		}
		if !hasMockupSection {
			t.Errorf("ux spec sections missing Visual Mockups section: %+v", uxSections)
		}
		var uxAllQ strings.Builder
		for _, q := range uxQuestions {
			uxAllQ.WriteString(strings.ToLower(q.Question))
			uxAllQ.WriteByte(' ')
			if !slices.Contains(q.Capabilities, "browser") {
				t.Errorf("ux review question missing browser capability tag: %+v", q)
			}
			if !strings.Contains(q.Question, "chrome-devtools-axi") {
				t.Errorf("ux review question did not receive bound browser capability tool: %s", q.Question)
			}
		}
		for _, topic := range []string{"userflow", "gestalt", "keyboard", "empty", "overflow"} {
			if !strings.Contains(uxAllQ.String(), topic) {
				t.Errorf("ux review questions missing topic %q: %s", topic, uxAllQ.String())
			}
		}
		if !strings.Contains(strings.ToLower(uxSections[0].Body), "responsive") {
			t.Errorf("ux spec section missing responsive guidance")
		}

		if len(feSections) < 2 || len(feQuestions) < 3 || len(feSkills) != 2 {
			t.Fatalf("unexpected frontend enrich outputs: sections=%d questions=%d skills=%v", len(feSections), len(feQuestions), feSkills)
		}
		for _, want := range []string{"frontend-browser-verify", "frontend-review"} {
			if !slices.Contains(feSkills, want) {
				t.Errorf("frontend skills %v missing %q", feSkills, want)
			}
		}
		if !slices.Contains(feQuestions[0].Capabilities, "browser") {
			t.Errorf("frontend browser question missing browser capability tag: %+v", feQuestions[0])
		}
		if !strings.Contains(feQuestions[0].Question, "chrome-devtools-axi") {
			t.Errorf("frontend browser question did not receive bound browser tool: %s", feQuestions[0].Question)
		}
		var feAllQ strings.Builder
		for _, q := range feQuestions {
			feAllQ.WriteString(strings.ToLower(q.Question))
			feAllQ.WriteByte(' ')
		}
		for _, topic := range []string{"console", "compile-time", "enclosing"} {
			if !strings.Contains(feAllQ.String(), topic) {
				t.Errorf("frontend review questions missing topic %q: %s", topic, feAllQ.String())
			}
		}

		// Raw Runner.Enrich passing malicious browser capability values (newlines,
		// backticks, C1 control chars, line separators, and > 120 chars) must be
		// cleanly sanitized by both ux and frontend without breaking validation.
		malicious := "tool`rm -rf`\nline2\u0085c1\u009bcsi\u2028sep " + strings.Repeat("a", 150)
		sanRes, err := runner.Enrich(ctx, plugins, plugin.EnrichRequest{
			RepoRoot:     synthRepo,
			ChangedPaths: []string{"web/components/Dialog.tsx"},
			Capabilities: map[string]string{"browser": malicious},
		})
		if err != nil {
			t.Fatalf("Enrich(malicious browser cap) error: %v", err)
		}
		if len(sanRes.Warnings) > 0 {
			t.Fatalf("malicious capability caused plugin warnings: %v", sanRes.Warnings)
		}
		if !slices.Equal(sanRes.Invoked, []string{"frontend", "ux"}) {
			t.Fatalf("Invoked = %v, want [frontend ux]", sanRes.Invoked)
		}
		for _, q := range sanRes.ReviewQuestions {
			if strings.ContainsAny(q.Question.Question, "\n\r\u0085\u009b\u2028\u2029") {
				t.Errorf("plugin %s question retained control chars: %q", q.Plugin, q.Question.Question)
			}
			// Any backtick-delimited tool name must be sanitized and <= 120 chars.
			if idx := strings.IndexByte(q.Question.Question, '`'); idx >= 0 {
				rest := q.Question.Question[idx+1:]
				end := strings.IndexByte(rest, '`')
				if end < 0 {
					t.Errorf("plugin %s question has unbalanced backtick: %q", q.Plugin, q.Question.Question)
				} else if end > 120 {
					t.Errorf("plugin %s sanitized capability length = %d, want <= 120", q.Plugin, end)
				}
			}
		}

		// Capability containing only backticks and control chars falls back cleanly.
		emptyRes, err := runner.Enrich(ctx, plugins, plugin.EnrichRequest{
			RepoRoot:     synthRepo,
			ChangedPaths: []string{"web/components/Dialog.tsx"},
			Capabilities: map[string]string{"browser": "```\n\u0085\u009b```"},
		})
		if err != nil {
			t.Fatalf("Enrich(empty sanitized cap) error: %v", err)
		}
		if len(emptyRes.Warnings) > 0 {
			t.Fatalf("empty sanitized capability caused warnings: %v", emptyRes.Warnings)
		}
		for _, q := range emptyRes.ReviewQuestions {
			if slices.Contains(q.Question.Capabilities, "browser") && !strings.Contains(q.Question.Question, "the configured browser capability tool") {
				t.Errorf("plugin %s did not fall back to default browser phrase: %q", q.Plugin, q.Question.Question)
			}
		}
	})

	t.Run("ux admit hook enforces mockups or explicit decline only on UI paths", func(t *testing.T) {
		// Non-UI path: ux admit does NOT run.
		goAdmit, err := runner.Admit(ctx, plugins, []string{"pkg/core/core.go"}, plugin.AdmitRequest{
			RepoRoot:     synthRepo,
			TaskID:       "core-fix",
			Title:        "Fix core",
			Touches:      []string{"pkg/core/core.go"},
			SpecMarkdown: "# Fix core\n\n## Decisions\n\n- Keep signature.\n",
		})
		if err != nil {
			t.Fatalf("Admit(go) error: %v", err)
		}
		if len(goAdmit.Invoked) != 0 || len(goAdmit.Problems) != 0 || len(goAdmit.Faults) != 0 {
			t.Fatalf("ux admit must not run for Go paths: %+v", goAdmit)
		}

		// UI path without mockup ref or decline: ux admit returns a problem.
		missingMock, err := runner.Admit(ctx, plugins, []string{"web/components/Dialog.tsx"}, plugin.AdmitRequest{
			RepoRoot:     synthRepo,
			TaskID:       "dialog-ui",
			Title:        "Build dialog",
			Touches:      []string{"web/components/Dialog.tsx"},
			SpecMarkdown: "# Build dialog\n\n## Decisions\n\n- Use modal overlay.\n",
		})
		if err != nil {
			t.Fatalf("Admit(missing mockup) error: %v", err)
		}
		if !slices.Equal(missingMock.Invoked, []string{"ux"}) || len(missingMock.Faults) != 0 {
			t.Fatalf("unexpected invoke/faults: %+v", missingMock)
		}
		if len(missingMock.Problems) != 1 || missingMock.Problems[0].Plugin != "ux" || !strings.Contains(missingMock.Problems[0].Message, "mockups") {
			t.Fatalf("expected ux mockup problem, got %+v", missingMock.Problems)
		}

		// Generic index.html, test mocks/api.ts, and file:// URLs must NOT false-pass ux admit.
		for _, tc := range []struct {
			name string
			spec string
		}{
			{"generic index.html", "# Update shell\n\nEdit `web/index.html`.\n\n## Decisions\n\n- Keep title.\n"},
			{"test mocks dir", "# Update dialog\n\nStub API in `src/test/mocks/api.ts`.\n\n## Decisions\n\n- Keep stub.\n"},
			{"file url", "# Update dialog\n\nSee file:///tmp/mock.html.\n\n## Decisions\n\n- Keep layout.\n"},
		} {
			res, err := runner.Admit(ctx, plugins, []string{"web/components/Dialog.tsx"}, plugin.AdmitRequest{
				RepoRoot:     synthRepo,
				TaskID:       "dialog-ui",
				Title:        "Build dialog",
				Touches:      []string{"web/components/Dialog.tsx"},
				SpecMarkdown: tc.spec,
			})
			if err != nil {
				t.Fatalf("Admit(%s) error: %v", tc.name, err)
			}
			if len(res.Problems) != 1 || res.Problems[0].Plugin != "ux" {
				t.Errorf("%s: expected ux admit problem, got %+v", tc.name, res.Problems)
			}
		}

		// UI path with mockup reference passes.
		withMock, err := runner.Admit(ctx, plugins, []string{"web/components/Dialog.tsx"}, plugin.AdmitRequest{
			RepoRoot:     synthRepo,
			TaskID:       "dialog-ui",
			Title:        "Build dialog",
			Touches:      []string{"web/components/Dialog.tsx"},
			SpecMarkdown: "# Build dialog\n\nApproved mockup: `docs/spindle/dialog-ui/mocks/dialog.html`.\n\n## Decisions\n\n- Match mockup.\n",
		})
		if err != nil {
			t.Fatalf("Admit(with mockup) error: %v", err)
		}
		if !slices.Equal(withMock.Invoked, []string{"ux"}) || len(withMock.Problems) != 0 || len(withMock.Faults) != 0 {
			t.Fatalf("expected clean admit with mockup, got %+v", withMock)
		}

		// UI path with explicit "mockups declined" in ## Decisions passes.
		withDecline, err := runner.Admit(ctx, plugins, []string{"web/components/Dialog.tsx"}, plugin.AdmitRequest{
			RepoRoot:     synthRepo,
			TaskID:       "dialog-copy",
			Title:        "Update copy",
			Touches:      []string{"web/components/Dialog.tsx"},
			SpecMarkdown: "# Update copy\n\n## Decisions\n\n- Mockups declined: copy-only label adjustment.\n",
		})
		if err != nil {
			t.Fatalf("Admit(with decline) error: %v", err)
		}
		if !slices.Equal(withDecline.Invoked, []string{"ux"}) || len(withDecline.Problems) != 0 || len(withDecline.Faults) != 0 {
			t.Fatalf("expected clean admit with decline, got %+v", withDecline)
		}
	})
}

func TestCorePurityNoHardcodedStacksOrVendors(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	forbidden := []string{
		"github-actions", "gitlab", "circleci", "jenkins",
		"golang", "cargo", "pytest", "jest", "vitest", "eslint", "webpack", "npm", "pnpm", "yarn", "pip",
		"react", "svelte", "vue", "typescript", "javascript", "python",
		"claude", "codex", "gemini", "openai", "anthropic",
	}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		raw, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		lower := strings.ToLower(string(raw))
		for _, term := range forbidden {
			if strings.Contains(lower, term) {
				t.Errorf("core file %s contains stack/vendor/model term %q", name, term)
			}
		}
	}
}
