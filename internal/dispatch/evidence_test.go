package dispatch

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/gate"
	"github.com/stanlrt/spindle/internal/lifecycle"
	"github.com/stanlrt/spindle/internal/session/fake"
	"github.com/stanlrt/spindle/internal/testutil"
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

func TestBrowserEvidenceAcrossTrunkRebase(t *testing.T) {
	t.Parallel()
	pluginsDir, err := filepath.Abs(filepath.Join("..", "..", "plugins"))
	if err != nil {
		t.Fatal(err)
	}

	writeRepoFile := func(t *testing.T, dir, rel, content string) {
		t.Helper()
		full := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// setupScenario creates a repo at base M0 with initial files, a builder
	// branch commit acceptedCommit (with a valid browser evidence receipt),
	// a trunk commit M1 modifying trunkFiles, and a rebased candidate commit
	// candCommit on top of M1 re-applying the task's edits plus a closing file.
	setupScenario := func(t *testing.T, taskFiles, trunkFiles, candFiles map[string]string) (*job, string, string, string) {
		t.Helper()
		dir := t.TempDir()
		spindleDir := filepath.Join(dir, ".git", "spindle")
		testutil.RunGit(t, dir, "init", "-q", "-b", "main")
		testutil.RunGit(t, dir, "config", "user.name", "Test")
		testutil.RunGit(t, dir, "config", "user.email", "test@example.com")

		writeRepoFile(t, dir, "README.md", "# Demo\n")
		writeRepoFile(t, dir, "scripts/pin.json", "{\"version\":1}\n")
		writeRepoFile(t, dir, "scripts/tool.txt", "line1\nline2\n")
		writeRepoFile(t, dir, "web/Button.tsx", "export const Button = () => null\n")
		writeRepoFile(t, dir, "web/Header.tsx", "export const Header = () => null\n")
		testutil.RunGit(t, dir, "add", ".")
		testutil.RunGit(t, dir, "commit", "-q", "-m", "initial")
		baseM0 := strings.TrimSpace(testutil.RunGit(t, dir, "rev-parse", "HEAD"))

		// Builder branch from M0 -> acceptedCommit with valid browser receipt.
		testutil.RunGit(t, dir, "checkout", "-q", "-b", "spindle/ui-btn", baseM0)
		for rel, content := range taskFiles {
			writeRepoFile(t, dir, rel, content)
		}
		testutil.RunGit(t, dir, "add", ".")
		testutil.RunGit(t, dir, "commit", "-q", "-m", "builder work")
		acceptedCommit := strings.TrimSpace(testutil.RunGit(t, dir, "rev-parse", "HEAD"))

		shotPath := filepath.Join(t.TempDir(), "button.png")
		if err := os.WriteFile(shotPath, []byte("\x89PNG\r\n\x1a\nfake-shot"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := gate.RecordEvidence(context.Background(), dir, spindleDir, gate.EvidenceRequest{
			Capability:    "browser",
			URL:           "http://127.0.0.1:4173/button",
			ConsoleErrors: 0,
			NetworkErrors: 0,
			Screenshots:   []string{shotPath},
		}); err != nil {
			t.Fatalf("RecordEvidence: %v", err)
		}

		// Trunk advances from M0 -> M1.
		testutil.RunGit(t, dir, "checkout", "-q", "main")
		for rel, content := range trunkFiles {
			writeRepoFile(t, dir, rel, content)
		}
		testutil.RunGit(t, dir, "add", ".")
		testutil.RunGit(t, dir, "commit", "-q", "-m", "trunk update")
		candBase := strings.TrimSpace(testutil.RunGit(t, dir, "rev-parse", "HEAD"))

		// Candidate built on top of candBase (M1) with task edits + closing file.
		testutil.RunGit(t, dir, "checkout", "-q", "-b", "cand/ui-btn", candBase)
		for rel, content := range candFiles {
			writeRepoFile(t, dir, rel, content)
		}
		writeRepoFile(t, dir, "docs/spindle/closed/ui-btn.tsv", "ui-btn\tdone\n")
		testutil.RunGit(t, dir, "add", ".")
		testutil.RunGit(t, dir, "commit", "-q", "-m", "candidate on new trunk")
		candCommit := strings.TrimSpace(testutil.RunGit(t, dir, "rev-parse", "HEAD"))

		r := &Repo{main: dir, dir: spindleDir}
		j := &job{
			Repo: r,
			view: &view{
				control: Control{
					Plugins: PluginsConfig{Dirs: []string{pluginsDir}},
				},
			},
			record: lifecycle.Record{
				Task:     "ui-btn",
				Accepted: acceptedCommit,
				Candidate: &lifecycle.Candidate{
					Base:   candBase,
					Commit: candCommit,
				},
			},
		}
		return j, candBase, candCommit, acceptedCommit
	}

	caps := []reviewCapability{{Name: "browser", Tool: "chrome-devtools-axi"}}

	t.Run("unrelated trunk commit preserves VERIFIED browser receipt", func(t *testing.T) {
		t.Parallel()
		taskEdits := map[string]string{
			"web/Button.tsx": "export const Button = () => '<button>Go</button>'\n",
		}
		trunkEdits := map[string]string{
			"README.md":        "# Demo updated\n",
			"scripts/pin.json": "{\"version\":2}\n",
		}
		j, candBase, candCommit, acceptedCommit := setupScenario(t, taskEdits, trunkEdits, taskEdits)

		_, _, _, status := j.lookupCandidateEvidence(context.Background(), j.git(), candBase, candCommit, acceptedCommit, "browser", j.view.control.Plugins)
		if status != evidenceFound {
			t.Fatalf("expected evidenceFound across unrelated trunk rebase, got status=%v", status)
		}
		lines := j.formatCandidateEvidence(context.Background(), candCommit, acceptedCommit, caps)
		if len(lines) != 1 {
			t.Fatalf("expected 1 evidence line, got %d: %v", len(lines), lines)
		}
		if !strings.Contains(lines[0], "Browser evidence receipt: VERIFIED") {
			t.Fatalf("expected VERIFIED across unrelated trunk rebase, got: %s", lines[0])
		}
	})

	t.Run("trunk commit touching browser-plugin-matched file marks receipt STALE with merge guidance", func(t *testing.T) {
		t.Parallel()
		taskEdits := map[string]string{
			"web/Button.tsx": "export const Button = () => '<button>Go</button>'\n",
		}
		trunkEdits := map[string]string{
			"web/Header.tsx": "export const Header = () => '<header>New</header>'\n",
		}
		j, candBase, candCommit, acceptedCommit := setupScenario(t, taskEdits, trunkEdits, taskEdits)

		_, _, _, status := j.lookupCandidateEvidence(context.Background(), j.git(), candBase, candCommit, acceptedCommit, "browser", j.view.control.Plugins)
		if status != evidenceStale {
			t.Fatalf("expected evidenceStale when trunk modified browser-matched file, got status=%v", status)
		}
		lines := j.formatCandidateEvidence(context.Background(), candCommit, acceptedCommit, caps)
		if len(lines) != 1 {
			t.Fatalf("expected 1 evidence line, got %d: %v", len(lines), lines)
		}
		if !strings.Contains(lines[0], "Browser evidence receipt: STALE") {
			t.Fatalf("expected STALE when trunk modified browser-matched file, got: %s", lines[0])
		}
		if !strings.Contains(lines[0], "git fetch origin && git merge origin/main") {
			t.Fatalf("expected STALE line to include merge guidance, got: %s", lines[0])
		}
	})

	t.Run("trunk commit overlapping task own non-browser changed file marks receipt STALE with merge guidance", func(t *testing.T) {
		t.Parallel()
		taskEdits := map[string]string{
			"web/Button.tsx":   "export const Button = () => '<button>Go</button>'\n",
			"scripts/tool.txt": "line1-task\nline2\n",
		}
		trunkEdits := map[string]string{
			"scripts/tool.txt": "line1\nline2-trunk\n",
		}
		candEdits := map[string]string{
			"web/Button.tsx":   "export const Button = () => '<button>Go</button>'\n",
			"scripts/tool.txt": "line1-task\nline2-trunk\n",
		}
		j, candBase, candCommit, acceptedCommit := setupScenario(t, taskEdits, trunkEdits, candEdits)

		_, _, _, status := j.lookupCandidateEvidence(context.Background(), j.git(), candBase, candCommit, acceptedCommit, "browser", j.view.control.Plugins)
		if status != evidenceStale {
			t.Fatalf("expected evidenceStale when trunk modified overlapping task file, got status=%v", status)
		}
		lines := j.formatCandidateEvidence(context.Background(), candCommit, acceptedCommit, caps)
		if len(lines) != 1 {
			t.Fatalf("expected 1 evidence line, got %d: %v", len(lines), lines)
		}
		if !strings.Contains(lines[0], "Browser evidence receipt: STALE") {
			t.Fatalf("expected STALE when trunk modified overlapping task file, got: %s", lines[0])
		}
		if !strings.Contains(lines[0], "git fetch origin && git merge origin/main") {
			t.Fatalf("expected STALE line to include merge guidance, got: %s", lines[0])
		}
	})

	t.Run("missing or invalid candidate base fails closed to STALE", func(t *testing.T) {
		t.Parallel()
		taskEdits := map[string]string{
			"web/Button.tsx": "export const Button = () => '<button>Go</button>'\n",
		}
		trunkEdits := map[string]string{
			"README.md": "# Demo updated\n",
		}
		j, _, candCommit, acceptedCommit := setupScenario(t, taskEdits, trunkEdits, taskEdits)
		j.record.Candidate.Base = ""

		_, _, _, status := j.lookupCandidateEvidence(context.Background(), j.git(), "", candCommit, acceptedCommit, "browser", j.view.control.Plugins)
		if status != evidenceStale {
			t.Fatalf("expected fail-closed evidenceStale when candBase is empty, got status=%v", status)
		}
		_, _, _, statusBad := j.lookupCandidateEvidence(context.Background(), j.git(), "0000000000000000000000000000000000000000", candCommit, acceptedCommit, "browser", j.view.control.Plugins)
		if statusBad != evidenceStale {
			t.Fatalf("expected fail-closed evidenceStale on git diff error, got status=%v", statusBad)
		}
		lines := j.formatCandidateEvidence(context.Background(), candCommit, acceptedCommit, caps)
		if len(lines) != 1 {
			t.Fatalf("expected 1 evidence line, got %d: %v", len(lines), lines)
		}
		if !strings.Contains(lines[0], "Browser evidence receipt: STALE") {
			t.Fatalf("expected fail-closed STALE when candBase is empty, got: %s", lines[0])
		}
	})
}
