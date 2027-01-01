# Add schema-validated model priors data feed, Bayesian telemetry blend, and bi-weekly refresh CI

Solve the cold-start problem for newly onboarded repositories (0 local telemetry slices) by pairing an embedded, schema-validated `model-priors.json` data file (populated from public coding benchmarks and pricing/context metadata) with Bayesian-style blending against local `.git/spindle/telemetry.jsonl`, refreshed via a scheduled bi-weekly GitHub Action.

## Decisions

1. **Data-only schema (`internal/telemetry/data/model-priors.json`, embedded via `//go:embed`):**
   - Top-level JSON fields: `schema` (`1`), `updated_at` (RFC3339), `sources` (list of public benchmark/pricing source identifiers), and `profiles` (map of opaque string keys to `{coding_score, recommended_diff_lines, review_r1_prior, context_window, input_usd_per_mtok, output_usd_per_mtok, prior_weight}`).
   - Keep **zero** real model names hardcoded in `.go` source or `_test.go` files (tests use synthetic keys like `"tier-small"`, `"tier-frontier"`, `"model-alpha"`).

2. **Offline-safe loader & Bayesian blend (`internal/telemetry/priors.go` & `aggregate.go`):**
   - `LoadPriors(cachePath string) (Priors, error)`: loads optional user-cached JSON if present and valid, falling back seamlessly to the embedded `model-priors.json` with zero network I/O during normal commands.
   - `BlendReviewR1(priorRate, priorWeight float64, localRate float64, localEffectiveSamples float64) float64`: computes `(priorRate*priorWeight + localRate*localEffectiveSamples) / (priorWeight + localEffectiveSamples)`.
     - At `n = 0` local slices, returns the prior.
     - As local `EffectiveSamples` grows (~15 slices, matching `DefaultHalfLifeSlices`), local empirical evidence dominates.
   - Expose `BlendedSummary` / helper on `telemetry` so cold-start repos get concrete defaults (slice-size budget, expected first-pass rate, pricing fallback) while experienced repos reflect their own codebase reality.

3. **Bi-weekly refresh workflow (`scripts/update-model-priors.sh` & `.github/workflows/update-model-priors.yml`):**
   - Schedule `.github/workflows/update-model-priors.yml` bi-weekly (`cron: '0 6 1,15 * *'`) plus `workflow_dispatch`.
   - `scripts/update-model-priors.sh` validates schema invariants (`go test ./internal/telemetry`) and supports `--validate-only` (offline) as well as refreshing from configured public JSON sources, opening a PR when `model-priors.json` changes.
