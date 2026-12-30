# CI Design Skill

Keep CI and landing verification identical:

1. Run `spindle gate run --tier full` as the single landing authority in CI.
2. When measured `full` runtime exceeds the configured fast-feedback threshold (default 60s) and neither `edited` nor `affected` is configured, add scoped fast tiers in `docs/spindle/control.toml` under `[gates]`.
3. Every new gate enters as `blocks = "proposed"` with at least one planted violation and requires explicit human approval before blocking merges.
