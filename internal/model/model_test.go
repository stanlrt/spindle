package model

import (
	"encoding/json"
	"testing"
	"time"
)

func TestValidEnums(t *testing.T) {
	roles := map[Role]bool{
		"implementer": true, "fixer": true, "plan_reviewer": true,
		"task_reviewer": true, "final_reviewer": true, "refactor_reviewer": true,
		"ui_text": true, "ui_vision": true, "plan_consultant": true,
		"controller": true, "": false, "reviewer": false,
	}
	for r, want := range roles {
		if got := r.Valid(); got != want {
			t.Errorf("Role(%q).Valid() = %v, want %v", r, got, want)
		}
	}

	kinds := map[StepKind]bool{
		"auto": true, "agent": true, "command": true,
		"human": true, "control": true, "finish": true,
		"": false, "job": false,
	}
	for k, want := range kinds {
		if got := k.Valid(); got != want {
			t.Errorf("StepKind(%q).Valid() = %v, want %v", k, got, want)
		}
	}

	statuses := map[Status]bool{
		"done": true, "done-with-concerns": true, "blocked-context": true,
		"blocked-reasoning": true, "blocked-design": true, "needs-context": true,
		"pass": true, "pass-minor": true, "fail": true,
		"fixed": true, "needs-human": true,
		"replan": true, "guidance": true,
		"replanned": true, "answered": true, "stopped": true,
		"merged": true, "abandoned": true,
		"": false, "DONE": false, "ok": false,
	}
	for s, want := range statuses {
		if got := s.Valid(); got != want {
			t.Errorf("Status(%q).Valid() = %v, want %v", s, got, want)
		}
	}

	changes := map[ChangeType]bool{
		"feat": true, "fix": true, "refactor": true, "perf": true,
		"docs": true, "test": true, "chore": true,
		"style": false, "": false,
	}
	for c, want := range changes {
		if got := c.Valid(); got != want {
			t.Errorf("ChangeType(%q).Valid() = %v, want %v", c, got, want)
		}
	}
}

func TestValidSlug(t *testing.T) {
	tests := []struct {
		slug string
		want bool
	}{
		{"a", true},
		{"engine-core", true},
		{"one-two-three-four-five", true},
		{"one-two-three-four-five-six", false},
		{"", false},
		{"-lead", false},
		{"trail-", false},
		{"double--dash", false},
		{"Upper", false},
		{"under_score", false},
		{"has space", false},
	}
	for _, tt := range tests {
		if got := ValidSlug(tt.slug); got != tt.want {
			t.Errorf("ValidSlug(%q) = %v, want %v", tt.slug, got, tt.want)
		}
	}
}

func TestStepJSON(t *testing.T) {
	empty, err := json.Marshal(Step{})
	if err != nil {
		t.Fatal(err)
	}
	if string(empty) != "{}" {
		t.Errorf("empty step JSON = %s, want {}", empty)
	}

	full := Step{
		ID:       "task-1/implement",
		Kind:     StepKindAgent,
		Role:     RoleImplementer,
		Task:     "1",
		Model:    "haiku",
		Effort:   "low",
		Advisor:  true,
		Resume:   "abc",
		Template: "implementer.md",
		Brief:    "briefs/x.md",
		Report:   "reports/x.md",
		Run:      "go test",
		Deadline: time.Date(2026, 12, 13, 1, 2, 3, 0, time.UTC),
		Statuses: []Status{StatusDone, StatusBlockedContext},
		Reason:   "why",
	}
	b, err := json.Marshal(full)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"id", "kind", "role", "task", "model", "effort", "advisor",
		"resume", "template", "brief", "report", "run", "deadline", "statuses", "reason"} {
		if _, ok := m[k]; !ok {
			t.Errorf("JSON missing snake_case key %q: %s", k, b)
		}
	}
}

func TestPriceTOMLKeysJSON(t *testing.T) {
	b, err := json.Marshal(Price{Input: 1.5, Output: 7})
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != `{"input":1.5,"output":7}` {
		t.Errorf("Price JSON = %s", b)
	}
}
