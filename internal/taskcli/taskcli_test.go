package taskcli

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/cli"
	"github.com/stanlrt/spindle/internal/dispatch"
	"github.com/stanlrt/spindle/internal/lifecycle"
)

// runHere runs a command in the present folder.
func runHere(t *testing.T, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errs bytes.Buffer
	options := func() dispatch.Options { return dispatch.Options{Now: time.Now, Limits: dispatch.DefaultLimits()} }
	for _, c := range Commands(options) {
		if c.Name == args[0] {
			code := c.Run(context.Background(), args[1:], &out, &errs)
			return code, out.String(), errs.String()
		}
	}
	t.Fatalf("no command %s", args[0])
	return 0, "", ""
}

// words splits a line of the shell, whose only quotes are double.
func words(line string) []string {
	var out []string
	for i, part := range strings.Split(line, `"`) {
		if i%2 == 1 {
			out = append(out, part)
		} else {
			out = append(out, strings.Fields(part)...)
		}
	}
	return out
}

// Every refusal lists commands. Each one must be typed like that.
func TestEveryListedCommandIsUnderstood(t *testing.T) {
	t.Chdir(t.TempDir()) // in no repository, so a command ends after its arguments
	lines := map[string]bool{addUsage: true, finishUsage: true, blockUsage: true, replyUsage: true, approveUsage: true, cancelUsage: true}
	states := []lifecycle.State{lifecycle.Planned, lifecycle.Starting, lifecycle.Building, lifecycle.Checking, lifecycle.Reviewing, lifecycle.MergeReady, lifecycle.Merging, lifecycle.Blocked, lifecycle.Done, lifecycle.Cancelled}
	for _, state := range states {
		for _, by := range []lifecycle.Role{lifecycle.User, lifecycle.Builder} {
			r := lifecycle.Record{Task: "export-csv", State: state, Kept: "a worktree"}
			for _, line := range lifecycle.ValidCommands(r, by, lifecycle.Situation{}) {
				lines[line] = true
			}
		}
	}
	for line := range lines {
		args := words(strings.NewReplacer("[", "", "]", "", "...", "").Replace(line))[1:]
		if args[0] == "status" {
			continue
		}
		code, _, stderr := runHere(t, args...)
		if code != failed || strings.Contains(stderr, "usage:") || !strings.Contains(stderr, "not a git repository") {
			t.Errorf("%s: exit %d, %s", line, code, stderr)
		}
	}
}

func TestWrongUsage(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, tc := range []struct{ line, want, forbid string }{
		{`serve now`, "takes no arguments", ""},
		{`serve --bogus`, "-bogus", "put -- before"},
		{`serve --max-tasks 0`, "1 or more", ""},
		{`serve --max-tasks`, "needs an argument", "put -- before"},
		{`task`, "needs a command", ""},
		{`task bogus a`, "no command task bogus", ""},
		{`task approve`, "the id of one task", ""},
		{`task approve a b`, "the id of one task", ""},
		{`task add`, "needs a folder", ""},
		{`task add a --force`, "-force", "put -- before"},
		{`task reply`, "needs the id", ""},
		{`task reply a use tabs`, "put it in quotes", ""},
		{`task reply a "-1 is wrong"`, "put -- before", ""},
		{`task cancel`, "the id of one task", ""},
		{`task cancel a b`, "the id of one task", ""},
		{`task cancel --bogus`, "-bogus", "put -- before"},
		{`task finish`, "needs a report", ""},
		{`task finish --bogus`, "-bogus", "put -- before"},
		{`task finish --report a b`, "only the report", ""},
		{`task finish --report -- --bogus`, "-bogus", "only the report"},
		{`task block`, "needs a reason", ""},
		{`task block "-bad"`, "put -- before", ""},
		{`task block a b`, "put it in quotes", ""},
	} {
		code, stdout, stderr := runHere(t, words(tc.line)...)
		if code != refused || stdout != "" || !strings.Contains(stderr, tc.want) || !strings.Contains(stderr, "usage: spindle ") {
			t.Errorf("%s: exit %d, %q, %q", tc.line, code, stdout, stderr)
		}
		if tc.forbid != "" && strings.Contains(stderr, tc.forbid) {
			t.Errorf("%s should not contain %q:\n%s", tc.line, tc.forbid, stderr)
		}
	}
	// "--" as the value of --report is NOT the end-of-flags separator, so --help still parses as help.
	if code, stdout, stderr := runHere(t, "task", "finish", "--report", "--", "--help"); code != ok || !strings.HasPrefix(stdout, "usage: spindle task finish") || stderr != "" {
		t.Errorf("finish --report -- --help: exit %d, %q, %q", code, stdout, stderr)
	}
	// "--" after a boolean flag IS the end-of-flags separator, so --help is the reply text.
	if code, _, stderr := runHere(t, "task", "reply", "a", "--fresh", "--", "--help"); code != failed || strings.Contains(stderr, "usage:") {
		t.Errorf("reply a --fresh -- --help: exit %d, %s", code, stderr)
	}
	if code, _, stderr := runHere(t, "task", "reply", "a", "--", "-1 is wrong"); code != failed || strings.Contains(stderr, "usage:") {
		t.Errorf("a text after --: exit %d, %s", code, stderr)
	}
	for _, line := range []string{"serve -h", "task --help", "task add -h", "hook -h"} {
		if code, stdout, stderr := runHere(t, words(line)...); code != ok || !strings.HasPrefix(stdout, "usage: spindle ") || stderr != "" {
			t.Errorf("%s: exit %d, %q, %q", line, code, stdout, stderr)
		}
	}
	// refuse with no valid commands prints no empty "valid now:" block.
	var out, errs bytes.Buffer
	c := &call{stdout: &out, stderr: &errs}
	if code := c.refuse("blocked"); code != refused || errs.String() != "refused: blocked\n" {
		t.Errorf("empty valid refuse: exit %d, %q", code, errs.String())
	}
}

func TestStatusHelpAndLinesClock(t *testing.T) {
	old := cli.Command{Name: "status", Run: func(context.Context, []string, io.Writer, io.Writer) int {
		t.Error("old status should not run on -h/--help")
		return failed
	}}
	cmd := Status(func() dispatch.Options { return dispatch.Options{Now: time.Now} }, old, func() bool { return false })
	for _, flag := range []string{"-h", "--help"} {
		var out, errs bytes.Buffer
		if code := cmd.Run(context.Background(), []string{flag}, &out, &errs); code != ok || errs.String() != "" ||
			!strings.Contains(out.String(), "spindle status [<id>]") || !strings.Contains(out.String(), "--line | --brief") {
			t.Errorf("status %s: exit %d, %q, %q", flag, code, out.String(), errs.String())
		}
	}

	var buf bytes.Buffer
	fixed := time.Date(2026, 12, 30, 9, 8, 7, 0, time.UTC)
	l := &lines{now: func() time.Time { return fixed }}
	l.write(&buf, "hello")
	if got := buf.String(); got != "09:08:07  hello\n" {
		t.Errorf("lines.write with custom clock = %q, want %q", got, "09:08:07  hello\n")
	}
}

func TestTellWritesOneLine(t *testing.T) {
	for _, tc := range []struct {
		h    lifecycle.Happening
		want string
	}{
		{lifecycle.Happening{Task: "a", Event: lifecycle.EventSessionSeen, From: lifecycle.Starting, To: lifecycle.Building}, "a: the session began to work"},
		{lifecycle.Happening{Task: "a", Event: lifecycle.EventBlock, Text: "tabs\nor spaces?", From: lifecycle.Building, To: lifecycle.Blocked},
			"a: the agent asked: tabs or spaces? (waits for you: spindle status a)"},
		{lifecycle.Happening{Task: "a\x1b[31m\u202e", Event: lifecycle.EventBlock, Text: "hi", From: lifecycle.Building, To: lifecycle.Blocked},
			"a: the agent asked: hi (waits for you: spindle status a)"},
		{lifecycle.Happening{Task: "a", Text: "is cleaned up"}, "a: is cleaned up"},
		{lifecycle.Happening{Task: "a", Text: strings.Repeat("é", longest+1)}, "a: " + strings.Repeat("é", longest) + "..."},
	} {
		if got := tell(tc.h); got != tc.want {
			t.Errorf("got %q, want %q", got, tc.want)
		}
	}
}

func TestHookPreToolUseAndExtractCommand(t *testing.T) {
	if got := extractHookCommand([]byte(`{"tool_input":{"command":"spindle task approve a"}}`)); got != "spindle task approve a" {
		t.Errorf("extractHookCommand tool_input = %q", got)
	}
	if got := extractHookCommand([]byte(`{"command":"spindle gate approve x"}`)); got != "spindle gate approve x" {
		t.Errorf("extractHookCommand top-level = %q", got)
	}
	if got := extractHookCommand([]byte(`not json`)); got != "" {
		t.Errorf("extractHookCommand bad json = %q", got)
	}
	// Outside a git repo, `spindle hook pre-tool-use` succeeds cleanly (exit 0).
	t.Chdir(t.TempDir())
	code, _, stderr := runHere(t, "hook", "pre-tool-use")
	if code != ok || stderr != "" {
		t.Errorf("hook pre-tool-use outside repo: exit %d, stderr=%q", code, stderr)
	}
}

func TestTaskApproveGateRefusal(t *testing.T) {
	// Empty gate name after gate/ is refused with usage exit code 2.
	dir := t.TempDir()
	t.Chdir(dir)
	code, _, stderr := runHere(t, "task", "approve", "gate/")
	if code != refused || !strings.Contains(stderr, "cannot be empty") {
		t.Errorf("task approve gate/: exit=%d stderr=%q, want exit 2", code, stderr)
	}
}
