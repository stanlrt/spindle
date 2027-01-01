package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/stanlrt/spindle/internal/cli"
	"github.com/stanlrt/spindle/internal/preview"
)

func init() {
	cli.Register(cli.Command{
		Name:    "preview",
		Summary: "serve and verify interactive HTML mockup previews",
		Run:     runPreview,
	})
}

func previewUsage(w io.Writer) {
	fmt.Fprintln(w, "usage: spindle preview [flags] <dir>")
	fmt.Fprintln(w)
	fmt.Fprintln(w, "flags:")
	fmt.Fprintln(w, "  --local                     serve locally on 127.0.0.1 only (skip remote tunnels)")
	fmt.Fprintln(w, "  --remote                    force remote HTTPS tunnel mode")
	fmt.Fprintln(w, "  --open                      open verified local URL in the default browser (local mode)")
	fmt.Fprintln(w, "  --timeout <duration>        idle auto-shutdown timeout (default 30m; 0 disables)")
	fmt.Fprintln(w, "  --verify-timeout <duration> per-transport verification timeout (default 15s)")
	fmt.Fprintln(w, "  --json                      print machine-readable JSON result to stdout")
	fmt.Fprintln(w)
	fmt.Fprintln(w, "environment:")
	fmt.Fprintln(w, "  SPINDLE_PREVIEW_URL_CMD     custom publisher command tried first in remote mode")
}

func parsePreviewArgs(args []string) (opts preview.Options, help bool, err error) {
	var pos []string
	stopFlags := false

	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !stopFlags {
			switch {
			case arg == "--":
				stopFlags = true
				continue
			case arg == "-h" || arg == "--help":
				return preview.Options{}, true, nil
			case arg == "--local":
				opts.ForceLocal = true
				continue
			case arg == "--remote":
				opts.ForceRemote = true
				continue
			case arg == "--open":
				opts.Open = true
				continue
			case arg == "--json":
				opts.JSON = true
				continue
			case arg == "--timeout":
				if i+1 >= len(args) {
					return preview.Options{}, false, errors.New("--timeout requires a duration")
				}
				i++
				d, perr := time.ParseDuration(args[i])
				if perr != nil {
					return preview.Options{}, false, fmt.Errorf("invalid --timeout %q: %w", args[i], perr)
				}
				if d < 0 {
					return preview.Options{}, false, errors.New("--timeout must be non-negative")
				}
				if d == 0 {
					opts.DisableIdleTimeout = true
					opts.IdleTimeout = 0
				} else {
					opts.DisableIdleTimeout = false
					opts.IdleTimeout = d
				}
				continue
			case strings.HasPrefix(arg, "--timeout="):
				raw := strings.TrimPrefix(arg, "--timeout=")
				d, perr := time.ParseDuration(raw)
				if perr != nil {
					return preview.Options{}, false, fmt.Errorf("invalid --timeout %q: %w", raw, perr)
				}
				if d < 0 {
					return preview.Options{}, false, errors.New("--timeout must be non-negative")
				}
				if d == 0 {
					opts.DisableIdleTimeout = true
					opts.IdleTimeout = 0
				} else {
					opts.DisableIdleTimeout = false
					opts.IdleTimeout = d
				}
				continue
			case arg == "--verify-timeout":
				if i+1 >= len(args) {
					return preview.Options{}, false, errors.New("--verify-timeout requires a duration")
				}
				i++
				d, perr := time.ParseDuration(args[i])
				if perr != nil {
					return preview.Options{}, false, fmt.Errorf("invalid --verify-timeout %q: %w", args[i], perr)
				}
				if d <= 0 {
					return preview.Options{}, false, errors.New("--verify-timeout must be positive")
				}
				opts.VerifyTimeout = d
				continue
			case strings.HasPrefix(arg, "--verify-timeout="):
				raw := strings.TrimPrefix(arg, "--verify-timeout=")
				d, perr := time.ParseDuration(raw)
				if perr != nil {
					return preview.Options{}, false, fmt.Errorf("invalid --verify-timeout %q: %w", raw, perr)
				}
				if d <= 0 {
					return preview.Options{}, false, errors.New("--verify-timeout must be positive")
				}
				opts.VerifyTimeout = d
				continue
			case strings.HasPrefix(arg, "-"):
				return preview.Options{}, false, fmt.Errorf("unknown flag %q", arg)
			}
		}
		pos = append(pos, arg)
	}

	if opts.ForceLocal && opts.ForceRemote {
		return preview.Options{}, false, errors.New("--local and --remote cannot both be specified")
	}
	if len(pos) != 1 {
		if len(pos) == 0 {
			return preview.Options{}, false, errors.New("missing <dir> argument")
		}
		return preview.Options{}, false, fmt.Errorf("expected exactly 1 directory argument, got %d", len(pos))
	}
	opts.Dir = pos[0]
	return opts, false, nil
}

func runPreview(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	opts, help, err := parsePreviewArgs(args)
	if help {
		previewUsage(stdout)
		return 0
	}
	if err != nil {
		fmt.Fprintf(stderr, "spindle preview: %v\n", err)
		previewUsage(stderr)
		return 2
	}
	if err := preview.Run(ctx, opts, stdout, stderr); err != nil {
		var uerr *preview.UsageError
		if errors.As(err, &uerr) {
			fmt.Fprintf(stderr, "spindle preview: %v\n", uerr)
			previewUsage(stderr)
			return 2
		}
		fmt.Fprintf(stderr, "spindle preview: %v\n", err)
		return 1
	}
	return 0
}
