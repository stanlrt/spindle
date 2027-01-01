package taskstatus

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/lifecycle"
	"github.com/stanlrt/spindle/internal/mergepolicy"
	"github.com/stanlrt/spindle/internal/rounds"
	"github.com/stanlrt/spindle/internal/task"
	"github.com/stanlrt/spindle/internal/telemetry"
	"github.com/stanlrt/spindle/internal/termwidth"
)

func briefLines(s string) []string {
	s = strings.TrimSuffix(s, "\n")
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

func TestBriefEmptyIdle(t *testing.T) {
	out := Brief(BriefInput{
		Input: Input{Now: now},
		Width: 100,
	})
	lines := briefLines(out)
	if len(lines) != 1 {
		t.Fatalf("expected 1 line, got %d:\n%s", len(lines), out)
	}
	if lines[0] != "spindle: idle (0 open tasks)" {
		t.Errorf("got %q, want %q", lines[0], "spindle: idle (0 open tasks)")
	}
}

func TestBriefAllDoneSince(t *testing.T) {
	since := now.Add(-1 * time.Hour)
	out := Brief(BriefInput{
		Input:      Input{Now: now},
		Since:      since,
		SinceLabel: "1h",
		Closed: []ClosedTask{
			{ID: "alpha", Outcome: task.Done, ClosedAt: now.Add(-10 * time.Minute)},
			{ID: "beta", Outcome: task.Done, ClosedAt: now.Add(-30 * time.Minute)},
			{ID: "old-task", Outcome: task.Done, ClosedAt: now.Add(-3 * time.Hour)},
		},
		Width: 100,
	})
	lines := briefLines(out)
	if len(lines) != 2 {
		t.Fatalf("expected 2 lines, got %d:\n%s", len(lines), out)
	}
	if lines[0] != "spindle: 2 done since 1h" {
		t.Errorf("line 0 = %q, want %q", lines[0], "spindle: 2 done since 1h")
	}
	if !strings.HasPrefix(lines[1], "done since 1h: ") {
		t.Errorf("line 1 = %q, want prefix %q", lines[1], "done since 1h: ")
	}
	if !strings.Contains(lines[1], "alpha") || !strings.Contains(lines[1], "beta") {
		t.Errorf("line 1 missing recent closed tasks: %q", lines[1])
	}
	if strings.Contains(lines[1], "old-task") {
		t.Errorf("line 1 should exclude task closed before --since: %q", lines[1])
	}
}

func TestBriefAllSevenLines(t *testing.T) {
	g := task.NewGraph([]task.Folder{
		open("task-run", "Running task"),
		open("task-ready", "Ready task"),
		open("task-wait", "Waiting task", "task-ready"),
		open("task-blocked", "Blocked task"),
		open("task-approve", "Approval task"),
		open("task-refused", "Refused task"),
		open("task-friction", "Friction task"),
	}, nil)

	runRec := building("task-run", 20*time.Minute, 2*time.Minute)
	runRec.State = lifecycle.Checking

	blockedRec := blocked("task-blocked", lifecycle.EventBlock, "missing API key\nfor staging")

	approveRec := mergeReady("task-approve", "https://example.test/pr/1")
	approveRec.Candidate.ReviewKey = "rk1"

	frictionRec := building("task-friction", 45*time.Minute, 5*time.Minute)
	frictionRec.Attempt = 2
	frictionRec.Rounds = []rounds.Round{
		{{Rule: rounds.Rule{Kind: rounds.Gate, Name: "go-test"}, Verdict: rounds.Failed}},
		{{Rule: rounds.Rule{Kind: rounds.Gate, Name: "go-test"}, Verdict: rounds.Failed}},
	}

	r1 := 0.85
	xv := 0.75
	in := BriefInput{
		Input: Input{
			Now:   now,
			Graph: g,
			Records: []lifecycle.Record{
				runRec,
				blockedRec,
				approveRec,
				frictionRec,
			},
			Unreadable: []*lifecycle.UnreadableError{
				{Task: "task-corrupt", Err: fmt.Errorf("invalid json")},
			},
			Refused: map[string]string{
				"task-refused": "unknown profile default",
			},
			Decisions: map[string]mergepolicy.Decision{
				"task-approve": {Waits: true, Reason: "touches auth"},
			},
			Telemetry: &telemetry.Summary{
				TotalRecords: 12,
				Overall: telemetry.Stats{
					Samples:             12,
					ReviewFirstPassRate: &r1,
					CrossVendorR1Rate:   &xv,
					TotalSwings:         1,
				},
			},
		},
		Closed: []ClosedTask{
			{ID: "task-done-1", Outcome: task.Done, ClosedAt: now.Add(-15 * time.Minute)},
			{ID: "task-done-2", Outcome: task.Done, ClosedAt: now.Add(-40 * time.Minute)},
		},
		Width: 100,
	}

	out := Brief(in)
	lines := briefLines(out)
	if len(lines) != 7 {
		t.Fatalf("expected exactly 7 lines, got %d:\n%s", len(lines), out)
	}
	for i, l := range lines {
		if w := termwidth.Width(l); w > 100 {
			t.Errorf("line %d exceeds width 100 (%d): %q", i, w, l)
		}
	}

	if !strings.HasPrefix(lines[0], "spindle: ") || !strings.Contains(lines[0], "(2/9 tasks;") {
		t.Errorf("unexpected summary line: %q", lines[0])
	}
	if !strings.HasPrefix(lines[1], "done: ") || !strings.Contains(lines[1], "task-done-1") {
		t.Errorf("unexpected done line: %q", lines[1])
	}
	if !strings.HasPrefix(lines[2], "running: ") || !strings.Contains(lines[2], "task-run (checking)") || !strings.Contains(lines[2], "task-friction (building)") {
		t.Errorf("unexpected running line: %q", lines[2])
	}
	if !strings.HasPrefix(lines[3], "next: ") || !strings.Contains(lines[3], "task-ready") || !strings.Contains(lines[3], "task-wait") {
		t.Errorf("unexpected next line: %q", lines[3])
	}
	if !strings.HasPrefix(lines[4], "blockers: ") || !strings.Contains(lines[4], "task-approve: waiting for approval (touches auth)") || !strings.Contains(lines[4], "+3 more") {
		t.Errorf("unexpected blockers line: %q", lines[4])
	}
	if !strings.HasPrefix(lines[5], "friction: ") || !strings.Contains(lines[5], "task-friction (2 rounds, go-test)") {
		t.Errorf("unexpected friction line: %q", lines[5])
	}
	if !strings.HasPrefix(lines[6], "telemetry: ") || !strings.Contains(lines[6], "r1=85%") || !strings.Contains(lines[6], "x-vendor=75%") || !strings.Contains(lines[6], "swings=1") {
		t.Errorf("unexpected telemetry line: %q", lines[6])
	}

	// With wider width, all 4 blocker kinds appear on the blockers line.
	in.Width = 240
	wideOut := Brief(in)
	for _, want := range []string{
		"task-approve: waiting for approval (touches auth)",
		"task-blocked: missing API key for staging",
		"task-corrupt: unreadable",
		"task-refused: unknown profile default",
	} {
		if !strings.Contains(wideOut, want) {
			t.Errorf("wide output missing blocker %q:\n%s", want, wideOut)
		}
	}
}

func TestBriefBoundedTruncation(t *testing.T) {
	var folders []task.Folder
	var recs []lifecycle.Record
	var closedTasks []ClosedTask
	for i := range 25 {
		runID := fmt.Sprintf("run-task-%02d", i)
		readyID := fmt.Sprintf("ready-task-%02d", i)
		blkID := fmt.Sprintf("blocked-task-%02d", i)
		doneID := fmt.Sprintf("done-task-%02d", i)

		folders = append(folders, open(runID, "Run"), open(readyID, "Ready"), open(blkID, "Blocked"))
		r := building(runID, time.Hour, time.Minute)
		r.Attempt = 3
		r.Rounds = []rounds.Round{
			{{Rule: rounds.Rule{Kind: rounds.Gate, Name: "lint-check"}, Verdict: rounds.Failed}},
		}
		recs = append(recs, r, blocked(blkID, lifecycle.EventBlock, "a very long blocker reason explaining what went wrong in detail"))
		closedTasks = append(closedTasks, ClosedTask{ID: doneID, Outcome: task.Done, ClosedAt: now.Add(-time.Duration(i) * time.Minute)})
	}

	r1 := 0.90
	g := task.NewGraph(folders, nil)
	for _, width := range []int{40, 60, 80, 100} {
		out := Brief(BriefInput{
			Input: Input{
				Now:     now,
				Graph:   g,
				Records: recs,
				Telemetry: &telemetry.Summary{
					TotalRecords: 50,
					Overall: telemetry.Stats{
						Samples:             50,
						ReviewFirstPassRate: &r1,
						TotalSwings:         2,
					},
				},
			},
			Closed: closedTasks,
			Width:  width,
		})
		lines := briefLines(out)
		if len(lines) > 7 {
			t.Errorf("width=%d: got %d lines (> 7):\n%s", width, len(lines), out)
		}
		for i, l := range lines {
			if w := termwidth.Width(l); w > width {
				t.Errorf("width=%d: line %d has width %d > %d: %q", width, i, w, width, l)
			}
		}
		for _, prefix := range []string{"done: ", "running: ", "next: ", "blockers: ", "friction: "} {
			found := false
			for _, l := range lines {
				if strings.HasPrefix(l, prefix) {
					found = true
					if !strings.Contains(l, "more") {
						t.Errorf("width=%d: expected truncated %q line to contain 'more': %q", width, prefix, l)
					}
				}
			}
			if !found {
				t.Errorf("width=%d: missing line with prefix %q", width, prefix)
			}
		}
	}
}

func TestBriefSinceFiltering(t *testing.T) {
	cutoff := time.Date(2027, 1, 8, 10, 0, 0, 0, time.UTC)
	out := Brief(BriefInput{
		Input:      Input{Now: now},
		Since:      cutoff,
		SinceLabel: "2027-01-08T10:00:00Z",
		Closed: []ClosedTask{
			{ID: "exact-after", Outcome: task.Done, ClosedAt: time.Date(2027, 1, 8, 11, 0, 0, 0, time.UTC)},
			{ID: "exact-at", Outcome: task.Done, ClosedAt: cutoff},
			{ID: "exact-before", Outcome: task.Done, ClosedAt: time.Date(2027, 1, 8, 9, 59, 0, 0, time.UTC)},
			{ID: "day-same", Outcome: task.Done, ClosedAt: time.Date(2027, 1, 8, 0, 0, 0, 0, time.UTC), DayOnly: true},
			{ID: "day-prev", Outcome: task.Done, ClosedAt: time.Date(2027, 1, 7, 0, 0, 0, 0, time.UTC), DayOnly: true},
			{ID: "zero-time", Outcome: task.Done},
		},
		Width: 120,
	})
	if !strings.Contains(out, "exact-after") || !strings.Contains(out, "exact-at") || !strings.Contains(out, "day-same") {
		t.Errorf("missing expected closed tasks in:\n%s", out)
	}
	for _, excluded := range []string{"exact-before", "day-prev", "zero-time"} {
		if strings.Contains(out, excluded) {
			t.Errorf("expected %q to be filtered out by --since, got:\n%s", excluded, out)
		}
	}
}

func TestBriefFrictionSwingAndRetries(t *testing.T) {
	g := task.NewGraph([]task.Folder{
		open("swing-task", "Swing"),
		open("retry-task", "Retry"),
	}, nil)

	swingRec := building("swing-task", time.Hour, time.Minute)
	ruleA := rounds.Rule{Kind: rounds.Gate, Name: "lint"}
	ruleB := rounds.Rule{Kind: rounds.Gate, Name: "test"}
	swingRec.Rounds = []rounds.Round{
		{{Rule: ruleA, Verdict: rounds.Failed}, {Rule: ruleB, Verdict: rounds.Passed}},
		{{Rule: ruleA, Verdict: rounds.Passed}, {Rule: ruleB, Verdict: rounds.Failed}},
		{{Rule: ruleA, Verdict: rounds.Failed}, {Rule: ruleB, Verdict: rounds.Passed}},
	}

	retryRec := building("retry-task", time.Hour, time.Minute)
	retryRec.Attempt = 3

	out := Brief(BriefInput{
		Input: Input{
			Now:     now,
			Graph:   g,
			Records: []lifecycle.Record{swingRec, retryRec},
		},
		Width: 120,
	})
	if !strings.Contains(out, "friction: ") {
		t.Fatalf("expected friction line in:\n%s", out)
	}
	if !strings.Contains(out, "swing-task (3 rounds, swing:") {
		t.Errorf("expected swing details in:\n%s", out)
	}
	if !strings.Contains(out, "retry-task (attempt 3)") {
		t.Errorf("expected retry details in:\n%s", out)
	}
}

func TestBriefTelemetryOmittedWhenEmpty(t *testing.T) {
	out := Brief(BriefInput{
		Input: Input{
			Now:       now,
			Telemetry: &telemetry.Summary{},
		},
		Width: 100,
	})
	if strings.Contains(out, "telemetry:") {
		t.Errorf("expected telemetry line to be omitted when empty, got:\n%s", out)
	}
}

// checkBriefInvariants validates the core brief digest invariants:
// non-empty output, summary header prefix, strictly <= 7 lines, width cap,
// and absence of raw ANSI escapes or control characters.
func checkBriefInvariants(out string, width int) error {
	lines := briefLines(out)
	if len(lines) == 0 {
		return fmt.Errorf("empty brief output")
	}
	if len(lines) > maxBriefLines {
		return fmt.Errorf("brief has %d lines, exceeds max %d", len(lines), maxBriefLines)
	}
	if !strings.HasPrefix(lines[0], "spindle: ") {
		return fmt.Errorf("line 0 missing 'spindle: ' prefix: %q", lines[0])
	}
	for i, l := range lines {
		if width > 0 && termwidth.Width(l) > width {
			return fmt.Errorf("line %d width %d exceeds %d: %q", i, termwidth.Width(l), width, l)
		}
		if strings.Contains(l, "\x1b[") {
			return fmt.Errorf("line %d contains raw ANSI escape: %q", i, l)
		}
	}
	return nil
}

// TestBriefInvariantCheckerNegativeControls proves metric validity: the brief
// invariant checker passes on real Brief outputs (positive control) and fails
// for the exact planted defect on representative broken briefs (negative controls).
func TestBriefInvariantCheckerNegativeControls(t *testing.T) {
	// Positive control: real Brief output passes.
	valid := Brief(BriefInput{
		Input: Input{Now: now},
		Width: 60,
	})
	if err := checkBriefInvariants(valid, 60); err != nil {
		t.Fatalf("positive control failed: %v", err)
	}

	// Negative controls: each planted defect must be caught for the right reason.
	negatives := []struct {
		name      string
		output    string
		width     int
		wantError string
	}{
		{
			name:      "empty output",
			output:    "",
			width:     60,
			wantError: "empty brief output",
		},
		{
			name:      "exceeds 7 lines",
			output:    "spindle: 50% (1/2 tasks; 1 running)\ndone: a\nrunning: b (building)\nnext: c\nblockers: d: err\nfriction: e (2 rounds)\ntelemetry: r1=80%\nextra: line 8\n",
			width:     100,
			wantError: "exceeds max 7",
		},
		{
			name:      "exceeds width budget",
			output:    "spindle: 50% (1/2 tasks; 1 running)\nrunning: " + strings.Repeat("x", 80) + "\n",
			width:     60,
			wantError: "exceeds 60",
		},
		{
			name:      "missing summary header",
			output:    "running: a (building)\n",
			width:     60,
			wantError: "missing 'spindle: ' prefix",
		},
		{
			name:      "contains raw ANSI escape",
			output:    "spindle: \x1b[31merror\x1b[0m\n",
			width:     60,
			wantError: "raw ANSI escape",
		},
	}

	for _, tc := range negatives {
		t.Run(tc.name, func(t *testing.T) {
			err := checkBriefInvariants(tc.output, tc.width)
			if err == nil {
				t.Fatalf("negative control %q unexpectedly passed", tc.name)
			}
			if !strings.Contains(err.Error(), tc.wantError) {
				t.Fatalf("negative control %q failed with %q, want substring %q", tc.name, err.Error(), tc.wantError)
			}
		})
	}
}

// checkBriefPurity statically enforces that brief.go remains pure with zero
// filesystem, git/subprocess, or ambient clock calls.
func checkBriefPurity(filename string, src []byte) error {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, filename, src, 0)
	if err != nil {
		return fmt.Errorf("parse %s: %w", filename, err)
	}
	forbiddenImports := map[string]string{
		"os":            "filesystem/env",
		"os/exec":       "subprocess/git",
		"io/fs":         "filesystem",
		"path/filepath": "filesystem",
		"syscall":       "os/syscall",
	}
	for _, imp := range f.Imports {
		path, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			continue
		}
		if kind, bad := forbiddenImports[path]; bad {
			return fmt.Errorf("forbidden %s import %q", kind, path)
		}
		if strings.Contains(path, "/gitx") || strings.Contains(path, "/trunk") || strings.Contains(path, "/dispatch") {
			return fmt.Errorf("forbidden git/repo import %q", path)
		}
	}
	var clockErr error
	ast.Inspect(f, func(n ast.Node) bool {
		if clockErr != nil {
			return false
		}
		sel, ok := n.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		ident, ok := sel.X.(*ast.Ident)
		if !ok || ident.Name != "time" {
			return true
		}
		switch sel.Sel.Name {
		case "Now", "Since", "Until":
			clockErr = fmt.Errorf("forbidden ambient clock call time.%s", sel.Sel.Name)
			return false
		}
		return true
	})
	return clockErr
}

// TestBriefPurityGuard enforces the purity decision for taskstatus.Brief (no
// git, filesystem, or clock calls) and validates the guard with planted
// negative controls.
func TestBriefPurityGuard(t *testing.T) {
	src, err := os.ReadFile("brief.go")
	if err != nil {
		t.Fatalf("read brief.go: %v", err)
	}
	if err := checkBriefPurity("brief.go", src); err != nil {
		t.Fatalf("brief.go violated purity constraint: %v", err)
	}

	negatives := []struct {
		name      string
		src       string
		wantError string
	}{
		{
			name:      "filesystem import",
			src:       "package taskstatus\nimport \"os\"\nvar _ = os.Stat\n",
			wantError: `forbidden filesystem/env import "os"`,
		},
		{
			name:      "git subprocess import",
			src:       "package taskstatus\nimport \"os/exec\"\nvar _ = exec.Command\n",
			wantError: `forbidden subprocess/git import "os/exec"`,
		},
		{
			name:      "gitx package import",
			src:       "package taskstatus\nimport \"github.com/stanlrt/spindle/internal/gitx\"\nvar _ = gitx.Open\n",
			wantError: `forbidden git/repo import`,
		},
		{
			name:      "ambient clock call",
			src:       "package taskstatus\nimport \"time\"\nfunc f() time.Time { return time.Now() }\n",
			wantError: "forbidden ambient clock call time.Now",
		},
	}
	for _, tc := range negatives {
		t.Run(tc.name, func(t *testing.T) {
			err := checkBriefPurity("planted.go", []byte(tc.src))
			if err == nil {
				t.Fatalf("purity guard failed to catch planted violation %q", tc.name)
			}
			if !strings.Contains(err.Error(), tc.wantError) {
				t.Fatalf("purity guard error = %q, want substring %q", err.Error(), tc.wantError)
			}
		})
	}
}
