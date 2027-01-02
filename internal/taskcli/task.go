package taskcli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/stanlrt/spindle/internal/dispatch"
	"github.com/stanlrt/spindle/internal/lifecycle"
	"github.com/stanlrt/spindle/internal/task"
	"github.com/stanlrt/spindle/internal/trunk"
)

func (c *call) task() int {
	usage := strings.Join([]string{addUsage, priorityUsage, replyUsage, approveUsage, reopenUsage, cancelUsage, finishUsage, blockUsage}, "\n       ")
	if len(c.args) == 0 {
		return c.misused(usage, "task needs a command")
	}
	name, args := c.args[0], c.args[1:]
	switch name {
	case "add":
		return c.add(args)
	case "priority":
		return c.priority(args)
	case "reply":
		return c.reply(args)
	case "approve":
		return c.approve(args)
	case "reopen":
		return c.reopen(args)
	case "cancel":
		return c.cancel(args)
	case "finish":
		return c.finish(args)
	case "block":
		return c.block(args)
	case "-h", "--help", "help":
		c.say("usage: %s", usage)
		return ok
	}
	return c.misused(usage, fmt.Sprintf("there is no command task %s", name))
}

func (c *call) add(args []string) int {
	flags := newFlags()
	check := flags.Bool("check", false, "")
	now := flags.Bool("now", false, "")
	allowSerial := flags.Bool("allow-serial", false, "")
	allowOpen := flags.Bool("allow-open", false, "")
	dirs, code, done := c.parse(addUsage, flags, args, false)
	if done {
		return code
	}
	if len(dirs) == 0 {
		return c.misused(addUsage, "task add needs a folder")
	}
	r, err := c.open()
	if err != nil {
		return c.fail(err)
	}
	leakNotice, code, blocked := c.checkLeakLint(r, dirs)
	if blocked {
		return code
	}
	added, err := r.Add(c.ctx, dispatch.AddRequest{Dirs: dirs, Check: *check, Now: *now, AllowSerial: *allowSerial, AllowOpen: *allowOpen})
	if err != nil && added.Commit == "" {
		return c.fail(err, addUsage, statusUsage)
	}
	if leakNotice != "" {
		fmt.Fprintln(c.stderr, leakNotice)
	}
	for _, w := range added.Warnings {
		c.say("warning: %s", w)
	}
	var names []string
	for _, dir := range dirs {
		if full, err := filepath.Abs(dir); err == nil {
			names = append(names, filepath.Base(full))
		}
	}
	ids := strings.Join(names, ", ")
	if *check {
		c.say("valid, and nothing was written: %s", ids)
	} else {
		c.say("on trunk since commit %.12s: %s", added.Commit, ids)
	}
	for _, id := range names {
		for _, o := range added.Collisions[id] {
			c.say("%s will not run beside %s: %s", id, o.ID, o.Why)
		}
	}
	if err != nil { // the tasks are on trunk all the same
		fmt.Fprintf(c.stderr, "spindle: the collisions are unknown: %v\n", err)
		return failed
	}
	if !*check {
		c.sayServe(r)
	}
	return ok
}

func (c *call) priority(args []string) int {
	rest, code, done := c.parse(priorityUsage, newFlags(), args, false)
	if done {
		return code
	}
	if len(rest) != 2 {
		return c.misused(priorityUsage, "task priority needs <id> and <normal|high|urgent>")
	}
	id := rest[0]
	prio, err := task.ParsePriority(rest[1])
	if err != nil {
		return c.misused(priorityUsage, err.Error())
	}
	r, err := c.open()
	if err != nil {
		return c.fail(err)
	}
	commit, changed, err := r.SetPriority(c.ctx, id, prio)
	if err != nil {
		return c.failTask(r, id, err)
	}
	label := string(prio)
	if label == "" {
		label = "normal"
	}
	if !changed {
		c.say("%s already has priority %s", id, label)
		return ok
	}
	c.say("set priority of %s to %s (commit %.12s)", id, label, commit)
	return ok
}

// sayServe tells the user when nothing will happen by itself.
func (c *call) sayServe(r *dispatch.Repo) {
	if serving, err := r.Serving(); err == nil && !serving {
		c.say("spindle serve is not running, so nothing starts yet")
	}
}

func (c *call) reply(args []string) int {
	var reply lifecycle.Reply
	flags := newFlags()
	flags.BoolVar(&reply.Fresh, "fresh", false, "")
	flags.BoolVar(&reply.Now, "now", false, "")
	rest, code, done := c.parse(replyUsage, flags, args, true)
	switch {
	case done:
		return code
	case len(rest) == 0:
		return c.misused(replyUsage, "task reply needs the id of a task")
	case len(rest) > 2:
		return c.misused(replyUsage, "task reply takes one text; put it in quotes")
	case len(rest) == 2:
		reply.Text = rest[1]
	}
	id := rest[0]
	r, err := c.open()
	if err != nil {
		return c.fail(err)
	}
	res, err := r.Reply(c.ctx, id, reply)
	if err = c.warned(err); err != nil {
		return c.failTask(r, id, err)
	}
	switch rec := res.Record; {
	case rec.State == lifecycle.MergeReady:
		c.say("%s is published again as it is", id)
	case rec.Launched:
		c.say("%s goes on, and its agent gets the text when it finishes or asks; --now would stop it and tell it at once", id)
	case strings.TrimSpace(reply.Text) == "":
		c.say("%s goes on", id)
	default:
		c.say("%s goes on, and its agent gets the text first", id)
	}
	if res.SetAside != "" {
		c.say("its old record is kept in %s; delete the file when you do not need it", res.SetAside)
	}
	c.sayServe(r)
	return ok
}

func (c *call) approve(args []string) int {
	rest, code, done := c.parse(approveUsage, newFlags(), args, false)
	if done {
		return code
	}
	if len(rest) != 1 {
		return c.misused(approveUsage, "task approve needs the id of one task or gate/<name>")
	}
	id := rest[0]
	if gateName, isGate := strings.CutPrefix(id, "gate/"); isGate && strings.TrimSpace(gateName) == "" {
		return c.misused(approveUsage, "gate name cannot be empty after gate/")
	}
	r, err := c.open()
	if err != nil {
		return c.fail(err)
	}
	if gateName, isGate := strings.CutPrefix(id, "gate/"); isGate {
		res, gerr := r.GateApprove(c.ctx, gateName)
		if gerr != nil {
			return c.fail(gerr, statusUsage)
		}
		c.say("approved gate %s as blocking (commit %.12s)", res.Gate.Name, res.Commit)
		return ok
	}
	res, err := r.Approve(c.ctx, id)
	if err = c.warned(err); err != nil {
		taskID, _, _ := task.SplitID(id)
		return c.failTask(r, taskID, err)
	}
	if _, condName, isCond := task.SplitID(id); isCond {
		if ap, ok := res.Record.ConditionApprovals[condName]; ok && ap.ReviewKey != "" {
			c.say("approved %s (content key %.12s)", id, ap.ReviewKey)
		} else {
			c.say("approved %s", id)
		}
	} else if res.Record.Approval.ReviewKey != "" {
		c.say("approved %s (review key %.12s)", id, res.Record.Approval.ReviewKey)
	} else {
		c.say("approved %s", id)
	}
	c.sayServe(r)
	return ok
}

func (c *call) reopen(args []string) int {
	rest, code, done := c.parse(reopenUsage, newFlags(), args, true)
	switch {
	case done:
		return code
	case len(rest) == 0:
		return c.misused(reopenUsage, "task reopen needs <id>/<name> and a reason")
	case len(rest) == 1:
		return c.misused(reopenUsage, "task reopen needs a reason in quotes")
	case len(rest) > 2:
		return c.misused(reopenUsage, "task reopen takes <id>/<name> and one reason; put the reason in quotes")
	}
	taskID, condName, isCond := task.SplitID(rest[0])
	if !isCond || strings.TrimSpace(taskID) == "" || strings.TrimSpace(condName) == "" || strings.Contains(condName, "/") {
		return c.misused(reopenUsage, "task reopen needs a condition as <id>/<name>")
	}
	reason := rest[1]
	if strings.TrimSpace(reason) == "" {
		return c.misused(reopenUsage, "task reopen needs a non-empty reason")
	}
	r, err := c.open()
	if err != nil {
		return c.fail(err)
	}
	res, err := r.Reopen(c.ctx, taskID, condName, reason)
	if err = c.warned(err); err != nil {
		return c.failTask(r, taskID, err)
	}
	if res.WasClosed {
		c.say("reopened %s/%s and restored %s on trunk (commit %.12s)", taskID, condName, taskID, res.Commit)
	} else {
		c.say("reopened %s/%s (commit %.12s)", taskID, condName, res.Commit)
	}
	if len(res.NotifiedRunning) > 0 {
		c.say("notified running dependents: %s", strings.Join(res.NotifiedRunning, ", "))
	}
	if len(res.QueuedRechecks) > 0 {
		c.say("queued recheck upkeep for closed dependents: %s", strings.Join(res.QueuedRechecks, ", "))
	}
	c.sayServe(r)
	return ok
}

func (c *call) cancel(args []string) int {
	rest, code, done := c.parse(cancelUsage, newFlags(), args, false)
	if done {
		return code
	}
	if len(rest) != 1 {
		return c.misused(cancelUsage, "task cancel needs the id of one task")
	}
	id := rest[0]
	r, err := c.open()
	if err != nil {
		return c.fail(err)
	}
	outcome, err := r.Cancel(c.ctx, id)
	if err := c.warned(err); err != nil {
		return c.failTask(r, id, err)
	}
	switch outcome {
	case dispatch.AlreadyDoneOnTrunk:
		c.say("%s is already done on trunk; spindle serve cleans up what is left of it", id)
		c.sayServe(r)
	case dispatch.CleanupQueued:
		c.say("%s is already closed; spindle serve tries the cleanup again, but keeps work that is not on trunk", id)
		c.sayServe(r)
	case dispatch.RecordDropped:
		c.say("%s is already closed; its late reply was dropped and its record was removed", id)
	case dispatch.CancelledOnTrunk:
		c.say("%s is cancelled; spindle serve removes what is left of it, but keeps work that is not on trunk", id)
		c.sayServe(r)
	}
	return ok
}

// failTask is fail for a command about a task that may not exist.
func (c *call) failTask(r *dispatch.Repo, id string, err error) int {
	var no *lifecycle.Refusal
	missing := errors.Is(err, trunk.ErrNotOpen) || errors.As(err, &no) && no.Task == id && no.State == lifecycle.Planned
	if errors.Is(err, lifecycle.ErrNoID) {
		return c.refuse(err.Error(), statusUsage)
	}
	if missing {
		if b, boardErr := r.Board(c.ctx); boardErr == nil && !b.Knows(id) {
			if _, _, closed := b.Closing(id); closed {
				return c.refuse(unknown(b, id), statusUsage)
			}
			return c.refuse(unknown(b, id), statusUsage, addUsage)
		}
	}
	return c.fail(err, statusUsage)
}

// unknown says why a task is not open.
func unknown(b dispatch.Board, id string) string {
	if closing, problem, closed := b.Closing(id); closed {
		if problem != nil {
			return problem.Error()
		}
		return fmt.Sprintf("%s was closed as %s on %s", id, closing.Outcome, closing.Date.Format("2006-01-02"))
	}
	return fmt.Sprintf("there is no task %q on trunk, as far as this repository has fetched it", id)
}

func (c *call) finish(args []string) int {
	flags := newFlags()
	report := flags.String("report", "", "")
	rest, code, done := c.parse(finishUsage, flags, args, false)
	switch {
	case done:
		return code
	case len(rest) > 0:
		return c.misused(finishUsage, "task finish takes only the report")
	case *report == "":
		return c.misused(finishUsage, "task finish needs a report")
	}
	r, err := c.open()
	if err == nil {
		err = r.Finish(c.ctx, os.Getenv, *report)
	}
	if err != nil {
		return c.failBuilder(err)
	}
	c.say("noted; end your turn now. spindle serve continues from here")
	return ok
}

func (c *call) block(args []string) int {
	rest, code, done := c.parse(blockUsage, newFlags(), args, true)
	switch {
	case done:
		return code
	case len(rest) == 0:
		return c.misused(blockUsage, "task block needs a reason or a question")
	case len(rest) > 1:
		return c.misused(blockUsage, "task block takes one text; put it in quotes")
	}
	r, err := c.open()
	if err == nil {
		err = r.Block(c.ctx, os.Getenv, rest[0])
	}
	if err != nil {
		return c.failBuilder(err)
	}
	c.say("noted; end your turn now. A person reads this and answers")
	return ok
}

func (c *call) failBuilder(err error) int {
	if errors.Is(err, dispatch.ErrNoTask) {
		return c.refuse(err.Error()+", and only the session that builds a task may finish or block it", statusUsage, addUsage, replyUsage, cancelUsage)
	}
	return c.fail(err, finishUsage, blockUsage)
}
