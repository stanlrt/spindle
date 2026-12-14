// Package model holds the enums and shared value types used across spindle.
package model

import (
	"regexp"
	"strings"
	"time"
)

// TaskID names a task in the plan.
type TaskID string

// Role is the job a subagent or controller step performs.
type Role string

const (
	RoleImplementer      Role = "implementer"
	RoleFixer            Role = "fixer"
	RolePlanReviewer     Role = "plan_reviewer"
	RoleTaskReviewer     Role = "task_reviewer"
	RoleFinalReviewer    Role = "final_reviewer"
	RoleRefactorReviewer Role = "refactor_reviewer"
	RoleUIText           Role = "ui_text"
	RoleUIVision         Role = "ui_vision"
	RolePlanConsultant   Role = "plan_consultant"
	RoleController       Role = "controller"
)

// Valid reports whether r is a known role.
func (r Role) Valid() bool {
	switch r {
	case RoleImplementer, RoleFixer, RolePlanReviewer, RoleTaskReviewer,
		RoleFinalReviewer, RoleRefactorReviewer, RoleUIText, RoleUIVision,
		RolePlanConsultant, RoleController:
		return true
	}
	return false
}

// StepKind says who performs a step.
type StepKind string

const (
	// StepKindAuto is run by the engine inside next.
	StepKindAuto StepKind = "auto"
	// StepKindAgent is dispatched to a subagent, or done by the controller
	// itself when the role is controller.
	StepKindAgent StepKind = "agent"
	// StepKindCommand is run by the controller through spindle run.
	StepKindCommand StepKind = "command"
	// StepKindHuman asks the human.
	StepKindHuman StepKind = "human"
	// StepKindControl stops or chases a job or a late agent.
	StepKindControl StepKind = "control"
	// StepKindFinish ends the run.
	StepKindFinish StepKind = "finish"
)

// Valid reports whether k is a known step kind.
func (k StepKind) Valid() bool {
	switch k {
	case StepKindAuto, StepKindAgent, StepKindCommand, StepKindHuman,
		StepKindControl, StepKindFinish:
		return true
	}
	return false
}

// Status is the result reported back to done.
type Status string

const (
	// Writers.
	StatusDone             Status = "done"
	StatusDoneWithConcerns Status = "done-with-concerns"
	StatusBlockedContext   Status = "blocked-context"
	StatusBlockedReasoning Status = "blocked-reasoning"
	StatusBlockedDesign    Status = "blocked-design"
	StatusNeedsContext     Status = "needs-context"

	// Reviewers and commands.
	StatusPass      Status = "pass"
	StatusPassMinor Status = "pass-minor"
	StatusFail      Status = "fail"

	// Plan review.
	StatusFixed      Status = "fixed"
	StatusNeedsHuman Status = "needs-human"

	// Consultant.
	StatusReplan   Status = "replan"
	StatusGuidance Status = "guidance"

	// Replan step.
	StatusReplanned Status = "replanned"

	// Human and chase.
	StatusAnswered Status = "answered"

	// Control.
	StatusStopped Status = "stopped"

	// Finish.
	StatusMerged    Status = "merged"
	StatusAbandoned Status = "abandoned"
)

// Valid reports whether s is a known status.
func (s Status) Valid() bool {
	switch s {
	case StatusDone, StatusDoneWithConcerns, StatusBlockedContext,
		StatusBlockedReasoning, StatusBlockedDesign, StatusNeedsContext,
		StatusPass, StatusPassMinor, StatusFail,
		StatusFixed, StatusNeedsHuman,
		StatusReplan, StatusGuidance,
		StatusReplanned,
		StatusAnswered,
		StatusStopped,
		StatusMerged, StatusAbandoned:
		return true
	}
	return false
}

// Price is USD per million tokens, shared by config and metrics.
type Price struct {
	Input  float64 `toml:"input" json:"input"`
	Output float64 `toml:"output" json:"output"`
}

// ChangeType is a change type tag. The allowed list is config [commit] types; the constants name the default list.
type ChangeType string

const (
	ChangeFeat     ChangeType = "feat"
	ChangeFix      ChangeType = "fix"
	ChangeRefactor ChangeType = "refactor"
	ChangePerf     ChangeType = "perf"
	ChangeDocs     ChangeType = "docs"
	ChangeTest     ChangeType = "test"
	ChangeChore    ChangeType = "chore"
)

// Valid reports whether c is a well-formed tag name. Membership in the
// configured type list is checked elsewhere.
func (c ChangeType) Valid() bool {
	return ValidTagName(string(c))
}

// wordFragment is one lower-case alphanumeric word, shared by tags and slugs.
const wordFragment = `[a-z0-9]+`

var (
	slugPattern = regexp.MustCompile(`^` + wordFragment + `(-` + wordFragment + `){0,4}$`)
	tagPattern  = regexp.MustCompile(`^[a-z]` + `[a-z0-9]*(-` + wordFragment + `)*$`)
)

// ValidSlug reports whether s is kebab-case with at most five words.
func ValidSlug(s string) bool {
	return slugPattern.MatchString(s)
}

// ValidTagName reports whether s is a kebab-case tag. Unlike a slug, a tag
// starts with a letter and has no cap on the number of words.
func ValidTagName(s string) bool {
	return tagPattern.MatchString(s)
}

// Step is one fully specified ready step: the unit that next prints.
type Step struct {
	ID       string    `json:"id,omitempty"`
	Kind     StepKind  `json:"kind,omitempty"`
	Role     Role      `json:"role,omitempty"`
	Task     TaskID    `json:"task,omitempty"`
	Model    string    `json:"model,omitempty"`
	Effort   string    `json:"effort,omitempty"`
	Advisor  bool      `json:"advisor,omitempty"`
	Resume   string    `json:"resume,omitempty"`
	Template string    `json:"template,omitempty"`
	Brief    string    `json:"brief,omitempty"`
	Report   string    `json:"report,omitempty"`
	Run      string    `json:"run,omitempty"`
	Deadline time.Time `json:"deadline,omitzero"`
	Statuses []Status  `json:"statuses,omitempty"`
	Reason   string    `json:"reason,omitempty"`
	Workers  int       `json:"workers,omitempty"`
	Actions  []string  `json:"actions,omitempty"`
}

// RiskTag names a review-risk category a task can declare.
type RiskTag string

const (
	RiskConcurrency          RiskTag = "concurrency"
	RiskProcessControl       RiskTag = "process-control"
	RiskSecurity             RiskTag = "security"
	RiskParsingSemantics     RiskTag = "parsing-semantics"
	RiskCrossModuleInvariant RiskTag = "cross-module-invariant"
	RiskPlatformSpecific     RiskTag = "platform-specific"
	RiskDataMigration        RiskTag = "data-migration"
)

// RiskTags returns every risk tag, in the order used in error messages.
func RiskTags() []RiskTag {
	return []RiskTag{RiskConcurrency, RiskProcessControl, RiskSecurity,
		RiskParsingSemantics, RiskCrossModuleInvariant, RiskPlatformSpecific, RiskDataMigration}
}

// RiskTagList joins every risk tag with ", " for error messages.
func RiskTagList() string {
	tags := RiskTags()
	parts := make([]string, len(tags))
	for i, t := range tags {
		parts[i] = string(t)
	}
	return strings.Join(parts, ", ")
}

// Valid reports whether t is a known risk tag.
func (t RiskTag) Valid() bool {
	for _, r := range RiskTags() {
		if t == r {
			return true
		}
	}
	return false
}
