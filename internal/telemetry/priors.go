package telemetry

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"slices"
	"time"
)

// PriorsSchemaVersion is the current schema version for model-priors.json.
const PriorsSchemaVersion = 1

//go:embed data/model-priors.json
var embeddedModelPriorsJSON []byte

// Priors holds schema-validated cold-start behavioral priors and pricing/context
// metadata keyed by opaque profile identifiers. All concrete entries live in
// external JSON data files rather than Go source code.
type Priors struct {
	Schema    int                   `json:"schema"`
	UpdatedAt time.Time             `json:"updated_at"`
	Sources   []string              `json:"sources"`
	Profiles  map[string]ModelPrior `json:"profiles"`
}

// ModelPrior holds cold-start behavioral expectations and pricing/context
// metadata for a single opaque profile key.
type ModelPrior struct {
	CodingScore          float64 `json:"coding_score"`
	RecommendedDiffLines int     `json:"recommended_diff_lines"`
	ReviewR1Prior        float64 `json:"review_r1_prior"`
	ContextWindow        int     `json:"context_window"`
	InputUSDPerMTok      float64 `json:"input_usd_per_mtok"`
	OutputUSDPerMTok     float64 `json:"output_usd_per_mtok"`
	PriorWeight          float64 `json:"prior_weight"`
}

// Normalize returns a copy of p with UpdatedAt converted to UTC.
func (p Priors) Normalize() Priors {
	out := p
	out.UpdatedAt = p.UpdatedAt.UTC()
	return out
}

// Validate checks p and every contained ModelPrior against all schema and
// domain invariants.
func (p Priors) Validate() error {
	if p.Schema != PriorsSchemaVersion {
		return fmt.Errorf("telemetry: unsupported priors schema %d (want %d)", p.Schema, PriorsSchemaVersion)
	}
	if p.UpdatedAt.IsZero() {
		return errors.New("telemetry: priors updated_at is required")
	}
	if len(p.Sources) == 0 {
		return errors.New("telemetry: priors sources must be non-empty")
	}
	seenSources := make(map[string]struct{}, len(p.Sources))
	for i, src := range p.Sources {
		if err := validateTag(fmt.Sprintf("sources[%d]", i), src, true); err != nil {
			return err
		}
		if _, dup := seenSources[src]; dup {
			return fmt.Errorf("telemetry: duplicate priors source %q", src)
		}
		seenSources[src] = struct{}{}
	}
	if len(p.Profiles) == 0 {
		return errors.New("telemetry: priors profiles must be non-empty")
	}
	for _, key := range p.Keys() {
		if err := validateTag("profile key", key, true); err != nil {
			return err
		}
		if err := p.Profiles[key].Validate(); err != nil {
			return fmt.Errorf("telemetry: profile %q: %w", key, err)
		}
	}
	return nil
}

// Validate checks m against range and finiteness invariants.
func (m ModelPrior) Validate() error {
	if err := validateUnitFloat("coding_score", m.CodingScore); err != nil {
		return err
	}
	if m.RecommendedDiffLines <= 0 {
		return fmt.Errorf("recommended_diff_lines must be > 0, got %d", m.RecommendedDiffLines)
	}
	if err := validateUnitFloat("review_r1_prior", m.ReviewR1Prior); err != nil {
		return err
	}
	if m.ContextWindow <= 0 {
		return fmt.Errorf("context_window must be > 0, got %d", m.ContextWindow)
	}
	if err := validateNonNegFloat("input_usd_per_mtok", m.InputUSDPerMTok); err != nil {
		return err
	}
	if err := validateNonNegFloat("output_usd_per_mtok", m.OutputUSDPerMTok); err != nil {
		return err
	}
	if math.IsNaN(m.PriorWeight) || math.IsInf(m.PriorWeight, 0) || m.PriorWeight <= 0 {
		return fmt.Errorf("prior_weight must be finite and > 0, got %v", m.PriorWeight)
	}
	return nil
}

func validateUnitFloat(field string, v float64) error {
	if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 || v > 1 {
		return fmt.Errorf("%s must be in [0, 1], got %v", field, v)
	}
	return nil
}

// Lookup returns the ModelPrior associated with the opaque profile key.
func (p Priors) Lookup(key string) (ModelPrior, bool) {
	if len(p.Profiles) == 0 {
		return ModelPrior{}, false
	}
	mp, ok := p.Profiles[key]
	return mp, ok
}

// Keys returns the sorted list of opaque profile keys in p.
func (p Priors) Keys() []string {
	keys := make([]string, 0, len(p.Profiles))
	for k := range p.Profiles {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// MedianPrior synthesizes a model-agnostic fallback ModelPrior by taking the
// unweighted median of each field across all profiles in p. Returns false if
// p has no profiles.
func (p Priors) MedianPrior() (ModelPrior, bool) {
	n := len(p.Profiles)
	if n == 0 {
		return ModelPrior{}, false
	}
	coding := make([]float64, 0, n)
	diffLines := make([]float64, 0, n)
	r1 := make([]float64, 0, n)
	ctxWin := make([]float64, 0, n)
	inPrice := make([]float64, 0, n)
	outPrice := make([]float64, 0, n)
	weight := make([]float64, 0, n)

	for _, mp := range p.Profiles {
		coding = append(coding, mp.CodingScore)
		diffLines = append(diffLines, float64(mp.RecommendedDiffLines))
		r1 = append(r1, mp.ReviewR1Prior)
		ctxWin = append(ctxWin, float64(mp.ContextWindow))
		inPrice = append(inPrice, mp.InputUSDPerMTok)
		outPrice = append(outPrice, mp.OutputUSDPerMTok)
		weight = append(weight, mp.PriorWeight)
	}
	return ModelPrior{
		CodingScore:          unweightedMedian(coding),
		RecommendedDiffLines: int(math.Round(unweightedMedian(diffLines))),
		ReviewR1Prior:        unweightedMedian(r1),
		ContextWindow:        int(math.Round(unweightedMedian(ctxWin))),
		InputUSDPerMTok:      unweightedMedian(inPrice),
		OutputUSDPerMTok:     unweightedMedian(outPrice),
		PriorWeight:          unweightedMedian(weight),
	}, true
}

// ParsePriors decodes and strictly validates a model-priors JSON document,
// rejecting unknown fields and trailing data.
func ParsePriors(data []byte) (Priors, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var p Priors
	if err := dec.Decode(&p); err != nil {
		return Priors{}, fmt.Errorf("telemetry: decode priors: %w", err)
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return Priors{}, errors.New("telemetry: trailing data in priors document")
	}
	if err := p.Validate(); err != nil {
		return Priors{}, err
	}
	return p.Normalize(), nil
}

// LoadEmbeddedPriors decodes and validates the embedded data/model-priors.json.
func LoadEmbeddedPriors() (Priors, error) {
	return ParsePriors(embeddedModelPriorsJSON)
}

// LoadPriors loads an optional user-cached priors JSON file at cachePath if
// present and schema-valid, falling back seamlessly to the embedded
// model-priors.json without performing any network I/O.
func LoadPriors(cachePath string) (Priors, error) {
	if cachePath != "" {
		raw, err := os.ReadFile(cachePath)
		if err == nil {
			if cached, parseErr := ParsePriors(raw); parseErr == nil {
				return cached, nil
			}
		}
	}
	return LoadEmbeddedPriors()
}

// BlendReviewR1 computes the Bayesian-weighted blend of a prior first-pass
// review acceptance rate and local empirical rate:
//
//	(priorRate*priorWeight + localRate*localEffectiveSamples) / (priorWeight + localEffectiveSamples)
//
// At localEffectiveSamples == 0 (cold start), it returns priorRate exactly.
// As localEffectiveSamples grows (e.g. ~15 slices matching DefaultHalfLifeSlices),
// local empirical evidence dominates.
func BlendReviewR1(priorRate, priorWeight float64, localRate float64, localEffectiveSamples float64) float64 {
	return BlendMetric(priorRate, priorWeight, localRate, localEffectiveSamples)
}

// BlendMetric computes the Bayesian-weighted blend of a prior value and a
// local empirical measurement using pseudo-count priorWeight and effective
// sample count localEffectiveSamples.
func BlendMetric(priorValue, priorWeight, localValue, localEffectiveSamples float64) float64 {
	pw := sanitizeWeight(priorWeight)
	lw := sanitizeWeight(localEffectiveSamples)

	switch {
	case pw == 0 && lw == 0:
		if math.IsNaN(priorValue) || math.IsInf(priorValue, 0) {
			return 0
		}
		return priorValue
	case lw == 0:
		return priorValue
	case pw == 0:
		return localValue
	default:
		return (priorValue*pw + localValue*lw) / (pw + lw)
	}
}

func sanitizeWeight(w float64) float64 {
	if math.IsNaN(w) || math.IsInf(w, 0) || w <= 0 {
		return 0
	}
	return w
}
