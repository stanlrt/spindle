package dispatch

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/stanlrt/spindle/internal/atomicfile"
	"github.com/stanlrt/spindle/internal/gate"
	"github.com/stanlrt/spindle/internal/gitx"
	"github.com/stanlrt/spindle/internal/glob"
	"github.com/stanlrt/spindle/internal/lifecycle"
	"github.com/stanlrt/spindle/internal/mergepolicy"
	"github.com/stanlrt/spindle/internal/review"
	"github.com/stanlrt/spindle/internal/rounds"
	"github.com/stanlrt/spindle/internal/session"
	"github.com/stanlrt/spindle/internal/task"
	"github.com/stanlrt/spindle/internal/trunk"
	"github.com/stanlrt/spindle/internal/workspace"
)

const (
	roleReviewer               = "reviewer"
	reviewQuestionsFile        = "review-questions.json"
	reviewPromptFile           = "review-prompt.md"
	reviewDiffFile             = "review-diff.patch"
	reviewReportFile           = ".spindle/review.toml"
	maxInlineLaunchPromptBytes = 64 << 10
)

// reviewSpec is written into .spindle/review-questions.json inside the clean
// reviewer worktree so `spindle task finish --report <file>` validates the
// reviewer report against the exact asked questions and shard file coverage.
type reviewSpec struct {
	Questions     []task.Question `json:"questions"`
	ExpectedFiles []string        `json:"expected_files"`
}

// selectReviewerProfiles picks the reviewer profile(s) for a builder profile
// according to [review] cross_vendor and dual_vendor settings, assuming all
// configured profiles are available.
func selectReviewerProfiles(c Control, builder Profile, dualVendor bool) (profiles []Profile, sameVendorNote bool, err error) {
	return selectReviewerProfilesWith(c, builder, dualVendor, nil)
}

// isProfileAvailable reports whether p's harness is supported by this binary
// and its CLI binary (for real harnesses) is installed on PATH.
func (r *Repo) isProfileAvailable(p Profile) bool {
	if r.Harnesses != nil && r.Harnesses[p.Harness] == nil {
		return false
	}
	return isHarnessBinaryAvailable(p.Harness, r.Machine.lookPath())
}

// selectReviewerProfiles picks reviewer profile(s) using r's host harness
// availability checks so cross_vendor = "prefer" gracefully falls back when an
// optional cross-vendor harness is not installed on this machine.
func (r *Repo) selectReviewerProfiles(c Control, builder Profile, dualVendor bool) (profiles []Profile, sameVendorNote bool, err error) {
	return selectReviewerProfilesWith(c, builder, dualVendor, r.isProfileAvailable)
}

// selectReviewerProfilesWith picks the reviewer profile(s) for a builder
// profile according to [review] cross_vendor and dual_vendor settings. It is
// strictly model-agnostic, comparing only Profile.EffectiveVendor(). When
// available is non-nil, harnesses that are not installed on this machine are
// skipped under cross_vendor = "prefer" (falling back to another installed
// cross-vendor profile or the builder's own profile) and reported clearly under
// cross_vendor = "require". sameVendorNote is true only when cross_vendor =
// "prefer" fell back to a same-vendor reviewer.
func selectReviewerProfilesWith(c Control, builder Profile, dualVendor bool, available func(Profile) bool) (profiles []Profile, sameVendorNote bool, err error) {
	sortedNames := slices.Sorted(maps.Keys(c.Profiles))
	builderVendor := builder.EffectiveVendor()
	avail := func(p Profile) bool {
		if available == nil {
			return true
		}
		return available(p)
	}

	findDistinct := func(requireAvail bool, excludeVendors ...string) (Profile, bool) {
		for _, name := range sortedNames {
			p := c.Profiles[name]
			if p.Executor == "small" {
				continue // never auto-select a small executor as reviewer
			}
			if slices.Contains(excludeVendors, p.EffectiveVendor()) {
				continue
			}
			if requireAvail && !avail(p) {
				continue
			}
			return p, true
		}
		return Profile{}, false
	}

	missingHint := func(harness string) string {
		if bin, ok := harnessBinary(harness); ok && bin != harness {
			return fmt.Sprintf("%s (%s)", harness, bin)
		}
		return harness
	}

	var primary Profile
	switch {
	case builder.Reviewer != "":
		rp, ok := c.Profiles[builder.Reviewer]
		if !ok {
			return nil, false, fmt.Errorf("%s: profile %q names unknown reviewer %q", controlFile, builder.Name, builder.Reviewer)
		}
		if c.Review.CrossVendor == CrossVendorRequire {
			if rp.EffectiveVendor() == builderVendor {
				return nil, false, fmt.Errorf("profile %q names reviewer %q with the same vendor %q, but review.cross_vendor = \"require\"; configure a cross-vendor reviewer profile or set review.cross_vendor = \"prefer\"", builder.Name, rp.Name, builderVendor)
			}
			if !avail(rp) {
				return nil, false, fmt.Errorf("profile %q names reviewer %q using harness %s, which is not installed on PATH, and review.cross_vendor = \"require\"; install %s or set review.cross_vendor = \"prefer\"", builder.Name, rp.Name, missingHint(rp.Harness), missingHint(rp.Harness))
			}
			primary = rp
		} else if c.Review.CrossVendor == CrossVendorPrefer {
			if avail(rp) {
				primary = rp
				sameVendorNote = rp.EffectiveVendor() == builderVendor
			} else if alt, ok := findDistinct(true, builderVendor); ok {
				primary = alt
				sameVendorNote = false
			} else if builder.Executor == "small" {
				// Never fall back to small self-review; small without an
				// available stronger reviewer has no end reviewer.
				return nil, false, nil
			} else {
				primary = builder
				sameVendorNote = true
			}
		} else { // CrossVendorOff
			primary = rp
			sameVendorNote = false
		}
	case builder.Executor == "small":
		// Per spec: small without an explicit stronger reviewer has no end reviewer.
		return nil, false, nil
	case c.Review.CrossVendor == CrossVendorRequire:
		if rp, ok := findDistinct(true, builderVendor); ok {
			primary = rp
		} else if unavail, had := findDistinct(false, builderVendor); had {
			return nil, false, fmt.Errorf("review.cross_vendor = \"require\", but no cross-vendor reviewer harness is installed on PATH (configured profile %q uses %s); install %s or set review.cross_vendor = \"prefer\"", unavail.Name, missingHint(unavail.Harness), missingHint(unavail.Harness))
		} else {
			return nil, false, fmt.Errorf("review.cross_vendor = \"require\", but every configured profile uses vendor %q; add a profile with another vendor or set review.cross_vendor = \"prefer\"", builderVendor)
		}
	case c.Review.CrossVendor == CrossVendorPrefer:
		if rp, ok := findDistinct(true, builderVendor); ok {
			primary = rp
		} else {
			primary = builder
			sameVendorNote = true
		}
	default: // CrossVendorOff
		primary = builder
		sameVendorNote = false
	}

	if !dualVendor {
		return []Profile{primary}, sameVendorNote, nil
	}

	// Dual-vendor requires two reviewers with distinct vendors.
	second, ok := findDistinct(true, primary.EffectiveVendor(), builderVendor)
	if !ok {
		second, ok = findDistinct(true, primary.EffectiveVendor())
	}
	if !ok {
		if unavail, had := findDistinct(false, primary.EffectiveVendor()); had {
			return nil, false, fmt.Errorf("dual-vendor review is required for this change, but no second-vendor reviewer harness is installed on PATH (configured profile %q uses %s); install %s", unavail.Name, missingHint(unavail.Harness), missingHint(unavail.Harness))
		}
		return nil, false, fmt.Errorf("dual-vendor review is required for this change, but all configured profiles use vendor %q; add a second profile with a distinct vendor", primary.EffectiveVendor())
	}
	return []Profile{primary, second}, false, nil
}

// gateFilesForPolicy returns the dynamic globs for mergepolicy's built-in
// "gates" type: every existing gate folder on trunk, owns globs of every trunk
// gate, parity.toml, CI workflows, and harness hook settings. New proposed
// gates on a branch are excluded.
func gateFilesForPolicy(v *view) []string {
	out := []string{
		"docs/spindle/parity.toml",
		".github/workflows/**",
		".gitlab-ci.yml",
		".circleci/**",
		"ci/**",
		".agents/hooks.json",
		".claude/settings.json",
		".claude/settings.local.json",
		".codex/hooks.json",
		".codex/config.toml",
		"hooks/**",
		".spindle/hooks/**",
	}
	for _, g := range v.gates {
		out = append(out, gate.Dir+"/"+g.Name+"/**")
		out = append(out, g.Owns...)
	}
	out = append(out, v.pluginProtectedGlobs...)
	return out
}

// isSensitiveMergeType reports whether typ is a built-in sensitive type
// (login, payments, migrations, gates) or requires human approval / dual-vendor
// review. Files matching any sensitive type never use shared patch-hunk hashing.
func isSensitiveMergeType(typ mergepolicy.Type) bool {
	switch typ.Name {
	case "login", "payments", "migrations", mergepolicy.Gates:
		return true
	}
	return typ.Merge == mergepolicy.Ask || typ.DualVendor
}

// sharedPatchHashPolicy returns a deterministic cache key and predicate telling
// Trunk.ReviewKeyWithPatchHash which changed non-binary files qualify for
// whitespace-sensitive patch-hunk hashing across clean rebases:
//   - repo-wide review.dual_vendor must be false and top-level merge must not
//     be "ask", AND
//   - path must match a glob in v.control.Shared, AND
//   - path must NOT match any sensitive merge-policy type (login, payments,
//     migrations, gates, or any type with Merge == Ask or DualVendor == true), AND
//   - path must NOT match any protected gate/control/hook file
//     (gateFilesForPolicy(v), .spindle.toml, or docs/spindle/gates/**).
func sharedPatchHashPolicy(v *view) (string, func(path string) bool) {
	if v == nil || len(v.control.Shared) == 0 || v.control.Review.DualVendor || v.control.Policy.Merge == mergepolicy.Ask {
		return "", nil
	}
	sharedGlobs := slices.Clone(v.control.Shared)
	excluded := []string{
		mergepolicy.File,
		gate.Dir,
		gate.Dir + "/**",
	}
	excluded = append(excluded, gateFilesForPolicy(v)...)
	for _, typ := range v.control.Policy.Types {
		if isSensitiveMergeType(typ) {
			excluded = append(excluded, typ.Paths...)
		}
	}
	sortedShared := slices.Clone(sharedGlobs)
	slices.Sort(sortedShared)
	sortedExcluded := slices.Clone(excluded)
	slices.Sort(sortedExcluded)
	sortedExcluded = slices.Compact(sortedExcluded)

	h := sha256.New()
	fmt.Fprintf(h, "m\x00%s\x00dv\x00%t\x00", v.control.Policy.Merge, v.control.Review.DualVendor)
	for _, g := range sortedShared {
		fmt.Fprintf(h, "s\x00%s\x00", g)
	}
	for _, g := range sortedExcluded {
		fmt.Fprintf(h, "x\x00%s\x00", g)
	}
	key := hex.EncodeToString(h.Sum(nil))
	return key, func(path string) bool {
		if !slices.ContainsFunc(sharedGlobs, func(g string) bool { return glob.Match(g, path) }) {
			return false
		}
		if slices.ContainsFunc(sortedExcluded, func(g string) bool { return g == path || glob.Match(g, path) }) {
			return false
		}
		return true
	}
}

// reviewQuestions collects every question the end reviewer must answer for t
// on the candidate: standing questions, task accept questions, matching trunk
// question gates, and merge-policy type questions not already matched by path.
func reviewQuestions(t task.Task, v *view, allFiles, nonClosingFiles []string) []task.Question {
	var qs []task.Question
	qs = append(qs, task.StandingQuestions()...)
	qs = append(qs, t.Questions()...)
	qs = append(qs, gate.SelectQuestions(v.gates, nonClosingFiles)...)
	qs = append(qs, v.control.Policy.Questions(mergepolicy.Change{
		Files:     allFiles,
		GateFiles: gateFilesForPolicy(v),
	})...)
	return qs
}

// allReviewQuestions returns reviewQuestions plus any path-matched declarative
// ReviewQuestions emitted by configured plugins.
func (r *Repo) allReviewQuestions(ctx context.Context, t task.Task, v *view, allFiles, nonClosingFiles []string) []task.Question {
	qs := reviewQuestions(t, v, allFiles, nonClosingFiles)
	qs = append(qs, r.pluginReviewQuestions(ctx, v, nonClosingFiles)...)
	return qs
}

// requiresDualVendor reports whether [review].dual_vendor or any matched
// change type (by path or, when rev is non-nil, by reviewer recognition)
// requires two distinct-vendor reviewer passes.
func requiresDualVendor(v *view, allFiles []string, rev *task.Review) bool {
	if v.control.Review.DualVendor {
		return true
	}
	gateFiles := gateFilesForPolicy(v)
	var reviewReport task.Review
	if rev != nil {
		reviewReport = *rev
	} else {
		// Path-only check before review runs: answer "no" to type questions so
		// only path-matched types trigger upfront dual-vendor planning.
		reviewReport = task.Review{Verdict: task.Pass, Coverage: task.CoverageFull}
		for _, typ := range v.control.Policy.Types {
			q := task.TypeQuestion(typ.Name, typ.Means)
			reviewReport.Answers = append(reviewReport.Answers, task.Answer{Question: q.Name, Text: q.Text, Reply: task.No})
		}
	}
	dec := v.control.Policy.Decide(mergepolicy.Change{
		Files:     allFiles,
		GateFiles: gateFiles,
		Review:    reviewReport,
	})
	for _, m := range dec.Types {
		for _, typ := range v.control.Policy.Types {
			if typ.Name == m.Type && typ.DualVendor {
				return true
			}
		}
	}
	return false
}

// isReviewCurrent reports whether r already holds a passing review valid for
// the candidate's reviewKey, current task/spec blobs, current questions,
// corrections history, and dual-vendor requirement.
func isReviewCurrent(r lifecycle.Record, reviewKey string, blobs lifecycle.Blobs, questions []task.Question, dualVendor bool) bool {
	if r.Review == nil || !r.Review.Passed {
		return false
	}
	if reviewKey == "" || r.Review.Key != reviewKey {
		return false
	}
	if r.Review.TaskBlob != blobs.Task || r.Review.SpecBlob != blobs.Spec {
		return false
	}
	if len(r.Undelivered()) > 0 {
		return false
	}
	if len(r.Corrections) > r.Review.CorrectionCount {
		return false
	}
	for _, corr := range r.Corrections {
		if corr.At.After(r.Review.At) {
			return false
		}
	}
	if !r.Review.Report.Passed(questions) {
		return false
	}
	if dualVendor {
		distinct := map[string]bool{}
		for _, v := range r.Review.Vendors {
			if v != "" {
				distinct[v] = true
			}
		}
		if len(distinct) < 2 {
			return false
		}
	}
	return true
}

func diffFilesFromStats(stats []trunk.DiffStat) []review.DiffFile {
	out := make([]review.DiffFile, len(stats))
	for i, s := range stats {
		out[i] = review.DiffFile{Path: s.Path, Added: s.Added, Deleted: s.Deleted, Binary: s.Binary}
	}
	return out
}

func nonClosingPaths(stats []trunk.DiffStat) []string {
	out := make([]string, len(stats))
	for i, s := range stats {
		out[i] = s.Path
	}
	return out
}

// fastPathEligible reports whether an explicitly opted-in [review.fast_path]
// allows skipping LLM end review for this candidate.
func fastPathEligible(v *view, t task.Task, bp Profile, stats []trunk.DiffStat, allFiles []string, rec lifecycle.Record, allGatesGreen bool) bool {
	fp := v.control.Review.FastPath
	if !fp.Enabled || !allGatesGreen || len(stats) == 0 {
		return false
	}
	// Never fast-path after any failed prior review.
	if rec.Review != nil && !rec.Review.Passed {
		return false
	}
	diffFiles := diffFilesFromStats(stats)
	for _, f := range diffFiles {
		if f.Binary {
			return false // binary diffs have 0 line count and cannot be judged tiny
		}
	}
	if review.TotalLines(diffFiles) > fp.MaxLines {
		return false
	}
	if fp.RequireTest && !review.HasTestFile(diffFiles) {
		return false
	}
	nonClosing := nonClosingPaths(stats)
	if len(t.Questions()) > 0 || len(gate.SelectQuestions(v.gates, nonClosing)) > 0 {
		return false
	}
	if v.control.Review.DualVendor || v.control.Policy.Merge == mergepolicy.Ask || bp.Merge == mergepolicy.Ask {
		return false
	}
	// Any sensitive (Ask or DualVendor) type without explicit paths (Paths == nil,
	// meaning reviewer-only recognition) disqualifies skipping the reviewer.
	for _, typ := range v.control.Policy.Types {
		if typ.Name == "gates" {
			continue
		}
		if typ.Paths == nil && (typ.Merge == mergepolicy.Ask || typ.DualVendor) {
			return false
		}
	}
	// Check path-matched types: any sensitive (Ask or DualVendor) type disqualifies fast-path.
	gateFiles := gateFilesForPolicy(v)
	noTypes := task.Review{Verdict: task.Pass, Coverage: task.CoverageFull}
	for _, typ := range v.control.Policy.Types {
		q := task.TypeQuestion(typ.Name, typ.Means)
		noTypes.Answers = append(noTypes.Answers, task.Answer{Question: q.Name, Text: q.Text, Reply: task.No})
	}
	dec := v.control.Policy.Decide(mergepolicy.Change{
		Files:     allFiles,
		GateFiles: gateFiles,
		Review:    noTypes,
	})
	if dec.Waits {
		return false
	}
	for _, m := range dec.Types {
		for _, typ := range v.control.Policy.Types {
			if typ.Name == m.Type && (typ.Merge == mergepolicy.Ask || typ.DualVendor) {
				return false
			}
		}
	}
	return true
}

// reviewNeeded reports whether the candidate requires an end review after gates
// pass. Files belonging to a part are skipped by end review.
func (r *Repo) reviewNeeded(ctx context.Context, tr *trunk.Trunk, v *view, rec lifecycle.Record, t task.Task, bp Profile, base, candCommit string, allGatesGreen bool) (needed bool, reviewKey string, err error) {
	reviewKey, stats, err := r.cachedReviewKey(ctx, tr, v, base, candCommit, t.ID)
	if err != nil {
		return false, "", err
	}
	if r.disableReview {
		return false, reviewKey, nil
	}
	if bp.Executor == "small" && bp.Reviewer == "" {
		return false, reviewKey, nil
	}
	nonPart := nonPartDiffStats(t, stats)
	nonPartPaths := nonClosingPaths(nonPart)
	if len(nonPartPaths) == 0 {
		return false, reviewKey, nil
	}
	allReviewFiles := candidateFiles(nonPartPaths, t.ID)
	pluginQs := r.pluginReviewQuestions(ctx, v, nonPartPaths)
	if len(pluginQs) == 0 && fastPathEligible(v, t, bp, nonPart, allReviewFiles, rec, allGatesGreen) {
		return false, reviewKey, nil
	}
	qs := append(reviewQuestions(t, v, allReviewFiles, nonPartPaths), pluginQs...)
	rKey := reviewDiffKey(t, stats, reviewKey)
	var existingRep *task.Review
	if rec.Review != nil && rec.Review.Passed && rec.Review.Key == rKey {
		existingRep = &rec.Review.Report
	}
	dual := requiresDualVendor(v, allReviewFiles, existingRep)
	blobs := r.effectiveReviewBlobs(ctx, tr, rec, v.blobs(t.ID))
	if isReviewCurrent(rec, rKey, blobs, qs, dual) {
		return false, reviewKey, nil
	}
	return true, reviewKey, nil
}

// candidateFiles returns non-closing changed files plus the closing marker so
// mergepolicy.Change.Files is never empty on a valid candidate.
func candidateFiles(nonClosing []string, taskID string) []string {
	out := slices.Clone(nonClosing)
	closing := closedDir + "/" + taskID + ".tsv"
	if !slices.Contains(out, closing) {
		out = append(out, closing)
	}
	return out
}

// review runs the end review stage for a candidate in clean detached
// worktree(s), supporting cross-vendor selection, optional dual-vendor review,
// deterministic sharding over large diffs, and strict coverage validation.
func (j *job) review(ctx context.Context) []lifecycle.Change {
	id := j.record.Task
	v := j.view
	t, open := v.graph.Task(id)
	if !open {
		if v.closed[id] != "" {
			return nil
		}
		return []lifecycle.Change{lifecycle.Input{Event: lifecycle.EventFolderGone, Text: missingFolderHelp(id)}}
	}
	bp, err := v.control.profile(t.Profile)
	if err != nil {
		return []lifecycle.Change{lifecycle.Input{Event: lifecycle.EventReviewerLost, Run: j.effect.Run, Text: err.Error()}}
	}
	cand := j.record.Candidate
	if cand == nil || cand.Commit == "" || cand.Base == "" {
		return []lifecycle.Change{lifecycle.Input{Event: lifecycle.EventReviewerLost, Run: j.effect.Run, Text: "candidate commit is missing for review"}}
	}
	// Sweep any orphaned .review-<id>-* worktrees/sessions left behind by an
	// earlier crash of serve before starting a fresh review.
	j.sweepReviewWorktrees(ctx, id)

	reviewKey, stats, err := j.cachedReviewKey(ctx, j.trunk, v, cand.Base, cand.Commit, id)
	if err != nil {
		return []lifecycle.Change{lifecycle.Input{Event: lifecycle.EventReviewerLost, Run: j.effect.Run, Text: err.Error()}}
	}
	nonPart := nonPartDiffStats(t, stats)
	nonPartPaths := nonClosingPaths(nonPart)
	if len(nonPartPaths) == 0 {
		return []lifecycle.Change{lifecycle.Input{Event: lifecycle.EventReviewPassed, Run: j.effect.Run}}
	}
	rKey := reviewDiffKey(t, stats, reviewKey)
	allFiles := candidateFiles(nonPartPaths, id)
	pluginQs, reviewCaps, reviewSkills := j.pluginReviewContext(ctx, v, nonPartPaths)
	qs := append(reviewQuestions(t, v, allFiles, nonPartPaths), pluginQs...)
	dual := requiresDualVendor(v, allFiles, nil)

	reviewerProfiles, sameVendorNote, err := j.selectReviewerProfiles(v.control, bp, dual)
	if err != nil {
		// Config error (e.g. cross_vendor = "require" or dual_vendor with only
		// one vendor): refuse launch without blaming a healthy harness.
		return []lifecycle.Change{lifecycle.LaunchRefused{Run: j.effect.Run, Reason: err.Error()}}
	}
	if len(reviewerProfiles) == 0 {
		// No reviewer configured (e.g. small profile without stronger reviewer).
		return []lifecycle.Change{lifecycle.Input{Event: lifecycle.EventReviewPassed, Run: j.effect.Run}}
	}

	diffFiles := diffFilesFromStats(nonPart)
	shards := review.PartitionShards(diffFiles, v.control.Review.ShardLines)
	if len(shards) == 0 {
		shards = []review.Shard{{Index: 0}}
	}

	corrCount := len(j.record.Corrections)
	var priorFindings []task.Finding
	if j.record.Review != nil && !j.record.Review.Passed {
		priorFindings = j.record.Review.Report.Findings
	}
	var builderAnswers []task.FindingAnswer
	if kept, kerr := j.keptClaim(j.record); kerr == nil {
		if rep, _ := task.ParseReport("report", []byte(kept.Report), rules(t)); len(rep.Answers) > 0 {
			builderAnswers = rep.Answers
		}
	}

	runVendorPass := func(passIdx int, rp Profile) (task.Review, error) {
		var shardReviews []task.Review
		for _, shard := range shards {
			sr, rerr := j.runReviewerShard(ctx, rp, t, cand, shard, len(shards), passIdx, qs, reviewCaps, reviewSkills, priorFindings, builderAnswers)
			if rerr != nil {
				return task.Review{}, rerr
			}
			shardReviews = append(shardReviews, sr)
		}
		return review.AggregateShardReviews(shardReviews, qs), nil
	}

	var (
		vendorReviews []task.Review
		vendorsUsed   []string
	)
	for passIdx := 0; passIdx < len(reviewerProfiles); passIdx++ {
		rp := reviewerProfiles[passIdx]
		vr, rerr := runVendorPass(passIdx, rp)
		if rerr != nil {
			if ctx.Err() != nil {
				return nil
			}
			return []lifecycle.Change{lifecycle.Input{Event: lifecycle.EventReviewerLost, Run: j.effect.Run, Text: rerr.Error()}}
		}
		vendorReviews = append(vendorReviews, vr)
		if vName := rp.EffectiveVendor(); !slices.Contains(vendorsUsed, vName) {
			vendorsUsed = append(vendorsUsed, vName)
		}
		// If Pass 0 recognized a change type with dual_vendor = true outside its
		// declared paths, dynamically schedule the second distinct-vendor pass!
		if passIdx == 0 && len(reviewerProfiles) == 1 && vr.Passed(qs) && requiresDualVendor(v, allFiles, &vr) {
			dualProfiles, _, derr := j.selectReviewerProfiles(v.control, bp, true)
			if derr != nil {
				return []lifecycle.Change{lifecycle.LaunchRefused{Run: j.effect.Run, Reason: derr.Error()}}
			}
			for _, candProf := range dualProfiles {
				if !slices.Contains(vendorsUsed, candProf.EffectiveVendor()) {
					reviewerProfiles = append(reviewerProfiles, candProf)
					sameVendorNote = false
					break
				}
			}
		}
	}

	finalReport := review.AggregateShardReviews(vendorReviews, qs)
	blobs := v.blobs(id)
	state := &lifecycle.ReviewState{
		Key:             rKey,
		TaskBlob:        blobs.Task,
		SpecBlob:        blobs.Spec,
		Passed:          finalReport.Passed(qs),
		Report:          finalReport,
		Vendors:         vendorsUsed,
		SameVendor:      len(vendorsUsed) == 1 && vendorsUsed[0] == bp.EffectiveVendor(),
		SameVendorNote:  sameVendorNote,
		CorrectionCount: corrCount,
		Shards:          len(shards),
		At:              j.Now(),
	}

	// Save raw review record under records/<id>/<attempt>/.
	_ = j.saveReviewRecord(state)
	j.noteReviewMetrics(id, state.Passed)

	if state.Passed {
		return []lifecycle.Change{lifecycle.Input{
			Event:  lifecycle.EventReviewPassed,
			Run:    j.effect.Run,
			Review: state,
		}}
	}

	rd := buildReviewRound(finalReport, qs)
	reportText := formatReviewFindingsReport(j.record, rd, finalReport)
	return []lifecycle.Change{lifecycle.Input{
		Event:  lifecycle.EventFindings,
		Run:    j.effect.Run,
		Commit: v.Commit,
		Round:  rd,
		Review: state,
		Text:   reportText,
	}}
}

func (j *job) saveReviewRecord(st *lifecycle.ReviewState) error {
	dir := j.recordsOf(j.record.Task, j.record.Attempt)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	return atomicfile.Write(dir, fmt.Sprintf("review-%d.json", j.effect.Run), append(data, '\n'), 0o644)
}

// runReviewerShard launches one fresh read-only reviewer session in a clean
// detached worktree for a single diff shard, waits for its validated review
// claim, stops the session, and removes the detached worktree.
func (j *job) runReviewerShard(
	ctx context.Context,
	rp Profile,
	t task.Task,
	cand *lifecycle.Candidate,
	shard review.Shard,
	totalShards int,
	passIdx int,
	qs []task.Question,
	caps []reviewCapability,
	reviewSkills []reviewSkill,
	priorFindings []task.Finding,
	builderAnswers []task.FindingAnswer,
) (retRev task.Review, retErr error) {
	h, err := j.harness(rp.Harness)
	if err != nil {
		return task.Review{}, err
	}
	baseDir := j.worktreeDir(j.view.control)
	if err := os.MkdirAll(baseDir, 0o755); err != nil {
		return task.Review{}, err
	}
	wtName := fmt.Sprintf(".review-%s-%d-p%d-s%d", t.ID, j.effect.Run, passIdx, shard.Index)
	dir := filepath.Join(baseDir, wtName)
	_ = removeAllDir(dir)

	repo := &gitx.Repo{
		Root:   j.trunk.Dir(),
		Config: []string{"core.hooksPath=/dev/null", "core.fsmonitor=false", "core.sparseCheckout=false", "core.ignoreStat=false"},
	}
	if _, err := repo.Git(ctx, "worktree", "add", "--quiet", "--detach", dir, cand.Commit); err != nil {
		return task.Review{}, fmt.Errorf("create reviewer worktree: %w", err)
	}
	if _, err := workspace.Ensure(dir); err != nil {
		return task.Review{}, fmt.Errorf("ensure reviewer workspace: %w", err)
	}
	var startedRef session.Ref
	var startedAt time.Time
	defer func() {
		cleanCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer cancel()
		if startedRef.ID != "" {
			_ = h.Stop(cleanCtx, startedRef)
		}
		_ = j.endSessions(cleanCtx, dir)
		if startedRef.ID != "" {
			status := "finished"
			if retErr != nil {
				status = "failed"
			}
			j.recordSessionMetrics(cleanCtx, h, startedRef, sessionMetricsInfo{
				Task:    t.ID,
				Attempt: j.record.Attempt,
				Role:    roleReviewer,
				Harness: rp.Harness,
				Model:   rp.Model,
				Status:  status,
				Started: startedAt,
				Ended:   j.Now(),
			})
		}
		_ = removeAllDir(dir)
		_, _ = repo.Git(cleanCtx, "worktree", "remove", "--force", dir)
		_, _ = repo.Git(cleanCtx, "worktree", "prune")
	}()

	if err := j.writeTask(dir); err != nil {
		return task.Review{}, err
	}
	shardPaths := shard.Paths()
	if err := writeFile(dir, reviewQuestionsFile, reviewSpec{Questions: qs, ExpectedFiles: shardPaths}); err != nil {
		return task.Review{}, err
	}
	diffText, err := j.trunk.RawDiff(ctx, cand.Base, cand.Commit, t.ID, shardPaths)
	if err != nil {
		return task.Review{}, fmt.Errorf("read candidate diff: %w", err)
	}
	if err := atomicfile.Write(inWorkspace(dir), reviewDiffFile, []byte(diffText), 0o644); err != nil {
		return task.Review{}, err
	}
	evidenceLines := j.formatCandidateEvidence(ctx, cand.Commit, j.record.Accepted, caps)
	prompt := buildReviewerPrompt(t, j.record, shard, totalShards, qs, caps, reviewSkills, evidenceLines, priorFindings, builderAnswers, diffText)
	if err := atomicfile.Write(inWorkspace(dir), reviewPromptFile, []byte(prompt), 0o644); err != nil {
		return task.Review{}, err
	}
	launchPrompt := reviewerLaunchPrompt(t, j.record, shard, totalShards, qs, caps, reviewSkills, evidenceLines, priorFindings, builderAnswers, prompt)

	nonce := rand.Text()
	att := attempt{
		Task:    t.ID,
		Attempt: j.record.Attempt,
		Harness: rp.Harness,
		Role:    roleReviewer,
		Nonce:   nonce,
	}
	if err := writeFile(dir, attemptFile, att); err != nil {
		return task.Review{}, err
	}

	launch := session.Launch{
		Name:       fmt.Sprintf("%s-review-%d-p%d-s%d", t.ID, j.effect.Run, passIdx, shard.Index),
		Dir:        dir,
		Prompt:     launchPrompt,
		Model:      rp.Model,
		Permission: reviewerPermission(rp),
		Env:        map[string]string{"SPINDLE_ROLE": roleReviewer},
	}

	var ref session.Ref
	err = j.outside("start reviewer", func() error {
		startCtx, cancel := j.within(ctx, j.Limits.StartWait)
		defer cancel()
		var serr error
		ref, serr = h.Start(startCtx, launch)
		return serr
	})
	if err != nil {
		return task.Review{}, fmt.Errorf("start reviewer (%s): %w", rp.Name, err)
	}
	if ref.ID == "" {
		return task.Review{}, fmt.Errorf("reviewer harness %s returned an empty session id", rp.Harness)
	}
	startedRef = ref
	startedAt = j.Now()

	att.Session = ref.ID
	if err := writeFile(dir, attemptFile, att); err != nil {
		return task.Review{}, err
	}

	// Wait for the reviewer session to prove itself and submit its report via
	// `spindle task finish --report <file>`.
	lease := rp.Lease
	if lease <= 0 {
		lease = time.Hour
	}
	deadline := j.Now().Add(lease)
	proofDeadline := j.Now().Add(j.Limits.ProofWait)
	proven := false
	poll := min(j.Limits.Pass, j.Limits.Poll)
	if poll <= 0 {
		poll = 50 * time.Millisecond
	}

	var rev task.Review
	err = j.outside("wait for reviewer", func() error {
		for {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			now := j.Now()
			if !proven {
				if proofs, perr := readProofs(dir, nonce); perr == nil {
					for _, p := range proofs {
						if p.Session == ref.ID {
							proven = true
							break
						}
					}
				}
			}
			if proven {
				if c, ok, cerr := readClaim(dir); cerr == nil && ok && c.Nonce == nonce && c.Session == ref.ID && c.Kind == finishes {
					parsed, probs := task.ParseReview(reviewReportFile, []byte(c.Report), qs)
					if len(probs) == 0 {
						probs = parsed.CheckCoverage(reviewReportFile, shardPaths)
					}
					if len(probs) > 0 {
						return fmt.Errorf("reviewer report invalid: %s", probs[0].Error())
					}
					rev = parsed
					return nil
				}
			}
			if !proven && !now.Before(proofDeadline) {
				return errors.New("reviewer session gave no hook proof in time")
			}
			if !now.Before(deadline) {
				return errors.New("reviewer session exceeded its lease")
			}
			obsCtx, obsCancel := j.within(ctx, j.Limits.Look)
			obsMap, oerr := h.Observe(obsCtx, []session.Ref{ref})
			obsCancel()
			if oerr == nil {
				if obs, ok := obsMap[ref]; ok {
					switch obs.State {
					case session.NeedsInput:
						return fmt.Errorf("reviewer asked for input: %s", obs.Detail)
					case session.Ended, session.Missing:
						// Final check in case the claim landed right before exit.
						if proofs, _ := readProofs(dir, nonce); slices.ContainsFunc(proofs, func(p lifecycle.Proof) bool { return p.Session == ref.ID }) {
							if c, ok, _ := readClaim(dir); ok && c.Nonce == nonce && c.Session == ref.ID && c.Kind == finishes {
								parsed, probs := task.ParseReview(reviewReportFile, []byte(c.Report), qs)
								if len(probs) == 0 {
									probs = parsed.CheckCoverage(reviewReportFile, shardPaths)
								}
								if len(probs) == 0 {
									rev = parsed
									return nil
								}
								return fmt.Errorf("reviewer report invalid: %s", probs[0].Error())
							}
						}
						return fmt.Errorf("reviewer ended without a valid report (%s)", obs.Detail)
					case session.Working, session.Idle:
					}
				}
			}
			if err := pause(ctx, poll); err != nil {
				return err
			}
		}
	})
	return rev, err
}

// reviewerPermission picks the non-asking permission mode for an end-reviewer
// session running inside a disposable detached worktree. Codex and agy use
// their profile's configured permission mode (defaulting to workspace-write /
// dangerously-skip-permissions) because the reviewer must write its report file
// and run `spindle task finish` inside the isolated review worktree, and some
// hosts cannot run sandboxes that require unprivileged namespaces. Other
// harnesses (such as Claude Code) use read-only "plan" mode.
func reviewerPermission(rp Profile) string {
	switch rp.Harness {
	case "codex":
		if rp.Permission != "" {
			return rp.Permission
		}
		return "workspace-write"
	case "agy":
		if rp.Permission != "" {
			return rp.Permission
		}
		return "dangerously-skip-permissions"
	default:
		return "plan"
	}
}

// sweepReviewWorktrees stops any lingering reviewer sessions and removes
// orphaned .review-<taskID>-* detached worktrees left behind after a crash.
func (j *job) sweepReviewWorktrees(ctx context.Context, taskID string) {
	baseDir := j.worktreeDir(j.view.control)
	entries, err := os.ReadDir(baseDir)
	if err != nil {
		return
	}
	prefix := ".review-" + taskID + "-"
	repo := &gitx.Repo{
		Root:   j.trunk.Dir(),
		Config: []string{"core.hooksPath=/dev/null", "core.fsmonitor=false", "core.sparseCheckout=false", "core.ignoreStat=false"},
	}
	removed := false
	for _, ent := range entries {
		if !ent.IsDir() || !strings.HasPrefix(ent.Name(), prefix) {
			continue
		}
		dir := filepath.Join(baseDir, ent.Name())
		cleanCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		_ = j.endSessions(cleanCtx, dir)
		_ = removeAllDir(dir)
		_, _ = repo.Git(cleanCtx, "worktree", "remove", "--force", dir)
		cancel()
		removed = true
	}
	if removed {
		cleanCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		_, _ = repo.Git(cleanCtx, "worktree", "prune")
		cancel()
	}
}

func buildReviewerPrompt(
	t task.Task,
	rec lifecycle.Record,
	shard review.Shard,
	totalShards int,
	qs []task.Question,
	caps []reviewCapability,
	reviewSkills []reviewSkill,
	evidenceLines []string,
	priorFindings []task.Finding,
	builderAnswers []task.FindingAnswer,
	diffText string,
) string {
	var b strings.Builder
	fmt.Fprintf(&b, "You are the read-only end reviewer for task %q (%s).\n", t.ID, t.Title)
	if totalShards > 1 {
		fmt.Fprintf(&b, "This is shard %d of %d covering %d file(s) (%d diff lines). The full candidate commit is checked out in this worktree so you can inspect files outside this shard to verify cross-file reachability and integration.\n", shard.Index+1, totalShards, len(shard.Files), shard.Lines)
	}
	b.WriteString("Do not modify tracked files. Inspect the spec in .spindle/task/spec.md and the diff below.\n")
	if len(rec.Corrections) > 0 {
		b.WriteString("\n## Corrections\n")
		for _, c := range rec.Corrections {
			fmt.Fprintf(&b, "- %s\n", strings.TrimSpace(c.Text))
		}
	}
	if len(priorFindings) > 0 {
		b.WriteString("\n## Prior findings and builder answers\n")
		for _, f := range priorFindings {
			fmt.Fprintf(&b, "- Finding: %s (%s): %s\n", f.Rule, f.Place, f.Reason)
		}
		for _, a := range builderAnswers {
			fmt.Fprintf(&b, "- Builder answer: %s (%s): %s — %s\n", a.Rule, a.Place, a.Resolution, a.Reason)
		}
	}
	b.WriteString("\n## Files in scope\n")
	for _, p := range shard.Paths() {
		fmt.Fprintf(&b, "- %s\n", p)
	}
	if len(caps) > 0 {
		b.WriteString("\n## Shared review capabilities\n")
		b.WriteString("Execute all review questions that share a capability in one shared session of its bound tool for efficiency instead of launching separate sessions per plugin or question.\n")
		for _, capInfo := range caps {
			var details []string
			if len(capInfo.Plugins) > 0 {
				details = append(details, "plugins: "+strings.Join(capInfo.Plugins, ", "))
			}
			if len(capInfo.Questions) > 0 {
				details = append(details, "questions: "+strings.Join(capInfo.Questions, ", "))
			}
			detailText := ""
			if len(details) > 0 {
				detailText = " (" + strings.Join(details, "; ") + ")"
			}
			if capInfo.Tool != "" {
				fmt.Fprintf(&b, "- %s: bound to %q%s\n", capInfo.Name, capInfo.Tool, detailText)
			} else {
				fmt.Fprintf(&b, "- %s: unbound in %s [capabilities]%s — record what could not be verified live in not_checked if no tool is available\n", capInfo.Name, controlFile, detailText)
			}
		}
		for _, line := range evidenceLines {
			fmt.Fprintf(&b, "- %s\n", line)
		}
	}
	if len(reviewSkills) > 0 {
		b.WriteString("\n## Review skills\n")
		b.WriteString("Read and apply the following repository plugin skills declared for reviewing:\n")
		for _, sk := range reviewSkills {
			fmt.Fprintf(&b, "- `%s` (plugin: `%s`, path: `%s`): %s\n", sk.Name, sk.Plugin, sk.Path, strings.TrimSpace(sk.Description))
		}
	}
	b.WriteString("\n## Questions to answer\n")
	for _, q := range qs {
		fmt.Fprintf(&b, "- %s: %s\n", q.Name, q.Text)
	}
	b.WriteString("\n## Diff\n")
	if diffText == "" {
		fmt.Fprintf(&b, "The full unified diff for this shard is saved at `.spindle/%s` (and `.spindle/%s` holds the complete review brief). Read `.spindle/%s` in full before writing your report.\n", reviewDiffFile, reviewPromptFile, reviewDiffFile)
	} else {
		b.WriteString("```diff\n")
		b.WriteString(diffText)
		b.WriteString("\n```\n")
	}
	fmt.Fprintf(&b, "\nWrite your TOML report to %s using this exact schema:\n```toml\nverdict = \"pass\" # \"pass\" or \"fail\"\ncoverage = \"full\" # \"full\" or \"partial\"\nreviewed_files = [\"<every file in scope>\"]\nnot_checked = \"None\" # string: what you could not judge, or \"None\"\n\n# One [[answers]] entry for every question listed above:\n[[answers]]\nquestion = \"<question name>\"\nanswer = \"yes\" # \"yes\", \"no\", or \"unsure\"\nevidence = \"<concise evidence from the code/diff>\"\n\n# Include [[findings]] entries only when verdict = \"fail\" (required when any answer fails):\n# [[findings]]\n# rule = \"<rule name>\"\n# place = \"<file:line or path>\"\n# reason = \"<what is wrong>\"\n# questions = [\"<optional question name>\"]\n```\nThen run:\n  spindle task finish --report %s\n", reviewReportFile, reviewReportFile)
	return b.String()
}

// reviewerLaunchPrompt keeps the CLI prompt safely below OS argv limits
// (e.g. Linux MAX_ARG_STRLEN = 128 KiB). Small prompts stay inline; larger
// prompts reference .spindle/review-diff.patch (or .spindle/review-prompt.md
// when even the diff-free prompt exceeds the cap).
func reviewerLaunchPrompt(
	t task.Task,
	rec lifecycle.Record,
	shard review.Shard,
	totalShards int,
	qs []task.Question,
	caps []reviewCapability,
	reviewSkills []reviewSkill,
	evidenceLines []string,
	priorFindings []task.Finding,
	builderAnswers []task.FindingAnswer,
	fullPrompt string,
) string {
	if len(fullPrompt) <= maxInlineLaunchPromptBytes {
		return fullPrompt
	}
	compact := buildReviewerPrompt(t, rec, shard, totalShards, qs, caps, reviewSkills, evidenceLines, priorFindings, builderAnswers, "")
	if len(compact) <= maxInlineLaunchPromptBytes {
		return compact
	}
	return fmt.Sprintf(
		"You are the read-only end reviewer for task %q (%s). Do not modify tracked files.\n\n"+
			"The full review instructions, questions, files in scope, and schema are saved at `.spindle/%s`, "+
			"and the full unified diff is saved at `.spindle/%s` (spec at `.spindle/task/spec.md`).\n\n"+
			"Read `.spindle/%s` and `.spindle/%s` in full, write your TOML report to `%s`, and run:\n"+
			"  spindle task finish --report %s\n",
		t.ID, t.Title,
		reviewPromptFile, reviewDiffFile,
		reviewPromptFile, reviewDiffFile,
		reviewReportFile, reviewReportFile,
	)
}

func buildReviewRound(r task.Review, qs []task.Question) rounds.Round {
	var rd rounds.Round
	seen := map[rounds.Rule]bool{}
	for _, q := range qs {
		if q.Kind == task.AskType {
			continue
		}
		rule := rounds.Rule{Kind: rounds.Question, Name: q.Name}
		verdict := rounds.Passed
		reply := r.Reply(q)
		if q.Kind == task.AskRule && reply != task.Yes || q.Kind == task.AskUnguarded && reply != task.No {
			verdict = rounds.Failed
		}
		rd = append(rd, rounds.Result{Rule: rule, Verdict: verdict})
		seen[rule] = true
	}
	for _, f := range r.Findings {
		if len(f.Questions) > 0 {
			continue
		}
		rule := rounds.Rule{Kind: rounds.Finding, Name: f.Rule}
		if !seen[rule] {
			rd = append(rd, rounds.Result{Rule: rule, Verdict: rounds.Failed})
			seen[rule] = true
		}
	}
	if !slices.ContainsFunc(rd, func(res rounds.Result) bool { return res.Verdict == rounds.Failed }) {
		rd = append(rd, rounds.Result{Rule: rounds.Rule{Kind: rounds.Finding, Name: "end-review"}, Verdict: rounds.Failed})
	}
	return rd
}

func formatReviewFindingsReport(rec lifecycle.Record, rd rounds.Round, r task.Review) string {
	d := rounds.Decide(append(slices.Clone(rec.Rounds), rd))
	var b strings.Builder
	if d.Next == rounds.Redesign {
		b.WriteString("A review rule failed a second time. Redesign the approach rather than patching the symptom.\n")
	}
	b.WriteString("End review found issues. Answer each finding with [[answers]] (fixed or rebutted) in your next report:\n")
	for _, f := range r.Findings {
		fmt.Fprintf(&b, "  - [%s] %s: %s\n", f.Rule, f.Place, f.Reason)
	}
	return strings.TrimSpace(b.String())
}
