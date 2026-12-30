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
	if len(plugins) != 2 {
		t.Fatalf("got %d first-party plugins, want 2", len(plugins))
	}
	if plugins[0].Manifest.Name != "ci-design" || plugins[1].Manifest.Name != "ux" {
		t.Fatalf("got plugins %q, %q; want ci-design, ux", plugins[0].Manifest.Name, plugins[1].Manifest.Name)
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
		if len(res.Skills) != 3 {
			t.Fatalf("expected 3 skills (ci-design, debugging, test-first), got %+v", res.Skills)
		}
		if len(res.ProposedTasks) != 1 || res.ProposedTasks[0].Task.ID != "add-fast-gate-tiers" {
			t.Fatalf("expected fast-tier proposed task from enrich, got %+v", res.ProposedTasks)
		}
	})

	t.Run("ux plugin activates only on matching UI paths", func(t *testing.T) {
		// Go path: UX must not run.
		goRes, err := runner.Enrich(ctx, plugins, plugin.EnrichRequest{
			RepoRoot:     synthRepo,
			ChangedPaths: []string{"pkg/core/core.go"},
		})
		if err != nil {
			t.Fatalf("Enrich(go) error: %v", err)
		}
		if slices.Contains(goRes.Invoked, "ux") {
			t.Fatalf("ux plugin should not activate for Go paths: invoked=%v", goRes.Invoked)
		}

		// UI path: UX runs, ci-design does not.
		uiRes, err := runner.Enrich(ctx, plugins, plugin.EnrichRequest{
			RepoRoot:     synthRepo,
			ChangedPaths: []string{"web/components/Dialog.tsx", "web/styles/dialog.css"},
		})
		if err != nil {
			t.Fatalf("Enrich(ui) error: %v", err)
		}
		if len(uiRes.Warnings) > 0 {
			t.Fatalf("unexpected warnings: %v", uiRes.Warnings)
		}
		if !slices.Equal(uiRes.Invoked, []string{"ux"}) {
			t.Fatalf("Invoked = %v, want [ux]", uiRes.Invoked)
		}
		if len(uiRes.SpecSections) == 0 || len(uiRes.ReviewQuestions) < 3 || len(uiRes.Skills) != 1 {
			t.Fatalf("unexpected ux enrich outputs: %+v", uiRes)
		}
		allQuestions := strings.ToLower(
			uiRes.ReviewQuestions[0].Question.Question + " " +
				uiRes.ReviewQuestions[1].Question.Question + " " +
				uiRes.ReviewQuestions[2].Question.Question,
		)
		for _, topic := range []string{"keyboard", "empty", "responsive", "overflow"} {
			if topic == "responsive" {
				// Covered by viewport/overflow question and spec section.
				if !strings.Contains(strings.ToLower(uiRes.SpecSections[0].Section.Body), "responsive") {
					t.Errorf("UX spec section missing %q", topic)
				}
				continue
			}
			if !strings.Contains(allQuestions, topic) {
				t.Errorf("UX review questions missing topic %q: %s", topic, allQuestions)
			}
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
