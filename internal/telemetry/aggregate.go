package telemetry

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/stanlrt/spindle/internal/termwidth"
)

const (
	// DefaultHalfLifeSlices sets how quickly older slices decay by weight.
	// With a 15-slice half-life, behavioral degradation surfaces within ~10-20 slices.
	DefaultHalfLifeSlices = 15.0

	// DefaultEscapeWindow is the post-land window during which revert/fix
	// follow-ups count as post-land escapes.
	DefaultEscapeWindow = 48 * time.Hour

	// DefaultMinSamples is the minimum sample count required before emitting
	// behavioral advisories.
	DefaultMinSamples = 10

	// DefaultCrossVendorR1Floor is the default weighted cross-vendor first-pass
	// review acceptance floor below which an advisory is emitted.
	DefaultCrossVendorR1Floor = 0.70

	// DefaultCompactionRateCeiling is the default weighted compaction rate
	// ceiling above which an advisory is emitted.
	DefaultCompactionRateCeiling = 0.35

	// DefaultBlockingChecksRiseDelta is the default increase in median blocking
	// checks per landed task between earlier and recent halves that triggers a
	// rising-blocking-checks advisory.
	DefaultBlockingChecksRiseDelta = 1.0

	minBlockingTrendSamples = 4
)

// Options configures exponentially-decayed aggregation, escape matching, and
// model-agnostic behavioral advisory thresholds. Zero values use defaults; set
// any advisory threshold to a negative value to disable that advisory.
type Options struct {
	HalfLifeSlices          float64
	EscapeWindow            time.Duration
	MinSamples              int
	CrossVendorR1Floor      float64
	CompactionRateCeiling   float64
	BlockingChecksRiseDelta float64
}

func (o Options) withDefaults() Options {
	if math.IsNaN(o.HalfLifeSlices) || math.IsInf(o.HalfLifeSlices, 0) || o.HalfLifeSlices <= 0 {
		o.HalfLifeSlices = DefaultHalfLifeSlices
	}
	if o.EscapeWindow <= 0 {
		o.EscapeWindow = DefaultEscapeWindow
	}
	if o.MinSamples <= 0 {
		o.MinSamples = DefaultMinSamples
	}
	if math.IsNaN(o.CrossVendorR1Floor) || math.IsInf(o.CrossVendorR1Floor, 0) || o.CrossVendorR1Floor == 0 {
		o.CrossVendorR1Floor = DefaultCrossVendorR1Floor
	}
	if math.IsNaN(o.CompactionRateCeiling) || math.IsInf(o.CompactionRateCeiling, 0) || o.CompactionRateCeiling == 0 {
		o.CompactionRateCeiling = DefaultCompactionRateCeiling
	}
	if math.IsNaN(o.BlockingChecksRiseDelta) || math.IsInf(o.BlockingChecksRiseDelta, 0) || o.BlockingChecksRiseDelta == 0 {
		o.BlockingChecksRiseDelta = DefaultBlockingChecksRiseDelta
	}
	return o
}

// Key groups records by profile, harness, vendor, and optional work class.
type Key struct {
	Profile   string
	Harness   string
	Vendor    string
	WorkClass string
}

// ProfileVendorKey identifies a (Profile, Vendor) rollup for behavioral
// monitoring and advisories.
type ProfileVendorKey struct {
	Profile string
	Vendor  string
}

// BlockingTrend tracks whether the median number of blocking checks per landed
// task is rising between the earlier half and the recent half of landed tasks.
type BlockingTrend struct {
	LandedTasks    int
	BaselineMedian *float64
	RecentMedian   *float64
	Delta          float64
	Rising         bool
}

// Stats holds exponentially weighted behavioral metrics for a group of slices.
// Nil pointer fields indicate no slice in the group reported that signal.
type Stats struct {
	Samples          int
	EffectiveSamples float64

	DoneCount      int
	BlockedCount   int
	CancelledCount int
	RevertedCount  int

	ReviewSamples       int
	ReviewFirstPassRate *float64
	CrossVendorSamples  int
	CrossVendorR1Rate   *float64
	SameVendorSamples   int
	SameVendorR1Rate    *float64

	MeanDiffLines     float64
	MedianDiffLines   float64
	MeanWallSeconds   float64
	MedianWallSeconds float64
	ActiveToolRatio   *float64
	WaitRatio         *float64

	CompactionSamples int
	CompactionRate    *float64
	MeanCompactions   *float64

	CoverageSamples    int
	MeanReviewCoverage *float64

	LandedTasks  int
	EscapedTasks int
	EscapeRate   *float64

	LocalMissRate        *float64
	TotalSwings          int
	MeanSwings           float64
	GateFlakes           int
	MeanGateFlakes       float64
	MedianBlockingChecks *float64
	BlockingTrend        BlockingTrend
}

// AdvisoryKind identifies a model-agnostic behavioral advisory signal.
type AdvisoryKind string

const (
	AdvisoryLowCrossVendorR1 AdvisoryKind = "low_cross_vendor_r1"
	AdvisoryHighCompaction   AdvisoryKind = "high_compaction_rate"
	AdvisoryBlockingChecksUp AdvisoryKind = "rising_blocking_checks"
)

// Advisory is a non-mutating behavioral signal surfaced in status and upkeep
// reports. It never names models or modifies configuration.
type Advisory struct {
	Kind      AdvisoryKind
	Profile   string
	Vendor    string
	Samples   int
	Metric    float64
	Threshold float64
	Baseline  float64
	Message   string
}

// GroupSummary pairs a Key with its rolling Stats.
type GroupSummary struct {
	Key   Key
	Stats Stats
}

// ProfileVendorSummary pairs a (Profile, Vendor) rollup with its rolling Stats.
type ProfileVendorSummary struct {
	Key   ProfileVendorKey
	Stats Stats
}

// RollupSummary pairs a single dimension name (Profile or Vendor) with Stats.
type RollupSummary struct {
	Name  string
	Stats Stats
}

// Summary is the complete deterministic rolling telemetry report.
type Summary struct {
	Options         Options
	TotalRecords    int
	TotalEscapes    int
	CorruptLines    int
	Overall         Stats
	ByKey           []GroupSummary
	ByProfileVendor []ProfileVendorSummary
	ByProfile       []RollupSummary
	ByVendor        []RollupSummary
	Advisories      []Advisory
}

// BlendedEstimate holds Bayesian-blended behavioral expectations combining a
// cold-start ModelPrior with local rolling telemetry Stats. At 0 local slices,
// values equal the prior; as local EffectiveSamples grows, local empirical
// evidence dominates.
type BlendedEstimate struct {
	ProfileKey            string
	Prior                 ModelPrior
	HasPrior              bool
	LocalSamples          int
	LocalEffectiveSamples float64

	// BlendedReviewR1 is the Bayesian-blended first-pass review acceptance rate.
	BlendedReviewR1 float64
	// BlendedDiffLines is the Bayesian-blended target slice size (diff lines).
	BlendedDiffLines float64
	// PriorWeightFraction is priorWeight / (priorWeight + localEffectiveSamples),
	// ranging from 1.0 at cold start toward 0.0 as local history accumulates.
	PriorWeightFraction float64

	// ContextWindow and token pricing fallbacks carried from the prior.
	ContextWindow    int
	InputUSDPerMTok  float64
	OutputUSDPerMTok float64
}

// BlendedSummary pairs a rolling telemetry Summary with Bayesian-blended
// cold-start/empirical estimates derived from Priors.
type BlendedSummary struct {
	Summary   Summary
	Priors    Priors
	Overall   BlendedEstimate
	ByProfile []BlendedEstimate
}

// BlendStats combines a ModelPrior with local rolling Stats using Bayesian
// weighting. When hasPrior is false, it reports local empirical values directly.
func BlendStats(profileKey string, prior ModelPrior, hasPrior bool, st Stats) BlendedEstimate {
	localEff := sanitizeWeight(st.EffectiveSamples)
	if st.Samples <= 0 {
		localEff = 0
	}
	est := BlendedEstimate{
		ProfileKey:            profileKey,
		Prior:                 prior,
		HasPrior:              hasPrior,
		LocalSamples:          st.Samples,
		LocalEffectiveSamples: localEff,
	}
	if !hasPrior {
		if st.ReviewFirstPassRate != nil {
			est.BlendedReviewR1 = *st.ReviewFirstPassRate
		}
		est.BlendedDiffLines = st.MedianDiffLines
		return est
	}

	pw := sanitizeWeight(prior.PriorWeight)
	if pw+localEff > 0 {
		est.PriorWeightFraction = pw / (pw + localEff)
	}

	if st.ReviewFirstPassRate != nil && st.ReviewSamples > 0 && st.Samples > 0 {
		reviewEff := localEff * float64(st.ReviewSamples) / float64(st.Samples)
		est.BlendedReviewR1 = BlendReviewR1(prior.ReviewR1Prior, pw, *st.ReviewFirstPassRate, reviewEff)
	} else {
		est.BlendedReviewR1 = prior.ReviewR1Prior
	}

	if st.Samples > 0 && localEff > 0 {
		est.BlendedDiffLines = BlendMetric(float64(prior.RecommendedDiffLines), pw, st.MedianDiffLines, localEff)
	} else {
		est.BlendedDiffLines = float64(prior.RecommendedDiffLines)
	}

	est.ContextWindow = prior.ContextWindow
	est.InputUSDPerMTok = prior.InputUSDPerMTok
	est.OutputUSDPerMTok = prior.OutputUSDPerMTok
	return est
}

// BlendSummary combines a rolling telemetry Summary with cold-start Priors so
// repositories with 0 local slices receive concrete defaults (slice-size
// budget, expected first-pass review rate, context/pricing fallback) while
// experienced repositories smoothly converge to their own empirical metrics.
// defaultProfileKey selects an opaque profile entry in priors for Overall;
// when empty or absent, priors.MedianPrior() is used as a model-agnostic fallback.
func BlendSummary(sum Summary, priors Priors, defaultProfileKey string) BlendedSummary {
	var overallPrior ModelPrior
	var hasOverallPrior bool
	if defaultProfileKey != "" {
		overallPrior, hasOverallPrior = priors.Lookup(defaultProfileKey)
	}
	if !hasOverallPrior {
		overallPrior, hasOverallPrior = priors.MedianPrior()
	}

	bs := BlendedSummary{
		Summary: sum,
		Priors:  priors,
		Overall: BlendStats(defaultProfileKey, overallPrior, hasOverallPrior, sum.Overall),
	}

	if len(sum.ByProfile) > 0 {
		bs.ByProfile = make([]BlendedEstimate, 0, len(sum.ByProfile))
		for _, rp := range sum.ByProfile {
			if mp, ok := priors.Lookup(rp.Name); ok {
				bs.ByProfile = append(bs.ByProfile, BlendStats(rp.Name, mp, true, rp.Stats))
			} else {
				bs.ByProfile = append(bs.ByProfile, BlendStats(rp.Name, overallPrior, hasOverallPrior, rp.Stats))
			}
		}
	}
	return bs
}

// SummarizeStore reads all valid events from s and computes their rolling Summary.
func SummarizeStore(s *Store, opts Options) (Summary, error) {
	res, err := s.ReadAll()
	if err != nil {
		return Summary{}, err
	}
	sum := Aggregate(res.Records, res.Escapes, opts)
	sum.CorruptLines = res.CorruptLines
	return sum, nil
}

// SummarizeStoreWithPriors reads local telemetry from s, loads cached or
// embedded priors offline via LoadPriors(cachePath), and returns the
// Bayesian-blended summary.
func SummarizeStoreWithPriors(s *Store, opts Options, cachePath, defaultProfileKey string) (BlendedSummary, error) {
	sum, err := SummarizeStore(s, opts)
	if err != nil {
		return BlendedSummary{}, err
	}
	priors, err := LoadPriors(cachePath)
	if err != nil {
		return BlendedSummary{}, err
	}
	return BlendSummary(sum, priors, defaultProfileKey), nil
}

// Aggregate computes exponentially-decayed rolling behavioral statistics across
// all records, rollups, 48h post-land escape rates, blocking-check trends, and
// model-agnostic advisories.
func Aggregate(records []Record, escapes []EscapeFollowUp, opts Options) Summary {
	cfg := opts.withDefaults()
	sum := Summary{
		Options:      cfg,
		TotalRecords: len(records),
		TotalEscapes: len(escapes),
	}
	if len(records) == 0 {
		return sum
	}

	sorted := sortRecords(records)
	escapesByTask := indexEscapes(escapes)

	sum.Overall = computeStats(sorted, escapesByTask, cfg)

	byKey := map[Key][]Record{}
	byPV := map[ProfileVendorKey][]Record{}
	byProfile := map[string][]Record{}
	byVendor := map[string][]Record{}

	for _, r := range sorted {
		k := Key{
			Profile:   r.Profile,
			Harness:   r.Harness,
			Vendor:    r.Vendor,
			WorkClass: r.WorkClass,
		}
		byKey[k] = append(byKey[k], r)

		pv := ProfileVendorKey{Profile: r.Profile, Vendor: r.Vendor}
		byPV[pv] = append(byPV[pv], r)

		byProfile[r.Profile] = append(byProfile[r.Profile], r)
		byVendor[r.Vendor] = append(byVendor[r.Vendor], r)
	}

	keys := make([]Key, 0, len(byKey))
	for k := range byKey {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, compareKey)
	for _, k := range keys {
		sum.ByKey = append(sum.ByKey, GroupSummary{
			Key:   k,
			Stats: computeStats(byKey[k], escapesByTask, cfg),
		})
	}

	pvs := make([]ProfileVendorKey, 0, len(byPV))
	for pv := range byPV {
		pvs = append(pvs, pv)
	}
	slices.SortFunc(pvs, compareProfileVendorKey)
	for _, pv := range pvs {
		sum.ByProfileVendor = append(sum.ByProfileVendor, ProfileVendorSummary{
			Key:   pv,
			Stats: computeStats(byPV[pv], escapesByTask, cfg),
		})
	}

	profiles := make([]string, 0, len(byProfile))
	for p := range byProfile {
		profiles = append(profiles, p)
	}
	slices.Sort(profiles)
	for _, p := range profiles {
		sum.ByProfile = append(sum.ByProfile, RollupSummary{
			Name:  p,
			Stats: computeStats(byProfile[p], escapesByTask, cfg),
		})
	}

	vendors := make([]string, 0, len(byVendor))
	for v := range byVendor {
		vendors = append(vendors, v)
	}
	slices.Sort(vendors)
	for _, v := range vendors {
		sum.ByVendor = append(sum.ByVendor, RollupSummary{
			Name:  v,
			Stats: computeStats(byVendor[v], escapesByTask, cfg),
		})
	}

	sum.Advisories = buildAdvisories(sum.Overall, sum.ByProfileVendor, cfg)
	return sum
}

func sortRecords(records []Record) []Record {
	type indexed struct {
		rec Record
		idx int
	}
	items := make([]indexed, len(records))
	for i, r := range records {
		items[i] = indexed{rec: r.Normalize(), idx: i}
	}
	slices.SortFunc(items, func(a, b indexed) int {
		if c := a.rec.RecordedAt.Compare(b.rec.RecordedAt); c != 0 {
			return c
		}
		if c := cmp.Compare(a.rec.TaskID, b.rec.TaskID); c != 0 {
			return c
		}
		if c := cmp.Compare(a.rec.Attempt, b.rec.Attempt); c != 0 {
			return c
		}
		return cmp.Compare(a.idx, b.idx)
	})
	out := make([]Record, len(items))
	for i, it := range items {
		out[i] = it.rec
	}
	return out
}

func indexEscapes(escapes []EscapeFollowUp) map[string][]EscapeFollowUp {
	out := make(map[string][]EscapeFollowUp)
	for _, esc := range escapes {
		norm := esc.Normalize()
		out[norm.TaskID] = append(out[norm.TaskID], norm)
	}
	return out
}

func computeStats(records []Record, escapesByTask map[string][]EscapeFollowUp, cfg Options) Stats {
	n := len(records)
	if n == 0 {
		return Stats{}
	}

	weights := make([]float64, n)
	var sumW, sumW2 float64
	for i := range records {
		age := float64(n - 1 - i)
		w := math.Pow(0.5, age/cfg.HalfLifeSlices)
		weights[i] = w
		sumW += w
		sumW2 += w * w
	}

	st := Stats{
		Samples: n,
	}
	if sumW2 > 0 {
		st.EffectiveSamples = (sumW * sumW) / sumW2
	}

	diffPairs := make([]weightedVal, 0, n)
	wallPairs := make([]weightedVal, 0, n)

	var (
		diffWeightedSum float64
		wallWeightedSum float64
		toolWeightedSum float64
		waitWeightedSum float64

		revPassW, revTotalW     float64
		xPassW, xTotalW         float64
		samePassW, sameTotalW   float64
		compHitW, compTotalW    float64
		compCountW              float64
		covWeightedSum, covTotW float64

		missNumW, missDenomW float64
		swingsWeightedSum    float64
		flakesWeightedSum    float64
	)

	// Track landed tasks deduplicated by TaskID. When a task re-lands on a later
	// attempt, preserve any earlier post-land escape and advance its order so
	// blockingChrono stays strictly chronological.
	type landedEntry struct {
		rec     Record
		weight  float64
		escaped bool
		order   int
	}
	landedIndex := make(map[string]int)
	landed := make([]landedEntry, 0)

	for i, r := range records {
		w := weights[i]

		switch r.Outcome {
		case OutcomeDone:
			st.DoneCount++
			escHit := hasEscapeWithinWindow(r, escapesByTask[r.TaskID], cfg.EscapeWindow)
			if pos, exists := landedIndex[r.TaskID]; exists {
				landed[pos] = landedEntry{
					rec:     r,
					weight:  w,
					escaped: landed[pos].escaped || escHit,
					order:   i,
				}
			} else {
				landedIndex[r.TaskID] = len(landed)
				landed = append(landed, landedEntry{
					rec:     r,
					weight:  w,
					escaped: escHit,
					order:   i,
				})
			}
		case OutcomeBlocked:
			st.BlockedCount++
		case OutcomeCancelled:
			st.CancelledCount++
		case OutcomeReverted:
			st.RevertedCount++
		}

		dl := float64(r.DiffLines())
		diffWeightedSum += w * dl
		diffPairs = append(diffPairs, weightedVal{val: dl, weight: w})

		wallWeightedSum += w * r.WallSeconds
		wallPairs = append(wallPairs, weightedVal{val: r.WallSeconds, weight: w})
		toolWeightedSum += w * r.ToolSeconds
		waitWeightedSum += w * r.WaitSeconds

		if r.ReviewFirstPass != nil {
			st.ReviewSamples++
			revTotalW += w
			if *r.ReviewFirstPass {
				revPassW += w
			}
			if r.ReviewCrossVendor {
				st.CrossVendorSamples++
				xTotalW += w
				if *r.ReviewFirstPass {
					xPassW += w
				}
			} else {
				st.SameVendorSamples++
				sameTotalW += w
				if *r.ReviewFirstPass {
					samePassW += w
				}
			}
		}

		if r.CompactionCount != nil {
			st.CompactionSamples++
			compTotalW += w
			compCountW += w * float64(*r.CompactionCount)
			if *r.CompactionCount > 0 {
				compHitW += w
			}
		}

		if r.ReviewCoverage != nil {
			st.CoverageSamples++
			covTotW += w
			covWeightedSum += w * (*r.ReviewCoverage)
		}

		denom := max(r.GateRuns, r.LocalMisses)
		if denom > 0 {
			missNumW += w * float64(r.LocalMisses)
			missDenomW += w * float64(denom)
		}
		st.TotalSwings += r.Swings
		swingsWeightedSum += w * float64(r.Swings)
		st.GateFlakes += r.GateFlakes
		flakesWeightedSum += w * float64(r.GateFlakes)
	}

	st.MeanDiffLines = diffWeightedSum / sumW
	st.MedianDiffLines = weightedMedian(diffPairs)
	st.MeanWallSeconds = wallWeightedSum / sumW
	st.MedianWallSeconds = weightedMedian(wallPairs)
	if wallWeightedSum > 0 {
		st.ActiveToolRatio = floatPtr(min(toolWeightedSum/wallWeightedSum, 1.0))
		st.WaitRatio = floatPtr(min(waitWeightedSum/wallWeightedSum, 1.0))
	}

	if revTotalW > 0 {
		st.ReviewFirstPassRate = floatPtr(revPassW / revTotalW)
	}
	if xTotalW > 0 {
		st.CrossVendorR1Rate = floatPtr(xPassW / xTotalW)
	}
	if sameTotalW > 0 {
		st.SameVendorR1Rate = floatPtr(samePassW / sameTotalW)
	}
	if compTotalW > 0 {
		st.CompactionRate = floatPtr(compHitW / compTotalW)
		st.MeanCompactions = floatPtr(compCountW / compTotalW)
	}
	if covTotW > 0 {
		st.MeanReviewCoverage = floatPtr(covWeightedSum / covTotW)
	}
	if missDenomW > 0 {
		st.LocalMissRate = floatPtr(missNumW / missDenomW)
	}
	st.MeanSwings = swingsWeightedSum / sumW
	st.MeanGateFlakes = flakesWeightedSum / sumW

	// Landed-task metrics: 48h post-land escape rate & blocking checks median/trend.
	if len(landed) > 0 {
		slices.SortFunc(landed, func(a, b landedEntry) int {
			return cmp.Compare(a.order, b.order)
		})
		st.LandedTasks = len(landed)
		var escW, landTotalW float64
		blockingPairs := make([]weightedVal, 0, len(landed))
		blockingChrono := make([]float64, 0, len(landed))

		for _, entry := range landed {
			landTotalW += entry.weight
			if entry.escaped {
				st.EscapedTasks++
				escW += entry.weight
			}
			bc := float64(entry.rec.BlockingChecks)
			blockingPairs = append(blockingPairs, weightedVal{val: bc, weight: entry.weight})
			blockingChrono = append(blockingChrono, bc)
		}

		if landTotalW > 0 {
			st.EscapeRate = floatPtr(escW / landTotalW)
		}
		st.MedianBlockingChecks = floatPtr(weightedMedian(blockingPairs))
		st.BlockingTrend = computeBlockingTrend(blockingChrono, cfg.BlockingChecksRiseDelta)
	}

	return st
}

func hasEscapeWithinWindow(landed Record, followUps []EscapeFollowUp, window time.Duration) bool {
	for _, esc := range followUps {
		if esc.RecordedAt.Before(landed.RecordedAt) {
			continue
		}
		if esc.RecordedAt.Sub(landed.RecordedAt) <= window {
			return true
		}
	}
	return false
}

func computeBlockingTrend(values []float64, riseDelta float64) BlockingTrend {
	tr := BlockingTrend{LandedTasks: len(values)}
	if len(values) < minBlockingTrendSamples {
		return tr
	}
	mid := len(values) / 2
	base := unweightedMedian(values[:mid])
	recent := unweightedMedian(values[mid:])
	delta := recent - base
	tr.BaselineMedian = floatPtr(base)
	tr.RecentMedian = floatPtr(recent)
	tr.Delta = delta
	if riseDelta >= 0 && delta >= riseDelta {
		tr.Rising = true
	}
	return tr
}

func buildAdvisories(overall Stats, pvs []ProfileVendorSummary, cfg Options) []Advisory {
	var advisories []Advisory
	hasPVBlockingAdvisory := false

	for _, pv := range pvs {
		st := pv.Stats
		label := pv.Key.Profile + "/" + pv.Key.Vendor

		if cfg.CrossVendorR1Floor >= 0 &&
			st.CrossVendorSamples >= cfg.MinSamples &&
			st.CrossVendorR1Rate != nil &&
			*st.CrossVendorR1Rate < cfg.CrossVendorR1Floor {
			advisories = append(advisories, Advisory{
				Kind:      AdvisoryLowCrossVendorR1,
				Profile:   pv.Key.Profile,
				Vendor:    pv.Key.Vendor,
				Samples:   st.CrossVendorSamples,
				Metric:    *st.CrossVendorR1Rate,
				Threshold: cfg.CrossVendorR1Floor,
				Message: fmt.Sprintf("%s: cross-vendor R1 pass rate %.1f%% below %.1f%% floor (%d slices)",
					label, *st.CrossVendorR1Rate*100, cfg.CrossVendorR1Floor*100, st.CrossVendorSamples),
			})
		}

		if cfg.CompactionRateCeiling >= 0 &&
			st.CompactionSamples >= cfg.MinSamples &&
			st.CompactionRate != nil &&
			*st.CompactionRate > cfg.CompactionRateCeiling {
			advisories = append(advisories, Advisory{
				Kind:      AdvisoryHighCompaction,
				Profile:   pv.Key.Profile,
				Vendor:    pv.Key.Vendor,
				Samples:   st.CompactionSamples,
				Metric:    *st.CompactionRate,
				Threshold: cfg.CompactionRateCeiling,
				Message: fmt.Sprintf("%s: compaction rate %.1f%% above %.1f%% ceiling (%d slices)",
					label, *st.CompactionRate*100, cfg.CompactionRateCeiling*100, st.CompactionSamples),
			})
		}

		if cfg.BlockingChecksRiseDelta >= 0 &&
			st.LandedTasks >= cfg.MinSamples &&
			st.BlockingTrend.Rising &&
			st.BlockingTrend.BaselineMedian != nil &&
			st.BlockingTrend.RecentMedian != nil {
			hasPVBlockingAdvisory = true
			advisories = append(advisories, Advisory{
				Kind:      AdvisoryBlockingChecksUp,
				Profile:   pv.Key.Profile,
				Vendor:    pv.Key.Vendor,
				Samples:   st.LandedTasks,
				Metric:    *st.BlockingTrend.RecentMedian,
				Threshold: cfg.BlockingChecksRiseDelta,
				Baseline:  *st.BlockingTrend.BaselineMedian,
				Message: fmt.Sprintf("%s: median blocking checks per landed task rising (%.1f -> %.1f, %d landed)",
					label, *st.BlockingTrend.BaselineMedian, *st.BlockingTrend.RecentMedian, st.LandedTasks),
			})
		}
	}

	if !hasPVBlockingAdvisory &&
		cfg.BlockingChecksRiseDelta >= 0 &&
		overall.LandedTasks >= cfg.MinSamples &&
		overall.BlockingTrend.Rising &&
		overall.BlockingTrend.BaselineMedian != nil &&
		overall.BlockingTrend.RecentMedian != nil {
		advisories = append(advisories, Advisory{
			Kind:      AdvisoryBlockingChecksUp,
			Samples:   overall.LandedTasks,
			Metric:    *overall.BlockingTrend.RecentMedian,
			Threshold: cfg.BlockingChecksRiseDelta,
			Baseline:  *overall.BlockingTrend.BaselineMedian,
			Message: fmt.Sprintf("overall: median blocking checks per landed task rising (%.1f -> %.1f, %d landed)",
				*overall.BlockingTrend.BaselineMedian, *overall.BlockingTrend.RecentMedian, overall.LandedTasks),
		})
	}

	slices.SortFunc(advisories, compareAdvisory)
	return advisories
}

type weightedVal struct {
	val    float64
	weight float64
}

func weightedMedian(items []weightedVal) float64 {
	if len(items) == 0 {
		return 0
	}
	sorted := make([]weightedVal, 0, len(items))
	var total float64
	for _, it := range items {
		if math.IsNaN(it.weight) || math.IsInf(it.weight, 0) || it.weight <= 0 {
			continue
		}
		sorted = append(sorted, it)
		total += it.weight
	}
	if len(sorted) == 0 || total <= 0 {
		return 0
	}
	slices.SortFunc(sorted, func(a, b weightedVal) int {
		return cmp.Compare(a.val, b.val)
	})
	half := total / 2.0
	tol := 1e-12 * total
	var cum float64
	for i, it := range sorted {
		cum += it.weight
		if math.Abs(cum-half) <= tol && i+1 < len(sorted) {
			return (it.val + sorted[i+1].val) / 2.0
		}
		if cum >= half {
			return it.val
		}
	}
	return sorted[len(sorted)-1].val
}

func unweightedMedian(values []float64) float64 {
	if len(values) == 0 {
		return 0
	}
	sorted := slices.Clone(values)
	slices.Sort(sorted)
	mid := len(sorted) / 2
	if len(sorted)%2 == 1 {
		return sorted[mid]
	}
	return (sorted[mid-1] + sorted[mid]) / 2.0
}

func floatPtr(v float64) *float64 {
	return &v
}

func compareKey(a, b Key) int {
	if c := cmp.Compare(a.Profile, b.Profile); c != 0 {
		return c
	}
	if c := cmp.Compare(a.Harness, b.Harness); c != 0 {
		return c
	}
	if c := cmp.Compare(a.Vendor, b.Vendor); c != 0 {
		return c
	}
	return cmp.Compare(a.WorkClass, b.WorkClass)
}

func compareProfileVendorKey(a, b ProfileVendorKey) int {
	if c := cmp.Compare(a.Profile, b.Profile); c != 0 {
		return c
	}
	return cmp.Compare(a.Vendor, b.Vendor)
}

func advisoryOrder(k AdvisoryKind) int {
	switch k {
	case AdvisoryLowCrossVendorR1:
		return 0
	case AdvisoryHighCompaction:
		return 1
	case AdvisoryBlockingChecksUp:
		return 2
	default:
		return 3
	}
}

func compareAdvisory(a, b Advisory) int {
	if c := cmp.Compare(a.Profile, b.Profile); c != 0 {
		return c
	}
	if c := cmp.Compare(a.Vendor, b.Vendor); c != 0 {
		return c
	}
	return cmp.Compare(advisoryOrder(a.Kind), advisoryOrder(b.Kind))
}

const (
	defaultFormatWidth = 80
	minFormatWidth     = 40
)

// FormatSummary renders a deterministic, narrow-terminal-friendly plain-text
// report suitable for spindle status and upkeep reports. Non-positive widths
// default to 80 columns; positive widths below 40 are clamped up to 40 columns.
func FormatSummary(s Summary, width int) string {
	if width <= 0 {
		width = defaultFormatWidth
	}
	width = max(width, minFormatWidth)

	var b strings.Builder
	writeLine := func(indent int, text string) {
		prefix := strings.Repeat(" ", indent)
		room := max(width-indent, 1)
		body := clipWidth(text, room)
		b.WriteString(strings.TrimRight(prefix+body, " "))
		b.WriteByte('\n')
	}

	if s.TotalRecords == 0 {
		line := "Telemetry: no records"
		if s.CorruptLines > 0 {
			line += fmt.Sprintf(" (%d corrupt lines skipped)", s.CorruptLines)
		}
		writeLine(0, line)
		return b.String()
	}

	header := fmt.Sprintf("Telemetry (%d slices, %d landed, half-life %.0f)",
		s.TotalRecords, s.Overall.LandedTasks, s.Options.HalfLifeSlices)
	if s.CorruptLines > 0 {
		header += fmt.Sprintf(" [%d corrupt skipped]", s.CorruptLines)
	}
	writeLine(0, header)

	// Overall headline signals.
	overallParts := []string{
		fmt.Sprintf("r1=%s", fmtPct(s.Overall.ReviewFirstPassRate)),
		fmt.Sprintf("x-vendor=%s", fmtPct(s.Overall.CrossVendorR1Rate)),
		fmt.Sprintf("escape=%s", fmtPct(s.Overall.EscapeRate)),
		fmt.Sprintf("compaction=%s", fmtPct(s.Overall.CompactionRate)),
		fmt.Sprintf("miss=%s", fmtPct(s.Overall.LocalMissRate)),
		fmt.Sprintf("swings=%d", s.Overall.TotalSwings),
	}
	if s.Overall.GateFlakes > 0 {
		overallParts = append(overallParts, fmt.Sprintf("flakes=%d", s.Overall.GateFlakes))
	}
	if s.Overall.MedianBlockingChecks != nil {
		bc := fmt.Sprintf("blocking=%.1f", *s.Overall.MedianBlockingChecks)
		if s.Overall.BlockingTrend.Rising &&
			s.Overall.BlockingTrend.BaselineMedian != nil &&
			s.Overall.BlockingTrend.RecentMedian != nil {
			bc += fmt.Sprintf(" (rising %.1f->%.1f)",
				*s.Overall.BlockingTrend.BaselineMedian,
				*s.Overall.BlockingTrend.RecentMedian)
		}
		overallParts = append(overallParts, bc)
	}
	writeWrappedParts(writeLine, 2, 2, "overall: ", overallParts, width)

	// Per-group breakdown sorted deterministically.
	if len(s.ByKey) > 0 {
		writeLine(0, "Groups:")
		for _, g := range s.ByKey {
			name := fmt.Sprintf("%s / %s / %s", g.Key.Profile, g.Key.Harness, g.Key.Vendor)
			if g.Key.WorkClass != "" {
				name += " [" + g.Key.WorkClass + "]"
			}
			writeLine(2, fmt.Sprintf("%s (n=%d, landed=%d)", name, g.Stats.Samples, g.Stats.LandedTasks))

			metrics := []string{
				fmt.Sprintf("x-r1=%s", fmtPct(g.Stats.CrossVendorR1Rate)),
				fmt.Sprintf("same-r1=%s", fmtPct(g.Stats.SameVendorR1Rate)),
				fmt.Sprintf("cov=%s", fmtPct(g.Stats.MeanReviewCoverage)),
				fmt.Sprintf("diff=%.0fl", g.Stats.MedianDiffLines),
				fmt.Sprintf("wall=%.0fs", g.Stats.MedianWallSeconds),
				fmt.Sprintf("tool=%s", fmtPct(g.Stats.ActiveToolRatio)),
				fmt.Sprintf("wait=%s", fmtPct(g.Stats.WaitRatio)),
				fmt.Sprintf("compact=%s", fmtPct(g.Stats.CompactionRate)),
				fmt.Sprintf("esc=%s", fmtPct(g.Stats.EscapeRate)),
				fmt.Sprintf("miss=%s", fmtPct(g.Stats.LocalMissRate)),
				fmt.Sprintf("swings=%d", g.Stats.TotalSwings),
			}
			if g.Stats.GateFlakes > 0 {
				metrics = append(metrics, fmt.Sprintf("flakes=%d", g.Stats.GateFlakes))
			}
			if g.Stats.MedianBlockingChecks != nil {
				metrics = append(metrics, fmt.Sprintf("block=%.1f", *g.Stats.MedianBlockingChecks))
			}
			writeWrappedParts(writeLine, 4, 4, "", metrics, width)
		}
	}

	if len(s.Advisories) > 0 {
		writeLine(0, "Advisories (informational):")
		for _, adv := range s.Advisories {
			words := strings.Fields(adv.Message)
			if len(words) == 0 {
				continue
			}
			writeWrappedParts(writeLine, 2, 4, "- ", words, width)
		}
	}

	return b.String()
}

// FormatBlendedSummary renders rolling telemetry together with Bayesian-blended
// cold-start/empirical expectations. When TotalRecords == 0 and a prior is
// available, it renders the cold-start prior defaults (expected first-pass
// review rate, target diff size, context/pricing fallback). When local records
// exist, it appends a concise blended summary line to FormatSummary.
func FormatBlendedSummary(bs BlendedSummary, width int) string {
	if width <= 0 {
		width = defaultFormatWidth
	}
	width = max(width, minFormatWidth)

	if !bs.Overall.HasPrior {
		return FormatSummary(bs.Summary, width)
	}

	var b strings.Builder
	writeLine := func(indent int, text string) {
		prefix := strings.Repeat(" ", indent)
		room := max(width-indent, 1)
		body := clipWidth(text, room)
		b.WriteString(strings.TrimRight(prefix+body, " "))
		b.WriteByte('\n')
	}

	est := bs.Overall
	if bs.Summary.TotalRecords == 0 {
		header := "Telemetry (0 local slices; cold-start priors)"
		if bs.Summary.CorruptLines > 0 {
			header += fmt.Sprintf(" [%d corrupt skipped]", bs.Summary.CorruptLines)
		}
		writeLine(0, header)
		parts := []string{
			fmt.Sprintf("r1=%.0f%%", est.BlendedReviewR1*100),
			fmt.Sprintf("diff=%.0fl", est.BlendedDiffLines),
			fmt.Sprintf("ctx=%d", est.ContextWindow),
			fmt.Sprintf("in=$%.2f/M", est.InputUSDPerMTok),
			fmt.Sprintf("out=$%.2f/M", est.OutputUSDPerMTok),
			fmt.Sprintf("prior=%.0f%%", est.PriorWeightFraction*100),
		}
		writeWrappedParts(writeLine, 2, 2, "priors: ", parts, width)
		return b.String()
	}

	b.WriteString(FormatSummary(bs.Summary, width))
	parts := []string{
		fmt.Sprintf("r1=%.0f%%", est.BlendedReviewR1*100),
		fmt.Sprintf("diff=%.0fl", est.BlendedDiffLines),
		fmt.Sprintf("prior=%.0f%%", est.PriorWeightFraction*100),
	}
	writeWrappedParts(writeLine, 2, 2, "blended: ", parts, width)
	return b.String()
}

func writeWrappedParts(writeLine func(int, string), firstIndent, contIndent int, firstPrefix string, parts []string, width int) {
	if len(parts) == 0 {
		return
	}
	curIndent := firstIndent
	room := max(width-curIndent, 1)
	cur := firstPrefix
	hasItem := false

	for _, p := range parts {
		if !hasItem {
			if firstPrefix == "" {
				cur = p
				hasItem = true
			} else if termwidth.Width(cur+p) <= room {
				cur += p
				hasItem = true
			} else {
				writeLine(curIndent, cur)
				curIndent = contIndent
				room = max(width-curIndent, 1)
				cur = p
				hasItem = true
			}
			continue
		}
		candidate := cur + " " + p
		if termwidth.Width(candidate) <= room {
			cur = candidate
		} else {
			writeLine(curIndent, cur)
			curIndent = contIndent
			room = max(width-curIndent, 1)
			cur = p
		}
	}
	if cur != "" {
		writeLine(curIndent, cur)
	}
}

func fmtPct(v *float64) string {
	if v == nil {
		return "n/a"
	}
	return fmt.Sprintf("%.0f%%", *v*100)
}

func clipWidth(s string, maxCols int) string {
	if termwidth.Width(s) <= maxCols {
		return s
	}
	if maxCols <= 3 {
		return termwidth.Cut(s, maxCols)
	}
	return termwidth.Cut(s, maxCols-3) + "..."
}
