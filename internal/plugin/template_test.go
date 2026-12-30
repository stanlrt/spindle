package plugin

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/gate"
	"github.com/stanlrt/spindle/internal/trunk"
)

func sampleValidGateTemplate() GateTemplate {
	return GateTemplate{
		Name: "format-check",
		GateTOML: `
rule = "Source files are formatted"
source = "plugin template"
owner = "maintainer"
cmd = "scripts/format-check.sh"
inputs = ["src/**"]
versions = "tool --version"
budget = "30s"
when = "edit"
blocks = "proposed"
`,
		Plants: []PlantFile{
			{
				Name: "bad-format",
				Files: []PlantFolderFile{
					{
						Path: "run",
						Data: "#!/bin/sh\necho bad >> src/a.txt\n",
						Exec: true,
					},
				},
			},
		},
	}
}

func TestValidateGateTemplate(t *testing.T) {
	t.Run("valid template also parses with internal/gate.Parse", func(t *testing.T) {
		tpl := sampleValidGateTemplate()
		if problems := ValidateGateTemplate(tpl); len(problems) > 0 {
			t.Fatalf("unexpected problems: %v", problems)
		}
		folder := gate.Folder{
			Name: tpl.Name,
			Files: []trunk.File{
				{Path: gate.Dir + "/" + tpl.Name + "/gate.toml", Data: []byte(tpl.GateTOML)},
				{Path: gate.Dir + "/" + tpl.Name + "/plants/bad-format/run", Data: []byte(tpl.Plants[0].Files[0].Data), Exec: true},
			},
		}
		if _, gProblems := gate.Parse(folder); len(gProblems) > 0 {
			t.Fatalf("gate.Parse rejected valid plugin template: %v", gProblems)
		}
	})

	t.Run("refuses blocks = yes", func(t *testing.T) {
		tpl := sampleValidGateTemplate()
		tpl.GateTOML = strings.ReplaceAll(tpl.GateTOML, `blocks = "proposed"`, `blocks = "yes"`)
		problems := ValidateGateTemplate(tpl)
		if len(problems) == 0 || !strings.Contains(joinProblems(problems), `cannot set blocks = "yes"`) {
			t.Fatalf("expected blocks = yes refusal, got %v", problems)
		}
	})

	t.Run("refuses missing plants", func(t *testing.T) {
		tpl := sampleValidGateTemplate()
		tpl.Plants = nil
		problems := ValidateGateTemplate(tpl)
		if len(problems) == 0 || !strings.Contains(joinProblems(problems), "no plant") {
			t.Fatalf("expected missing plants refusal, got %v", problems)
		}
	})

	t.Run("refuses non-executable plant run file", func(t *testing.T) {
		tpl := sampleValidGateTemplate()
		tpl.Plants[0].Files[0].Exec = false
		problems := ValidateGateTemplate(tpl)
		if len(problems) == 0 || !strings.Contains(joinProblems(problems), `no executable "run"`) {
			t.Fatalf("expected non-executable run refusal, got %v", problems)
		}
	})

	t.Run("refuses blocks = no", func(t *testing.T) {
		tpl := sampleValidGateTemplate()
		tpl.GateTOML = strings.ReplaceAll(tpl.GateTOML, `blocks = "proposed"`, `blocks = "no"`)
		problems := ValidateGateTemplate(tpl)
		if len(problems) == 0 || !strings.Contains(joinProblems(problems), `must use blocks = "proposed"`) {
			t.Fatalf("expected blocks = no refusal, got %v", problems)
		}
	})

	t.Run("accepts omitted blocks and patch plant", func(t *testing.T) {
		tpl := sampleValidGateTemplate()
		tpl.GateTOML = strings.ReplaceAll(tpl.GateTOML, "blocks = \"proposed\"\n", "")
		tpl.Plants = []PlantFile{{Name: "p1", Patch: "--- a/src/a.txt\n+++ b/src/a.txt\n@@ -1 +1 @@\n-ok\n+bad\n"}}
		if problems := ValidateGateTemplate(tpl); len(problems) > 0 {
			t.Fatalf("unexpected problems: %v", problems)
		}
	})

	t.Run("refuses wrong-case blocks and laterKeys", func(t *testing.T) {
		tpl := sampleValidGateTemplate()
		tpl.GateTOML += "Blocks = \"yes\"\nremote = \"ci/check\"\n"
		problems := ValidateGateTemplate(tpl)
		joined := joinProblems(problems)
		if !strings.Contains(joined, "Blocks") || !strings.Contains(joined, "remote") {
			t.Fatalf("expected wrong-case Blocks and laterKey remote refusals, got %v", problems)
		}
	})

	t.Run("refuses unsafe local plant paths, duplicates, collisions, and blank patch with files", func(t *testing.T) {
		for _, badPath := range []string{".", "sub/", "./run", "a/../b", "a//b"} {
			tpl := sampleValidGateTemplate()
			tpl.Plants[0].Files = append(tpl.Plants[0].Files, PlantFolderFile{Path: badPath, Data: "x"})
			if probs := ValidateGateTemplate(tpl); len(probs) == 0 {
				t.Errorf("expected refusal for unsafe plant path %q, got none", badPath)
			}
		}

		// Duplicate "run" entry
		tplDup := sampleValidGateTemplate()
		tplDup.Plants[0].Files = append(tplDup.Plants[0].Files, PlantFolderFile{Path: "run", Data: "", Exec: false})
		if probs := ValidateGateTemplate(tplDup); len(probs) == 0 || !strings.Contains(joinProblems(probs), "duplicates") {
			t.Fatalf("expected duplicate plant file refusal, got %v", probs)
		}

		// File vs directory collision ("a" and "a/b")
		tplCollide := sampleValidGateTemplate()
		tplCollide.Plants[0].Files = append(tplCollide.Plants[0].Files,
			PlantFolderFile{Path: "a", Data: "file"},
			PlantFolderFile{Path: "a/b", Data: "nested"},
		)
		if probs := ValidateGateTemplate(tplCollide); len(probs) == 0 || !strings.Contains(joinProblems(probs), "collides") {
			t.Fatalf("expected file/dir collision refusal, got %v", probs)
		}

		// Whitespace-only Patch alongside Files
		tplPatch := sampleValidGateTemplate()
		tplPatch.Plants[0].Patch = "   "
		if probs := ValidateGateTemplate(tplPatch); len(probs) == 0 || !strings.Contains(joinProblems(probs), "both patch and files") {
			t.Fatalf("expected whitespace patch + files refusal, got %v", probs)
		}
	})

	t.Run("refuses plant path traversal", func(t *testing.T) {
		tpl := sampleValidGateTemplate()
		tpl.Plants[0].Files = append(tpl.Plants[0].Files, PlantFolderFile{
			Path: "../escape",
			Data: "oops",
		})
		problems := ValidateGateTemplate(tpl)
		if len(problems) == 0 || !strings.Contains(joinProblems(problems), "escapes the plant folder") {
			t.Fatalf("expected path traversal refusal, got %v", problems)
		}
	})
}

func TestVerifyAndFilterTemplates(t *testing.T) {
	ctx := context.Background()
	good := sampleValidGateTemplate()
	unproven := sampleValidGateTemplate()
	unproven.Name = "unproven-check"

	// Nil prover must refuse.
	if err := VerifyTemplate(ctx, good, nil); !errors.Is(err, ErrUnprovenTemplate) {
		t.Fatalf("VerifyTemplate(nil) = %v, want ErrUnprovenTemplate", err)
	}

	// Prover returning context.Canceled must wrap both ErrUnprovenTemplate and context.Canceled.
	canceledProver := TemplateProverFunc(func(context.Context, GateTemplate) (ProofResult, error) {
		return ProofResult{}, context.Canceled
	})
	if err := VerifyTemplate(ctx, good, canceledProver); !errors.Is(err, ErrUnprovenTemplate) || !errors.Is(err, context.Canceled) {
		t.Fatalf("VerifyTemplate(canceled) = %v, want ErrUnprovenTemplate + context.Canceled", err)
	}

	// ProofResult with Proven: true but non-empty Faults or Unknown must be refused.
	faultyTrue := TemplateProverFunc(func(context.Context, GateTemplate) (ProofResult, error) {
		return ProofResult{Proven: true, Unknown: []string{"signal killed check"}}, nil
	})
	if err := VerifyTemplate(ctx, good, faultyTrue); !errors.Is(err, ErrUnprovenTemplate) {
		t.Fatalf("VerifyTemplate(Proven=true with Unknown) = %v, want ErrUnprovenTemplate", err)
	}

	prover := TemplateProverFunc(func(_ context.Context, tpl GateTemplate) (ProofResult, error) {
		if tpl.Name == "format-check" {
			return ProofResult{Proven: true}, nil
		}
		return ProofResult{
			Proven: false,
			Faults: []string{"plant did not make gate fail"},
		}, nil
	})

	if err := VerifyTemplate(ctx, good, prover); err != nil {
		t.Fatalf("VerifyTemplate(good) unexpected error: %v", err)
	}
	if err := VerifyTemplate(ctx, unproven, prover); !errors.Is(err, ErrUnprovenTemplate) {
		t.Fatalf("VerifyTemplate(unproven) = %v, want ErrUnprovenTemplate", err)
	}

	verified, rejected := FilterVerifiedTemplates(ctx, []GateTemplate{good, unproven}, prover)
	if len(verified) != 1 || verified[0].Name != "format-check" {
		t.Fatalf("verified = %+v, want [format-check]", verified)
	}
	if len(rejected) != 1 || rejected[0].Template.Name != "unproven-check" || !strings.Contains(rejected[0].Reason, "plant did not make gate fail") {
		t.Fatalf("rejected = %+v, want [unproven-check with fault]", rejected)
	}
}
