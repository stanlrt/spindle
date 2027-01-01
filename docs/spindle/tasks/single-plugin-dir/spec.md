# Allow single plugin directory in plugin.Discover and silence empty merge-policy path warnings

Make `[plugins] dirs = [...]` accept either a parent directory containing plugin subdirectories (current behavior, e.g. `dirs = ["plugins"]`) **or** a direct single plugin directory containing `plugin.toml` (e.g. `dirs = ["plugins/ci-design"]`).

## Decisions

1. **`plugin.Discover(roots ...string)` in `internal/plugin/loader.go`:**
   - For each non-empty `root` that exists:
     - Check whether `filepath.Join(root, ManifestFile)` exists (via `os.Lstat`).
     - If it exists, treat `root` itself as a single plugin directory: call `Load(root)`, record any problems, enforce the same duplicate-name `seen[p.Manifest.Name]` check, and append to `plugins` (do **not** scan subdirectories of `root` as nested plugins).
     - Otherwise, preserve existing parent-directory scanning behavior (skipping missing roots, rejecting stray non-hidden subdirs without `plugin.toml`, broken symlinks, and duplicate plugin names).
   - Return plugins sorted deterministically by `Manifest.Name`.

2. **Silence merge-policy warnings in `.spindle.toml`:**
   - Add explicit `[merge_policy.types.login] paths = []`, `[merge_policy.types.migrations] paths = []`, and `[merge_policy.types.payments] paths = []` (matching the built-in reviewer-only merge-policy type config schema) in `.spindle.toml`, or configure `[plugins] dirs = ["plugins/ci-design"]` so `spindle status` in this repository prints zero warnings about missing `paths` or unbound `browser` capability for unused `frontend`/`ux` plugins.
