package agentskills_test

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/plugin"
)

func TestAgentSkillsPluginDiscoverMatchAndEnrich(t *testing.T) {
	plugins, problems, err := plugin.Discover(".")
	if err != nil {
		t.Fatalf("Discover(.) error: %v", err)
	}
	if len(problems) > 0 {
		t.Fatalf("Discover(.) problems: %v", problems)
	}
	if len(plugins) != 1 {
		t.Fatalf("got %d plugins, want 1", len(plugins))
	}

	p := plugins[0]
	if p.Manifest.Name != "agent-skills" {
		t.Fatalf("Manifest.Name = %q, want %q", p.Manifest.Name, "agent-skills")
	}
	if p.Manifest.Version != "0.1.0" {
		t.Fatalf("Manifest.Version = %q, want %q", p.Manifest.Version, "0.1.0")
	}
	if p.Manifest.APIVersion != plugin.CurrentAPIVersion {
		t.Fatalf("Manifest.APIVersion = %d, want %d", p.Manifest.APIVersion, plugin.CurrentAPIVersion)
	}
	if len(p.Manifest.Requires) != 0 {
		t.Fatalf("Manifest.Requires = %v, want empty", p.Manifest.Requires)
	}

	// Stage filtering on declared skills.
	stageExpect := map[plugin.WorkflowStage][]string{
		plugin.StageBrainstorming: {"skill-authoring"},
		plugin.StagePlanning:      nil,
		plugin.StageBuilding:      {"skill-authoring"},
		plugin.StageReviewing:     {"skill-review"},
	}
	for stage, want := range stageExpect {
		var got []string
		for _, sk := range p.Manifest.SkillsForStage(stage) {
			got = append(got, sk.Name)
		}
		if !slices.Equal(got, want) {
			t.Errorf("SkillsForStage(%s) = %v, want %v", stage, got, want)
		}
	}

	// Positive glob matches.
	for _, path := range []string{
		"skills/setup-spindle/SKILL.md",
		"nested/dir/SKILL.md",
		".agents/skills/brainstorming/SKILL.md",
		".claude/skills/helper/SKILL.md",
	} {
		if !p.MatchesPath(path) {
			t.Errorf("MatchesPath(%q) = false, want true", path)
		}
	}

	// Negative glob matches.
	for _, path := range []string{
		"README.md",
		"cmd/spindle/cmd_init.go",
		"apps/cli/src/index.ts",
		"web/components/Dialog.tsx",
	} {
		if p.MatchesPath(path) {
			t.Errorf("MatchesPath(%q) = true, want false", path)
		}
	}

	// Enrich execution on matching skill path.
	runner := plugin.Runner{}
	res, err := runner.Enrich(context.Background(), plugins, plugin.EnrichRequest{
		RepoRoot:     t.TempDir(),
		ChangedPaths: []string{"skills/setup-spindle/SKILL.md"},
	})
	if err != nil {
		t.Fatalf("Enrich error: %v", err)
	}
	if len(res.Warnings) > 0 {
		t.Fatalf("Enrich warnings: %v", res.Warnings)
	}
	if !slices.Equal(res.Invoked, []string{"agent-skills"}) {
		t.Fatalf("Invoked = %v, want [agent-skills]", res.Invoked)
	}
	if len(res.SpecSections) < 2 {
		t.Fatalf("SpecSections count = %d, want >= 2", len(res.SpecSections))
	}
	if len(res.ReviewQuestions) < 3 {
		t.Fatalf("ReviewQuestions count = %d, want >= 3", len(res.ReviewQuestions))
	}

	var skillNames []string
	for _, sk := range res.Skills {
		skillNames = append(skillNames, sk.Skill.Name)
	}
	for _, want := range []string{"skill-authoring", "skill-review"} {
		if !slices.Contains(skillNames, want) {
			t.Errorf("Enrich skills %v missing %q", skillNames, want)
		}
	}

	var allText strings.Builder
	for _, sec := range res.SpecSections {
		allText.WriteString(strings.ToLower(sec.Section.Heading))
		allText.WriteByte(' ')
		allText.WriteString(strings.ToLower(sec.Section.Body))
		allText.WriteByte(' ')
	}
	for _, q := range res.ReviewQuestions {
		allText.WriteString(strings.ToLower(q.Question.Question))
		allText.WriteByte(' ')
	}
	for _, topic := range []string{"progressive disclosure", "use when", "single source", "parity", "negative control", "pros/cons"} {
		if !strings.Contains(allText.String(), topic) {
			t.Errorf("Enrich output missing expected topic %q", topic)
		}
	}

	// Non-matching path does not invoke agent-skills.
	nonMatch, err := runner.Enrich(context.Background(), plugins, plugin.EnrichRequest{
		RepoRoot:     t.TempDir(),
		ChangedPaths: []string{"cmd/spindle/cmd_init.go"},
	})
	if err != nil {
		t.Fatalf("Enrich(non-match) error: %v", err)
	}
	if len(nonMatch.Invoked) != 0 {
		t.Fatalf("Invoked on non-matching path = %v, want empty", nonMatch.Invoked)
	}
}

var agentSkillsPrivacyPatterns = []*regexp.Regexp{
	regexp.MustCompile(`/(?:home|Users)/[A-Za-z0-9_-]+`),
	regexp.MustCompile(`(?i)[A-Z]:\\Users\\[A-Za-z0-9_-]+`),
	regexp.MustCompile(`git@[^:\s]+:[^\s/]+/[^\s]+`),
	regexp.MustCompile(`[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}`),
	regexp.MustCompile(`https?://(?:github\.com|gitlab\.com|bitbucket\.org)/[^\s/]+/[^\s]+`),
}

func scanAgentSkillsPrivacy(content string) []string {
	var hits []string
	for _, re := range agentSkillsPrivacyPatterns {
		if m := re.FindString(content); m != "" {
			hits = append(hits, m)
		}
	}
	return hits
}

func TestAgentSkillsPluginTreePrivacyHygiene(t *testing.T) {
	// Negative controls: prove the scanner catches planted personal paths and private repo refs.
	for _, planted := range []string{
		"see " + "/home" + "/alice/private-repo",
		"see " + "/Users" + "/bob/work",
		"see " + `C:\Users` + `\carol\repo`,
		"clone " + "git@github.com:" + "private-org/secret-repo.git",
		"visit " + "https://github.com/" + "private-org/secret-repo",
	} {
		if hits := scanAgentSkillsPrivacy(planted); len(hits) == 0 {
			t.Fatalf("negative control failed to match planted privacy leak %q", planted)
		}
	}

	var scanned int
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		scanned++
		if hits := scanAgentSkillsPrivacy(string(data)); len(hits) > 0 {
			t.Errorf("%s contains forbidden personal path or repo reference: %v", path, hits)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("WalkDir(.) error: %v", err)
	}
	if scanned < 4 {
		t.Fatalf("scanned %d plugin files, want >= 4 (plugin.toml, bin/enrich, skills/*.md)", scanned)
	}
}
