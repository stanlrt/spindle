package fake

import (
	"strings"
	"time"

	"github.com/stanlrt/spindle/internal/session"
)

// Rule picks what a session does. The newest rule that matches counts. A
// session that no rule matches works until it is stopped.
type Rule struct {
	Dir    string // the session's folder; empty matches every folder
	Prompt string // a part of the prompt or message; empty matches every text
	// Scripts are played one for each turn: a launch or resume that is not
	// refused for the state of the session, a message that a person types, the
	// notice of a background command and the output of a stop hook. An answer to
	// a question begins no turn. The last script repeats.
	Scripts []Script
}

// Script is what a session does in one turn, and how the harness behaves
// meanwhile.
type Script struct {
	// Steps are done in order. The turn ends after the last one.
	Steps []Step
	// Linger is done after the harness reported the end of the session, however
	// it ended.
	Linger []Step

	// NoStop makes Stop wait for an end that does not come.
	NoStop bool
	// Wake makes the end of a command that this script put in the background
	// begin a turn. Its text is Notice of the command.
	Wake bool
	// Busy makes the harness report a session as working after the end of its
	// turn while a background command runs.
	Busy bool
	// HideBackground keeps background commands out of the payload of hooks.
	HideBackground bool
	// HeedStop makes a stop hook that exits with 2 end the script and begin a
	// turn. Its text is the output of the hook.
	HeedStop bool
	// HideID and DropEnv keep the id of the session, and the variables of the
	// launch, from its commands.
	HideID, DropEnv bool

	// The rest counts only for a launch or resume. A test that gives such a
	// script to another turn fails.

	// Preflight, if set, is the reason why Preflight refuses the folder. It
	// knows no prompt, so it reads the next script of the newest rule for the
	// folder that has no Prompt. Play refuses it in a rule with one.
	Preflight string
	// Refuse is the reason why the launch fails.
	Refuse string
	// Setup is the reason why the launch fails with a *session.SetupError.
	Setup string
	// Hang keeps the caller of the launch waiting for ever.
	Hang Hang
	// ListAfter is how long the session stays out of the list.
	ListAfter time.Duration
	// Copy makes a resume go on under a new id. A launch ignores it.
	Copy bool
}

// Notice is the text with which the harness tells a session that a background
// command has ended.
func Notice(args ...string) string {
	return "the background command has ended: " + strings.Join(args, " ")
}

// Hang says where a launch gets stuck.
type Hang string

// The places. In both, the caller gets no answer.
const (
	HangBefore Hang = "before the session exists"
	HangAfter  Hang = "after the session started"
)

// Step is one thing that a session does. A step that fails is logged, and the
// session goes on. Paths are relative to the folder of the session.
type Step struct {
	Do     action
	Path   string   `json:",omitempty"`
	Text   string   `json:",omitempty"`
	Source string   `json:",omitempty"`
	Args   []string `json:",omitempty"`
}

type action string

const (
	doWrite      action = "write"
	doCommit     action = "commit"
	doExec       action = "exec"
	doClaim      action = "claim"
	doHook       action = "hook"
	doChangeID   action = "change-id"
	doBackground action = "background"
	doAwait      action = "await"
	doAsk        action = "ask"
	doHang       action = "hang"
	doEnd        action = "end"
)

// Write writes a file.
func Write(path, text string) Step { return Step{Do: doWrite, Path: path, Text: text} }

// Commit writes a file and commits it. It does nothing when the file is
// already committed with this text.
func Commit(path, text string) Step { return Step{Do: doCommit, Path: path, Text: text} }

// Exec runs a command and waits for it.
func Exec(args ...string) Step { return Step{Do: doExec, Args: args} }

// Claim runs the command that claims the end of the task, again and again
// until it succeeds, as an agent does that is told why it was refused.
func Claim(args ...string) Step { return Step{Do: doClaim, Args: args} }

// Hook runs a hook command with the payload of the event on its standard
// input. A script without this step plays a harness whose hooks are off.
func Hook(event string, args ...string) Step { return Step{Do: doHook, Text: event, Args: args} }

// StartHook runs a session-start hook in the middle of a session, with another
// source than its launch: compact or clear.
func StartHook(source string, args ...string) Step {
	return Step{Do: doHook, Text: session.HookStart, Source: source, Args: args}
}

// ChangeID makes the session go on under a new id, as after a compaction or
// clear. The harness no longer knows the old one.
func ChangeID() Step { return Step{Do: doChangeID} }

// Background starts a command and does not wait for it. It ends with the
// session at the latest. See Wake for what its end does.
func Background(args ...string) Step { return Step{Do: doBackground, Args: args} }

// Await waits until a file exists, so a test can hold the session.
func Await(path string) Step { return Step{Do: doAwait, Path: path} }

// Ask waits for an answer that Type gives.
func Ask(question string) Step { return Step{Do: doAsk, Text: question} }

// HangForever works without a result until the session is stopped.
func HangForever() Step { return Step{Do: doHang} }

// End ends the session.
func End() Step { return Step{Do: doEnd} }
