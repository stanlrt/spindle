package plugin

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"

	"github.com/stanlrt/spindle/internal/task"
)

func TestDecodeStrictJSON(t *testing.T) {
	t.Run("rejects bare null", func(t *testing.T) {
		var dst AffectedResponse
		if err := decodeStrictJSON([]byte("null"), &dst); err == nil {
			t.Fatal("expected error decoding bare null, got nil")
		}
	})

	t.Run("rejects JSON array", func(t *testing.T) {
		var dst AffectedResponse
		if err := decodeStrictJSON([]byte(`["./a"]`), &dst); err == nil {
			t.Fatal("expected error decoding JSON array, got nil")
		}
	})

	t.Run("rejects unknown fields", func(t *testing.T) {
		var dst AffectedResponse
		if err := decodeStrictJSON([]byte(`{"targets":["./a"],"write_store":true}`), &dst); err == nil {
			t.Fatal("expected error on unknown field, got nil")
		}
	})

	t.Run("rejects trailing data", func(t *testing.T) {
		var dst AffectedResponse
		if err := decodeStrictJSON([]byte(`{"full":true} {"extra":1}`), &dst); err == nil {
			t.Fatal("expected error on trailing JSON object, got nil")
		}
	})

	t.Run("accepts valid JSON object", func(t *testing.T) {
		var dst AffectedResponse
		if err := decodeStrictJSON([]byte(`{"targets":["./a"],"full":false}`), &dst); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(dst.Targets) != 1 || dst.Targets[0] != "./a" {
			t.Fatalf("unexpected decoded value: %+v", dst)
		}
	})
}

func sampleValidProposedTask() ProposedTask {
	return ProposedTask{
		ID:      "add-fast-tiers",
		Title:   "Add fast gate tiers",
		Needs:   []string{"base-setup"},
		Touches: []string{"docs/spindle/control.toml", "scripts/**"},
		Spec:    "# Fast tiers\n\nConfigure fast tiers cleanly.\n",
		Accept: []ProposedAccept{
			{
				Rule:        "Scoped checks pass",
				Check:       "$SPINDLE_CHECKS/fast.sh",
				Budget:      "60s",
				Deliverable: true,
			},
			{
				Rule:     "Landing remains authoritative",
				Question: "Where is full verification kept authoritative?",
			},
		},
	}
}

func TestValidateProposedTaskSecurityAndNeeds(t *testing.T) {
	t.Run("valid task renders valid task.toml for internal/task.Parse", func(t *testing.T) {
		pt := sampleValidProposedTask()
		if probs := ValidateProposedTask(pt); len(probs) > 0 {
			t.Fatalf("unexpected problems: %v", probs)
		}
		rendered := pt.RenderTaskTOML()
		_, taskProbs := task.Parse(task.Folder{
			Dir:     "docs/spindle/tasks/" + pt.ID,
			TOML:    []byte(rendered),
			HasSpec: true,
			Spec:    []byte(pt.Spec),
		})
		if len(taskProbs) > 0 {
			t.Fatalf("internal/task.Parse rejected rendered task.toml:\n%s\nproblems: %v", rendered, taskProbs)
		}
	})

	t.Run("rejects whitespace-only secondary judge", func(t *testing.T) {
		pt := sampleValidProposedTask()
		pt.Accept[0].Gate = "   "
		probs := ValidateProposedTask(pt)
		if len(probs) == 0 || !strings.Contains(joinProblems(probs), "accept[0].gate") {
			t.Fatalf("expected accept[0].gate problem, got %v", probs)
		}
	})

	t.Run("rejects control-char secondary judge", func(t *testing.T) {
		pt := sampleValidProposedTask()
		pt.Accept[0].Gate = "\v"
		probs := ValidateProposedTask(pt)
		joined := joinProblems(probs)
		if len(probs) == 0 || !strings.Contains(joined, "U+000B") {
			t.Fatalf("expected U+000B refusal for vertical tab gate, got %v", probs)
		}
	})

	t.Run("rejects reserved, overlong, self, and duplicate needs", func(t *testing.T) {
		pt := sampleValidProposedTask()
		longID := strings.Repeat("a", maxNameLength+1)
		pt.Needs = []string{reservedTaskID, longID, pt.ID, "base-setup", "base-setup"}
		probs := ValidateProposedTask(pt)
		joined := joinProblems(probs)
		for _, want := range []string{"reserved", "at most 60", "cannot depend on itself", "repeats needs[3]"} {
			if !strings.Contains(joined, want) {
				t.Errorf("problems %q missing %q", joined, want)
			}
		}
	})

	t.Run("rejects open question in spec", func(t *testing.T) {
		pt := sampleValidProposedTask()
		pt.Spec = "# Spec\n\n## Open questions\n- Unresolved item?\n"
		probs := ValidateProposedTask(pt)
		if len(probs) == 0 || !strings.Contains(joinProblems(probs), "open question") {
			t.Fatalf("expected open question refusal, got %v", probs)
		}
	})
}

func TestQuoteTOMLBasicString(t *testing.T) {
	// Include characters that strconv.Quote encodes with non-TOML escapes (\a, \v, \x00, \x7f)
	// plus standard TOML escapes and valid Unicode.
	raw := "hello \"world\" \\ \b \t \n \f \r \a \v \x00 \x1b \x7f 日本語"
	quoted := quoteTOMLBasicString(raw)
	if strings.Contains(quoted, `\v`) || strings.Contains(quoted, `\a`) || strings.Contains(quoted, `\x`) {
		t.Fatalf("emitted illegal TOML escape in %s", quoted)
	}
	var doc struct {
		V string `toml:"v"`
	}
	if _, err := toml.Decode("v = "+quoted+"\n", &doc); err != nil {
		t.Fatalf("BurntSushi/toml rejected quoteTOMLBasicString output %s: %v", quoted, err)
	}
	if doc.V != raw {
		t.Fatalf("roundtrip mismatch:\ngot:  %q\nwant: %q", doc.V, raw)
	}
}

func TestValidateEnrichResponseDuplicatesAndRepoRelativePath(t *testing.T) {
	tpl := sampleValidGateTemplate()
	pt := sampleValidProposedTask()
	resp := EnrichResponse{
		GateTemplates: []GateTemplate{tpl, tpl},
		ProposedTasks: []ProposedTask{pt, pt},
		Skills: []SkillRef{
			{Name: "my-skill", Path: "skills/a.md"},
			{Name: "my-skill", Path: "skills/b.md"},
		},
		CISnippets: []CISnippet{
			{
				Name:    "ci",
				Format:  "workflow",
				Path:    "../outside.yml",
				Content: "steps: []",
				Gates:   []string{"   "},
			},
		},
	}
	probs := ValidateEnrichResponse("", resp)
	joined := joinProblems(probs)
	for _, want := range []string{
		"duplicate gate template",
		"duplicate proposed task",
		"duplicate skill",
		"escapes the repository",
		"ci_snippets[0].gates[0]",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("problems %q missing %q", joined, want)
		}
	}
}

func TestCapabilitiesProtocolAndValidation(t *testing.T) {
	t.Run("EnrichRequest marshals capabilities only when non-empty", func(t *testing.T) {
		emptyReq := EnrichRequest{APIVersion: 1, RepoRoot: "/repo", ChangedPaths: []string{"a.txt"}}
		rawEmpty, err := json.Marshal(emptyReq)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(rawEmpty), `"capabilities"`) {
			t.Fatalf("empty capabilities should be omitted: %s", rawEmpty)
		}

		withCaps := EnrichRequest{
			APIVersion:   1,
			RepoRoot:     "/repo",
			ChangedPaths: []string{"a.txt"},
			Capabilities: map[string]string{"browser": "tool-a"},
		}
		rawWith, err := json.Marshal(withCaps)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(rawWith), `"capabilities":{"browser":"tool-a"}`) {
			t.Fatalf("expected marshaled capabilities, got %s", rawWith)
		}
	})

	t.Run("ReviewQuestion capabilities validation", func(t *testing.T) {
		valid := EnrichResponse{
			ReviewQuestions: []ReviewQuestion{
				{
					Question:     "Works in real browser?",
					Inputs:       []string{"**/*.html"},
					Capabilities: []string{"browser", "mobile-sim"},
				},
			},
		}
		if probs := ValidateEnrichResponse("", valid); len(probs) > 0 {
			t.Fatalf("unexpected problems for valid capabilities: %v", probs)
		}

		invalid := EnrichResponse{
			ReviewQuestions: []ReviewQuestion{
				{
					Question: "Broken capability tags?",
					Inputs:   []string{"**/*.html"},
					Capabilities: []string{
						"",
						"Bad_Cap",
						strings.Repeat("x", maxNameLength+1),
						"browser",
						"browser",
						"bad\nline",
					},
				},
			},
		}
		probs := ValidateEnrichResponse("", invalid)
		joined := joinProblems(probs)
		for _, want := range []string{
			"review_questions[0].capabilities[0]",
			"review_questions[0].capabilities[1]",
			"kebab-case",
			"review_questions[0].capabilities[2]",
			"at most 60 characters",
			"review_questions[0].capabilities[4]",
			"duplicate capability",
			"U+000A",
		} {
			if !strings.Contains(joined, want) {
				t.Errorf("problems %q missing %q", joined, want)
			}
		}
	})
}
