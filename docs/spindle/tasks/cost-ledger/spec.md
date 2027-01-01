# Cross-Harness Token & USD Cost Ledger + Statusline Cost Segment

Port Spindle V1's OTel GenAI token/cost ledger (`internal/metrics`, `spindle ledger`) and live statusline `$X.XX` cost segment onto V2 across harnesses (`agy`, `codex`, `claude-code`), with zero hardcoded model names.

## Interfaces

1. **Optional harness usage reporting (`internal/session/session.go` + adapters):**
   - Add `Usage` struct and optional `UsageReporter` interface in `internal/session/session.go` (do NOT break existing `Harness` implementations or `fake`):
     ```go
     type Usage struct {
         Model        string
         InputTokens  *int
         OutputTokens *int
         TotalTokens  *int
         CostUSD      *float64 // populated only if harness directly reports cost
     }

     type UsageReporter interface {
         Usage(ctx context.Context, r Ref) (Usage, error)
     }
     ```
   - Implement `Usage(ctx, ref)` on `claude`, `codex`, and `agy` session adapters wherever their native local session transcript/log files expose token counts or model names (failing open with zero `Usage, nil` when a transcript is absent or has no usage fields, never spawning external network calls).

2. **OTel GenAI ledger package (`internal/metrics/`):**
   - `Schema = "otel-genai-semconv-1.45.0"`.
   - `type Price struct { Input, Output float64 }` (USD per 1M input/output tokens).
   - `type Entry struct`: `Schema`, `Task`, `Attempt`, `Role` (`"builder"` or `"reviewer"`), `Harness`, `Model`, `Status`, `InputTokens *int`, `OutputTokens *int`, `TotalTokens *int`, `CostUSD *float64`, `CostEstimated bool`, `Started time.Time`, `Ended time.Time`, `DurationS float64`, `Unmeasured bool`.
   - `Record(storeDir string, e Entry, prices map[string]Price) error`: derives `DurationS`, `TotalTokens`, and `CostUSD` (preserving harness-reported `e.CostUSD` if non-nil; else computing from `prices[e.Model]` if present; else leaving `CostUSD = nil`; setting `Unmeasured = true` when no token counts are present) and appends atomically (`O_APPEND`) to `<storeDir>/metrics.jsonl` (where `storeDir` is `<git-common-dir>/spindle`).
   - `Read(storeDir string) ([]Entry, error)` and `Summarize(entries []Entry) Summary`: returns total input/output/total tokens, total USD cost (`CostUSD *float64`), `CostEstimated`, `CostPartial` (true when at least one entry had nil `CostUSD` while others had cost, or all unpriced), per-task breakdown, and per-role breakdown.

3. **Configurable pricing in `.spindle.toml` (`internal/dispatch/control.go`):**
   - Add optional `Prices map[string]metrics.Price` parsed from `[prices.<model>]` (`input = <float>`, `output = <float>`, validating non-negative finite floats). Never hardcode any model names or default price tables in source code.

4. **Dispatch recording (`internal/dispatch/metrics.go`, `launch.go`, `review.go`):**
   - When a builder or reviewer session finishes (or stops/fails after starting), if the harness implements `session.UsageReporter`, query `Usage` with a short bounded timeout (fail-open on error) and call `metrics.Record(r.dir, entry, v.control.Prices)` so `<git-common-dir>/spindle/metrics.jsonl` stays up to date automatically.

5. **CLI command (`internal/taskcli/ledger.go`, `cmd/spindle/cmd_ledger.go`):**
   - Register `spindle ledger [--json] [--task <id>]` via `init()` in `cmd/spindle/cmd_ledger.go` (do not touch `cmd/spindle/main.go`).
   - Default table shows per-task (and per-role when `--task <id>` is set) tokens, cost (`$X.XX`, `$X.XX~` estimated, `$X.XX+` partial, or `n/a`), duration, and grand total.
   - `--json` prints structured JSON summary + entries.

6. **Live cost segment in rich V2 statusline (`internal/taskcli/statusline.go`):**
   - Read local `<git-common-dir>/spindle/metrics.jsonl` (bounded, fail-open, zero network/git calls) for active tasks in the current wave.
   - In the wide tier (`COLUMNS >= 120`), append V1's magenta cost segment (`$1.24`, `$1.24~`, `$1.24+`) to active lines, dropped first in the progressive width drop order (cost -> focus phase -> focus -> bar -> truncation) so narrow/medium tiers and existing width tests stay 100% intact.

## Decisions

- **Zero hardcoded model names:** Pricing comes strictly from harness-reported cost or user-configured `[prices.<model>]` in `.spindle.toml`. Tests must use synthetic names like `"model-a"` and `"model-b"`.
- **Fail-open local usage reads:** Missing or unreadable transcripts never block task completion or statusline rendering.
- **Exhaustive switches:** Ensure all enum switches pass `exhaustive ./...`.
- **Public repo privacy:** Zero personal paths, usernames, emails, private repo names, or real model names anywhere in code or tests.
