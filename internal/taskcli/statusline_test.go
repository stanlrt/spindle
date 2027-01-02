package taskcli

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/dispatch"
	"github.com/stanlrt/spindle/internal/lifecycle"
	"github.com/stanlrt/spindle/internal/metrics"
	"github.com/stanlrt/spindle/internal/termwidth"
	"github.com/stanlrt/spindle/internal/testutil"
)

var ansiEscapeRe = regexp.MustCompile(`\x1b\[[0-9;]*m`)

func stripANSI(s string) string {
	return ansiEscapeRe.ReplaceAllString(s, "")
}

func withFixedStatuslineClock(t *testing.T, sec int64) {
	t.Helper()
	prev := statuslineClock
	statuslineClock = func() time.Time { return time.Unix(sec, 0) }
	t.Cleanup(func() { statuslineClock = prev })
}

func writeTaskRecordFull(t *testing.T, repoDir string, rec lifecycle.Record) {
	t.Helper()
	tasksDir := filepath.Join(repoDir, ".git", "spindle", "tasks")
	if err := os.MkdirAll(tasksDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if rec.Schema == 0 {
		rec.Schema = 1
	}
	data, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tasksDir, rec.Task+".json"), data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func writeTaskRecord(t *testing.T, repoDir, taskID string, state lifecycle.State) {
	t.Helper()
	writeTaskRecordFull(t, repoDir, lifecycle.Record{
		Schema: 1,
		Task:   taskID,
		State:  state,
	})
}

func writeOpenTaskDir(t *testing.T, repoDir, taskID string, withSpec bool) {
	t.Helper()
	dir := filepath.Join(repoDir, "docs", "spindle", "tasks", taskID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(dir, "task.toml"), "title = \""+taskID+"\"\ntouches = [\""+taskID+".txt\"]\n\n[[accept]]\nrule = \"works\"\nquestion = \"ok?\"\ndeliverable = true\n")
	if withSpec {
		writeTestFile(t, filepath.Join(dir, "spec.md"), "# "+taskID+"\n\n## Decisions\n\n- Default.\n")
	}
}

func initStatuslineRepo(t *testing.T, control string) string {
	t.Helper()
	remote := t.TempDir()
	testutil.RunGit(t, remote, "init", "-q", "--bare", "-b", "main")

	repo := initNudgeRepo(t)
	testutil.RunGit(t, repo, "config", "user.name", "Test User")
	testutil.RunGit(t, repo, "config", "user.email", "test@example.com")
	testutil.RunGit(t, repo, "config", "commit.gpgsign", "false")
	testutil.RunGit(t, repo, "remote", "add", "origin", remote)
	writeTestFile(t, filepath.Join(repo, ".spindle.toml"), control)
	testutil.RunGit(t, repo, "add", ".spindle.toml")
	testutil.RunGit(t, repo, "commit", "-q", "-m", "init spindle control")
	testutil.RunGit(t, repo, "push", "-q", "-u", "origin", "main")
	testutil.RunGit(t, repo, "remote", "set-head", "origin", "--auto")
	return repo
}

func commitAndPushTrunk(t *testing.T, repo, msg string) {
	t.Helper()
	testutil.RunGit(t, repo, "add", "-A")
	testutil.RunGit(t, repo, "commit", "-q", "-m", msg)
	testutil.RunGit(t, repo, "push", "-q", "origin", "main")
}

func TestStatuslineSegment(t *testing.T) {
	withFixedStatuslineClock(t, 1000) // 1000 % 4 == 0 -> ◐ / |
	lookup := func(m map[string]string) func(string) (string, bool) {
		return func(k string) (string, bool) { v, ok := m[k]; return v, ok }
	}

	t.Run("non-git directory prints nothing", func(t *testing.T) {
		if got := StatuslineSegment(context.Background(), t.TempDir(), lookup(nil)); got != "" {
			t.Fatalf("got %q, want empty", got)
		}
	})

	t.Run("git repo without .spindle.toml prints nothing", func(t *testing.T) {
		repo := initNudgeRepo(t)
		if got := StatuslineSegment(context.Background(), repo, lookup(nil)); got != "" {
			t.Fatalf("got %q, want empty", got)
		}
	})

	t.Run("idle ready default color, NO_COLOR spec, TERM=dumb, ASCII, and narrow", func(t *testing.T) {
		repo := initNudgeRepo(t)
		writeTestFile(t, filepath.Join(repo, ".spindle.toml"), "[profiles.big]\nharness = \"claude\"\n")

		// Default: ANSI color enabled, medium tier.
		got := StatuslineSegment(context.Background(), repo, lookup(nil))
		if !strings.Contains(got, ansiGrey) || !strings.Contains(got, ansiReset) {
			t.Fatalf("expected ANSI grey in default output, got %q", got)
		}
		if plain := stripANSI(got); plain != "○ spindle ready" {
			t.Fatalf("plain got %q, want %q", plain, "○ spindle ready")
		}

		// Empty NO_COLOR="" keeps color enabled per no-color.org.
		gotEmptyNoColor := StatuslineSegment(context.Background(), repo, lookup(map[string]string{"NO_COLOR": ""}))
		if !strings.Contains(gotEmptyNoColor, ansiGrey) {
			t.Fatalf("empty NO_COLOR should keep color enabled, got %q", gotEmptyNoColor)
		}

		// Non-empty NO_COLOR disables ANSI escape codes.
		gotNoColor := StatuslineSegment(context.Background(), repo, lookup(map[string]string{"NO_COLOR": "1"}))
		if strings.Contains(gotNoColor, "\x1b[") {
			t.Fatalf("NO_COLOR=1 should strip ANSI escapes, got %q", gotNoColor)
		}
		if gotNoColor != "○ spindle ready" {
			t.Fatalf("NO_COLOR got %q, want %q", gotNoColor, "○ spindle ready")
		}

		// TERM=dumb (without NO_COLOR) uses ASCII AND disables ANSI color.
		gotDumb := StatuslineSegment(context.Background(), repo, lookup(map[string]string{"TERM": "dumb"}))
		if strings.Contains(gotDumb, "\x1b[") {
			t.Fatalf("TERM=dumb should disable ANSI escapes, got %q", gotDumb)
		}
		if gotDumb != "o spindle ready" {
			t.Fatalf("TERM=dumb got %q, want %q", gotDumb, "o spindle ready")
		}

		// ASCII fallback via SPINDLE_ASCII=1 and TERM=linux.
		for _, env := range []map[string]string{
			{"SPINDLE_ASCII": "1", "NO_COLOR": "1"},
			{"TERM": "linux", "NO_COLOR": "1"},
		} {
			gotASCII := StatuslineSegment(context.Background(), repo, lookup(env))
			if gotASCII != "o spindle ready" {
				t.Fatalf("ascii (%v) got %q, want %q", env, gotASCII, "o spindle ready")
			}
		}

		// Narrow tier shortens to "○ ready".
		gotNarrow := StatuslineSegment(context.Background(), repo, lookup(map[string]string{"COLUMNS": "60", "NO_COLOR": "1"}))
		if gotNarrow != "○ ready" {
			t.Fatalf("narrow got %q, want %q", gotNarrow, "○ ready")
		}
	})

	t.Run("queued trunk open tasks ignore stubs, stray dirs, and deduplicate active records", func(t *testing.T) {
		repo := initStatuslineRepo(t, "[profiles.big]\nharness = \"claude\"\n")
		writeOpenTaskDir(t, repo, "task-a", true)
		writeOpenTaskDir(t, repo, "task-b", true)
		writeOpenTaskDir(t, repo, "stub-only", false) // no spec.md -> Stub, ignored
		// Stray directory with spec.md but no task.toml -> Invalid, ignored.
		strayDir := filepath.Join(repo, "docs", "spindle", "tasks", "stray-no-toml")
		if err := os.MkdirAll(strayDir, 0o755); err != nil {
			t.Fatal(err)
		}
		writeTestFile(t, filepath.Join(strayDir, "spec.md"), "# stray\n")
		commitAndPushTrunk(t, repo, "add open tasks")

		// Uncommitted working-tree-only task folder must NOT leak into statusline
		// because Board reads trunk (origin/main), matching `spindle status`.
		writeOpenTaskDir(t, repo, "uncommitted-local-only", true)

		got := StatuslineSegment(context.Background(), repo, lookup(map[string]string{"NO_COLOR": "1"}))
		if got != "⏵⏵ spindle · 2 queued" {
			t.Fatalf("queued got %q, want %q", got, "⏵⏵ spindle · 2 queued")
		}

		gotASCII := StatuslineSegment(context.Background(), repo, lookup(map[string]string{"SPINDLE_ASCII": "1", "NO_COLOR": "1"}))
		if gotASCII != "= spindle | 2 queued" {
			t.Fatalf("queued ascii got %q, want %q", gotASCII, "= spindle | 2 queued")
		}

		gotNarrow := StatuslineSegment(context.Background(), repo, lookup(map[string]string{"COLUMNS": "60", "NO_COLOR": "1"}))
		if gotNarrow != "⏵⏵ 2 queued" {
			t.Fatalf("queued narrow got %q, want %q", gotNarrow, "⏵⏵ 2 queued")
		}

		// Once task-a starts building, task-a is deduplicated and task-b stays queued (0%),
		// so progress blends (35 + 0) / 2 = 18%.
		writeTaskRecord(t, repo, "task-a", lifecycle.Building)
		gotActive := StatuslineSegment(context.Background(), repo, lookup(map[string]string{"NO_COLOR": "1"}))
		wantActive := "◐ spindle ▰▱▱▱▱ 18% · ● · → task-a"
		if gotActive != wantActive {
			t.Fatalf("active+queued got %q, want %q", gotActive, wantActive)
		}
	})

	t.Run("active tasks across stages, tiers, colors, and ASCII", func(t *testing.T) {
		repo := initStatuslineRepo(t, "[profiles.big]\nharness = \"claude\"\n")
		writeTaskRecord(t, repo, "t1", lifecycle.Building)   // 35
		writeTaskRecord(t, repo, "t2", lifecycle.Checking)   // 65
		writeTaskRecord(t, repo, "t3", lifecycle.Reviewing)  // 80
		writeTaskRecord(t, repo, "t4", lifecycle.MergeReady) // 95
		writeTaskRecord(t, repo, "t5", lifecycle.Cancelled)  // ignored
		// avg = (35 + 65 + 80 + 95) / 4 = 275 / 4 = 69%

		// Default (COLUMNS unset -> medium tier) with color.
		gotDefault := StatuslineSegment(context.Background(), repo, lookup(nil))
		if !strings.Contains(gotDefault, ansiCyan) || !strings.Contains(gotDefault, ansiGreen) ||
			!strings.Contains(gotDefault, ansiYellow) || !strings.Contains(gotDefault, ansiBlue) ||
			!strings.Contains(gotDefault, ansiBoldGreen) || !strings.Contains(gotDefault, ansiDim) {
			t.Fatalf("expected full ANSI palette in %q", gotDefault)
		}
		if plain := stripANSI(gotDefault); plain != "◐ spindle ▰▰▰▱▱ 69% · ●■◆✓ · → t3" {
			t.Fatalf("default medium plain got %q, want %q", plain, "◐ spindle ▰▰▰▱▱ 69% · ●■◆✓ · → t3")
		}

		// Wide tier (COLUMNS=140): 10-cell bar + focus phase.
		gotWide := StatuslineSegment(context.Background(), repo, lookup(map[string]string{"COLUMNS": "140", "NO_COLOR": "1"}))
		wantWide := "◐ spindle ▰▰▰▰▰▰▰▱▱▱ 69% · ●■◆✓ · → t3 (reviewing)"
		if gotWide != wantWide {
			t.Fatalf("wide got %q, want %q", gotWide, wantWide)
		}

		// Medium tier explicit (COLUMNS=100).
		gotMed := StatuslineSegment(context.Background(), repo, lookup(map[string]string{"COLUMNS": "100", "NO_COLOR": "1"}))
		wantMed := "◐ spindle ▰▰▰▱▱ 69% · ●■◆✓ · → t3"
		if gotMed != wantMed {
			t.Fatalf("medium got %q, want %q", gotMed, wantMed)
		}

		// Narrow tier (COLUMNS=60): compact counts, no bar.
		gotNarrow := StatuslineSegment(context.Background(), repo, lookup(map[string]string{"COLUMNS": "60", "NO_COLOR": "1"}))
		wantNarrow := "◐ 69% ●1 ■1 ◆1 ✓1"
		if gotNarrow != wantNarrow {
			t.Fatalf("narrow got %q, want %q", gotNarrow, wantNarrow)
		}

		// ASCII wide.
		gotASCII := StatuslineSegment(context.Background(), repo, lookup(map[string]string{"COLUMNS": "140", "SPINDLE_ASCII": "1", "NO_COLOR": "1"}))
		wantASCII := "| spindle #######--- 69% | *%#+ | > t3 (reviewing)"
		if gotASCII != wantASCII {
			t.Fatalf("ascii wide got %q, want %q", gotASCII, wantASCII)
		}
	})

	t.Run("blocked-only and unreadable records render red needs-you alert", func(t *testing.T) {
		repo := initStatuslineRepo(t, "[profiles.big]\nharness = \"claude\"\n")
		writeTaskRecord(t, repo, "m1", lifecycle.MergeReady)
		writeTaskRecordFull(t, repo, lifecycle.Record{
			Task:      "b1",
			State:     lifecycle.Blocked,
			BlockedIn: lifecycle.Checking,
			Reason:    "gate check failed\non lint",
		})
		writeTestFile(t, filepath.Join(repo, ".git/spindle/tasks/broken.json"), `{"schema":999,"task":"broken","state":"building"}`)

		got := StatuslineSegment(context.Background(), repo, lookup(nil))
		if !strings.Contains(got, ansiRed) {
			t.Fatalf("expected red alert color, got %q", got)
		}
		wantPlain := "◉ spindle needs you (2 tasks): b1 — gate check failed on lint"
		if plain := stripANSI(got); plain != wantPlain {
			t.Fatalf("blocked alert got %q, want %q", plain, wantPlain)
		}
		if strings.Contains(got, "\n") {
			t.Fatalf("alert must not contain newline: %q", got)
		}
	})

	t.Run("linked worktree reads shared task store", func(t *testing.T) {
		repo := initStatuslineRepo(t, "[profiles.big]\nharness = \"claude\"\n")
		wt := filepath.Join(t.TempDir(), "wt")
		testutil.RunGit(t, repo, "worktree", "add", "-q", "-b", "task-wt", wt)
		writeTaskRecord(t, repo, "t1", lifecycle.Checking)

		got := StatuslineSegment(context.Background(), wt, lookup(map[string]string{"NO_COLOR": "1"}))
		want := "◐ spindle ▰▰▰▱▱ 65% · ■ · → t1"
		if got != want {
			t.Fatalf("worktree got %q, want %q", got, want)
		}
	})
}

func TestRenderSpinnerAndPercentColors(t *testing.T) {
	now := time.Unix(1000, 0)

	// Verify spinner cycles through all 4 frames in Unicode and ASCII.
	wantUnicode := []string{"◐", "◓", "◑", "◒"}
	wantASCII := []string{"|", "/", "-", `\`}
	for i := 0; i < 4; i++ {
		if got := statusGlyphSet(false).spin(i); got != wantUnicode[i] {
			t.Fatalf("unicode frame %d = %q, want %q", i, got, wantUnicode[i])
		}
		if got := statusGlyphSet(true).spin(i); got != wantASCII[i] {
			t.Fatalf("ascii frame %d = %q, want %q", i, got, wantASCII[i])
		}
	}

	// Single-task progression and bar color thresholds: <25 grey, 25-89 cyan, >=90 green.
	cases := []struct {
		name      string
		rec       lifecycle.Record
		wantPct   string
		wantColor string
		wantLead  string
	}{
		{"starting", lifecycle.Record{Task: "t1", State: lifecycle.Starting}, "10%", ansiGrey, ansiCyan + "◐" + ansiReset},
		{"building", lifecycle.Record{Task: "t1", State: lifecycle.Building}, "35%", ansiCyan, ansiCyan + "◐" + ansiReset},
		{"checking", lifecycle.Record{Task: "t1", State: lifecycle.Checking}, "65%", ansiCyan, ansiCyan + "◐" + ansiReset},
		{"reviewing", lifecycle.Record{Task: "t1", State: lifecycle.Reviewing}, "80%", ansiCyan, ansiCyan + "◐" + ansiReset},
		{"merge_ready passive", lifecycle.Record{Task: "t1", State: lifecycle.MergeReady}, "95%", ansiGreen, ansiBoldGreen + "✓" + ansiReset},
		{"merge_ready lane", lifecycle.Record{Task: "t1", State: lifecycle.MergeReady, Lane: true}, "95%", ansiGreen, ansiCyan + "◐" + ansiReset},
		{"merge_ready publish", lifecycle.Record{Task: "t1", State: lifecycle.MergeReady, Effects: []lifecycle.Effect{{Kind: lifecycle.Publish}}}, "95%", ansiGreen, ansiCyan + "◐" + ansiReset},
		{"merge_ready withdraw", lifecycle.Record{Task: "t1", State: lifecycle.MergeReady, Effects: []lifecycle.Effect{{Kind: lifecycle.Withdraw}}}, "95%", ansiGreen, ansiCyan + "◐" + ansiReset},
		{"merge_ready future retry", lifecycle.Record{Task: "t1", State: lifecycle.MergeReady, RetryAfter: now.Add(time.Minute)}, "95%", ansiGreen, ansiCyan + "◐" + ansiReset},
		{"merge_ready past retry", lifecycle.Record{Task: "t1", State: lifecycle.MergeReady, RetryAfter: now.Add(-time.Minute)}, "95%", ansiGreen, ansiBoldGreen + "✓" + ansiReset},
		{"merging", lifecycle.Record{Task: "t1", State: lifecycle.Merging}, "95%", ansiGreen, ansiCyan + "◐" + ansiReset},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := summarizeTaskGraph([]lifecycle.Record{tc.rec}, nil, 0, now)
			got := renderTaskGraphStatusline(s, statuslineEnv{Width: 140, Color: true, Frame: 0})
			if !strings.HasPrefix(got, tc.wantLead) {
				t.Errorf("%s: want lead %q in %q", tc.name, tc.wantLead, got)
			}
			if !strings.Contains(got, tc.wantColor+tc.wantPct+ansiReset) {
				t.Errorf("%s: want %q in %q", tc.name, tc.wantColor+tc.wantPct+ansiReset, got)
			}
		})
	}
}

func TestStaleFinalRecordsExcludedAndAttentionSurfaced(t *testing.T) {
	now := time.Unix(1000, 0)

	// Stale Done/Cancelled records do not inflate active wave % and do not
	// suppress open in-tree tasks in docs/spindle/tasks/.
	records := []lifecycle.Record{
		{Task: "reopened-task", State: lifecycle.Done},
		{Task: "old-cancelled", State: lifecycle.Cancelled},
		{Task: "active-build", State: lifecycle.Building}, // 35
	}
	s := summarizeTaskGraph(records, []string{"reopened-task"}, 0, now)
	// Active wave is active-build (35) + reopened-task queued (0) -> 18%.
	if s.queued != 1 || s.percent != 18 {
		t.Fatalf("stale final records distorted summary: queued=%d percent=%d (want 1, 18)", s.queued, s.percent)
	}

	// Done record with Kept != "" surfaces in needsYou.
	keptRecs := []lifecycle.Record{
		{Task: "done-kept", State: lifecycle.Done, Kept: "dirty worktree"},
	}
	sKept := summarizeTaskGraph(keptRecs, nil, 0, now)
	gotKept := renderTaskGraphStatusline(sKept, statuslineEnv{Width: 120, Color: false})
	if gotKept != "◉ spindle needs you: done-kept — cleanup left dirty worktree" {
		t.Fatalf("done with Kept got %q", gotKept)
	}

	// Done record with undelivered correction surfaces in needsYou.
	undelivRecs := []lifecycle.Record{
		{
			Task:  "done-late",
			State: lifecycle.Done,
			Corrections: []lifecycle.Message{
				{Kind: lifecycle.FromReply, Text: "use tabs instead", Delivered: false},
			},
		},
	}
	sUndeliv := summarizeTaskGraph(undelivRecs, nil, 0, now)
	gotUndeliv := renderTaskGraphStatusline(sUndeliv, statuslineEnv{Width: 120, Color: false})
	if gotUndeliv != "◉ spindle needs you: done-late — undelivered correction: use tabs instead" {
		t.Fatalf("done with undelivered got %q", gotUndeliv)
	}
}

func TestRenderMixedActiveAndBlockedIncludesAlertGlyph(t *testing.T) {
	now := time.Unix(1000, 0)
	records := []lifecycle.Record{
		{Task: "a-build", State: lifecycle.Building},                                    // 35
		{Task: "b-check", State: lifecycle.Checking},                                    // 65
		{Task: "c-block", State: lifecycle.Blocked, BlockedIn: lifecycle.Reviewing},     // 80
		{Task: "d-block-unknown", State: lifecycle.Blocked, Reason: "waiting on input"}, // 50
	}
	// avg = (35 + 65 + 80 + 50) / 4 = 230 / 4 = 57.5 -> 58%
	s := summarizeTaskGraph(records, nil, 0, now)

	gotMed := renderTaskGraphStatusline(s, statuslineEnv{Width: 100, Color: true, Frame: 1})
	if !strings.Contains(gotMed, ansiRed+"◉◉"+ansiReset) {
		t.Fatalf("expected red ◉◉ in active+blocked line, got %q", gotMed)
	}
	if plain := stripANSI(gotMed); plain != "◓ spindle ▰▰▰▱▱ 58% · ●■◉◉ · → b-check" {
		t.Fatalf("mixed active+blocked medium got %q", plain)
	}

	gotNarrow := renderTaskGraphStatusline(s, statuslineEnv{Width: 60, Color: false, Frame: 1})
	if gotNarrow != "◓ 58% ●1 ■1 ◉2" {
		t.Fatalf("mixed active+blocked narrow got %q", gotNarrow)
	}
}

func TestRenderRepeatedVsCountedGlyphs(t *testing.T) {
	now := time.Unix(1000, 0)
	var five []lifecycle.Record
	for i := 1; i <= 5; i++ {
		five = append(five, lifecycle.Record{Task: "t" + strconv.Itoa(i), State: lifecycle.Building})
	}
	got5 := renderTaskGraphStatusline(summarizeTaskGraph(five, nil, 0, now), statuslineEnv{Width: 100, Color: false, Frame: 0})
	if got5 != "◐ spindle ▰▰▱▱▱ 35% · ●●●●● · → t1" {
		t.Fatalf("5 building got %q", got5)
	}

	sixPlusTwo := append(five,
		lifecycle.Record{Task: "t6", State: lifecycle.Building},
		lifecycle.Record{Task: "c1", State: lifecycle.Checking},
		lifecycle.Record{Task: "c2", State: lifecycle.Checking},
	)
	got6 := renderTaskGraphStatusline(summarizeTaskGraph(sixPlusTwo, nil, 0, now), statuslineEnv{Width: 100, Color: false, Frame: 0})
	// (6*35 + 2*65) / 8 = 340 / 8 = 42.5 -> 43%
	if got6 != "◐ spindle ▰▰▱▱▱ 43% · ●6 ■■ · → c1" {
		t.Fatalf("6 building + 2 checking got %q", got6)
	}
}

func TestFocusTaskPriorityAndTieBreak(t *testing.T) {
	now := time.Unix(1000, 0)
	cases := []struct {
		name    string
		records []lifecycle.Record
		want    string
	}{
		{
			name: "reviewing beats all",
			records: []lifecycle.Record{
				{Task: "a-start", State: lifecycle.Starting},
				{Task: "b-merge", State: lifecycle.MergeReady},
				{Task: "c-build", State: lifecycle.Building},
				{Task: "d-check", State: lifecycle.Checking},
				{Task: "z-rev", State: lifecycle.Reviewing},
			},
			want: "→ z-rev (reviewing)",
		},
		{
			name: "lowest ID breaks ties",
			records: []lifecycle.Record{
				{Task: "task-b", State: lifecycle.Building},
				{Task: "task-a", State: lifecycle.Building},
			},
			want: "→ task-a (building)",
		},
		{
			name: "merging beats merge-ready and starting",
			records: []lifecycle.Record{
				{Task: "a-start", State: lifecycle.Starting},
				{Task: "b-ready", State: lifecycle.MergeReady},
				{Task: "c-merging", State: lifecycle.Merging},
			},
			want: "→ c-merging (merging)",
		},
		{
			name: "merge-ready shows hyphenated phase",
			records: []lifecycle.Record{
				{Task: "a-ready", State: lifecycle.MergeReady},
				{Task: "b-start", State: lifecycle.Starting},
			},
			want: "→ a-ready (merge-ready)",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := summarizeTaskGraph(tc.records, nil, 0, now)
			got := renderTaskGraphStatusline(s, statuslineEnv{Width: 140, Color: false, Frame: 0})
			if !strings.HasSuffix(got, tc.want) {
				t.Fatalf("got %q, want suffix %q", got, tc.want)
			}
		})
	}
}

func TestNeedsYouAlertsAcrossTiersAndBounds(t *testing.T) {
	now := time.Unix(1000, 0)
	single := summarizeTaskGraph([]lifecycle.Record{
		{Task: "auth-fix", State: lifecycle.Blocked, Reason: "migration failed with conflict on users table"},
	}, nil, 0, now)

	if got := renderTaskGraphStatusline(single, statuslineEnv{Width: 140, Color: false}); got != "◉ spindle needs you: auth-fix — migration failed with conflict on users table" {
		t.Fatalf("wide single got %q", got)
	}
	if got := renderTaskGraphStatusline(single, statuslineEnv{Width: 80, Color: false}); got != "◉ spindle needs you: auth-fix — migration failed with conflict on users table" {
		t.Fatalf("medium 80 single got %q", got)
	}
	if got := renderTaskGraphStatusline(single, statuslineEnv{Width: 60, Color: false}); got != "◉ needs you" {
		t.Fatalf("narrow single got %q", got)
	}

	// Medium truncation with "..." when reason exceeds 80 columns.
	longSingle := summarizeTaskGraph([]lifecycle.Record{
		{Task: "auth-fix", State: lifecycle.Blocked, Reason: strings.Repeat("detailed failure explanation ", 8)},
	}, nil, 0, now)
	gotTrunc := renderTaskGraphStatusline(longSingle, statuslineEnv{Width: 80, Color: false})
	if !strings.HasPrefix(gotTrunc, "◉ spindle needs you: auth-fix — ") || !strings.HasSuffix(gotTrunc, "...") {
		t.Fatalf("expected truncated reason with ellipsis, got %q", gotTrunc)
	}
	if w := termwidth.Width(gotTrunc); w > 80 {
		t.Fatalf("truncated alert width %d > 80: %q", w, gotTrunc)
	}

	// When COLUMNS is unset (Width == 0), long alert is still bounded to defaultAlertWidth (100).
	gotUnsetWidth := renderTaskGraphStatusline(longSingle, statuslineEnv{Width: 0, Color: false})
	if w := termwidth.Width(gotUnsetWidth); w > defaultAlertWidth {
		t.Fatalf("unset COLUMNS alert width %d > %d: %q", w, defaultAlertWidth, gotUnsetWidth)
	}
	if !strings.HasSuffix(gotUnsetWidth, "...") {
		t.Fatalf("unset COLUMNS long alert should end with ellipsis, got %q", gotUnsetWidth)
	}

	// Multiple blocked tasks.
	multi := summarizeTaskGraph([]lifecycle.Record{
		{Task: "b-second", State: lifecycle.Blocked, Reason: "second reason"},
		{Task: "a-first", State: lifecycle.Blocked, Reason: "first reason"},
	}, nil, 0, now)
	if got := renderTaskGraphStatusline(multi, statuslineEnv{Width: 100, Color: false}); got != "◉ spindle needs you (2 tasks): a-first — first reason" {
		t.Fatalf("multi medium got %q", got)
	}
	if got := renderTaskGraphStatusline(multi, statuslineEnv{Width: 60, Color: false}); got != "◉ needs you (2)" {
		t.Fatalf("multi narrow got %q", got)
	}

	// Unreadable only.
	unreadableOnly := summarizeTaskGraph(nil, nil, 1, now)
	if got := renderTaskGraphStatusline(unreadableOnly, statuslineEnv{Width: 100, Color: false}); got != "◉ spindle needs you: 1 unreadable task record" {
		t.Fatalf("unreadable single got %q", got)
	}

	// fitAlert 2-cell rune edge case when room == 1: must not emit dangling ": ...".
	// head = "◉ spindle needs you" (19 cells), head+": " = 21 cells, width = 25 -> room = 25 - 21 - 3 = 1.
	gotCJK := fitAlert("◉", "spindle needs you", "日本語テスト", 25)
	if strings.Contains(gotCJK, ": ...") {
		t.Fatalf("fitAlert emitted dangling colon on 2-cell rune: %q", gotCJK)
	}
	if w := termwidth.Width(gotCJK); w > 25 {
		t.Fatalf("fitAlert width %d > 25: %q", w, gotCJK)
	}
}

func TestSanitizeTextStripsC0AndC1Controls(t *testing.T) {
	// C0 ESC (\x1b) and C1 CSI (\u009b) / OSC (\u009d) must be replaced even in Unicode mode.
	in := "hello\x1b[31m\u009b2J\u009dtitle world — ok"
	got := sanitizeText(in, false)
	if strings.ContainsAny(got, "\x1b\u009b\u009d") {
		t.Fatalf("C0/C1 controls leaked in unicode mode: %q", got)
	}
	if !strings.Contains(got, "— ok") {
		t.Fatalf("normal unicode should be preserved: %q", got)
	}
}

func TestStatuslineRespectsCanceledContext(t *testing.T) {
	repo := initStatuslineRepo(t, "[profiles.big]\nharness = \"claude\"\n")
	writeOpenTaskDir(t, repo, "task-a", true)
	commitAndPushTrunk(t, repo, "add task-a")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if got := StatuslineSegment(ctx, repo, nil); got != "" {
		t.Fatalf("cancelled ctx returned %q, want empty", got)
	}
}

func TestStatuslineStaysLocalWithoutFetchingRemote(t *testing.T) {
	withFixedStatuslineClock(t, 1000)
	lookup := func(m map[string]string) func(string) (string, bool) {
		return func(k string) (string, bool) { v, ok := m[k]; return v, ok }
	}

	repo := initStatuslineRepo(t, "[profiles.big]\nharness = \"claude\"\n")
	writeOpenTaskDir(t, repo, "task-a", true)
	commitAndPushTrunk(t, repo, "add task-a")
	writeTaskRecord(t, repo, "task-a", lifecycle.Building)

	// Point origin at a nonexistent path: any git fetch attempt would fail,
	// proving StatuslineSegment reads only the local copy of trunk via Board.
	testutil.RunGit(t, repo, "remote", "set-url", "origin", filepath.Join(t.TempDir(), "missing-remote.git"))

	got := StatuslineSegment(context.Background(), repo, lookup(map[string]string{"NO_COLOR": "1"}))
	want := "◐ spindle ▰▰▱▱▱ 35% · ● · → task-a"
	if got != want {
		t.Fatalf("offline statusline got %q, want %q", got, want)
	}
}

func TestStatuslineClearsImmediatelyOnTaskCancelWithoutServe(t *testing.T) {
	withFixedStatuslineClock(t, 1000)
	lookup := func(m map[string]string) func(string) (string, bool) {
		return func(k string) (string, bool) { v, ok := m[k]; return v, ok }
	}

	repoDir := initStatuslineRepo(t, "[profiles.big]\nharness = \"claude\"\n")
	writeOpenTaskDir(t, repoDir, "blocked-task", true)
	writeOpenTaskDir(t, repoDir, "queued-task", true)
	commitAndPushTrunk(t, repoDir, "add tasks")

	writeTaskRecordFull(t, repoDir, lifecycle.Record{
		Task:      "blocked-task",
		State:     lifecycle.Blocked,
		BlockedIn: lifecycle.Building,
		Reason:    "needs clarification",
	})

	before := StatuslineSegment(context.Background(), repoDir, lookup(map[string]string{"NO_COLOR": "1"}))
	if before != "◉ spindle needs you: blocked-task — needs clarification" {
		t.Fatalf("before cancel got %q", before)
	}

	// Cancel the blocked task without spindle serve running.
	r, err := dispatch.Open(context.Background(), repoDir, dispatch.Options{Now: statuslineClock})
	if err != nil {
		t.Fatalf("dispatch.Open: %v", err)
	}
	if _, err := r.Cancel(context.Background(), "blocked-task"); err != nil {
		t.Fatalf("Cancel(blocked-task): %v", err)
	}

	// Statusline immediately clears blocked-task and shows the remaining queued task.
	afterBlocked := StatuslineSegment(context.Background(), repoDir, lookup(map[string]string{"NO_COLOR": "1"}))
	if afterBlocked != "⏵⏵ spindle · 1 queued" {
		t.Fatalf("after cancelling blocked-task got %q, want %q", afterBlocked, "⏵⏵ spindle · 1 queued")
	}

	// Cancel the remaining queued task: statusline immediately returns to ready.
	if _, err := r.Cancel(context.Background(), "queued-task"); err != nil {
		t.Fatalf("Cancel(queued-task): %v", err)
	}
	afterAll := StatuslineSegment(context.Background(), repoDir, lookup(map[string]string{"NO_COLOR": "1"}))
	if afterAll != "○ spindle ready" {
		t.Fatalf("after cancelling all tasks got %q, want %q", afterAll, "○ spindle ready")
	}
}

func TestWidthBoundsAndNoNewlinesInvariants(t *testing.T) {
	now := time.Unix(1000, 0)
	scenarios := []struct {
		name    string
		summary taskGraphSummary
	}{
		{
			name:    "idle ready",
			summary: summarizeTaskGraph(nil, nil, 0, now),
		},
		{
			name:    "queued",
			summary: summarizeTaskGraph(nil, []string{"t1", "t2", "t3"}, 0, now),
		},
		{
			name: "active long task id",
			summary: summarizeTaskGraph([]lifecycle.Record{
				{Task: "very-long-feature-task-name-that-forces-width-dropping-in-medium-tier", State: lifecycle.Reviewing},
				{Task: "t2", State: lifecycle.Building},
				{Task: "t3", State: lifecycle.Checking},
				{Task: "t4", State: lifecycle.MergeReady},
				{Task: "t5", State: lifecycle.Blocked, Reason: "needs approval"},
			}, nil, 0, now),
		},
		{
			name: "blocked with multiline and wide runes",
			summary: summarizeTaskGraph([]lifecycle.Record{
				{Task: "task-日本語", State: lifecycle.Blocked, Reason: "line1\nline2\t日本語テスト🚀 " + strings.Repeat("x", 120)},
			}, nil, 0, now),
		},
	}

	widths := []int{0, 1, 3, 5, 10, 20, 40, 60, 79, 80, 90, 100, 119, 120, 140}

	for _, sc := range scenarios {
		for _, w := range widths {
			for _, ascii := range []bool{false, true} {
				for _, color := range []bool{false, true} {
					got := renderTaskGraphStatusline(sc.summary, statuslineEnv{
						Width: w,
						ASCII: ascii,
						Color: color,
						Frame: 2,
					})
					if strings.ContainsAny(got, "\n\r") {
						t.Fatalf("%s (w=%d ascii=%v color=%v) contains newline: %q", sc.name, w, ascii, color, got)
					}
					if !color && strings.Contains(got, "\x1b[") {
						t.Fatalf("%s (w=%d ascii=%v) leaked ANSI when color=false: %q", sc.name, w, ascii, got)
					}
					plain := stripANSI(got)
					if w > 0 {
						if cols := termwidth.Width(plain); cols > w {
							t.Fatalf("%s (w=%d ascii=%v color=%v) width %d > %d: %q", sc.name, w, ascii, color, cols, w, plain)
						}
					}
					if ascii {
						for i := 0; i < len(plain); i++ {
							if plain[i] < 0x20 || plain[i] >= 0x7f {
								t.Fatalf("%s (w=%d) non-ASCII byte %#x in %q", sc.name, w, plain[i], plain)
							}
						}
					}
				}
			}
		}
	}
}

func TestActiveDropOrderDropsFocusThenBar(t *testing.T) {
	now := time.Unix(1000, 0)
	// At 80 cols with a long focus task, focus is dropped while keeping the bar.
	sLong := summarizeTaskGraph([]lifecycle.Record{
		{Task: strings.Repeat("r", 65), State: lifecycle.Reviewing},
		{Task: "b", State: lifecycle.Checking},
	}, nil, 0, now)
	// Head + running: "◐ spindle ▰▰▰▰▱ 73% · ■◆" = 24 cells.
	// With " · → " + 65 chars = 24 + 5 + 65 = 94 cells > 80 -> drops focus, keeps bar!
	got80 := renderTaskGraphStatusline(sLong, statuslineEnv{Width: 80, Color: false, Frame: 0})
	want80 := "◐ spindle ▰▰▰▰▱ 73% · ■◆"
	if got80 != want80 {
		t.Fatalf("80 cols drop focus got %q, want %q", got80, want80)
	}

	// Verify 120 cols drops "(phase)" before dropping the focus task ID.
	sWide := summarizeTaskGraph([]lifecycle.Record{
		{Task: strings.Repeat("r", 82), State: lifecycle.Reviewing},
	}, nil, 0, now)
	// Wide head+running = "◐ spindle ▰▰▰▰▰▰▰▰▱▱ 80% · ◆" = 28 cells.
	// " · → " (5) + 82 + " (reviewing)" (12) = 127 > 120 -> drops "(reviewing)", keeps "→ rrr..." (28+5+82=115 <= 120).
	got120 := renderTaskGraphStatusline(sWide, statuslineEnv{Width: 120, Color: false, Frame: 0})
	if strings.Contains(got120, "(reviewing)") || !strings.Contains(got120, "→ "+strings.Repeat("r", 82)) {
		t.Fatalf("120 cols should drop phase before task id, got %q", got120)
	}
}

func TestStatuslineCostSegment(t *testing.T) {
	withFixedStatuslineClock(t, 1000)
	lookup := func(m map[string]string) func(string) (string, bool) {
		return func(k string) (string, bool) { v, ok := m[k]; return v, ok }
	}

	repo := initStatuslineRepo(t, "[profiles.big]\nharness = \"claude-code\"\n")
	writeTaskRecord(t, repo, "active-1", lifecycle.Building)
	writeTaskRecord(t, repo, "done-old", lifecycle.Done)

	storeDir := filepath.Join(repo, ".git", "spindle")
	prices := map[string]metrics.Price{
		"model-a": {Input: 2.0, Output: 10.0},
	}
	inTok, outTok := 500_000, 24_000 // 1.00 + 0.24 = $1.24
	oldCost := 99.00
	if err := metrics.Record(storeDir, metrics.Entry{
		Task: "active-1", Attempt: 1, Role: "builder", Harness: "claude-code", Model: "model-a",
		InputTokens: &inTok, OutputTokens: &outTok,
	}, prices); err != nil {
		t.Fatalf("Record active: %v", err)
	}
	if err := metrics.Record(storeDir, metrics.Entry{
		Task: "done-old", Attempt: 1, Role: "builder", Harness: "claude-code", Model: "model-a",
		CostUSD: &oldCost,
	}, prices); err != nil {
		t.Fatalf("Record done: %v", err)
	}

	// Wide tier (>=120) shows magenta cost segment for active wave only (excludes done-old).
	wide := StatuslineSegment(context.Background(), repo, lookup(map[string]string{"COLUMNS": "140"}))
	if !strings.Contains(wide, ansiMagenta+"$1.24"+ansiReset) {
		t.Fatalf("wide statusline missing magenta $1.24 segment: %q", wide)
	}
	if strings.Contains(wide, "99.00") || strings.Contains(wide, "100.24") {
		t.Fatalf("wide statusline leaked done task cost: %q", wide)
	}

	// Medium tier (100) and narrow tier (60) omit cost segment.
	med := StatuslineSegment(context.Background(), repo, lookup(map[string]string{"COLUMNS": "100"}))
	if strings.Contains(med, "$1.24") || strings.Contains(med, ansiMagenta) {
		t.Fatalf("medium statusline should not show cost segment: %q", med)
	}
	narrow := StatuslineSegment(context.Background(), repo, lookup(map[string]string{"COLUMNS": "60"}))
	if strings.Contains(narrow, "$1.24") || strings.Contains(narrow, ansiMagenta) {
		t.Fatalf("narrow statusline should not show cost segment: %q", narrow)
	}

	// Adding an unpriced entry for active-1 switches suffix to "$1.24+".
	if err := metrics.Record(storeDir, metrics.Entry{
		Task: "active-1", Attempt: 2, Role: "reviewer", Harness: "codex", Model: "model-unpriced",
		InputTokens: &inTok, OutputTokens: &outTok,
	}, prices); err != nil {
		t.Fatalf("Record unpriced: %v", err)
	}
	widePartial := StatuslineSegment(context.Background(), repo, lookup(map[string]string{"COLUMNS": "140"}))
	if !strings.Contains(widePartial, ansiMagenta+"$1.24+"+ansiReset) {
		t.Fatalf("wide partial statusline missing magenta $1.24+: %q", widePartial)
	}

	// Estimated-only task renders "$X.XX~".
	repoEst := initStatuslineRepo(t, "[profiles.big]\nharness = \"claude-code\"\n")
	writeTaskRecord(t, repoEst, "est-1", lifecycle.Reviewing)
	tot := 620_000 // 0.62 * 2.0 = $1.24~
	if err := metrics.Record(filepath.Join(repoEst, ".git", "spindle"), metrics.Entry{
		Task: "est-1", Attempt: 1, Role: "builder", Harness: "agy", Model: "model-a",
		TotalTokens: &tot,
	}, prices); err != nil {
		t.Fatalf("Record est: %v", err)
	}
	wideEst := StatuslineSegment(context.Background(), repoEst, lookup(map[string]string{"COLUMNS": "140"}))
	if !strings.Contains(wideEst, ansiMagenta+"$1.24~"+ansiReset) {
		t.Fatalf("wide estimated statusline missing magenta $1.24~: %q", wideEst)
	}
}

func TestStatuslineCostDropOrder(t *testing.T) {
	now := time.Unix(1000, 0)
	// Construct a wide summary whose full line + focus phase fits in 120 cols,
	// while adding " · $1.24" overflows 120 cols -> cost must be dropped first,
	// keeping focus + "(reviewing)" intact!
	s := summarizeTaskGraph([]lifecycle.Record{
		{Task: strings.Repeat("r", 73), State: lifecycle.Reviewing},
	}, nil, 0, now)
	s.costText = "$1.24"
	// Head+running: "◐ spindle ▰▰▰▰▰▰▰▰▱▱ 80% · ◆" = 28 cells
	// + " · → " (5) + 73 + " (reviewing)" (12) = 118 cells <= 120
	// + " · $1.24" (8) = 126 cells > 120 -> drops cost first!
	got120 := renderTaskGraphStatusline(s, statuslineEnv{Width: 120, Color: false, Frame: 0})
	if strings.Contains(got120, "$1.24") {
		t.Fatalf("120 cols should drop cost before focus phase, got %q", got120)
	}
	if !strings.Contains(got120, "(reviewing)") {
		t.Fatalf("120 cols should keep focus phase when cost is dropped, got %q", got120)
	}

	// At 130 cols, both focus phase and cost fit.
	got130 := renderTaskGraphStatusline(s, statuslineEnv{Width: 130, Color: true, Frame: 0})
	if !strings.Contains(got130, ansiMagenta+"$1.24"+ansiReset) || !strings.Contains(got130, "(reviewing)") {
		t.Fatalf("130 cols should include both focus phase and magenta cost, got %q", got130)
	}
}
