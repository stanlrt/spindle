package dispatch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/lifecycle"
	"github.com/stanlrt/spindle/internal/session/fake"
)

func TestAddSpecSanityDecisionsAndMarkers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := newWorld(t)
	r := w.open()

	t.Run("missing Decisions refused unless AllowOpen", func(t *testing.T) {
		dir := plan{id: "no-decisions", spec: "# No decisions\n\nJust prose.\n"}.write(t)
		for _, checkOnly := range []bool{true, false} {
			_, err := r.Add(ctx, AddRequest{Dirs: []string{dir}, Check: checkOnly, SkipCheckVerify: true})
			var draftErr *DraftError
			if !errors.As(err, &draftErr) || !strings.Contains(err.Error(), "## Decisions") || !strings.Contains(err.Error(), "--allow-open") {
				t.Fatalf("check=%v: err = %v, want DraftError mentioning ## Decisions and --allow-open", checkOnly, err)
			}
		}
		if _, err := r.Add(ctx, AddRequest{Dirs: []string{dir}, Check: true, AllowOpen: true, SkipCheckVerify: true}); err != nil {
			t.Fatalf("AllowOpen check failed: %v", err)
		}
	})

	t.Run("unresolved markers refused with line number unless AllowOpen", func(t *testing.T) {
		for _, tc := range []struct {
			id   string
			spec string
			want string
		}{
			{"has-tbd", "# Spec\n\nPort is TBD.\n\n## Decisions\n- A.\n", "TBD"},
			{"has-oq", "# Spec\n\nOPEN QUESTION: pick format\n\n## Decisions\n- A.\n", "OPEN QUESTION"},
			{"has-todo", "# Spec\n\nTODO: decide timeout\n\n## Decisions\n- A.\n", "TODO:"},
			{"has-fixme", "# Spec\n\nFIXME: broken assumption\n\n## Decisions\n- A.\n", "FIXME:"},
			{"has-qqq", "# Spec\n\nTimeout: ???\n\n## Decisions\n- A.\n", "???"},
		} {
			dir := plan{id: tc.id, spec: tc.spec}.write(t)
			_, err := r.Add(ctx, AddRequest{Dirs: []string{dir}, Check: true, SkipCheckVerify: true})
			var draftErr *DraftError
			if !errors.As(err, &draftErr) || !strings.Contains(err.Error(), "spec.md:3") || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("%s: err = %v, want DraftError citing spec.md:3 and %q", tc.id, err, tc.want)
			}
			if _, err := r.Add(ctx, AddRequest{Dirs: []string{dir}, Check: true, AllowOpen: true, SkipCheckVerify: true}); err != nil {
				t.Errorf("%s with AllowOpen: %v", tc.id, err)
			}
		}
	})

	t.Run("markers in fenced blocks, inline code, and normal todo prose pass", func(t *testing.T) {
		spec := "# Todo manager\n\nManage todo-list items and reject `TODO:` or `TBD` tokens.\n\n```txt\nTBD\nTODO: sample\n???\n```\n\n## Decisions\n\n- Keep todo_id stable.\n"
		dir := plan{id: "todo-app", spec: spec}.write(t)
		if _, err := r.Add(ctx, AddRequest{Dirs: []string{dir}, Check: true, SkipCheckVerify: true}); err != nil {
			t.Fatalf("valid prose/code spec failed: %v", err)
		}
	})

	t.Run("stub tasks without spec.md pass", func(t *testing.T) {
		stub := filepath.Join(t.TempDir(), "future-stub")
		write(t, filepath.Join(stub, "task.toml"), "title = \"Future stub\"\n")
		if _, err := r.Add(ctx, AddRequest{Dirs: []string{stub}, Check: true, SkipCheckVerify: true}); err != nil {
			t.Fatalf("stub task failed: %v", err)
		}
	})
}

func TestAddReferencedSpindleArtifactMustExistOnTrunk(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := newWorld(t)
	r := w.open()

	// Create an untracked local mockup file under docs/spindle/ui/mocks/home.html.
	localMock := "docs/spindle/ui/mocks/home.html"
	write(t, filepath.Join(w.Repo, filepath.FromSlash(localMock)), "<h1>Mock</h1>\n")

	spec := "# UI redesign\n\nFollow [mockup](" + localMock + ").\n\n## Decisions\n\n- Match mockup.\n"
	dir := plan{id: "ui-redesign", spec: spec}.write(t)

	// Untracked local file not on trunk -> refused!
	_, err := r.Add(ctx, AddRequest{Dirs: []string{dir}, Check: true, SkipCheckVerify: true})
	var draftErr *DraftError
	if !errors.As(err, &draftErr) || !strings.Contains(err.Error(), localMock) || !strings.Contains(err.Error(), "not committed on trunk") {
		t.Fatalf("uncommitted local artifact: err = %v, want DraftError mentioning %s and not committed on trunk", err, localMock)
	}

	// Once committed and pushed to trunk, task add succeeds!
	w.push(localMock, "<h1>Mock</h1>\n")
	if _, err := r.Add(ctx, AddRequest{Dirs: []string{dir}, Check: true, SkipCheckVerify: true}); err != nil {
		t.Fatalf("committed artifact should pass: %v", err)
	}

	// A file included inside the task draft itself passes even before commit.
	draftWithAsset := plan{
		id:   "self-contained",
		spec: "# Self contained\n\nSee `docs/spindle/tasks/self-contained/notes.md`.\n\n## Decisions\n\n- Bundled.\n",
	}.write(t)
	write(t, filepath.Join(draftWithAsset, "notes.md"), "extra\n")
	// Even if a stray local copy exists, it's part of the draft's own files so it passes.
	write(t, filepath.Join(w.Repo, "docs/spindle/tasks/self-contained/notes.md"), "extra\n")
	if _, err := r.Add(ctx, AddRequest{Dirs: []string{draftWithAsset}, Check: true, SkipCheckVerify: true}); err != nil {
		t.Fatalf("artifact bundled in draft should pass: %v", err)
	}
	_ = os.RemoveAll(filepath.Join(w.Repo, "docs/spindle/tasks/self-contained"))

	// Referencing a docs/spindle/... path that does NOT exist locally (e.g. a future file) passes.
	futureDir := plan{
		id:   "future-doc",
		spec: "# Future doc\n\nWill create `docs/spindle/future/guide.md`.\n\n## Decisions\n\n- New file.\n",
	}.write(t)
	if _, err := r.Add(ctx, AddRequest{Dirs: []string{futureDir}, Check: true, SkipCheckVerify: true}); err != nil {
		t.Fatalf("non-local future reference should pass: %v", err)
	}
}

func TestAddPluginAdmitHookUXEndToEnd(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pluginsDir, err := filepath.Abs(filepath.Join("..", "..", "plugins"))
	if err != nil {
		t.Fatal(err)
	}
	ctrl := control + "\n[plugins]\ndirs = [" + strconvQuote(pluginsDir) + "]\n"
	w := newWorld(t,
		controlFile, ctrl,
		"web/App.tsx", "export function App() { return null }\n",
		"docs/spindle/ui-card/mocks/card.html", "<div>Card</div>\n",
	)
	r := w.open()

	// 1. UI task touching web/Card.tsx without mockups or decline -> blocked by plugin ux!
	missingMock := plan{
		id:      "ui-card",
		touches: "web/Card.tsx",
		spec:    "# UI card\n\nBuild a card component.\n\n## Decisions\n\n- Use CSS grid.\n",
	}.write(t)
	_, err = r.Add(ctx, AddRequest{Dirs: []string{missingMock}, Check: true, SkipCheckVerify: true})
	var draftErr *DraftError
	if !errors.As(err, &draftErr) || !strings.Contains(err.Error(), "plugin ux:") || !strings.Contains(err.Error(), "mockups") {
		t.Fatalf("UI task missing mockups: err = %v, want DraftError from plugin ux", err)
	}

	// 2. Wildcard glob touches = ["web/**"] expands against tracked web/App.tsx -> also caught by plugin ux!
	wildcardUI := plan{
		id:      "ui-sweep",
		touches: "web/**",
		spec:    "# UI sweep\n\nPolish spacing.\n\n## Decisions\n\n- Tighter padding.\n",
	}.write(t)
	_, err = r.Add(ctx, AddRequest{Dirs: []string{wildcardUI}, Check: true, SkipCheckVerify: true})
	if !errors.As(err, &draftErr) || !strings.Contains(err.Error(), "plugin ux:") {
		t.Fatalf("wildcard web/** UI task missing mockups: err = %v, want DraftError from plugin ux", err)
	}

	// 3. UI task referencing committed mockup passes!
	withMock := plan{
		id:      "ui-card-mock",
		touches: "web/Card.tsx",
		spec:    "# UI card\n\nMatch `docs/spindle/ui-card/mocks/card.html`.\n\n## Decisions\n\n- Match approved mockup.\n",
	}.write(t)
	if _, err := r.Add(ctx, AddRequest{Dirs: []string{withMock}, Check: true, SkipCheckVerify: true}); err != nil {
		t.Fatalf("UI task with mockup failed: %v", err)
	}

	// 4. UI task recording "mockups declined" in ## Decisions passes!
	withDecline := plan{
		id:      "ui-card-copy",
		touches: "web/Card.tsx",
		spec:    "# UI card copy\n\nFix button label.\n\n## Decisions\n\n- Mockups declined: copy-only change.\n",
	}.write(t)
	if _, err := r.Add(ctx, AddRequest{Dirs: []string{withDecline}, Check: true, SkipCheckVerify: true}); err != nil {
		t.Fatalf("UI task with mockups declined failed: %v", err)
	}

	// 5. Non-UI task (app.txt) does NOT invoke ux admit and passes cleanly!
	nonUI := plan{
		id:      "backend-only",
		touches: "app.txt",
		spec:    "# Backend\n\nUpdate app.txt.\n\n## Decisions\n\n- Keep format.\n",
	}.write(t)
	if _, err := r.Add(ctx, AddRequest{Dirs: []string{nonUI}, Check: true, SkipCheckVerify: true}); err != nil {
		t.Fatalf("non-UI task failed: %v", err)
	}

	// 6. Large repo (>300 non-UI files sorting before zzz/App.tsx) with touches = ["**"]
	// still matches ux admit with 100% recall!
	largeFiles := make([]string, 0, 620)
	largeFiles = append(largeFiles, controlFile, ctrl)
	for i := range 300 {
		largeFiles = append(largeFiles, fmt.Sprintf("aaa/pkg%03d/file.txt", i), "x\n")
	}
	largeFiles = append(largeFiles, "zzz/App.tsx", "export const App = () => null\n")
	wLarge := newWorld(t, largeFiles...)
	sweep := plan{
		id:      "large-sweep",
		touches: "**",
		spec:    "# Large sweep\n\nTouch everything.\n\n## Decisions\n\n- Update styles.\n",
	}.write(t)
	_, err = wLarge.open().Add(ctx, AddRequest{Dirs: []string{sweep}, Check: true, SkipCheckVerify: true})
	if !errors.As(err, &draftErr) || !strings.Contains(err.Error(), "plugin ux:") {
		t.Fatalf("large-repo ** sweep missing mockups: err = %v, want DraftError from plugin ux", err)
	}
}

func strconvQuote(s string) string {
	return `"` + strings.ReplaceAll(filepath.ToSlash(s), `"`, `\"`) + `"`
}

func TestAcceptGateValidationAndTierExecution(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("unknown accept.gate refused at task add time", func(t *testing.T) {
		t.Parallel()
		w := newWorld(t)
		r := w.open()

		dir := filepath.Join(t.TempDir(), "bad-gate")
		write(t, filepath.Join(dir, "task.toml"), `title = "Bad gate"
touches = ["a.txt"]

[[accept]]
rule = "passes nonexistent gate"
gate = "nonexistent"
deliverable = true
`)
		write(t, filepath.Join(dir, "spec.md"), "# Bad gate\n\n## Decisions\n\n- None.\n")

		for _, checkOnly := range []bool{true, false} {
			_, err := r.Add(ctx, AddRequest{Dirs: []string{dir}, Check: checkOnly, SkipCheckVerify: true})
			var draftErr *DraftError
			if !errors.As(err, &draftErr) || !strings.Contains(err.Error(), `unknown gate "nonexistent"`) {
				t.Fatalf("check=%v: err = %v, want DraftError mentioning unknown gate \"nonexistent\"", checkOnly, err)
			}
		}

		// Also refuse tier name "affected" when [gates].affected is NOT configured.
		dirTier := filepath.Join(t.TempDir(), "unconfigured-tier")
		write(t, filepath.Join(dirTier, "task.toml"), `title = "Unconfigured tier"
touches = ["a.txt"]

[[accept]]
rule = "affected tier passes"
gate = "affected"
deliverable = true
`)
		write(t, filepath.Join(dirTier, "spec.md"), "# Unconfigured tier\n\n## Decisions\n\n- None.\n")
		_, err := r.Add(ctx, AddRequest{Dirs: []string{dirTier}, Check: true, SkipCheckVerify: true})
		var draftErr *DraftError
		if !errors.As(err, &draftErr) || !strings.Contains(err.Error(), `unknown gate "affected"`) {
			t.Fatalf("unconfigured affected tier: err = %v, want DraftError mentioning unknown gate \"affected\"", err)
		}
	})

	t.Run("configured [gates].affected accepted at add and runs cleanly in serve", func(t *testing.T) {
		t.Parallel()
		affectedLog := filepath.Join(t.TempDir(), "affected.log")
		fullLog := filepath.Join(t.TempDir(), "full.log")
		ctrl := fmt.Sprintf(`max_tasks = 2
merge = "auto"

[profiles.big]
harness = "fake"

[gates]
affected = "echo $SPINDLE_TIER >> %s && grep -qx ready feature.txt"
full = "echo $SPINDLE_TIER >> %s && test -f feature.txt"
`, affectedLog, fullLog)

		w := newWorld(t, controlFile, ctrl)
		w.EnableDirectLand = true
		w.save()

		dir := filepath.Join(t.TempDir(), "tier-gate-task")
		write(t, filepath.Join(dir, "task.toml"), `title = "Use affected tier gate"
touches = ["feature.txt"]

[[accept]]
rule = "affected tier passes"
gate = "affected"
deliverable = true

[[accept]]
rule = "full tier passes"
gate = "full"
`)
		write(t, filepath.Join(dir, "spec.md"), "# Tier gate task\n\n## Decisions\n\n- Use repo tiers.\n")

		// Check & add must both succeed!
		if _, err := w.open().Add(ctx, AddRequest{Dirs: []string{dir}, Check: true, SkipCheckVerify: true}); err != nil {
			t.Fatalf("Add --check with configured tier gates: %v", err)
		}
		if _, err := w.open().Add(ctx, AddRequest{Dirs: []string{dir}, SkipCheckVerify: true}); err != nil {
			t.Fatalf("Add with configured tier gates: %v", err)
		}

		// Builder commits feature.txt with "ready" and reports both accept rules.
		rep := `summary = "add feature"
interface = "feature.txt"
not_done = "None"

[[evidence]]
rule = "affected tier passes"
proof = "ran affected"

[[evidence]]
rule = "full tier passes"
proof = "ran full"
`
		w.play("tier-gate-task", w.script([]fake.Step{
			fake.Commit("feature.txt", "ready\n"),
			fake.Write(reportFile, rep),
			fake.Claim(w.spindle("task", "finish", "--report", reportFile)...),
			w.hookStop(),
		}))

		serveCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
		defer cancel()
		if err := w.open().ServeUntilDone(serveCtx); err != nil {
			t.Fatalf("ServeUntilDone: %v", err)
		}

		// Task must have landed cleanly (zero "not on trunk" gate error or retry loop)!
		w.fetch()
		if got := w.git("show", "origin/main:feature.txt"); got != "ready" {
			t.Fatalf("origin/main:feature.txt = %q, want ready", got)
		}
		// Verify SPINDLE_TIER=affected actually ran and [gates].full ran once (deduped)!
		affData, err := os.ReadFile(affectedLog)
		if err != nil || !strings.Contains(string(affData), "affected") {
			t.Errorf("affected log = %q, err=%v; want SPINDLE_TIER=affected", string(affData), err)
		}
		fullData, err := os.ReadFile(fullLog)
		if err != nil {
			t.Fatalf("read full log: %v", err)
		}
		fullRuns := strings.Fields(string(fullData))
		if len(fullRuns) != 1 || fullRuns[0] != "full" {
			t.Errorf("full tier ran %d times (%v), want 1 deduped run with SPINDLE_TIER=full", len(fullRuns), fullRuns)
		}
		// Ensure no gate error event was logged.
		for _, e := range w.log("tier-gate-task") {
			if strings.Contains(string(e.With), string(lifecycle.EventGateError)) {
				t.Errorf("unexpected gate_error event: %+v", e)
			}
		}
	})

	t.Run("failing accept.gate tier runs once without duplicate failure entries", func(t *testing.T) {
		t.Parallel()
		affectedLog := filepath.Join(t.TempDir(), "affected-fail.log")
		fullLog := filepath.Join(t.TempDir(), "full-fail.log")
		ctrl := fmt.Sprintf(`max_tasks = 2
merge = "auto"

[profiles.big]
harness = "fake"

[gates]
affected = "echo $(cat feature.txt) >> %s && grep -qx fixed feature.txt"
full = "echo $(cat feature.txt) >> %s && grep -qx fixed feature.txt"
`, affectedLog, fullLog)

		w := newWorld(t, controlFile, ctrl)
		w.EnableReview = true
		w.EnableDirectLand = true
		w.save()

		dir := filepath.Join(t.TempDir(), "fail-once")
		write(t, filepath.Join(dir, "task.toml"), `title = "Failing tier gate runs once"
touches = ["feature.txt"]

[[accept]]
rule = "affected tier passes"
gate = "affected"
deliverable = true
`)
		write(t, filepath.Join(dir, "spec.md"), "# Fail once\n\n## Decisions\n\n- Verify single run.\n")
		if _, err := w.open().Add(ctx, AddRequest{Dirs: []string{dir}, SkipCheckVerify: true}); err != nil {
			t.Fatalf("Add: %v", err)
		}

		rep := `summary = "update feature"
interface = "feature.txt"
not_done = "None"

[[evidence]]
rule = "affected tier passes"
proof = "checked"
`
		// First turn commits broken feature.txt ("broken") -> fails gate "affected" once.
		// Second turn commits "fixed" -> passes!
		w.play("fail-once",
			w.script([]fake.Step{
				fake.Commit("feature.txt", "broken\n"),
				fake.Write(reportFile, rep),
				fake.Claim(w.spindle("task", "finish", "--report", reportFile)...),
				w.hookStop(),
			}),
			w.script([]fake.Step{
				fake.Commit("feature.txt", "fixed\n"),
				fake.Write(reportFile, rep),
				fake.Claim(w.spindle("task", "finish", "--report", reportFile)...),
				w.hookStop(),
			}),
		)
		w.playReviewer("fail-once", w.reviewScript(reviewTOML("pass", "full", []string{"feature.txt"}, nil, nil)))

		serveCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
		defer cancel()
		if err := w.open().ServeUntilDone(serveCtx); err != nil {
			t.Fatalf("ServeUntilDone: %v", err)
		}

		// Builder turn 2 should have received exactly ONE failure line for gate affected (no duplicate!).
		runs := w.runs("fail-once")
		if len(runs) != 2 {
			t.Fatalf("expected 2 builder runs, got %d", len(runs))
		}
		if cnt := strings.Count(runs[1].Texts[0], "gate affected"); cnt != 1 {
			t.Errorf("builder turn 2 report mentioned 'gate affected' %d times, want 1:\n%s", cnt, runs[1].Texts[0])
		}
		// On the failing attempt ("broken"), affected must have run ONCE (not twice!).
		affData, err := os.ReadFile(affectedLog)
		if err != nil {
			t.Fatal(err)
		}
		brokenRuns := 0
		for _, tok := range strings.Fields(string(affData)) {
			if tok == "broken" {
				brokenRuns++
			}
		}
		if brokenRuns != 1 {
			t.Errorf("affected tier ran %d times on failing attempt (all runs: %q), want 1 (no double-run on fail)", brokenRuns, strings.TrimSpace(string(affData)))
		}
	})
}
