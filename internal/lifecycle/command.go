package lifecycle

import (
	"fmt"
	"slices"
	"strings"
)

// Command is a command about one task.
type Command string

// The commands.
const (
	CommandStatus  Command = "status"
	CommandAdd     Command = "task add"
	CommandFinish  Command = "task finish"
	CommandBlock   Command = "task block"
	CommandReply   Command = "task reply"
	CommandApprove Command = "task approve"
	CommandReopen  Command = "task reopen"
	CommandCancel  Command = "task cancel"
)

// Role tells who may run a command.
type Role string

// The roles. Any session outside the worktree of a task speaks for the user.
const (
	Anyone  Role = "anyone"
	User    Role = "user"
	Builder Role = "builder"
)

// Request is a command as it was typed.
type Request struct {
	Command Command
	// By is Builder inside the worktree of the task, else User. Empty is User.
	By        Role
	Condition string
	Text      string
	Fresh     bool
	Now       bool
}

// Situation is what a command must know about the other tasks.
type Situation struct {
	// NeededBy lists the open tasks that need this one.
	NeededBy []string
	// HasApproved reports whether the task has at least one approved condition
	// on trunk that can be reopened.
	HasApproved bool
}

// usage is one way to run a command. A command has several where its arguments
// depend on the state.
type usage struct {
	command Command
	by      Role
	states  []State
	// args is the rest of the command line. <id> stands for the task.
	args string
	// possible says why the task does not take the command, whatever the
	// arguments. nil: it always does.
	possible func(Record, Situation) string
	// fits says what is wrong with the arguments. nil: nothing can be.
	fits func(Record, Request) string
}

// usages is the one table that checks a command and lists the valid ones.
var usages = []usage{
	{CommandStatus, Anyone, states, "<id>", nil, nil},

	{CommandFinish, Builder, active, "--report <file>", nil, nil},
	{CommandBlock, Builder, active, `"<reason or question>"`, nil, nil},

	{CommandReply, User, at(Starting, Building), `<id> "<text>" [[--fresh] --now]`, nil, func(r Record, q Request) string {
		if q.Fresh && !q.Now && r.Launched {
			return "a session works, so --fresh needs --now"
		}
		return needsText(r, q)
	}},
	{CommandReply, User, at(Checking, Reviewing, MergeReady), `<id> "<text>" [--fresh]`, nil, needsText},
	{CommandReply, User, at(Merging), `<id> "<text>" [--fresh]`, func(r Record, _ Situation) string {
		if r.LandingPart == "" {
			return "reply is not possible now"
		}
		return ""
	}, needsText},
	{CommandReply, User, at(Blocked), `<id> ["<text>"] [--fresh]`, nil, nil},

	{CommandApprove, User, at(MergeReady), "<id>", nil, nil},
	{CommandApprove, User, at(Starting, Building, Checking, Reviewing, Merging, Blocked), "<id>/<name>", func(r Record, _ Situation) string {
		if r.Accepted == "" {
			return "no claim was accepted yet"
		}
		return ""
	}, func(_ Record, q Request) string {
		if blank(q.Condition) {
			return "approve needs a human condition (<id>/<name>) outside merge_ready"
		}
		return ""
	}},

	{CommandReopen, User, at(Planned, Starting, Building, Checking, Reviewing, MergeReady, Blocked, Done), `<id>/<name> "<reason>"`, func(r Record, s Situation) string {
		if !s.HasApproved && len(r.LandedParts) == 0 && len(r.ConditionApprovals) == 0 {
			return "no approved condition to reopen"
		}
		return ""
	}, func(_ Record, q Request) string {
		if blank(q.Condition) {
			return "the condition name (<id>/<name>) is missing"
		}
		if blank(q.Text) {
			return "the reason is missing"
		}
		return ""
	}},

	{CommandAdd, User, at(Planned, Blocked), "<dir>", nil, nil},
	{CommandAdd, User, at(Starting, Building), "[--now] <dir>", nil, nil},
	{CommandAdd, User, at(Checking, Reviewing, MergeReady), "--now <dir>", nil, func(_ Record, q Request) string {
		if !q.Now {
			return "the change discards the finished candidate, so it needs --now"
		}
		return ""
	}},

	{CommandCancel, User, at(Planned, Starting, Building, Checking, Reviewing, MergeReady, Blocked), "<id>", func(_ Record, s Situation) string {
		if len(s.NeededBy) > 0 {
			return "needed by " + strings.Join(s.NeededBy, ", ")
		}
		return ""
	}, nil},
	{CommandCancel, User, at(Done, Cancelled), "<id>", func(r Record, _ Situation) string {
		if r.Kept == "" && !r.owesPerson() {
			return "the task is closed"
		}
		return ""
	}, nil},
}

func needsText(_ Record, q Request) string {
	if blank(q.Text) {
		return "the text is missing"
	}
	return ""
}

// Refusal is a command that the task does not allow now.
type Refusal struct {
	Task  string
	State State
	// Why is the failed guard.
	Why string
	// Valid holds each valid command with its arguments.
	Valid []string
}

func (r *Refusal) Error() string {
	return fmt.Sprintf("refused: %s is %s; %s\nvalid now:\n  %s", r.Task, r.State, r.Why, strings.Join(r.Valid, "\n  "))
}

// Check returns a *Refusal unless the task takes the command now.
func Check(r Record, q Request, s Situation) error {
	why := strings.TrimPrefix(string(q.Command), "task ") + " is not possible now"
	for _, u := range usages {
		if u.command != q.Command || !slices.Contains(u.states, r.State) {
			continue
		}
		if !u.allows(q.By) {
			why = fmt.Sprintf("%s is for the %s only", q.Command, u.by)
			continue
		}
		if why = u.refuses(r, q, s); why == "" {
			return nil
		}
		break
	}
	return &Refusal{Task: r.Task, State: r.State, Why: why, Valid: ValidCommands(r, q.By, s)}
}

func (u usage) refuses(r Record, q Request, s Situation) string {
	if u.possible != nil {
		if why := u.possible(r, s); why != "" {
			return why
		}
	}
	if u.fits != nil {
		return u.fits(r, q)
	}
	return ""
}

func (u usage) allows(by Role) bool {
	if by == "" {
		by = User
	}
	return u.by == Anyone || u.by == by
}

// ValidCommands lists every command that the task takes now, with its
// arguments.
func ValidCommands(r Record, by Role, s Situation) []string {
	var out []string
	for _, u := range usages {
		if !u.allows(by) || !slices.Contains(u.states, r.State) || u.possible != nil && u.possible(r, s) != "" {
			continue
		}
		out = append(out, "spindle "+string(u.command)+" "+strings.ReplaceAll(u.args, "<id>", r.Task))
	}
	return out
}
