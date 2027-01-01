package dispatch

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/stanlrt/spindle/internal/gate"
	"github.com/stanlrt/spindle/internal/gitx"
	"github.com/stanlrt/spindle/internal/plugin"
	"github.com/stanlrt/spindle/internal/task"
)

// GateEvidence records a tamper-proof capability evidence receipt for the
// current clean working tree under <git-common-dir>/spindle/evidence/.
func (r *Repo) GateEvidence(ctx context.Context, req gate.EvidenceRequest) (gate.EvidenceReceipt, error) {
	if req.Now == nil {
		req.Now = r.Now
	}
	return gate.RecordEvidence(ctx, r.here, r.dir, req)
}

func commitTreeSHA(ctx context.Context, gitRepo *gitx.Repo, commit string) string {
	if gitRepo == nil || strings.TrimSpace(commit) == "" {
		return ""
	}
	treeSHA, err := gitRepo.Git(ctx, "rev-parse", commit+"^{tree}")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(treeSHA)
}

// lookupCommitEvidence looks up a verified evidence receipt matching commit's
// exact git tree SHA.
func (r *Repo) lookupCommitEvidence(ctx context.Context, gitRepo *gitx.Repo, commit, capability string) (gate.EvidenceReceipt, string, bool) {
	treeSHA := commitTreeSHA(ctx, gitRepo, commit)
	if treeSHA == "" {
		return gate.EvidenceReceipt{}, "", false
	}
	rec, ok, err := gate.LoadEvidence(r.dir, treeSHA, capability)
	if err != nil || !ok {
		return gate.EvidenceReceipt{}, treeSHA, false
	}
	return rec, treeSHA, true
}

type evidenceLookupStatus int

const (
	evidenceMissing evidenceLookupStatus = iota
	evidenceFound
	evidenceStale
)

// lookupCandidateEvidence looks up an evidence receipt for candCommit, falling
// back to acceptedCommit when candCommit and acceptedCommit have the exact same
// non-task tree hash (e.g., candCommit only adds docs/spindle/closed/<id>.tsv).
// When acceptedCommit has a receipt but candCommit's non-task tree hash differs
// (e.g. trunk moved with code changes), it reports evidenceStale with both tree
// SHAs so the reviewer sees the exact reason instead of a generic MISSING.
func (r *Repo) lookupCandidateEvidence(ctx context.Context, gitRepo *gitx.Repo, candCommit, acceptedCommit, capability string) (rec gate.EvidenceReceipt, candTree, accTree string, status evidenceLookupStatus) {
	if rec, treeSHA, ok := r.lookupCommitEvidence(ctx, gitRepo, candCommit, capability); ok {
		return rec, treeSHA, treeSHA, evidenceFound
	}
	candTree = commitTreeSHA(ctx, gitRepo, candCommit)
	if acceptedCommit != "" && acceptedCommit != candCommit {
		accRec, aTree, accFound := r.lookupCommitEvidence(ctx, gitRepo, acceptedCommit, capability)
		if accFound {
			candHash, err1 := r.cachedNonTaskTreeHash(ctx, gitRepo, candCommit)
			accHash, err2 := r.cachedNonTaskTreeHash(ctx, gitRepo, acceptedCommit)
			if err1 == nil && err2 == nil && candHash != "" && candHash == accHash {
				return accRec, candTree, aTree, evidenceFound
			}
			return accRec, candTree, aTree, evidenceStale
		}
	}
	return gate.EvidenceReceipt{}, candTree, "", evidenceMissing
}

// hasNotDoneExplanation reports whether report.toml's not_done field carries a
// substantive explanation rather than a "None"/"N/A" sentinel.
func hasNotDoneExplanation(notDone string) bool {
	s := strings.TrimSpace(notDone)
	if s == "" {
		return false
	}
	switch strings.ToLower(strings.TrimRight(s, ".")) {
	case "none", "n/a", "na", "-", "nothing":
		return false
	}
	return true
}

// checkBrowserEvidence enforces that when a task's changed files match a
// configured plugin requiring the "browser" capability AND [capabilities].browser
// is configured in .spindle.toml, either a valid browser evidence receipt
// exists for commit's exact tree SHA or report.toml's not_done explains why
// live verification could not run in this environment.
func (r *Repo) checkBrowserEvidence(v *view, ctx context.Context, changed []string, commit string, rep task.Report) string {
	if v == nil || len(v.control.Plugins.Dirs) == 0 || len(changed) == 0 {
		return ""
	}
	browserTool := strings.TrimSpace(v.control.Capabilities["browser"])
	if browserTool == "" {
		return ""
	}
	if hasNotDoneExplanation(rep.NotDone) {
		return ""
	}
	plugins, _ := r.discoverPlugins(r.main, "", v.control.Plugins)
	if len(plugins) == 0 {
		return ""
	}
	matched := plugin.Select(plugins, normalizePluginPaths(changed))
	requiresBrowser := false
	for _, p := range matched {
		if slices.Contains(p.Manifest.Requires, "browser") {
			requiresBrowser = true
			break
		}
	}
	if !requiresBrowser {
		return ""
	}
	rec, treeSHA, found := r.lookupCommitEvidence(ctx, r.git(), commit, "browser")
	if found && rec.ValidBrowser() {
		return ""
	}
	shortCommit := commit
	if len(shortCommit) > 12 {
		shortCommit = shortCommit[:12]
	}
	shortTree := treeSHA
	if len(shortTree) > 12 {
		shortTree = shortTree[:12]
	}
	if found {
		probs := strings.Join(rec.VerificationProblems(), ", ")
		return fmt.Sprintf(
			"browser evidence receipt for commit %s (tree %s) failed verification: %s; fix the issue, commit, and re-run `spindle gate evidence --capability browser --url <url> --console-errors 0 --network-errors 0 --screenshot <path>` (or explain in report.toml's not_done why live verification could not run)",
			shortCommit, shortTree, probs,
		)
	}
	return fmt.Sprintf(
		"no browser evidence receipt recorded for commit %s (tree %s); matched plugins require bound capability browser (%s) — verify in the browser, commit all changes, and run `spindle gate evidence --capability browser --url <url> --console-errors 0 --network-errors 0 --screenshot <path>` (or explain in report.toml's not_done why the app could not be booted in this environment)",
		shortCommit, shortTree, browserTool,
	)
}

// formatCandidateEvidence builds machine-verified evidence status lines for the
// end-reviewer prompt for every bound capability in reviewCaps.
func (j *job) formatCandidateEvidence(ctx context.Context, candCommit, acceptedCommit string, caps []reviewCapability) []string {
	if len(caps) == 0 {
		return nil
	}
	var lines []string
	for _, c := range caps {
		if c.Tool == "" || c.Name == "" {
			continue
		}
		rec, candTree, accTree, status := j.lookupCandidateEvidence(ctx, j.git(), candCommit, acceptedCommit, c.Name)
		label := strings.ToUpper(c.Name[:1]) + c.Name[1:]
		shortCandTree := candTree
		if len(shortCandTree) > 12 {
			shortCandTree = shortCandTree[:12]
		}
		shortAccTree := accTree
		if len(shortAccTree) > 12 {
			shortAccTree = shortAccTree[:12]
		}
		switch status {
		case evidenceMissing:
			if c.Name == "browser" {
				lines = append(lines, fmt.Sprintf("%s evidence receipt: MISSING (no spindle gate evidence recorded for tree %s — verify live or reject)", label, shortCandTree))
			}
		case evidenceStale:
			lines = append(lines, fmt.Sprintf("%s evidence receipt: STALE (recorded for earlier tree %s, candidate tree is %s after trunk moved — verify live or reject)", label, shortAccTree, shortCandTree))
		case evidenceFound:
			var shotPaths []string
			for _, s := range rec.Screenshots {
				shotPaths = append(shotPaths, s.Path)
			}
			valid := rec.Passed() && len(rec.VerificationProblems()) == 0
			if c.Name == "browser" {
				valid = rec.ValidBrowser()
			}
			if valid {
				shotSummary := fmt.Sprintf("%d", len(rec.Screenshots))
				if len(shotPaths) > 0 {
					shotSummary += " [" + strings.Join(shotPaths, ", ") + "]"
				}
				lines = append(lines, fmt.Sprintf("%s evidence receipt: VERIFIED (tree=%s, url=%s, screenshots=%s, console_errors=%d, network_errors=%d)",
					label, shortAccTree, rec.URL, shotSummary, rec.ConsoleErrors, rec.NetworkErrors))
			} else {
				probs := strings.Join(rec.VerificationProblems(), ", ")
				lines = append(lines, fmt.Sprintf("%s evidence receipt: INVALID (tree=%s, url=%s, %s — verify live or reject)",
					label, shortAccTree, rec.URL, probs))
			}
		}
	}
	return lines
}
