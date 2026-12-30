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

// FallbackFunc renders a one-line statusline segment when no legacy spindle
// run is found under dir. Returning "" prints nothing.
type FallbackFunc func(ctx context.Context, dir string, lookup func(string) (string, bool)) string

// StatuslineCommand returns the "statusline" command. An optional fallback
// renders a segment when no legacy spindle run is present.
func StatuslineCommand(sessionDir SessionDirFunc, fallback ...FallbackFunc) cli.Command {
	var fb FallbackFunc
	if len(fallback) > 0 {
		fb = fallback[0]
	}
	return cli.Command{
		Name:    "statusline",
		Summary: "print the progress segment for a harness statusline (--wrapped keeps the user's own)",
		Run: func(ctx context.Context, args []string, stdout, stderr io.Writer) int {
			return RunWithFallback(ctx, args, os.Stdin, stdout, stderr, os.LookupEnv, cwdOrEmpty(), sessionDir, fb)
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
	return RunWithFallback(ctx, args, stdin, stdout, stderr, lookup, cwd, sessionDir, nil)
}

// RunWithFallback is like Run with an optional fallback segment renderer used
// when no legacy spindle run exists in the session directory.
func RunWithFallback(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer,
	lookup func(string) (string, bool), cwd string, sessionDir SessionDirFunc, fallback FallbackFunc) int {
	fl := flag.NewFlagSet("statusline", flag.ContinueOnError)
	fl.SetOutput(stderr)
	wrapped := fl.Bool("wrapped", false, "run the user's stored statusline and append the segment")
	settings := fl.String("settings", "", "absolute path of the settings file that stored the command")
	wrapCmd := fl.String("wrap-command", "", "shell command to run as the base statusline and append the segment")
	if err := fl.Parse(args); err != nil || fl.NArg() != 0 {
		return 2
	}
	if *wrapped && *wrapCmd != "" {
		fmt.Fprintln(stderr, "usage: spindle statusline [--wrapped --settings <absolute path> | --wrap-command <cmd>]")
		return 2
	}
	if *wrapped && !filepath.IsAbs(*settings) {
		fmt.Fprintln(stderr, "usage: spindle statusline [--wrapped --settings <absolute path> | --wrap-command <cmd>]")
		return 2
	}
	// An outer wrapper prints the segment; a nested call (also the guard
	// against a wrapped command that runs spindle again) prints nothing.
	if v, ok := lookup(WrappedEnv); ok && v != "" {
		return 0
	}

	in := readStdin(stdin, stdinTimeout)
	seg := segment(ctx, in, lookup, cwd, sessionDir, fallback)

	if !*wrapped && *wrapCmd == "" {
		if seg == "" {
			return 0
		}
		fmt.Fprintln(stdout, seg)
		return 0
	}

	var out []byte
	var cmd string
	var ok bool
	if *wrapCmd != "" {
		cmd, ok = *wrapCmd, true
	} else {
		cmd, ok = storedCommand(*settings)
	}
	switch {
	case !ok:
		fmt.Fprintf(stderr, "spindle statusline: no stored statusline for %s\n", *settings)
	case selfWrapped(cmd):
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

// segment renders the progress line for the session's run, or falls back to
// the optional task-graph statusline renderer.
func segment(ctx context.Context, in []byte, lookup func(string) (string, bool), cwd string,
	sessionDir SessionDirFunc, fallback FallbackFunc) string {
	dir := cwd
	if sessionDir != nil {
		if d, ok := sessionDir(in); ok {
			dir = d
		}
	}
	if dir == "" {
		return ""
	}
	if root, ok := status.FindRoot(dir); ok {
		if snap, err := status.Read(root); err == nil && snap != nil {
			return status.RenderLine(snap, status.LineEnvFor(lookup, true))
		}
	}
	if fallback != nil {
		return fallback(ctx, dir, lookup)
	}
	return ""
}

// storedCommand returns the last user-file entry stored for settings. It
// reads the user file only, so a broken repo config never hides it.
func storedCommand(settings string) (string, bool) {
	cmd, ok, err := config.WrappedCommand(settings)
	return cmd, ok && err == nil
}

// SelfCommand parses cmd as `<bin> statusline ...`, where bin may be
// wrapped in single quotes. It matches when bin's base name is "spindle"
// (the plugin shim) or equals exe's base name; the directory is not
// compared, so a moved or upgraded binary still matches. exe "" matches only
// "spindle". It returns bin and the text after it, which starts with
// " statusline". The installer and doctor of each harness use it, and so
// does Run to skip a stored command that runs spindle again.
func SelfCommand(cmd, exe string) (bin, rest string, ok bool) {
	bin, rest, ok = SplitWord(cmd)
	if !ok {
		return "", "", false
	}
	name := filepath.Base(bin)
	if name != "spindle" && (exe == "" || name != filepath.Base(exe)) {
		return "", "", false
	}
	f := strings.Fields(rest)
	if len(f) == 0 || f[0] != "statusline" || !strings.HasPrefix(rest, " ") {
		return "", "", false
	}
	return bin, rest, true
}

// SplitWord splits the first word off s after leading spaces: a word in
// single quotes (no escapes) or up to the next space. rest is what follows
// the word, unchanged. ok is false for an empty word or a missing closing
// quote. Shell commands spindle writes quote paths this way.
func SplitWord(s string) (word, rest string, ok bool) {
	s = strings.TrimLeft(s, " ")
	if strings.HasPrefix(s, "'") {
		end := strings.Index(s[1:], "'")
		if end < 0 {
			return "", "", false
		}
		return s[1 : 1+end], s[2+end:], true
	}
	if i := strings.IndexByte(s, ' '); i >= 0 {
		return s[:i], s[i:], i > 0
	}
	return s, "", s != ""
}

// selfWrapped reports whether cmd runs `spindle statusline`. A binary
// renamed from spindle is not caught here; the WrappedEnv guard stops it.
func selfWrapped(cmd string) bool {
	_, _, ok := SelfCommand(cmd, "")
	return ok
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
