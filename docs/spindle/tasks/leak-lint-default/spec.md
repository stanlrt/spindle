# Run leak-lint on task drafts by default in spindle task add and add leak-lint CI workflow

Prevent sensitive data (secrets, private paths, personal info) from entering `docs/spindle/tasks/` by integrating `leak-lint` into `spindle task add` by default and adding a dedicated GitHub Actions workflow.

## Decisions

1. **Configuration (`[leak_lint]` in `.spindle.toml`, parsed in `internal/dispatch/control.go`):**
   - `enabled` (bool, default `true`): run `leak-lint scan` on each draft directory in `spindle task add` (and `--check`).
   - `required` (bool, default `false`): if `leak-lint` is not on `PATH`, skip with a clear non-fatal notice when `required = false`, or fail `spindle task add` with install instructions when `required = true`.
   - `only` (string, optional, e.g. `"secrets"`): when non-empty, passes `--only <value>` to `leak-lint scan`.
   - Honor `.leak-lint.toml` in the repository root automatically by running `leak-lint` with `Dir = repoRoot`.

2. **Scanner integration (`internal/taskcli/leaklint.go` & `taskcli.go`):**
   - Before pushing new/updated task folders in `spindle task add`, invoke `leak-lint scan [flags] <draftDirs...>`.
   - Non-zero exit from `leak-lint` aborts `spindle task add` before touching trunk and prints the `leak-lint` findings verbatim.
   - Make the executable lookup/runner injectable for deterministic unit tests (testing clean draft, leaked draft refusal, missing binary with `required = false` vs `required = true`, and `only = "secrets"` flag forwarding).

3. **CI workflow (`.github/workflows/leak-lint.yml`):**
   - Add a fast GitHub Actions workflow triggered on `push` (`main`) and `pull_request` that runs `uses: stanlrt/leak-lint@v1`.
