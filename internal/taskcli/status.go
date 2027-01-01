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

const emptySpindleStatus = "0 open tasks (Spindle is active via .spindle.toml).\n" +
	"Next: draft tasks with writing-tasks, run `spindle task add <dir>...`, then run `spindle serve`.\n"

// Status returns the `spindle status [<id>]` command for the task graph.
func Status(options func() dispatch.Options) cli.Command {
	return cli.Command{
		Name:    "status",
		Summary: "show the task graph or one task's detail",
		Run: func(ctx context.Context, args []string, stdout, stderr io.Writer) int {
			c := &call{ctx: ctx, options: options(), args: args, stdout: stdout, stderr: stderr}
			if len(args) > 0 && (args[0] == "-h" || args[0] == "--help") {
				c.say("usage: %s", statusUsage)
				return ok
			}
			var pos []string
			switch {
			case len(args) > 0 && args[0] == "--":
				pos = args[1:]
			case len(args) > 0 && strings.HasPrefix(args[0], "-"):
				return c.misused(statusUsage, fmt.Sprintf("unknown flag %q", args[0]))
			default:
				pos = args
			}
			if len(pos) > 1 {
				return c.misused(statusUsage, "status takes at most one task id")
			}
			r, err := c.open()
			if errors.As(err, new(*exec.ExitError)) {
				if len(pos) == 1 {
					return c.refuse(fmt.Sprintf("not in a git repository; cannot look up task %q", pos[0]))
				}
				return ok
			}
			var b dispatch.Board
			if err == nil {
				b, err = r.Board(ctx)
			}
			if err != nil {
				fmt.Fprintf(stderr, "spindle: the tasks cannot be read: %v\n", err)
				return failed
			}
			if !b.Used() {
				if len(pos) == 1 {
					return c.refuse(unknown(b, pos[0]), "spindle status")
				}
				if hasSpindleConfig(r) {
					fmt.Fprint(stdout, emptySpindleStatus)
				}
				return ok
			}
			b.Input.Width = widthOf(stdout)
			if len(pos) == 1 {
				return c.detail(r, b, pos[0])
			}
			if !b.Busy() && len(b.PluginWarnings) == 0 {
				if hasSpindleConfig(r) {
					fmt.Fprint(stdout, emptySpindleStatus)
				}
				return ok
			}
			fmt.Fprint(stdout, taskstatus.Overview(b.Input))
			return ok
		},
	}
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
