package taskcli

import (
	"encoding/json"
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
	if len(c.args) != 1 || (c.args[0] != session.HookStart && c.args[0] != session.HookStop && c.args[0] != session.HookPreToolUse) {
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
	switch c.args[0] {
	case session.HookStart:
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
	case session.HookPreToolUse:
		cmd := extractHookCommand(payload)
		refusal, err := r.PreToolUse(c.ctx, os.Getenv, cmd, payload)
		switch {
		case errors.Is(err, dispatch.ErrNoTask):
			return ok
		case err != nil:
			return c.failHook(err)
		case refusal != "":
			fmt.Fprintln(c.stderr, refusal)
			return refused
		}
		return ok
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

// extractHookCommand pulls tool_input.command or top-level command from a
// PreToolUse JSON payload when present.
func extractHookCommand(payload []byte) string {
	var doc struct {
		Command   string `json:"command"`
		ToolInput struct {
			Command string `json:"command"`
		} `json:"tool_input"`
	}
	if err := json.Unmarshal(payload, &doc); err != nil {
		return ""
	}
	if doc.ToolInput.Command != "" {
		return doc.ToolInput.Command
	}
	return doc.Command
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
