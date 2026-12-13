// Package batches computes the parallel execution batches of a plan. It ports
// the legacy plan-batches script: leaves are layered by their dependencies,
// and each layer is split into file-disjoint batches. Edges come from the
// plan: a leaf that consumes a symbol depends on every leaf producing it.
package batches

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"slices"
	"sort"
	"strings"

	"github.com/stanlrt/spindle/internal/cli"
	"github.com/stanlrt/spindle/internal/config"
	"github.com/stanlrt/spindle/internal/gitx"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/plan"
)

// Result is the batch plan. Batches run in order; the tasks of one batch are
// mutually independent and write disjoint files. Splits holds one reason per
// file collision that forced a split, in the legacy wording without its
// indent.
type Result struct {
	Batches [][]model.TaskID `json:"batches"`
	Splits  []string         `json:"splits"`
}

// Compute returns the batch plan for p's leaves. It does not validate p; the
// caller validates first. A dependency cycle is still an error.
func Compute(p *plan.Plan) (Result, error) {
	leaves := p.Leaves()
	deps := Deps(p)

	layers, err := layer(leaves, deps)
	if err != nil {
		return Result{}, err
	}

	res := Result{Batches: [][]model.TaskID{}, Splits: []string{}}
	for _, l := range layers {
		subs, notes := splitLayer(l, p)
		res.Batches = append(res.Batches, subs...)
		res.Splits = append(res.Splits, notes...)
	}
	return res, nil
}

// Deps maps each leaf to the leaves producing a symbol it consumes, each list
// in plan order without duplicates. Leaves without producers have no entry.
func Deps(p *plan.Plan) map[model.TaskID][]model.TaskID {
	leaves := p.Leaves()
	deps := make(map[model.TaskID][]model.TaskID, len(leaves))
	for _, id := range leaves {
		consumed := p.Tasks[id].Consumes
		for _, prod := range leaves {
			if slices.ContainsFunc(p.Tasks[prod].Produces, func(sym string) bool { return slices.Contains(consumed, sym) }) {
				deps[id] = append(deps[id], prod)
			}
		}
	}
	return deps
}

// layer groups leaves into rounds: round k holds every leaf whose
// dependencies all sit in earlier rounds. Leaves keep document order.
func layer(leaves []model.TaskID, deps map[model.TaskID][]model.TaskID) ([][]model.TaskID, error) {
	done := map[model.TaskID]bool{}
	var layers [][]model.TaskID
	for len(done) < len(leaves) {
		var ready []model.TaskID
		for _, id := range leaves {
			if !done[id] && allDone(deps[id], done) {
				ready = append(ready, id)
			}
		}
		if len(ready) == 0 {
			var rest []string
			for _, id := range leaves {
				if !done[id] {
					rest = append(rest, string(id))
				}
			}
			sort.Strings(rest)
			return nil, fmt.Errorf("dependency cycle among: %s", strings.Join(rest, ", "))
		}
		for _, id := range ready {
			done[id] = true
		}
		layers = append(layers, ready)
	}
	return layers, nil
}

func allDone(ids []model.TaskID, done map[model.TaskID]bool) bool {
	for _, id := range ids {
		if !done[id] {
			return false
		}
	}
	return true
}

type subBatch struct {
	ids   []model.TaskID
	owner map[string]model.TaskID
}

// splitLayer greedily packs one layer into file-disjoint batches, in the
// order the legacy script uses: each task joins the first batch it does not
// collide with, and otherwise opens a new one.
func splitLayer(l []model.TaskID, p *plan.Plan) ([][]model.TaskID, []string) {
	var subs []*subBatch
	var notes []string
	for _, id := range l {
		// Compute does not validate: compare cleaned paths so "./a.go" and
		// "a.go" collide.
		files := cleanAll(p.Tasks[id].Files)
		joined := false
		for _, sb := range subs {
			clash := clashing(files, sb.owner)
			if len(clash) == 0 {
				sb.ids = append(sb.ids, id)
				for _, f := range files {
					sb.owner[f] = id
				}
				joined = true
				break
			}
			for _, f := range clash {
				notes = append(notes, fmt.Sprintf("%s and %s both write %s — split into separate batches", id, sb.owner[f], f))
			}
		}
		if !joined {
			sb := &subBatch{ids: []model.TaskID{id}, owner: map[string]model.TaskID{}}
			for _, f := range files {
				sb.owner[f] = id
			}
			subs = append(subs, sb)
		}
	}
	out := make([][]model.TaskID, len(subs))
	for i, sb := range subs {
		out[i] = sb.ids
	}
	return out, notes
}

func cleanAll(files []string) []string {
	out := make([]string, len(files))
	for i, f := range files {
		out[i] = path.Clean(f)
	}
	return out
}

// clashing returns the sorted, de-duplicated files that are already owned.
func clashing(files []string, owner map[string]model.TaskID) []string {
	var out []string
	for _, f := range files {
		if _, ok := owner[f]; ok && !slices.Contains(out, f) {
			out = append(out, f)
		}
	}
	slices.Sort(out)
	return out
}

// BatchesCommand is `spindle batches <plan.md> [--json]`. Exit codes: 0 ok,
// 1 I/O or repository error, 2 usage, 3 invalid plan.
func BatchesCommand() cli.Command {
	return cli.Command{
		Name:    "batches",
		Summary: "print the parallel batches of a plan's leaves",
		Run:     batchesMain,
	}
}

func batchesMain(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	asJSON := false
	var pos []string
	for _, a := range args {
		switch {
		case a == "--json":
			asJSON = true
		case strings.HasPrefix(a, "-"):
			fmt.Fprintln(stderr, "usage: spindle batches <plan.md> [--json]")
			return 2
		default:
			pos = append(pos, a)
		}
	}
	if len(pos) != 1 {
		fmt.Fprintln(stderr, "usage: spindle batches <plan.md> [--json]")
		return 2
	}

	wd, err := os.Getwd()
	if err != nil {
		fmt.Fprintf(stderr, "spindle batches: %v\n", err)
		return 1
	}
	repo, err := gitx.Open(wd)
	if err != nil {
		fmt.Fprintf(stderr, "spindle batches: %v\n", err)
		return 1
	}
	cfg, _, err := config.Load(repo.Root)
	if err != nil {
		fmt.Fprintf(stderr, "spindle batches: %v\n", err)
		return 1
	}

	p, err := plan.ParseFile(pos[0])
	if err != nil {
		fmt.Fprintf(stderr, "spindle batches: %v\n", err)
		if errors.Is(err, fs.ErrNotExist) {
			return 1
		}
		return 3
	}
	if errs := p.Validate(cfg.Thresholds.PlanLimits()); len(errs) > 0 {
		for _, e := range errs {
			fmt.Fprintf(stderr, "spindle batches: %v\n", e)
		}
		return 3
	}
	res, err := Compute(p)
	if err != nil {
		fmt.Fprintf(stderr, "spindle batches: %v\n", err)
		return 3
	}

	if asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(res); err != nil {
			fmt.Fprintf(stderr, "spindle batches: %v\n", err)
			return 1
		}
		return 0
	}
	for i, b := range res.Batches {
		ids := make([]string, len(b))
		for j, id := range b {
			ids[j] = string(id)
		}
		fmt.Fprintf(stdout, "batch %d: %s\n", i+1, strings.Join(ids, " "))
	}
	for _, s := range res.Splits {
		fmt.Fprintf(stdout, "split: %s\n", s)
	}
	return 0
}
