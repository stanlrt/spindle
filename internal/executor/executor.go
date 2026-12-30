// Package executor is the choice of how an agent builds a task. An executor
// turns a task into the launch of one session, and says when that session may
// claim to be finished.
package executor

import (
	"github.com/stanlrt/spindle/internal/session"
	"github.com/stanlrt/spindle/internal/task"
)

// Executor builds tasks in one way.
type Executor interface {
	// Prepare returns the launch of a fresh session, or an error that refuses
	// the dispatch.
	Prepare(Assignment) (session.Launch, error)
	// MayFinish says why a finish claim is not valid yet, or nil.
	MayFinish(Assignment) error
}

// Assignment is one attempt at a task.
type Assignment struct {
	Task task.Task
	// TaskDir is the folder of the task, relative to the worktree.
	TaskDir  string
	Worktree string // absolute path
	Branch   string
	Trunk    string // the name under which the worktree knows trunk
	Base     string // the commit of trunk that the branch started from
	Attempt  int
	Inputs   []Input
	// Messages are the texts for the agent that this attempt must deliver.
	Messages []string
}

// Input is what a finished task or approved part offers to the ones that need it.
type Input struct {
	Task      string
	Interface string   // from the report of its builder
	Files     []string // approved part files on trunk
}
