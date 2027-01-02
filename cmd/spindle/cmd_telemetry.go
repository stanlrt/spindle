package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/stanlrt/spindle/internal/cli"
	"github.com/stanlrt/spindle/internal/dispatch"
	"github.com/stanlrt/spindle/internal/gitx"
	"github.com/stanlrt/spindle/internal/telemetry"
)

func init() {
	cli.Register(cli.Command{
		Name:    "telemetry",
		Summary: "export strictly anonymized aggregate telemetry",
		Run:     runTelemetry,
	})
}

func telemetryUsage(w io.Writer) {
	fmt.Fprintln(w, "usage: spindle telemetry <subcommand> [args]")
	fmt.Fprintln(w)
	fmt.Fprintln(w, "subcommands:")
	fmt.Fprintln(w, "  export [--allow-disabled]   print anonymized aggregate telemetry JSON to stdout")
}

func telemetryExportUsage(w io.Writer) {
	fmt.Fprintln(w, "usage: spindle telemetry export [--allow-disabled]")
	fmt.Fprintln(w)
	fmt.Fprintln(w, "flags:")
	fmt.Fprintln(w, "  --allow-disabled   export locally even when [telemetry] share = false in .spindle.toml")
}

func runTelemetry(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		telemetryUsage(stderr)
		return 2
	}
	switch args[0] {
	case "-h", "--help", "help":
		telemetryUsage(stdout)
		return 0
	case "export":
		return runTelemetryExport(ctx, ".", args[1:], stdout, stderr, time.Time{})
	default:
		fmt.Fprintf(stderr, "spindle telemetry: unknown subcommand %q\n", args[0])
		telemetryUsage(stderr)
		return 2
	}
}

func runTelemetryExport(ctx context.Context, dir string, args []string, stdout, stderr io.Writer, now time.Time) int {
	fs := flag.NewFlagSet("telemetry export", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var allowDisabled bool
	fs.BoolVar(&allowDisabled, "allow-disabled", false, "export locally even when [telemetry] share = false")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			telemetryExportUsage(stdout)
			return 0
		}
		fmt.Fprintf(stderr, "spindle telemetry export: %v\n", err)
		telemetryExportUsage(stderr)
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintf(stderr, "spindle telemetry export: unexpected argument %q\n", fs.Arg(0))
		telemetryExportUsage(stderr)
		return 2
	}

	if ctx == nil {
		ctx = context.Background()
	}
	repo, err := gitx.Open(dir)
	if err != nil {
		fmt.Fprintf(stderr, "spindle telemetry export: not inside a git repository: %v\n", err)
		return 1
	}
	commonDirRaw, err := repo.Git(ctx, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		fmt.Fprintf(stderr, "spindle telemetry export: cannot locate git common dir: %v\n", err)
		return 1
	}
	commonDir := strings.TrimSpace(commonDirRaw)
	mainRoot := ""
	if filepath.Base(commonDir) == ".git" {
		mainRoot = filepath.Dir(commonDir)
	}

	telemetryCfg, err := loadTelemetryConfig(repo.Root, mainRoot)
	if err != nil {
		fmt.Fprintf(stderr, "spindle telemetry export: %v\n", err)
		return 1
	}
	if !telemetryCfg.Share && !allowDisabled {
		fmt.Fprintln(stderr, "spindle telemetry export: refused: anonymized telemetry sharing is disabled ([telemetry] share = false in .spindle.toml)")
		fmt.Fprintln(stderr, "Enable [telemetry] share = true in .spindle.toml (or run `spindle init --share-telemetry`), or pass --allow-disabled to export locally.")
		return 2
	}

	storeDir := filepath.Join(commonDir, "spindle")
	payload, err := telemetry.ExportStore(telemetry.Open(storeDir), telemetry.Options{}, now)
	if err != nil {
		fmt.Fprintf(stderr, "spindle telemetry export: %v\n", err)
		return 1
	}

	enc := json.NewEncoder(stdout)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(payload); err != nil {
		fmt.Fprintf(stderr, "spindle telemetry export: encode json: %v\n", err)
		return 1
	}
	return 0
}

func loadTelemetryConfig(repoRoot, mainRoot string) (dispatch.TelemetryConfig, error) {
	paths := []string{filepath.Join(repoRoot, dispatch.ControlFile)}
	if mainRoot != "" && mainRoot != repoRoot {
		paths = append(paths, filepath.Join(mainRoot, dispatch.ControlFile))
	}
	for _, p := range paths {
		data, err := os.ReadFile(p)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return dispatch.TelemetryConfig{}, fmt.Errorf("read %s: %w", dispatch.ControlFile, err)
		}
		ctrl, err := dispatch.ParseControl(data)
		if err != nil {
			return dispatch.TelemetryConfig{}, err
		}
		return ctrl.Telemetry, nil
	}
	return dispatch.DefaultTelemetryConfig(), nil
}
