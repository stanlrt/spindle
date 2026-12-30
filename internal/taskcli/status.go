package taskcli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"

	"github.com/stanlrt/spindle/internal/cli"
	"github.com/stanlrt/spindle/internal/dispatch"
	"github.com/stanlrt/spindle/internal/taskstatus"
)

// Status puts the task graph before the digest of old, which is `spindle
// status` of the old engine. Any flag, and any call in a repository without
// tasks, goes to old as it is. A closed task can still be asked for by its id.
// running reports whether old has an active run to show.
func Status(options func() dispatch.Options, old cli.Command, running func() bool) cli.Command {
	run := old.Run
	old.Summary = "the tasks and the active run; <id> shows one task, --line and --brief only the run"
	old.Run = func(ctx context.Context, args []string, stdout, stderr io.Writer) int {
		c := &call{ctx: ctx, options: options(), args: args, stdout: stdout, stderr: stderr}
		if len(args) > 0 && (args[0] == "-h" || args[0] == "--help") {
			c.say("usage: %s\n       %s", statusUsage, statusOldUsage)
			return ok
		}
		var pos []string
		switch {
		case len(args) > 0 && args[0] == "--":
			pos = args[1:]
		case len(args) > 0 && strings.HasPrefix(args[0], "-"):
			return run(ctx, args, stdout, stderr)
		default:
			pos = args
		}
		r, err := c.open()
		if errors.As(err, new(*exec.ExitError)) {
			return run(ctx, args, stdout, stderr) // git says that this is no repository
		}
		var b dispatch.Board
		if err == nil {
			b, err = r.Board(ctx)
		}
		if err != nil {
			fmt.Fprintf(stderr, "spindle: the tasks cannot be read: %v\n", err)
			if len(pos) == 0 {
				run(ctx, nil, stdout, stderr)
			}
			return failed
		}
		if !b.Used() {
			return run(ctx, args, stdout, stderr)
		}
		if len(pos) > 1 {
			return c.misused(statusUsage, "status takes at most one task id")
		}
		b.Input.Width = widthOf(stdout)
		if len(pos) == 1 {
			return c.detail(r, b, pos[0])
		}
		if !b.Busy() && len(b.PluginWarnings) == 0 {
			return run(ctx, nil, stdout, stderr)
		}
		fmt.Fprint(stdout, taskstatus.Overview(b.Input))
		if !running() {
			return ok
		}
		fmt.Fprintln(stdout)
		return run(ctx, nil, stdout, stderr)
	}
	return old
}

func (c *call) detail(r *dispatch.Repo, b dispatch.Board, id string) int {
	happened, _, err := r.Store().History(0)
	if err != nil {
		return c.fail(err)
	}
	var events []taskstatus.Event
	for _, h := range happened {
		if h.Task == id {
			events = append(events, taskstatus.Event{At: h.At, Event: h.Event, Text: h.Text})
		}
	}
	if text, known := taskstatus.Detail(b.Input, id, events); known {
		fmt.Fprint(c.stdout, text)
		return ok
	}
	if closing, problem, closed := b.Closing(id); closed {
		fmt.Fprint(c.stdout, taskstatus.Closed(b.Input.Width, id, closing, problem))
		return ok
	}
	return c.refuse(unknown(b, id), "spindle status")
}
