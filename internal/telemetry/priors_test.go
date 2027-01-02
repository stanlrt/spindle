package telemetry

import (
	"encoding/json"
	"go/parser"
	"go/token"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func syntheticPriorsJSON() string {
	return `{
  "schema": 1,
  "updated_at": "2027-01-01T12:00:00Z",
  "sources": ["bench-alpha", "pricing-beta"],
  "profiles": {
    "tier-small": {
      "coding_score": 0.60,
      "recommended_diff_lines": 200,
      "review_r1_prior": 0.65,
      "context_window": 128000,
      "input_usd_per_mtok": 0.50,
      "output_usd_per_mtok": 1.50,
      "prior_weight": 5.0
    },
    "tier-frontier": {
      "coding_score": 0.85,
      "recommended_diff_lines": 500,
      "review_r1_prior": 0.85,
      "context_window": 400000,
      "input_usd_per_mtok": 5.00,
      "output_usd_per_mtok": 20.00,
      "prior_weight": 5.0
    }
  }
}`
}

func TestLoadEmbeddedPriorsValid(t *testing.T) {
	p, err := LoadEmbeddedPriors()
	if err != nil {
		t.Fatalf("LoadEmbeddedPriors() failed: %v", err)
	}
	if p.Schema != PriorsSchemaVersion {
		t.Fatalf("Schema = %d, want %d", p.Schema, PriorsSchemaVersion)
	}
	if p.UpdatedAt.IsZero() || p.UpdatedAt.Location() != time.UTC {
		t.Fatalf("UpdatedAt = %v, want non-zero UTC timestamp", p.UpdatedAt)
	}
	if len(p.Sources) == 0 {
		t.Fatal("expected non-empty Sources in embedded model-priors.json")
	}
	if len(p.Profiles) == 0 {
		t.Fatal("expected non-empty Profiles in embedded model-priors.json")
	}
	if err := p.Validate(); err != nil {
		t.Fatalf("embedded priors Validate() failed: %v", err)
	}
}

func TestParsePriorsValidationRejections(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{
			name: "malformed json",
			body: `{"schema": 1`,
		},
		{
			name: "trailing data",
			body: syntheticPriorsJSON() + ` {"extra": true}`,
		},
		{
			name: "unknown top-level field",
			body: `{"schema":1,"updated_at":"2027-01-01T00:00:00Z","sources":["s1"],"extra":true,"profiles":{"model-alpha":{"coding_score":0.7,"recommended_diff_lines":300,"review_r1_prior":0.75,"context_window":100000,"input_usd_per_mtok":1,"output_usd_per_mtok":2,"prior_weight":5}}}`,
		},
		{
			name: "unknown profile field",
			body: `{"schema":1,"updated_at":"2027-01-01T00:00:00Z","sources":["s1"],"profiles":{"model-alpha":{"coding_score":0.7,"recommended_diff_lines":300,"review_r1_prior":0.75,"context_window":100000,"input_usd_per_mtok":1,"output_usd_per_mtok":2,"prior_weight":5,"mystery":1}}}`,
		},
		{
			name: "unsupported schema",
			body: `{"schema":2,"updated_at":"2027-01-01T00:00:00Z","sources":["s1"],"profiles":{"model-alpha":{"coding_score":0.7,"recommended_diff_lines":300,"review_r1_prior":0.75,"context_window":100000,"input_usd_per_mtok":1,"output_usd_per_mtok":2,"prior_weight":5}}}`,
		},
		{
			name: "missing updated_at",
			body: `{"schema":1,"sources":["s1"],"profiles":{"model-alpha":{"coding_score":0.7,"recommended_diff_lines":300,"review_r1_prior":0.75,"context_window":100000,"input_usd_per_mtok":1,"output_usd_per_mtok":2,"prior_weight":5}}}`,
		},
		{
			name: "empty sources",
			body: `{"schema":1,"updated_at":"2027-01-01T00:00:00Z","sources":[],"profiles":{"model-alpha":{"coding_score":0.7,"recommended_diff_lines":300,"review_r1_prior":0.75,"context_window":100000,"input_usd_per_mtok":1,"output_usd_per_mtok":2,"prior_weight":5}}}`,
		},
		{
			name: "duplicate sources",
			body: `{"schema":1,"updated_at":"2027-01-01T00:00:00Z","sources":["s1","s1"],"profiles":{"model-alpha":{"coding_score":0.7,"recommended_diff_lines":300,"review_r1_prior":0.75,"context_window":100000,"input_usd_per_mtok":1,"output_usd_per_mtok":2,"prior_weight":5}}}`,
		},
		{
			name: "empty profiles",
			body: `{"schema":1,"updated_at":"2027-01-01T00:00:00Z","sources":["s1"],"profiles":{}}`,
		},
		{
			name: "coding_score out of range",
			body: `{"schema":1,"updated_at":"2027-01-01T00:00:00Z","sources":["s1"],"profiles":{"model-alpha":{"coding_score":1.5,"recommended_diff_lines":300,"review_r1_prior":0.75,"context_window":100000,"input_usd_per_mtok":1,"output_usd_per_mtok":2,"prior_weight":5}}}`,
		},
		{
			name: "review_r1_prior negative",
			body: `{"schema":1,"updated_at":"2027-01-01T00:00:00Z","sources":["s1"],"profiles":{"model-alpha":{"coding_score":0.7,"recommended_diff_lines":300,"review_r1_prior":-0.1,"context_window":100000,"input_usd_per_mtok":1,"output_usd_per_mtok":2,"prior_weight":5}}}`,
		},
		{
			name: "recommended_diff_lines zero",
			body: `{"schema":1,"updated_at":"2027-01-01T00:00:00Z","sources":["s1"],"profiles":{"model-alpha":{"coding_score":0.7,"recommended_diff_lines":0,"review_r1_prior":0.75,"context_window":100000,"input_usd_per_mtok":1,"output_usd_per_mtok":2,"prior_weight":5}}}`,
		},
		{
			name: "context_window zero",
			body: `{"schema":1,"updated_at":"2027-01-01T00:00:00Z","sources":["s1"],"profiles":{"model-alpha":{"coding_score":0.7,"recommended_diff_lines":300,"review_r1_prior":0.75,"context_window":0,"input_usd_per_mtok":1,"output_usd_per_mtok":2,"prior_weight":5}}}`,
		},
		{
			name: "negative input pricing",
			body: `{"schema":1,"updated_at":"2027-01-01T00:00:00Z","sources":["s1"],"profiles":{"model-alpha":{"coding_score":0.7,"recommended_diff_lines":300,"review_r1_prior":0.75,"context_window":100000,"input_usd_per_mtok":-1,"output_usd_per_mtok":2,"prior_weight":5}}}`,
		},
		{
			name: "negative output pricing",
			body: `{"schema":1,"updated_at":"2027-01-01T00:00:00Z","sources":["s1"],"profiles":{"model-alpha":{"coding_score":0.7,"recommended_diff_lines":300,"review_r1_prior":0.75,"context_window":100000,"input_usd_per_mtok":1,"output_usd_per_mtok":-2,"prior_weight":5}}}`,
		},
		{
			name: "zero prior_weight",
			body: `{"schema":1,"updated_at":"2027-01-01T00:00:00Z","sources":["s1"],"profiles":{"model-alpha":{"coding_score":0.7,"recommended_diff_lines":300,"review_r1_prior":0.75,"context_window":100000,"input_usd_per_mtok":1,"output_usd_per_mtok":2,"prior_weight":0}}}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ParsePriors([]byte(tc.body)); err == nil {
				t.Fatalf("ParsePriors(%s) succeeded, want validation error", tc.name)
			}
		})
	}
}

func TestLoadPriorsCacheAndFallback(t *testing.T) {
	embedded, err := LoadEmbeddedPriors()
	if err != nil {
		t.Fatalf("LoadEmbeddedPriors: %v", err)
	}

	// Empty path returns embedded priors.
	got, err := LoadPriors("")
	if err != nil {
		t.Fatalf("LoadPriors(\"\"): %v", err)
	}
	if !slices.Equal(got.Keys(), embedded.Keys()) {
		t.Fatalf("LoadPriors(\"\") keys = %v, want embedded keys %v", got.Keys(), embedded.Keys())
	}

	// Missing cache file falls back seamlessly to embedded priors.
	dir := t.TempDir()
	missingPath := filepath.Join(dir, "does-not-exist.json")
	got, err = LoadPriors(missingPath)
	if err != nil {
		t.Fatalf("LoadPriors(missing): %v", err)
	}
	if !slices.Equal(got.Keys(), embedded.Keys()) {
		t.Fatalf("LoadPriors(missing) did not fall back to embedded priors")
	}

	// Corrupt cache file falls back seamlessly to embedded priors.
	corruptPath := filepath.Join(dir, "corrupt.json")
	if err := os.WriteFile(corruptPath, []byte(`{not valid json`), 0o644); err != nil {
		t.Fatalf("write corrupt cache: %v", err)
	}
	got, err = LoadPriors(corruptPath)
	if err != nil {
		t.Fatalf("LoadPriors(corrupt): %v", err)
	}
	if !slices.Equal(got.Keys(), embedded.Keys()) {
		t.Fatalf("LoadPriors(corrupt) did not fall back to embedded priors")
	}

	// Schema-invalid cache file falls back seamlessly to embedded priors.
	invalidPath := filepath.Join(dir, "invalid-schema.json")
	if err := os.WriteFile(invalidPath, []byte(`{"schema":99,"updated_at":"2027-01-01T00:00:00Z","sources":["s"],"profiles":{}}`), 0o644); err != nil {
		t.Fatalf("write invalid cache: %v", err)
	}
	got, err = LoadPriors(invalidPath)
	if err != nil {
		t.Fatalf("LoadPriors(invalid): %v", err)
	}
	if !slices.Equal(got.Keys(), embedded.Keys()) {
		t.Fatalf("LoadPriors(invalid) did not fall back to embedded priors")
	}

	// Valid cache file overrides embedded priors.
	validPath := filepath.Join(dir, "valid-cache.json")
	if err := os.WriteFile(validPath, []byte(syntheticPriorsJSON()), 0o644); err != nil {
		t.Fatalf("write valid cache: %v", err)
	}
	got, err = LoadPriors(validPath)
	if err != nil {
		t.Fatalf("LoadPriors(valid): %v", err)
	}
	wantKeys := []string{"tier-frontier", "tier-small"}
	if !slices.Equal(got.Keys(), wantKeys) {
		t.Fatalf("LoadPriors(valid) keys = %v, want %v", got.Keys(), wantKeys)
	}
	mp, ok := got.Lookup("tier-small")
	if !ok {
		t.Fatal("expected Lookup(\"tier-small\") to succeed")
	}
	if !almostEqual(mp.ReviewR1Prior, 0.65, 1e-12) || mp.RecommendedDiffLines != 200 {
		t.Fatalf("unexpected tier-small prior: %+v", mp)
	}
}

func TestPriorsMedianPrior(t *testing.T) {
	if _, ok := (Priors{}).MedianPrior(); ok {
		t.Fatal("expected empty Priors.MedianPrior() to return false")
	}

	p, err := ParsePriors([]byte(syntheticPriorsJSON()))
	if err != nil {
		t.Fatalf("ParsePriors: %v", err)
	}
	med, ok := p.MedianPrior()
	if !ok {
		t.Fatal("expected MedianPrior() to succeed")
	}
	if !almostEqual(med.ReviewR1Prior, 0.75, 1e-12) {
		t.Fatalf("median ReviewR1Prior = %v, want 0.75", med.ReviewR1Prior)
	}
	if med.RecommendedDiffLines != 350 {
		t.Fatalf("median RecommendedDiffLines = %d, want 350", med.RecommendedDiffLines)
	}
	if err := med.Validate(); err != nil {
		t.Fatalf("MedianPrior().Validate(): %v", err)
	}
}

func TestBlendReviewR1Behavior(t *testing.T) {
	priorRate := 0.80
	priorWeight := 5.0
	localRate := 0.40

	// Cold start (n = 0): returns prior exactly, even if localRate is NaN.
	if got := BlendReviewR1(priorRate, priorWeight, math.NaN(), 0); !almostEqual(got, priorRate, 1e-12) {
		t.Fatalf("BlendReviewR1(n=0) = %v, want %v", got, priorRate)
	}

	// Equal weight (n == priorWeight): exact midpoint.
	if got := BlendReviewR1(priorRate, priorWeight, localRate, priorWeight); !almostEqual(got, 0.60, 1e-12) {
		t.Fatalf("BlendReviewR1(n=priorWeight) = %v, want 0.60", got)
	}

	// At ~DefaultHalfLifeSlices (15), local empirical evidence dominates (75% weight).
	atHalfLife := BlendReviewR1(priorRate, priorWeight, localRate, DefaultHalfLifeSlices)
	wantAtHalfLife := (priorRate*priorWeight + localRate*DefaultHalfLifeSlices) / (priorWeight + DefaultHalfLifeSlices)
	if !almostEqual(atHalfLife, wantAtHalfLife, 1e-12) {
		t.Fatalf("BlendReviewR1(n=15) = %v, want %v", atHalfLife, wantAtHalfLife)
	}
	if math.Abs(atHalfLife-localRate) >= math.Abs(atHalfLife-priorRate) {
		t.Fatalf("expected local evidence to dominate at n=%.0f: got %v (prior=%v, local=%v)",
			DefaultHalfLifeSlices, atHalfLife, priorRate, localRate)
	}

	// Smooth monotonic convergence from prior to local rate as sample count grows.
	samples := []float64{0, 1, 3, 5, 10, 15, 30, 100}
	prev := math.Inf(1)
	for _, n := range samples {
		got := BlendReviewR1(priorRate, priorWeight, localRate, n)
		if got > prev {
			t.Fatalf("expected monotonic decrease toward localRate: n=%v gave %v > prev %v", n, got, prev)
		}
		prev = got
	}

	// Zero prior weight returns localRate directly.
	if got := BlendReviewR1(priorRate, 0, localRate, 10); !almostEqual(got, localRate, 1e-12) {
		t.Fatalf("BlendReviewR1(priorWeight=0) = %v, want %v", got, localRate)
	}

	// Both weights zero returns priorRate safely without NaN.
	if got := BlendReviewR1(priorRate, 0, localRate, 0); !almostEqual(got, priorRate, 1e-12) {
		t.Fatalf("BlendReviewR1(0, 0) = %v, want %v", got, priorRate)
	}
}

func TestNoHardcodedModelNamesInGoSource(t *testing.T) {
	p, err := LoadEmbeddedPriors()
	if err != nil {
		t.Fatalf("LoadEmbeddedPriors: %v", err)
	}
	keys := p.Keys()
	if len(keys) == 0 {
		t.Fatal("embedded model-priors.json must contain at least one profile key")
	}

	goFiles, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatalf("glob *.go: %v", err)
	}
	if len(goFiles) == 0 {
		t.Fatal("expected Go source files in internal/telemetry")
	}

	for _, file := range goFiles {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("read %s: %v", file, err)
		}
		lower := strings.ToLower(string(raw))
		for _, key := range keys {
			needle := strings.ToLower(key)
			if strings.Contains(lower, needle) {
				t.Errorf("%s contains hardcoded model key %q from model-priors.json; all model names must live exclusively in model-priors.json", file, key)
			}
		}
	}
}

func TestNoNetworkImportsInTelemetry(t *testing.T) {
	goFiles, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatalf("glob *.go: %v", err)
	}
	fset := token.NewFileSet()
	for _, file := range goFiles {
		parsed, err := parser.ParseFile(fset, file, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parse %s: %v", file, err)
		}
		for _, imp := range parsed.Imports {
			path := strings.Trim(imp.Path.Value, `"`)
			if path == "net" || strings.HasPrefix(path, "net/") {
				t.Errorf("%s imports %q; internal/telemetry must operate completely offline with zero network calls", file, path)
			}
		}
	}
}

func TestUpdateModelPriorsScriptRefreshControls(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not available")
	}

	scriptPath, err := filepath.Abs(filepath.Join("..", "..", "scripts", "update-model-priors.sh"))
	if err != nil {
		t.Fatalf("resolve script path: %v", err)
	}

	embedded, err := LoadEmbeddedPriors()
	if err != nil {
		t.Fatalf("LoadEmbeddedPriors: %v", err)
	}

	// Build a synthetic two-profile priors document reusing the valid embedded
	// source identifiers so zero provider or model names appear in Go test code
	// while enabling partial-match provenance negative controls.
	baseDoc := Priors{
		Schema:    PriorsSchemaVersion,
		UpdatedAt: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
		Sources:   slices.Clone(embedded.Sources),
		Profiles: map[string]ModelPrior{
			"tier-small": {
				CodingScore:          0.60,
				RecommendedDiffLines: 200,
				ReviewR1Prior:        0.65,
				ContextWindow:        128000,
				InputUSDPerMTok:      0.50,
				OutputUSDPerMTok:     1.50,
				PriorWeight:          5.0,
			},
			"tier-frontier": {
				CodingScore:          0.80,
				RecommendedDiffLines: 480,
				ReviewR1Prior:        0.82,
				ContextWindow:        200000,
				InputUSDPerMTok:      5.00,
				OutputUSDPerMTok:     20.00,
				PriorWeight:          5.0,
			},
		},
	}
	baseRaw, err := json.MarshalIndent(baseDoc, "", "  ")
	if err != nil {
		t.Fatalf("marshal baseDoc: %v", err)
	}

	dir := t.TempDir()
	priorsFile := filepath.Join(dir, "priors.json")
	emptyFeed := filepath.Join(dir, "empty.json")
	partialPricingProfile := filepath.Join(dir, "partial-pricing-profile.json")
	partialPricingFields := filepath.Join(dir, "partial-pricing-fields.json")
	partialBenchProfile := filepath.Join(dir, "partial-bench-profile.json")
	validPricing := filepath.Join(dir, "pricing.json")
	validBench := filepath.Join(dir, "bench.json")

	if err := os.WriteFile(emptyFeed, []byte(`{"unrelated-key": {}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(partialPricingProfile, []byte(`{
		"tier-small": {
			"max_input_tokens": 256000,
			"input_cost_per_token": 0.00000075,
			"output_cost_per_token": 0.000003
		}
	}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(partialPricingFields, []byte(`{
		"tier-small": {
			"max_input_tokens": 256000,
			"input_cost_per_token": 0.00000075,
			"output_cost_per_token": 0.000003
		},
		"tier-frontier": {
			"max_input_tokens": 400000
		}
	}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(partialBenchProfile, []byte(`{
		"leaderboards": [
			{
				"name": "Verified",
				"results": [
					{"name": "agent+tier-small", "resolved": 72.5, "tags": ["tier-small"]}
				]
			}
		]
	}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(validPricing, []byte(`{
		"tier-small": {
			"max_input_tokens": 256000,
			"input_cost_per_token": 0.00000075,
			"output_cost_per_token": 0.000003
		},
		"tier-frontier": {
			"max_input_tokens": 400000,
			"input_cost_per_token": 0.000003,
			"output_cost_per_token": 0.000015
		}
	}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(validBench, []byte(`{
		"leaderboards": [
			{
				"name": "Verified",
				"results": [
					{"name": "agent+tier-small", "resolved": 72.5, "tags": ["tier-small"]},
					{"name": "agent+tier-frontier", "resolved": 84.2, "tags": ["tier-frontier"]}
				]
			}
		]
	}`), 0o644); err != nil {
		t.Fatal(err)
	}

	runScript := func(pricingPath, benchPath string, args ...string) ([]byte, error) {
		cmd := exec.Command("bash", append([]string{scriptPath}, args...)...)
		cmd.Env = append(os.Environ(),
			"MODEL_PRIORS_PRICING_URL=file://"+pricingPath,
			"MODEL_PRIORS_BENCHMARK_URL=file://"+benchPath,
		)
		return cmd.CombinedOutput()
	}

	assertFileUnchanged := func(t *testing.T, label string) {
		t.Helper()
		got, err := os.ReadFile(priorsFile)
		if err != nil {
			t.Fatalf("%s: read priorsFile: %v", label, err)
		}
		if string(got) != string(baseRaw) {
			t.Fatalf("%s: expected priorsFile to remain unchanged on failure", label)
		}
	}

	// Negative control 1: unrelated/empty pricing feed must fail closed and leave file unchanged.
	if err := os.WriteFile(priorsFile, baseRaw, 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := runScript(emptyFeed, validBench, "--refresh", "--file", priorsFile); err == nil {
		t.Fatalf("expected failure on empty/unrelated pricing feed, succeeded with:\n%s", out)
	} else if !strings.Contains(string(out), "pricing feed") {
		t.Fatalf("unexpected error for empty pricing feed: %v\n%s", err, out)
	}
	assertFileUnchanged(t, "empty pricing feed")

	// Negative control 2: unrelated/empty benchmark feed must fail closed and leave file unchanged.
	if err := os.WriteFile(priorsFile, baseRaw, 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := runScript(validPricing, emptyFeed, "--refresh", "--file", priorsFile); err == nil {
		t.Fatalf("expected failure on empty/unrelated benchmark feed, succeeded with:\n%s", out)
	} else if !strings.Contains(string(out), "benchmark feed") {
		t.Fatalf("unexpected error for empty benchmark feed: %v\n%s", err, out)
	}
	assertFileUnchanged(t, "empty benchmark feed")

	// Negative control 3: partial-match pricing feed (one profile missing) must fail closed
	// rather than leaving stale values attributed to both sources.
	if err := os.WriteFile(priorsFile, baseRaw, 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := runScript(partialPricingProfile, validBench, "--refresh", "--file", priorsFile); err == nil {
		t.Fatalf("expected failure on partial-match pricing feed (missing tier-frontier), succeeded with:\n%s", out)
	} else if !strings.Contains(string(out), "tier-frontier") {
		t.Fatalf("expected missing profile diagnostic mentioning tier-frontier, got: %v\n%s", err, out)
	}
	assertFileUnchanged(t, "partial pricing profile")

	// Negative control 4: partial-match pricing feed (matched profile missing required cost fields)
	// must fail closed rather than leaving stale prices attributed to the pricing source.
	if err := os.WriteFile(priorsFile, baseRaw, 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := runScript(partialPricingFields, validBench, "--refresh", "--file", priorsFile); err == nil {
		t.Fatalf("expected failure on partial-field pricing feed (tier-frontier missing costs), succeeded with:\n%s", out)
	} else if !strings.Contains(string(out), "tier-frontier") {
		t.Fatalf("expected incomplete pricing field diagnostic mentioning tier-frontier, got: %v\n%s", err, out)
	}
	assertFileUnchanged(t, "partial pricing fields")

	// Negative control 5: partial-match benchmark feed (one profile missing) must fail closed
	// rather than leaving stale coding_score attributed to the benchmark source.
	if err := os.WriteFile(priorsFile, baseRaw, 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := runScript(validPricing, partialBenchProfile, "--refresh", "--file", priorsFile); err == nil {
		t.Fatalf("expected failure on partial-match benchmark feed (missing tier-frontier), succeeded with:\n%s", out)
	} else if !strings.Contains(string(out), "tier-frontier") {
		t.Fatalf("expected missing benchmark diagnostic mentioning tier-frontier, got: %v\n%s", err, out)
	}
	assertFileUnchanged(t, "partial benchmark profile")

	// Negative control 6: unrecognized provenance source must fail --validate-only.
	badDoc := baseDoc
	badDoc.Sources = []string{"unrecognized-source"}
	badRaw, _ := json.MarshalIndent(badDoc, "", "  ")
	badFile := filepath.Join(dir, "bad-sources.json")
	if err := os.WriteFile(badFile, badRaw, 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := runScript(validPricing, validBench, "--validate-only", "--file", badFile); err == nil {
		t.Fatalf("expected --validate-only to reject unrecognized source, succeeded with:\n%s", out)
	}

	// Negative control 7: provenance misattribution (extra unfetched source or
	// missing required feed source) must fail --validate-only.
	partialDoc := baseDoc
	partialDoc.Sources = slices.Clone(embedded.Sources[:1])
	partialRaw, _ := json.MarshalIndent(partialDoc, "", "  ")
	partialFile := filepath.Join(dir, "partial-sources.json")
	if err := os.WriteFile(partialFile, partialRaw, 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := runScript(validPricing, validBench, "--validate-only", "--file", partialFile); err == nil {
		t.Fatalf("expected --validate-only to reject incomplete provenance sources, succeeded with:\n%s", out)
	}

	extraDoc := baseDoc
	extraDoc.Sources = append(slices.Clone(embedded.Sources), "unfetched-benchmark")
	extraRaw, _ := json.MarshalIndent(extraDoc, "", "  ")
	extraFile := filepath.Join(dir, "extra-sources.json")
	if err := os.WriteFile(extraFile, extraRaw, 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := runScript(validPricing, validBench, "--validate-only", "--file", extraFile); err == nil {
		t.Fatalf("expected --validate-only to reject unfetched extra source, succeeded with:\n%s", out)
	}

	// Positive control: complete pricing + benchmark feeds covering every profile
	// refresh values for all profiles, normalize sources strictly to the fetched
	// feeds, and pass validation.
	if err := os.WriteFile(priorsFile, extraRaw, 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := runScript(validPricing, validBench, "--refresh", "--file", priorsFile); err != nil {
		t.Fatalf("expected --refresh to succeed on complete feeds: %v\n%s", err, out)
	}
	refreshedRaw, err := os.ReadFile(priorsFile)
	if err != nil {
		t.Fatal(err)
	}
	refreshed, err := ParsePriors(refreshedRaw)
	if err != nil {
		t.Fatalf("ParsePriors(refreshed): %v", err)
	}
	if !slices.Equal(refreshed.Sources, embedded.Sources) {
		t.Fatalf("refreshed.Sources = %v, want exact fetched sources %v", refreshed.Sources, embedded.Sources)
	}
	mpSmall, ok := refreshed.Lookup("tier-small")
	if !ok {
		t.Fatal("missing tier-small after refresh")
	}
	if !almostEqual(mpSmall.CodingScore, 0.725, 1e-9) || mpSmall.ContextWindow != 256000 ||
		!almostEqual(mpSmall.InputUSDPerMTok, 0.75, 1e-9) || !almostEqual(mpSmall.OutputUSDPerMTok, 3.0, 1e-9) {
		t.Fatalf("unexpected refreshed tier-small profile: %+v", mpSmall)
	}
	mpFrontier, ok := refreshed.Lookup("tier-frontier")
	if !ok {
		t.Fatal("missing tier-frontier after refresh")
	}
	if !almostEqual(mpFrontier.CodingScore, 0.842, 1e-9) || mpFrontier.ContextWindow != 400000 ||
		!almostEqual(mpFrontier.InputUSDPerMTok, 3.0, 1e-9) || !almostEqual(mpFrontier.OutputUSDPerMTok, 15.0, 1e-9) {
		t.Fatalf("unexpected refreshed tier-frontier profile: %+v", mpFrontier)
	}
	if !refreshed.UpdatedAt.After(baseDoc.UpdatedAt) {
		t.Fatalf("expected UpdatedAt to advance on refresh: got %v, base %v", refreshed.UpdatedAt, baseDoc.UpdatedAt)
	}
}
