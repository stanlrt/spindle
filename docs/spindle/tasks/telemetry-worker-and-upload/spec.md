# Cloudflare Worker Telemetry Collector & Opt-In Fail-Open Uploader

Close the loop on opt-in anonymized community telemetry (`[telemetry] share = true`) using a tiny free-tier Cloudflare Worker + R2 bucket, a strict opt-in fail-open Go uploader, and optional blending in `scripts/update-model-priors.sh`.

## Decisions

### 1. Cloudflare Worker (`infra/telemetry-worker/`)
- Files:
  - `infra/telemetry-worker/wrangler.toml`: Worker name `spindle-telemetry`, compatibility date, `[[r2_buckets]]` binding `TELEMETRY_BUCKET` (`bucket_name = "spindle-telemetry"`). No hardcoded account IDs or secrets!
  - `infra/telemetry-worker/src/index.ts`: Zero-dependency TypeScript Worker exporting standard `fetch(request, env)`:
    - `POST /v1/telemetry`:
      - Enforce `Content-Length` / body size <= 16,384 bytes (`413 Payload Too Large`).
      - Parse JSON and strictly validate against `SharePayload` (`schema === 1`, non-empty `buckets` array <= 200 items, every bucket has ONLY allowed keys `harness`, `vendor`, `work_class`, `diff_bucket`, `samples`, `done_count`, `blocked_count`, `r1_pass_rate`, `escape_rate`, `compaction_rate`, and `harness`/`vendor`/`work_class` match the closed allowlists in `internal/telemetry/share.go` plus `"other"`). Reject unknown fields or invalid values with `400 Bad Request`.
      - Strip ALL client IP addresses and request headers; store ONLY `{ schema: 1, received_at: ISO8601, buckets }` under `submissions/YYYY-MM-DD/<random-uuid>.json` in `env.TELEMETRY_BUCKET`.
      - Return `202 Accepted` with `{"accepted": true}`.
    - `GET /v1/aggregates`:
      - Lists recent `submissions/` objects from `env.TELEMETRY_BUCKET`, merges bucket counts per `(harness, vendor, work_class, diff_bucket)`, enforces k-anonymity (drops any cohort with total `samples < 10`), and returns `{ schema: 1, generated_at, buckets }` as JSON.
    - `GET /health`: returns `200 OK` `{"ok": true}`.
  - `infra/telemetry-worker/src/index.test.ts` (or `index.test.mjs`): Unit tests using an in-memory mock R2 bucket verifying valid `POST /v1/telemetry`, rejection of >16 KiB payloads, rejection of unknown fields / disallowed strings (e.g. repo names), stripping of headers, and k-anonymity filtering (`samples < 10` omitted, `samples >= 10` returned) on `GET /v1/aggregates`.

### 2. Go Opt-In Fail-Open Uploader (`internal/telemetry/upload.go`, `internal/dispatch/control.go`, `cmd/spindle/cmd_telemetry.go`)
- Extend `TelemetryConfig` in `internal/dispatch/control.go` with optional `Endpoint string` (`toml:"endpoint"`, default `""`, validated to be empty or `https://` / `http://127.0.0.1` / `http://localhost`).
- Add `Upload(ctx context.Context, endpoint string, payload SharePayload) error` in `internal/telemetry/upload.go`:
  - Uses a bounded HTTP client (2-second default timeout).
  - Never sends anything if `endpoint == ""` or `len(payload.Buckets) == 0`.
  - Marshals `SharePayload` and sends `POST <endpoint>/v1/telemetry` (if `endpoint` already ends with `/v1/telemetry`, uses it as-is) with `Content-Type: application/json` and NO repo/user headers.
- Add `spindle telemetry upload` subcommand in `cmd/spindle/cmd_telemetry.go`:
  - Refuses unless `[telemetry] share = true` (or `--allow-disabled`), resolves endpoint from `--endpoint`, `SPINDLE_TELEMETRY_ENDPOINT`, or `.spindle.toml` `[telemetry] endpoint`, and uploads the anonymized `SharePayload`.
- Add thorough unit tests in `internal/telemetry/upload_test.go` using `httptest.NewServer` proving zero network calls when disabled/empty endpoint, valid POST payload when enabled, and clean timeout/error handling.

### 3. Blend Community Aggregates in `scripts/update-model-priors.sh`
- Support optional `SPINDLE_TELEMETRY_AGGREGATES_URL` env var in `scripts/update-model-priors.sh` so bi-weekly CI can fetch `GET /v1/aggregates` and blend community cohorts alongside public benchmarks (failing open to public benchmarks alone when unset or unreachable).
