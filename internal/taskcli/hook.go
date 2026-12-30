package taskcli

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"

	"github.com/stanlrt/spindle/internal/dispatch"
	"github.com/stanlrt/spindle/internal/session"
	"github.com/stanlrt/spindle/internal/taskstatus"
)

// hook runs in every session of the harness, whatever its folder. A harness
// takes the exit code 2 as a refusal, so only the stop hook in a task worktree
// returns it. In a task worktree, session-start returns 3 so hooks/run-hook
// suppresses using-spindle. Every other fault is 1, which stops nobody.
func (c *call) hook() int {
	if len(c.args) == 1 && (c.args[0] == "-h" || c.args[0] == "--help") {
		c.say("usage: %s", hookUsage)
		return ok
	}
	if len(c.args) != 1 || c.args[0] != session.HookStart && c.args[0] != session.HookStop {
		fmt.Fprintf(c.stderr, "spindle: hook %s is not known\nusage: %s\n", strings.Join(c.args, " "), hookUsage)
		return failed
	}
	payload, err := io.ReadAll(os.Stdin)
	if err != nil {
		return c.failHook(err)
	}
	r, err := c.open()
	if errors.As(err, new(*exec.ExitError)) {
		return ok // git says that this is no repository
	}
	if err != nil {
		return c.failHook(err)
	}
	if c.args[0] == session.HookStart {
		text, err := r.SessionStart(c.ctx, payload)
		if errors.Is(err, dispatch.ErrNoTask) {
			text, err = c.greeting(r)
			if err != nil {
				return c.failHook(err)
			}
			fmt.Fprint(c.stdout, text)
			return ok
		}
		if err != nil {
			return c.failHook(err)
		}
		fmt.Fprint(c.stdout, text)
		return inTask
	}
	refusal, err := r.Stop(c.ctx, payload)
	switch {
	case errors.Is(err, dispatch.ErrNoTask):
		return ok
	case err != nil:
		return c.failHook(err)
	case refusal != "":
		fmt.Fprint(c.stderr, refusal)
		return refused
	}
	return ok
}

// greeting tells a session outside the task worktrees what waits while no serve
// runs.
func (c *call) greeting(r *dispatch.Repo) (string, error) {
	b, err := r.Board(c.ctx)
	if err != nil || b.Serving || !b.Busy() {
		return "", err
	}
	return taskstatus.Overview(b.Input), nil
}

func (c *call) failHook(err error) int {
	fmt.Fprintf(c.stderr, "spindle: %v\n", err)
	return failed
}
