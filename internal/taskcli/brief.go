package taskcli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/stanlrt/spindle/internal/cli"
	"github.com/stanlrt/spindle/internal/dispatch"
	"github.com/stanlrt/spindle/internal/lifecycle"
	"github.com/stanlrt/spindle/internal/task"
	"github.com/stanlrt/spindle/internal/taskstatus"
)

const briefUsage = "spindle brief [--since <duration|rfc3339>]"

type parsedSince struct {
	set      bool
	raw      string
	duration time.Duration
	isDur    bool
	at       time.Time
}

func (p parsedSince) resolve(now time.Time) (time.Time, string) {
	if !p.set {
		return time.Time{}, ""
	}
	if p.isDur {
		return now.Add(-p.duration), p.raw
	}
	return p.at, p.raw
}

func parseSinceFlag(raw string) (parsedSince, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return parsedSince{}, errors.New("--since requires a Go duration (e.g. 1h, 30m) or RFC3339 timestamp")
	}
	if d, err := time.ParseDuration(raw); err == nil {
		if d < 0 {
			return parsedSince{}, fmt.Errorf("invalid --since %q: duration must be non-negative", raw)
		}
		return parsedSince{set: true, raw: raw, duration: d, isDur: true}, nil
	}
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return parsedSince{set: true, raw: raw, at: t}, nil
	}
	return parsedSince{}, fmt.Errorf("invalid --since %q: expected a Go duration (e.g. 1h, 30m) or RFC3339 timestamp", raw)
}

// Brief returns the `spindle brief [--since <duration|rfc3339>]` command.
func Brief(options func() dispatch.Options) cli.Command {
	return cli.Command{
		Name:    "brief",
		Summary: "show a compact <=7-line digest of wave progress and blockers",
		Run: func(ctx context.Context, args []string, stdout, stderr io.Writer) int {
			c := &call{ctx: ctx, options: options(), args: args, stdout: stdout, stderr: stderr}
			flags := newFlags()
			sinceRaw := flags.String("since", "", "include closed tasks since duration (e.g. 1h) or RFC3339 timestamp")
			rest, code, done := c.parse(briefUsage, flags, args, false)
			if done {
				return code
			}
			if len(rest) > 0 {
				return c.misused(briefUsage, "brief takes no arguments")
			}

			sinceSet := false
			flags.Visit(func(f *flag.Flag) {
				if f.Name == "since" {
					sinceSet = true
				}
			})
			var since parsedSince
			if sinceSet {
				var err error
				since, err = parseSinceFlag(*sinceRaw)
				if err != nil {
					return c.misused(briefUsage, err.Error())
				}
			}

			r, err := c.open()
			if errors.As(err, new(*exec.ExitError)) {
				fmt.Fprintln(stdout, "spindle: idle (not in a git repository)")
				return ok
			}
			if err != nil {
				fmt.Fprintf(stderr, "spindle: the tasks cannot be read: %v\n", err)
				return failed
			}

			b, err := r.Board(ctx)
			if err != nil {
				fmt.Fprintf(stderr, "spindle: the tasks cannot be read: %v\n", err)
				return failed
			}

			now := b.Now
			if now.IsZero() {
				if c.options.Now != nil {
					now = c.options.Now()
				} else {
					now = time.Now()
				}
			}
			sinceTime, sinceLabel := since.resolve(now)
			closedTasks := readClosedTasksForBrief(r)

			if !b.Used() && len(closedTasks) == 0 && !hasSpindleConfig(r) {
				fmt.Fprintln(stdout, "spindle: idle (no .spindle.toml)")
				return ok
			}

			in := taskstatus.BriefInput{
				Input:      b.Input,
				Since:      sinceTime,
				SinceLabel: sinceLabel,
				Closed:     closedTasks,
				Width:      widthOf(stdout),
			}
			in.Input.Now = now
			fmt.Fprint(stdout, taskstatus.Brief(in))
			return ok
		},
	}
}

// readClosedTasksForBrief reads closed task entries from docs/spindle/closed.tsv
// and docs/spindle/closed/*.tsv, enriching completion timestamps from the local
// lifecycle history log when available.
func readClosedTasksForBrief(r *dispatch.Repo) []taskstatus.ClosedTask {
	root := r.MainRoot()
	if root == "" {
		root = r.Root()
	}
	if root == "" {
		return nil
	}

	packed, _ := os.ReadFile(filepath.Join(root, task.PackedClosedPath))
	var files []task.ClosedFile
	closedDir := filepath.Join(root, "docs", "spindle", "closed")
	if entries, err := os.ReadDir(closedDir); err == nil {
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".tsv") {
				continue
			}
			id := strings.TrimSuffix(e.Name(), ".tsv")
			if id == "" {
				continue
			}
			data, rerr := os.ReadFile(filepath.Join(closedDir, e.Name()))
			if rerr != nil {
				if errors.Is(rerr, fs.ErrNotExist) {
					continue
				}
				continue
			}
			files = append(files, task.ClosedFile{ID: id, Data: data})
		}
	}

	merged, _ := task.ReadClosed(packed, files)
	if len(merged) == 0 {
		return nil
	}

	// Build exact final-transition timestamps from local store history if present.
	exactAt := map[string]time.Time{}
	if store := r.Store(); store != nil {
		if history, _, err := store.History(0); err == nil {
			for _, h := range history {
				if h.Task == "" || h.At.IsZero() {
					continue
				}
				if h.To == lifecycle.Done || h.To == lifecycle.Cancelled {
					if prev, ok := exactAt[h.Task]; !ok || h.At.After(prev) {
						exactAt[h.Task] = h.At
					}
				}
			}
		}
	}

	out := make([]taskstatus.ClosedTask, 0, len(merged))
	for _, f := range merged {
		lines, err := f.Closings()
		if err != nil {
			continue
		}
		last, ok := task.LastFor(lines, f.ID)
		if !ok {
			continue
		}
		if last.Outcome != task.Done && last.Outcome != task.Cancelled {
			continue
		}
		ct := taskstatus.ClosedTask{
			ID:       last.ID,
			Outcome:  last.Outcome,
			ClosedAt: last.Date,
			DayOnly:  true,
		}
		if ts, ok := exactAt[last.ID]; ok {
			ct.ClosedAt = ts
			ct.DayOnly = false
		}
		out = append(out, ct)
	}
	return out
}
