package status

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/stanlrt/spindle/internal/cli"
	"github.com/stanlrt/spindle/internal/gitx"
	"github.com/stanlrt/spindle/internal/runbind"
	"github.com/stanlrt/spindle/internal/state"
	"github.com/stanlrt/spindle/internal/workspace"
)

// StatusCommand is `spindle status [--line | --brief] [--since RFC3339] [--color=auto|always|never]`.
// Bare status is --brief. The snapshot is found by FindRoot: the run bound to
// the caller's owner first, then a walk up from the working directory. When no
// run is found, or the found snapshot is finished or missing, --brief lists the
// active runs of the other worktrees. --line always exits 0 and prints nothing
// when the snapshot is missing, malformed or inactive. --line reads no other
// file of its own. Its FindRoot step still runs one git rev-parse through
// runbind.Find and sweeps dead owner bindings, so it does run git.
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
	root, found := FindRoot(cwd)
	if !found {
		if !*line {
			if repo, err := gitx.Open(cwd); err == nil {
				printOtherRuns(stdout, repo.Root)
			}
		}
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
		printOtherRuns(stdout, root)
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
	if !snap.Active {
		printOtherRuns(stdout, root)
	}
	return 0
}

// printOtherRuns prints the otherRuns lines for root's repository.
func printOtherRuns(stdout io.Writer, root string) {
	for _, l := range otherRuns(root) {
		fmt.Fprintln(stdout, l)
	}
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

// FindRoot returns the worktree root of the run bound to the caller's owner,
// when there is one. Otherwise it returns the first directory from dir upward
// that holds a status file. A runbind error does not stop the walk.
func FindRoot(dir string) (string, bool) {
	if root, ok, _ := runbind.Find(dir); ok {
		return root, true
	}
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

// otherRuns returns one line per active run in the other worktrees of root's
// repository, each with the cd hint that opens it.
func otherRuns(root string) []string {
	repo := &gitx.Repo{Root: root}
	out, err := repo.Run(context.Background(), nil, "worktree", "list", "--porcelain")
	if err != nil {
		return nil
	}
	var lines []string
	for _, wt := range worktreePaths(out) {
		if wt == root {
			continue
		}
		snap, err := Read(wt)
		if err != nil || snap == nil || !snap.Active {
			continue
		}
		lines = append(lines, fmt.Sprintf("run %s is active in %s (%s): cd %s", snap.Run, wt, snap.Phase, wt))
	}
	return lines
}

// worktreePaths reads the worktree paths from `git worktree list --porcelain`.
func worktreePaths(porcelain []byte) []string {
	var paths []string
	for _, line := range strings.Split(string(porcelain), "\n") {
		if p, ok := strings.CutPrefix(line, "worktree "); ok {
			paths = append(paths, p)
		}
	}
	return paths
}

// briefEvents reads the ledger of run. A missing ledger is empty.
func briefEvents(root, run string) ([]state.LedgerEvent, error) {
	if !state.ValidRunID(run) {
		return nil, fmt.Errorf("status file holds run %q, not a run id", run)
	}
	return state.Open(root, run).ReadLedger()
}
