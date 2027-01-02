package telemetry

import (
	"fmt"
	"math"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/termwidth"
)

func almostEqual(a, b, tol float64) bool {
	return math.Abs(a-b) <= tol
}

func TestAggregateEmpty(t *testing.T) {
	sum := Aggregate(nil, nil, Options{})
	if sum.TotalRecords != 0 || len(sum.ByKey) != 0 || len(sum.Advisories) != 0 {
		t.Fatalf("unexpected empty summary: %+v", sum)
	}
	text := FormatSummary(sum, 60)
	if !strings.Contains(text, "no records") {
		t.Fatalf("FormatSummary(empty) = %q, want 'no records'", text)
	}
}

func TestAggregateDecayDetectsSuddenDegradationWithin10To20Slices(t *testing.T) {
	// Simulate 30 healthy baseline slices followed by a sudden silent upstream
	// quality drop (e.g. silent quantization) without referencing any model name.
	base := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	var records []Record

	for i := range 30 {
		r := validRecord()
		r.TaskID = fmt.Sprintf("baseline-%02d", i)
		r.RecordedAt = base.Add(time.Duration(i) * time.Hour)
		r.Profile = "profile-a"
		r.Harness = "harness-a"
		r.Vendor = "vendor-alpha"
		r.ReviewFirstPass = boolPtr(true)
		r.ReviewCrossVendor = true
		r.CompactionCount = intPtr(0)
		records = append(records, r)
	}

	// Verify baseline is healthy and produces zero advisories.
	baseSum := Aggregate(records, nil, Options{})
	if baseSum.Overall.CrossVendorR1Rate == nil || !almostEqual(*baseSum.Overall.CrossVendorR1Rate, 1.0, 1e-9) {
		t.Fatalf("baseline CrossVendorR1Rate = %v, want 1.0", baseSum.Overall.CrossVendorR1Rate)
	}
	if baseSum.Overall.CompactionRate == nil || !almostEqual(*baseSum.Overall.CompactionRate, 0.0, 1e-9) {
		t.Fatalf("baseline CompactionRate = %v, want 0.0", baseSum.Overall.CompactionRate)
	}
	if len(baseSum.Advisories) != 0 {
		t.Fatalf("expected 0 advisories on healthy baseline, got %+v", baseSum.Advisories)
	}

	// Inject degraded slices one by one; verify degradation surfaces within 10-20 slices.
	r1SurfacedAt := -1
	compSurfacedAt := -1
	for j := 1; j <= 20; j++ {
		r := validRecord()
		r.TaskID = fmt.Sprintf("degraded-%02d", j)
		r.RecordedAt = base.Add(time.Duration(30+j) * time.Hour)
		r.Profile = "profile-a"
		r.Harness = "harness-a"
		r.Vendor = "vendor-alpha"
		// 10% pass rate (only every 10th passes), 80% compaction rate.
		r.ReviewFirstPass = boolPtr(j%10 == 0)
		r.ReviewCrossVendor = true
		comp := 1
		if j%5 == 0 {
			comp = 0
		}
		r.CompactionCount = intPtr(comp)
		records = append(records, r)

		sum := Aggregate(records, nil, Options{})
		for _, adv := range sum.Advisories {
			if adv.Kind == AdvisoryLowCrossVendorR1 && r1SurfacedAt == -1 {
				r1SurfacedAt = j
			}
			if adv.Kind == AdvisoryHighCompaction && compSurfacedAt == -1 {
				compSurfacedAt = j
			}
		}
	}

	if r1SurfacedAt < 1 || r1SurfacedAt > 20 {
		t.Fatalf("cross-vendor R1 degradation did not surface within 20 slices (got %d)", r1SurfacedAt)
	}
	if compSurfacedAt < 1 || compSurfacedAt > 20 {
		t.Fatalf("compaction spike did not surface within 20 slices (got %d)", compSurfacedAt)
	}
	t.Logf("degradation surfaced with default half-life=%.0f: cross-vendor R1 at slice +%d, compaction at slice +%d",
		DefaultHalfLifeSlices, r1SurfacedAt, compSurfacedAt)
}

func TestAggregateMinSamplesSuppressesAdvisories(t *testing.T) {
	base := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	var records []Record
	for i := range 9 { // below DefaultMinSamples (10)
		r := validRecord()
		r.TaskID = fmt.Sprintf("few-%02d", i)
		r.RecordedAt = base.Add(time.Duration(i) * time.Hour)
		r.ReviewFirstPass = boolPtr(false)
		r.ReviewCrossVendor = true
		r.CompactionCount = intPtr(3)
		records = append(records, r)
	}

	sum := Aggregate(records, nil, Options{})
	if len(sum.Advisories) != 0 {
		t.Fatalf("expected no advisories below MinSamples=10, got %+v", sum.Advisories)
	}
}

func TestAggregateCompactionNilNeverConfusedWithZero(t *testing.T) {
	base := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)

	// Group 1: harness never exposes compaction (all nil).
	var unknownOnly []Record
	for i := range 12 {
		r := validRecord()
		r.TaskID = fmt.Sprintf("unk-%02d", i)
		r.RecordedAt = base.Add(time.Duration(i) * time.Hour)
		r.CompactionCount = nil
		unknownOnly = append(unknownOnly, r)
	}
	sumUnk := Aggregate(unknownOnly, nil, Options{})
	if sumUnk.Overall.CompactionSamples != 0 {
		t.Fatalf("CompactionSamples = %d, want 0", sumUnk.Overall.CompactionSamples)
	}
	if sumUnk.Overall.CompactionRate != nil || sumUnk.Overall.MeanCompactions != nil {
		t.Fatalf("expected nil compaction metrics when unreported, got rate=%v mean=%v",
			sumUnk.Overall.CompactionRate, sumUnk.Overall.MeanCompactions)
	}
	txt := FormatSummary(sumUnk, 80)
	if !strings.Contains(txt, "compaction=n/a") {
		t.Fatalf("expected 'compaction=n/a' in formatted output, got:\n%s", txt)
	}

	// Group 2: mix of nil and known counts (only known records contribute).
	mixed := []Record{
		func() Record {
			r := validRecord()
			r.TaskID = "m1"
			r.RecordedAt = base
			r.CompactionCount = nil
			return r
		}(),
		func() Record {
			r := validRecord()
			r.TaskID = "m2"
			r.RecordedAt = base.Add(time.Hour)
			r.CompactionCount = intPtr(0)
			return r
		}(),
		func() Record {
			r := validRecord()
			r.TaskID = "m3"
			r.RecordedAt = base.Add(2 * time.Hour)
			r.CompactionCount = intPtr(2)
			return r
		}(),
	}
	sumMix := Aggregate(mixed, nil, Options{HalfLifeSlices: 10000}) // near-equal weights
	if sumMix.Overall.CompactionSamples != 2 {
		t.Fatalf("CompactionSamples = %d, want 2", sumMix.Overall.CompactionSamples)
	}
	if sumMix.Overall.CompactionRate == nil || !almostEqual(*sumMix.Overall.CompactionRate, 0.5, 0.01) {
		t.Fatalf("CompactionRate = %v, want ~0.5", sumMix.Overall.CompactionRate)
	}
	if sumMix.Overall.MeanCompactions == nil || !almostEqual(*sumMix.Overall.MeanCompactions, 1.0, 0.01) {
		t.Fatalf("MeanCompactions = %v, want ~1.0", sumMix.Overall.MeanCompactions)
	}
}

func TestAggregate48hEscapeWindowAndDeduplication(t *testing.T) {
	land := time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)

	mkDone := func(id string, at time.Time) Record {
		r := validRecord()
		r.TaskID = id
		r.RecordedAt = at
		r.Outcome = OutcomeDone
		return r
	}
	mkBlocked := func(id string, at time.Time) Record {
		r := validRecord()
		r.TaskID = id
		r.RecordedAt = at
		r.Outcome = OutcomeBlocked
		return r
	}

	records := []Record{
		mkDone("t-escaped-dup", land),                  // 2 follow-ups inside 48h -> counts as 1
		mkDone("t-exact-48h", land.Add(time.Hour)),     // escape at exact +48h -> counts as 1
		mkDone("t-outside-48h", land.Add(2*time.Hour)), // escape at +48h1s -> does NOT count
		mkDone("t-before-land", land.Add(3*time.Hour)), // escape before land -> does NOT count
		mkBlocked("t-blocked", land.Add(4*time.Hour)),  // not landed -> does NOT count in landed denominator
	}

	escapes := []EscapeFollowUp{
		{
			Schema:         SchemaVersion,
			TaskID:         "t-escaped-dup",
			RecordedAt:     land.Add(4 * time.Hour),
			FollowUpCommit: "aaa111",
			Kind:           EscapeFix,
		},
		{
			Schema:         SchemaVersion,
			TaskID:         "t-escaped-dup",
			RecordedAt:     land.Add(12 * time.Hour),
			FollowUpCommit: "bbb222",
			Kind:           EscapeRevert,
		},
		{
			Schema:         SchemaVersion,
			TaskID:         "t-exact-48h",
			RecordedAt:     land.Add(time.Hour + 48*time.Hour),
			FollowUpCommit: "ccc333",
			Kind:           EscapeFix,
		},
		{
			Schema:         SchemaVersion,
			TaskID:         "t-outside-48h",
			RecordedAt:     land.Add(2*time.Hour + 48*time.Hour + time.Second),
			FollowUpCommit: "ddd444",
			Kind:           EscapeRevert,
		},
		{
			Schema:         SchemaVersion,
			TaskID:         "t-before-land",
			RecordedAt:     land.Add(2 * time.Hour), // 1h before t-before-land landed
			FollowUpCommit: "eee555",
			Kind:           EscapeFix,
		},
		{
			Schema:         SchemaVersion,
			TaskID:         "t-blocked",
			RecordedAt:     land.Add(5 * time.Hour),
			FollowUpCommit: "fff666",
			Kind:           EscapeFix,
		},
	}

	sum := Aggregate(records, escapes, Options{HalfLifeSlices: 10000})
	if sum.Overall.LandedTasks != 4 {
		t.Fatalf("LandedTasks = %d, want 4", sum.Overall.LandedTasks)
	}
	if sum.Overall.EscapedTasks != 2 {
		t.Fatalf("EscapedTasks = %d, want 2", sum.Overall.EscapedTasks)
	}
	if sum.Overall.EscapeRate == nil || !almostEqual(*sum.Overall.EscapeRate, 0.5, 0.01) {
		t.Fatalf("EscapeRate = %v, want ~0.5", sum.Overall.EscapeRate)
	}
}

func TestAggregateReLandedTaskPreservesEscapeAndChronology(t *testing.T) {
	base := time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC)

	mkDone := func(id string, attempt int, at time.Time, blocking int) Record {
		r := validRecord()
		r.TaskID = id
		r.Attempt = attempt
		r.RecordedAt = at
		r.Outcome = OutcomeDone
		r.BlockingChecks = blocking
		return r
	}

	// Task "relanded" lands first at t=1h with 1 blocking check, suffers a revert
	// escape at t=3h, then after 3 other landed tasks re-lands as Attempt 2 at
	// t=10h with 6 blocking checks.
	records := []Record{
		mkDone("relanded", 1, base.Add(1*time.Hour), 1),
		mkDone("t2", 1, base.Add(2*time.Hour), 1),
		mkDone("t3", 1, base.Add(4*time.Hour), 1),
		mkDone("t4", 1, base.Add(6*time.Hour), 5),
		mkDone("relanded", 2, base.Add(10*time.Hour), 6),
	}
	escapes := []EscapeFollowUp{
		{
			Schema:         SchemaVersion,
			TaskID:         "relanded",
			RecordedAt:     base.Add(3 * time.Hour),
			FollowUpCommit: "rev123",
			Kind:           EscapeRevert,
		},
	}

	sum := Aggregate(records, escapes, Options{HalfLifeSlices: 10000})
	if sum.Overall.LandedTasks != 4 {
		t.Fatalf("LandedTasks = %d, want 4", sum.Overall.LandedTasks)
	}
	if sum.Overall.EscapedTasks != 1 {
		t.Fatalf("EscapedTasks = %d, want 1 (earlier escape must not be lost on re-land)", sum.Overall.EscapedTasks)
	}
	// Chronological landed blocking checks must be [1 (t2), 1 (t3), 5 (t4), 6 (relanded#2)].
	// Earlier half median = 1.0, recent half median = 5.5 -> rising!
	tr := sum.Overall.BlockingTrend
	if !tr.Rising {
		t.Fatalf("expected BlockingTrend.Rising = true, got %+v", tr)
	}
	if tr.BaselineMedian == nil || !almostEqual(*tr.BaselineMedian, 1.0, 1e-9) {
		t.Fatalf("BaselineMedian = %v, want 1.0", tr.BaselineMedian)
	}
	if tr.RecentMedian == nil || !almostEqual(*tr.RecentMedian, 5.5, 1e-9) {
		t.Fatalf("RecentMedian = %v, want 5.5", tr.RecentMedian)
	}
}

func TestWeightedMedianSmallAndZeroWeights(t *testing.T) {
	// Tiny total weight (~1e-13) must use relative tolerance, not absolute 1e-12.
	tiny := []weightedVal{
		{val: 1, weight: 1e-15},
		{val: 2, weight: 1e-15},
		{val: 100, weight: 1e-13},
	}
	if got := weightedMedian(tiny); !almostEqual(got, 100, 1e-9) {
		t.Fatalf("weightedMedian(tiny) = %v, want 100", got)
	}

	// Zero-weight items must be ignored so they do not distort exact-half ties.
	withZero := []weightedVal{
		{val: 1, weight: 1},
		{val: 5, weight: 0},
		{val: 10, weight: 1},
	}
	if got := weightedMedian(withZero); !almostEqual(got, 5.5, 1e-9) {
		t.Fatalf("weightedMedian(withZero) = %v, want 5.5", got)
	}

	if got := weightedMedian([]weightedVal{{val: 42, weight: 0}}); got != 0 {
		t.Fatalf("weightedMedian(all zero) = %v, want 0", got)
	}
}

func TestOptionsWithDefaultsGuardsNaNAndInf(t *testing.T) {
	r := validRecord()
	sum := Aggregate([]Record{r}, nil, Options{
		HalfLifeSlices:          math.NaN(),
		CrossVendorR1Floor:      math.Inf(1),
		CompactionRateCeiling:   math.NaN(),
		BlockingChecksRiseDelta: math.Inf(-1),
	})
	if sum.Options.HalfLifeSlices != DefaultHalfLifeSlices {
		t.Fatalf("HalfLifeSlices = %v, want %v", sum.Options.HalfLifeSlices, DefaultHalfLifeSlices)
	}
	if sum.Options.CrossVendorR1Floor != DefaultCrossVendorR1Floor {
		t.Fatalf("CrossVendorR1Floor = %v, want %v", sum.Options.CrossVendorR1Floor, DefaultCrossVendorR1Floor)
	}
	if sum.Options.CompactionRateCeiling != DefaultCompactionRateCeiling {
		t.Fatalf("CompactionRateCeiling = %v, want %v", sum.Options.CompactionRateCeiling, DefaultCompactionRateCeiling)
	}
	if sum.Options.BlockingChecksRiseDelta != DefaultBlockingChecksRiseDelta {
		t.Fatalf("BlockingChecksRiseDelta = %v, want %v", sum.Options.BlockingChecksRiseDelta, DefaultBlockingChecksRiseDelta)
	}
	if math.IsNaN(sum.Overall.MeanDiffLines) || math.IsNaN(sum.Overall.EffectiveSamples) {
		t.Fatalf("NaN leaked into stats: %+v", sum.Overall)
	}
}

func TestAdvisoryFormattingPrecisionAndWordWrap(t *testing.T) {
	base := time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC)

	// Construct 200 equal-weight slices with 69.5% cross-vendor R1 pass rate
	// (below 70.0% floor) and 35.5% compaction rate (above 35.0% ceiling) so
	// %.0f%% rounding would have produced contradictory "70% below 70%" text.
	var records []Record
	for i := range 200 {
		r := validRecord()
		r.TaskID = fmt.Sprintf("prec-%03d", i)
		r.RecordedAt = base.Add(time.Duration(i) * time.Minute)
		r.ReviewFirstPass = boolPtr(i < 139) // 139/200 = 69.5%
		r.ReviewCrossVendor = true
		comp := 0
		if i < 71 { // 71/200 = 35.5%
			comp = 1
		}
		r.CompactionCount = intPtr(comp)
		if i < 100 {
			r.BlockingChecks = 2
		} else {
			r.BlockingChecks = 5
		}
		records = append(records, r)
	}

	sum := Aggregate(records, nil, Options{HalfLifeSlices: 1e9})
	if len(sum.Advisories) != 3 {
		t.Fatalf("expected 3 advisories, got %d: %+v", len(sum.Advisories), sum.Advisories)
	}

	// Verify decimal precision avoids contradictory rounded text and wrapping
	// preserves every figure at both 40 and 80 columns without "..." clipping.
	for _, w := range []int{40, 80} {
		out := FormatSummary(sum, w)
		for _, line := range strings.Split(strings.TrimSuffix(out, "\n"), "\n") {
			if got := termwidth.Width(line); got > w {
				t.Errorf("width=%d: line exceeds width (%d > %d): %q", w, got, w, line)
			}
		}
		_, advSection, foundAdv := strings.Cut(out, "Advisories (informational):\n")
		if !foundAdv {
			t.Fatalf("width=%d: missing Advisories section:\n%s", w, out)
		}
		if strings.Contains(advSection, "...") {
			t.Errorf("width=%d: advisory section unexpectedly truncated:\n%s", w, advSection)
		}
		for _, want := range []string{"69.5%", "70.0%", "35.5%", "35.0%", "2.0", "5.0", "200"} {
			if !strings.Contains(advSection, want) {
				t.Errorf("width=%d: missing %q in wrapped advisory output:\n%s", w, want, advSection)
			}
		}
	}
}

func TestTimingRatiosClampedToOne(t *testing.T) {
	r := validRecord()
	r.WallSeconds = 10.0
	r.ToolSeconds = 10.0005 // valid within timingTolerance
	r.WaitSeconds = 0
	if err := r.Validate(); err != nil {
		t.Fatalf("expected valid record within tolerance: %v", err)
	}
	sum := Aggregate([]Record{r}, nil, Options{})
	if sum.Overall.ActiveToolRatio == nil || *sum.Overall.ActiveToolRatio > 1.0 {
		t.Fatalf("ActiveToolRatio = %v, want <= 1.0", sum.Overall.ActiveToolRatio)
	}
}

func TestAggregateRisingMedianBlockingChecks(t *testing.T) {
	base := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)

	t.Run("rising on single profile-vendor", func(t *testing.T) {
		var records []Record
		for i := range 10 {
			r := validRecord()
			r.TaskID = fmt.Sprintf("land-%02d", i)
			r.RecordedAt = base.Add(time.Duration(i) * time.Hour)
			r.Outcome = OutcomeDone
			if i < 5 {
				r.BlockingChecks = 2
			} else {
				r.BlockingChecks = 5
			}
			records = append(records, r)
		}

		sum := Aggregate(records, nil, Options{})
		tr := sum.Overall.BlockingTrend
		if !tr.Rising {
			t.Fatalf("expected BlockingTrend.Rising = true, got %+v", tr)
		}
		if tr.BaselineMedian == nil || *tr.BaselineMedian != 2.0 {
			t.Fatalf("BaselineMedian = %v, want 2.0", tr.BaselineMedian)
		}
		if tr.RecentMedian == nil || *tr.RecentMedian != 5.0 {
			t.Fatalf("RecentMedian = %v, want 5.0", tr.RecentMedian)
		}
		if !almostEqual(tr.Delta, 3.0, 1e-9) {
			t.Fatalf("Delta = %v, want 3.0", tr.Delta)
		}

		found := false
		for _, adv := range sum.Advisories {
			if adv.Kind == AdvisoryBlockingChecksUp {
				found = true
			}
		}
		if !found {
			t.Fatalf("expected AdvisoryBlockingChecksUp in %+v", sum.Advisories)
		}

		formatted := FormatSummary(sum, 80)
		if !strings.Contains(formatted, "rising 2.0->5.0") {
			t.Fatalf("expected rising annotation in FormatSummary, got:\n%s", formatted)
		}
	})

	t.Run("stable blocking checks does not trigger", func(t *testing.T) {
		var records []Record
		for i := range 10 {
			r := validRecord()
			r.TaskID = fmt.Sprintf("flat-%02d", i)
			r.RecordedAt = base.Add(time.Duration(i) * time.Hour)
			r.Outcome = OutcomeDone
			r.BlockingChecks = 4
			records = append(records, r)
		}
		sum := Aggregate(records, nil, Options{})
		if sum.Overall.BlockingTrend.Rising {
			t.Fatalf("unexpected rising trend: %+v", sum.Overall.BlockingTrend)
		}
		for _, adv := range sum.Advisories {
			if adv.Kind == AdvisoryBlockingChecksUp {
				t.Fatalf("unexpected blocking checks advisory: %+v", adv)
			}
		}
	})

	t.Run("multi-profile overall rising triggers repo-wide advisory", func(t *testing.T) {
		var records []Record
		for i := range 10 {
			r := validRecord()
			r.TaskID = fmt.Sprintf("multi-%02d", i)
			r.RecordedAt = base.Add(time.Duration(i) * time.Hour)
			if i%2 == 0 {
				r.Profile = "profile-a"
				r.Vendor = "vendor-alpha"
			} else {
				r.Profile = "profile-b"
				r.Vendor = "vendor-beta"
			}
			if i < 5 {
				r.BlockingChecks = 1
			} else {
				r.BlockingChecks = 4
			}
			records = append(records, r)
		}
		sum := Aggregate(records, nil, Options{})
		foundRepoWide := false
		for _, adv := range sum.Advisories {
			if adv.Kind == AdvisoryBlockingChecksUp && adv.Profile == "" && adv.Vendor == "" {
				foundRepoWide = true
			}
		}
		if !foundRepoWide {
			t.Fatalf("expected repo-wide AdvisoryBlockingChecksUp, got %+v", sum.Advisories)
		}
	})
}

func TestAggregateRollupsFormattingAndDeterminism(t *testing.T) {
	base := time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC)

	r1 := validRecord()
	r1.TaskID = "t1"
	r1.RecordedAt = base
	r1.Profile = "profile-b"
	r1.Harness = "harness-b"
	r1.Vendor = "vendor-beta"
	r1.WorkClass = "migrations"
	r1.DiffAdded = 200
	r1.DiffDeleted = 50
	r1.WallSeconds = 200
	r1.ToolSeconds = 120
	r1.WaitSeconds = 40
	r1.ReviewFirstPass = boolPtr(true)
	r1.ReviewCrossVendor = true
	r1.ReviewCoverage = f64Ptr(0.95)
	r1.GateRuns = 4
	r1.LocalMisses = 1
	r1.Swings = 1

	r2 := validRecord()
	r2.TaskID = "t2"
	r2.RecordedAt = base.Add(time.Hour)
	r2.Profile = "profile-a"
	r2.Harness = "harness-a"
	r2.Vendor = "vendor-alpha"
	r2.WorkClass = ""
	r2.DiffAdded = 40
	r2.DiffDeleted = 10
	r2.WallSeconds = 50
	r2.ToolSeconds = 30
	r2.WaitSeconds = 10
	r2.ReviewFirstPass = boolPtr(false)
	r2.ReviewCrossVendor = false
	r2.ReviewCoverage = f64Ptr(0.80)
	r2.GateRuns = 0
	r2.LocalMisses = 1 // skipped local gate run, failed at landing
	r2.Swings = 2

	sumA := Aggregate([]Record{r1, r2}, nil, Options{})
	sumB := Aggregate([]Record{r2, r1}, nil, Options{})

	if len(sumA.ByKey) != 2 || len(sumA.ByProfile) != 2 || len(sumA.ByVendor) != 2 {
		t.Fatalf("unexpected rollup counts: keys=%d profiles=%d vendors=%d",
			len(sumA.ByKey), len(sumA.ByProfile), len(sumA.ByVendor))
	}
	if sumA.ByKey[0].Key.Profile != "profile-a" || sumA.ByKey[1].Key.Profile != "profile-b" {
		t.Fatalf("ByKey not sorted deterministically: %+v", sumA.ByKey)
	}
	if sumA.ByKey[0].Stats.LocalMissRate == nil || !almostEqual(*sumA.ByKey[0].Stats.LocalMissRate, 1.0, 1e-9) {
		t.Fatalf("expected 100%% local miss rate when GateRuns=0 LocalMisses=1, got %v", sumA.ByKey[0].Stats.LocalMissRate)
	}
	if sumA.ByKey[1].Stats.ActiveToolRatio == nil || !almostEqual(*sumA.ByKey[1].Stats.ActiveToolRatio, 0.6, 1e-9) {
		t.Fatalf("ActiveToolRatio = %v, want 0.6", sumA.ByKey[1].Stats.ActiveToolRatio)
	}
	if sumA.ByKey[1].Stats.WaitRatio == nil || !almostEqual(*sumA.ByKey[1].Stats.WaitRatio, 0.2, 1e-9) {
		t.Fatalf("WaitRatio = %v, want 0.2", sumA.ByKey[1].Stats.WaitRatio)
	}
	if sumA.Overall.TotalSwings != 3 {
		t.Fatalf("TotalSwings = %d, want 3", sumA.Overall.TotalSwings)
	}

	// Verify deterministic formatting across shuffled input and narrow terminal widths.
	for _, w := range []int{40, 48, 80, 0} {
		outA := FormatSummary(sumA, w)
		outB := FormatSummary(sumB, w)
		if outA != outB {
			t.Fatalf("FormatSummary not deterministic at width %d:\nA:\n%s\nB:\n%s", w, outA, outB)
		}
		limit := w
		if limit <= 0 {
			limit = defaultFormatWidth
		}
		for _, line := range strings.Split(strings.TrimSuffix(outA, "\n"), "\n") {
			if got := termwidth.Width(line); got > limit {
				t.Errorf("width=%d: line exceeds width (%d > %d): %q", w, got, limit, line)
			}
		}
	}
}

func TestSummarizeStorePropagatesCorruptLines(t *testing.T) {
	dir := t.TempDir()
	s := Open(dir)

	r := validRecord()
	if err := s.AppendRecord(r); err != nil {
		t.Fatalf("AppendRecord: %v", err)
	}
	// Inject 1 truncated trailing line.
	f, err := os.OpenFile(s.Path(), os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	if _, err := f.WriteString(`{"kind":"record","record":{"schema":1`); err != nil {
		t.Fatalf("write corrupt line: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}

	sum, err := SummarizeStore(s, Options{})
	if err != nil {
		t.Fatalf("SummarizeStore: %v", err)
	}
	if sum.TotalRecords != 1 || sum.CorruptLines != 1 {
		t.Fatalf("unexpected summary: records=%d corrupt=%d", sum.TotalRecords, sum.CorruptLines)
	}
	if !slices.Contains([]string{"profile-primary"}, sum.ByProfile[0].Name) {
		t.Fatalf("unexpected profile rollup: %+v", sum.ByProfile)
	}
	if formatted := FormatSummary(sum, 80); !strings.Contains(formatted, "1 corrupt skipped") {
		t.Fatalf("expected corrupt lines note in FormatSummary, got:\n%s", formatted)
	}
}

func TestAggregateAndFormatGateFlakes(t *testing.T) {
	base := time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)

	r0 := validRecord()
	r0.TaskID = "clean-1"
	r0.RecordedAt = base
	r0.Profile = "profile-a"
	r0.GateFlakes = 0

	// When GateFlakes == 0, FormatSummary must omit flakes= entirely.
	sumClean := Aggregate([]Record{r0}, nil, Options{})
	if sumClean.Overall.GateFlakes != 0 || sumClean.Overall.MeanGateFlakes != 0 {
		t.Fatalf("expected zero flakes, got total=%d mean=%v", sumClean.Overall.GateFlakes, sumClean.Overall.MeanGateFlakes)
	}
	if out := FormatSummary(sumClean, 80); strings.Contains(out, "flakes=") {
		t.Fatalf("FormatSummary should omit flakes= when zero, got:\n%s", out)
	}

	r1 := validRecord()
	r1.TaskID = "flake-1"
	r1.RecordedAt = base.Add(time.Hour)
	r1.Profile = "profile-a"
	r1.GateFlakes = 2

	r2 := validRecord()
	r2.TaskID = "flake-2"
	r2.RecordedAt = base.Add(2 * time.Hour)
	r2.Profile = "profile-b"
	r2.GateFlakes = 1

	sum := Aggregate([]Record{r0, r1, r2}, nil, Options{HalfLifeSlices: 10000})
	if sum.Overall.GateFlakes != 3 {
		t.Fatalf("Overall.GateFlakes = %d, want 3", sum.Overall.GateFlakes)
	}
	if !almostEqual(sum.Overall.MeanGateFlakes, 1.0, 0.01) {
		t.Fatalf("Overall.MeanGateFlakes = %v, want ~1.0", sum.Overall.MeanGateFlakes)
	}
	if len(sum.ByKey) != 2 {
		t.Fatalf("ByKey len = %d, want 2", len(sum.ByKey))
	}
	if sum.ByKey[0].Stats.GateFlakes != 2 || sum.ByKey[1].Stats.GateFlakes != 1 {
		t.Fatalf("ByKey GateFlakes = (%d, %d), want (2, 1)", sum.ByKey[0].Stats.GateFlakes, sum.ByKey[1].Stats.GateFlakes)
	}
	out := FormatSummary(sum, 80)
	if !strings.Contains(out, "flakes=3") || !strings.Contains(out, "flakes=2") || !strings.Contains(out, "flakes=1") {
		t.Fatalf("FormatSummary missing expected flakes=<n> fields:\n%s", out)
	}
}

func TestBlendSummaryColdStartAndConvergence(t *testing.T) {
	priors, err := ParsePriors([]byte(syntheticPriorsJSON()))
	if err != nil {
		t.Fatalf("ParsePriors: %v", err)
	}

	// Cold start (0 local slices) returns concrete prior defaults directly.
	emptySum := Aggregate(nil, nil, Options{})
	cold := BlendSummary(emptySum, priors, "tier-frontier")
	if !cold.Overall.HasPrior {
		t.Fatal("expected cold-start Overall.HasPrior = true")
	}
	if !almostEqual(cold.Overall.BlendedReviewR1, 0.85, 1e-12) {
		t.Fatalf("cold BlendedReviewR1 = %v, want 0.85", cold.Overall.BlendedReviewR1)
	}
	if !almostEqual(cold.Overall.BlendedDiffLines, 500, 1e-12) {
		t.Fatalf("cold BlendedDiffLines = %v, want 500", cold.Overall.BlendedDiffLines)
	}
	if !almostEqual(cold.Overall.PriorWeightFraction, 1.0, 1e-12) {
		t.Fatalf("cold PriorWeightFraction = %v, want 1.0", cold.Overall.PriorWeightFraction)
	}
	if cold.Overall.ContextWindow != 400000 || !almostEqual(cold.Overall.InputUSDPerMTok, 5.0, 1e-12) || !almostEqual(cold.Overall.OutputUSDPerMTok, 20.0, 1e-12) {
		t.Fatalf("unexpected cold pricing/context fallback: %+v", cold.Overall)
	}

	// Unknown or empty defaultProfileKey falls back to MedianPrior().
	coldMed := BlendSummary(emptySum, priors, "")
	if !almostEqual(coldMed.Overall.BlendedReviewR1, 0.75, 1e-12) || !almostEqual(coldMed.Overall.BlendedDiffLines, 350, 1e-12) {
		t.Fatalf("expected median prior fallback, got r1=%v diff=%v", coldMed.Overall.BlendedReviewR1, coldMed.Overall.BlendedDiffLines)
	}

	// Experienced repo: 25 local slices with 40% R1 pass rate and 150 diff lines.
	base := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	var records []Record
	for i := range 25 {
		r := validRecord()
		r.TaskID = fmt.Sprintf("exp-%02d", i)
		r.RecordedAt = base.Add(time.Duration(i) * time.Hour)
		r.Profile = "tier-frontier"
		r.DiffAdded = 100
		r.DiffDeleted = 50
		r.ReviewFirstPass = boolPtr(i%5 < 2) // 40% pass rate
		records = append(records, r)
	}

	expSum := Aggregate(records, nil, Options{})
	blended := BlendSummary(expSum, priors, "tier-frontier")

	if blended.Overall.LocalSamples != 25 {
		t.Fatalf("LocalSamples = %d, want 25", blended.Overall.LocalSamples)
	}
	if blended.Overall.PriorWeightFraction >= 0.30 {
		t.Fatalf("expected PriorWeightFraction < 0.30 with 25 slices, got %v", blended.Overall.PriorWeightFraction)
	}
	// Local rate (~0.40) must dominate prior (0.85).
	if blended.Overall.BlendedReviewR1 >= 0.60 {
		t.Fatalf("expected local evidence to dominate BlendedReviewR1 (< 0.60), got %v", blended.Overall.BlendedReviewR1)
	}
	// Local diff lines (150) must dominate prior (500).
	if blended.Overall.BlendedDiffLines >= 260 {
		t.Fatalf("expected local evidence to dominate BlendedDiffLines (< 260), got %v", blended.Overall.BlendedDiffLines)
	}
	if len(blended.ByProfile) != 1 || blended.ByProfile[0].ProfileKey != "tier-frontier" {
		t.Fatalf("unexpected ByProfile: %+v", blended.ByProfile)
	}
}

func TestBlendSummaryNoReviewsKeepsPriorR1(t *testing.T) {
	priors, err := ParsePriors([]byte(syntheticPriorsJSON()))
	if err != nil {
		t.Fatalf("ParsePriors: %v", err)
	}

	r := validRecord()
	r.TaskID = "noreview-1"
	r.Profile = "tier-small"
	r.DiffAdded = 400
	r.DiffDeleted = 100
	r.ReviewFirstPass = nil

	sum := Aggregate([]Record{r}, nil, Options{})
	blended := BlendSummary(sum, priors, "tier-small")

	// ReviewR1 stays at prior because 0 slices reported ReviewFirstPass.
	if !almostEqual(blended.Overall.BlendedReviewR1, 0.65, 1e-12) {
		t.Fatalf("BlendedReviewR1 = %v, want prior 0.65", blended.Overall.BlendedReviewR1)
	}
	// DiffLines blends prior (200, weight 5) with 1 slice of 500 -> (200*5 + 500*1)/6 = 250.
	if !almostEqual(blended.Overall.BlendedDiffLines, 250.0, 1e-9) {
		t.Fatalf("BlendedDiffLines = %v, want 250.0", blended.Overall.BlendedDiffLines)
	}
}

func TestSummarizeStoreWithPriorsOffline(t *testing.T) {
	dir := t.TempDir()
	store := Open(dir)

	// Empty store with missing cache path loads embedded priors offline.
	bs, err := SummarizeStoreWithPriors(store, Options{}, dir+"/missing-cache.json", "")
	if err != nil {
		t.Fatalf("SummarizeStoreWithPriors(cold): %v", err)
	}
	if bs.Summary.TotalRecords != 0 || !bs.Overall.HasPrior {
		t.Fatalf("unexpected cold store blended summary: %+v", bs.Overall)
	}
	if bs.Overall.BlendedReviewR1 <= 0 || bs.Overall.BlendedDiffLines <= 0 {
		t.Fatalf("expected positive cold-start defaults from embedded priors, got %+v", bs.Overall)
	}

	// Custom cache file + local record.
	cachePath := dir + "/priors-cache.json"
	if err := os.WriteFile(cachePath, []byte(syntheticPriorsJSON()), 0o644); err != nil {
		t.Fatalf("write cache: %v", err)
	}
	r := validRecord()
	r.TaskID = "store-blend-1"
	r.Profile = "tier-small"
	r.ReviewFirstPass = boolPtr(true)
	if err := store.AppendRecord(r); err != nil {
		t.Fatalf("AppendRecord: %v", err)
	}

	bs2, err := SummarizeStoreWithPriors(store, Options{}, cachePath, "tier-small")
	if err != nil {
		t.Fatalf("SummarizeStoreWithPriors(cached): %v", err)
	}
	wantR1 := BlendReviewR1(0.65, 5.0, 1.0, 1.0)
	if !almostEqual(bs2.Overall.BlendedReviewR1, wantR1, 1e-9) {
		t.Fatalf("BlendedReviewR1 = %v, want %v", bs2.Overall.BlendedReviewR1, wantR1)
	}

	// FormatBlendedSummary renders cold-start priors for 0 slices and blended line for non-zero slices.
	coldText := FormatBlendedSummary(bs, 80)
	for _, want := range []string{"cold-start priors", "priors:", "r1=", "diff=", "prior=100%"} {
		if !strings.Contains(coldText, want) {
			t.Errorf("FormatBlendedSummary(cold) missing %q:\n%s", want, coldText)
		}
	}
	warmText := FormatBlendedSummary(bs2, 80)
	for _, want := range []string{"Telemetry (1 slices", "blended:", "r1=", "diff=", "prior="} {
		if !strings.Contains(warmText, want) {
			t.Errorf("FormatBlendedSummary(warm) missing %q:\n%s", want, warmText)
		}
	}
}
