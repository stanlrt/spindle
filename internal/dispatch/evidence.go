package dispatch

import (
	"context"
	"errors"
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

func receiptValidForCapability(rec gate.EvidenceReceipt, capability string) bool {
	if capability == "browser" {
		return rec.ValidBrowser()
	}
	return rec.Passed() && len(rec.VerificationProblems()) == 0
}

// diffNonTaskFiles returns the sorted, normalized list of non-task files
// changed between fromCommit and toCommit (excluding docs/spindle/tasks/**,
// docs/spindle/closed/**, and docs/spindle/closed.tsv).
func diffNonTaskFiles(ctx context.Context, gitRepo *gitx.Repo, fromCommit, toCommit string) ([]string, error) {
	if gitRepo == nil {
		return nil, errors.New("diffNonTaskFiles: nil git repo")
	}
	fromCommit = strings.TrimSpace(fromCommit)
	toCommit = strings.TrimSpace(toCommit)
	if fromCommit == "" || toCommit == "" || strings.HasPrefix(fromCommit, "-") || strings.HasPrefix(toCommit, "-") {
		return nil, fmt.Errorf("diffNonTaskFiles: invalid commits %q..%q", fromCommit, toCommit)
	}
	out, err := gitRepo.Run(ctx, []string{"LC_ALL=C"}, "diff", "--name-only", "-z", fromCommit, toCommit, "--")
	if err != nil {
		return nil, err
	}
	var raw []string
	for _, p := range strings.Split(string(out), "\x00") {
		if p == "" {
			continue
		}
		raw = append(raw, p)
	}
	return normalizePluginPaths(raw), nil
}

// trunkDeltaPreservesEvidence reports whether all non-task files changed
// between acceptedCommit and candCommit are unrelated to both the candidate's
// own changed files (candBase..candCommit) and any configured plugin requiring
// capability. It fails closed (returns false) on any git error or missing base.
func (r *Repo) trunkDeltaPreservesEvidence(
	ctx context.Context,
	gitRepo *gitx.Repo,
	candBase, candCommit, acceptedCommit, capability string,
	pluginsCfg PluginsConfig,
) bool {
	if strings.TrimSpace(candBase) == "" {
		return false
	}
	deltaFiles, err := diffNonTaskFiles(ctx, gitRepo, acceptedCommit, candCommit)
	if err != nil {
		return false
	}
	if len(deltaFiles) == 0 {
		return true
	}
	candFiles, err := diffNonTaskFiles(ctx, gitRepo, candBase, candCommit)
	if err != nil {
		return false
	}
	candSet := make(map[string]struct{}, len(candFiles))
	for _, p := range candFiles {
		candSet[p] = struct{}{}
	}
	for _, p := range deltaFiles {
		if _, overlaps := candSet[p]; overlaps {
			return false
		}
	}
	if len(pluginsCfg.Dirs) > 0 {
		plugins, _ := r.discoverPlugins(r.main, "", pluginsCfg)
		if len(plugins) > 0 {
			for _, p := range plugin.Select(plugins, deltaFiles) {
				if slices.Contains(p.Manifest.Requires, capability) {
					return false
				}
			}
		}
	}
	return true
}

// lookupCandidateEvidence looks up an evidence receipt for candCommit, falling
// back to acceptedCommit when candCommit and acceptedCommit have the exact same
// non-task tree hash (e.g., candCommit only adds docs/spindle/closed/<id>.tsv),
// or when acceptedCommit has a valid receipt and the non-task delta between
// acceptedCommit and candCommit touches neither the candidate's own changed
// files nor any configured plugin requiring capability.
// Otherwise, when acceptedCommit has a receipt, it reports evidenceStale with
// both tree SHAs so the reviewer sees the exact reason instead of MISSING.
func (r *Repo) lookupCandidateEvidence(ctx context.Context, gitRepo *gitx.Repo, candBase, candCommit, acceptedCommit, capability string, pluginsCfg PluginsConfig) (rec gate.EvidenceReceipt, candTree, accTree string, status evidenceLookupStatus) {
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
			if receiptValidForCapability(accRec, capability) &&
				r.trunkDeltaPreservesEvidence(ctx, gitRepo, candBase, candCommit, acceptedCommit, capability, pluginsCfg) {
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
	var candBase string
	if j.record.Candidate != nil && j.record.Candidate.Commit == candCommit {
		candBase = j.record.Candidate.Base
	}
	var pluginsCfg PluginsConfig
	if j.view != nil {
		pluginsCfg = j.view.control.Plugins
	}
	var lines []string
	for _, c := range caps {
		if c.Tool == "" || c.Name == "" {
			continue
		}
		rec, candTree, accTree, status := j.lookupCandidateEvidence(ctx, j.git(), candBase, candCommit, acceptedCommit, c.Name, pluginsCfg)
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
			lines = append(lines, fmt.Sprintf("%s evidence receipt: STALE (recorded for earlier tree %s, candidate tree is %s after trunk moved on related files — verify live or reject; if rejecting, instruct the builder to run `git fetch origin && git merge origin/main` before re-capturing `spindle gate evidence`)", label, shortAccTree, shortCandTree))
		case evidenceFound:
			var shotPaths []string
			for _, s := range rec.Screenshots {
				shotPaths = append(shotPaths, s.Path)
			}
			valid := receiptValidForCapability(rec, c.Name)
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
