// Package taskcli holds the commands of the task graph: serve, task, hook, and
// the graph in status. It reads the arguments, calls internal/dispatch and
// turns the answer into text and an exit code: 0 for success, 1 for a failure,
// 2 for wrong usage or a refusal.
package taskcli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"

	"github.com/stanlrt/spindle/internal/cli"
	"github.com/stanlrt/spindle/internal/dispatch"
	"github.com/stanlrt/spindle/internal/gate"
	"github.com/stanlrt/spindle/internal/lifecycle"
	"github.com/stanlrt/spindle/internal/trunk"
)

// CommandOption configures optional host integrations for taskcli commands
// without importing harness-specific packages into core.
type CommandOption func(*commandConfig)

type commandConfig struct {
	disableLegacyPlugins    func(repoRoot string) ([]string, error)
	disableAgyLegacyPlugins func() ([]string, error)
	activeRun               func(dir string) bool
}

// WithDisableLegacyPlugins wires the repo-local legacy-plugin disabler invoked
// on Claude Code SessionStart inside Spindle-configured repositories.
func WithDisableLegacyPlugins(fn func(repoRoot string) ([]string, error)) CommandOption {
	return func(cfg *commandConfig) {
		cfg.disableLegacyPlugins = fn
	}
}

// WithDisableAgyLegacyPlugins wires the agy legacy-plugin disabler invoked on
// agy SessionStart inside Spindle-configured repositories.
func WithDisableAgyLegacyPlugins(fn func() ([]string, error)) CommandOption {
	return func(cfg *commandConfig) {
		cfg.disableAgyLegacyPlugins = fn
	}
}

// WithActiveRun wires a callback reporting whether a legacy/quick Spindle run
// is active for dir (including process-owner bindings across worktrees).
func WithActiveRun(fn func(dir string) bool) CommandOption {
	return func(cfg *commandConfig) {
		cfg.activeRun = fn
	}
}

// Commands returns serve, task and hook. options is asked again for each call.
func Commands(options func() dispatch.Options, opts ...CommandOption) []cli.Command {
	var cfg commandConfig
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	bind := func(run func(*call) int) func(context.Context, []string, io.Writer, io.Writer) int {
		return func(ctx context.Context, args []string, stdout, stderr io.Writer) int {
			return run(&call{
				ctx:                     ctx,
				options:                 options(),
				args:                    args,
				stdout:                  stdout,
				stderr:                  stderr,
				disableLegacyPlugins:    cfg.disableLegacyPlugins,
				disableAgyLegacyPlugins: cfg.disableAgyLegacyPlugins,
				activeRun:               cfg.activeRun,
			})
		}
	}
	return []cli.Command{
		{Name: "serve", Summary: "run the tasks of this repository until Ctrl-C", Run: bind((*call).serve)},
		{Name: "task", Summary: "add, answer, approve, reopen, cancel, finish or block a task", Run: bind((*call).task)},
		{Name: "hook", Summary: "called by the hooks of a harness", Hidden: true, Run: bind((*call).hook)},
	}
}

// The exit codes.
const (
	ok      = 0
	failed  = 1
	refused = 2
	inTask  = 3
)

// call is one command at work.
type call struct {
	ctx                     context.Context
	options                 dispatch.Options
	args                    []string
	stdin                   io.Reader
	stdout, stderr          io.Writer
	disableLegacyPlugins    func(repoRoot string) ([]string, error)
	disableAgyLegacyPlugins func() ([]string, error)
	activeRun               func(dir string) bool
}

func (c *call) say(format string, args ...any) { fmt.Fprintf(c.stdout, format+"\n", args...) }

// open finds the repository around the present folder.
func (c *call) open() (*dispatch.Repo, error) {
	return c.openAt(".")
}

// openAt finds the repository around dir.
func (c *call) openAt(dir string) (*dispatch.Repo, error) {
	if c.options.Log == nil {
		c.options.Log = func(line string) { fmt.Fprintln(c.stderr, "spindle: "+line) }
	}
	if strings.TrimSpace(dir) == "" {
		dir = "."
	}
	return dispatch.Open(c.ctx, dir, c.options)
}

// The usage of each command.
const (
	serveUsage     = "spindle serve [--once] [--max-tasks N]"
	addUsage       = "spindle task add [--check] [--now] <dir>..."
	finishUsage    = "spindle task finish --report <file>"
	blockUsage     = `spindle task block "<reason or question>"`
	replyUsage     = `spindle task reply <id> ["<text>"] [--fresh] [--now]`
	approveUsage   = "spindle task approve <id>[/<name>]"
	reopenUsage    = `spindle task reopen <id>/<name> "<reason>"`
	cancelUsage    = "spindle task cancel <id>"
	hookUsage      = "spindle hook [--format auto|claude|agy|codex] session-start|stop|pre-tool-use|post-tool-use|user-prompt-submit"
	statusUsage    = "spindle status [<id>]"
	statusOldUsage = "spindle status [--line | --brief] [--since RFC3339] [--color=auto|always|never]"
)

// parse reads the flags, which may stand before, between and after the other
// arguments. After --, everything is an argument. done tells that the usage was
// wrong or asked for, and code is then the exit code.
func (c *call) parse(usage string, flags *flag.FlagSet, args []string, freeText bool) (rest []string, code int, done bool) {
	flags.SetOutput(io.Discard)
	for {
		err := flags.Parse(args)
		if errors.Is(err, flag.ErrHelp) {
			c.say("usage: %s", usage)
			return nil, ok, true
		}
		if err != nil {
			why := err.Error()
			if freeText {
				why += "; put -- before a text that begins with a dash"
			}
			return nil, c.misused(usage, why), true
		}
		left := flags.Args()
		if n := len(args) - len(left); endedAtDash(flags, args[:n]) {
			return append(rest, left...), ok, false
		}
		if len(left) == 0 {
			return rest, ok, false
		}
		rest, args = append(rest, left[0]), left[1:]
	}
}

// endedAtDash reports whether the last consumed token was the `--` end-of-flags
// separator rather than the value of a preceding non-boolean flag.
func endedAtDash(flags *flag.FlagSet, consumed []string) bool {
	if len(consumed) == 0 || consumed[len(consumed)-1] != "--" {
		return false
	}
	for i := 0; i < len(consumed); i++ {
		a := consumed[i]
		if a == "--" {
			return i == len(consumed)-1
		}
		if takesValue(flags, a) {
			i++
		}
	}
	return false
}

func takesValue(flags *flag.FlagSet, arg string) bool {
	if !strings.HasPrefix(arg, "-") || arg == "-" || strings.Contains(arg, "=") {
		return false
	}
	name := strings.TrimPrefix(strings.TrimPrefix(arg, "-"), "-")
	f := flags.Lookup(name)
	if f == nil {
		return false
	}
	bf, ok := f.Value.(interface{ IsBoolFlag() bool })
	return !ok || !bf.IsBoolFlag()
}

func newFlags() *flag.FlagSet { return flag.NewFlagSet("", flag.ContinueOnError) }

func (c *call) misused(usage, why string) int {
	fmt.Fprintf(c.stderr, "spindle: %s\nusage: %s\n", why, usage)
	return refused
}

// refuse prints a refusal in the form of lifecycle.Refusal.
func (c *call) refuse(why string, valid ...string) int {
	if len(valid) == 0 {
		fmt.Fprintf(c.stderr, "refused: %s\n", why)
		return refused
	}
	fmt.Fprintf(c.stderr, "refused: %s\nvalid now:\n  %s\n", why, strings.Join(valid, "\n  "))
	return refused
}

// fail prints an error of dispatch and returns its exit code. valid lists the
// commands that fit after a refusal that is not about one task.
func (c *call) fail(err error, valid ...string) int {
	var (
		task        *lifecycle.Refusal
		gateRefusal *gate.ApprovalRefusal
		unreadable  *lifecycle.UnreadableError
		invalid     *dispatch.InvalidError
		draft       *dispatch.DraftError
		control     *dispatch.ControlError
		setup       *trunk.SetupError
		displaced   *trunk.DisplacedError
		server      *trunk.RefusedError
	)
	switch {
	case errors.As(err, &task):
		fmt.Fprintln(c.stderr, err)
		return refused
	case errors.As(err, &gateRefusal):
		fmt.Fprintln(c.stderr, err)
		return refused
	case errors.As(err, &unreadable):
		return c.refuse(err.Error(), "spindle status "+unreadable.Task, fmt.Sprintf(`spindle task reply %s "<text>" --fresh`, unreadable.Task))
	case errors.As(err, &invalid), errors.As(err, &draft), errors.As(err, &control),
		errors.As(err, &setup), errors.As(err, &displaced), errors.Is(err, dispatch.ErrServed):
		return c.refuse(err.Error(), valid...)
	case errors.As(err, &server) && server.Branch != "":
		fmt.Fprintf(c.stderr, "spindle: %v\nThe change is on the branch %s. Open a pull request for it, for example:\n  gh pr create --fill --head %[2]s\n", err, server.Branch)
	case errors.Is(err, trunk.ErrMoved):
		fmt.Fprintf(c.stderr, "spindle: %v; run the same command again\n", err)
	default:
		fmt.Fprintf(c.stderr, "spindle: %v\n", err)
	}
	return failed
}

// warned prints the error of a change that counts all the same, and returns the
// others.
func (c *call) warned(err error) error {
	if errors.As(err, new(*lifecycle.LogError)) {
		fmt.Fprintf(c.stderr, "spindle: %v\n", err)
		return nil
	}
	return err
}
