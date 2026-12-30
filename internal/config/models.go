package config

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/stanlrt/spindle/internal/cli"
	"github.com/stanlrt/spindle/internal/gitx"
	"github.com/stanlrt/spindle/internal/model"
)

// allRoles lists every role in the order spindle models prints them.
var allRoles = []model.Role{
	model.RoleImplementer,
	model.RoleFixer,
	model.RolePlanReviewer,
	model.RoleTaskReviewer,
	model.RoleFinalReviewer,
	model.RoleRefactorReviewer,
	model.RoleUIText,
	model.RoleUIVision,
	model.RolePlanConsultant,
	model.RoleController,
}

// modelRow is one role as spindle models shows it.
type modelRow struct {
	Role   string   `json:"role"`
	Tier   string   `json:"tier"`
	Model  string   `json:"model"`
	Effort string   `json:"effort"`
	Ladder []string `json:"ladder"`
	Source string   `json:"source"`
}

// startRow is one risk tag's effective start rung as spindle models shows it.
type startRow struct {
	Tag    string `json:"tag"`
	Rung   string `json:"rung"`
	Source string `json:"source"`
}

// modelsOutput is the --json document: one row per role and one per risk tag.
type modelsOutput struct {
	Roles  []modelRow `json:"roles"`
	Starts []startRow `json:"starts"`
}

// ModelsCommand is `spindle models [--json]`: the effective model per role,
// its escalation ladder and the config layer that set it.
func ModelsCommand() cli.Command {
	return cli.Command{
		Name:    "models",
		Summary: "show the effective model per role and the config layer that set it",
		Run:     modelsMain,
	}
}

func modelsMain(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	asJSON := false
	switch {
	case len(args) == 0:
	case len(args) == 1 && args[0] == "--json":
		asJSON = true
	default:
		fmt.Fprintln(stderr, "usage: spindle models [--json]")
		return 2
	}

	wd, err := os.Getwd()
	if err != nil {
		fmt.Fprintf(stderr, "spindle models: %v\n", err)
		return 1
	}
	repo, err := gitx.Open(wd)
	if err != nil {
		fmt.Fprintf(stderr, "spindle models: %v\n", err)
		return 1
	}
	cfg, sources, err := Load(repo.Root)
	if err != nil {
		fmt.Fprintf(stderr, "spindle models: %v\n", err)
		return 1
	}
	for _, w := range cfg.Warnings {
		fmt.Fprintf(stderr, "spindle models: warning: %s\n", w)
	}

	rows := modelRows(cfg, sources)
	if asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(modelsOutput{Roles: rows, Starts: startRows(cfg)}); err != nil {
			fmt.Fprintf(stderr, "spindle models: %v\n", err)
			return 1
		}
		return 0
	}
	writeText(stdout, rows)
	writeStarts(stdout, cfg)
	return 0
}

// modelRows builds one row per role for the effective harness. A role with no
// configured tier shows "-" in each empty column.
func modelRows(cfg *Config, sources []Source) []modelRow {
	layers := map[model.Role]string{}
	for _, s := range sources {
		layers[s.Role] = s.Layer
	}
	rows := make([]modelRow, 0, len(allRoles))
	for _, role := range allRoles {
		base := cfg.Resolve(role, nil, 0)
		rows = append(rows, modelRow{
			Role:   string(role),
			Tier:   base.Tier,
			Model:  base.Model,
			Effort: base.Effort,
			Ladder: ladderModels(cfg, role),
			Source: layers[role],
		})
	}
	return rows
}

// ladderModels lists the model of each rung on the role's ladder; the advisor
// rung shows as "advisor". It is never nil.
func ladderModels(cfg *Config, role model.Role) []string {
	ladder := cfg.Ladder(role, nil)
	out := make([]string, len(ladder))
	for i, rung := range ladder {
		if rung == AdvisorRung {
			out[i] = rung
			continue
		}
		out[i] = cfg.Resolve(role, nil, i).Model
	}
	return out
}

func writeText(w io.Writer, rows []modelRow) {
	for _, r := range rows {
		fmt.Fprintf(w, "%-18s %-7s %-16s %-8s %-30s %s\n",
			r.Role, dash(r.Tier), dash(r.Model), dash(r.Effort), dash(strings.Join(r.Ladder, ">")), dash(r.Source))
	}
}

// startRows lists one row per risk tag, in model.RiskTags order: the
// effective start rung on the implementer ladder, as its model name or
// "advisor", and the layer that set it.
func startRows(cfg *Config) []startRow {
	ladder := cfg.Ladder(model.RoleImplementer, nil)
	models := ladderModels(cfg, model.RoleImplementer)
	var rows []startRow
	for _, tag := range model.RiskTags() {
		layer := "default"
		if _, ok := cfg.Escalation.Start[tag]; ok {
			layer = cfg.Escalation.layers[tag]
		}
		rung := "-"
		if len(ladder) > 0 {
			rung = models[cfg.StartTier([]model.RiskTag{tag}, nil)]
		}
		rows = append(rows, startRow{Tag: string(tag), Rung: rung, Source: layer})
	}
	return rows
}

func writeStarts(w io.Writer, cfg *Config) {
	for _, r := range startRows(cfg) {
		fmt.Fprintf(w, "start %s: %s (%s)\n", r.Tag, r.Rung, r.Source)
	}
}

func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}
