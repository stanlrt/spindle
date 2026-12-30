package review

import (
	"path"
	"slices"
	"strings"

	"github.com/stanlrt/spindle/internal/task"
)

// DiffFile is one changed file in a candidate diff with its line churn.
type DiffFile struct {
	Path    string
	Added   int
	Deleted int
	Binary  bool
}

// Lines returns the total added and deleted lines of the file.
func (f DiffFile) Lines() int { return f.Added + f.Deleted }

// Shard is a disjoint subset of changed files reviewed together in one fresh
// session.
type Shard struct {
	Index int
	Files []DiffFile
	Lines int
}

// Paths returns the file paths in the shard in deterministic order.
func (s Shard) Paths() []string {
	out := make([]string, len(s.Files))
	for i, f := range s.Files {
		out[i] = f.Path
	}
	return out
}

// TotalLines returns the sum of added and deleted lines across files.
func TotalLines(files []DiffFile) int {
	total := 0
	for _, f := range files {
		total += f.Lines()
	}
	return total
}

// PartitionShards splits files deterministically into disjoint shards whose
// line counts do not exceed maxLines. A single file larger than maxLines gets
// its own shard. When maxLines <= 0 or total lines <= maxLines (or len <= 1),
// all files stay in one shard.
func PartitionShards(files []DiffFile, maxLines int) []Shard {
	if len(files) == 0 {
		return nil
	}
	// Deduplicate identical paths deterministically so shards stay strictly disjoint.
	byPath := map[string]DiffFile{}
	for _, f := range files {
		if prev, ok := byPath[f.Path]; ok {
			prev.Added += f.Added
			prev.Deleted += f.Deleted
			prev.Binary = prev.Binary || f.Binary
			byPath[f.Path] = prev
		} else {
			byPath[f.Path] = f
		}
	}
	sorted := make([]DiffFile, 0, len(byPath))
	for _, f := range byPath {
		sorted = append(sorted, f)
	}
	slices.SortFunc(sorted, func(a, b DiffFile) int {
		return strings.Compare(a.Path, b.Path)
	})
	total := TotalLines(sorted)
	if maxLines <= 0 || total <= maxLines || len(sorted) == 1 {
		return []Shard{{Index: 0, Files: sorted, Lines: total}}
	}
	var shards []Shard
	var cur []DiffFile
	curLines := 0
	flush := func() {
		if len(cur) == 0 {
			return
		}
		shards = append(shards, Shard{Index: len(shards), Files: cur, Lines: curLines})
		cur = nil
		curLines = 0
	}
	for _, f := range sorted {
		fl := f.Lines()
		if len(cur) > 0 && curLines+fl > maxLines {
			flush()
		}
		cur = append(cur, f)
		curLines += fl
		if curLines >= maxLines {
			flush()
		}
	}
	flush()
	return shards
}

// AggregateShardReviews combines the reports of disjoint shard reviews into a
// single review. Any shard finding or non-full coverage causes Verdict = Fail.
// All shards must pass with full coverage for the aggregate verdict to be Pass.
func AggregateShardReviews(reviews []task.Review, asked []task.Question) task.Review {
	if len(reviews) == 0 {
		return task.Review{}
	}
	agg := task.Review{
		Verdict:  task.Pass,
		Coverage: task.CoverageFull,
	}
	seenFinding := map[[2]string]int{}
	seenFile := map[string]bool{}
	var notChecked []string

	for _, r := range reviews {
		if r.Verdict != task.Pass || r.Coverage != task.CoverageFull || len(r.Findings) > 0 {
			agg.Verdict = task.Fail
		}
		if r.Coverage != task.CoverageFull {
			agg.Coverage = task.CoveragePartial
		}
		for _, f := range r.Findings {
			key := [2]string{strings.ToLower(strings.TrimSpace(f.Rule)), strings.TrimSpace(f.Place)}
			if idx, ok := seenFinding[key]; ok {
				for _, q := range f.Questions {
					if !slices.Contains(agg.Findings[idx].Questions, q) {
						agg.Findings[idx].Questions = append(agg.Findings[idx].Questions, q)
					}
				}
			} else {
				fCopy := f
				fCopy.Questions = slices.Clone(f.Questions)
				seenFinding[key] = len(agg.Findings)
				agg.Findings = append(agg.Findings, fCopy)
			}
		}
		for _, f := range r.ReviewedFiles {
			if !seenFile[f] {
				seenFile[f] = true
				agg.ReviewedFiles = append(agg.ReviewedFiles, f)
			}
		}
		if nc := strings.TrimSpace(r.NotChecked); nc != "" && !strings.EqualFold(strings.TrimRight(nc, "."), "none") {
			if !slices.Contains(notChecked, nc) {
				notChecked = append(notChecked, nc)
			}
		}
	}
	slices.Sort(agg.ReviewedFiles)
	if len(notChecked) == 0 {
		agg.NotChecked = "None"
	} else {
		agg.NotChecked = strings.Join(notChecked, "; ")
	}

	// Merge answers per question across shards using conservative semantics.
	for _, q := range asked {
		merged := mergeQuestionAnswers(q, reviews)
		if merged.Question != "" {
			agg.Answers = append(agg.Answers, merged)
		}
	}
	if !agg.Passed(asked) {
		agg.Verdict = task.Fail
	}
	return agg
}

func mergeQuestionAnswers(q task.Question, reviews []task.Review) task.Answer {
	var best task.Reply
	var evidences []string
	for _, r := range reviews {
		for _, a := range r.Answers {
			if a.Question != q.Name || a.Text != q.Text {
				continue
			}
			if ev := strings.TrimSpace(a.Evidence); ev != "" && !slices.Contains(evidences, ev) {
				evidences = append(evidences, ev)
			}
			best = combineReply(q.Kind, best, a.Reply)
		}
	}
	if best == "" {
		return task.Answer{}
	}
	return task.Answer{
		Question: q.Name,
		Text:     q.Text,
		Reply:    best,
		Evidence: strings.Join(evidences, "; "),
	}
}

func combineReply(kind task.QuestionKind, a, b task.Reply) task.Reply {
	if a == "" {
		return b
	}
	if b == "" {
		return a
	}
	switch kind {
	case task.AskRule:
		// Only "yes" passes: "no" beats "unsure" beats "yes".
		return worstOf(a, b, task.No, task.Unsure, task.Yes)
	case task.AskUnguarded:
		// Only "no" passes: "yes" beats "unsure" beats "no".
		return worstOf(a, b, task.Yes, task.Unsure, task.No)
	case task.AskType:
		// Any "yes" or "unsure" adds the type: "yes" beats "unsure" beats "no".
		return worstOf(a, b, task.Yes, task.Unsure, task.No)
	}
	return a
}

func worstOf(a, b task.Reply, order ...task.Reply) task.Reply {
	for _, r := range order {
		if a == r || b == r {
			return r
		}
	}
	return a
}

// IsTestFile reports whether a repository-relative path looks like a test file
// using language-agnostic path conventions.
func IsTestFile(p string) bool {
	trimmed := strings.TrimPrefix(p, "./")
	origBase := path.Base(trimmed)
	origStem := strings.TrimSuffix(origBase, path.Ext(origBase))

	lower := strings.ToLower(trimmed)
	base := path.Base(lower)
	parts := strings.Split(lower, "/")
	for _, seg := range parts[:len(parts)-1] {
		if seg == "test" || seg == "tests" || seg == "__tests__" || seg == "spec" || seg == "specs" {
			return true
		}
	}
	if strings.HasPrefix(base, "test_") || strings.HasPrefix(base, "spec_") {
		return true
	}
	stem := strings.TrimSuffix(base, path.Ext(base))
	return strings.HasSuffix(stem, "_test") ||
		strings.HasSuffix(stem, ".test") ||
		strings.HasSuffix(stem, "_spec") ||
		strings.HasSuffix(stem, ".spec") ||
		strings.HasSuffix(origStem, "Test") ||
		strings.HasSuffix(origStem, "Tests")
}

// HasTestFile reports whether any changed file in files is a test file.
func HasTestFile(files []DiffFile) bool {
	return slices.ContainsFunc(files, func(f DiffFile) bool { return IsTestFile(f.Path) })
}
