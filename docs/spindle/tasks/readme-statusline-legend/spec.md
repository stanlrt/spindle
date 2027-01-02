# README Statusline Legend

Add a short, scannable statusline glyph legend to `README.md` (inside a compact `<details>` block or right alongside the statusline mention) so users immediately know what each colored symbol in the Spindle statusline means.

## Decisions

- Keep `README.md` concise (matching its punchy style). Add a compact `<details><summary>Statusline legend</summary>` section containing a GitHub-rendered ```` ```ansi ```` block using the exact symbols and ANSI colors from `internal/taskcli/statusline.go`:
  - `◐` (cyan) — active spinner
  - `●` (green) — building (agent implementing)
  - `■` (yellow) — checking (running tests & gates)
  - `◆` (blue) — reviewing (independent reviewer)
  - `✓` (bold green) — merge-ready / landing
  - `◉` (red) — needs you (blocked on human input)
  - `⏵⏵` (dim/yellow) — queued (waiting for a worker slot)
  - `○` (grey) — idle / ready
  - `▰▱` — weighted progress of the current active batch
- Also briefly mention the ASCII fallback (`SPINDLE_ASCII=1`: `*`, `%`, `#`, `+`, `!`, `=`, `o`).
