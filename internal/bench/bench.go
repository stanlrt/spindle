// Package bench compares recorded runs. It reads the per-step metrics history
// and summarises each selected run set; it does not dispatch models.
package bench

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/stanlrt/spindle/internal/cli"
	"github.com/stanlrt/spindle/internal/gitx"
	"github.com/stanlrt/spindle/internal/graph"
	"github.com/stanlrt/spindle/internal/metrics"
	"github.com/stanlrt/spindle/internal/model"
)

// Summary is the comparable totals for one selector. A selector is a run id
// or a label; a label selects every run carrying it.
//
// Tasks are counted per run: task ids come from one plan, so the same id in
// two runs is two tasks. Every per-task figure is keyed the same way.
type Summary struct {
	Selector      string   `json:"selector"`
	Runs          int      `json:"runs"`
	Tasks         int      `json:"tasks"`
	FirstPassRate float64  `json:"first_pass_rate"`
	FixRounds     int      `json:"fix_rounds"`
	Escalations   int      `json:"escalations"`
	NeedsHuman    int      `json:"needs_human"`
	InputTokens   int      `json:"input_tokens"`
	OutputTokens  int      `json:"output_tokens"`
	Tokens        int      `json:"tokens"`
	CostUSD       *float64 `json:"cost_usd"`
	CostEstimated bool     `json:"cost_estimated"`
	WallS         float64  `json:"wall_s"`
	Unmeasured    int      `json:"unmeasured"`
}

// taskKey identifies one task within one run. Task ids come from a plan, so
// the same id in two runs is two tasks; keying by run keeps them apart.
// A step with no task (final/..., gate/...) is keyed by its leading path
// segment so unrelated taskless steps do not share one escalation history.
type taskKey struct {
	run   string
	task  model.TaskID
	scope string
}

// runSpan is the first start and last end of one run's entries.
type runSpan struct {
	start, end time.Time
}

// Summarize totals the entries that match selector, by run id or by label.
// An unknown selector is an error.
func Summarize(entries []metrics.Entry, selector string) (Summary, error) {
	var sel []metrics.Entry
	for _, e := range entries {
		if e.Run == selector || e.Label == selector {
			sel = append(sel, e)
		}
	}
	if len(sel) == 0 {
		return Summary{}, fmt.Errorf("bench: no runs match %q", selector)
	}
	// Concurrent steps finish out of order, so order by start time. Ended
	// breaks ties; the stable sort keeps file order after that.
	sort.SliceStable(sel, func(i, j int) bool {
		if !sel[i].Started.Equal(sel[j].Started) {
			return sel[i].Started.Before(sel[j].Started)
		}
		return sel[i].Ended.Before(sel[j].Ended)
	})

	s := Summary{Selector: selector}
	var (
		tasks      = map[taskKey]bool{}
		reviewSeen = map[taskKey]bool{}
		passed     = map[taskKey]bool{}
		tierSeen   = map[taskKey]bool{}
		lastTier   = map[taskKey]int{}
		spans      = map[string]*runSpan{}
		costSum    float64
		costNil    bool
	)

	for _, e := range sel {
		k := taskKey{run: e.Run, task: e.Task}
		if e.Task == "" {
			k.scope, _, _ = strings.Cut(e.Step, "/")
		}
		step := path.Base(e.Step)
		hasTask := e.Task != ""

		if sp, ok := spans[e.Run]; !ok {
			spans[e.Run] = &runSpan{start: e.Started, end: e.Ended}
		} else {
			if e.Started.Before(sp.start) {
				sp.start = e.Started
			}
			if e.Ended.After(sp.end) {
				sp.end = e.Ended
			}
		}

		if hasTask && step == "implement" {
			tasks[k] = true
		}
		if hasTask && step == "review" && !reviewSeen[k] {
			reviewSeen[k] = true
			if e.Status == model.StatusPass || e.Status == model.StatusPassMinor {
				passed[k] = true
			}
		}
		if strings.HasPrefix(step, "fix-") {
			s.FixRounds++
		}
		if e.Role == model.RoleImplementer || e.Role == model.RoleFixer {
			if tierSeen[k] && e.Tier > lastTier[k] {
				s.Escalations++
			}
			tierSeen[k] = true
			lastTier[k] = e.Tier
		}
		if e.Status == model.StatusNeedsHuman || graph.IsHumanStep(e.Step) {
			s.NeedsHuman++
		}

		if e.InputTokens != nil {
			s.InputTokens += *e.InputTokens
		}
		if e.OutputTokens != nil {
			s.OutputTokens += *e.OutputTokens
		}
		if e.TotalTokens != nil {
			s.Tokens += *e.TotalTokens
		}
		if e.Unmeasured {
			s.Unmeasured++
		}
		if e.CostUSD != nil {
			costSum += *e.CostUSD
		} else if e.Kind == model.StepKindAgent {
			costNil = true
		}
		if e.CostEstimated {
			s.CostEstimated = true
		}
	}

	for _, sp := range spans {
		s.WallS += sp.end.Sub(sp.start).Seconds()
	}
	s.Runs = len(spans)
	s.Tasks = len(tasks)
	for k := range tasks {
		if passed[k] {
			s.FirstPassRate++
		}
	}
	if s.Tasks > 0 {
		s.FirstPassRate /= float64(s.Tasks)
	}
	if !costNil {
		s.CostUSD = &costSum
	}
	return s, nil
}

// pct formats the change from a to b as a percentage, or "" when a is zero.
func pct(a, b float64) string {
	if a == 0 {
		return ""
	}
	return fmt.Sprintf("%+.1f%%", (b-a)/a*100)
}

// row is one line of the comparison table.
type row struct {
	name, a, b, delta string
}

func intRow(name string, a, b int) row {
	return row{
		name:  name,
		a:     fmt.Sprintf("%d", a),
		b:     fmt.Sprintf("%d", b),
		delta: strings.TrimSpace(fmt.Sprintf("%+d %s", b-a, pct(float64(a), float64(b)))),
	}
}

func floatRow(name string, a, b float64, format string) row {
	return row{
		name:  name,
		a:     fmt.Sprintf(format, a),
		b:     fmt.Sprintf(format, b),
		delta: strings.TrimSpace(fmt.Sprintf("%+"+format[1:], b-a) + " " + pct(a, b)),
	}
}

// Compare renders a and b as a fixed-width table: one metric per row, then
// columns A, B and the delta (B minus A, with the percentage where A is not
// zero). A nil cost shows as n/a.
func Compare(a, b Summary) string {
	rate := func(v float64) float64 { return v * 100 }
	rows := []row{
		intRow("runs", a.Runs, b.Runs),
		intRow("tasks", a.Tasks, b.Tasks),
		floatRow("first-pass (%)", rate(a.FirstPassRate), rate(b.FirstPassRate), "%.1f"),
		intRow("fix rounds", a.FixRounds, b.FixRounds),
		intRow("escalations", a.Escalations, b.Escalations),
		intRow("needs-human", a.NeedsHuman, b.NeedsHuman),
		intRow("input tokens", a.InputTokens, b.InputTokens),
		intRow("output tokens", a.OutputTokens, b.OutputTokens),
		intRow("tokens", a.Tokens, b.Tokens),
		costRow(a, b),
		floatRow("wall (s)", a.WallS, b.WallS, "%.1f"),
		intRow("unmeasured", a.Unmeasured, b.Unmeasured),
	}

	// Column widths follow the widest cell, so a long selector or run id
	// cannot push its column out of line with the rows below.
	header := row{"metric", a.Selector, b.Selector, "delta (B-A)"}
	w := [4]int{}
	for _, r := range append([]row{header}, rows...) {
		for i, c := range []string{r.name, r.a, r.b, r.delta} {
			w[i] = max(w[i], utf8.RuneCountInString(c))
		}
	}
	var out strings.Builder
	for _, r := range append([]row{header}, rows...) {
		fmt.Fprintf(&out, "%-*s %*s %*s %*s\n", w[0], r.name, w[1], r.a, w[2], r.b, w[3], r.delta)
	}
	return out.String()
}

// costRow is the cost line. A nil cost on either side has no delta; an
// estimated cost is marked with "~".
func costRow(a, b Summary) row {
	r := row{name: "cost (USD)", a: "n/a", b: "n/a"}
	if a.CostUSD != nil {
		r.a = fmt.Sprintf("$%.4f", *a.CostUSD)
	}
	if b.CostUSD != nil {
		r.b = fmt.Sprintf("$%.4f", *b.CostUSD)
	}
	if a.CostUSD != nil && b.CostUSD != nil {
		r.delta = strings.TrimSpace(fmt.Sprintf("%+.4f %s", *b.CostUSD-*a.CostUSD, pct(*a.CostUSD, *b.CostUSD)))
	}
	if a.CostEstimated && a.CostUSD != nil {
		r.a = "~" + r.a
	}
	if b.CostEstimated && b.CostUSD != nil {
		r.b = "~" + r.b
	}
	return r
}

const benchUsage = "usage: spindle bench compare <A> <B> [--json]"

// BenchCommand is `spindle bench compare <A> <B> [--json]`: it compares two
// selectors (run ids or labels) over the main checkout's metrics history.
func BenchCommand() cli.Command {
	return cli.Command{
		Name:    "bench",
		Summary: "compare recorded runs: spindle bench compare <A> <B> [--json]",
		Run:     benchMain,
	}
}

func benchMain(_ context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] != "compare" {
		fmt.Fprintln(stderr, benchUsage)
		return 2
	}
	var (
		selectors []string
		asJSON    bool
	)
	for _, arg := range args[1:] {
		switch {
		case arg == "--json":
			asJSON = true
		case strings.HasPrefix(arg, "-"):
			fmt.Fprintln(stderr, benchUsage)
			return 2
		default:
			selectors = append(selectors, arg)
		}
	}
	if len(selectors) != 2 {
		fmt.Fprintln(stderr, benchUsage)
		return 2
	}

	wd, err := os.Getwd()
	if err != nil {
		fmt.Fprintf(stderr, "spindle bench: %v\n", err)
		return 1
	}
	repo, err := gitx.Open(wd)
	if err != nil {
		fmt.Fprintln(stderr, "spindle bench: not inside a git repository")
		return 1
	}
	entries, malformed, err := metrics.ReadAll(repo.Root)
	if err != nil {
		fmt.Fprintf(stderr, "spindle bench: %v\n", err)
		return 1
	}
	if malformed > 0 {
		fmt.Fprintf(stderr, "spindle bench: skipped %d malformed line(s) in the metrics history\n", malformed)
	}

	a, err := Summarize(entries, selectors[0])
	if err != nil {
		fmt.Fprintf(stderr, "spindle bench: %v\n", err)
		return 1
	}
	b, err := Summarize(entries, selectors[1])
	if err != nil {
		fmt.Fprintf(stderr, "spindle bench: %v\n", err)
		return 1
	}

	if asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(map[string]Summary{"a": a, "b": b}); err != nil {
			fmt.Fprintf(stderr, "spindle bench: %v\n", err)
			return 1
		}
		return 0
	}
	fmt.Fprint(stdout, Compare(a, b))
	return 0
}
