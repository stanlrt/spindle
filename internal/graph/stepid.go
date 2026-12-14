package graph

import (
	"strconv"
	"strings"

	"github.com/stanlrt/spindle/internal/model"
)

// Step id prefixes.
const (
	// TaskPrefix starts every task step id: "task-".
	TaskPrefix = "task-"
	// HumanPrefix starts every human step id: "human/".
	HumanPrefix = "human/"
	// HumanParentPrefix starts every parent human step id: "human/parent-".
	HumanParentPrefix = HumanPrefix + "parent-"
	// FinalPrefix starts every final step id: "final/".
	FinalPrefix = "final/"
	// FinalFixPrefix starts every final fix wave id: "final/fix-".
	FinalFixPrefix = FinalPrefix + "fix-"
	// FinalCommitPrefix starts every final commit id: "final/commit-".
	FinalCommitPrefix = FinalPrefix + "commit-"
	// JobPrefix starts every job step id: "job-".
	JobPrefix = "job-"
	// ChasePrefix starts every chase step id: "chase/".
	ChasePrefix = "chase/"
	// ParentPrefix starts every parent task step id: "parent-".
	ParentPrefix = "parent-"
	// GatePrefix starts every gate step id: "gate/".
	GatePrefix = "gate/"
)

// Fixed step ids.
const (
	// FinalReviewStep is "final/review".
	FinalReviewStep = "final/review"
	// FinalRefactorStep is "final/refactor".
	FinalRefactorStep = "final/refactor"
	// HumanStuckStep is "human/stuck".
	HumanStuckStep = "human/stuck"
	// HumanFixWavesStep is "human/fix-waves".
	HumanFixWavesStep = "human/fix-waves"
	// HumanPlanReviewStep is "human/plan-review".
	HumanPlanReviewStep = "human/plan-review"
	// HumanPlanErrorsStep is "human/plan-errors".
	HumanPlanErrorsStep = "human/plan-errors"
)

// TaskStep gives "task-<task>/<kind>".
func TaskStep(task model.TaskID, kind string) string {
	return TaskStepPrefix(task) + kind
}

// TaskStepPrefix gives "task-<task>/".
func TaskStepPrefix(task model.TaskID) string {
	return TaskLabel(task) + "/"
}

// TaskFixStep gives "task-<task>/fix-<round>".
func TaskFixStep(task model.TaskID, round int) string {
	return TaskStep(task, "fix-"+strconv.Itoa(round))
}

// TaskLabel gives "task-<task>".
func TaskLabel(task model.TaskID) string {
	return TaskPrefix + string(task)
}

// TaskReplanID parses a "task-<task>/replan" step id into its task id; ok is
// false for any other id, and for a task id that holds a "/".
func TaskReplanID(id string) (model.TaskID, bool) {
	rest, ok := strings.CutPrefix(id, TaskPrefix)
	name, ok2 := strings.CutSuffix(rest, "/replan")
	if !ok || !ok2 || name == "" || strings.Contains(name, "/") {
		return "", false
	}
	return model.TaskID(name), true
}

// ParentLabel gives "parent-<task>", the id of a parent task's integration
// check and fix steps, and the holder name of its shared files.
func ParentLabel(task model.TaskID) string {
	return ParentPrefix + string(task)
}

// ParentStepPrefix gives "parent-<task>/".
func ParentStepPrefix(task model.TaskID) string {
	return ParentLabel(task) + "/"
}

// ParentStep gives "parent-<task>/<kind>", for kind "check" or "fix-<n>".
func ParentStep(task model.TaskID, kind string) string {
	return ParentStepPrefix(task) + kind
}

// GateStep gives "gate/<name>".
func GateStep(name string) string {
	return GatePrefix + name
}

// HumanStep gives "human/<name>".
func HumanStep(name string) string {
	return HumanPrefix + name
}

// HumanTaskStep gives "human/<kind>-<task>", for kind "consultant",
// "context" or "parent".
func HumanTaskStep(kind string, task model.TaskID) string {
	return HumanPrefix + kind + "-" + string(task)
}

// HumanAutoStep gives "human/auto-<step>".
func HumanAutoStep(step string) string {
	return HumanPrefix + "auto-" + step
}

// HumanJobStep gives "human/job-<step>".
func HumanJobStep(step string) string {
	return HumanPrefix + "job-" + step
}

// FinalFixStep gives "final/fix-<n>" for the suffix n, which is the round
// as written: FinalFixRound is the strict reader of these ids.
func FinalFixStep(n string) string {
	return FinalFixPrefix + n
}

// FinalCommitStep gives "final/commit-<n>" for the suffix n, the round of
// the fix wave the commit closes.
func FinalCommitStep(n string) string {
	return FinalCommitPrefix + n
}

// JobStep gives "job-<id>".
func JobStep(jobID string) string {
	return JobPrefix + jobID
}

// JobStopStep gives "job-<id>/stop".
func JobStopStep(jobID string) string {
	return JobStep(jobID) + "/stop"
}

// JobChaseStep gives "job-<id>/chase".
func JobChaseStep(jobID string) string {
	return JobStep(jobID) + "/chase"
}

// ChaseStep gives "chase/<target>".
func ChaseStep(target string) string {
	return ChasePrefix + target
}

// IsTaskStep reports an id with the "task-" prefix.
func IsTaskStep(id string) bool {
	return strings.HasPrefix(id, TaskPrefix)
}

// IsHumanStep reports an id with the "human/" prefix.
func IsHumanStep(id string) bool {
	return strings.HasPrefix(id, HumanPrefix)
}

// IsFinalFix reports an id with the "final/fix-" prefix. It is loose: an id
// such as "final/fix-02" is a fix wave too, and FinalFixRound rejects it.
func IsFinalFix(id string) bool {
	return strings.HasPrefix(id, FinalFixPrefix)
}

// IsFinalReview reports "final/review" or "final/refactor".
func IsFinalReview(id string) bool {
	return id == FinalReviewStep || id == FinalRefactorStep
}

// IsTaskWriterStep reports a writer step of task: "task-<task>/implement", or a
// "task-<task>/fix-" key. It is a prefix match, so an archived key matches
// too; callers that skip archived keys filter them first.
//
// Two checks stay separate because they match implement exactly, not by
// prefix: engine/record.go (the record's own id) and graph latestWriter. They
// differ from this helper only on a key that starts with "implement" and is
// longer, which no step id takes.
func IsTaskWriterStep(key string, task model.TaskID) bool {
	pre := TaskStepPrefix(task)
	return strings.HasPrefix(key, pre+"implement") || strings.HasPrefix(key, pre+"fix-")
}

// ChaseTarget gives the <target> of "chase/<target>", and false for any
// other id.
func ChaseTarget(id string) (string, bool) {
	return strings.CutPrefix(id, ChasePrefix)
}

// JobControl reads a job's control step, "job-<id>/stop" or
// "job-<id>/chase". It gives the action, "stop" or "chase", and the job id,
// and false for any other id.
//
// The job id is the id with "job-" removed, then "/stop" cut once, then
// "/chase" cut once. Those are the cuts the engine always made, so an id that
// holds "/stop" or "/chase" in the middle gives the same job id.
// An empty job id ("job-/stop") gives ok with an empty job id.
func JobControl(id string) (jobID, action string, ok bool) {
	rest, found := strings.CutPrefix(id, JobPrefix)
	if !found {
		return "", "", false
	}
	switch {
	case strings.HasSuffix(rest, "/stop"):
		action = "stop"
	case strings.HasSuffix(rest, "/chase"):
		action = "chase"
	default:
		return "", "", false
	}
	jobID = strings.TrimSuffix(strings.TrimSuffix(rest, "/stop"), "/chase")
	return jobID, action, true
}

// FinalFixRound gives n for an id equal to FinalFixStep(strconv.Itoa(n))
// exactly, with n at least 1. "final/fix-02", "final/fix-+2", "final/fix-0"
// and "final/fix--1" give false.
func FinalFixRound(id string) (int, bool) {
	s, found := strings.CutPrefix(id, FinalFixPrefix)
	if !found {
		return 0, false
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 1 || strconv.Itoa(n) != s {
		return 0, false
	}
	return n, true
}
