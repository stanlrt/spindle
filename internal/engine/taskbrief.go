package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/stanlrt/spindle/internal/cli"
	"github.com/stanlrt/spindle/internal/config"
	"github.com/stanlrt/spindle/internal/gitx"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/plan"
	"github.com/stanlrt/spindle/internal/review"
	"github.com/stanlrt/spindle/internal/workspace"
)

// errTaskNotFound is returned by taskBrief when the plan has no such task.
var errTaskNotFound = errors.New("task not found")

// specRefRe matches a spec requirement id such as R5 or R12.
var specRefRe = regexp.MustCompile(`\bR[0-9]+\b`)

// taskBrief renders the brief for task id: the plan's header lines, the spec
// path when the task's section names a spec requirement id (R10), one
// heading line per ancestor, the task's section, a Context section when
// extra is set, and the configured instruction files (names) that govern the
// task's files. r nil (no git repository) leaves out the instruction files
// and keeps the spec path as the plan gives it.
func taskBrief(ctx context.Context, r *gitx.Repo, p *plan.Plan, id model.TaskID, extra string, names []string) (string, error) {
	t, ok := p.Tasks[id]
	if !ok {
		return "", fmt.Errorf("%w: %s", errTaskNotFound, id)
	}

	var parts []string
	header := planHeader(p.Preamble)
	if p.SpecPath != "" && specRefRe.MatchString(t.Section) {
		spec := p.SpecPath
		if r != nil && !filepath.IsAbs(spec) {
			spec = filepath.Join(r.Root, spec)
		}
		header = strings.TrimLeft(header+"\nSpec: "+spec, "\n")
	}
	if header != "" {
		parts = append(parts, header)
	}
	var ancestors []string
	for a := t.Parent; a != ""; a = p.Tasks[a].Parent {
		ancestors = append([]string{firstLine(p.Tasks[a].Section)}, ancestors...)
	}
	if len(ancestors) > 0 {
		parts = append(parts, strings.Join(ancestors, "\n"))
	}
	parts = append(parts, trimBlock(t.Section))

	if strings.TrimSpace(extra) != "" {
		parts = append(parts, "## Context\n\n"+trimBlock(extra))
	}

	if r != nil && len(t.Files) > 0 {
		files, err := review.InstructionFiles(ctx, r, "", t.Files, names)
		if err != nil {
			return "", fmt.Errorf("brief: instruction files: %w", err)
		}
		if sec := review.RenderInstructions(files); sec != "" {
			parts = append(parts, trimBlock(sec))
		}
	}
	return strings.Join(parts, "\n\n") + "\n", nil
}

// planHeader returns the plan's title line and its **Goal:** line, when
// present, from the preamble.
func planHeader(preamble string) string {
	var title, goal string
	for _, line := range strings.Split(preamble, "\n") {
		switch {
		case title == "" && strings.HasPrefix(line, "# "):
			title = line
		case goal == "" && strings.HasPrefix(line, "**Goal:**"):
			goal = line
		}
	}
	var out []string
	for _, s := range []string{title, goal} {
		if s != "" {
			out = append(out, s)
		}
	}
	return strings.Join(out, "\n")
}

// firstLine returns the first line of s, the heading of a task section.
func firstLine(s string) string {
	line, _, _ := strings.Cut(s, "\n")
	return line
}

// trimBlock drops the trailing newlines of a block so blocks join cleanly.
func trimBlock(s string) string {
	return strings.TrimRight(s, "\n")
}

// BriefCommand is `spindle brief [--print-path] PLAN TASK_ID [OUTFILE]`.
func BriefCommand() cli.Command {
	return cli.Command{
		Name:    "brief",
		Summary: "write one plan task's brief",
		Run:     briefMain,
	}
}

const briefUsage = "usage: spindle brief [--print-path] PLAN TASK_ID [OUTFILE]"

func briefMain(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	printPath := false
	if len(args) > 0 && args[0] == "--print-path" {
		printPath = true
		args = args[1:]
	}
	if len(args) < 2 || len(args) > 3 {
		fmt.Fprintln(stderr, briefUsage)
		return 2
	}
	planPath, id := args[0], model.TaskID(args[1])
	if _, err := os.Stat(planPath); errors.Is(err, fs.ErrNotExist) {
		fmt.Fprintf(stderr, "spindle brief: no such plan file: %s\n", planPath)
		return 2
	} else if err != nil {
		fmt.Fprintf(stderr, "spindle brief: plan file %s: %v\n", planPath, err)
		return 2
	}

	p, err := plan.ParseFile(planPath)
	if err != nil {
		fmt.Fprintf(stderr, "spindle brief: %v\n", err)
		return 1
	}
	wd, err := os.Getwd()
	if err != nil {
		fmt.Fprintf(stderr, "spindle brief: %v\n", err)
		return 1
	}
	repo, err := gitx.Open(wd)
	if err != nil {
		repo = nil // not in a repository: the brief has no instruction section
	}

	var names []string
	if repo != nil {
		cfg, _, err := config.Load(repo.Root)
		if err != nil {
			fmt.Fprintf(stderr, "spindle brief: load config: %v\n", err)
			return 1
		}
		names = cfg.Review.InstructionFiles
	}
	text, err := taskBrief(ctx, repo, p, id, "", names)
	if errors.Is(err, errTaskNotFound) {
		fmt.Fprintf(stderr, "spindle brief: task %s not found in %s\n", id, planPath)
		return 3
	}
	if err != nil {
		fmt.Fprintf(stderr, "spindle brief: %v\n", err)
		return 1
	}

	out, err := briefOutPath(wd, repo, id, args)
	if err != nil {
		fmt.Fprintf(stderr, "spindle brief: %v\n", err)
		return 1
	}
	if err := os.WriteFile(out.file, []byte(text), 0o644); err != nil {
		fmt.Fprintf(stderr, "spindle brief: write %s: %v\n", out.file, err)
		return 1
	}
	if printPath {
		fmt.Fprintln(stdout, out.abs)
		return 0
	}
	fmt.Fprintf(stdout, "wrote %s: %d lines\n", out.file, strings.Count(text, "\n"))
	return 0
}

// briefOut is where the brief is written: file as the user gave it (or the
// default), abs as an absolute path.
type briefOut struct {
	file, abs string
}

// briefOutPath resolves the OUTFILE argument, or the default
// <scratch>/task-<id>-brief.md when none is given.
func briefOutPath(wd string, repo *gitx.Repo, id model.TaskID, args []string) (briefOut, error) {
	file := ""
	if len(args) == 3 {
		file = args[2]
	} else {
		root := wd
		if repo != nil {
			root = repo.Root
		}
		scratch, err := workspace.Scratch(root)
		if err != nil {
			return briefOut{}, err
		}
		file = filepath.Join(scratch, fmt.Sprintf("task-%s-brief.md", id))
	}
	abs := file
	if !filepath.IsAbs(file) {
		abs = filepath.Join(wd, file)
	}
	return briefOut{file: file, abs: filepath.Clean(abs)}, nil
}
