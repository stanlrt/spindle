package engine

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/stanlrt/spindle/internal/cli"
	"github.com/stanlrt/spindle/internal/config"
	"github.com/stanlrt/spindle/internal/gitx"
	"github.com/stanlrt/spindle/internal/jobs"
	"github.com/stanlrt/spindle/internal/metrics"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/plan"
	"github.com/stanlrt/spindle/internal/runbind"
	"github.com/stanlrt/spindle/internal/shellcheck"
	"github.com/stanlrt/spindle/internal/sizecheck"
	"github.com/stanlrt/spindle/internal/state"
	"github.com/stanlrt/spindle/internal/workspace"
)

func workspaceScratch(root string) (string, error) { return workspace.Scratch(root) }

// workspacePath is the local-mode artifacts directory of the main checkout.
func workspacePath(root string) (string, error) {
	hist, err := workspace.HistoryPath(root)
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(hist), "artifacts"), nil
}

func init() { jobs.RegisterRunRoot(runbind.Find) }

// cwdRoot returns the worktree root of the run the working directory drives:
// the run runbind.Find finds (the cwd repo's own unfinished run, else the
// caller's bound run), else the repository root of the working directory.
// The run commands use it, so they reach the bound run from any checkout.
func cwdRoot() (string, error) {
	wd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	// A sweep error from Find is housekeeping; a found run still counts.
	if root, ok, _ := runbind.Find(wd); ok {
		return root, nil
	}
	return cwdRootOf(wd)
}

// repoRoot returns the repository root of the working directory, ignoring
// any binding: a new run, artifact or plan check stays where it is asked.
func repoRoot() (string, error) {
	wd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	return cwdRootOf(wd)
}

// parseInterspersed parses flags that may follow positional arguments.
func parseInterspersed(fs *flag.FlagSet, args []string) ([]string, error) {
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		if fs.NArg() == 0 {
			return pos, nil
		}
		pos = append(pos, fs.Arg(0))
		args = fs.Args()[1:]
	}
}

// NewCommand is `spindle new [--quick] [--json] <type> <slug>`.
func NewCommand() cli.Command {
	return cli.Command{Name: "new", Summary: "print the artifact paths for a new change", Run: newMain}
}

func newMain(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("new", flag.ContinueOnError)
	fs.SetOutput(stderr)
	quick := fs.Bool("quick", false, "print the one-task plan path only")
	jsonOut := fs.Bool("json", false, "print JSON")
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		return 2
	}
	if len(pos) != 2 {
		fmt.Fprintln(stderr, "usage: spindle new [--quick] [--json] <type> <slug>")
		return 2
	}
	typ, slug := model.ChangeType(pos[0]), pos[1]
	if !typ.Valid() {
		fmt.Fprintf(stderr, "spindle new: type %q is not a kebab-case tag\n", pos[0])
		return 2
	}
	if !model.ValidSlug(slug) {
		fmt.Fprintf(stderr, "spindle new: slug %q is not kebab-case with at most five words\n", slug)
		return 2
	}
	root, err := repoRoot()
	if err != nil {
		fmt.Fprintf(stderr, "spindle new: %v\n", err)
		return 1
	}
	dir, planPath, err := NewArtifact(root, typ, slug, *quick, Options{})
	if err != nil {
		fmt.Fprintf(stderr, "spindle new: %v\n", err)
		var bt badTypeError
		if errors.As(err, &bt) {
			return 2
		}
		return 1
	}
	switch {
	case *quick && *jsonOut:
		writeJSON(stdout, map[string]string{"plan": planPath})
	case *quick:
		fmt.Fprintf(stdout, "plan: %s\n", planPath)
	case *jsonOut:
		writeJSON(stdout, map[string]string{"dir": dir, "spec": filepath.Join(dir, "spec.md"), "plan": planPath})
	default:
		fmt.Fprintf(stdout, "spec: %s\nplan: %s\n", filepath.Join(dir, "spec.md"), planPath)
	}
	return 0
}

func writeJSON(w io.Writer, v any) {
	b, _ := json.Marshal(v)
	fmt.Fprintln(w, string(b))
}

// badTypeError is a change type outside [commit] types; `new` exits 2 on it.
type badTypeError struct{ msg string }

func (e badTypeError) Error() string { return e.msg }

// NewArtifact computes (and creates) the change folder of a new change and
// returns it with the plan path. In quick mode it creates nothing and dir is
// empty.
func NewArtifact(root string, typ model.ChangeType, slug string, quick bool, o Options) (dir, planPath string, err error) {
	cfg, _, err := config.Load(root)
	if err != nil {
		return "", "", err
	}
	if !slices.Contains(cfg.Commit.Types, string(typ)) {
		return "", "", badTypeError{plan.TypeMsg(string(typ), cfg.Commit.Types)}
	}
	if quick {
		scratch, err := workspace.Scratch(root)
		if err != nil {
			return "", "", err
		}
		return "", filepath.Join(scratch, fmt.Sprintf("quick-%s-%s.md", typ, slug)), nil
	}
	day := o.now()
	base, err := artifactBase(root, cfg)
	if err != nil {
		return "", "", err
	}
	stem := day.Format("2006-01-02") + "-" + string(typ) + "-" + slug
	if existing := latestFolder(base, stem); existing != "" && !p2tracked(root, cfg, existing) && !usedByRun(root, filepath.Join(existing, "plan.md")) {
		return existing, filepath.Join(existing, "plan.md"), nil
	}
	dir, err = workspace.ArtifactDir(root, cfg.Artifacts, day, typ, slug)
	if err != nil {
		return "", "", err
	}
	return dir, filepath.Join(dir, "plan.md"), nil
}

// latestFolder returns the stem folder with the highest -N suffix in base.
func latestFolder(base, stem string) string {
	ents, err := os.ReadDir(base)
	if err != nil {
		return ""
	}
	re := regexp.MustCompile(`^` + regexp.QuoteMeta(stem) + `(?:-(\d+))?$`)
	best, bestN := "", 0
	for _, e := range ents {
		m := re.FindStringSubmatch(e.Name())
		if m == nil || !e.IsDir() {
			continue
		}
		n := 1
		if m[1] != "" {
			n, _ = strconv.Atoi(m[1])
		}
		if n > bestN {
			best, bestN = e.Name(), n
		}
	}
	if best == "" {
		return ""
	}
	return filepath.Join(base, best)
}

// p2tracked reports that git tracks a file of the folder (commit mode only;
// the local folder lives in an ignored directory).
func p2tracked(root string, cfg *config.Config, dir string) bool {
	if cfg.Artifacts.Mode != "commit" {
		return false
	}
	rel, err := filepath.Rel(root, dir)
	if err != nil {
		return false
	}
	repo, err := gitx.Open(root)
	if err != nil {
		return false
	}
	out, err := repo.Run(context.Background(), literalEnv, "ls-files", "--", filepath.ToSlash(rel))
	return err != nil || strings.TrimSpace(string(out)) != ""
}

// usedByRun reports that the active run or a run in history has plan as its
// plan path.
func usedByRun(root, plan string) bool {
	if st, err := state.Active(root); err == nil {
		if rs, err := st.Load(); err == nil && rs.PlanPath == plan {
			return true
		}
	}
	sums, _, err := metrics.ReadRunSummaries(root)
	if err != nil {
		return false
	}
	return slices.ContainsFunc(sums, func(s metrics.RunSummary) bool { return s.PlanPath == plan })
}

// PlanCommand is `spindle plan <subcommand>`; its only subcommand is check.
func PlanCommand() cli.Command {
	check := PlanCheckCommand()
	return cli.Command{Name: "plan", Summary: "plan tools: plan check [--quick] <plan.md>",
		Run: func(ctx context.Context, args []string, stdout, stderr io.Writer) int {
			if len(args) == 0 || args[0] != check.Name {
				fmt.Fprintln(stderr, "usage: spindle plan check [--quick] <plan.md>")
				return 2
			}
			return check.Run(ctx, args[1:], stdout, stderr)
		}}
}

// PlanCheckCommand is `spindle plan check [--quick] <plan.md>`.
func PlanCheckCommand() cli.Command {
	return cli.Command{Name: "check", Summary: "parse and validate a plan", Run: planCheckMain}
}

func planCheckMain(_ context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("check", flag.ContinueOnError)
	fs.SetOutput(stderr)
	quick := fs.Bool("quick", false, "check a one-task quick plan, which needs no spec (as spindle start --quick)")
	if err := fs.Parse(args); err != nil || fs.NArg() != 1 {
		fmt.Fprintln(stderr, "usage: spindle plan check [--quick] <plan.md>")
		return 2
	}
	path := fs.Arg(0)
	root, err := repoRoot()
	if err != nil {
		root, _ = os.Getwd()
	}
	cfg, _, err := config.Load(root)
	if err != nil {
		fmt.Fprintf(stderr, "spindle plan check: %v\n", err)
		return 1
	}
	pl, err := plan.ParseFile(path)
	if err != nil {
		fmt.Fprintln(stdout, err)
		return 3
	}
	problems := 0
	say := func(line int, format string, a ...any) {
		fmt.Fprintf(stdout, "%s:%d: %s\n", path, line, fmt.Sprintf(format, a...))
	}
	for _, e := range planProblems(pl, cfg.PlanLimits()) {
		line := 1
		var pr *plan.Problem
		if errors.As(e, &pr) && len(pr.Tasks) > 0 {
			if t := pl.Tasks[pr.Tasks[0]]; t != nil {
				line = t.HeadingLine
			}
		}
		say(line, "%s", e.Error())
		problems++
	}
	if *quick && len(pl.Tasks) != 1 {
		say(1, "quick mode needs a one-task plan; this plan has %d tasks", len(pl.Tasks))
		problems++
	}
	// CheckSpec's messages carry their own file and line, so they print as is.
	for _, e := range plan.CheckSpec(root, pl, *quick) {
		fmt.Fprintln(stdout, e.Error())
		problems++
	}
	for _, id := range pl.Leaves() {
		t := pl.Tasks[id]
		v := sizecheck.Leaf(root, t, cfg)
		if len(pl.Tasks) == 1 {
			v = sizecheck.Quick(root, t, cfg)
		}
		for _, r := range v.Reasons {
			say(t.HeadingLine, "task %s: %s", id, r)
			problems++
		}
	}
	if abs, err := filepath.Abs(path); err == nil {
		if base, err := artifactBase(root, cfg); err == nil {
			if err := checkFolderName(base, abs, pl); err != nil {
				say(1, "%s", err)
				problems++
			}
		}
	}
	for _, id := range pl.Leaves() {
		t := pl.Tasks[id]
		if !t.RiskDeclared {
			say(t.HeadingLine, "task %s: no risk key (write risk = [] for none)", id)
		}
		if slices.Contains(t.Risk, model.RiskDataMigration) {
			say(t.HeadingLine, "task %s: data-migration is derived; remove it", id)
		}
	}
	if problems > 0 {
		return 3
	}
	fmt.Fprintf(stdout, "ok: %d tasks, %d leaves\n", len(pl.Tasks), len(pl.Leaves()))
	return 0
}

// cwdRootOf resolves dir to its repository root.
func cwdRootOf(dir string) (string, error) {
	repo, err := gitx.Open(dir)
	if err != nil {
		return "", err
	}
	return repo.Root, nil
}

// commandProblems refuses the plan command fields the run line cannot run
// as the plan means them (R12): a test or integration_test with a pipe, since
// a pipe's status is its last stage's, and one that runs flock anywhere but
// as a leading `flock <abs path>`, which spindle run --exclusive replaces.
// Each problem names its task, so plan check and start print its line.
func commandProblems(pl *plan.Plan) []error {
	var errs []error
	for _, id := range pl.Order {
		t := pl.Tasks[id]
		for _, f := range []struct{ field, cmd string }{{"test", t.Test}, {"integration_test", t.IntegrationTest}} {
			if msg := commandProblem(f.field, f.cmd); msg != "" {
				errs = append(errs, &plan.Problem{Tasks: []model.TaskID{id}, Msg: fmt.Sprintf("task %s: %s", id, msg)})
			}
		}
	}
	return errs
}

// commandProblem is the problem with one plan command, "" when it is fine.
func commandProblem(field, cmd string) string {
	if cmd == "" {
		return ""
	}
	if piped, err := shellcheck.HasPipe(cmd); err == nil && piped {
		return field + " pipes its output: a pipeline exits with its last stage's status, so a failing command can pass. Remove the pipe; spindle logs shows the output"
	}
	if ok, err := shellcheck.FlockAllowed(cmd); err == nil && !ok {
		return field + " runs flock outside a leading `flock <abs path>`: start the command with flock and an absolute lock path, or drop flock, since spindle run --exclusive takes the lock"
	}
	return ""
}
