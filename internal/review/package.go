package review

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/stanlrt/spindle/internal/cli"
	"github.com/stanlrt/spindle/internal/gitx"
	"github.com/stanlrt/spindle/internal/pathclass"
	"github.com/stanlrt/spindle/internal/workspace"
)

// packageContext is the -U size of the plain fallback diff, and the size of
// the context every hunk gets when the function-context diff is over the cap.
const packageContext = 10

// contextCapEnv overrides config review.context_cap for the command.
const contextCapEnv = "SPINDLE_CONTEXT_CAP"

// PackageOptions selects what BuildPackage covers.
type PackageOptions struct {
	// Base and Head are tree-ish refs. The instruction files are read from Head.
	Base, Head string
	// Paths, when set, limit the package to these pathspecs.
	Paths []string
	// Cap is the most lines of function context kept per file. Must be > 0.
	Cap int
	// InstructionFiles are the file names checked in each directory.
	InstructionFiles []string
	// FirstParent limits the package to the first-parent commits of
	// Base..Head (F44, D19): each non-merge commit shows its own diff and
	// each merge commit its --remerge-diff, the conflict resolution only, so
	// trunk commits a merge brought in are not shown. The changed-file list
	// is their union. When Head is a tree and not a commit, the commits are
	// those of Base..HEAD and the diff HEAD..Head (the uncommitted
	// working-tree edits) follows them. Unset: one tree diff Base..Head.
	FirstParent bool
	// Delta marks a final re-review after a fix wave: the header says the
	// package holds the fix-wave delta, not the full branch (R9).
	Delta bool
	// noCommitLine replaces the state of Head in the header with the fixed
	// line of the legacy script, which says that the changes are uncommitted
	// whatever Head is. Only the review-package command sets it, to keep the
	// script's output.
	noCommitLine bool
}

// baseCommitEnv pins the identity and dates of the commit BaseCommit writes,
// so the same tree and parent give the same commit id and no git identity
// needs to be configured.
var baseCommitEnv = []string{
	"GIT_AUTHOR_NAME=spindle", "GIT_AUTHOR_EMAIL=spindle@localhost", "GIT_AUTHOR_DATE=@0 +0000",
	"GIT_COMMITTER_NAME=spindle", "GIT_COMMITTER_EMAIL=spindle@localhost", "GIT_COMMITTER_DATE=@0 +0000",
}

// BaseCommit returns a commit id for the review base ref: ref's own commit
// when it names one, else a new commit of ref's tree whose parent is HEAD
// (none when the repository has no commit), so `git log` and `git merge-base`
// work on the base (R9). The commit is an object only: no ref or index
// changes.
func BaseCommit(ctx context.Context, r *gitx.Repo, ref string) (string, error) {
	if c, err := r.Git(ctx, "rev-parse", "--verify", "--quiet", ref+"^{commit}"); err == nil {
		return strings.TrimSpace(c), nil
	}
	tree, err := r.Git(ctx, "rev-parse", "--verify", "--quiet", ref+"^{tree}")
	if err != nil {
		return "", fmt.Errorf("review: base %s is not a tree: %w", ref, err)
	}
	args := []string{"commit-tree", strings.TrimSpace(tree), "-m", "spindle review base"}
	if head, err := r.Git(ctx, "rev-parse", "--verify", "--quiet", "HEAD^{commit}"); err == nil {
		args = append(args, "-p", strings.TrimSpace(head))
	}
	out, err := r.Run(ctx, baseCommitEnv, args...)
	if err != nil {
		return "", fmt.Errorf("review: commit base tree %s: %w", ref, err)
	}
	return strings.TrimSpace(string(out)), nil
}

// changeState is the header line that says whether the changes up to head
// are committed: head is a commit or HEAD's tree, or else it holds
// working-tree edits on top of HEAD.
func changeState(ctx context.Context, r *gitx.Repo, head string) (string, error) {
	if _, err := r.Git(ctx, "rev-parse", "--verify", "--quiet", head+"^{commit}"); err == nil {
		return "# Changes: committed (the head is a commit)\n", nil
	}
	headCommit, err := r.Git(ctx, "rev-parse", "--verify", "--quiet", "HEAD^{commit}")
	if err != nil {
		return "# Changes: uncommitted (the repository has no commit yet)\n", nil
	}
	short := strings.TrimSpace(headCommit)
	short = short[:min(len(short), 7)]
	headTree, err := r.Git(ctx, "rev-parse", "--verify", "--quiet", "HEAD^{tree}")
	if err != nil {
		return "", fmt.Errorf("review: HEAD tree: %w", err)
	}
	tree, err := r.Git(ctx, "rev-parse", "--verify", "--quiet", head+"^{tree}")
	if err != nil {
		return "", fmt.Errorf("review: head tree: %w", err)
	}
	if strings.TrimSpace(tree) == strings.TrimSpace(headTree) {
		return "# Changes: committed (the head tree is HEAD " + short + ")\n", nil
	}
	return "# Changes: uncommitted (the head tree holds working-tree edits on top of HEAD " + short + ")\n", nil
}

// gitDiffArgs pins the output format of every diff call: no colour, no
// external diff driver, and a root-relative path form, so a user's git config
// cannot change what is parsed. It keeps the port working on git < 2.28.
var gitDiffArgs = []string{"-c", "diff.relative=false", "diff", "--no-color", "--no-ext-diff", "--submodule=short"}

// gitDiff builds a diff command: the pinned prefix, then opts, then rng.
func gitDiff(opts []string, rng []string) []string {
	args := append([]string{}, gitDiffArgs...)
	args = append(args, opts...)
	return append(args, rng...)
}

// BuildPackage returns the review package for o: a stat summary, the
// instruction files that govern the changed files, and the diff with each
// hunk widened to its enclosing function, capped per file. The header states
// from the repository whether the changes up to Head are committed (R9).
func BuildPackage(ctx context.Context, r *gitx.Repo, o PackageOptions) (string, error) {
	p, err := buildPackage(ctx, r, o)
	return p.text, err
}

// builtPackage is a package and the number of files it covers.
type builtPackage struct {
	text  string
	files int
}

func buildPackage(ctx context.Context, r *gitx.Repo, o PackageOptions) (builtPackage, error) {
	if o.Cap <= 0 {
		return builtPackage{}, fmt.Errorf("review: context cap must be positive, got %d", o.Cap)
	}
	if o.Base == "" || o.Head == "" {
		return builtPackage{}, errors.New("review: package needs a base and a head")
	}
	segs := []segment{{cmd: func(opts []string) []string { return gitDiff(opts, withPaths([]string{o.Base, o.Head}, o.Paths)) }}}
	if o.FirstParent {
		var err error
		if segs, err = firstParentSegments(ctx, r, o); err != nil {
			return builtPackage{}, err
		}
	}

	var changed []string
	seen := map[string]bool{}
	for i := range segs {
		if err := segs[i].build(ctx, r, o.Cap); err != nil {
			return builtPackage{}, err
		}
		for _, f := range segs[i].changed {
			if !seen[f] {
				seen[f] = true
				changed = append(changed, f)
			}
		}
	}

	files, err := InstructionFiles(ctx, r, o.Head, changed, o.InstructionFiles)
	if err != nil {
		return builtPackage{}, fmt.Errorf("review: instruction files: %w", err)
	}
	instr := RenderInstructions(files)

	var capped []string
	for _, sg := range segs {
		capped = append(capped, sg.capped...)
	}

	var b strings.Builder
	fmt.Fprintf(&b, "# Review package: %s..%s\n", o.Base, o.Head)
	if len(o.Paths) > 0 {
		fmt.Fprintf(&b, "# Scoped to: %s\n", strings.Join(o.Paths, " "))
	}
	if o.Delta {
		b.WriteString("# Scope: fix-wave delta (only the edits since the last review, those of the fix waves and any other, not the full branch)\n")
	}
	if o.FirstParent {
		b.WriteString("# First-parent commits only: each merge commit shows its --remerge-diff (the conflict resolution only)\n")
	}
	if o.noCommitLine {
		b.WriteString("# (no-commit model: changes are uncommitted in the working tree)\n")
	} else {
		line, err := changeState(ctx, r, o.Head)
		if err != nil {
			return builtPackage{}, err
		}
		b.WriteString(line)
	}
	fmt.Fprintf(&b, "# Context: each hunk shows its whole enclosing function (cap: %d lines per file)\n", o.Cap)
	if len(capped) > 0 {
		fmt.Fprintf(&b, "# Context capped (-U%d shown): %s\n", packageContext, strings.Join(capped, " "))
	}
	b.WriteString("\n## Files changed\n")
	for _, sg := range segs {
		sg.writeLabel(&b)
		b.Write(sg.stat)
	}
	b.WriteString("\n")
	if instr != "" {
		b.WriteString(instr)
		b.WriteString("\n")
	}
	b.WriteString("## Diff\n")
	for _, sg := range segs {
		sg.writeLabel(&b)
		b.WriteString(sg.body)
	}
	return builtPackage{text: b.String(), files: len(changed)}, nil
}

// withPaths appends the pathspecs, after "--", to a revision range.
func withPaths(rng, paths []string) []string {
	if len(paths) == 0 {
		return rng
	}
	return append(append(rng, "--"), paths...)
}

// segment is one diff of a package: the whole range by default, or one
// commit or the working tree in a first-parent package.
type segment struct {
	// label heads the segment's stat and diff; empty for the default package.
	label string
	// cmd returns the git arguments of the segment's diff with opts.
	cmd func(opts []string) []string
	// changed, stat, body and capped are set by build.
	changed []string
	stat    []byte
	body    string
	capped  []string
}

// build runs the segment's name-status, function-context, plain and stat
// diffs and picks each file's chunk.
func (sg *segment) build(ctx context.Context, r *gitx.Repo, capLines int) error {
	raw, err := r.Run(ctx, nil, sg.cmd([]string{"--name-status", "-z"})...)
	if err != nil {
		return fmt.Errorf("review: list changed files: %w", err)
	}
	changed, shown, err := parseNameStatus(raw)
	if err != nil {
		return err
	}
	wideOpts := []string{"--src-prefix=a/", "--dst-prefix=b/", "--function-context", fmt.Sprintf("-U%d", packageContext)}
	wide, err := r.Run(ctx, nil, sg.cmd(wideOpts)...)
	if err != nil {
		return fmt.Errorf("review: function-context diff: %w", err)
	}
	plainOpts := []string{"--src-prefix=a/", "--dst-prefix=b/", fmt.Sprintf("-U%d", packageContext)}
	plain, err := r.Run(ctx, nil, sg.cmd(plainOpts)...)
	if err != nil {
		return fmt.Errorf("review: plain diff: %w", err)
	}
	body, capped := pickChunks(wide, plain, shown, capLines)
	if len(wide) > 0 && body == "" {
		return errors.New("review: the diff is non-empty but no file chunk could be read from it")
	}
	stat, err := r.Run(ctx, nil, sg.cmd([]string{"--stat"})...)
	if err != nil {
		return fmt.Errorf("review: stat: %w", err)
	}
	sg.changed, sg.stat, sg.body, sg.capped = changed, stat, body, capped
	return nil
}

// writeLabel writes the segment's "### " heading, if it has a label.
func (sg *segment) writeLabel(b *strings.Builder) {
	if sg.label != "" {
		fmt.Fprintf(b, "### %s\n", sg.label)
	}
}

// gitShowArgs pins the output format of `git show` as gitDiffArgs does for
// diff, and drops the commit header.
var gitShowArgs = []string{"-c", "diff.relative=false", "show", "--no-color", "--no-ext-diff", "--submodule=short", "--format="}

// remergeMinMajor and remergeMinMinor are the first git version with
// `git show --remerge-diff` (2.36).
const remergeMinMajor, remergeMinMinor = 2, 36

// firstParentSegments lists one segment per first-parent commit of
// Base..Head, oldest first, then the working-tree segment when Head is a
// tree that differs from HEAD's.
func firstParentSegments(ctx context.Context, r *gitx.Repo, o PackageOptions) ([]segment, error) {
	tip, err := r.Git(ctx, "rev-parse", "--verify", "--quiet", o.Head+"^{commit}")
	worktree := err != nil
	if worktree {
		// A tree has no history: it is a snapshot of the working tree on
		// top of HEAD, so the commits end at HEAD.
		if tip, err = r.Git(ctx, "rev-parse", "--verify", "--quiet", "HEAD^{commit}"); err != nil {
			return nil, fmt.Errorf("review: %s is not a commit and HEAD has no commit: %w", o.Head, err)
		}
		// A tree equal to HEAD's tree holds no uncommitted edit.
		headTree, err := r.Git(ctx, "rev-parse", "--verify", "--quiet", "HEAD^{tree}")
		if err != nil {
			return nil, fmt.Errorf("review: HEAD tree: %w", err)
		}
		worktree = strings.TrimSpace(headTree) != strings.TrimSpace(o.Head)
	}
	out, err := r.Git(ctx, "rev-list", "--first-parent", "--reverse", "--parents", o.Base+".."+tip)
	if err != nil {
		return nil, fmt.Errorf("review: list first-parent commits: %w", err)
	}
	var segs []segment
	checked := false
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) == 0 {
			continue
		}
		sha := f[0]
		short := sha[:min(len(sha), 7)]
		args := append([]string{}, gitShowArgs...)
		label := "commit " + short
		if len(f) > 2 {
			if !checked {
				if err := checkRemergeDiff(ctx, r); err != nil {
					return nil, err
				}
				checked = true
			}
			args = append(args, "--remerge-diff")
			label = "merge " + short + " (remerge diff: conflict resolution only)"
		}
		segs = append(segs, segment{label: label, cmd: func(opts []string) []string {
			return append(append(append([]string{}, args...), opts...), withPaths([]string{sha}, o.Paths)...)
		}})
	}
	if worktree {
		segs = append(segs, segment{label: "working tree (uncommitted)", cmd: func(opts []string) []string {
			return gitDiff(opts, withPaths([]string{tip, o.Head}, o.Paths))
		}})
	}
	return segs, nil
}

// checkRemergeDiff fails with the found version when git is older than 2.36.
func checkRemergeDiff(ctx context.Context, r *gitx.Repo) error {
	out, err := r.Git(ctx, "version")
	if err != nil {
		return fmt.Errorf("review: git version: %w", err)
	}
	return remergeVersionErr(out)
}

// remergeVersionErr is the error checkRemergeDiff gives for `git version`
// output out, nil when git has --remerge-diff.
func remergeVersionErr(out string) error {
	if !remergeSupported(out) {
		return fmt.Errorf("review: a merge commit needs git show --remerge-diff, which needs git %d.%d or later; found %q",
			remergeMinMajor, remergeMinMinor, out)
	}
	return nil
}

// remergeSupported reports whether `git version` output v names git 2.36 or
// later. An unparsable version counts as unsupported.
func remergeSupported(v string) bool {
	f := strings.Fields(v)
	if len(f) < 3 {
		return false
	}
	parts := strings.SplitN(f[2], ".", 3)
	if len(parts) < 2 {
		return false
	}
	major, err1 := strconv.Atoi(parts[0])
	minor, err2 := strconv.Atoi(parts[1])
	if err1 != nil || err2 != nil {
		return false
	}
	return major > remergeMinMajor || major == remergeMinMajor && minor >= remergeMinMinor
}

// parseNameStatus reads `git diff --name-status -z` output. changed holds the
// raw paths for the instruction-file lookup. shown holds one display name per
// diff chunk: a typechange lists its path twice, a rename or copy its new path,
// and a newline in a path is shown as the two characters \n.
func parseNameStatus(raw []byte) (changed, shown []string, err error) {
	if len(raw) == 0 {
		return nil, nil, nil
	}
	parts := strings.Split(strings.TrimSuffix(string(raw), "\x00"), "\x00")
	for i := 0; i < len(parts); {
		status := parts[i]
		if status == "" || i+1 >= len(parts) {
			return nil, nil, fmt.Errorf("review: malformed name-status output")
		}
		path := parts[i+1]
		i += 2
		if strings.HasPrefix(status, "R") || strings.HasPrefix(status, "C") {
			if i >= len(parts) {
				return nil, nil, fmt.Errorf("review: malformed name-status output")
			}
			path = parts[i]
			i++
		}
		changed = append(changed, path)
		name := strings.ReplaceAll(path, "\n", `\n`)
		shown = append(shown, name)
		if strings.HasPrefix(status, "T") {
			shown = append(shown, name)
		}
	}
	return changed, shown, nil
}

// chunk is one file's diff: its text, and its line count including the
// "diff --git" header line.
type chunk struct {
	text  []byte
	lines int
}

// splitChunks cuts a diff at each "diff --git " line. Text before the first
// header is dropped.
func splitChunks(b []byte) []chunk {
	var out []chunk
	for len(b) > 0 {
		var line []byte
		if i := bytes.IndexByte(b, '\n'); i >= 0 {
			line, b = b[:i+1], b[i+1:]
		} else {
			line, b = append(append([]byte{}, b...), '\n'), nil
		}
		if bytes.HasPrefix(line, []byte("diff --git ")) {
			out = append(out, chunk{})
		}
		if len(out) == 0 {
			continue
		}
		c := &out[len(out)-1]
		c.text = append(c.text, line...)
		c.lines++
	}
	return out
}

// pickChunks pairs the function-context chunks with the plain ones, file by
// file. A file keeps its function context unless that is over cap lines and
// its plain chunk is shorter; then the plain chunk is shown under a
// "# context capped:" marker, and the file is listed in capped.
func pickChunks(wide, plain []byte, names []string, capLines int) (body string, capped []string) {
	w := splitChunks(wide)
	p := splitChunks(plain)
	var out bytes.Buffer
	for i, wc := range w {
		name := ""
		if i < len(names) {
			name = names[i]
		}
		var pc chunk
		if i < len(p) {
			pc = p[i]
		}
		pick := wc
		if wc.lines > capLines && pc.lines < wc.lines {
			pick = pc
			capped = append(capped, name)
			fmt.Fprintf(&out, "# context capped: %s (function context over %d lines; -U%d shown)\n", name, capLines, packageContext)
		}
		out.Write(pick.text)
	}
	return out.String(), capped
}

// ReviewPackageCommand is `spindle review-package [--print-path] BASE HEAD [-- PATHSPEC...]`.
func ReviewPackageCommand(load LoadSettings) cli.Command {
	return cli.Command{
		Name:    "review-package",
		Summary: "write the review package for BASE..HEAD",
		Run: func(ctx context.Context, args []string, stdout, stderr io.Writer) int {
			return reviewPackageMain(ctx, load, args, stdout, stderr)
		},
	}
}

const reviewPackageUsage = "usage: spindle review-package [--print-path] BASE HEAD [-- PATHSPEC...]"

// rootRelativePathspecs re-bases plain pathspecs typed relative to wd onto the
// repo root, where every git command here runs. Absolute paths, magic
// pathspecs (":...") and a wd at the root pass through unchanged.
func rootRelativePathspecs(root, wd string, paths []string) []string {
	realWd, err := filepath.EvalSymlinks(wd)
	if err != nil {
		return paths
	}
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return paths
	}
	rel, err := filepath.Rel(realRoot, realWd)
	if err != nil || rel == "." || pathclass.Escapes(rel) {
		return paths
	}
	out := make([]string, len(paths))
	for i, p := range paths {
		if p == "" || strings.HasPrefix(p, ":") || filepath.IsAbs(p) {
			out[i] = p
			continue
		}
		out[i] = filepath.ToSlash(filepath.Join(rel, p))
	}
	return out
}

func reviewPackageMain(ctx context.Context, load LoadSettings, args []string, stdout, stderr io.Writer) int {
	printPath := false
	if len(args) > 0 && args[0] == "--print-path" {
		printPath = true
		args = args[1:]
	}
	if len(args) < 2 {
		fmt.Fprintln(stderr, reviewPackageUsage)
		return 2
	}
	base, head, rest := args[0], args[1], args[2:]
	var paths []string
	if len(rest) > 0 {
		if rest[0] != "--" {
			fmt.Fprintln(stderr, reviewPackageUsage)
			return 2
		}
		paths = rest[1:]
	}

	wd, err := os.Getwd()
	if err != nil {
		fmt.Fprintf(stderr, "spindle review-package: %v\n", err)
		return 2
	}
	repo, err := gitx.Open(wd)
	if err != nil {
		fmt.Fprintln(stderr, "spindle review-package: not inside a git repository")
		return 2
	}
	paths = rootRelativePathspecs(repo.Root, wd, paths)
	set, err := load(repo.Root)
	if err != nil {
		fmt.Fprintf(stderr, "spindle review-package: load config: %v\n", err)
		return 2
	}
	capN, err := resolveContextCap(set.ContextCap)
	if err != nil {
		fmt.Fprintf(stderr, "spindle review-package: %v\n", err)
		return 2
	}
	for _, ref := range []struct{ label, val string }{{"BASE", base}, {"HEAD", head}} {
		if !validTreeish(ctx, repo, ref.val) {
			fmt.Fprintf(stderr, "spindle review-package: bad %s: %s\n", ref.label, ref.val)
			return 2
		}
	}

	scratch, err := workspace.Scratch(repo.Root)
	if err != nil {
		fmt.Fprintf(stderr, "spindle review-package: %v\n", err)
		return 1
	}
	name, err := packageFileName(ctx, repo, base, head, paths)
	if err != nil {
		fmt.Fprintf(stderr, "spindle review-package: %v\n", err)
		return 1
	}
	out := filepath.Join(scratch, name)

	built, err := buildPackage(ctx, repo, PackageOptions{Base: base, Head: head, Paths: paths, Cap: capN, InstructionFiles: set.InstructionFiles, noCommitLine: true})
	if err != nil {
		fmt.Fprintf(stderr, "spindle review-package: %v\n", err)
		return 1
	}
	if err := os.WriteFile(out, []byte(built.text), 0o644); err != nil {
		fmt.Fprintf(stderr, "spindle review-package: write %s: %v\n", out, err)
		return 1
	}
	if printPath {
		fmt.Fprintln(stdout, out)
		return 0
	}
	fmt.Fprintf(stdout, "wrote %s: %d file(s) changed, %d bytes\n", out, built.files, len(built.text))
	return 0
}

// resolveContextCap reads SPINDLE_CONTEXT_CAP (an empty value counts as unset),
// else uses review.context_cap from the layered config (configCap). Both must
// be positive.
func resolveContextCap(configCap int) (int, error) {
	if v := os.Getenv(contextCapEnv); v != "" {
		n, ok := positiveInt(v)
		if !ok {
			return 0, fmt.Errorf("%s must be a positive integer: %s", contextCapEnv, v)
		}
		return n, nil
	}
	if configCap <= 0 {
		return 0, fmt.Errorf("review.context_cap must be a positive integer: %d", configCap)
	}
	return configCap, nil
}

// positiveInt parses a string of digits whose value is above zero.
func positiveInt(s string) (int, bool) {
	if s == "" || strings.Trim(s, "0123456789") != "" {
		return 0, false
	}
	n, err := strconv.Atoi(s)
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}

// validTreeish reports whether ref names a tree, or a commit whose tree exists.
func validTreeish(ctx context.Context, r *gitx.Repo, ref string) bool {
	if _, err := r.Git(ctx, "rev-parse", "--verify", "--quiet", ref+"^{tree}"); err == nil {
		return true
	}
	_, err := r.Git(ctx, "rev-parse", "--verify", "--quiet", ref)
	return err == nil
}

// packageFileName names the package review-<base7>..<head7>.md, with the CRC32
// of the pathspecs as a suffix when pathspecs are given.
func packageFileName(ctx context.Context, r *gitx.Repo, base, head string, paths []string) (string, error) {
	b7, err := r.Git(ctx, "rev-parse", "--short=7", base)
	if err != nil {
		return "", fmt.Errorf("resolve %s: %w", base, err)
	}
	h7, err := r.Git(ctx, "rev-parse", "--short=7", head)
	if err != nil {
		return "", fmt.Errorf("resolve %s: %w", head, err)
	}
	name := fmt.Sprintf("review-%s..%s", b7, h7)
	if len(paths) > 0 {
		name += fmt.Sprintf("-%08x", crc32.ChecksumIEEE([]byte(strings.Join(paths, "\n"))))
	}
	return name + ".md", nil
}
