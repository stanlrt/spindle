package plugin

import (
	"strings"
	"testing"
)

func TestParseManifest(t *testing.T) {
	validMinimal := `
name = "sample-plugin"
version = "1.2.3"
api_version = 1
description = "Sample declarative plugin"
matches = ["**/*.txt"]
`
	validFull := `
name = "alpha-1"
version = "0.1.0-beta.1+build.42"
api_version = 1
description = "Full plugin with all commands"
matches = ["src/**", "config.toml"]
requires = ["browser", "mobile-sim"]

[commands]
enrich = "bin/enrich"
affected = "bin/affected"
propose_fast_tiers = "bin/propose-fast-tiers"
`

	cases := []struct {
		name        string
		folderName  string
		toml        string
		wantErrSubs []string
	}{
		{
			name:       "valid minimal",
			folderName: "sample-plugin",
			toml:       validMinimal,
		},
		{
			name:       "valid full",
			folderName: "alpha-1",
			toml:       validFull,
		},
		{
			name:        "syntax error",
			toml:        `name = "unterminated`,
			wantErrSubs: []string{"syntax"},
		},
		{
			name: "unknown top-level key",
			toml: validMinimal + `extra = "nope"` + "\n",
			wantErrSubs: []string{
				"extra",
				"not a known key",
			},
		},
		{
			name: "wrong case key refused",
			toml: `
Name = "sample-plugin"
name = "sample-plugin"
version = "1.0.0"
api_version = 1
description = "desc"
matches = ["**"]
`,
			wantErrSubs: []string{"Name", "not a known key"},
		},
		{
			name: "unknown command key",
			toml: validMinimal + `
[commands]
land = "bin/land"
`,
			wantErrSubs: []string{"commands.land", "not a known key"},
		},
		{
			name: "invalid kebab name",
			toml: `
name = "Bad_Name"
version = "1.0.0"
api_version = 1
description = "desc"
matches = ["**"]
`,
			wantErrSubs: []string{"name", "kebab-case"},
		},
		{
			name:       "folder name mismatch",
			folderName: "other-folder",
			toml:       validMinimal,
			wantErrSubs: []string{
				"does not match folder name",
			},
		},
		{
			name: "invalid semver",
			toml: `
name = "sample"
version = "v1.0"
api_version = 1
description = "desc"
matches = ["**"]
`,
			wantErrSubs: []string{"version", "semver"},
		},
		{
			name: "malformed semver prerelease leading zero",
			toml: `
name = "sample"
version = "1.0.0-01"
api_version = 1
description = "desc"
matches = ["**"]
`,
			wantErrSubs: []string{"version", "semver"},
		},
		{
			name: "malformed semver empty build identifier",
			toml: `
name = "sample"
version = "1.0.0+."
api_version = 1
description = "desc"
matches = ["**"]
`,
			wantErrSubs: []string{"version", "semver"},
		},
		{
			name: "overlong name exceeds 60 characters",
			toml: `
name = "` + strings.Repeat("a", 61) + `"
version = "1.0.0"
api_version = 1
description = "desc"
matches = ["**"]
`,
			wantErrSubs: []string{"name", "at most 60 characters"},
		},
		{
			name: "mistyped name does not suppress missing version and description",
			toml: `
name = 123
api_version = 1
matches = ["**"]
`,
			wantErrSubs: []string{"name", "not a string", "version", "description"},
		},
		{
			name: "api_version overflow value refused",
			toml: `
name = "sample"
version = "1.0.0"
api_version = 4294967297
description = "desc"
matches = ["**"]
`,
			wantErrSubs: []string{"api_version", "not supported"},
		},
		{
			name: "unsupported api_version",
			toml: `
name = "sample"
version = "1.0.0"
api_version = 2
description = "desc"
matches = ["**"]
`,
			wantErrSubs: []string{"api_version", "not supported"},
		},
		{
			name: "api_version wrong type",
			toml: `
name = "sample"
version = "1.0.0"
api_version = "1"
description = "desc"
matches = ["**"]
`,
			wantErrSubs: []string{"api_version", "not an integer"},
		},
		{
			name: "control character in description",
			toml: `
name = "sample"
version = "1.0.0"
api_version = 1
description = "line1\nline2"
matches = ["**"]
`,
			wantErrSubs: []string{"description", "U+000A"},
		},
		{
			name: "empty matches",
			toml: `
name = "sample"
version = "1.0.0"
api_version = 1
description = "desc"
matches = []
`,
			wantErrSubs: []string{"matches", "empty"},
		},
		{
			name: "bad glob leaving repo",
			toml: `
name = "sample"
version = "1.0.0"
api_version = 1
description = "desc"
matches = ["../outside/**"]
`,
			wantErrSubs: []string{"matches", "leaves the repository"},
		},
		{
			name: "bad glob with brace alternatives",
			toml: `
name = "sample"
version = "1.0.0"
api_version = 1
description = "desc"
matches = ["**/*.{a,b}"]
`,
			wantErrSubs: []string{"matches", "braces"},
		},
		{
			name: "bad glob with dot slash",
			toml: `
name = "sample"
version = "1.0.0"
api_version = 1
description = "desc"
matches = ["./src/**"]
`,
			wantErrSubs: []string{"matches", "matches nothing"},
		},
		{
			name: "command path traversal",
			toml: validMinimal + `
[commands]
enrich = "../escape.sh"
`,
			wantErrSubs: []string{"commands.enrich", "escapes"},
		},
		{
			name: "command absolute path",
			toml: validMinimal + `
[commands]
affected = "/usr/bin/env"
`,
			wantErrSubs: []string{"commands.affected", "must be relative"},
		},
		{
			name: "command backslash path",
			toml: validMinimal + `
[commands]
enrich = 'bin\enrich.sh'
`,
			wantErrSubs: []string{"commands.enrich", "backslash"},
		},
		{
			name: "command control character",
			toml: validMinimal + `
[commands]
enrich = "bin/enrich\u001b"
`,
			wantErrSubs: []string{"commands.enrich", "U+001B"},
		},
		{
			name: "command unclean relative path",
			toml: validMinimal + `
[commands]
enrich = "./bin/enrich"
`,
			wantErrSubs: []string{"commands.enrich", "not a clean relative path"},
		},
		{
			name:       "valid empty requires",
			folderName: "sample-plugin",
			toml:       validMinimal + "requires = []\n",
		},
		{
			name:        "requires wrong type",
			toml:        validMinimal + "requires = \"browser\"\n",
			wantErrSubs: []string{"requires", "not a list of strings"},
		},
		{
			name:        "requires empty entry",
			toml:        validMinimal + "requires = [\"  \"]\n",
			wantErrSubs: []string{"requires", "empty capability"},
		},
		{
			name:        "requires invalid kebab-case",
			toml:        validMinimal + "requires = [\"Web_Browser\"]\n",
			wantErrSubs: []string{"requires", "kebab-case"},
		},
		{
			name:        "requires overlong entry",
			toml:        validMinimal + "requires = [\"" + strings.Repeat("a", 61) + "\"]\n",
			wantErrSubs: []string{"requires", "at most 60 characters"},
		},
		{
			name:        "requires duplicate entry",
			toml:        validMinimal + "requires = [\"browser\", \"browser\"]\n",
			wantErrSubs: []string{"requires", "duplicate capability"},
		},
		{
			name:        "requires control character",
			toml:        validMinimal + "requires = [\"browser\\n\"]\n",
			wantErrSubs: []string{"requires", "U+000A"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m, problems := ParseManifestForFolder(tc.folderName, "plugin.toml", []byte(tc.toml))
			if len(tc.wantErrSubs) == 0 {
				if len(problems) > 0 {
					t.Fatalf("unexpected problems: %v", problems)
				}
				if m.Name == "" || m.APIVersion != CurrentAPIVersion {
					t.Fatalf("unexpected parsed manifest: %+v", m)
				}
				return
			}
			if len(problems) == 0 {
				t.Fatalf("expected problems containing %v, got none", tc.wantErrSubs)
			}
			joined := joinProblems(problems)
			for _, sub := range tc.wantErrSubs {
				if !strings.Contains(joined, sub) {
					t.Errorf("problems %q missing substring %q", joined, sub)
				}
			}
		})
	}
}

func TestParseCommandsPreservesLineNumbers(t *testing.T) {
	raw := "name = \"sample\"\nversion = \"1.0.0\"\napi_version = 1\ndescription = \"desc\"\nmatches = [\"**\"]\n\n[commands]\nunknown_cmd = \"bin/x\"\nenrich = 42\n"
	_, probs := ParseManifest("plugin.toml", []byte(raw))
	if len(probs) < 2 {
		t.Fatalf("expected at least 2 problems, got %v", probs)
	}
	foundUnknownLine := false
	foundMistypedLine := false
	for _, p := range probs {
		if p.Key == "commands.unknown_cmd" && p.Line == 8 {
			foundUnknownLine = true
		}
		if p.Key == "commands.enrich" && p.Line == 9 {
			foundMistypedLine = true
		}
	}
	if !foundUnknownLine || !foundMistypedLine {
		t.Fatalf("expected line 8 and line 9 on [commands] problems, got %+v", probs)
	}
}

func TestParseManifestDeclaredSkills(t *testing.T) {
	base := `
name = "sample-plugin"
version = "1.0.0"
api_version = 1
description = "Plugin with declared skills"
matches = ["**/*.tsx"]
`
	t.Run("valid skills and SkillsForStage filtering", func(t *testing.T) {
		raw := base + `
[[skills]]
name = "ui-brainstorming"
path = "skills/ui-brainstorming.md"
description = "Mockups during brainstorming"
when = ["brainstorming"]

[[skills]]
name = "userflow-spec"
path = "skills/userflow-spec.md"
description = "Userflows across design and review"
when = ["brainstorming", "planning", "reviewing"]

[[skills]]
name = "build-helper"
path = "skills/build-helper.md"
description = "Build guidance"
when = ["building"]

[[skills]]
name = "ux-review"
path = "skills/ux-review.md"
description = "Review checklist"
when = ["reviewing"]
`
		m, probs := ParseManifestForFolder("sample-plugin", "plugin.toml", []byte(raw))
		if len(probs) > 0 {
			t.Fatalf("unexpected problems: %v", probs)
		}
		if len(m.Skills) != 4 {
			t.Fatalf("got %d skills, want 4", len(m.Skills))
		}
		bp := m.SkillsForStage(StageBrainstorming, StagePlanning)
		if len(bp) != 2 || bp[0].Name != "ui-brainstorming" || bp[1].Name != "userflow-spec" {
			t.Fatalf("SkillsForStage(brainstorming, planning) = %+v, want [ui-brainstorming, userflow-spec]", bp)
		}
		bld := m.SkillsForStage(StageBuilding)
		if len(bld) != 1 || bld[0].Name != "build-helper" {
			t.Fatalf("SkillsForStage(building) = %+v, want [build-helper]", bld)
		}
		rev := m.SkillsForStage(StageReviewing)
		if len(rev) != 2 || rev[0].Name != "userflow-spec" || rev[1].Name != "ux-review" {
			t.Fatalf("SkillsForStage(reviewing) = %+v, want [userflow-spec, ux-review]", rev)
		}
		if none := m.SkillsForStage(); len(none) != 0 {
			t.Fatalf("SkillsForStage() = %+v, want empty", none)
		}
	})

	cases := []struct {
		name        string
		extra       string
		wantErrSubs []string
	}{
		{
			name:        "invalid workflow stage",
			extra:       "[[skills]]\nname = \"a\"\npath = \"skills/a.md\"\ndescription = \"A\"\nwhen = [\"deploying\"]\n",
			wantErrSubs: []string{"skills[0].when", "not a valid workflow stage"},
		},
		{
			name:        "empty when list",
			extra:       "[[skills]]\nname = \"a\"\npath = \"skills/a.md\"\ndescription = \"A\"\nwhen = []\n",
			wantErrSubs: []string{"skills[0].when", "empty"},
		},
		{
			name:        "missing when list",
			extra:       "[[skills]]\nname = \"a\"\npath = \"skills/a.md\"\ndescription = \"A\"\n",
			wantErrSubs: []string{"skills[0].when", "missing"},
		},
		{
			name:        "duplicate stage in when",
			extra:       "[[skills]]\nname = \"a\"\npath = \"skills/a.md\"\ndescription = \"A\"\nwhen = [\"brainstorming\", \"brainstorming\"]\n",
			wantErrSubs: []string{"skills[0].when", "duplicate workflow stage"},
		},
		{
			name: "duplicate skill name",
			extra: `
[[skills]]
name = "dup-skill"
path = "skills/a.md"
description = "First"
when = ["brainstorming"]

[[skills]]
name = "dup-skill"
path = "skills/b.md"
description = "Second"
when = ["reviewing"]
`,
			wantErrSubs: []string{"skills[1].name", "duplicate skill"},
		},
		{
			name:        "unknown key inside skill table",
			extra:       "[[skills]]\nname = \"a\"\npath = \"skills/a.md\"\ndescription = \"A\"\nwhen = [\"planning\"]\nextra = true\n",
			wantErrSubs: []string{"skills[0].extra", "not a known key"},
		},
		{
			name:        "invalid skill kebab name",
			extra:       "[[skills]]\nname = \"Bad_Skill\"\npath = \"skills/a.md\"\ndescription = \"A\"\nwhen = [\"planning\"]\n",
			wantErrSubs: []string{"skills[0].name", "kebab-case"},
		},
		{
			name:        "path traversal refused",
			extra:       "[[skills]]\nname = \"a\"\npath = \"../outside.md\"\ndescription = \"A\"\nwhen = [\"planning\"]\n",
			wantErrSubs: []string{"skills[0].path", "escapes"},
		},
		{
			name:        "absolute path refused",
			extra:       "[[skills]]\nname = \"a\"\npath = \"/etc/passwd\"\ndescription = \"A\"\nwhen = [\"planning\"]\n",
			wantErrSubs: []string{"skills[0].path", "must be relative"},
		},
		{
			name:        "backslash path refused",
			extra:       "[[skills]]\nname = \"a\"\npath = 'skills\\a.md'\ndescription = \"A\"\nwhen = [\"planning\"]\n",
			wantErrSubs: []string{"skills[0].path", "backslash"},
		},
		{
			name:        "missing path refused",
			extra:       "[[skills]]\nname = \"a\"\ndescription = \"A\"\nwhen = [\"planning\"]\n",
			wantErrSubs: []string{"skills[0].path", "is missing"},
		},
		{
			name:        "blank description refused",
			extra:       "[[skills]]\nname = \"a\"\npath = \"skills/a.md\"\ndescription = \"   \"\nwhen = [\"planning\"]\n",
			wantErrSubs: []string{"skills[0].description", "missing"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, probs := ParseManifestForFolder("sample-plugin", "plugin.toml", []byte(base+tc.extra))
			if len(probs) == 0 {
				t.Fatalf("expected problems containing %v, got none", tc.wantErrSubs)
			}
			joined := joinProblems(probs)
			for _, sub := range tc.wantErrSubs {
				if !strings.Contains(joined, sub) {
					t.Errorf("problems %q missing substring %q", joined, sub)
				}
			}
		})
	}

	t.Run("empty path reports single empty problem without contradictory missing", func(t *testing.T) {
		raw := base + "[[skills]]\nname = \"a\"\npath = \"\"\ndescription = \"A\"\nwhen = [\"planning\"]\n"
		_, probs := ParseManifestForFolder("sample-plugin", "plugin.toml", []byte(raw))
		if len(probs) != 1 {
			t.Fatalf("expected exactly 1 problem for empty path, got %d: %v", len(probs), probs)
		}
		msg := probs[0].Error()
		if !strings.Contains(msg, "skills[0].path") || !strings.Contains(msg, "is empty") || strings.Contains(msg, "is missing") {
			t.Errorf("unexpected empty path problem: %q", msg)
		}
	})
}
