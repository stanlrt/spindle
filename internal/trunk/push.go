package trunk

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strings"

	"github.com/stanlrt/spindle/internal/task"
)

// rejection is a push that did not change the ref on the server.
type rejection struct {
	// byServer is false when git itself saw that the ref had moved.
	byServer bool
	reason   string
}

func (r *rejection) Error() string { return r.reason }

// locked tells that another push held the ref on the server at that moment.
func (r *rejection) locked() bool {
	return r.byServer && (strings.Contains(r.reason, "cannot lock ref") || strings.Contains(r.reason, "failed to update ref"))
}

// push makes one ref on the remote point to the commit, or deletes the ref when
// commit is empty. The error is a *rejection, *RefusedError, *HookError or
// ErrNoAnswer. Success means only that some server took the push: see elsewhere.
func (t *Trunk) push(ctx context.Context, ref, commit string, options ...string) error {
	// A remote that is set up as a mirror takes no single refs. Submodules are
	// the user's to push.
	args := []string{"-c", "remote." + t.Remote + ".mirror=false", "push", "--porcelain", "--no-follow-tags", "--recurse-submodules=no"}
	out, err := t.repo.Run(ctx, serverEnv, append(append(args, options...), t.Remote, commit+":"+ref)...)
	for line := range strings.Lines(string(out)) {
		// a flag, both refs and the result, with tabs between them
		col := strings.SplitN(strings.TrimRight(line, "\r\n"), "\t", 3)
		if len(col) != 3 || !strings.HasSuffix(col[1], ":"+ref) {
			continue
		}
		switch {
		case col[0] != "!" && err == nil:
			return nil
		case strings.HasPrefix(col[2], "[remote failure]"):
			return fmt.Errorf("%w: %s", ErrNoAnswer, col[2])
		case col[0] == "!":
			return &rejection{byServer: strings.HasPrefix(col[2], "[remote rejected]"), reason: col[2] + serverWords(err)}
		}
	}
	switch {
	case err == nil:
		return fmt.Errorf("trunk: git push succeeded without a word about %s: %q", ref, out)
	case t.stoppedByHook(ctx, err):
		return &HookError{Hook: "pre-push", Reason: hookWords(out, err)}
	}
	return explain(ctx, err)
}

// maxHookOutput limits the part of a hook's stdout in an error. Its end tells the
// most, as with the output of a test runner.
const maxHookOutput = 1000

// hookWords returns what a hook said before it stopped git. Git passes on its
// stdout, which has the reason for many tools, and its stderr.
func hookWords(out []byte, err error) string {
	words := []rune(strings.Join(strings.Fields(string(out)), " "))
	if len(words) > maxHookOutput {
		words = append([]rune("..."), words[len(words)-maxHookOutput:]...)
	}
	return strings.TrimSpace(string(words) + " " + gitWords(err))
}

// serverWords returns what the server said in the error of a push, or "".
func serverWords(err error) string {
	if err == nil {
		return ""
	}
	_, words, ok := strings.Cut(err.Error(), " remote: ")
	if !ok {
		return ""
	}
	words, _, _ = strings.Cut(words, " error: failed to push")
	return ": " + words
}

// elsewhere is the error for a push that arrived, or was judged, at a place
// other than the one that is fetched from. The settings alone do not show that:
// two different addresses may well lead to the same repository.
func (t *Trunk) elsewhere() error {
	return &SetupError{
		"a push to " + t.Remote + " does not reach the repository that git fetches from it",
		"compare the two addresses that git remote -v prints; this removes a separate address for pushes: git config --unset-all remote." + t.Remote + ".pushurl",
	}
}

// fallbackPrefix names the branches for commits that could not go to trunk.
const fallbackPrefix = "spindle-change/"

// refused offers a commit, which the server does not take on trunk, on a branch
// of its own and reports both. The name comes from the content, so a repeated
// call finds the branch of the first one.
func (t *Trunk) refused(ctx context.Context, commit, reason string) error {
	content, err := t.repo.Git(ctx, "rev-parse", commit+"^", commit+"^{tree}")
	if err != nil {
		return err
	}
	branch := fallbackPrefix + fmt.Sprintf("%x", sha256.Sum256([]byte(content)))[:12]
	err = t.setBranch(ctx, branch, commit, func(string) (bool, error) { return true, nil })
	if err != nil {
		return fmt.Errorf("%w; the branch for a pull request failed too: %w", &RefusedError{Reason: reason}, err)
	}
	return &RefusedError{Reason: reason, Branch: branch}
}

// TakenError means that a candidate branch holds a commit that this repository
// did not publish and that is not on trunk, such as a fix that a person pushed
// to the pull request.
type TakenError struct{ Remote, Branch, Commit string }

func (e *TakenError) Error() string {
	return fmt.Sprintf("the branch %s on %s holds the commit %s, which spindle did not publish and which is not on trunk; save that commit if it matters, then delete the branch: git push %[2]s --delete %[1]s",
		e.Branch, e.Remote, e.Commit)
}

// keptPrefix holds a ref <id>/<commit> for each candidate that was pushed. A
// ref exists before its push starts and stays until the task is closed. So git
// keeps the commit for later merges, and spindle knows its own commits on the
// remote, also when an interrupted push arrives late.
const (
	keptPrefix      = "refs/spindle/candidate/"
	keptGroupPrefix = "refs/spindle/group/"
)

// kept returns the commits that spindle pushed as candidates of the task.
func (t *Trunk) kept(ctx context.Context, id string) ([]string, error) {
	return t.keptUnder(ctx, keptPrefix, id)
}

func (t *Trunk) keptUnder(ctx context.Context, prefix, id string) ([]string, error) {
	out, err := t.repo.Git(ctx, "for-each-ref", "--format=%(objectname)", prefix+id+"/")
	return strings.Fields(out), err
}

// keep records commit under refs/spindle/candidate/<id>/<commit>.
func (t *Trunk) keep(ctx context.Context, id, commit string) error {
	return t.keepUnder(ctx, keptPrefix, id, commit)
}

// keepUnder records commit under prefix+id+"/"+commit. Concurrent
// ref mutations serialize per Trunk instance and retry transient git lock races.
func (t *Trunk) keepUnder(ctx context.Context, prefix, id, commit string) error {
	ref := prefix + id + "/" + commit
	for try := 1; ; try++ {
		t.refMu.Lock()
		_, err := t.repo.Run(ctx, []string{"LC_ALL=C"}, "update-ref", ref, commit)
		t.refMu.Unlock()
		if err == nil {
			return nil
		}
		if ctx.Err() != nil || !isTransientRefLockErr(err) || try >= fetchTries {
			return err
		}
		if waitErr := transientBackoff(ctx, try); waitErr != nil {
			return waitErr
		}
	}
}

// forget drops the refs of all candidates of the task.
func (t *Trunk) forget(ctx context.Context, id string) error {
	return t.forgetUnder(ctx, keptPrefix, id)
}

// forgetUnder drops the refs of all candidates under prefix+id.
func (t *Trunk) forgetUnder(ctx context.Context, prefix, id string) error {
	for try := 1; ; try++ {
		t.refMu.Lock()
		commits, err := t.keptUnder(ctx, prefix, id)
		if err == nil && len(commits) > 0 {
			var input strings.Builder
			for _, c := range commits {
				fmt.Fprintf(&input, "delete %s%s/%s\n", prefix, id, c)
			}
			_, err = t.repo.RunInput(ctx, []string{"LC_ALL=C"}, []byte(input.String()), "update-ref", "--stdin")
		}
		t.refMu.Unlock()
		if err == nil {
			return nil
		}
		if ctx.Err() != nil || !isTransientRefLockErr(err) || try >= fetchTries {
			return err
		}
		if waitErr := transientBackoff(ctx, try); waitErr != nil {
			return waitErr
		}
	}
}

// PushBranch makes the candidate branch of a task or group on the remote point
// to the commit, in place of an earlier candidate. It may be repeated. It never
// overwrites work of anybody else: the error is then a *TakenError. Other errors
// are a *RefusedError, *HookError, *SetupError or ErrNoAnswer.
func (t *Trunk) PushBranch(ctx context.Context, branch, commit string) error {
	prefix, id, _, err := candidateOf(branch)
	if err != nil {
		return err
	}
	if err := t.keepUnder(ctx, prefix, id, commit); err != nil {
		return err
	}
	return t.setBranch(ctx, branch, commit, t.mayGo(ctx, prefix, id, branch, false))
}

// DeleteBranch removes the candidate branch of a task or group from the remote.
// It may be repeated. Its errors are those of PushBranch. Once the task (or all
// tasks in the group) is closed on the local copy of trunk, it also drops the
// refs of the candidates.
func (t *Trunk) DeleteBranch(ctx context.Context, branch string) error {
	prefix, id, isGroup, err := candidateOf(branch)
	if err != nil {
		return err
	}
	if err := t.setBranch(ctx, branch, "", t.mayGo(ctx, prefix, id, branch, true)); err != nil {
		return err
	}
	if isGroup {
		state, err := t.Read(ctx, t.ref())
		if err != nil {
			return err
		}
		for _, f := range state.Folders {
			if tk, _ := task.Parse(f); tk.Group == id {
				return nil
			}
		}
		return t.forgetUnder(ctx, prefix, id)
	}
	// An old copy of trunk still has the folder, and the refs then stay.
	if folder, err := t.list(ctx, t.ref(), tasksDir+"/"+id); err != nil || len(folder) > 0 {
		return err
	}
	return t.forgetUnder(ctx, prefix, id)
}

func candidateOf(branch string) (prefix, id string, isGroup bool, err error) {
	if id, ok := CandidateID(branch); ok && id != "" {
		return keptPrefix, id, false, nil
	}
	if group, ok := GroupCandidateID(branch); ok && group != "" {
		return keptGroupPrefix, group, true, nil
	}
	return "", "", false, fmt.Errorf("trunk: %q is no branch that spindle may overwrite", branch)
}

// mayGo is the only rule for what spindle may remove from a candidate branch: a
// commit that it pushed itself, or one that is on trunk already.
func (t *Trunk) mayGo(ctx context.Context, prefix, id, branch string, deleting bool) func(string) (bool, error) {
	return func(tip string) (bool, error) {
		commits, err := t.keptUnder(ctx, prefix, id)
		if err != nil || slices.Contains(commits, tip) {
			return false, err
		}
		landed, err := t.onTrunk(ctx, tip)
		if err != nil || landed {
			return false, err
		}
		// A concurrent DeleteBranch on a closed task may have deleted the
		// remote branch and forgotten our local kept refs after setBranch read
		// tip. Re-check the remote before reporting TakenError.
		ref := "refs/heads/" + branch
		refs, rerr := t.remoteRefs(ctx, ref)
		if rerr != nil {
			return false, rerr
		}
		cur := refs[ref]
		if cur == "" && deleting {
			return true, nil
		}
		if cur != tip {
			// tip is stale; let setBranch's force-with-lease reject and re-read.
			return false, nil
		}
		return false, &TakenError{Remote: t.Remote, Branch: branch, Commit: tip}
	}
}

// setBranch moves a branch on the remote, or deletes it when commit is empty.
// When the branch has another commit, found judges that one: the call is done,
// fails, or replaces it. The lease holds the push to the commit that was judged.
// A branch that moved meanwhile is judged again.
func (t *Trunk) setBranch(ctx context.Context, branch, commit string, found func(tip string) (done bool, err error)) error {
	ref := "refs/heads/" + branch
	var last *rejection // nil after a push that some server took
	var lastTip string
	for try := 0; ; try++ {
		refs, err := t.remoteRefs(ctx, ref)
		if err != nil {
			return err
		}
		tip := refs[ref]
		if tip == commit {
			return nil
		}
		if tip != "" {
			if done, err := found(tip); done || err != nil {
				return err
			}
		}
		if try > 0 && tip == lastTip && (last == nil || !last.byServer) {
			return t.elsewhere()
		}
		if last != nil && (try > retries || tip == lastTip && !last.locked()) {
			return &RefusedError{Reason: last.reason}
		}
		if try > retries {
			return fmt.Errorf("%w: %s changed after every push", ErrNoAnswer, branch)
		}
		last, lastTip = nil, tip
		err = t.push(ctx, ref, commit, "--force-with-lease="+ref+":"+tip)
		if err != nil && !errors.As(err, &last) {
			return err
		}
		if last != nil && last.locked() {
			if err := pause(ctx, try); err != nil {
				return err
			}
		}
	}
}

// Candidates asks the remote for the candidate branches and returns the commit
// of each task that has one.
func (t *Trunk) Candidates(ctx context.Context) (map[string]string, error) {
	refs, err := t.remoteRefs(ctx, "refs/heads/"+candidatePrefix+"*")
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for ref, commit := range refs {
		if id, ok := CandidateID(strings.TrimPrefix(ref, "refs/heads/")); ok {
			out[id] = commit
		}
	}
	return out, nil
}

// GroupCandidates asks the remote for the grouped candidate branches and
// returns the commit of each group that has one.
func (t *Trunk) GroupCandidates(ctx context.Context) (map[string]string, error) {
	refs, err := t.remoteRefs(ctx, "refs/heads/"+groupCandidatePrefix+"*")
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for ref, commit := range refs {
		if group, ok := GroupCandidateID(strings.TrimPrefix(ref, "refs/heads/")); ok {
			out[group] = commit
		}
	}
	return out, nil
}

// remoteRefs asks the remote for the refs that match a pattern and returns the
// commit of each.
func (t *Trunk) remoteRefs(ctx context.Context, pattern string) (map[string]string, error) {
	out, err := t.server(ctx, "ls-remote", t.Remote, pattern)
	if err != nil {
		return nil, err
	}
	refs := map[string]string{}
	for line := range strings.Lines(string(out)) {
		commit, ref, _ := strings.Cut(strings.TrimSpace(line), "\t")
		refs[ref] = commit
	}
	return refs, nil
}

// PushTrunk performs a non-force push of commit directly onto the remote trunk
// branch. If trunk moved ahead of commit, it returns ErrMoved. If the server
// refuses direct pushes, it returns *RefusedError. Transient network or lock
// errors wrap ErrNoAnswer.
func (t *Trunk) PushTrunk(ctx context.Context, commit string) error {
	if strings.TrimSpace(commit) == "" {
		return errors.New("trunk: cannot push an empty commit to trunk")
	}
	ref := "refs/heads/" + t.Branch
	err := t.push(ctx, ref, commit)
	if err == nil {
		return nil
	}
	var rej *rejection
	if errors.As(err, &rej) {
		switch {
		case rej.locked():
			return fmt.Errorf("%w: %s", ErrNoAnswer, rej.reason)
		case !rej.byServer:
			return fmt.Errorf("%w: %s", ErrMoved, rej.reason)
		default:
			return &RefusedError{Reason: rej.reason}
		}
	}
	return err
}

// IsOnTrunk reports whether commit is an ancestor of the fetched trunk tip
// (fetches trunk first).
func (t *Trunk) IsOnTrunk(ctx context.Context, commit string) (bool, error) {
	return t.onTrunk(ctx, commit)
}

// IsAncestor reports whether commit is an ancestor of ref without fetching.
// When commit is not present in the local object store, it returns false, nil.
func (t *Trunk) IsAncestor(ctx context.Context, commit, ref string) (bool, error) {
	if strings.TrimSpace(commit) == "" || strings.HasPrefix(commit, "-") {
		return false, nil
	}
	_, err := t.repo.Run(ctx, []string{"LC_ALL=C"}, "merge-base", "--is-ancestor", commit, ref)
	if err == nil {
		return true, nil
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && (exit.ExitCode() == 1 ||
		strings.Contains(err.Error(), "Not a valid commit name "+commit) ||
		strings.Contains(err.Error(), "Not a valid object name "+commit)) {
		return false, nil
	}
	return false, err
}

// Parent returns the first parent commit of commit, or "" for a root commit.
func (t *Trunk) Parent(ctx context.Context, commit string) (string, error) {
	out, err := t.repo.Git(ctx, "rev-list", "--parents", "-n", "1", commit)
	if err != nil {
		return "", err
	}
	fields := strings.Fields(out)
	if len(fields) < 2 {
		return "", nil
	}
	return fields[1], nil
}
