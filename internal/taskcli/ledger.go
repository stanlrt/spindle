package taskcli

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/stanlrt/spindle/internal/cli"
	"github.com/stanlrt/spindle/internal/gitx"
	"github.com/stanlrt/spindle/internal/metrics"
)

const ledgerUsage = "spindle ledger [--json] [--task <id>]"

// Ledger returns the `spindle ledger [--json] [--task <id>]` command.
func Ledger() cli.Command {
	return cli.Command{
		Name:    "ledger",
		Summary: "show token usage and USD cost summary",
		Run: func(ctx context.Context, args []string, stdout, stderr io.Writer) int {
			return runLedger(ctx, ".", args, stdout, stderr)
		},
	}
}

type ledgerJSONOutput struct {
	Task    string          `json:"task,omitempty"`
	Summary metrics.Summary `json:"summary"`
	Entries []metrics.Entry `json:"entries"`
}

func runLedger(ctx context.Context, dir string, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("ledger", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var asJSON bool
	var taskID string
	fs.BoolVar(&asJSON, "json", false, "output structured JSON summary and entries")
	fs.StringVar(&taskID, "task", "", "filter to one task id and show per-role breakdown")

	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			fmt.Fprintf(stdout, "usage: %s\n", ledgerUsage)
			return ok
		}
		fmt.Fprintf(stderr, "spindle: %v\nusage: %s\n", err, ledgerUsage)
		return refused
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "spindle: unexpected argument %q\nusage: %s\n", fs.Arg(0), ledgerUsage)
		return refused
	}

	storeDir, err := resolveLedgerStoreDir(ctx, dir)
	if err != nil {
		fmt.Fprintf(stderr, "spindle: cannot locate ledger: %v\n", err)
		return failed
	}
	entries, err := metrics.Read(storeDir)
	if err != nil {
		fmt.Fprintf(stderr, "spindle: cannot read ledger: %v\n", err)
		return failed
	}

	taskID = strings.TrimSpace(taskID)
	if taskID != "" {
		filtered := make([]metrics.Entry, 0, len(entries))
		for _, e := range entries {
			if e.Task == taskID {
				filtered = append(filtered, e)
			}
		}
		entries = filtered
	}

	sum := metrics.Summarize(entries)
	if asJSON {
		if entries == nil {
			entries = []metrics.Entry{}
		}
		out := ledgerJSONOutput{
			Task:    taskID,
			Summary: sum,
			Entries: entries,
		}
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(out); err != nil {
			fmt.Fprintf(stderr, "spindle: encode ledger json: %v\n", err)
			return failed
		}
		return ok
	}

	if len(entries) == 0 {
		if taskID != "" {
			fmt.Fprintf(stdout, "No ledger entries recorded for task %s.\n", taskID)
		} else {
			fmt.Fprintln(stdout, "No ledger entries recorded.")
		}
		return ok
	}

	writeLedgerTable(stdout, taskID, sum)
	return ok
}

func resolveLedgerStoreDir(ctx context.Context, dir string) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	repo, err := gitx.Open(dir)
	if err != nil {
		return "", err
	}
	commonDir, err := repo.Git(ctx, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return "", err
	}
	return filepath.Join(strings.TrimSpace(commonDir), "spindle"), nil
}

func writeLedgerTable(w io.Writer, taskID string, sum metrics.Summary) {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	if taskID != "" {
		fmt.Fprintln(tw, "ROLE\tINPUT\tOUTPUT\tTOTAL\tCOST\tDURATION")
		for _, role := range slices.Sorted(maps.Keys(sum.ByRole)) {
			b := sum.ByRole[role]
			fmt.Fprintf(tw, "%s\t%d\t%d\t%d\t%s\t%s\n",
				role, b.InputTokens, b.OutputTokens, b.TotalTokens,
				metrics.FormatCost(b.CostUSD, b.CostEstimated, b.CostPartial),
				formatLedgerDuration(b.DurationS))
		}
	} else {
		fmt.Fprintln(tw, "TASK\tINPUT\tOUTPUT\tTOTAL\tCOST\tDURATION")
		for _, id := range slices.Sorted(maps.Keys(sum.ByTask)) {
			b := sum.ByTask[id]
			fmt.Fprintf(tw, "%s\t%d\t%d\t%d\t%s\t%s\n",
				id, b.InputTokens, b.OutputTokens, b.TotalTokens,
				metrics.FormatCost(b.CostUSD, b.CostEstimated, b.CostPartial),
				formatLedgerDuration(b.DurationS))
		}
	}
	fmt.Fprintf(tw, "TOTAL\t%d\t%d\t%d\t%s\t%s\n",
		sum.InputTokens, sum.OutputTokens, sum.TotalTokens,
		metrics.FormatCost(sum.CostUSD, sum.CostEstimated, sum.CostPartial),
		formatLedgerDuration(sum.DurationS))
	_ = tw.Flush()
}

func formatLedgerDuration(seconds float64) string {
	if seconds <= 0 {
		return "0s"
	}
	d := time.Duration(seconds * float64(time.Second)).Round(time.Second)
	if d < time.Second {
		return "<1s"
	}
	h := d / time.Hour
	d -= h * time.Hour
	m := d / time.Minute
	d -= m * time.Minute
	s := d / time.Second
	switch {
	case h > 0:
		return fmt.Sprintf("%dh%02dm", h, m)
	case m > 0:
		return fmt.Sprintf("%dm%02ds", m, s)
	default:
		return fmt.Sprintf("%ds", s)
	}
}
