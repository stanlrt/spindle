package model

import (
	"encoding/json"
	"strings"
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
		"feat": true, "build": true, "style": true, "a-b": true,
		"": false, "Feat": false, "-x": false, "a_b": false,
	}
	for c, want := range changes {
		if got := c.Valid(); got != want {
			t.Errorf("ChangeType(%q).Valid() = %v, want %v", c, got, want)
		}
	}
}

func TestValidTagName(t *testing.T) {
	tests := []struct {
		name string
		want bool
	}{
		{"feat", true},
		{"build", true},
		{"style", true},
		{"a-b", true},
		{"", false},
		{"Feat", false},
		{"-x", false},
		{"a_b", false},
		{"a--b", false},
		{"a-", false},
		{"1a", false},
	}
	for _, tt := range tests {
		if got := ValidTagName(tt.name); got != tt.want {
			t.Errorf("ValidTagName(%q) = %v, want %v", tt.name, got, tt.want)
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

func TestStepWorkersJSON(t *testing.T) {
	zero, err := json.Marshal(Step{})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(zero), "workers") {
		t.Errorf("zero Workers not omitted: %s", zero)
	}

	in := Step{Workers: 3}
	b, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != `{"workers":3}` {
		t.Errorf("Workers JSON = %s, want {\"workers\":3}", b)
	}
	var out Step
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	if out.Workers != 3 {
		t.Errorf("round trip Workers = %d, want 3", out.Workers)
	}
}

func TestRiskTagValid(t *testing.T) {
	for _, tag := range []RiskTag{"concurrency", "process-control", "security",
		"parsing-semantics", "cross-module-invariant", "platform-specific", "data-migration"} {
		if !tag.Valid() {
			t.Errorf("RiskTag(%q).Valid() = false, want true", tag)
		}
	}
	for _, tag := range []RiskTag{"", "perf"} {
		if tag.Valid() {
			t.Errorf("RiskTag(%q).Valid() = true, want false", tag)
		}
	}
}

func TestRiskTagsOrder(t *testing.T) {
	want := []RiskTag{"concurrency", "process-control", "security",
		"parsing-semantics", "cross-module-invariant", "platform-specific", "data-migration"}
	got := RiskTags()
	if len(got) != len(want) {
		t.Fatalf("RiskTags() = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("RiskTags()[%d] = %q, want %q", i, got[i], want[i])
		}
	}
}

func TestStepActionsOmitEmpty(t *testing.T) {
	plain, err := json.Marshal(Step{ID: "task-1/implement"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(plain), `"actions"`) {
		t.Errorf("step without actions marshals an actions key: %s", plain)
	}

	set := Step{ID: "human/fix-waves", Actions: []string{"wave", "stop", "abandon"}}
	b, err := json.Marshal(set)
	if err != nil {
		t.Fatal(err)
	}
	var back Step
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	if strings.Join(back.Actions, ",") != "wave,stop,abandon" {
		t.Errorf("actions round-trip = %v, want [wave stop abandon]", back.Actions)
	}
}
