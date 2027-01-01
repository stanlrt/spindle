# Add opt-in anonymized telemetry config in spindle init and privacy-strict export command

Let repositories explicitly opt in to sharing anonymized aggregate behavioral metrics (`[telemetry] share = true`) via `spindle init` or `.spindle.toml`, while keeping sharing strictly **off by default** (`false`) and guaranteeing zero identifying metadata ever leaves the repository.

## Decisions

1. **Repository config (`[telemetry]` in `.spindle.toml`, parsed in `internal/dispatch/control.go`):**
   - Add `TelemetryConfig{Share bool}` (`[telemetry] share = false` by default).
   - Omitting `[telemetry]` leaves `Share = false`.

2. **`spindle init` integration (`internal/initcmd/initcmd.go`):**
   - Add `--share-telemetry` boolean flag (default `false`) to `spindle init` (`Options.ShareTelemetry`).
   - When creating `.spindle.toml`, write `[telemetry]` with `share = true` when `--share-telemetry` is passed (and `share = false` with a short comment explaining it is opt-in and anonymized when omitted).

3. **Privacy-strict anonymized aggregate export (`internal/telemetry/share.go` & `cmd/spindle/cmd_telemetry.go`):**
   - Define `SharePayload` (`schema: 1`, `generated_at`, `buckets: []ShareBucket`) where each `ShareBucket` contains ONLY non-identifying aggregate fields: `harness`, `vendor`, `work_class`, `diff_bucket` (`"xs"|"s"|"m"|"l"|"xl"`), `samples`, `done_count`, `blocked_count`, `r1_pass_rate`, `escape_rate`, `compaction_rate`.
   - Explicitly omit task IDs, repo names, paths, branch names, commit SHAs, author emails, and diffs; include unit tests planting sentinel private repo names/paths/task IDs and asserting none appear anywhere in marshaled JSON.
   - Register `spindle telemetry export [--allow-disabled]` CLI command: refuses with a clear message when `[telemetry] share` is `false` unless `--allow-disabled` is passed, and prints the JSON payload to stdout when enabled (zero network exfiltration by default; ready for CI/collector ingestion).
