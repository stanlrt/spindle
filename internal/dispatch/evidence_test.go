package dispatch

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/lifecycle"
	"github.com/stanlrt/spindle/internal/session/fake"
)

func TestBrowserEvidenceEnforcementAndReviewerPrompt(t *testing.T) {
	t.Parallel()
	pluginsDir, err := filepath.Abs(filepath.Join("..", "..", "plugins"))
	if err != nil {
		t.Fatal(err)
	}

	uiSpec := "# Button polish\n\nUpdate button styling.\n\n## Decisions\n\n- Mockups declined: spacing tweak only.\n"

	pluginAnswers := map[string]string{
		"plugin/frontend/1": "yes",
		"plugin/frontend/2": "yes",
		"plugin/frontend/3": "yes",
		"plugin/ux/1":       "yes",
		"plugin/ux/2":       "yes",
		"plugin/ux/3":       "yes",
	}

	t.Run("finish refused without browser receipt, passes after spindle gate evidence, reviewer sees VERIFIED", func(t *testing.T) {
		t.Parallel()
		ctrl := "max_tasks = 2\n\n[profiles.big]\nharness = \"fake\"\n\n[plugins]\ndirs = [" + strconvQuote(pluginsDir) + "]\n\n[capabilities]\nbrowser = \"chrome-devtools-axi\"\n"
		w := newWorld(t, controlFile, ctrl, "web/Button.tsx", "export const Button = () => null\n")
		w.EnableReview = true
		w.save()

		// Builder first tries `spindle task finish` WITHOUT a browser receipt (expected to fail
		// and write no claim), then records `spindle gate evidence` on the clean commit, then finishes.
		shotRel := ".spindle/shots/button.png"
		w.play("ui-btn", w.script(
			[]fake.Step{
				fake.Commit("web/Button.tsx", "export const Button = () => '<button>Go</button>'\n"),
				fake.Write(reportFile, report("Button component")),
				// Attempt finish without receipt: fails (logged, no claim written).
				fake.Exec(w.spindle("task", "finish", "--report", reportFile)...),
				// Record machine-verified browser evidence receipt on the clean commit.
				fake.Write(shotRel, "\x89PNG\r\n\x1a\nfake-shot"),
				fake.Exec(w.spindle(
					"gate", "evidence",
					"--capability", "browser",
					"--url", "http://127.0.0.1:4173/button",
					"--console-errors", "0",
					"--network-errors", "0",
					"--screenshot", shotRel,
				)...),
				// Now finish succeeds!
				fake.Claim(w.spindle("task", "finish", "--report", reportFile)...),
				w.hookStop(),
			},
		))

		w.playReviewer("ui-btn", w.reviewScript(reviewTOML("pass", "full", []string{"web/Button.tsx"}, pluginAnswers, nil)))

		w.add(plan{id: "ui-btn", touches: "web/Button.tsx", spec: uiSpec})
		w.serve()
		w.openPull("ui-btn")

		// Builder prompt must include the verification evidence command guidance.
		builderRuns := w.runs("ui-btn")
		if len(builderRuns) == 0 {
			t.Fatal("expected builder run for ui-btn")
		}
		builderPrompt := builderRuns[0].Texts[0]
		if !strings.Contains(builderPrompt, "spindle gate evidence --capability browser") {
			t.Errorf("builder prompt missing gate evidence guidance:\n%s", builderPrompt)
		}
		// Verify the first finish attempt was actually refused before evidence was recorded.
		var sawRefusedFinish bool
		for _, r := range w.fake.Runs() {
			if samePath(r.Ref.Dir, w.worktree("ui-btn")) {
				for _, line := range r.Log {
					if strings.Contains(line, "no browser evidence receipt recorded") {
						sawRefusedFinish = true
					}
				}
			}
		}
		if !sawRefusedFinish {
			t.Errorf("expected first finish attempt without receipt to be refused; log=%v", builderRuns[0].Log)
		}

		// Reviewer prompt must show Browser evidence receipt: VERIFIED with url and screenshot!
		reviewerPrompt := findReviewerPrompt(t, w, "ui-btn")
		if !strings.Contains(reviewerPrompt, "Browser evidence receipt: VERIFIED") ||
			!strings.Contains(reviewerPrompt, "url=http://127.0.0.1:4173/button") ||
			!strings.Contains(reviewerPrompt, ".spindle/shots/button.png") {
			t.Errorf("reviewer prompt missing VERIFIED browser receipt:\n%s", reviewerPrompt)
		}
	})

	t.Run("not_done explanation bypasses finish block and surfaces MISSING in reviewer prompt", func(t *testing.T) {
		t.Parallel()
		ctrl := "max_tasks = 2\n\n[profiles.big]\nharness = \"fake\"\n\n[plugins]\ndirs = [" + strconvQuote(pluginsDir) + "]\n\n[capabilities]\nbrowser = \"chrome-devtools-axi\"\n"
		w := newWorld(t, controlFile, ctrl, "web/Panel.tsx", "export const Panel = () => null\n")
		w.EnableReview = true
		w.save()

		notDoneReport := `summary = "updated panel"
interface = "Panel component"
not_done = "Dev server requires external DB unavailable in headless sandbox; browser verification skipped"

[[evidence]]
rule = "it works"
proof = "unit tests pass"
`
		w.play("ui-panel", w.script([]fake.Step{
			fake.Commit("web/Panel.tsx", "export const Panel = () => '<section/>'\n"),
			fake.Write(reportFile, notDoneReport),
			fake.Claim(w.spindle("task", "finish", "--report", reportFile)...),
			w.hookStop(),
		}))
		w.playReviewer("ui-panel", w.reviewScript(reviewTOML("pass", "full", []string{"web/Panel.tsx"}, pluginAnswers, nil)))

		w.add(plan{id: "ui-panel", touches: "web/Panel.tsx", spec: uiSpec})
		w.serve()
		w.openPull("ui-panel")

		reviewerPrompt := findReviewerPrompt(t, w, "ui-panel")
		if !strings.Contains(reviewerPrompt, "Browser evidence receipt: MISSING") {
			t.Errorf("reviewer prompt missing MISSING browser receipt warning:\n%s", reviewerPrompt)
		}
	})

	t.Run("no browser capability configured never blocks finish", func(t *testing.T) {
		t.Parallel()
		ctrl := "max_tasks = 2\n\n[profiles.big]\nharness = \"fake\"\n\n[plugins]\ndirs = [" + strconvQuote(pluginsDir) + "]\n"
		w := newWorld(t, controlFile, ctrl, "web/Tag.tsx", "export const Tag = () => null\n")
		w.play("ui-tag", w.script(
			[]fake.Step{fake.Commit("web/Tag.tsx", "export const Tag = () => '<span/>'\n")},
			w.finish("Tag component"),
		))
		w.add(plan{id: "ui-tag", touches: "web/Tag.tsx", spec: uiSpec})
		w.serve()
		rec := w.reaches("ui-tag", lifecycle.MergeReady)
		if rec.Candidate == nil {
			t.Fatal("expected candidate without browser capability configured")
		}
	})
}

func findReviewerPrompt(t *testing.T, w *world, taskID string) string {
	t.Helper()
	needle := `You are the read-only end reviewer for task "` + taskID + `"`
	for _, r := range w.fake.Runs() {
		if len(r.Texts) > 0 && strings.Contains(r.Texts[0], needle) {
			return r.Texts[0]
		}
	}
	t.Fatalf("no reviewer run found for task %s", taskID)
	return ""
}
