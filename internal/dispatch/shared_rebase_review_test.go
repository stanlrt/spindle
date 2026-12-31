package dispatch

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/gate"
	"github.com/stanlrt/spindle/internal/lifecycle"
	"github.com/stanlrt/spindle/internal/mergepolicy"
	"github.com/stanlrt/spindle/internal/session/fake"
)

func waitForFileLines(t *testing.T, path string, want int) {
	t.Helper()
	deadline := time.Now().Add(testLimit)
	for time.Now().Before(deadline) {
		if data, err := os.ReadFile(path); err == nil {
			if len(strings.Fields(string(data))) >= want {
				return
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %d lines in %s", want, path)
}

func countFileLines(t *testing.T, path string) int {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	return len(strings.Fields(string(data)))
}

func TestSharedPatchHashPolicyEligibility(t *testing.T) {
	ctrl, err := parseControl([]byte(`
shared = [
	"internal/flags/flags.go",
	"db/migrations/001.sql",
	"auth/login.go",
	"billing/charge.go",
	"custom/ask.go",
	"custom/dual.go",
	"docs/notes.md",
	".spindle.toml",
	".claude/settings.json",
	"scripts/check.sh",
]
merge = "by-type"

[types.login]
paths = ["auth/**"]
merge = "auto"

[types.payments]
paths = ["billing/**"]
merge = "auto"

[types.migrations]
paths = ["db/**"]
merge = "ask"

[types.custom-ask]
means = "Sensitive ask type"
paths = ["custom/ask.go"]
merge = "ask"

[types.custom-dual]
means = "Dual vendor type"
paths = ["custom/dual.go"]
merge = "auto"
dual_vendor = true

[types.docs]
means = "Docs changes"
paths = ["docs/**"]
merge = "auto"
`))
	if err != nil {
		t.Fatal(err)
	}
	v := &view{
		control: ctrl,
		gates: []gate.Gate{
			{Name: "lint", Owns: []string{"scripts/check.sh"}},
		},
	}
	key, usePatchHash := sharedPatchHashPolicy(v)
	if key == "" || usePatchHash == nil {
		t.Fatal("expected non-empty policy key and predicate")
	}
	cases := []struct {
		path string
		want bool
	}{
		{"internal/flags/flags.go", true},
		{"docs/notes.md", true},
		{"nonshared/other.go", false},
		{"db/migrations/001.sql", false}, // migrations sensitive
		{"auth/login.go", false},         // login sensitive even if merge = auto
		{"billing/charge.go", false},     // payments sensitive even if merge = auto
		{"custom/ask.go", false},         // merge = ask
		{"custom/dual.go", false},        // dual_vendor = true
		{".spindle.toml", false},         // control file
		{".claude/settings.json", false}, // gateFilesForPolicy hook file
		{".gitlab-ci.yml", false},        // gateFilesForPolicy CI file
		{".circleci/config.yml", false},  // gateFilesForPolicy CI file
		{"ci/build.sh", false},           // gateFilesForPolicy CI file
		{"scripts/check.sh", false},      // trunk gate owns file
		{"docs/spindle/gates/lint/gate.toml", false},
	}
	for _, tc := range cases {
		if got := usePatchHash(tc.path); got != tc.want {
			t.Errorf("usePatchHash(%q) = %v, want %v", tc.path, got, tc.want)
		}
	}
	if _, fn := sharedPatchHashPolicy(nil); fn != nil {
		t.Errorf("expected nil predicate for nil view")
	}
	// Repo-wide dual_vendor = true disables patch-hunk hashing.
	vDual := &view{control: ctrl}
	vDual.control.Review.DualVendor = true
	if k, fn := sharedPatchHashPolicy(vDual); k != "" || fn != nil {
		t.Errorf("expected nil policy for repo-wide dual_vendor = true, got key=%q fn=%v", k, fn != nil)
	}
	// Top-level merge = "ask" disables patch-hunk hashing.
	vAsk := &view{control: ctrl}
	vAsk.control.Policy.Merge = mergepolicy.Ask
	if k, fn := sharedPatchHashPolicy(vAsk); k != "" || fn != nil {
		t.Errorf("expected nil policy for top-level merge = ask, got key=%q fn=%v", k, fn != nil)
	}
	if isSensitiveMergeType(mergepolicy.Type{Name: "docs", Merge: mergepolicy.Auto}) {
		t.Errorf("docs auto type should not be sensitive")
	}
}

// TestSharedFileCleanRebasePreservesReviewAndRerunsGates verifies the core
// v0.1.2 invariant end-to-end:
//   - Two concurrent edits hit a normal `shared` file in non-overlapping regions.
//   - Task B finishes review on base1 after trunk moves on the shared file.
//   - Task B rebuilds its candidate via clean 3-way merge, RE-RUNS post-rebase
//     gates on the new trunk, and lands with ZERO second LLM end review.
func TestSharedFileCleanRebasePreservesReviewAndRerunsGates(t *testing.T) {
	t.Parallel()
	const baseFlags = "package flags\n\n// line 03\n// line 04\n// line 05\n// line 06\n// line 07\n// line 08\n// line 09\n// line 10\n// line 11\n// line 12\n// line 13\n// line 14\n// line 15\n// line 16\n// line 17\n// line 18\nconst FlagB = false\n"
	const editedB = "package flags\n\n// line 03\n// line 04\n// line 05\n// line 06\n// line 07\n// line 08\n// line 09\n// line 10\n// line 11\n// line 12\n// line 13\n// line 14\n// line 15\n// line 16\n// line 17\n// line 18\nconst FlagB = true\n"
	const trunkEditA = "package flags\n\nconst FlagA = true\n// line 03\n// line 04\n// line 05\n// line 06\n// line 07\n// line 08\n// line 09\n// line 10\n// line 11\n// line 12\n// line 13\n// line 14\n// line 15\n// line 16\n// line 17\n// line 18\nconst FlagB = false\n"

	tmp := t.TempDir()
	gateLog := filepath.Join(tmp, "gate-runs.log")
	reviewLog := filepath.Join(tmp, "review-runs.log")
	proceedFile := filepath.Join(tmp, "proceed")

	ctrl := fmt.Sprintf(`
max_tasks = 2
merge = "by-type"
shared = ["internal/flags/flags.go"]

[gates]
full = "git rev-parse HEAD >> '%s'"

[profiles.big]
harness = "fake"
`, gateLog)
	w := newPR5World(t, ctrl, "internal/flags/flags.go", baseFlags)

	w.play("b", w.script([]fake.Step{
		fake.Commit("internal/flags/flags.go", editedB),
	}, w.finish("added FlagB")))

	// Queue ONLY ONE reviewer script. Pause inside it until the test pushes
	// Task A's non-overlapping edit to the shared file onto trunk.
	w.playReviewer("b", w.script([]fake.Step{
		fake.Exec("sh", "-c", fmt.Sprintf("echo 1 >> '%s'", reviewLog)),
		fake.Await(proceedFile),
		fake.Write(reviewReportFile, reviewTOML("pass", "full", []string{"internal/flags/flags.go"}, nil, nil)),
		fake.Claim(w.spindle("task", "finish", "--report", reviewReportFile)...),
		w.hookStop(),
	}))

	w.add(plan{id: "b", touches: "internal/flags/**"})
	w.serve()

	// Wait until reviewer #1 is running on base1, then push Task A's edit to
	// the shared file onto trunk and let reviewer #1 finish.
	waitForFileLines(t, reviewLog, 1)
	w.push("internal/flags/flags.go", trunkEditA)
	write(t, proceedFile, "go\n")

	w.landed("b")

	if got := countFileLines(t, reviewLog); got != 1 {
		t.Fatalf("reviewer ran %d times, want 1 (clean shared-file rebase must preserve passing end review)", got)
	}
	rawGateRuns, err := os.ReadFile(gateLog)
	if err != nil {
		t.Fatalf("read gate log: %v", err)
	}
	gateLines := strings.Fields(string(rawGateRuns))
	if len(gateLines) < 2 {
		t.Fatalf("post-rebase gate ran %d time(s) (%v), want >= 2 (gates must still re-run on the new trunk)", len(gateLines), gateLines)
	}
	if gateLines[0] == gateLines[len(gateLines)-1] {
		t.Fatalf("expected post-rebase gate to run on a new rebased commit, got identical commits %v", gateLines)
	}
	// Verify the landed trunk contains BOTH Task A's FlagA and Task B's FlagB.
	w.fetch()
	landedContent := w.git("show", "origin/main:internal/flags/flags.go")
	if !strings.Contains(landedContent, "const FlagA = true") || !strings.Contains(landedContent, "const FlagB = true") {
		t.Fatalf("landed shared file missing merged edits:\n%s", landedContent)
	}
}

// TestSensitiveAndNonSharedFileRebaseTriggersRereview verifies that when a
// `shared` file ALSO matches a sensitive merge-policy type (e.g. migrations or
// dual_vendor = true) or is a non-shared file, a trunk move on that file
// changes ReviewKey and triggers a second end review.
func TestSensitiveAndNonSharedFileRebaseTriggersRereview(t *testing.T) {
	t.Parallel()
	const baseFile = "line 01\nline 02\nline 03\nline 04\nline 05\nline 06\nline 07\nline 08\nline 09\nline 10\n"
	const editB = "line 01\nline 02\nline 03\nline 04\nline 05\nline 06\nline 07\nline 08\nline 09\nline 10-b\n"
	const trunkA = "line 00-a\nline 01\nline 02\nline 03\nline 04\nline 05\nline 06\nline 07\nline 08\nline 09\nline 10\n"

	cases := []struct {
		name         string
		ctrl         string
		file         string
		touches      string
		extraAnswers map[string]string
		needsApprove bool
		wantReviews  int
	}{
		{
			name: "shared file matching sensitive migrations type",
			ctrl: `
max_tasks = 2
merge = "by-type"
shared = ["db/schema.sql"]
[types.migrations]
paths = ["db/**"]
merge = "ask"
[profiles.big]
harness = "fake"
`,
			file:         "db/schema.sql",
			touches:      "db/**",
			extraAnswers: map[string]string{"type/migrations": ""},
			needsApprove: true,
			wantReviews:  2,
		},
		{
			name: "shared file matching dual_vendor type",
			ctrl: `
max_tasks = 2
merge = "by-type"
shared = ["core/critical.go"]
[types.critical]
means = "Critical runtime path"
paths = ["core/**"]
merge = "auto"
dual_vendor = true
[review]
cross_vendor = "prefer"
[profiles.big]
harness = "fake"
vendor = "v1"
[profiles.second]
harness = "fake"
vendor = "v2"
`,
			file:         "core/critical.go",
			touches:      "core/**",
			extraAnswers: map[string]string{"type/critical": ""},
			wantReviews:  4, // 2 vendor passes x 2 review rounds
		},
		{
			name: "non-shared file modified on trunk",
			ctrl: `
max_tasks = 2
merge = "by-type"
shared = ["other/file.go"]
[profiles.big]
harness = "fake"
`,
			file:        "app/main.go",
			touches:     "app/**",
			wantReviews: 2,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tmp := t.TempDir()
			reviewLog := filepath.Join(tmp, "review-runs.log")
			proceedFile := filepath.Join(tmp, "proceed")

			w := newPR5World(t, tc.ctrl, tc.file, baseFile)
			w.play("b", w.script([]fake.Step{
				fake.Commit(tc.file, editB),
			}, w.finish("updated "+tc.file)))

			firstReview := w.script([]fake.Step{
				fake.Exec("sh", "-c", fmt.Sprintf("echo 1 >> '%s'", reviewLog)),
				fake.Await(proceedFile),
				fake.Write(reviewReportFile, reviewTOML("pass", "full", []string{tc.file}, tc.extraAnswers, nil)),
				fake.Claim(w.spindle("task", "finish", "--report", reviewReportFile)...),
				w.hookStop(),
			})
			nextReview := w.script([]fake.Step{
				fake.Exec("sh", "-c", fmt.Sprintf("echo 1 >> '%s'", reviewLog)),
				fake.Write(reviewReportFile, reviewTOML("pass", "full", []string{tc.file}, tc.extraAnswers, nil)),
				fake.Claim(w.spindle("task", "finish", "--report", reviewReportFile)...),
				w.hookStop(),
			})
			w.playReviewer("b", firstReview, nextReview, nextReview, nextReview)

			w.add(plan{id: "b", touches: tc.touches})
			w.serve()

			waitForFileLines(t, reviewLog, 1)
			w.push(tc.file, trunkA)
			write(t, proceedFile, "go\n")

			if tc.needsApprove {
				r1 := w.reaches("b", lifecycle.MergeReady)
				firstKey := r1.Candidate.ReviewKey
				w.approve("b")
				// Stale base -> rebuilds -> ReviewKey changes -> re-reviews and waits for fresh approval.
				w.when("b", "re-reviewed with new ReviewKey", func(r lifecycle.Record) bool {
					return r.State == lifecycle.MergeReady && r.Candidate != nil && r.Candidate.ReviewKey != firstKey
				})
				w.approve("b")
			}
			w.landed("b")

			if got := countFileLines(t, reviewLog); got < tc.wantReviews {
				t.Fatalf("reviewer ran %d times, want >= %d (must trigger re-review)", got, tc.wantReviews)
			}
		})
	}
}

// TestSharedFileConflictResolutionTriggersRereview verifies that when a trunk
// edit on a `shared` file overlaps Task B's edit (causing a merge conflict that
// the builder resolves), the changed patch triggers a fresh end review.
func TestSharedFileConflictResolutionTriggersRereview(t *testing.T) {
	t.Parallel()
	const baseFlags = "package flags\n\nconst FlagX = 0\n"
	const editB1 = "package flags\n\nconst FlagX = 2\n"
	const trunkConflict = "package flags\n\nconst FlagX = 1\n"
	const resolvedB2 = "package flags\n\nconst FlagX = 3\n"

	tmp := t.TempDir()
	reviewLog := filepath.Join(tmp, "review-runs.log")
	proceedFile := filepath.Join(tmp, "proceed")

	ctrl := `
max_tasks = 2
merge = "by-type"
shared = ["internal/flags/flags.go"]

[profiles.big]
harness = "fake"
`
	w := newPR5World(t, ctrl, "internal/flags/flags.go", baseFlags)

	// Builder pass 1: commits FlagX = 2.
	// Builder pass 2 (after conflict): merges origin/main, resolves conflict to FlagX = 3, claims again.
	w.play("b",
		w.script([]fake.Step{
			fake.Commit("internal/flags/flags.go", editB1),
		}, w.finish("set FlagX = 2")),
		w.script([]fake.Step{
			fake.Exec("sh", "-c", "git fetch --quiet origin && (git merge --no-edit origin/main || true)"),
			fake.Write("internal/flags/flags.go", resolvedB2),
			fake.Exec("sh", "-c", "git add internal/flags/flags.go && git -c user.name=Builder -c user.email=b@example.com -c commit.gpgsign=false commit --no-edit"),
		}, w.finish("resolved FlagX conflict to 3")),
	)

	w.playReviewer("b",
		w.script([]fake.Step{
			fake.Exec("sh", "-c", fmt.Sprintf("echo 1 >> '%s'", reviewLog)),
			fake.Await(proceedFile),
			fake.Write(reviewReportFile, reviewTOML("pass", "full", []string{"internal/flags/flags.go"}, nil, nil)),
			fake.Claim(w.spindle("task", "finish", "--report", reviewReportFile)...),
			w.hookStop(),
		}),
		w.script([]fake.Step{
			fake.Exec("sh", "-c", fmt.Sprintf("echo 1 >> '%s'", reviewLog)),
			fake.Write(reviewReportFile, reviewTOML("pass", "full", []string{"internal/flags/flags.go"}, nil, nil)),
			fake.Claim(w.spindle("task", "finish", "--report", reviewReportFile)...),
			w.hookStop(),
		}),
	)

	w.add(plan{id: "b", touches: "internal/flags/**"})
	w.serve()

	waitForFileLines(t, reviewLog, 1)
	w.push("internal/flags/flags.go", trunkConflict)
	write(t, proceedFile, "go\n")

	w.landed("b")

	if got := countFileLines(t, reviewLog); got != 2 {
		t.Fatalf("reviewer ran %d times, want 2 (conflict resolution must trigger fresh review)", got)
	}
	w.fetch()
	got := w.git("show", "origin/main:internal/flags/flags.go")
	if got != strings.TrimSpace(resolvedB2) {
		t.Fatalf("landed content = %q, want %q", got, strings.TrimSpace(resolvedB2))
	}
}

// TestMergeReadyRecoversOnSharedPolicyDrift verifies that a MergeReady task
// does NOT deadlock when .spindle.toml's shared list changes on trunk (or when
// a pre-existing Candidate.ReviewKey computed under v0.1.1 strict hashing
// differs from v0.1.2 patch-hunk hashing at the same Base): followGates emits
// EventGatesChanged, job.check refreshes Candidate.ReviewKey, and the task
// re-reviews and lands cleanly.
func TestMergeReadyRecoversOnSharedPolicyDrift(t *testing.T) {
	t.Parallel()
	t.Run("shared list changed on trunk while MergeReady", func(t *testing.T) {
		t.Parallel()
		const baseFlags = "package flags\n\nconst FlagB = false\n"
		const editedB = "package flags\n\nconst FlagB = true\n"
		ctrlBefore := `
max_tasks = 2
merge = "by-type"
shared = ["internal/flags/flags.go"]

[types.custom-wait]
means = "Wait for approval"
paths = ["wait/**"]
merge = "ask"

[profiles.big]
harness = "fake"
`
		// Remove internal/flags/flags.go from shared (changing its ReviewKey format).
		ctrlAfter := `
max_tasks = 2
merge = "by-type"
shared = ["go.sum"]

[types.custom-wait]
means = "Wait for approval"
paths = ["wait/**"]
merge = "ask"

[profiles.big]
harness = "fake"
`
		w := newPR5World(t, ctrlBefore, "internal/flags/flags.go", baseFlags, "wait/flag.txt", "0\n")
		w.play("b", w.script([]fake.Step{
			fake.Commit("internal/flags/flags.go", editedB),
			fake.Commit("wait/flag.txt", "1\n"),
		}, w.finish("updated flags and wait")))
		omitWait := map[string]string{"type/custom-wait": ""}
		w.playReviewer("b",
			w.reviewScript(reviewTOML("pass", "full", []string{"internal/flags/flags.go", "wait/flag.txt"}, omitWait, nil)),
			w.reviewScript(reviewTOML("pass", "full", []string{"internal/flags/flags.go", "wait/flag.txt"}, omitWait, nil)),
		)
		w.add(plan{id: "b", touches: "internal/flags/**, wait/**"})
		w.serve()

		r1 := w.reaches("b", lifecycle.MergeReady)
		firstKey := r1.Candidate.ReviewKey

		// Change .spindle.toml shared list on trunk while b is waiting in MergeReady.
		w.push(controlFile, ctrlAfter)

		// Must NOT deadlock: followGates emits EventGatesChanged -> recheck -> re-review -> new ReviewKey!
		r2 := w.when("b", "recovered from shared policy drift with new ReviewKey", func(r lifecycle.Record) bool {
			return r.State == lifecycle.MergeReady && r.Candidate != nil && r.Candidate.ReviewKey != "" && r.Candidate.ReviewKey != firstKey
		})
		if r2.Candidate.ReviewKey == firstKey {
			t.Fatalf("expected refreshed ReviewKey after shared list drift")
		}
		w.approve("b")
		w.landed("b")
	})

	t.Run("stale Candidate.ReviewKey at same Base (v0.1.1 -> v0.1.2 upgrade)", func(t *testing.T) {
		t.Parallel()
		const baseFlags = "package flags\n\nconst FlagB = false\n"
		const editedB = "package flags\n\nconst FlagB = true\n"
		ctrl := `
max_tasks = 2
merge = "by-type"
shared = ["internal/flags/flags.go"]

[types.custom-wait]
means = "Wait for approval"
paths = ["wait/**"]
merge = "ask"

[profiles.big]
harness = "fake"
`
		w := newPR5World(t, ctrl, "internal/flags/flags.go", baseFlags, "wait/flag.txt", "0\n")
		w.play("b", w.script([]fake.Step{
			fake.Commit("internal/flags/flags.go", editedB),
			fake.Commit("wait/flag.txt", "1\n"),
		}, w.finish("updated flags and wait")))
		omitWait := map[string]string{"type/custom-wait": ""}
		w.playReviewer("b",
			w.reviewScript(reviewTOML("pass", "full", []string{"internal/flags/flags.go", "wait/flag.txt"}, omitWait, nil)),
			w.reviewScript(reviewTOML("pass", "full", []string{"internal/flags/flags.go", "wait/flag.txt"}, omitWait, nil)),
		)
		w.add(plan{id: "b", touches: "internal/flags/**, wait/**"})
		stop := w.serve()

		r1 := w.reaches("b", lifecycle.MergeReady)
		realKey := r1.Candidate.ReviewKey
		stop()

		// Simulate a v0.1.1 record persisted with the old blob-based ReviewKey
		// at the exact same Base == trunk HEAD!
		recPath := filepath.Join(w.open().dir, "tasks", "b.json")
		raw, err := os.ReadFile(recPath)
		if err != nil {
			t.Fatal(err)
		}
		staleKey := "0000000000000000000000000000000000000000000000000000000000000000"
		replaced := strings.ReplaceAll(string(raw), realKey, staleKey)
		if replaced == string(raw) {
			t.Fatalf("did not find %q in %s", realKey, recPath)
		}
		if err := os.WriteFile(recPath, []byte(replaced), 0o600); err != nil {
			t.Fatal(err)
		}

		// Restart serve: followGates must detect the drifted Candidate.ReviewKey
		// at the same Base, job.check must refresh Candidate.ReviewKey via Built,
		// and after re-review + approval the task must land cleanly!
		w.serve()
		w.when("b", "refreshed Candidate.ReviewKey after v0.1.1 upgrade", func(r lifecycle.Record) bool {
			return r.State == lifecycle.MergeReady && r.Candidate != nil && r.Candidate.ReviewKey == realKey
		})
		w.approve("b")
		w.landed("b")
	})
}
