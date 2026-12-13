package status

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/stanlrt/spindle/internal/cli"
	"github.com/stanlrt/spindle/internal/state"
	"github.com/stanlrt/spindle/internal/workspace"
)

// StatusCommand is `spindle status [--line | --brief] [--since RFC3339] [--color=auto|always|never]`.
// Bare status is --brief. The snapshot is found by walking up from the
// working directory. --line always exits 0 and prints nothing when the
// snapshot is missing, malformed or inactive. It reads no other file and runs
// no git.
func StatusCommand() cli.Command {
	return cli.Command{
		Name:    "status",
		Summary: "progress: --line for the statusline, --brief (default) for a digest",
		Run:     statusMain,
	}
}

func statusMain(_ context.Context, args []string, stdout, stderr io.Writer) int {
	fl := flag.NewFlagSet("status", flag.ContinueOnError)
	fl.SetOutput(stderr)
	line := fl.Bool("line", false, "print the one-line statusline")
	brief := fl.Bool("brief", false, "print the digest (default)")
	since := fl.String("since", "", "list commits after this RFC 3339 time")
	color := fl.String("color", "auto", "colour the --line alert: auto, always or never")
	if err := fl.Parse(args); err != nil {
		return 2
	}
	if fl.NArg() != 0 {
		fmt.Fprintf(stderr, "spindle: status takes no positional arguments\n")
		return 2
	}
	if *color != "auto" && *color != "always" && *color != "never" {
		fmt.Fprintf(stderr, "spindle: status: --color must be auto, always or never, not %q\n", *color)
		return 2
	}
	if *line && *brief {
		fmt.Fprintf(stderr, "spindle: status: --line and --brief are exclusive\n")
		return 2
	}
	var sinceAt time.Time
	if *since != "" {
		t, err := time.Parse(time.RFC3339, *since)
		if err != nil {
			fmt.Fprintf(stderr, "spindle: status: --since: %v\n", err)
			return 2
		}
		sinceAt = t
	}

	cwd, err := os.Getwd()
	if err != nil {
		if *line {
			return 0
		}
		fmt.Fprintf(stderr, "spindle: status: %v\n", err)
		return 1
	}
	root, found := findRoot(cwd)
	if !found {
		return 0
	}
	snap, err := Read(root)
	if *line {
		if err == nil {
			env := LineEnvFor(os.LookupEnv, isTerminal(stdout))
			switch *color {
			case "always":
				env.Color = true
			case "never":
				env.Color = false
			}
			if out := RenderLine(snap, env); out != "" {
				fmt.Fprintln(stdout, out)
			}
		}
		return 0
	}
	if err != nil {
		fmt.Fprintf(stderr, "spindle: status: %v\n", err)
		return 1
	}
	if snap == nil {
		return 0
	}
	var evs []state.LedgerEvent
	if snap.Active {
		evs, err = briefEvents(root, snap.Run)
		if err != nil {
			fmt.Fprintf(stderr, "spindle: status: %v\n", err)
			return 1
		}
	}
	if out := RenderBrief(snap, evs, sinceAt); out != "" {
		fmt.Fprintln(stdout, out)
	}
	return 0
}

// isTerminal reports whether w is a character device, such as a terminal.
func isTerminal(w io.Writer) bool {
	f, ok := w.(*os.File)
	if !ok {
		return false
	}
	fi, err := f.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

// findRoot returns the first directory from dir upward that holds a status
// file.
func findRoot(dir string) (string, bool) {
	for {
		if _, err := os.Stat(workspace.StatusFile(dir)); err == nil {
			return dir, true
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", false
		}
		dir = parent
	}
}

// briefEvents reads the ledger of run. A missing ledger is empty.
func briefEvents(root, run string) ([]state.LedgerEvent, error) {
	if !state.ValidRunID(run) {
		return nil, fmt.Errorf("status file holds run %q, not a run id", run)
	}
	return state.Open(root, run).ReadLedger()
}
