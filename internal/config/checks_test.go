package config

import (
	"strings"
	"testing"
)

func TestTemplateRenderAndCheck(t *testing.T) {
	vars := map[string]string{"type": "feat", "title": "Add x", "slug": "add-x"}
	if got := RenderTemplate("{type}: {title} ({slug})", vars); got != "feat: Add x (add-x)" {
		t.Errorf("RenderTemplate = %q", got)
	}
	if got := (Branch{Name: "{type}/{slug}"}).Render("fix", "a-b"); got != "fix/a-b" {
		t.Errorf("Branch.Render = %q", got)
	}
	allowed := []string{"type", "slug", "title"}
	tests := []struct {
		tmpl string
		want string
	}{
		{"{type}: {title}", ""},
		{"ABC-1 {title}", ""},
		{"{title} {", ""},
		{"", "commit.subject: template is empty"},
		{"{type}: {tittle}", "commit.subject: unknown placeholder {tittle} (allowed: {type}, {slug}, {title})"},
		{"{type}: x", "commit.subject: template needs {title}"},
	}
	for _, tc := range tests {
		err := CheckTemplate("commit.subject", tc.tmpl, allowed, []string{"title"})
		checkErr(t, tc.tmpl, err, tc.want)
	}
}

func TestChecks(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want string
	}{
		{"implementer ladder ok", CheckRoleChoice("implementer", RoleChoice{Tier: "fast", EscalateTo: []string{"advisor", "strong"}}, false), ""},
		{"bad tier", CheckRoleChoice("task_reviewer", RoleChoice{Tier: "opus"}, false), `roles.task_reviewer: tier "opus" is not one of fast, mid, strong`},
		{"empty tier", CheckRoleChoice("task_reviewer", RoleChoice{}, false), `tier ""`},
		{"override fixer ok", CheckRoleChoice("fixer", RoleChoice{EscalateTo: []string{"mid"}}, true), ""},
		{"bad rung", CheckRoleChoice("fixer", RoleChoice{Tier: "mid", EscalateTo: []string{"sonnet"}}, false), `roles.fixer: rung "sonnet" is not a tier or advisor`},
		{"reviewer escalates", CheckRoleChoice("task_reviewer", RoleChoice{Tier: "mid", EscalateTo: []string{"strong"}}, false), "task_reviewer cannot escalate: escalate_to is only for implementer and fixer"},
		{"unknown role", CheckRoleChoice("implementr", RoleChoice{Tier: "mid"}, false), `unknown role "implementr"`},
		{"controller role", CheckRoleChoice("controller", RoleChoice{Tier: "mid"}, false), `unknown role "controller"`},
		{"tiers ok", CheckTiers("h", map[string]TierModel{"fast": {Model: "m"}}), ""},
		{"tiers bad key", CheckTiers("h", map[string]TierModel{"huge": {Model: "m"}}), `harnesses.h.tiers: "huge" is not one of fast, mid, strong`},
		{"tiers empty model", CheckTiers("h", map[string]TierModel{"mid": {}}), "harnesses.h.tiers.mid: model is empty"},
		{"tiers nil", CheckTiers("h", nil), "harnesses.h.tiers: no tier is mapped"},
		{"helper ok", CheckSharedHelper(0, SharedHelper{Helper: "h", Users: []string{"a"}}), ""},
		{"helper path", CheckSharedHelper(1, SharedHelper{Helper: "/usr/bin/h", Users: []string{"a"}}), "processes.shared[1]: helper must be an executable base name"},
		{"helper no users", CheckSharedHelper(2, SharedHelper{Helper: "h"}), "processes.shared[2]: users is empty"},
		{"helper user path", CheckSharedHelper(3, SharedHelper{Helper: "h", Users: []string{"a/b"}}), "processes.shared[3]: users must be an executable base name"},
		{"helper empty user", CheckSharedHelper(3, SharedHelper{Helper: "h", Users: []string{""}}), "processes.shared[3]: users must be an executable base name"},
		{"traits ok", CheckTraits("web", []string{"schema", "docs"}), ""},
		{"traits bad", CheckTraits("web", []string{"ui"}), `classes.web: unknown trait "ui" (allowed: docs, schema)`},
		{"instruction ok", CheckInstructionFile("GEMINI.md"), ""},
		{"instruction path", CheckInstructionFile(".github/x.md"), `review.instruction_files: ".github/x.md" must be a file base name`},
		{"instruction dot", CheckInstructionFile(".."), "must be a file base name"},
		{"instruction backslash", CheckInstructionFile(`a\b`), "must be a file base name"},
		{"instruction empty", CheckInstructionFile(""), "must be a file base name"},
	}
	for _, tc := range tests {
		checkErr(t, tc.name, tc.err, tc.want)
	}
}

// checkErr fails unless err is nil for an empty want, or contains want.
func checkErr(t *testing.T, name string, err error, want string) {
	t.Helper()
	switch {
	case want == "" && err != nil:
		t.Errorf("%s: unexpected error %v", name, err)
	case want != "" && err == nil:
		t.Errorf("%s: want error containing %q, got nil", name, want)
	case want != "" && !strings.Contains(err.Error(), want):
		t.Errorf("%s: error %q does not contain %q", name, err, want)
	}
}
