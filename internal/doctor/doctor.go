// Package doctor is the spindle doctor core: it prints the install and run
// findings, then the findings of each harness adapter's checks, and runs the
// named repairs. The core names no harness.
package doctor

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/stanlrt/spindle/internal/cli"
	"github.com/stanlrt/spindle/internal/config"
	"github.com/stanlrt/spindle/internal/gitx"
	"github.com/stanlrt/spindle/internal/jobs"
	"github.com/stanlrt/spindle/internal/state"
)

// Finding is one doctor line: "warn: <Text>", "info: <Text>", or "ok: <Text>".
type Finding struct {
	Warn bool
	Info bool
	Text string
}

// Check is a harness adapter's checks for the repo at repoRoot ("" outside a repo).
type Check func(repoRoot string) []Finding

// Fix is a named repair the user runs with `spindle doctor --fix <Name>`.
type Fix struct {
	Name, Summary string
	Run           func(w io.Writer) error
}

// Env is what the core checks run against.
type Env struct {
	RepoRoot, Exe string
}

// Run prints the core findings, then each check's, and returns 0 with no
// warning, 1 otherwise.
func Run(e Env, w io.Writer, checks ...Check) int {
	warned := false
	emit := func(f Finding) {
		kind := "ok"
		if f.Warn {
			kind = "warn"
			warned = true
		} else if f.Info {
			kind = "info"
		}
		fmt.Fprintf(w, "%s: %s\n", kind, f.Text)
	}

	if e.Exe == "" {
		emit(Finding{Warn: true, Text: "spindle executable path unknown"})
	} else {
		emit(Finding{Text: "spindle " + e.Exe})
	}
	if e.RepoRoot != "" {
		s, err := state.Active(e.RepoRoot)
		switch {
		case errors.Is(err, state.ErrNoRun):
		case err != nil:
			emit(Finding{Warn: true, Text: err.Error()})
		default:
			if rs, err := s.Load(); err != nil {
				emit(Finding{Warn: true, Text: err.Error()})
			} else {
				emit(Finding{Text: "run " + rs.ID + " readable"})
			}
		}
		emit(diskFinding(e.RepoRoot))
	}
	for _, check := range checks {
		for _, f := range check(e.RepoRoot) {
			emit(f)
		}
	}
	if warned {
		return 1
	}
	return 0
}

// diskFinding reports the free disk of the file system that holds dir and
// the floor `spindle run` checks, with the floor's source. It warns below the
// floor, on a config error and on a failed statfs.
func diskFinding(dir string) Finding {
	d, err := (&jobs.Options{UserMinFreeDiskMB: config.UserMinFreeDiskMB}).CheckDisk(dir)
	switch {
	case errors.Is(err, jobs.ErrDiskUnsupported):
		return Finding{Text: "disk check unsupported"}
	case err != nil:
		return Finding{Warn: true, Text: "disk: " + err.Error()}
	case d.Below():
		return Finding{Warn: true, Text: d.Summary() + ": below the floor, so spindle run refuses jobs"}
	}
	return Finding{Text: d.Summary()}
}

// DoctorCommand is `spindle doctor [--fix NAME]`. --fix runs that fix and
// exits 0 on success, 1 on its error; an unknown name lists the fix names
// and exits 2.
func DoctorCommand(checks []Check, fixes []Fix) cli.Command {
	return cli.Command{
		Name:    "doctor",
		Summary: "report broken or conflicting installs and runs; --fix NAME repairs one",
		Run: func(ctx context.Context, args []string, stdout, stderr io.Writer) int {
			if len(args) == 0 {
				e := Env{Exe: exePath()}
				if repo, err := gitx.Open("."); err == nil {
					e.RepoRoot = repo.Root
				}
				return Run(e, stdout, checks...)
			}
			if len(args) != 2 || args[0] != "--fix" {
				fmt.Fprintln(stderr, "usage: spindle doctor [--fix NAME]")
				listFixes(stderr, fixes)
				return 2
			}
			for _, f := range fixes {
				if f.Name == args[1] {
					if err := f.Run(stdout); err != nil {
						fmt.Fprintf(stderr, "spindle doctor: fix %s: %v\n", f.Name, err)
						return 1
					}
					return 0
				}
			}
			fmt.Fprintf(stderr, "spindle doctor: unknown fix %q\n", args[1])
			listFixes(stderr, fixes)
			return 2
		},
	}
}

// listFixes prints each fix as "  <Name>  <Summary>", or "no fixes available".
func listFixes(w io.Writer, fixes []Fix) {
	if len(fixes) == 0 {
		fmt.Fprintln(w, "no fixes available")
		return
	}
	fmt.Fprintln(w, "fixes:")
	for _, f := range fixes {
		fmt.Fprintf(w, "  %s  %s\n", f.Name, f.Summary)
	}
}

// exePath is the running binary's path, or "" when the OS does not say.
func exePath() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	return exe
}
