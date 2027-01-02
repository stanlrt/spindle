#!/usr/bin/env bash
# Validate or refresh internal/telemetry/data/model-priors.json from public
# coding benchmark and pricing/context JSON feeds.
#
# Usage:
#   scripts/update-model-priors.sh --validate-only [--file PATH]
#   scripts/update-model-priors.sh [--refresh] [--file PATH]
set -euo pipefail
cd "$(dirname "$0")/.."

PRIORS_FILE="internal/telemetry/data/model-priors.json"
PRICING_SOURCE_ID="litellm-model-prices"
BENCHMARK_SOURCE_ID="swe-bench-verified"
DEFAULT_PRICING_URL="https://raw.githubusercontent.com/BerriAI/litellm/main/model_prices_and_context_window.json"
DEFAULT_BENCHMARK_URL="https://raw.githubusercontent.com/swe-bench/swe-bench.github.io/master/data/leaderboards.json"
PRICING_URL="${MODEL_PRIORS_PRICING_URL:-$DEFAULT_PRICING_URL}"
BENCHMARK_URL="${MODEL_PRIORS_BENCHMARK_URL:-$DEFAULT_BENCHMARK_URL}"

mode="refresh"
run_go_test=1

usage() {
  cat <<'EOF'
Usage: scripts/update-model-priors.sh [--validate-only | --refresh] [--file PATH]

Options:
  --validate-only  Offline mode: verify model-priors.json schema, strict
                   source-to-feed provenance, and go test ./internal/telemetry
                   with zero network calls.
  --refresh        Fetch latest public coding benchmark scores and pricing/context
                   metadata from configured public JSON sources, require complete
                   100% profile and required-field coverage from both feeds
                   (failing closed without mutating the file on any missing or
                   partially matched profile), record strictly the fetched source
                   identifiers in sources, update model-priors.json, and validate
                   all invariants. (Default)
  --file PATH      Operate on PATH instead of internal/telemetry/data/model-priors.json
                   (skips recursive go test invocation for isolated fixture tests).
  -h, --help       Show this help message.

Environment:
  MODEL_PRIORS_PRICING_URL    Override public pricing/context JSON URL
                              (default: LiteLLM model_prices_and_context_window.json).
  MODEL_PRIORS_BENCHMARK_URL  Override public coding benchmark JSON URL
                              (default: SWE-bench leaderboards.json).
EOF
}

while [ $# -gt 0 ]; do
  case "$1" in
    --validate-only)
      mode="validate"
      shift
      ;;
    --refresh)
      mode="refresh"
      shift
      ;;
    --file)
      if [ $# -lt 2 ]; then
        echo "update-model-priors.sh: --file requires a path argument" >&2
        exit 2
      fi
      PRIORS_FILE="$2"
      run_go_test=0
      shift 2
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    *)
      echo "update-model-priors.sh: unknown argument: $1" >&2
      usage >&2
      exit 2
      ;;
  esac
done

if ! command -v python3 >/dev/null 2>&1; then
  echo "update-model-priors.sh: python3 is required" >&2
  exit 1
fi

validate_provenance() {
  python3 - "$PRIORS_FILE" "$PRICING_SOURCE_ID" "$BENCHMARK_SOURCE_ID" <<'PY'
import datetime
import json
import math
import sys

priors_path, pricing_source_id, benchmark_source_id = sys.argv[1:4]
REQUIRED_SOURCES = {pricing_source_id, benchmark_source_id}

def is_num(v) -> bool:
    return isinstance(v, (int, float)) and not isinstance(v, bool) and math.isfinite(float(v))

def is_int(v) -> bool:
    return isinstance(v, int) and not isinstance(v, bool)

with open(priors_path, "r", encoding="utf-8") as fh:
    doc = json.load(fh)

if not is_int(doc.get("schema")) or doc.get("schema") != 1:
    sys.exit(f"provenance check failed: unsupported schema {doc.get('schema')!r}")

updated_at = doc.get("updated_at", "")
try:
    datetime.datetime.fromisoformat(updated_at.replace("Z", "+00:00"))
except Exception as exc:
    sys.exit(f"provenance check failed: invalid updated_at {updated_at!r}: {exc}")

sources = doc.get("sources")
if not isinstance(sources, list) or not sources:
    sys.exit("provenance check failed: sources must be a non-empty list")

if len(set(sources)) != len(sources):
    sys.exit("provenance check failed: duplicate entries in sources")

# Enforce exact 1:1 provenance between declared sources and the feeds this
# script actually fetches and validates (preventing unverified/misattributed labels).
if set(sources) != REQUIRED_SOURCES:
    sys.exit(
        f"provenance check failed: sources {sorted(sources)} must match fetched feeds {sorted(REQUIRED_SOURCES)}"
    )

profiles = doc.get("profiles")
if not isinstance(profiles, dict) or not profiles:
    sys.exit("provenance check failed: profiles must be a non-empty object")

for key, prof in profiles.items():
    if not isinstance(prof, dict):
        sys.exit(f"provenance check failed: profile {key!r} is not an object")
    score = prof.get("coding_score")
    if not is_num(score) or not (0.0 < float(score) <= 1.0):
        sys.exit(f"provenance check failed: profile {key!r} has invalid coding_score {score!r}")
    r1 = prof.get("review_r1_prior")
    if not is_num(r1) or not (0.0 < float(r1) <= 1.0):
        sys.exit(f"provenance check failed: profile {key!r} has invalid review_r1_prior {r1!r}")
    diff_lines = prof.get("recommended_diff_lines")
    if not is_int(diff_lines) or diff_lines <= 0:
        sys.exit(f"provenance check failed: profile {key!r} has invalid recommended_diff_lines {diff_lines!r}")
    ctx = prof.get("context_window")
    if not is_int(ctx) or ctx <= 0:
        sys.exit(f"provenance check failed: profile {key!r} has invalid context_window {ctx!r}")
    in_price = prof.get("input_usd_per_mtok")
    if not is_num(in_price) or float(in_price) < 0:
        sys.exit(f"provenance check failed: profile {key!r} has invalid input_usd_per_mtok {in_price!r}")
    out_price = prof.get("output_usd_per_mtok")
    if not is_num(out_price) or float(out_price) < 0:
        sys.exit(f"provenance check failed: profile {key!r} has invalid output_usd_per_mtok {out_price!r}")
    pw = prof.get("prior_weight")
    if not is_num(pw) or float(pw) <= 0:
        sys.exit(f"provenance check failed: profile {key!r} has invalid prior_weight {pw!r}")
PY
}

validate_priors() {
  if [ ! -s "$PRIORS_FILE" ]; then
    echo "update-model-priors.sh: missing or empty $PRIORS_FILE" >&2
    exit 1
  fi
  validate_provenance
  if [ "$run_go_test" -eq 1 ]; then
    go test -count=1 ./internal/telemetry
  fi
}

if [ "$mode" = "validate" ]; then
  validate_priors
  exit 0
fi

if [ -z "$PRICING_URL" ] || [ -z "$BENCHMARK_URL" ]; then
  echo "update-model-priors.sh: both MODEL_PRIORS_PRICING_URL and MODEL_PRIORS_BENCHMARK_URL must be set for --refresh" >&2
  exit 1
fi

backup_file=$(mktemp)
tmp_file=$(mktemp)
cleanup() {
  rm -f "$backup_file" "$tmp_file"
}
trap cleanup EXIT

cp "$PRIORS_FILE" "$backup_file"

python3 - "$PRIORS_FILE" "$tmp_file" "$PRICING_URL" "$BENCHMARK_URL" "$PRICING_SOURCE_ID" "$BENCHMARK_SOURCE_ID" <<'PY'
import datetime
import json
import math
import sys
import urllib.request

priors_path, out_path, pricing_url, benchmark_url, pricing_source_id, benchmark_source_id = sys.argv[1:7]

def is_num(v) -> bool:
    return isinstance(v, (int, float)) and not isinstance(v, bool) and math.isfinite(float(v))

with open(priors_path, "r", encoding="utf-8") as fh:
    doc = json.load(fh)

def fetch_json(url: str):
    req = urllib.request.Request(url, headers={"User-Agent": "spindle-model-priors-updater/1.0"})
    with urllib.request.urlopen(req, timeout=30) as resp:
        return json.loads(resp.read().decode("utf-8"))

def extract_benchmark_scores(bench_data, profile_keys):
    scores = {}
    if not isinstance(bench_data, dict):
        return scores
    # Format 1: SWE-bench leaderboards.json
    leaderboards = bench_data.get("leaderboards")
    if isinstance(leaderboards, list):
        target_boards = [
            lb for lb in leaderboards
            if isinstance(lb, dict) and str(lb.get("name", "")).lower() == "verified"
        ] or [lb for lb in leaderboards if isinstance(lb, dict)]
        for lb in target_boards:
            for item in lb.get("results", []):
                if not isinstance(item, dict):
                    continue
                resolved = item.get("resolved")
                if not is_num(resolved):
                    continue
                norm = float(resolved) / 100.0 if float(resolved) > 1.0 else float(resolved)
                if not (0.0 < norm <= 1.0):
                    continue
                haystack = " ".join(
                    [str(item.get("name", ""))]
                    + [str(t) for t in item.get("tags", []) if isinstance(t, str)]
                ).lower()
                for key in profile_keys:
                    if key.lower() in haystack:
                        prev = scores.get(key, 0.0)
                        if norm > prev:
                            scores[key] = round(norm, 4)
        return scores

    # Format 2: direct mapping { "<profile_key>": { "coding_score": <0..1> } }
    for key in profile_keys:
        entry = bench_data.get(key)
        if not isinstance(entry, dict):
            continue
        score = entry.get("coding_score")
        if is_num(score) and 0.0 < float(score) <= 1.0:
            scores[key] = round(float(score), 4)
    return scores

profiles = doc.get("profiles", {})
if not isinstance(profiles, dict) or not profiles:
    sys.exit("refresh failed: profiles map is empty")

profile_keys = sorted(profiles.keys())

pricing_data = fetch_json(pricing_url)
if not isinstance(pricing_data, dict):
    sys.exit("refresh failed: pricing feed did not return a JSON object")

# Enforce complete 100% profile and required-field coverage from the pricing
# feed before mutating any profile, so document-wide provenance can never
# attribute stale or unverified values to litellm-model-prices.
pricing_updates = {}
pricing_missing = []
pricing_incomplete = []

for key in profile_keys:
    entry = pricing_data.get(key)
    if not isinstance(entry, dict):
        pricing_missing.append(key)
        continue
    missing_fields = []
    max_in = entry.get("max_input_tokens")
    if not is_num(max_in) or int(max_in) <= 0:
        max_in = entry.get("max_tokens")
    if not is_num(max_in) or int(max_in) <= 0:
        missing_fields.append("max_input_tokens/max_tokens")

    in_cost = entry.get("input_cost_per_token")
    if not is_num(in_cost) or float(in_cost) < 0:
        missing_fields.append("input_cost_per_token")

    out_cost = entry.get("output_cost_per_token")
    if not is_num(out_cost) or float(out_cost) < 0:
        missing_fields.append("output_cost_per_token")

    if missing_fields:
        pricing_incomplete.append(f"{key} (missing: {', '.join(missing_fields)})")
        continue

    pricing_updates[key] = {
        "context_window": int(max_in),
        "input_usd_per_mtok": round(float(in_cost) * 1_000_000.0, 4),
        "output_usd_per_mtok": round(float(out_cost) * 1_000_000.0, 4),
    }

bench_data = fetch_json(benchmark_url)
if not isinstance(bench_data, dict):
    sys.exit("refresh failed: benchmark feed did not return a JSON object")

# Enforce complete 100% profile coverage from the benchmark feed before
# mutating any profile, so document-wide provenance can never attribute stale
# coding_score values to swe-bench-verified.
bench_scores = extract_benchmark_scores(bench_data, profile_keys)
bench_missing = [key for key in profile_keys if key not in bench_scores]

errors = []
if pricing_missing or pricing_incomplete:
    details = []
    if pricing_missing:
        details.append(f"missing profiles={pricing_missing}")
    if pricing_incomplete:
        details.append(f"incomplete profiles={pricing_incomplete}")
    errors.append(f"pricing feed ({pricing_source_id}) incomplete coverage: {'; '.join(details)}")
if bench_missing:
    errors.append(f"benchmark feed ({benchmark_source_id}) incomplete coverage: missing profiles={bench_missing}")

if errors:
    sys.exit("refresh failed: " + " | ".join(errors))

changed = False
for key in profile_keys:
    profile = profiles[key]
    for field, new_val in pricing_updates[key].items():
        if profile.get(field) != new_val:
            profile[field] = new_val
            changed = True
    new_score = bench_scores[key]
    if profile.get("coding_score") != new_score:
        profile["coding_score"] = new_score
        changed = True

# Record strictly the sources actually fetched and verified for 100% of profiles.
active_sources = sorted({pricing_source_id, benchmark_source_id})
if doc.get("sources") != active_sources:
    doc["sources"] = active_sources
    changed = True

if changed:
    doc["updated_at"] = datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")

with open(out_path, "w", encoding="utf-8") as fh:
    json.dump(doc, fh, indent=2)
    fh.write("\n")
PY

mv "$tmp_file" "$PRIORS_FILE"

if ! validate_priors; then
  echo "update-model-priors.sh: validation failed; restoring previous $PRIORS_FILE" >&2
  cp "$backup_file" "$PRIORS_FILE"
  exit 1
fi
