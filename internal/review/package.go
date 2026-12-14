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
	"github.com/stanlrt/spindle/internal/config"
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
// hunk widened to its enclosing function, capped per file.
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
	rng := []string{o.Base, o.Head}
	if len(o.Paths) > 0 {
		rng = append(append(rng, "--"), o.Paths...)
	}

	raw, err := r.Run(ctx, nil, gitDiff([]string{"--name-status", "-z"}, rng)...)
	if err != nil {
		return builtPackage{}, fmt.Errorf("review: list changed files: %w", err)
	}
	changed, shown, err := parseNameStatus(raw)
	if err != nil {
		return builtPackage{}, err
	}

	files, err := InstructionFiles(ctx, r, o.Head, changed, o.InstructionFiles)
	if err != nil {
		return builtPackage{}, fmt.Errorf("review: instruction files: %w", err)
	}
	instr := RenderInstructions(files)

	wideOpts := []string{"--src-prefix=a/", "--dst-prefix=b/", "--function-context", fmt.Sprintf("-U%d", packageContext)}
	wide, err := r.Run(ctx, nil, gitDiff(wideOpts, rng)...)
	if err != nil {
		return builtPackage{}, fmt.Errorf("review: function-context diff: %w", err)
	}
	plainOpts := []string{"--src-prefix=a/", "--dst-prefix=b/", fmt.Sprintf("-U%d", packageContext)}
	plain, err := r.Run(ctx, nil, gitDiff(plainOpts, rng)...)
	if err != nil {
		return builtPackage{}, fmt.Errorf("review: plain diff: %w", err)
	}
	body, capped := pickChunks(wide, plain, shown, o.Cap)

	stat, err := r.Run(ctx, nil, gitDiff([]string{"--stat"}, rng)...)
	if err != nil {
		return builtPackage{}, fmt.Errorf("review: stat: %w", err)
	}

	var b strings.Builder
	fmt.Fprintf(&b, "# Review package: %s..%s\n", o.Base, o.Head)
	if len(o.Paths) > 0 {
		fmt.Fprintf(&b, "# Scoped to: %s\n", strings.Join(o.Paths, " "))
	}
	b.WriteString("# (no-commit model: changes are uncommitted in the working tree)\n")
	fmt.Fprintf(&b, "# Context: each hunk shows its whole enclosing function (cap: %d lines per file)\n", o.Cap)
	if len(capped) > 0 {
		fmt.Fprintf(&b, "# Context capped (-U%d shown): %s\n", packageContext, strings.Join(capped, " "))
	}
	b.WriteString("\n## Files changed\n")
	b.Write(stat)
	b.WriteString("\n")
	if instr != "" {
		b.WriteString(instr)
		b.WriteString("\n")
	}
	b.WriteString("## Diff\n")
	b.WriteString(body)

	if len(wide) > 0 && body == "" {
		return builtPackage{}, errors.New("review: the diff is non-empty but no file chunk could be read from it")
	}
	return builtPackage{text: b.String(), files: len(changed)}, nil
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
func ReviewPackageCommand() cli.Command {
	return cli.Command{
		Name:    "review-package",
		Summary: "write the review package for BASE..HEAD",
		Run:     reviewPackageMain,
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

func reviewPackageMain(ctx context.Context, args []string, stdout, stderr io.Writer) int {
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
	cfg, _, err := config.Load(repo.Root)
	if err != nil {
		fmt.Fprintf(stderr, "spindle review-package: load config: %v\n", err)
		return 2
	}
	capN, err := resolveContextCap(cfg.Review.ContextCap)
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

	built, err := buildPackage(ctx, repo, PackageOptions{Base: base, Head: head, Paths: paths, Cap: capN, InstructionFiles: cfg.Review.InstructionFiles})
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
