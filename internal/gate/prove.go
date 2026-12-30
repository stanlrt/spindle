package gate

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/stanlrt/spindle/internal/gitx"
	"github.com/stanlrt/spindle/internal/trunk"
)

// setupLimit is the time that the setup command has.
const setupLimit = 30 * time.Minute

// Prover proves gates, each time in checkouts that it makes and removes.
type Prover struct {
	Trunk  *trunk.Trunk
	Runner Runner
	// Setup is the command that prepares a new checkout, or "".
	Setup string
	// Logs is the folder for the output of every command. Each gate gets a
	// folder of its own in it.
	Logs string
}

// Proof tells whether a gate finds what breaks its rule.
type Proof struct {
	// Key is the ProofKey for which the proof holds.
	Key string
	// Took is the run time on the unmodified commit.
	Took time.Duration
	// Faults says why the gate is not proven.
	Faults []string
	// Unknown lists the runs that said nothing about the gate. If there are no
	// faults, another try may prove it.
	Unknown []string
	// Left names what could not be removed, with the reason. It changes nothing
	// about the verdict, and is there beside an error too.
	Left []string
}

// Proven reports that the gate passed on the commit and failed on each plant.
func (p Proof) Proven() bool { return p.Key != "" && len(p.Faults)+len(p.Unknown) == 0 }

// clean names the unmodified checkout. No plant can have this name.
const clean = "_clean"

// Prove runs a gate on a clean checkout of the commit, where it must pass, and
// on one more for each plant, where it must fail. commit is a full object id.
// If the gate does not pass on the commit, the plants would show nothing, so
// they are not tried. An error is no verdict on the gate: the machine, git or
// the setup command failed.
func (p Prover) Prove(ctx context.Context, g Gate, commit string) (Proof, error) {
	if len(g.Plants) == 0 {
		return Proof{}, fmt.Errorf("gate %s has no plant", g.Name)
	}
	if err := os.MkdirAll(filepath.Join(p.Logs, g.Name), 0o700); err != nil {
		return Proof{}, err
	}
	entries, err := p.Trunk.Entries(ctx, commit)
	if err != nil {
		return Proof{}, err
	}
	var proof Proof
	in := func(name string, use func(Checkout) error) error {
		left, err := p.inCheckout(ctx, g, commit, name, use)
		if left != nil {
			proof.Left = append(proof.Left, left.Error())
		}
		return err
	}
	err = in(clean, func(c Checkout) error {
		versions, err := Versions(ctx, p.Runner, c, g, p.log(g, "versions"))
		if err != nil {
			return err
		}
		proof.Key = g.ProofKey(Facts{Entries: entries, Setup: p.Setup, Versions: versions, Env: os.LookupEnv})
		res, err := Run(ctx, p.Runner, c, g, p.log(g, clean))
		if err != nil {
			return err
		}
		proof.Took = res.Took
		proof.expect(Passed, "the unmodified commit", res)
		if len(res.Changed) > 0 {
			proof.Faults = append(proof.Faults, fmt.Sprintf("it changes its own inputs %q, so no result of it can be kept", res.Changed))
		}
		return nil
	})
	if err != nil {
		return Proof{Left: proof.Left}, err
	}
	if !proof.Proven() {
		return proof, nil
	}
	for _, plant := range g.Plants {
		err := in(plant.Name, func(c Checkout) error {
			planted, ok, err := p.plant(ctx, g, plant, c, &proof)
			if err != nil || !ok {
				return err
			}
			res, err := Run(ctx, p.Runner, planted, g, p.log(g, "plant-"+plant.Name))
			if err == nil {
				proof.expect(Failed, plant.String(), res)
			}
			return err
		})
		if err != nil {
			return Proof{Left: proof.Left}, err
		}
	}
	return proof, nil
}

func (p Plant) String() string { return fmt.Sprintf("the plant %q", p.Name) }

// expect adds a result that is not the wanted one. A command that was killed or
// could not start tells of this machine or of the check, not of the rule. So
// this is stricter than the outcome, by which such a run stops a change.
func (p *Proof) expect(want Outcome, where string, res Result) {
	text := fmt.Sprintf("on %s it %s: %s", where, res.Outcome, res.Why)
	const wayOut = "if that is how the check finds a broken rule, let the command end with exit code 1 instead"
	switch {
	case res.Outcome == Failed && res.Exit.killed():
		p.Unknown = append(p.Unknown, text+"; a signal says nothing about the rule; "+wayOut)
	case res.Outcome == Failed && res.Exit.notStarted():
		p.Unknown = append(p.Unknown, text+"; a shell gives this code when it cannot start a program; "+wayOut)
	case res.Outcome == want:
	case res.Outcome == CouldNotRun:
		p.Unknown = append(p.Unknown, text)
	default:
		p.Faults = append(p.Faults, text)
	}
}

func (p Prover) log(g Gate, name string) string { return filepath.Join(p.Logs, g.Name, name+".log") }

// removeLimit is the time to remove a checkout, also after ctx has ended.
const removeLimit = time.Minute

// inCheckout calls use with a new checkout of the commit after its setup, and
// removes the checkout. left says what could not be removed.
func (p Prover) inCheckout(ctx context.Context, g Gate, commit, name string, use func(Checkout) error) (left, err error) {
	repo := repoAt(p.Trunk.Dir())
	parent, err := os.MkdirTemp("", "spindle-gate-*")
	if err != nil {
		return nil, err
	}
	// Git names its record of a checkout after the last folder.
	dir := filepath.Join(parent, filepath.Base(parent))
	defer func() {
		if left == nil {
			left = removeAll(parent)
		}
	}()
	if _, err := repo.Git(ctx, "worktree", "add", "--quiet", "--detach", dir, commit); err != nil {
		return nil, err
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), removeLimit)
		defer cancel()
		// Git gives up at a read-only folder, so it gets only its record to remove.
		if left = removeAll(dir); left == nil {
			_, left = repo.Git(ctx, "worktree", "remove", "--force", dir)
		}
	}()
	if p.Setup != "" {
		log := p.log(g, "setup-"+name)
		exit, err := p.Runner.Run(ctx, Command{Line: p.Setup, Dir: dir, Limit: setupLimit, Log: log})
		if err == nil && (exit.TimedOut || exit.Code != 0) {
			err = errors.New(ended("the setup command", exit, log))
		}
		if err != nil {
			return nil, err
		}
	}
	return nil, use(Checkout{Dir: dir, Commit: commit})
}

// removeAll removes a folder, also if a command made a folder in it read-only.
func removeAll(dir string) error {
	if os.RemoveAll(dir) == nil {
		return nil
	}
	// Each folder is made writable before it is read. What cannot be changed
	// shows in the error of the second try.
	_ = filepath.WalkDir(dir, func(name string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			_ = os.Chmod(name, 0o700)
		}
		return nil
	})
	if err := os.RemoveAll(dir); err != nil {
		return fmt.Errorf("%s is left: %w", dir, err)
	}
	return nil
}

// plantAuthor signs the commit of a plant, which never leaves this machine
// unless the command of a gate sends it to another one.
var plantAuthor = []string{
	"GIT_AUTHOR_NAME=spindle", "GIT_AUTHOR_EMAIL=spindle@localhost",
	"GIT_COMMITTER_NAME=spindle", "GIT_COMMITTER_EMAIL=spindle@localhost",
}

// plant applies a plant and commits it in the checkout, on no branch. So the
// commit that a gate is told about has the plant too, also when the gate sends
// only its id to another machine. If the plant is of no use, it adds the reason
// to the proof and returns false.
func (p Prover) plant(ctx context.Context, g Gate, plant Plant, c Checkout, proof *Proof) (planted Checkout, ok bool, err error) {
	repo := repoAt(c.Dir)
	refuse := func(fault string) (Checkout, bool, error) {
		proof.Faults = append(proof.Faults, plant.String()+" "+fault)
		return c, false, nil
	}
	before, err := stage(ctx, repo)
	if err != nil {
		return c, false, err
	}
	if len(plant.Folder) > 0 {
		if ok, err := p.runPlant(ctx, g, plant, c, proof); err != nil || !ok {
			return c, false, err
		}
	} else if _, err := repo.RunInput(ctx, nil, plant.Patch, "apply", "--whitespace=nowarn", "-"); err != nil {
		if ctx.Err() != nil {
			return c, false, ctx.Err()
		}
		return refuse("does not apply: " + err.Error())
	}
	after, err := stage(ctx, repo)
	if err != nil {
		return c, false, err
	}
	changed, err := repo.DiffNames(ctx, before, after)
	if err != nil {
		return c, false, err
	}
	if fault := g.uselessPlant(changed); fault != "" {
		return refuse(fault)
	}
	out, err := repo.Run(ctx, plantAuthor, "commit-tree", after, "-p", c.Commit, "-m", "plant "+plant.Name)
	if err != nil {
		return c, false, err
	}
	commit := strings.TrimSpace(string(out))
	_, err = repo.Git(ctx, "reset", "--quiet", commit)
	return Checkout{Dir: c.Dir, Commit: commit}, err == nil, err
}

// stage puts all files of the checkout into its index and returns their tree.
// The checkout is a throwaway one, so its own index serves, and no other file
// appears beside those of the commit and the plant.
func stage(ctx context.Context, repo *gitx.Repo) (tree string, err error) {
	if _, err := repo.Git(ctx, "add", "-A"); err != nil {
		return "", err
	}
	return repo.Git(ctx, "write-tree")
}

// uselessPlant says why a failure after these changes would not show that the
// gate finds a break of its rule. It returns "" if it would.
func (g Gate) uselessPlant(changed []string) string {
	var owned []string
	covered := false
	for _, file := range changed {
		if matchAny(g.Owns, file) {
			owned = append(owned, file)
		} else if g.covers(file) {
			covered = true
		}
	}
	switch {
	case len(changed) == 0:
		return "changes nothing that git stores"
	case len(owned) > 0:
		return fmt.Sprintf("changes %q, which the gate owns, so a failure may come from a broken check; change only what the rule is about", owned)
	case !covered:
		return fmt.Sprintf("changes only %q, which no glob of the inputs matches, so the gate would never run for it", changed)
	}
	return ""
}

// runPlant runs the command of a plant in the checkout. Its files lie outside,
// or they would be part of the change. If the command does not succeed, it adds
// the reason to the proof and returns false.
func (p Prover) runPlant(ctx context.Context, g Gate, plant Plant, c Checkout, proof *Proof) (ok bool, err error) {
	dir, err := os.MkdirTemp("", "spindle-plant-*")
	if err != nil {
		return false, err
	}
	defer func() {
		if left := removeAll(dir); left != nil {
			proof.Left = append(proof.Left, left.Error())
		}
	}()
	for _, f := range plant.Folder {
		name := filepath.Join(dir, filepath.FromSlash(f.Path))
		if err := os.MkdirAll(filepath.Dir(name), 0o700); err != nil {
			return false, err
		}
		mode := os.FileMode(0o600)
		if f.Exec {
			mode = 0o700
		}
		if err := os.WriteFile(name, f.Data, mode); err != nil {
			return false, err
		}
	}
	log := p.log(g, "apply-"+plant.Name)
	line := "'" + strings.ReplaceAll(filepath.Join(dir, "run"), "'", `'\''`) + "'"
	exit, err := p.Runner.Run(ctx, Command{Line: line, Dir: c.Dir, Limit: limitFactor * g.Budget, Log: log})
	if err != nil {
		return false, err
	}
	text := plant.String() + " could not be applied: " + ended("its command", exit, log)
	switch {
	case exit.TimedOut || exit.killed():
		proof.Unknown = append(proof.Unknown, text)
	case exit.Code != 0:
		proof.Faults = append(proof.Faults, text)
	default:
		return true, nil
	}
	return false, nil
}
