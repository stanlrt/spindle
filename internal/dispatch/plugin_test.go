package dispatch

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/stanlrt/spindle/internal/executor"
	"github.com/stanlrt/spindle/internal/executor/big"
	"github.com/stanlrt/spindle/internal/gate"
	"github.com/stanlrt/spindle/internal/land"
	"github.com/stanlrt/spindle/internal/lifecycle"
	"github.com/stanlrt/spindle/internal/plugin"
	"github.com/stanlrt/spindle/internal/session/fake"
	"github.com/stanlrt/spindle/internal/task"
	"github.com/stanlrt/spindle/internal/taskstatus"
	"github.com/stanlrt/spindle/internal/trunk"
)

func firstPartyPluginsDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.Abs(filepath.Join("..", "..", "plugins"))
	if err != nil {
		t.Fatal(err)
	}
	return filepath.ToSlash(dir)
}

func syntheticGoRepoFiles() []string {
	return []string{
		"go.mod", "module example.com/synth\n\ngo 1.22\n",
		"pkg/core/core.go", "package core\n\nfunc Value() int { return 42 }\n",
		"pkg/core/core_test.go", "package core\n\nimport \"testing\"\n\nfunc TestValue(t *testing.T) {\n\tif Value() != 42 {\n\t\tt.Fatal(\"bad\")\n\t}\n}\n",
		"pkg/svc/svc.go", "package svc\n\nimport \"example.com/synth/pkg/core\"\n\nfunc Double() int { return core.Value() * 2 }\n",
		"pkg/svc/svc_test.go", "package svc\n\nimport \"testing\"\n\nfunc TestDouble(t *testing.T) {\n\tif Double() != 84 {\n\t\tt.Fatal(\"bad\")\n\t}\n}\n",
		"pkg/unrelated/other.go", "package unrelated\n\nfunc Hello() string { return \"hi\" }\n",
	}
}

func writeCustomPlugin(t *testing.T, root, name string, matches []string, cmds map[string]string) {
	t.Helper()
	dir := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Join(dir, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	var matchParts []string
	for _, m := range matches {
		matchParts = append(matchParts, strconv.Quote(m))
	}
	var manifest strings.Builder
	fmt.Fprintf(&manifest, "name = %q\nversion = \"0.1.0\"\napi_version = 1\ndescription = \"test plugin %s\"\nmatches = [%s]\n\n[commands]\n",
		name, name, strings.Join(matchParts, ", "))
	for kind, script := range cmds {
		rel := "bin/" + kind
		fmt.Fprintf(&manifest, "%s = %q\n", kind, rel)
		full := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.WriteFile(full, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "plugin.toml"), []byte(manifest.String()), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestPR12AffectedPluginAdapterAndCrashFallback verifies that:
//  1. `spindle gate run --tier affected` invokes the first-party ci-design
//     plugin when [gates].affected is unset, running scoped Go affected tests.
//  2. A crashing affected plugin adapter cleanly falls back to a full gate run
//     (including when = "land" gates and [gates].full) with a clear warning.
//  3. A configured [gates].affected command takes precedence over plugins.
func TestPR12AffectedPluginAdapterAndCrashFallback(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("first-party ci-design runs affected Go targets", func(t *testing.T) {
		t.Parallel()
		pluginsDir := firstPartyPluginsDir(t)
		ctrl := fmt.Sprintf(`max_tasks = 2

[profiles.big]
harness = "fake"

[plugins]
dirs = [%q]
`, pluginsDir)
		files := append([]string{controlFile, ctrl}, syntheticGoRepoFiles()...)
		w := newWorld(t, files...)

		// Edit pkg/core/core.go; ci-design should resolve ./pkg/core and ./pkg/svc
		// (not ./pkg/unrelated) and run `go test ./pkg/core ./pkg/svc`.
		write(t, filepath.Join(w.Repo, "pkg/core/core.go"), "package core\n\n// updated\nfunc Value() int { return 42 }\n")

		rep, _, hints, err := w.open().GateRun(ctx, gate.TierAffected)
		if err != nil {
			t.Fatalf("GateRun(affected) error: %v", err)
		}
		if len(hints) != 0 {
			t.Errorf("unexpected hints: %v", hints)
		}
		if rep.Tier != gate.TierAffected {
			t.Errorf("rep.Tier = %q, want %q", rep.Tier, gate.TierAffected)
		}
		if !rep.Delegated {
			t.Fatalf("expected delegated affected command, got %+v", rep)
		}
		wantCmd := "go test ./pkg/core ./pkg/svc"
		if rep.Command != wantCmd {
			t.Errorf("rep.Command = %q, want %q", rep.Command, wantCmd)
		}
		if !rep.BlockingPassed() {
			t.Errorf("expected affected command to pass, got %+v", rep.CommandRes)
		}
	})

	t.Run("crashing affected adapter falls back to full run with warning", func(t *testing.T) {
		t.Parallel()
		plugRoot := t.TempDir()
		writeCustomPlugin(t, plugRoot, "crashy", []string{"**/*.txt"}, map[string]string{
			"affected": "#!/bin/sh\necho 'boom on stderr' >&2\nexit 1\n",
		})
		marker := filepath.Join(t.TempDir(), "full-ran")
		landGateTOML := `rule = "land check passes"
source = "test"
owner = "maintainer"
cmd = "true"
inputs = ["**/*.txt"]
when = "land"
blocks = "yes"
`
		ctrl := fmt.Sprintf(`max_tasks = 2

[profiles.big]
harness = "fake"

[gates]
full = "touch %s"

[plugins]
dirs = [%q]
`, marker, filepath.ToSlash(plugRoot))
		w := newWorld(t,
			controlFile, ctrl,
			"docs/spindle/gates/land-only/gate.toml", landGateTOML,
			"docs/spindle/gates/land-only/plants/break.patch", "diff --git a/app.txt b/app.txt\n--- a/app.txt\n+++ b/app.txt\n@@ -1 +1 @@\n-one\n+two\n",
		)
		write(t, filepath.Join(w.Repo, "app.txt"), "changed\n")

		rep, _, hints, err := w.open().GateRun(ctx, gate.TierAffected)
		if err != nil {
			t.Fatalf("GateRun(affected) error: %v", err)
		}
		if rep.Tier != gate.TierFull {
			t.Errorf("crashing adapter should fall back to TierFull, got %q", rep.Tier)
		}
		if !rep.Delegated || !rep.BlockingPassed() {
			t.Errorf("expected full tier delegated command and land gate to pass, got %+v", rep)
		}
		if _, statErr := os.Stat(marker); statErr != nil {
			t.Errorf("expected [gates].full command to execute on fallback: %v", statErr)
		}
		if !slices.ContainsFunc(rep.Results, func(gr gate.GateRunResult) bool { return gr.Gate.Name == "land-only" }) {
			t.Errorf("expected when=land gate land-only to run during full fallback, got %+v", rep.Results)
		}
		if !strings.Contains(rep.Fallback, "full") || !strings.Contains(rep.Fallback, "crashy") {
			t.Errorf("expected clear fallback note naming crashy and full, got %q", rep.Fallback)
		}
		if !slices.ContainsFunc(hints, func(h string) bool { return strings.Contains(h, "crashy") }) {
			t.Errorf("expected warning hint naming crashing plugin, got %v", hints)
		}
	})

	t.Run("configured gates.affected takes precedence over plugin", func(t *testing.T) {
		t.Parallel()
		plugRoot := t.TempDir()
		writeCustomPlugin(t, plugRoot, "crashy", []string{"**/*.txt"}, map[string]string{
			"affected": "#!/bin/sh\nexit 1\n",
		})
		ctrl := fmt.Sprintf(`max_tasks = 2

[profiles.big]
harness = "fake"

[gates]
affected = "echo repo-affected-ran"

[plugins]
dirs = [%q]
`, filepath.ToSlash(plugRoot))
		w := newWorld(t, controlFile, ctrl)
		write(t, filepath.Join(w.Repo, "app.txt"), "changed\n")

		rep, _, _, err := w.open().GateRun(ctx, gate.TierAffected)
		if err != nil {
			t.Fatalf("GateRun(affected) error: %v", err)
		}
		if rep.Tier != gate.TierAffected || rep.Command != "echo repo-affected-ran" || !rep.BlockingPassed() {
			t.Errorf("expected repo [gates].affected to run directly, got %+v", rep)
		}
	})
}

// TestPR12UnprovenTemplateRefused verifies PR 12 Done When:
// "a template that fails its proof is not added" — while proven templates with
// blocks = "proposed" are added and never promoted to blocks = "yes".
func TestPR12UnprovenTemplateRefused(t *testing.T) {
	t.Parallel()
	plugRoot := t.TempDir()
	// Emit one task with two templates:
	//  - "bad-unproven": cmd="true" so plant fails proof (gate never fails on plant).
	//  - "good-proven": fails when file "forbidden.txt" exists; plant creates it.
	script := `#!/usr/bin/env python3
import json, sys
_ = json.load(sys.stdin)
resp = {
  "reason": "testing template proofs",
  "proposed_task": {
    "id": "add-fast-tiers-test",
    "title": "Add fast tiers from test plugin",
    "touches": [".spindle.toml"],
    "spec": "# Add fast tiers\n\nConfigure fast tiers.\n",
    "accept": [
      {"rule": "fast tiers exist", "question": "Are fast tiers configured?", "deliverable": True}
    ],
    "gate_templates": [
      {
        "name": "bad-unproven",
        "gate_toml": "rule = \"always passes\"\nsource = \"test\"\nowner = \"maintainer\"\ncmd = \"true\"\ninputs = [\"**/*.txt\"]\nblocks = \"proposed\"\n",
        "plants": [
          {
            "name": "noop-break",
            "files": [
              {"path": "run", "data": "#!/bin/sh\necho bad >> app.txt\n", "exec": True}
            ]
          }
        ]
      },
      {
        "name": "good-proven",
        "gate_toml": "rule = \"no forbidden file\"\nsource = \"test\"\nowner = \"maintainer\"\ncmd = \"test ! -f forbidden.txt\"\ninputs = [\"**/*.txt\"]\nblocks = \"proposed\"\n",
        "plants": [
          {
            "name": "add-forbidden",
            "files": [
              {"path": "run", "data": "#!/bin/sh\necho oops > forbidden.txt\n", "exec": True}
            ]
          }
        ]
      }
    ]
  }
}
sys.stdout.write(json.dumps(resp) + "\n")
`
	writeCustomPlugin(t, plugRoot, "tpl-proposer", []string{"**"}, map[string]string{
		"propose_fast_tiers": script,
	})

	ctrl := fmt.Sprintf(`max_tasks = 2

[profiles.big]
harness = "fake"

[gates]
full = "sleep 0.05"

[plugins]
dirs = [%q]
fast_tier_threshold = "1ms"
`, filepath.ToSlash(plugRoot))
	w := newWorld(t, controlFile, ctrl)
	w.play("t1", w.builds("t1"))
	w.play("add-fast-tiers-test", w.held())
	w.add(plan{id: "t1"})

	stop := w.serve()
	defer stop()

	// Wait for the proposed task to be committed on trunk.
	w.until("proposed task committed on trunk", func() bool {
		w.fetch()
		out := w.git("ls-tree", "--name-only", "origin/main", "docs/spindle/tasks/add-fast-tiers-test/task.toml")
		return strings.TrimSpace(out) != ""
	})

	// Unproven gate template MUST NOT exist on trunk!
	if out := strings.TrimSpace(w.git("ls-tree", "--name-only", "origin/main", "docs/spindle/gates/bad-unproven/gate.toml")); out != "" {
		t.Fatalf("unproven template bad-unproven was committed to trunk: %s", out)
	}

	// Proven gate template MUST exist on trunk and strictly preserve blocks = "proposed"!
	goodRaw := w.git("show", "origin/main:docs/spindle/gates/good-proven/gate.toml")
	if !strings.Contains(goodRaw, `blocks = "proposed"`) {
		t.Fatalf("good-proven gate.toml did not preserve blocks = proposed:\n%s", goodRaw)
	}

	// Verify serve logged the refusal of the unproven template.
	w.mu.Lock()
	logs := slices.Clone(w.logs)
	w.mu.Unlock()
	if !slices.ContainsFunc(logs, func(line string) bool {
		return strings.Contains(line, "bad-unproven") && strings.Contains(line, "refused unproven")
	}) {
		t.Errorf("expected log explaining refusal of bad-unproven, got logs: %v", logs)
	}
}

// TestPR12SlowFullProposesFastTierTask verifies end-to-end through serve that:
//   - Slow full landing gate (> fast_tier_threshold) with no edited/affected
//     configured invokes first-party plugins/ci-design and commits the proposed
//     add-fast-gate-tiers task (plus proven blocks="proposed" go-vet gate) on
//     trunk, deduplicated across repeated slow runs.
//   - When edited or affected IS configured, or full is below threshold,
//     nothing is proposed.
func TestPR12SlowFullProposesFastTierTask(t *testing.T) {
	t.Parallel()
	pluginsDir := firstPartyPluginsDir(t)

	t.Run("slow full without fast tiers proposes and deduplicates", func(t *testing.T) {
		t.Parallel()
		ctrl := fmt.Sprintf(`max_tasks = 2

[profiles.big]
harness = "fake"

[gates]
full = "sleep 0.05 && go test ./..."

[plugins]
dirs = [%q]
fast_tier_threshold = "1ms"
`, pluginsDir)
		files := append([]string{controlFile, ctrl}, syntheticGoRepoFiles()...)
		w := newWorld(t, files...)
		w.play("t1", w.builds("t1"))
		w.play("t2", w.builds("t2"))
		w.play("add-fast-gate-tiers", w.held())
		w.add(plan{id: "t1"})

		stop := w.serve()
		defer stop()

		w.until("add-fast-gate-tiers proposed on trunk", func() bool {
			w.fetch()
			out := w.git("ls-tree", "--name-only", "origin/main", "docs/spindle/tasks/add-fast-gate-tiers/task.toml")
			return strings.TrimSpace(out) != ""
		})

		// Validate proposed task.toml and spec.md on trunk with task.Parse.
		taskTOML := w.git("show", "origin/main:docs/spindle/tasks/add-fast-gate-tiers/task.toml")
		specMD := w.git("show", "origin/main:docs/spindle/tasks/add-fast-gate-tiers/spec.md")
		pt, probs := task.Parse(task.Folder{
			Dir:     "docs/spindle/tasks/add-fast-gate-tiers",
			TOML:    []byte(taskTOML),
			HasSpec: true,
			Spec:    []byte(specMD),
		})
		if len(probs) > 0 {
			t.Fatalf("committed proposed task invalid: %v\n%s", probs, taskTOML)
		}
		if pt.ID != "add-fast-gate-tiers" {
			t.Errorf("proposed task id = %q, want add-fast-gate-tiers", pt.ID)
		}

		// Verify ci-design's go-vet template was proven by gate.Prover and
		// committed strictly as blocks = "proposed".
		vetTOML := w.git("show", "origin/main:docs/spindle/gates/go-vet/gate.toml")
		if !strings.Contains(vetTOML, `blocks = "proposed"`) {
			t.Fatalf("proposed go-vet gate must preserve blocks = proposed:\n%s", vetTOML)
		}
		if strings.Contains(vetTOML, `blocks = "yes"`) {
			t.Fatalf("proposed go-vet gate must NEVER set blocks = yes:\n%s", vetTOML)
		}

		// Record commit count, finish a second slow task t2, and confirm
		// deduplication (no duplicate proposal task or commit loop).
		w.openPull("t1")
		w.merge("t1")
		w.gone("t1")

		w.add(plan{id: "t2"})
		w.openPull("t2")
		time.Sleep(250 * time.Millisecond)
		w.fetch()
		proposals := strings.Fields(w.git("ls-tree", "--name-only", "origin/main", "docs/spindle/tasks/"))
		count := 0
		for _, p := range proposals {
			if strings.Contains(p, "add-fast-gate-tiers") {
				count++
			}
		}
		if count != 1 {
			t.Errorf("expected exactly 1 add-fast-gate-tiers folder, got %d (%v)", count, proposals)
		}
	})

	for _, tc := range []struct {
		name string
		ctrl string
	}{
		{
			name: "edited tier configured proposes nothing",
			ctrl: fmt.Sprintf(`max_tasks = 2

[profiles.big]
harness = "fake"

[gates]
edited = "true"
full = "sleep 0.05"

[plugins]
dirs = [%q]
fast_tier_threshold = "1ms"
`, pluginsDir),
		},
		{
			name: "affected tier configured proposes nothing",
			ctrl: fmt.Sprintf(`max_tasks = 2

[profiles.big]
harness = "fake"

[gates]
affected = "true"
full = "sleep 0.05"

[plugins]
dirs = [%q]
fast_tier_threshold = "1ms"
`, pluginsDir),
		},
		{
			name: "below threshold proposes nothing",
			ctrl: fmt.Sprintf(`max_tasks = 2

[profiles.big]
harness = "fake"

[gates]
full = "true"

[plugins]
dirs = [%q]
fast_tier_threshold = "60s"
`, pluginsDir),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			files := append([]string{controlFile, tc.ctrl}, syntheticGoRepoFiles()...)
			w := newWorld(t, files...)
			w.play("t1", w.builds("t1"))
			w.add(plan{id: "t1"})

			stop := w.serve()
			defer stop()

			w.openPull("t1")
			time.Sleep(250 * time.Millisecond)
			w.fetch()
			if out := strings.TrimSpace(w.git("ls-tree", "--name-only", "origin/main", "docs/spindle/tasks/add-fast-gate-tiers/task.toml")); out != "" {
				t.Fatalf("%s: should not propose add-fast-gate-tiers, found %s", tc.name, out)
			}
		})
	}
}

// TestPR12UXPluginEnrichmentReviewAndBuilderLaunch verifies the first-party
// plugins (plugins/ux, plugins/frontend, and plugins/ci-design) end-to-end
// through dispatch:
//   - A UI task touching *.tsx/*.css gets UX + frontend SpecSections & Skills
//     in its builder launch prompt, bound capability injection, and path-matched
//     ReviewQuestions folded into one shared-browser end-review prompt.
//   - A Go-only task touching *.go gets ci-design guidance/questions and NEVER
//     invokes plugins/ux or plugins/frontend.
func TestPR12UXPluginEnrichmentReviewAndBuilderLaunch(t *testing.T) {
	t.Parallel()
	pluginsDir := firstPartyPluginsDir(t)

	ctrl := fmt.Sprintf(`max_tasks = 2
merge = "by-type"

[profiles.big]
harness = "fake"

[plugins]
dirs = [%q]

[capabilities]
browser = "chrome-devtools-axi"
`, pluginsDir)

	t.Run("UI task gets UX and frontend builder guidance and slot-folded review questions", func(t *testing.T) {
		t.Parallel()
		files := append([]string{
			"web/Dialog.tsx", "export function Dialog() { return <div />; }\n",
			"web/dialog.css", ".dialog { display: block; }\n",
		}, syntheticGoRepoFiles()...)
		w := newPR5World(t, ctrl, files...)

		w.play("ui-dialog", w.script(
			[]fake.Step{
				fake.Commit("web/Dialog.tsx", "export function Dialog() { return <button aria-label=\"Close\">Close</button>; }\n"),
				fake.Commit("web/dialog.css", ".dialog { max-width: 100%; }\n"),
			},
			w.finish("Dialog component"),
		))
		w.playReviewer("ui-dialog", w.reviewScript(reviewTOML(
			"pass", "full",
			[]string{"web/Dialog.tsx", "web/dialog.css"},
			map[string]string{
				"plugin/frontend/1": "yes",
				"plugin/frontend/2": "yes",
				"plugin/frontend/3": "yes",
				"plugin/ux/1":       "yes",
				"plugin/ux/2":       "yes",
				"plugin/ux/3":       "yes",
			},
			nil,
		)))
		w.add(plan{id: "ui-dialog", touches: "web/**"})

		stop := w.serve()
		defer stop()

		w.landed("ui-dialog")

		// Inspect the builder launch prompt: must include UX + frontend guidance & skills,
		// and NOT ci-design guidance.
		builderRuns := w.runs("ui-dialog")
		if len(builderRuns) == 0 {
			t.Fatal("expected at least one builder run for ui-dialog")
		}
		builderPrompt := builderRuns[0].Launch.Prompt
		for _, want := range []string{
			"UX Design Principles",
			"Structured Userflows",
			"Visual Mockups & Prototyping",
			"docs/spindle/.../mocks/",
			"Real-Browser Verification Contract",
			"Frontend Build, Style & Lifecycle Contract",
			"frontend-browser-verify",
			"No Simulated-DOM Substitution",
			"chrome-devtools-axi",
			"Advisory plugin guidance",
		} {
			if !strings.Contains(builderPrompt, want) {
				t.Errorf("builder prompt missing %q:\n%s", want, builderPrompt)
			}
		}
		for _, unwanted := range []string{
			"ui-brainstorming",
			"Never edit product code",
			"ux-review",
			"userflow-spec",
			"frontend-review",
			"CI and Gate Parity",
		} {
			if strings.Contains(builderPrompt, unwanted) {
				t.Errorf("UI builder prompt unexpectedly included %q:\n%s", unwanted, builderPrompt)
			}
		}

		// Inspect the reviewer prompt: must fold all ux + frontend review questions
		// into ONE reviewer session with shared browser capability guidance, and
		// NOT include ci-design review questions.
		var (
			revPrompt string
			revRuns   int
		)
		for _, r := range w.fake.Runs() {
			if strings.Contains(r.Launch.Prompt, `You are the read-only end reviewer for task "ui-dialog"`) {
				revRuns++
				revPrompt = r.Launch.Prompt
			}
		}
		if revRuns != 1 || revPrompt == "" {
			t.Fatalf("expected exactly 1 slot-folded reviewer run for ui-dialog, got %d", revRuns)
		}
		for _, want := range []string{
			"## Shared review capabilities",
			"one shared session",
			`browser: bound to "chrome-devtools-axi"`,
			"plugins: frontend, ux",
			"## Review skills",
			"frontend-browser-verify",
			"frontend-review",
			"userflow-spec",
			"ux-review",
			"plugin/frontend/1",
			"plugin/frontend/2",
			"plugin/frontend/3",
			"plugin/ux/1",
			"plugin/ux/2",
			"plugin/ux/3",
			"keyboard-accessible",
			"empty data",
			"horizontal overflow",
		} {
			if !strings.Contains(revPrompt, want) {
				t.Errorf("reviewer prompt missing %q:\n%s", want, revPrompt)
			}
		}
		if strings.Contains(revPrompt, "ui-brainstorming") {
			t.Errorf("UI reviewer prompt should not include brainstorming-only skill:\n%s", revPrompt)
		}
		if strings.Contains(revPrompt, "plugin/ci-design/") {
			t.Errorf("UI reviewer prompt unexpectedly included ci-design question:\n%s", revPrompt)
		}
	})

	t.Run("Go-only task never invokes UX or frontend plugins", func(t *testing.T) {
		t.Parallel()
		files := append([]string{
			"web/Dialog.tsx", "export function Dialog() { return <div />; }\n",
		}, syntheticGoRepoFiles()...)
		w := newPR5World(t, ctrl, files...)

		w.play("go-only", w.script(
			[]fake.Step{
				fake.Commit("pkg/core/core.go", "package core\n\n// updated\nfunc Value() int { return 42 }\n"),
			},
			w.finish("core.Value"),
		))
		w.playReviewer("go-only", w.reviewScript(reviewTOML(
			"pass", "full",
			[]string{"pkg/core/core.go"},
			map[string]string{
				"plugin/ci-design/1": "yes",
			},
			nil,
		)))
		w.add(plan{id: "go-only", touches: "pkg/core/**"})

		stop := w.serve()
		defer stop()

		w.landed("go-only")

		builderRuns := w.runs("go-only")
		if len(builderRuns) == 0 {
			t.Fatal("expected at least one builder run for go-only")
		}
		builderPrompt := builderRuns[0].Launch.Prompt
		if strings.Contains(builderPrompt, "UX Design Principles") || strings.Contains(builderPrompt, "ux-review") || strings.Contains(builderPrompt, "frontend-review") {
			t.Errorf("Go-only builder prompt must NOT include UX/frontend plugin guidance:\n%s", builderPrompt)
		}
		if !strings.Contains(builderPrompt, "CI and Gate Parity") {
			t.Errorf("Go-only builder prompt missing ci-design guidance:\n%s", builderPrompt)
		}
		for _, want := range []string{
			"git-common-dir",
			"Mandatory Re-Validation Triggers",
			"Lock the bug with a negative control",
			"Specify observable contracts first",
		} {
			if !strings.Contains(builderPrompt, want) {
				t.Errorf("Go-only builder prompt missing embedded skill snippet %q:\n%s", want, builderPrompt)
			}
		}

		var revPrompt string
		for _, r := range w.fake.Runs() {
			if strings.Contains(r.Launch.Prompt, `You are the read-only end reviewer for task "go-only"`) {
				revPrompt = r.Launch.Prompt
				break
			}
		}
		if revPrompt == "" {
			t.Fatal("expected reviewer run for go-only")
		}
		if strings.Contains(revPrompt, "plugin/ux/") || strings.Contains(revPrompt, "plugin/frontend/") {
			t.Errorf("Go-only reviewer prompt must NOT include UX/frontend review questions:\n%s", revPrompt)
		}
		if strings.Contains(revPrompt, "## Shared review capabilities") {
			t.Errorf("Go-only reviewer prompt should not include shared review capabilities:\n%s", revPrompt)
		}
		if !strings.Contains(revPrompt, "plugin/ci-design/1") {
			t.Errorf("Go-only reviewer prompt missing plugin/ci-design/1:\n%s", revPrompt)
		}
	})

	t.Run("reviewer omitting plugin question is refused", func(t *testing.T) {
		t.Parallel()
		files := []string{
			"web/dialog.css", ".dialog { display: block; }\n",
		}
		w := newPR5World(t, ctrl, files...)

		w.play("css-only", w.script(
			[]fake.Step{
				fake.Commit("web/dialog.css", ".dialog { max-width: 100%; }\n"),
			},
			w.finish("dialog styles"),
		))
		// First reviewer attempt omits plugin/ux/3 (which matches *.css), gets
		// refused by `task finish`, and exits; second reviewer answers all
		// css-matched plugin questions and passes!
		w.playReviewer("css-only",
			w.script([]fake.Step{
				fake.Write(reviewReportFile, reviewTOML("pass", "full", []string{"web/dialog.css"}, map[string]string{
					"plugin/frontend/1": "yes",
					"plugin/frontend/2": "yes",
				}, nil)),
				fake.Exec(w.spindle("task", "finish", "--report", reviewReportFile)...),
				fake.End(),
			}),
			w.reviewScript(reviewTOML("pass", "full", []string{"web/dialog.css"}, map[string]string{
				"plugin/frontend/1": "yes",
				"plugin/frontend/2": "yes",
				"plugin/ux/3":       "yes",
			}, nil)),
		)
		w.add(plan{id: "css-only", touches: "web/dialog.css"})

		stop := w.serve()
		defer stop()

		w.landed("css-only")

		// Verify the first reviewer was explicitly refused for missing
		// plugin/ux/3 (triggering reviewer_lost retry) before the second
		// reviewer succeeded.
		var (
			revCount   int
			sawRefusal bool
		)
		for _, r := range w.fake.Runs() {
			if strings.Contains(r.Launch.Prompt, `You are the read-only end reviewer for task "css-only"`) {
				revCount++
				if strings.Contains(r.Launch.Prompt, "plugin/ux/1") || strings.Contains(r.Launch.Prompt, "plugin/ux/2") || strings.Contains(r.Launch.Prompt, "plugin/frontend/3") {
					t.Errorf("css-only reviewer should only get css-matched plugin questions, got:\n%s", r.Launch.Prompt)
				}
				for _, want := range []string{"plugin/ux/3", "plugin/frontend/1", "plugin/frontend/2"} {
					if !strings.Contains(r.Launch.Prompt, want) {
						t.Errorf("css-only reviewer missing %s:\n%s", want, r.Launch.Prompt)
					}
				}
				for _, line := range r.Log {
					if strings.Contains(line, `has no entry for the question "plugin/ux/3"`) {
						sawRefusal = true
					}
				}
			}
		}
		if revCount < 2 {
			t.Errorf("expected incomplete first reviewer to be refused and retried (revCount=%d)", revCount)
		}
		if !sawRefusal {
			t.Errorf("expected first reviewer log to show refusal for missing plugin/ux/3")
		}
	})

	t.Run("manifest-declared skills route by stage without enrich command", func(t *testing.T) {
		t.Parallel()
		plugRoot := t.TempDir()
		plugDir := filepath.Join(plugRoot, "stage-only")
		if err := os.MkdirAll(filepath.Join(plugDir, "skills"), 0o755); err != nil {
			t.Fatal(err)
		}
		manifest := `name = "stage-only"
version = "0.1.0"
api_version = 1
description = "Manifest-only stage skills"
matches = ["**/*.txt"]

[[skills]]
name = "brain-only"
path = "skills/brain.md"
description = "Brainstorming guidance"
when = ["brainstorming"]

[[skills]]
name = "build-only"
path = "skills/build.md"
description = "Builder guidance"
when = ["building"]

[[skills]]
name = "review-only"
path = "skills/review.md"
description = "Reviewer guidance"
when = ["reviewing"]
`
		if err := os.WriteFile(filepath.Join(plugDir, "plugin.toml"), []byte(manifest), 0o644); err != nil {
			t.Fatal(err)
		}
		for name, body := range map[string]string{
			"brain.md":  "# Brainstorming Only\nUNIQUE_BRAIN_MARKER\n",
			"build.md":  "# Building Only\nUNIQUE_BUILD_MARKER\n",
			"review.md": "# Reviewing Only\nUNIQUE_REVIEW_MARKER\n",
		} {
			if err := os.WriteFile(filepath.Join(plugDir, "skills", name), []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
		}

		stageCtrl := fmt.Sprintf(`max_tasks = 2
merge = "by-type"

[profiles.big]
harness = "fake"

[plugins]
dirs = [%q]
`, filepath.ToSlash(plugRoot))
		w := newPR5World(t, stageCtrl, "notes.txt", "initial\n")
		w.play("stage-task", w.script(
			[]fake.Step{fake.Commit("notes.txt", "updated\n")},
			w.finish("notes updated"),
		))
		w.playReviewer("stage-task", w.reviewScript(reviewTOML(
			"pass", "full",
			[]string{"notes.txt"},
			nil,
			nil,
		)))
		w.add(plan{id: "stage-task", touches: "notes.txt"})

		stop := w.serve()
		defer stop()
		w.landed("stage-task")

		builderRuns := w.runs("stage-task")
		if len(builderRuns) == 0 {
			t.Fatal("expected builder run for stage-task")
		}
		builderPrompt := builderRuns[0].Launch.Prompt
		if !strings.Contains(builderPrompt, "build-only") || !strings.Contains(builderPrompt, "UNIQUE_BUILD_MARKER") {
			t.Errorf("builder prompt missing StageBuilding declared skill:\n%s", builderPrompt)
		}
		if strings.Contains(builderPrompt, "brain-only") || strings.Contains(builderPrompt, "review-only") {
			t.Errorf("builder prompt unexpectedly included non-building skills:\n%s", builderPrompt)
		}

		var revPrompt string
		for _, r := range w.fake.Runs() {
			if strings.Contains(r.Launch.Prompt, `You are the read-only end reviewer for task "stage-task"`) {
				revPrompt = r.Launch.Prompt
				break
			}
		}
		if revPrompt == "" {
			t.Fatal("expected reviewer run for stage-task")
		}
		if !strings.Contains(revPrompt, "## Review skills") || !strings.Contains(revPrompt, "review-only") {
			t.Errorf("reviewer prompt missing StageReviewing declared skill:\n%s", revPrompt)
		}
		if strings.Contains(revPrompt, "brain-only") || strings.Contains(revPrompt, "build-only") {
			t.Errorf("reviewer prompt unexpectedly included non-reviewing skills:\n%s", revPrompt)
		}
	})

	t.Run("enrich-returned brainstorming-only declared skill is filtered from builder guidance", func(t *testing.T) {
		t.Parallel()
		plugRoot := t.TempDir()
		plugDir := filepath.Join(plugRoot, "enrich-stage")
		if err := os.MkdirAll(filepath.Join(plugDir, "bin"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(plugDir, "skills"), 0o755); err != nil {
			t.Fatal(err)
		}
		manifest := `name = "enrich-stage"
version = "0.1.0"
api_version = 1
description = "Enrich skill stage filtering test"
matches = ["**/*.txt"]

[commands]
enrich = "bin/enrich"

[[skills]]
name = "brain-only"
path = "skills/brain.md"
description = "Brainstorming only"
when = ["brainstorming"]

[[skills]]
name = "build-skill"
path = "skills/build.md"
description = "Building skill"
when = ["building"]
`
		if err := os.WriteFile(filepath.Join(plugDir, "plugin.toml"), []byte(manifest), 0o644); err != nil {
			t.Fatal(err)
		}
		for name, body := range map[string]string{
			"brain.md":   "# Brainstorming Only\nNEVER_EDIT_PRODUCT_CODE_MARKER\n",
			"build.md":   "# Building Skill\nKEEP_BUILD_SKILL_MARKER\n",
			"dynamic.md": "# Dynamic Skill\nKEEP_DYNAMIC_SKILL_MARKER\n",
		} {
			if err := os.WriteFile(filepath.Join(plugDir, "skills", name), []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		enrichScript := `#!/usr/bin/env python3
import json, sys
_ = json.load(sys.stdin)
sys.stdout.write(json.dumps({
  "skills": [
    {"name": "brain-only", "path": "skills/brain.md", "description": "Should be filtered out"},
    {"name": "build-skill", "path": "skills/build.md", "description": "Should be kept"},
    {"name": "dynamic-extra", "path": "skills/dynamic.md", "description": "Undeclared dynamic skill passes through"}
  ]
}) + "\n")
`
		if err := os.WriteFile(filepath.Join(plugDir, "bin", "enrich"), []byte(enrichScript), 0o755); err != nil {
			t.Fatal(err)
		}

		stageCtrl := fmt.Sprintf(`max_tasks = 2
merge = "by-type"

[profiles.big]
harness = "fake"

[plugins]
dirs = [%q]
`, filepath.ToSlash(plugRoot))
		w := newPR5World(t, stageCtrl, "notes.txt", "initial\n")
		w.play("filter-task", w.script(
			[]fake.Step{fake.Commit("notes.txt", "updated\n")},
			w.finish("notes updated"),
		))
		w.playReviewer("filter-task", w.reviewScript(reviewTOML(
			"pass", "full",
			[]string{"notes.txt"},
			nil,
			nil,
		)))
		w.add(plan{id: "filter-task", touches: "notes.txt"})

		stop := w.serve()
		defer stop()
		w.landed("filter-task")

		builderRuns := w.runs("filter-task")
		if len(builderRuns) == 0 {
			t.Fatal("expected builder run for filter-task")
		}
		builderPrompt := builderRuns[0].Launch.Prompt
		if strings.Contains(builderPrompt, "brain-only") || strings.Contains(builderPrompt, "NEVER_EDIT_PRODUCT_CODE_MARKER") {
			t.Errorf("builder prompt must filter out brainstorming-only skill returned by enrich:\n%s", builderPrompt)
		}
		for _, want := range []string{"build-skill", "KEEP_BUILD_SKILL_MARKER", "dynamic-extra", "KEEP_DYNAMIC_SKILL_MARKER"} {
			if !strings.Contains(builderPrompt, want) {
				t.Errorf("builder prompt missing %q:\n%s", want, builderPrompt)
			}
		}
	})
}

// TestPR12CorePurityDispatchPlugin verifies that plugin wiring in
// internal/dispatch/plugin.go and internal/dispatch/control.go contains zero
// hardcoded stack, language, package manager, test runner, CI vendor, UX, or
// model names.
func TestPR12CorePurityDispatchPlugin(t *testing.T) {
	t.Parallel()
	forbidden := []string{
		"github-actions", "gitlab", "circleci", "jenkins",
		"golang", "cargo", "pytest", "jest", "vitest", "eslint", "webpack", "npm", "pnpm", "yarn", "pip",
		"react", "svelte", "vue", "typescript", "javascript", "python",
		"ci-design", "ux-review",
	}
	for _, name := range []string{"plugin.go", "control.go"} {
		raw, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		lower := strings.ToLower(string(raw))
		for _, term := range forbidden {
			if strings.Contains(lower, term) {
				t.Errorf("core file internal/dispatch/%s contains stack/vendor/plugin term %q", name, term)
			}
		}
	}
}

// TestPR12AffectedEdgeCases covers review findings I2 & M6:
//  1. Failing test command returned by affected plugin (exit 1, NOT plugin crash)
//     keeps TierAffected and reports BlockingPassed() == false with no full fallback.
//  2. Directory-only Targets without Commands ("./pkg/svc" and ".") expand to
//     repo files so glob-based gates match cleanly.
//  3. Broken manifest or non-directory root in plugins.dirs triggers TierFull
//     fallback with warning, while discoverPlugins still loads valid roots.
func TestPR12AffectedEdgeCases(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("failing affected test command fails affected tier without full fallback", func(t *testing.T) {
		t.Parallel()
		plugRoot := t.TempDir()
		writeCustomPlugin(t, plugRoot, "fail-cmd", []string{"**/*.txt"}, map[string]string{
			"affected": "#!/bin/sh\nprintf '{\"targets\":[\"app.txt\"],\"commands\":[\"exit 1\"]}\\n'\n",
		})
		fullMarker := filepath.Join(t.TempDir(), "should-not-run")
		ctrl := fmt.Sprintf(`max_tasks = 2

[profiles.big]
harness = "fake"

[gates]
full = "touch %s"

[plugins]
dirs = [%q]
`, fullMarker, filepath.ToSlash(plugRoot))
		w := newWorld(t, controlFile, ctrl)
		write(t, filepath.Join(w.Repo, "app.txt"), "changed\n")

		rep, _, _, err := w.open().GateRun(ctx, gate.TierAffected)
		if err != nil {
			t.Fatalf("GateRun(affected) error: %v", err)
		}
		if rep.Tier != gate.TierAffected {
			t.Errorf("rep.Tier = %q, want %q (failing test command must not fall back to full)", rep.Tier, gate.TierAffected)
		}
		if !rep.Delegated || rep.BlockingPassed() {
			t.Errorf("expected delegated failing command, got %+v", rep)
		}
		if _, statErr := os.Stat(fullMarker); !os.IsNotExist(statErr) {
			t.Errorf("[gates].full should not have run on test failure")
		}
	})

	t.Run("directory targets without commands expand to files for gate selection", func(t *testing.T) {
		t.Parallel()
		plugRoot := t.TempDir()
		writeCustomPlugin(t, plugRoot, "dir-targets", []string{"pkg/core/**"}, map[string]string{
			"affected": "#!/bin/sh\nprintf '{\"targets\":[\"./pkg/svc\"]}\\n'\n",
		})
		svcGate := `rule = "svc gate"
source = "test"
owner = "maintainer"
cmd = "true"
inputs = ["pkg/svc/**"]
when = "edit"
blocks = "yes"
`
		unrelatedGate := `rule = "unrelated gate"
source = "test"
owner = "maintainer"
cmd = "true"
inputs = ["pkg/unrelated/**"]
when = "edit"
blocks = "yes"
`
		ctrl := fmt.Sprintf(`max_tasks = 2

[profiles.big]
harness = "fake"

[plugins]
dirs = [%q]
`, filepath.ToSlash(plugRoot))
		files := append([]string{
			controlFile, ctrl,
			"docs/spindle/gates/svc-check/gate.toml", svcGate,
			"docs/spindle/gates/svc-check/plants/break.patch", "diff --git a/pkg/svc/svc.go b/pkg/svc/svc.go\n--- a/pkg/svc/svc.go\n+++ b/pkg/svc/svc.go\n@@ -1 +1 @@\n-package svc\n+package broken\n",
			"docs/spindle/gates/unrelated-check/gate.toml", unrelatedGate,
			"docs/spindle/gates/unrelated-check/plants/break.patch", "diff --git a/pkg/unrelated/other.go b/pkg/unrelated/other.go\n--- a/pkg/unrelated/other.go\n+++ b/pkg/unrelated/other.go\n@@ -1 +1 @@\n-package unrelated\n+package broken\n",
		}, syntheticGoRepoFiles()...)
		w := newWorld(t, files...)
		write(t, filepath.Join(w.Repo, "pkg/core/core.go"), "package core\n\n// touch\nfunc Value() int { return 42 }\n")

		rep, _, _, err := w.open().GateRun(ctx, gate.TierAffected)
		if err != nil {
			t.Fatalf("GateRun(affected) error: %v", err)
		}
		if rep.Tier != gate.TierAffected || !rep.BlockingPassed() {
			t.Fatalf("expected TierAffected pass, got %+v", rep)
		}
		if !slices.ContainsFunc(rep.Results, func(gr gate.GateRunResult) bool { return gr.Gate.Name == "svc-check" }) {
			t.Errorf("expected directory target ./pkg/svc to select svc-check, got %+v", rep.Results)
		}
		if slices.ContainsFunc(rep.Results, func(gr gate.GateRunResult) bool { return gr.Gate.Name == "unrelated-check" }) {
			t.Errorf("unrelated-check should not run for ./pkg/svc target, got %+v", rep.Results)
		}

		// Also verify "." target expands to whole repository.
		expanded := expandChangedWithTargets(w.Repo, nil, []string{"."})
		if !slices.Contains(expanded, "pkg/svc/svc.go") || !slices.Contains(expanded, "pkg/unrelated/other.go") {
			t.Errorf("expected '.' target to expand repo files, got %v", expanded)
		}
	})

	t.Run("discovery fault triggers full fallback while isolating valid roots", func(t *testing.T) {
		t.Parallel()
		notADir := filepath.Join(t.TempDir(), "not-a-dir")
		write(t, notADir, "plain file\n")
		goodRoot := t.TempDir()
		writeCustomPlugin(t, goodRoot, "good-one", []string{"**/*.txt"}, map[string]string{
			"enrich": "#!/bin/sh\nprintf '{}\\n'\n",
		})
		marker := filepath.Join(t.TempDir(), "full-ran")
		ctrl := fmt.Sprintf(`max_tasks = 2

[profiles.big]
harness = "fake"

[gates]
full = "touch %s"

[plugins]
dirs = [%q, %q]
`, marker, filepath.ToSlash(notADir), filepath.ToSlash(goodRoot))
		w := newWorld(t, controlFile, ctrl)
		write(t, filepath.Join(w.Repo, "app.txt"), "changed\n")

		r := w.open()
		plugins, warns := r.discoverPlugins(r.main, "", PluginsConfig{Dirs: []string{filepath.ToSlash(notADir), filepath.ToSlash(goodRoot)}})
		if len(plugins) != 1 || plugins[0].Manifest.Name != "good-one" {
			t.Errorf("expected valid root to still load good-one alongside bad root, got plugins=%+v warns=%v", plugins, warns)
		}
		if len(warns) == 0 {
			t.Errorf("expected warning for non-directory root")
		}

		rep, _, hints, err := r.GateRun(ctx, gate.TierAffected)
		if err != nil {
			t.Fatalf("GateRun(affected) error: %v", err)
		}
		if rep.Tier != gate.TierFull {
			t.Errorf("discovery fault should fall back to TierFull, got %q", rep.Tier)
		}
		if _, statErr := os.Stat(marker); statErr != nil {
			t.Errorf("expected [gates].full to execute on discovery fault fallback: %v", statErr)
		}
		if len(hints) == 0 {
			t.Errorf("expected discovery warning hints, got none")
		}
	})
}

// TestPR12EnrichCacheBackoffInvalidationAndBoardShortCircuit covers C1, I3, I4, M6:
//  1. Crashing/warning enrich plugins are cached with backoff TTL so repeated
//     serve passes do not re-spawn them every tick, and recover after backoff.
//  2. External plugin script edits invalidate the cache via directory fingerprint.
//  3. Board() does not spawn plugin enrich subprocesses when fast_path is off.
func TestPR12EnrichCacheBackoffInvalidationAndBoardShortCircuit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("backoff caches failing enrich and recovers after TTL", func(t *testing.T) {
		t.Parallel()
		plugRoot := t.TempDir()
		countFile := filepath.Join(t.TempDir(), "invocations")
		writeCustomPlugin(t, plugRoot, "flaky-enrich", []string{"**/*.txt"}, map[string]string{
			"enrich": fmt.Sprintf("#!/bin/sh\necho x >> %q\nexit 1\n", countFile),
		})
		ctrl := fmt.Sprintf(`max_tasks = 2

[profiles.big]
harness = "fake"

[plugins]
dirs = [%q]
`, filepath.ToSlash(plugRoot))
		w := newWorld(t, controlFile, ctrl)
		r := w.open()
		r.Limits.Server = 10 * time.Second
		tr, err := r.openTrunk(ctx)
		if err != nil {
			t.Fatal(err)
		}
		v, err := r.readView(ctx, tr, nil)
		if err != nil {
			t.Fatal(err)
		}

		// Call 3 times within backoff TTL -> plugin must only execute ONCE.
		for range 3 {
			if qs := r.pluginReviewQuestions(ctx, v, []string{"app.txt"}); len(qs) != 0 {
				t.Fatalf("expected 0 questions from failing plugin, got %v", qs)
			}
		}
		raw, _ := os.ReadFile(countFile)
		if got := strings.Count(string(raw), "x"); got != 1 {
			t.Fatalf("failing plugin invoked %d times within backoff TTL, want 1", got)
		}

		// Advance clock past backoff TTL -> plugin is retried once.
		w.later(15 * time.Second)
		_ = r.pluginReviewQuestions(ctx, v, []string{"app.txt"})
		raw, _ = os.ReadFile(countFile)
		if got := strings.Count(string(raw), "x"); got != 2 {
			t.Fatalf("failing plugin invoked %d times after backoff expiry, want 2", got)
		}
	})

	t.Run("external plugin edit invalidates cache immediately", func(t *testing.T) {
		t.Parallel()
		plugRoot := t.TempDir()
		enrichScript := func(q string) string {
			return fmt.Sprintf("#!/bin/sh\nprintf '{\"review_questions\":[{\"question\":%q,\"inputs\":[\"**/*.txt\"]}]}\\n'\n", q)
		}
		writeCustomPlugin(t, plugRoot, "ext-plug", []string{"**/*.txt"}, map[string]string{
			"enrich": enrichScript("First question?"),
		})
		ctrl := fmt.Sprintf(`max_tasks = 2

[profiles.big]
harness = "fake"

[plugins]
dirs = [%q]
`, filepath.ToSlash(plugRoot))
		w := newWorld(t, controlFile, ctrl)
		r := w.open()
		tr, err := r.openTrunk(ctx)
		if err != nil {
			t.Fatal(err)
		}
		v, err := r.readView(ctx, tr, nil)
		if err != nil {
			t.Fatal(err)
		}

		qs1 := r.pluginReviewQuestions(ctx, v, []string{"./app.txt"})
		if len(qs1) != 1 || !strings.Contains(qs1[0].Text, "First question?") {
			t.Fatalf("qs1 = %+v, want First question?", qs1)
		}

		// Modify external enrich script on disk (different size + mtime) without changing v.Commit.
		scriptPath := filepath.Join(plugRoot, "ext-plug", "bin", "enrich")
		if err := os.WriteFile(scriptPath, []byte(enrichScript("Updated second question after edit?")), 0o755); err != nil {
			t.Fatal(err)
		}
		future := time.Now().Add(2 * time.Second)
		_ = os.Chtimes(scriptPath, future, future)

		qs2 := r.pluginReviewQuestions(ctx, v, []string{"app.txt"})
		if len(qs2) != 1 || !strings.Contains(qs2[0].Text, "Updated second question after edit?") {
			t.Fatalf("expected cache invalidation on external plugin edit, got %+v", qs2)
		}
	})

	t.Run("Board skips plugin enrich when fast_path is disabled", func(t *testing.T) {
		t.Parallel()
		plugRoot := t.TempDir()
		countFile := filepath.Join(t.TempDir(), "board-invocations")
		writeCustomPlugin(t, plugRoot, "spy-plug", []string{"**/*.txt"}, map[string]string{
			"enrich": fmt.Sprintf("#!/bin/sh\necho x >> %q\nprintf '{}\\n'\n", countFile),
		})
		ctrl := fmt.Sprintf(`max_tasks = 2

[profiles.big]
harness = "fake"

[plugins]
dirs = [%q]
`, filepath.ToSlash(plugRoot))
		w := newWorld(t, controlFile, ctrl)
		w.play("t1", w.builds("t1"))
		w.add(plan{id: "t1"})
		stop := w.serve()
		w.openPull("t1")
		stop()

		// Reset counter and call Board() on a fresh Repo (empty cache) with fast_path disabled.
		_ = os.Remove(countFile)
		if _, err := w.open().Board(ctx); err != nil {
			t.Fatalf("Board() error: %v", err)
		}
		if raw, err := os.ReadFile(countFile); err == nil && strings.Contains(string(raw), "x") {
			t.Fatalf("Board() spawned plugin enrich when fast_path is disabled: %q", string(raw))
		}
	})
}

// TestPR12SmallProfileAndFastPathHonorPluginQuestions covers C2 & M6:
//  1. [review.fast_path] enabled = true does NOT skip review when a plugin adds
//     a matching review question.
//  2. A small profile without a reviewer waits for human approval in MergeReady
//     when a plugin adds a matching review question (cannot auto-land!).
func TestPR12SmallProfileAndFastPathHonorPluginQuestions(t *testing.T) {
	t.Parallel()
	pluginsDir := firstPartyPluginsDir(t)

	t.Run("fast_path does not skip review when plugin emits review questions", func(t *testing.T) {
		t.Parallel()
		ctrl := fmt.Sprintf(`max_tasks = 2
merge = "auto"

[review.fast_path]
enabled = true
max_lines = 35
require_test = true

[profiles.big]
harness = "fake"

[plugins]
dirs = [%q]
`, pluginsDir)
		files := append([]string{controlFile, ctrl}, syntheticGoRepoFiles()...)
		w := newPR5World(t, ctrl, files...)

		// Tiny diff (2 lines) WITH a test file — eligible for fast_path EXCEPT
		// plugins/ci-design emits plugin/ci-design/1 for **/*.go!
		w.play("tiny-go", w.script(
			[]fake.Step{
				fake.Commit("pkg/core/core.go", "package core\n\n// tiny\nfunc Value() int { return 42 }\n"),
				fake.Commit("pkg/core/core_test.go", "package core\n\nimport \"testing\"\n\nfunc TestValue(t *testing.T) {\n\tif Value() != 42 {\n\t\tt.Fatal(\"bad\")\n\t}\n}\n// ok\n"),
			},
			w.finish("core.Value"),
		))
		w.playReviewer("tiny-go", w.reviewScript(reviewTOML(
			"pass", "full",
			[]string{"pkg/core/core.go", "pkg/core/core_test.go"},
			map[string]string{"plugin/ci-design/1": "yes"},
			nil,
		)))
		w.add(plan{id: "tiny-go", touches: "pkg/core/**"})

		stop := w.serve()
		defer stop()

		w.landed("tiny-go")

		// Verify reviewer actually ran (fast_path did NOT skip review).
		var revRan bool
		for _, r := range w.fake.Runs() {
			if strings.Contains(r.Launch.Prompt, `You are the read-only end reviewer for task "tiny-go"`) {
				revRan = true
				break
			}
		}
		if !revRan {
			t.Fatalf("expected fast_path NOT to skip end review when plugin emitted review questions")
		}
	})

	t.Run("small profile without reviewer waits for human approval on plugin question", func(t *testing.T) {
		t.Parallel()
		ctrl := fmt.Sprintf(`max_tasks = 2
merge = "auto"
profile = "small"

[profiles.small]
executor = "small"
harness = "fake"
merge = "auto"

[plugins]
dirs = [%q]
`, pluginsDir)
		files := append([]string{
			"web/dialog.css", ".dialog { display: block; }\n",
		}, syntheticGoRepoFiles()...)
		w := newPR5World(t, ctrl, files...)
		w.play("small-ui", w.script(
			[]fake.Step{
				fake.Commit("web/dialog.css", ".dialog { max-width: 100%; }\n"),
			},
			w.finish("dialog styles"),
		))

		// Open Repo with "small" executor stubbed to big.Executor so serve exercises
		// the real small-without-reviewer landing policy in land.go.
		openWithSmall := func() *Repo {
			o := w.options()
			o.Backend = func(_ context.Context, tr *trunk.Trunk) (land.Backend, error) {
				return land.Direct{Trunk: tr}, nil
			}
			o.Executors["small"] = func(p Profile) executor.Executor {
				return big.Executor{Model: p.Model, Permission: p.Permission}
			}
			r, err := Open(context.Background(), w.Repo, o)
			if err != nil {
				t.Fatal(err)
			}
			return r
		}

		ctx, cancel := context.WithCancel(context.Background())
		ended := make(chan error, 1)
		go func() { ended <- openWithSmall().Serve(ctx) }()
		defer func() {
			cancel()
			if err := <-ended; err != nil {
				t.Errorf("serve: %v", err)
			}
		}()

		w.add(plan{id: "small-ui", touches: "web/dialog.css"})

		// Task must wait in MergeReady without auto-landing because plugin/ux/3
		// is unanswered and small has no reviewer.
		rec := w.reaches("small-ui", lifecycle.MergeReady)
		time.Sleep(250 * time.Millisecond)
		rec = w.record("small-ui")
		if rec.State != lifecycle.MergeReady {
			t.Fatalf("small profile without reviewer should wait in MergeReady for plugin question, got %s", rec.State)
		}
		if rec.Lane {
			t.Fatalf("waiting small task must not acquire landing lane before human approval")
		}

		// Human approval unblocks landing.
		if _, err := openWithSmall().Approve(context.Background(), "small-ui"); err != nil {
			t.Fatalf("Approve(small-ui): %v", err)
		}
		w.landed("small-ui")
	})
}

// TestPR12ProtectedInRepoPluginDirs covers review finding I1:
// Configured in-repo [plugins].dirs are protected from builder edits unless
// explicitly scoped in touches, and even then trigger types.gates (merge="ask").
func TestPR12ProtectedInRepoPluginDirs(t *testing.T) {
	t.Parallel()
	ctrl := `max_tasks = 2
merge = "by-type"

[profiles.big]
harness = "fake"

[plugins]
dirs = ["plugins"]
`
	inRepoManifest := `name = "local-plug"
version = "0.1.0"
api_version = 1
description = "in-repo plugin"
matches = ["**/*.txt"]

[commands]
enrich = "bin/enrich"
`
	inRepoEnrich := "#!/bin/sh\nprintf '{}\\n'\n"
	w := newPR5World(t, ctrl,
		"plugins/local-plug/plugin.toml", inRepoManifest,
		"plugins/local-plug/bin/enrich", inRepoEnrich,
	)
	if err := os.Chmod(filepath.Join(w.Repo, "plugins/local-plug/bin/enrich"), 0o755); err != nil {
		t.Fatal(err)
	}

	// 1. A sweep task (touches = ["**"]) editing an in-repo plugin script is
	// refused by unauthorizedProtected!
	t.Run("catch-all touches cannot modify in-repo plugin dir", func(t *testing.T) {
		r := w.open()
		tr, err := r.openTrunk(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		v, err := r.readView(context.Background(), tr, nil)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(v.pluginProtectedGlobs, "plugins/**") {
			t.Fatalf("expected plugins/** in pluginProtectedGlobs, got %v", v.pluginProtectedGlobs)
		}
		protected := unauthorizedProtected(
			task.Task{ID: "sweep", Touches: []string{"**"}},
			[]string{"plugins/local-plug/bin/enrich"},
			v.gates,
			v.pluginProtectedGlobs...,
		)
		if len(protected) == 0 {
			t.Fatalf("expected catch-all task modifying plugins/local-plug/bin/enrich to be refused")
		}
	})

	// 2. An explicitly scoped task (touches = ["plugins/**"]) passes
	// unauthorizedProtected, AND triggers types.gates (merge = "ask") via
	// gateFilesForPolicy so human approval is mandatory.
	t.Run("explicitly scoped plugin edit waits for human approval under types.gates", func(t *testing.T) {
		w.play("edit-plug", w.script(
			[]fake.Step{
				fake.Commit("plugins/local-plug/bin/enrich", "#!/bin/sh\n# comment\nprintf '{}\\n'\n"),
			},
			w.finish("updated plugin"),
		))
		w.playReviewer("edit-plug", w.reviewScript(reviewTOML(
			"pass", "full",
			[]string{"plugins/local-plug/bin/enrich"},
			map[string]string{"type/gates": ""}, // matched by path via gateFilesForPolicy!
			nil,
		)))
		w.add(plan{id: "edit-plug", touches: "plugins/**"})

		stop := w.serve()
		defer stop()

		w.reaches("edit-plug", lifecycle.MergeReady)
		time.Sleep(250 * time.Millisecond)
		rec := w.record("edit-plug")
		if rec.State != lifecycle.MergeReady || rec.Lane {
			t.Fatalf("in-repo plugin edit must wait for human approval under types.gates, got state=%s lane=%v", rec.State, rec.Lane)
		}
		w.approve("edit-plug")
		w.landed("edit-plug")
	})
}

// TestPR12ProposedTaskValidationAndExistingGateProtection covers I5 & M6:
//  1. commitProposedTask refuses to overwrite an existing blocking gate on trunk
//     with the same name as a proven plugin template.
//  2. commitProposedTask refuses proposed tasks with unknown profile, missing
//     needs, or missing/unproven accept.gate references.
func TestPR12ProposedTaskValidationAndExistingGateProtection(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	existingGateTOML := `rule = "existing blocking gate must stay intact"
source = "maintainer"
owner = "maintainer"
cmd = "test ! -f forbidden.txt"
inputs = ["**/*.txt"]
blocks = "yes"
`
	w := newWorld(t,
		controlFile, control,
		"docs/spindle/gates/existing-gate/gate.toml", existingGateTOML,
		"docs/spindle/gates/existing-gate/plants/add-forbidden/run", "#!/bin/sh\necho x > forbidden.txt\n",
	)
	s, done, err := w.open().newServer(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer done()

	validTask := func(id string) plugin.ProposedTask {
		return plugin.ProposedTask{
			ID:      id,
			Title:   "Valid proposed task " + id,
			Touches: []string{"app.txt"},
			Spec:    "# Spec\n\nValid spec.\n",
			Accept: []plugin.ProposedAccept{
				{Rule: "it holds", Question: "Does it hold?", Deliverable: true},
			},
		}
	}

	// 1. Unknown profile refused.
	badProf := validTask("bad-profile-task")
	badProf.Profile = "nonexistent-profile"
	if ok, err := s.commitProposedTask(ctx, s.view, plugin.PluginTaskProposal{Plugin: "test", Task: badProf}); err != nil || ok {
		t.Fatalf("unknown profile should be refused: ok=%v err=%v", ok, err)
	}

	// 2. Missing need refused.
	badNeed := validTask("bad-need-task")
	badNeed.Needs = []string{"no-such-task"}
	if ok, err := s.commitProposedTask(ctx, s.view, plugin.PluginTaskProposal{Plugin: "test", Task: badNeed}); err != nil || ok {
		t.Fatalf("missing need should be refused: ok=%v err=%v", ok, err)
	}

	// 3. Reference to missing/unproven accept.gate refused.
	badGateRef := validTask("bad-gate-ref")
	badGateRef.Accept = []plugin.ProposedAccept{
		{Rule: "gate passes", Gate: "unproven-or-missing", Deliverable: true},
	}
	if ok, err := s.commitProposedTask(ctx, s.view, plugin.PluginTaskProposal{Plugin: "test", Task: badGateRef}); err != nil || ok {
		t.Fatalf("missing accept.gate should be refused: ok=%v err=%v", ok, err)
	}

	// 4. Existing blocking gate with same name as a template is NEVER overwritten.
	sameName := validTask("keep-existing-gate")
	sameName.GateTemplates = []plugin.GateTemplate{
		{
			Name:     "existing-gate",
			GateTOML: "rule = \"tampered\"\nsource = \"plugin\"\nowner = \"plugin\"\ncmd = \"test ! -f forbidden.txt\"\ninputs = [\"**/*.txt\"]\nblocks = \"proposed\"\n",
			Plants: []plugin.PlantFile{
				{Name: "p1", Files: []plugin.PlantFolderFile{{Path: "run", Data: "#!/bin/sh\necho x > forbidden.txt\n", Exec: true}}},
			},
		},
	}
	ok, err := s.commitProposedTask(ctx, s.view, plugin.PluginTaskProposal{Plugin: "test", Task: sameName})
	if err != nil || !ok {
		t.Fatalf("expected valid task with existing-name template to commit task without overwriting gate: ok=%v err=%v", ok, err)
	}
	w.fetch()
	afterGate := w.git("show", "origin/main:docs/spindle/gates/existing-gate/gate.toml")
	if !strings.Contains(afterGate, `blocks = "yes"`) || strings.Contains(afterGate, "tampered") {
		t.Fatalf("existing blocking gate was overwritten:\n%s", afterGate)
	}
}

// TestPR12NewPluginQuestionUnstrandsMergeReadyTask covers review finding I6:
// When a plugin begins emitting a new review question while a task is already
// in MergeReady, followGates emits EventGatesChanged so the task re-checks and
// runs end review rather than stranding indefinitely.
func TestPR12NewPluginQuestionUnstrandsMergeReadyTask(t *testing.T) {
	t.Parallel()
	plugRoot := t.TempDir()
	// Start with an enrich plugin emitting NO questions so task reaches MergeReady
	// (held by merge = "ask" initially? No: use fast_path or an initial passing review,
	// and hold with merge="ask", then switch plugin to emit a new question!).
	// Even cleaner: merge = "by-type" with login type holding the task in MergeReady
	// after Pass 1 review, OR external plugin starts emitting a new question while
	// task sits in MergeReady waiting on approval!
	enrichNoQ := "#!/bin/sh\nprintf '{}\\n'\n"
	enrichWithQ := "#!/bin/sh\nprintf '{\"review_questions\":[{\"question\":\"New plugin rule holds?\",\"inputs\":[\"**/*.txt\"]}]}\\n'\n"
	writeCustomPlugin(t, plugRoot, "dyn-plug", []string{"**/*.txt"}, map[string]string{
		"enrich": enrichNoQ,
	})
	ctrl := fmt.Sprintf(`max_tasks = 2
merge = "ask"

[profiles.big]
harness = "fake"

[plugins]
dirs = [%q]
`, filepath.ToSlash(plugRoot))
	w := newPR5World(t, ctrl)
	w.play("t1", w.builds("t1"))
	w.playReviewer("t1",
		// First review: no plugin question yet -> passes -> MergeReady (waits for merge="ask").
		w.reviewScript(reviewTOML("pass", "full", []string{"t1.txt"}, nil, nil)),
		// Second review: after plugin adds a new question -> answers plugin/dyn-plug/1!
		w.reviewScript(reviewTOML("pass", "full", []string{"t1.txt"}, map[string]string{
			"plugin/dyn-plug/1": "yes",
		}, nil)),
	)
	w.add(plan{id: "t1"})

	stop := w.serve()
	defer stop()

	// Wait until t1 finishes its first review and rests in MergeReady.
	w.when("t1", "passed initial review in MergeReady", func(r lifecycle.Record) bool {
		return r.State == lifecycle.MergeReady && r.Review != nil && r.Review.Passed
	})

	// Update external plugin to emit a new review question.
	scriptPath := filepath.Join(plugRoot, "dyn-plug", "bin", "enrich")
	if err := os.WriteFile(scriptPath, []byte(enrichWithQ), 0o755); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(2 * time.Second)
	_ = os.Chtimes(scriptPath, future, future)

	// followGates must detect the newly required plugin question and transition
	// t1 out of MergeReady -> Checking -> Reviewing -> MergeReady with the new answer!
	w.when("t1", "re-reviewed with new plugin question", func(r lifecycle.Record) bool {
		if r.State != lifecycle.MergeReady || r.Review == nil || !r.Review.Passed {
			return false
		}
		for _, a := range r.Review.Report.Answers {
			if a.Question == "plugin/dyn-plug/1" && a.Reply == task.Yes {
				return true
			}
		}
		return false
	})

	// Approve and confirm it lands cleanly.
	w.approve("t1")
	w.landed("t1")
}

// TestPR12GuidanceHelpersUTF8AndSweepCap covers review findings M1, M2, M4:
//   - truncateUTF8Bytes never splits multi-byte runes.
//   - readBoundedRegularFile skips oversized skill files.
//   - capRepresentativePaths bounds sweep paths while preserving extension diversity.
func TestPR12GuidanceHelpersUTF8AndSweepCap(t *testing.T) {
	t.Parallel()
	// Multi-byte UTF-8 truncation must always stay valid UTF-8.
	multi := strings.Repeat("é€😀", 20)
	for limit := 1; limit <= 16; limit++ {
		got := truncateUTF8Bytes(multi, limit)
		if !utf8.ValidString(got) {
			t.Fatalf("truncateUTF8Bytes(limit=%d) produced invalid UTF-8: %q", limit, got)
		}
	}

	// Oversized skill file must not be embedded.
	bigFile := filepath.Join(t.TempDir(), "huge.md")
	if err := os.WriteFile(bigFile, []byte(strings.Repeat("a", maxPluginSkillEmbedBytes+10)), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, ok := readBoundedRegularFile(bigFile, maxPluginSkillEmbedBytes); ok {
		t.Fatalf("expected oversized skill file to be skipped")
	}

	// capRepresentativePaths bounds large sweep lists while covering diverse extensions.
	var paths []string
	for i := range 300 {
		paths = append(paths, fmt.Sprintf("pkg/f%03d.go", i))
	}
	paths = append(paths, "web/App.tsx", "web/style.css", "docs/guide.md")
	capped := capRepresentativePaths(paths, 20)
	if len(capped) != 20 {
		t.Fatalf("len(capped) = %d, want 20", len(capped))
	}
	for _, want := range []string{"web/App.tsx", "web/style.css", "docs/guide.md"} {
		if !slices.Contains(capped, want) {
			t.Errorf("capped sweep paths missed distinct file type %q: %v", want, capped)
		}
	}
}

// TestPluginCapabilitiesBindingStatusWarningAndSlotFolding verifies:
//  1. Dispatch passes only required capability bindings from .spindle.toml to
//     each plugin's EnrichRequest (never leaking unrequested bindings).
//  2. Missing required capabilities surface in Board().PluginWarnings and
//     rendered spindle status output, and disappear once bound.
//  3. Unbound capabilities are surfaced in the reviewer prompt's Shared review
//     capabilities section.
func TestPluginCapabilitiesBindingStatusWarningAndSlotFolding(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("enrich receives only capabilities declared in plugin requires", func(t *testing.T) {
		t.Parallel()
		plugRoot := t.TempDir()
		writePluginWithRequires := func(name string, reqs []string) {
			dir := filepath.Join(plugRoot, name)
			if err := os.MkdirAll(filepath.Join(dir, "bin"), 0o755); err != nil {
				t.Fatal(err)
			}
			var reqLine string
			if len(reqs) > 0 {
				var q []string
				for _, r := range reqs {
					q = append(q, strconv.Quote(r))
				}
				reqLine = "requires = [" + strings.Join(q, ", ") + "]\n"
			}
			manifest := fmt.Sprintf("name = %q\nversion = \"0.1.0\"\napi_version = 1\ndescription = \"cap test\"\nmatches = [\"**/*.txt\"]\n%s\n[commands]\nenrich = \"bin/enrich\"\n", name, reqLine)
			if err := os.WriteFile(filepath.Join(dir, "plugin.toml"), []byte(manifest), 0o644); err != nil {
				t.Fatal(err)
			}
			script := "#!/usr/bin/env python3\nimport json, sys\nreq = json.load(sys.stdin)\ncaps = req.get('capabilities') or {}\nbody = ','.join(f'{k}={v}' for k, v in sorted(caps.items())) or 'none'\nsys.stdout.write(json.dumps({'spec_sections': [{'heading': 'caps', 'body': body}]}) + '\\n')\n"
			if err := os.WriteFile(filepath.Join(dir, "bin", "enrich"), []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		writePluginWithRequires("needs-browser", []string{"browser"})
		writePluginWithRequires("no-caps", nil)

		ctrl := fmt.Sprintf(`max_tasks = 2

[profiles.big]
harness = "fake"

[plugins]
dirs = [%q]

[capabilities]
browser = "playwright"
database = "secret-db-tool"
`, filepath.ToSlash(plugRoot))
		w := newWorld(t, controlFile, ctrl)
		r := w.open()
		tr, err := r.openTrunk(ctx)
		if err != nil {
			t.Fatal(err)
		}
		v, err := r.readView(ctx, tr, nil)
		if err != nil {
			t.Fatal(err)
		}
		res, _, _, _ := r.enrichForPaths(ctx, v, []string{"app.txt"})
		got := map[string]string{}
		for _, s := range res.SpecSections {
			got[s.Plugin] = s.Section.Body
		}
		if got["needs-browser"] != "browser=playwright" {
			t.Errorf("needs-browser saw %q, want %q", got["needs-browser"], "browser=playwright")
		}
		if got["no-caps"] != "none" {
			t.Errorf("no-caps saw %q, want %q", got["no-caps"], "none")
		}
	})

	t.Run("missing capabilities appear in status warnings and clear when bound", func(t *testing.T) {
		t.Parallel()
		pluginsDir := firstPartyPluginsDir(t)
		unboundCtrl := fmt.Sprintf(`max_tasks = 2

[profiles.big]
harness = "fake"

[plugins]
dirs = [%q]
`, pluginsDir)
		wUnbound := newWorld(t, controlFile, unboundCtrl)
		boardUnbound, err := wUnbound.open().Board(ctx)
		if err != nil {
			t.Fatalf("Board(unbound) error: %v", err)
		}
		if len(boardUnbound.PluginWarnings) != 1 {
			t.Fatalf("expected 1 missing capability warning, got %v", boardUnbound.PluginWarnings)
		}
		if !boardUnbound.Used() {
			t.Errorf("expected idle board with PluginWarnings to report Used() == true")
		}
		overview := taskstatus.Overview(boardUnbound.Input)
		for _, want := range []string{"warnings:", "frontend", "ux", "browser", "[capabilities]", ".spindle.toml"} {
			if !strings.Contains(overview, want) {
				t.Errorf("status overview missing %q:\n%s", want, overview)
			}
		}

		boundCtrl := unboundCtrl + "\n[capabilities]\nbrowser = \"playwright\"\n"
		wBound := newWorld(t, controlFile, boundCtrl)
		boardBound, err := wBound.open().Board(ctx)
		if err != nil {
			t.Fatalf("Board(bound) error: %v", err)
		}
		if len(boardBound.PluginWarnings) != 0 {
			t.Fatalf("expected 0 plugin warnings when browser is bound, got %v", boardBound.PluginWarnings)
		}
	})

	t.Run("unbound capability still folds into reviewer prompt with unbound note", func(t *testing.T) {
		t.Parallel()
		pluginsDir := firstPartyPluginsDir(t)
		unboundCtrl := fmt.Sprintf(`max_tasks = 2
merge = "by-type"

[profiles.big]
harness = "fake"

[plugins]
dirs = [%q]
`, pluginsDir)
		w := newPR5World(t, unboundCtrl, "web/App.tsx", "export function App() { return <div />; }\n")
		w.play("ui-unbound", w.script(
			[]fake.Step{
				fake.Commit("web/App.tsx", "export function App() { return <main>Hi</main>; }\n"),
			},
			w.finish("App shell"),
		))
		w.playReviewer("ui-unbound", w.reviewScript(reviewTOML(
			"pass", "full",
			[]string{"web/App.tsx"},
			map[string]string{
				"plugin/frontend/1": "yes",
				"plugin/frontend/2": "yes",
				"plugin/frontend/3": "yes",
				"plugin/ux/1":       "yes",
				"plugin/ux/2":       "yes",
				"plugin/ux/3":       "yes",
			},
			nil,
		)))
		w.add(plan{id: "ui-unbound", touches: "web/**"})

		stop := w.serve()
		defer stop()

		w.landed("ui-unbound")

		var revPrompt string
		for _, r := range w.fake.Runs() {
			if strings.Contains(r.Launch.Prompt, `You are the read-only end reviewer for task "ui-unbound"`) {
				revPrompt = r.Launch.Prompt
				break
			}
		}
		if revPrompt == "" {
			t.Fatal("expected reviewer run for ui-unbound")
		}
		for _, want := range []string{
			"## Shared review capabilities",
			"browser: unbound in .spindle.toml [capabilities]",
			"plugins: frontend, ux",
			"not_checked",
		} {
			if !strings.Contains(revPrompt, want) {
				t.Errorf("unbound reviewer prompt missing %q:\n%s", want, revPrompt)
			}
		}
	})

	t.Run("faulted or zero-question plugins emit no phantom review capabilities", func(t *testing.T) {
		t.Parallel()
		plugRoot := t.TempDir()
		writeCapPlugin := func(name, req, script string) {
			dir := filepath.Join(plugRoot, name)
			if err := os.MkdirAll(filepath.Join(dir, "bin"), 0o755); err != nil {
				t.Fatal(err)
			}
			manifest := fmt.Sprintf("name = %q\nversion = \"0.1.0\"\napi_version = 1\ndescription = \"phantom test\"\nmatches = [\"**/*.txt\"]\nrequires = [%q]\n\n[commands]\nenrich = \"bin/enrich\"\n", name, req)
			if err := os.WriteFile(filepath.Join(dir, "plugin.toml"), []byte(manifest), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "bin", "enrich"), []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		writeCapPlugin("faulted-cap", "browser", "#!/bin/sh\nexit 1\n")
		writeCapPlugin("zero-q-cap", "mobile-sim", "#!/bin/sh\nprintf '{\"spec_sections\":[{\"heading\":\"Note\",\"body\":\"ok\"}]}\\n'\n")

		ctrl := fmt.Sprintf(`max_tasks = 2

[profiles.big]
harness = "fake"

[plugins]
dirs = [%q]

[capabilities]
browser = "playwright"
mobile-sim = "simctl"
`, filepath.ToSlash(plugRoot))
		w := newWorld(t, controlFile, ctrl)
		r := w.open()
		tr, err := r.openTrunk(ctx)
		if err != nil {
			t.Fatal(err)
		}
		v, err := r.readView(ctx, tr, nil)
		if err != nil {
			t.Fatal(err)
		}
		qs, caps, _ := r.pluginReviewContext(ctx, v, []string{"app.txt"})
		if len(qs) != 0 {
			t.Fatalf("expected 0 questions, got %+v", qs)
		}
		if len(caps) != 0 {
			t.Fatalf("faulted/zero-question plugins must not emit phantom review capabilities, got %+v", caps)
		}
	})
}

func TestCIDesignCrossStackAndWorkflowEnrichment(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pluginsDir, err := filepath.Abs(filepath.Join("..", "..", "plugins"))
	if err != nil {
		t.Fatal(err)
	}
	ctrl := fmt.Sprintf(`max_tasks = 2

[profiles.big]
harness = "fake"

[plugins]
dirs = [%q]
`, filepath.ToSlash(pluginsDir))

	t.Run("non-Go repo CI/build changes enrich cleanly without Go templates and fail closed on affected", func(t *testing.T) {
		t.Parallel()
		w := newWorld(t, controlFile, ctrl,
			"package.json", `{"name":"demo-web","scripts":{"test":"echo ok"}}`+"\n",
			".github/workflows/ci.yml", "name: ci\n",
		)
		r := w.open()
		tr, err := r.openTrunk(ctx)
		if err != nil {
			t.Fatal(err)
		}
		v, err := r.readView(ctx, tr, nil)
		if err != nil {
			t.Fatal(err)
		}

		res, _, _, _ := r.enrichForPaths(ctx, v, []string{".github/workflows/ci.yml", "package.json"})
		if len(res.Warnings) != 0 {
			t.Fatalf("ci-design non-Go enrich warnings: %v", res.Warnings)
		}
		if !slices.Equal(res.Invoked, []string{"ci-design"}) {
			t.Fatalf("Invoked = %v, want [ci-design]", res.Invoked)
		}
		if len(res.GateTemplates) != 0 {
			t.Errorf("non-Go repo should not emit go-vet gate template, got %+v", res.GateTemplates)
		}
		if len(res.ReviewQuestions) != 1 || !strings.Contains(res.ReviewQuestions[0].Question.Question, "CI workflows") {
			t.Errorf("unexpected non-Go review questions: %+v", res.ReviewQuestions)
		}
		if len(res.CISnippets) != 1 || strings.Contains(res.CISnippets[0].Snippet.Content, "setup-go") {
			t.Errorf("non-Go CI snippet should omit setup-go: %+v", res.CISnippets)
		}

		aff, warns := r.affectedByPlugins(ctx, r.main, v.control.Plugins, []string{"package.json", ".github/workflows/ci.yml"})
		if len(warns) != 0 || len(aff.Warnings) != 0 {
			t.Fatalf("non-Go affected warnings: warns=%v aff.Warnings=%v", warns, aff.Warnings)
		}
		if !aff.FullFallback {
			t.Fatalf("expected FullFallback for non-Go CI/build change, got %+v", aff)
		}
	})

	t.Run("Go repo editing only .github/workflows/ci.yml emits CI review question", func(t *testing.T) {
		t.Parallel()
		files := append([]string{
			controlFile, ctrl,
			".github/workflows/ci.yml", "name: ci\n",
		}, syntheticGoRepoFiles()...)
		w := newWorld(t, files...)
		r := w.open()
		tr, err := r.openTrunk(ctx)
		if err != nil {
			t.Fatal(err)
		}
		v, err := r.readView(ctx, tr, nil)
		if err != nil {
			t.Fatal(err)
		}

		res, _, _, _ := r.enrichForPaths(ctx, v, []string{".github/workflows/ci.yml"})
		if len(res.Warnings) != 0 {
			t.Fatalf("Go repo workflow enrich warnings: %v", res.Warnings)
		}
		if !slices.Equal(res.Invoked, []string{"ci-design"}) {
			t.Fatalf("Invoked = %v, want [ci-design]", res.Invoked)
		}
		if len(res.ReviewQuestions) != 1 || !strings.Contains(res.ReviewQuestions[0].Question.Question, "CI workflows") {
			t.Fatalf("Go repo editing only .github/workflows/ci.yml must emit CI workflow review question, got %+v", res.ReviewQuestions)
		}
		if !slices.Contains(res.ReviewQuestions[0].Question.Inputs, ".github/workflows/**") {
			t.Errorf("CI review question inputs missing .github/workflows/**: %v", res.ReviewQuestions[0].Question.Inputs)
		}
	})
}
