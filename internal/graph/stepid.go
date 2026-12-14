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
	// FinalPrefix starts every final step id: "final/".
	FinalPrefix = "final/"
	// JobPrefix starts every job step id: "job-".
	JobPrefix = "job-"
	// ChasePrefix starts every chase step id: "chase/".
	ChasePrefix = "chase/"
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

// FinalFixStep gives "final/fix-<n>".
func FinalFixStep(n int) string {
	return FinalPrefix + "fix-" + strconv.Itoa(n)
}

// FinalCommitStep gives "final/commit-<n>".
func FinalCommitStep(n string) string {
	return FinalPrefix + "commit-" + n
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

// IsFinalReview reports "final/review" or "final/refactor".
func IsFinalReview(id string) bool {
	return id == FinalReviewStep || id == FinalRefactorStep
}

// ChaseTarget gives the <target> of "chase/<target>", and false for any
// other id.
func ChaseTarget(id string) (string, bool) {
	return strings.CutPrefix(id, ChasePrefix)
}

// JobControl splits "job-<id>/stop" or "job-<id>/chase" into the job id
// and the action "stop" or "chase". The action is cut from the end, so a
// job id that holds "/" stays whole. An empty job id gives false.
func JobControl(id string) (jobID, action string, ok bool) {
	rest, found := strings.CutPrefix(id, JobPrefix)
	if !found {
		return "", "", false
	}
	for _, a := range []string{"stop", "chase"} {
		if j, cut := strings.CutSuffix(rest, "/"+a); cut && j != "" {
			return j, a, true
		}
	}
	return "", "", false
}

// FinalFixRound gives n for an id equal to FinalFixStep(n) exactly, so
// "final/fix-02" and "final/fix-+2" give false.
func FinalFixRound(id string) (int, bool) {
	s, found := strings.CutPrefix(id, FinalPrefix+"fix-")
	if !found {
		return 0, false
	}
	n, err := strconv.Atoi(s)
	if err != nil || FinalFixStep(n) != id {
		return 0, false
	}
	return n, true
}
