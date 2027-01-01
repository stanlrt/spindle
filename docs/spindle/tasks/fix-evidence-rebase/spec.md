# Preserve Valid Browser Evidence Receipts Across Unrelated Trunk Rebases

Fix a real-world dogfooding loop in `internal/dispatch/evidence.go`: when a builder records a valid `spindle gate evidence --capability browser` receipt on `acceptedCommit`, and another PR merges an unrelated file (e.g., `README.md`, `scripts/pin.json`, or a non-UI package) onto `origin/main` before Spindle builds `candCommit`, `lookupCandidateEvidence` currently compares whole-repo `cachedNonTaskTreeHash(candCommit)` vs `cachedNonTaskTreeHash(acceptedCommit)` and falsely marks the valid receipt `STALE`. When the builder is sent back without merging `origin/main`, it re-verifies on the old base and hits `STALE` 3 rounds in a row until `BlockedByRule`.

## Scope

1. **In `internal/dispatch/evidence.go` (`lookupCandidateEvidence` / `formatCandidateEvidence`):**
   - When `candCommit` does not directly have a receipt, and `acceptedCommit` DOES have a valid receipt (`accFound && accRec.ValidBrowser()` or non-browser receipt):
     - If `cachedNonTaskTreeHash(candCommit) == cachedNonTaskTreeHash(acceptedCommit)`, return `evidenceFound` (existing fast path).
     - Otherwise, compute the changed non-task files between `acceptedCommit` and `candCommit` (`git diff --name-only acceptedCommit candCommit`, excluding `docs/spindle/tasks/**`, `docs/spindle/closed/**`, `docs/spindle/closed.tsv`).
     - Also determine the candidate's own changed files (non-closing diff between `candBase` and `candCommit`) and whether any trunk-only delta file matches:
       - any path in the task's own changed files, OR
       - any configured plugin requiring `capability` (via `plugin.Select` when plugins are configured — fail closed to `evidenceStale` if git diff fails!).
     - If NONE of the trunk-only delta files touch the task's changed files or any plugin requiring `capability`, return `evidenceFound` (receipt remains valid across clean rebase over unrelated trunk edits!).
     - If any trunk-only delta file DOES touch a matching path (genuine `evidenceStale`), keep returning `evidenceStale` AND include explicit guidance in the `STALE` status line telling the builder to `git fetch origin && git merge origin/main` before re-capturing `spindle gate evidence` so a retry never loops on the old base!

2. **Tests (`internal/dispatch/evidence_test.go`):**
   - Test 1: Unrelated trunk commit (e.g., `README.md` or `scripts/pin.json`) while builder's `acceptedCommit` has a valid browser receipt -> `lookupCandidateEvidence` returns `evidenceFound` and `formatCandidateEvidence` prints `VERIFIED`.
   - Test 2: Trunk commit modifying a UI/browser-plugin-matched file (or a file overlapping the task's own changed files) -> `lookupCandidateEvidence` returns `evidenceStale` and `formatCandidateEvidence` prints `STALE` with `git fetch origin && git merge origin/main` guidance.

## Decisions

- **Fail closed on git error:** If computing the diff between `acceptedCommit` and `candCommit` fails, return `evidenceStale`.
- **No weakening of `spindle task finish`:** Builder worktrees must still record valid evidence for their exact committed `HEAD` tree SHA.
- **Public repo privacy:** Use only generic test paths (`README.md`, `scripts/pin.json`, `web/Button.tsx`).
