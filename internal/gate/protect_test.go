package gate

import (
	"strings"
	"testing"
)

func TestCheckProtected(t *testing.T) {
	trunkGates := []Gate{
		{Name: "arch", Blocks: Yes, Inputs: []string{"internal/**"}, Owns: []string{"internal/archtest/**"}},
		{Name: "prop", Blocks: Proposed, Inputs: []string{"cmd/**"}, Owns: []string{"scripts/prop.sh"}},
	}
	changed := []string{
		"internal/app/foo.go",                    // allowed
		"docs/spindle/gates/brand-new/gate.toml", // new proposed gate: allowed
		"docs/spindle/control.toml",              // protected
		"docs/spindle/parity.toml",               // protected
		"docs/spindle/gates/arch/gate.toml",      // protected (existing gate)
		"internal/archtest/archtest_test.go",     // protected (owns of arch)
		"scripts/prop.sh",                        // protected (owns of prop)
		".github/workflows/ci.yml",               // protected (CI workflow)
		".agents/hooks.json",                     // protected (hook settings)
		".claude/settings.json",                  // protected (hook settings)
		".codex/hooks.json",                      // protected (hook settings)
		".codex/config.toml",                     // protected (hook settings)
		"custom/hook.json",                       // protected via extraProtected
	}
	got := CheckProtected(changed, trunkGates, "custom/hook.json")
	if len(got) != 11 {
		t.Fatalf("CheckProtected returned %d files (%v), want 11", len(got), got)
	}
	for _, p := range got {
		if p.Path == "internal/app/foo.go" || p.Path == "docs/spindle/gates/brand-new/gate.toml" {
			t.Errorf("unexpectedly protected: %v", p)
		}
	}
}

func TestCheckBranchGates(t *testing.T) {
	trunkGates := []Gate{
		{Name: "arch", Rule: "no old engine", Cmd: "scripts/arch.sh", Inputs: []string{"internal/**"}, Blocks: Yes, Plants: []Plant{{Name: "p1", Patch: []byte("diff")}}},
		{Name: "prop", Rule: "lint", Cmd: "scripts/lint.sh", Inputs: []string{"**"}, Blocks: Proposed},
	}

	// Valid: unchanged blocking gate + new proposed gate.
	validBranch := []Gate{
		trunkGates[0],
		trunkGates[1],
		{Name: "new-gate", Rule: "new", Cmd: "scripts/new.sh", Inputs: []string{"**"}, Blocks: Proposed},
	}
	if probs := CheckBranchGates(trunkGates, validBranch); len(probs) != 0 {
		t.Errorf("valid branch had problems: %v", probs)
	}

	// Refused: new gate sets blocks = "yes".
	newBlocking := append(validBranch[:2], Gate{Name: "new-gate", Blocks: Yes})
	if probs := CheckBranchGates(trunkGates, newBlocking); len(probs) != 1 || !strings.Contains(probs[0].Rule, `blocks = "yes"`) {
		t.Errorf("new blocking gate: got %v", probs)
	}

	// Refused: proposed gate promoted to blocks = "yes" on branch.
	promoted := []Gate{trunkGates[0], {Name: "prop", Blocks: Yes}}
	if probs := CheckBranchGates(trunkGates, promoted); len(probs) != 1 || !strings.Contains(probs[0].Rule, `blocks = "yes"`) {
		t.Errorf("promoted gate: got %v", probs)
	}

	// Refused: blocking trunk gate deleted on branch.
	if probs := CheckBranchGates(trunkGates, []Gate{trunkGates[1]}); len(probs) != 1 || !strings.Contains(probs[0].Rule, "deletes blocking trunk gate") {
		t.Errorf("deleted gate: got %v", probs)
	}

	// Refused: blocking trunk gate weakened (cmd changed to true).
	weakened := trunkGates[0]
	weakened.Cmd = "true"
	if probs := CheckBranchGates(trunkGates, []Gate{weakened, trunkGates[1]}); len(probs) != 1 || !strings.Contains(probs[0].Rule, "modifies blocking trunk gate") {
		t.Errorf("weakened gate: got %v", probs)
	}
}
