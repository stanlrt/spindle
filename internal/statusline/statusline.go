// Package statusline implements `spindle statusline`: the one-line progress
// segment for a harness whose statusline is a shell command, optionally
// appended to the command the user had before. It names no harness: the
// harness's stdin format reaches it through SessionDirFunc.
package statusline

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/stanlrt/spindle/internal/cli"
	"github.com/stanlrt/spindle/internal/config"
	"github.com/stanlrt/spindle/internal/jobs"
	"github.com/stanlrt/spindle/internal/status"
)

// WrappedEnv is set to "1" in the wrapped command's environment.
const WrappedEnv = "SPINDLE_STATUS_WRAPPED"

const (
	stdinMax     = 1 << 20
	stdinTimeout = 500 * time.Millisecond
	wrappedLimit = 2 * time.Second
)

// SessionDirFunc reads the harness's statusline stdin and returns the
// session's working directory.
type SessionDirFunc func(stdin []byte) (string, bool)

// StatuslineCommand returns the "statusline" command.
func StatuslineCommand(sessionDir SessionDirFunc) cli.Command {
	return cli.Command{
		Name:    "statusline",
		Summary: "print the progress segment for a harness statusline (--wrapped keeps the user's own)",
		Run: func(ctx context.Context, args []string, stdout, stderr io.Writer) int {
			return Run(ctx, args, os.Stdin, stdout, stderr, os.LookupEnv, cwdOrEmpty(), sessionDir)
		},
	}
}

func cwdOrEmpty() string {
	d, _ := os.Getwd()
	return d
}

// Run is the testable body of the command. It never panics on bad input and
// fails open: whatever it can print, it prints.
func Run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer,
	lookup func(string) (string, bool), cwd string, sessionDir SessionDirFunc) int {
	fl := flag.NewFlagSet("statusline", flag.ContinueOnError)
	fl.SetOutput(stderr)
	wrapped := fl.Bool("wrapped", false, "run the user's stored statusline and append the segment")
	settings := fl.String("settings", "", "absolute path of the settings file that stored the command")
	if err := fl.Parse(args); err != nil || fl.NArg() != 0 {
		return 2
	}
	if *wrapped && !filepath.IsAbs(*settings) {
		fmt.Fprintln(stderr, "usage: spindle statusline [--wrapped --settings <absolute path>]")
		return 2
	}
	// An outer wrapper prints the segment; a nested call (also the guard
	// against a wrapped command that runs spindle again) prints nothing.
	if v, ok := lookup(WrappedEnv); ok && v != "" {
		return 0
	}

	in := readStdin(stdin, stdinTimeout)
	seg := segment(in, lookup, cwd, sessionDir)

	if !*wrapped {
		if seg == "" {
			return 0
		}
		fmt.Fprintln(stdout, seg)
		return 0
	}

	var out []byte
	cmd, ok := storedCommand(*settings)
	switch {
	case !ok:
		fmt.Fprintf(stderr, "spindle statusline: no stored statusline for %s\n", *settings)
	case wrapsSelf(cmd):
		// Running ourselves would recurse; show the segment alone.
	default:
		out, _ = jobs.RunBounded(ctx, []string{"/bin/sh", "-c", cmd}, []string{WrappedEnv + "=1"}, in, wrappedLimit)
	}
	switch {
	case len(out) > 0 && seg != "":
		fmt.Fprint(stdout, strings.TrimSuffix(string(out), "\n")+"\x1b[0m "+seg+"\n")
	case len(out) > 0:
		stdout.Write(out)
	case seg != "":
		fmt.Fprintln(stdout, seg)
	default:
		return 1
	}
	return 0
}

// segment renders the progress line for the session's run, or "".
func segment(in []byte, lookup func(string) (string, bool), cwd string, sessionDir SessionDirFunc) string {
	dir := cwd
	if sessionDir != nil {
		if d, ok := sessionDir(in); ok {
			dir = d
		}
	}
	if dir == "" {
		return ""
	}
	root, ok := status.FindRoot(dir)
	if !ok {
		return ""
	}
	snap, err := status.Read(root)
	if err != nil || snap == nil {
		return ""
	}
	return status.RenderLine(snap, status.LineEnvFor(lookup, true))
}

// storedCommand returns the last user-file entry stored for settings. It
// reads the user file only, so a broken repo config never hides it.
func storedCommand(settings string) (string, bool) {
	entries, err := config.UserStatusline()
	if err != nil {
		return "", false
	}
	for i := len(entries) - 1; i >= 0; i-- {
		if entries[i].Settings == settings {
			return entries[i].Command, true
		}
	}
	return "", false
}

// wrapsSelf reports whether cmd runs `spindle statusline`: the first word's
// binary name is "spindle" and the second word is "statusline".
func wrapsSelf(cmd string) bool {
	f := strings.Fields(cmd)
	return len(f) >= 2 && filepath.Base(f[0]) == "spindle" && f[1] == "statusline"
}

// readStdin reads r to EOF, at most stdinMax bytes, for at most d. It keeps
// what arrived; a reader still blocked after d is abandoned.
func readStdin(r io.Reader, d time.Duration) []byte {
	if r == nil {
		return nil
	}
	var (
		mu  sync.Mutex
		buf []byte
	)
	done := make(chan struct{})
	go func() {
		defer close(done)
		chunk := make([]byte, 32*1024)
		for {
			n, err := r.Read(chunk)
			mu.Lock()
			if room := stdinMax - len(buf); n > room {
				n = room
			}
			buf = append(buf, chunk[:n]...)
			full := len(buf) >= stdinMax
			mu.Unlock()
			if err != nil || full {
				return
			}
		}
	}()
	select {
	case <-done:
	case <-time.After(d):
	}
	mu.Lock()
	defer mu.Unlock()
	return append([]byte(nil), buf...)
}
