package gate

import (
	"fmt"
	"slices"
	"strings"

	"github.com/stanlrt/spindle/internal/task"
)

// ProtectedFile describes a protected path that a change touched and why it is
// protected.
type ProtectedFile struct {
	Path   string
	Reason string
}

func (p ProtectedFile) String() string {
	return fmt.Sprintf("%s (%s)", p.Path, p.Reason)
}

// defaultProtected lists the static protected paths of a repository: control
// plane configuration, harness parity table, CI workflows, and hook settings.
var defaultProtected = []struct {
	glob   string
	reason string
}{
	{"docs/spindle/control.toml", "control plane settings (control.toml)"},
	{"docs/spindle/parity.toml", "harness parity table (parity.toml)"},
	{".github/workflows/**", "CI workflow"},
	{".gitlab-ci.yml", "CI workflow"},
	{".circleci/**", "CI workflow"},
	{"ci/**", "CI workflow"},
	{".agents/hooks.json", "hook settings"},
	{".claude/settings.json", "hook settings"},
	{".claude/settings.local.json", "hook settings"},
	{".codex/hooks.json", "hook settings"},
	{".codex/config.toml", "hook settings"},
	{"hooks/**", "hook settings"},
	{".spindle/hooks/**", "hook settings"},
}

// CheckProtected checks changed files against the repository's protected paths:
// control.toml, parity.toml, existing gate folders on trunk, owns globs of
// existing gates on trunk, CI workflows, and hook settings (plus any
// caller-provided extraProtected globs).
//
// A brand-new proposed gate folder (not present in trunkGates) is not protected.
func CheckProtected(changed []string, trunkGates []Gate, extraProtected ...string) []ProtectedFile {
	existing := map[string]bool{}
	for _, g := range trunkGates {
		existing[g.Name] = true
	}
	var out []ProtectedFile
	for _, file := range changed {
		if reason := protectedReason(file, trunkGates, existing, extraProtected); reason != "" {
			out = append(out, ProtectedFile{Path: file, Reason: reason})
		}
	}
	return out
}

func protectedReason(file string, trunkGates []Gate, existing map[string]bool, extra []string) string {
	for _, rule := range defaultProtected {
		if task.Matches(rule.glob, file) {
			return rule.reason
		}
	}
	if rest, ok := strings.CutPrefix(file, Dir+"/"); ok {
		name, _, nested := strings.Cut(rest, "/")
		if nested && existing[name] {
			return fmt.Sprintf("existing gate %q", name)
		}
	}
	for _, g := range trunkGates {
		if matchAny(g.Owns, file) {
			return fmt.Sprintf("owned by gate %q", g.Name)
		}
	}
	for _, g := range extra {
		if task.Matches(g, file) {
			return "hook settings"
		}
	}
	return ""
}

// CheckBranchGates enforces that a builder branch neither activates a gate as
// blocks = "yes" nor weakens, tampers with, or deletes an existing blocking
// gate on trunk.
func CheckBranchGates(trunkGates, branchGates []Gate) []Problem {
	byName := map[string]Gate{}
	for _, g := range trunkGates {
		byName[g.Name] = g
	}
	branchByName := map[string]Gate{}
	for _, g := range branchGates {
		branchByName[g.Name] = g
	}
	var problems []Problem
	for _, bg := range branchGates {
		tg, existed := byName[bg.Name]
		file := Dir + "/" + bg.Name + "/gate.toml"
		if bg.Blocks == Yes && (!existed || tg.Blocks != Yes) {
			problems = append(problems, Problem{
				File: file,
				Key:  "blocks",
				Rule: `cannot set blocks = "yes" on a branch; only human approval makes a gate block`,
				Fix:  `set blocks = "proposed" and approve it with spindle gate approve ` + bg.Name,
			})
		}
	}
	for _, tg := range trunkGates {
		if tg.Blocks != Yes {
			continue
		}
		file := Dir + "/" + tg.Name + "/gate.toml"
		bg, ok := branchByName[tg.Name]
		if !ok {
			problems = append(problems, Problem{
				File: file,
				Key:  "gate",
				Rule: fmt.Sprintf("deletes blocking trunk gate %q", tg.Name),
				Fix:  "restore the gate folder from trunk; builders cannot remove blocking gates",
			})
			continue
		}
		if !sameGateEnforcement(tg, bg) {
			problems = append(problems, Problem{
				File: file,
				Key:  "gate",
				Rule: fmt.Sprintf("modifies blocking trunk gate %q", tg.Name),
				Fix:  "restore the gate folder from trunk; builders cannot weaken or tamper with blocking gates",
			})
		}
	}
	return problems
}

func sameGateEnforcement(a, b Gate) bool {
	if a.Rule != b.Rule || a.Cmd != b.Cmd || a.Question != b.Question || a.Versions != b.Versions ||
		a.Budget != b.Budget || a.When != b.When || a.Blocks != b.Blocks ||
		!slices.Equal(a.Inputs, b.Inputs) || !slices.Equal(a.Owns, b.Owns) ||
		!slices.Equal(a.Env, b.Env) || len(a.Plants) != len(b.Plants) {
		return false
	}
	for i := range a.Plants {
		pa, pb := a.Plants[i], b.Plants[i]
		if pa.Name != pb.Name || string(pa.Patch) != string(pb.Patch) || len(pa.Folder) != len(pb.Folder) {
			return false
		}
		for j := range pa.Folder {
			fa, fb := pa.Folder[j], pb.Folder[j]
			if fa.Path != fb.Path || fa.Exec != fb.Exec || string(fa.Data) != string(fb.Data) {
				return false
			}
		}
	}
	return true
}
