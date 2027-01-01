package dispatch

import (
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/lifecycle"
	"github.com/stanlrt/spindle/internal/review"
	"github.com/stanlrt/spindle/internal/task"
)

func TestReviewerLaunchPromptRespectsArgvBudget(t *testing.T) {
	tk := task.Task{ID: "big-diff", Title: "Large cross-vendor reviewed task"}
	shard := review.Shard{
		Index: 0,
		Files: []review.DiffFile{{Path: "src/app.ts", Added: 2500}},
		Lines: 2500,
	}
	qs := []task.Question{{Name: "q1", Kind: task.AskRule, Text: "Does the feature handle empty state?"}}

	t.Run("small diff stays inline", func(t *testing.T) {
		smallDiff := "+const ok = true;\n"
		full := buildReviewerPrompt(tk, lifecycle.Record{}, shard, 1, qs, nil, nil, nil, nil, nil, smallDiff)
		got := reviewerLaunchPrompt(tk, lifecycle.Record{}, shard, 1, qs, nil, nil, nil, nil, nil, full)
		if got != full {
			t.Fatalf("small prompt should stay inline")
		}
		if !strings.Contains(got, smallDiff) {
			t.Fatalf("expected inline diff in small prompt")
		}
	})

	t.Run("large 200 KiB diff offloads to review-diff.patch while keeping schema and questions", func(t *testing.T) {
		largeDiff := strings.Repeat("+const line = '0123456789abcdef0123456789abcdef';\n", 4000) // ~208 KiB
		caps := []reviewCapability{{Name: "browser", Tool: "chrome-devtools-axi"}}
		evidence := []string{"browser evidence receipt: VERIFIED (2 screenshots)"}
		full := buildReviewerPrompt(tk, lifecycle.Record{}, shard, 1, qs, caps, nil, evidence, nil, nil, largeDiff)
		if len(full) <= 131037 {
			t.Fatalf("expected full prompt > 131037 bytes, got %d", len(full))
		}
		got := reviewerLaunchPrompt(tk, lifecycle.Record{}, shard, 1, qs, caps, nil, evidence, nil, nil, full)
		if len(got) > maxInlineLaunchPromptBytes {
			t.Fatalf("launch prompt = %d bytes, want <= %d", len(got), maxInlineLaunchPromptBytes)
		}
		for _, want := range []string{
			".spindle/" + reviewDiffFile,
			".spindle/" + reviewPromptFile,
			"q1: Does the feature handle empty state?",
			"src/app.ts",
			"browser evidence receipt: VERIFIED (2 screenshots)",
			"spindle task finish --report " + reviewReportFile,
		} {
			if !strings.Contains(got, want) {
				t.Errorf("launch prompt missing %q", want)
			}
		}
	})

	t.Run("oversized metadata falls back to compact bootstrap referencing review-prompt.md", func(t *testing.T) {
		hugeRec := lifecycle.Record{
			Corrections: []lifecycle.Message{{Text: strings.Repeat("correction detail ", 5000)}},
		}
		full := buildReviewerPrompt(tk, hugeRec, shard, 1, qs, nil, nil, nil, nil, nil, "+x\n")
		got := reviewerLaunchPrompt(tk, hugeRec, shard, 1, qs, nil, nil, nil, nil, nil, full)
		if len(got) > maxInlineLaunchPromptBytes {
			t.Fatalf("fallback prompt = %d bytes, want <= %d", len(got), maxInlineLaunchPromptBytes)
		}
		for _, want := range []string{
			".spindle/" + reviewPromptFile,
			".spindle/" + reviewDiffFile,
			"spindle task finish --report " + reviewReportFile,
		} {
			if !strings.Contains(got, want) {
				t.Errorf("fallback prompt missing %q", want)
			}
		}
	})
}
