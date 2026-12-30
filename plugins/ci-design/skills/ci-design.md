# CI and Verification Design Contract

Design verification so inner-loop feedback is measured in seconds while landing verification remains complete, deterministic, and identical between local machines and CI.

## 1. Three-Tier Verification Contract

Structure repository checks into three explicit tiers:

1. **`edited` (< 10s):** runs syntax, type, format, and unit checks scoped strictly to the directly edited files or modules. Gives builders and agents near-instant feedback on every edit.
2. **`affected` (< 60s):** resolves the transitive dependency graph from changed files and verifies every reachable target. **Must fail closed:** any edit to build manifests, lockfiles, workspace configs, shared tooling, or any graph-resolution failure falls back immediately to `full`.
3. **`full` (single landing authority):** runs the complete verification suite (`spindle gate run --tier full`) locally before landing and as the sole authority in CI. Never weaken `full` to buy inner-loop speed, and never duplicate separate logic in CI YAML that can drift from local gates.

When measured `full` duration exceeds the fast-feedback threshold (default 60s) and neither `edited` nor `affected` is configured, add scoped fast tiers in `docs/spindle/control.toml` under `[gates]`.

## 2. Single-Binary Compiled Helper Tools

When custom repository checks (AST/import boundary checks, contract linters, schema validators, doc-link scanners, or affected-target resolvers) accumulate as slow interpreted scripts or chains of per-file shell subprocesses:

- Consolidate them into a **single compiled native binary** (for example, a small Rust single binary or equivalent static native tool).
- Eliminate interpreter startup overhead, repeated file re-parsing, and platform shell quirks.
- Traverse the workspace once in parallel, emit deterministic machine- and human-readable diagnostics, and exit with clear non-zero codes on any violation.
- Pin tool source and version alongside the repository so local runs and CI execute the exact same checker.

## 3. Shared-Git-Dir Transitive Import-Graph Caching

In multi-worktree workflows (such as concurrent agents or parallel feature branches), redundant re-verification of unchanged packages wastes minutes per run. Use content-hashed pass caching with strict soundness rules:

- **Shared cache location:** store pass records under the repository's shared `.git` directory (`git rev-parse --git-common-dir`, e.g. `<git-common-dir>/check-cache/`) so every worktree shares verified passes automatically while remaining outside tracked source trees.
- **Full transitive closure hashing:** compute the cache key for each check target from the content hash of *every* input that can affect its result:
  - direct source and test files of the target,
  - the full transitive dependency / import graph (internal modules and external lockfile/manifest entries),
  - compiler, linter, and gate configuration files,
  - relevant environment variables and toolchain version outputs.
- **Fail-closed skip rule:** skip a check **only** when every input in its transitive closure is accounted for and matches a recorded pass. If any input cannot be hashed, a dynamic dependency is uncertain, or a config file changed, execute the check.
- **Explicit full-run override:** always support an escape hatch (such as `CHECK_ALL=1` or `--no-cache`) to force a clean uncached run on demand and in periodic clean-slate CI jobs.

## 4. Single-Pass `--continue` Diagnostics vs. Fail-Fast CI

Optimize diagnostic output for who is reading it:

- **Agent and developer inner loops:** run independent checks in single-pass keep-going mode (`--continue` / collect-all) so one invocation surfaces every lint, type, and test failure across affected targets. Fixing five issues in one pass avoids five costly edit-wait cycles.
- **CI and landing queues:** fail fast on broken bootstrap/compilation prerequisites that invalidate downstream steps, while still surfacing complete failure diagnostics for all executed checks so engineers never have to re-run just to see the next error.

## 5. Gate Promotion and Proof

Every new gate enters non-blocking (`blocks = "proposed"`) paired with at least one planted negative control proving it passes on clean trunk and fails on the defect it claims to catch. Promote a gate to blocking only after its proof passes and a human approves it.
