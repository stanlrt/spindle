package review

import (
	"slices"
	"testing"

	"github.com/stanlrt/spindle/internal/task"
)

func TestPartitionShards(t *testing.T) {
	files := []DiffFile{
		{Path: "c.go", Added: 600, Deleted: 400},
		{Path: "a.go", Added: 800, Deleted: 200},
		{Path: "b.go", Added: 1500, Deleted: 0},
		{Path: "d.go", Added: 4000, Deleted: 100}, // larger than threshold -> own shard
		{Path: "e.go", Added: 300, Deleted: 200},
	}

	// Disabled sharding (0) keeps everything in one sorted shard.
	one := PartitionShards(files, 0)
	if len(one) != 1 || one[0].Lines != 8100 {
		t.Fatalf("maxLines=0: got %d shards (%+v)", len(one), one)
	}
	if want := []string{"a.go", "b.go", "c.go", "d.go", "e.go"}; !slices.Equal(one[0].Paths(), want) {
		t.Errorf("sorted paths = %v, want %v", one[0].Paths(), want)
	}

	// Threshold 3000 splits into disjoint shards respecting budget and isolating oversized file.
	shards := PartitionShards(files, 3000)
	if len(shards) != 4 {
		t.Fatalf("got %d shards, want 4: %+v", len(shards), shards)
	}
	wantPaths := [][]string{
		{"a.go", "b.go"}, // 1000 + 1500 = 2500
		{"c.go"},         // 1000 (next is 4100 > 3000)
		{"d.go"},         // 4100 (own shard)
		{"e.go"},         // 500
	}
	var all []string
	for i, s := range shards {
		if s.Index != i {
			t.Errorf("shard %d index = %d", i, s.Index)
		}
		if !slices.Equal(s.Paths(), wantPaths[i]) {
			t.Errorf("shard %d paths = %v, want %v", i, s.Paths(), wantPaths[i])
		}
		all = append(all, s.Paths()...)
	}
	if want := []string{"a.go", "b.go", "c.go", "d.go", "e.go"}; !slices.Equal(all, want) {
		t.Errorf("union of shards = %v, want %v", all, want)
	}

	// Duplicate paths are deduplicated so shards stay disjoint.
	dups := PartitionShards([]DiffFile{
		{Path: "a.go", Added: 20, Deleted: 0},
		{Path: "a.go", Added: 10, Deleted: 5},
		{Path: "b.go", Added: 30, Deleted: 0},
	}, 40)
	if len(dups) != 2 || !slices.Equal(dups[0].Paths(), []string{"a.go"}) || dups[0].Lines != 35 || !slices.Equal(dups[1].Paths(), []string{"b.go"}) {
		t.Errorf("dedup shards = %+v", dups)
	}
}

func TestAggregateShardReviews(t *testing.T) {
	asked := append([]task.Question{
		task.TypeQuestion("payments", "Prices"),
	}, task.StandingQuestions()...)

	mkPass := func(files []string, paymentReply task.Reply) task.Review {
		return task.Review{
			Verdict:       task.Pass,
			Coverage:      task.CoverageFull,
			ReviewedFiles: files,
			NotChecked:    "None",
			Answers: []task.Answer{
				{Question: "type/payments", Text: asked[0].Text, Reply: paymentReply, Evidence: "checked"},
				{Question: "reached", Text: asked[1].Text, Reply: task.Yes, Evidence: "main.go"},
				{Question: "unguarded-rule", Text: asked[2].Text, Reply: task.No, Evidence: "none"},
			},
		}
	}

	// Two passing shards: one says "no" to payments, other says "yes" -> aggregate says "yes" and passes.
	agg := AggregateShardReviews([]task.Review{
		mkPass([]string{"a.go"}, task.No),
		mkPass([]string{"b.go"}, task.Yes),
	}, asked)
	if !agg.Passed(asked) {
		t.Fatalf("expected aggregate pass, got %+v", agg)
	}
	if agg.Reply(asked[0]) != task.Yes {
		t.Errorf("type/payments reply = %q, want yes", agg.Reply(asked[0]))
	}
	if !slices.Equal(agg.ReviewedFiles, []string{"a.go", "b.go"}) {
		t.Errorf("reviewed files = %v", agg.ReviewedFiles)
	}

	// One passing shard + one failing shard -> aggregate fails and preserves finding.
	failShard := mkPass([]string{"b.go"}, task.No)
	failShard.Verdict = task.Fail
	failShard.Findings = []task.Finding{{Rule: "wrap errors", Place: "b.go:9", Reason: "bare err"}}
	aggFail := AggregateShardReviews([]task.Review{mkPass([]string{"a.go"}, task.No), failShard}, asked)
	if aggFail.Verdict != task.Fail || len(aggFail.Findings) != 1 {
		t.Fatalf("expected aggregate fail with 1 finding, got %+v", aggFail)
	}

	// One partial-coverage or empty-coverage shard causes aggregate fail (for both 1-shard and multi-shard).
	for _, badCov := range []task.Coverage{task.CoveragePartial, "", task.Coverage("unknown")} {
		bad := mkPass([]string{"b.go"}, task.No)
		bad.Coverage = badCov
		aggMulti := AggregateShardReviews([]task.Review{mkPass([]string{"a.go"}, task.No), bad}, asked)
		if aggMulti.Verdict != task.Fail || aggMulti.Coverage != task.CoveragePartial {
			t.Errorf("multi coverage=%q: got verdict=%q cov=%q", badCov, aggMulti.Verdict, aggMulti.Coverage)
		}
		aggSingle := AggregateShardReviews([]task.Review{bad}, asked)
		if aggSingle.Verdict != task.Fail || aggSingle.Coverage != task.CoveragePartial {
			t.Errorf("single coverage=%q: got verdict=%q cov=%q", badCov, aggSingle.Verdict, aggSingle.Coverage)
		}
	}

	// Deduplicating findings across shards merges their Questions without mutating input.
	f1 := mkPass([]string{"a.go"}, task.No)
	f1.Verdict = task.Fail
	f1.NotChecked = "network calls"
	f1.Findings = []task.Finding{{Rule: "wrap errors", Place: "x.go:5", Reason: "bare", Questions: []string{"accept/1"}}}
	f2 := mkPass([]string{"b.go"}, task.No)
	f2.Verdict = task.Fail
	f2.NotChecked = "network calls"
	f2.Findings = []task.Finding{{Rule: "Wrap Errors", Place: "x.go:5", Reason: "bare", Questions: []string{"gate/arch", "accept/1"}}}
	aggDup := AggregateShardReviews([]task.Review{f1, f2}, asked)
	if len(aggDup.Findings) != 1 || !slices.Equal(aggDup.Findings[0].Questions, []string{"accept/1", "gate/arch"}) {
		t.Errorf("merged finding questions = %+v", aggDup.Findings)
	}
	if aggDup.NotChecked != "network calls" {
		t.Errorf("notChecked should deduplicate, got %q", aggDup.NotChecked)
	}
}

func TestIsTestFile(t *testing.T) {
	for _, p := range []string{"foo_test.go", "src/app.test.ts", "tests/unit.py", "pkg/test_auth.py", "a/b.spec.js", "AuthTest.java", "src/UserServiceTest.kt", "OrderTests.cs"} {
		if !IsTestFile(p) {
			t.Errorf("IsTestFile(%q) = false, want true", p)
		}
	}
	for _, p := range []string{"foo.go", "src/app.ts", "README.md", "contest.go", "Latest.java"} {
		if IsTestFile(p) {
			t.Errorf("IsTestFile(%q) = true, want false", p)
		}
	}
}
