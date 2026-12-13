package config

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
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
// configured model shows "-" in each empty column.
func modelRows(cfg *Config, sources []Source) []modelRow {
	layers := map[model.Role]string{}
	for _, s := range sources {
		if s.Harness == cfg.Harness {
			layers[s.Role] = s.Layer
		}
	}
	rows := make([]modelRow, 0, len(allRoles))
	for _, role := range allRoles {
		choice := cfg.ModelFor(role, nil)
		ladder := cfg.Ladder(role, nil)
		if ladder == nil {
			ladder = []string{}
		}
		rows = append(rows, modelRow{
			Role:   string(role),
			Model:  choice.Model,
			Effort: choice.Effort,
			Ladder: ladder,
			Source: layers[role],
		})
	}
	return rows
}

func writeText(w io.Writer, rows []modelRow) {
	for _, r := range rows {
		fmt.Fprintf(w, "%-18s %-16s %-8s %-40s %s\n",
			r.Role, dash(r.Model), dash(r.Effort), dash(strings.Join(r.Ladder, ">")), dash(r.Source))
	}
}

// startRows lists one row per risk tag, in model.RiskTags order: the
// effective start rung on the implementer ladder and the layer that set it.
// It mirrors graph.StartTier: a tag with no entry, or whose rung is not on the
// ladder, starts at rung 1, clamped to the ladder.
func startRows(cfg *Config) []startRow {
	ladder := cfg.Ladder(model.RoleImplementer, nil)
	var rows []startRow
	for _, tag := range model.RiskTags() {
		idx, layer := 1, "default"
		if name, ok := cfg.Escalation.Start[tag]; ok {
			layer = cfg.Escalation.layers[tag]
			if i := slices.Index(ladder, name); i >= 0 {
				idx = i
			}
		}
		rung := "-"
		if len(ladder) > 0 {
			rung = ladder[min(idx, len(ladder)-1)]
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
