// Package review holds the review helpers ported from the legacy
// superpowers-custom scripts: the package for any two commits, and the
// instruction files that govern a change. It knows no plan and reads no
// config; callers pass the settings.
package review

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/stanlrt/spindle/internal/cli"
	"github.com/stanlrt/spindle/internal/gitx"
)

// maxHops is how many symlink hops either resolver follows before giving up.
const maxHops = 10

// File is one instruction file in the "Instruction files (binding)" section.
// Exactly one of the rendering states applies: Outside, LinkTarget,
// DuplicateOf, or Content.
type File struct {
	Path string
	// Content is the file's bytes, untrimmed. Nil for the other states.
	Content []byte
	// DuplicateOf names the earlier file whose bytes this one repeats.
	DuplicateOf string
	// Outside marks a working-tree symlink that resolves outside the
	// repository, which is not read.
	Outside bool
	// LinkTarget is the target text of a symlink that does not resolve to a
	// file in the source.
	LinkTarget string
}

// InstructionFiles returns the configured instruction files (names, checked
// in each directory) that govern paths: the repo root and each directory down
// to each path's directory. tree "" reads the working tree; otherwise it
// names a tree-ish whose blobs are read instead. Paths are repo-root-relative
// and need not exist. Files are ordered by depth, then directory in byte
// order, then the order of names, and each appears once. Empty names gives
// no files.
func InstructionFiles(ctx context.Context, r *gitx.Repo, tree string, paths, names []string) ([]File, error) {
	src := source{ctx: ctx, repo: r, tree: tree}

	var found []string
	for _, c := range candidates(paths, names) {
		ok, err := src.isFile(c)
		if err != nil {
			return nil, err
		}
		if ok {
			found = append(found, c)
		}
	}

	var files []File
	var seen []File // earlier files with content, for the byte-identical check
	for _, f := range found {
		if tree == "" && !inRepo(r.Root, f) {
			files = append(files, File{Path: f, Outside: true})
			continue
		}
		content, ok, err := src.content(f)
		if err != nil {
			return nil, err
		}
		if !ok {
			target, err := src.linkTarget(f)
			if err != nil {
				return nil, err
			}
			files = append(files, File{Path: f, LinkTarget: target})
			continue
		}
		dup := ""
		for _, s := range seen {
			if bytes.Equal(s.Content, content) {
				dup = s.Path
				break
			}
		}
		if dup != "" {
			files = append(files, File{Path: f, DuplicateOf: dup})
			continue
		}
		file := File{Path: f, Content: content}
		seen = append(seen, file)
		files = append(files, file)
	}
	return files, nil
}

// RenderInstructions prints files as the legacy section: nothing when files
// is empty, otherwise the heading, the list of paths, then one block per file.
func RenderInstructions(files []File) string {
	if len(files) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("## Instruction files (binding)\n\n")
	b.WriteString("These files govern the files in scope. Their rules are binding constraints.\n")
	b.WriteString("Cite a rule as path:line.\n\n")
	for _, f := range files {
		fmt.Fprintf(&b, "- %s\n", f.Path)
	}
	for _, f := range files {
		b.WriteString("\n")
		switch {
		case f.Outside:
			fmt.Fprintf(&b, "### %s — symlink outside the repository (not read)\n", f.Path)
		case f.LinkTarget != "":
			fmt.Fprintf(&b, "### %s — symlink to %s\n", f.Path, f.LinkTarget)
		case f.DuplicateOf != "":
			fmt.Fprintf(&b, "### %s — identical to %s\n", f.Path, f.DuplicateOf)
		default:
			fmt.Fprintf(&b, "### %s\n", f.Path)
			writeNumbered(&b, f.Content)
		}
	}
	return b.String()
}

// writeNumbered prints content one line at a time, each prefixed with its
// line number, as awk '{ printf "%6d  %s\n", NR, $0 }' does. A final newline
// ends the last line and adds none.
func writeNumbered(b *strings.Builder, content []byte) {
	text := string(content)
	if text == "" {
		return
	}
	text = strings.TrimSuffix(text, "\n")
	for i, line := range strings.Split(text, "\n") {
		fmt.Fprintf(b, "%6d  %s\n", i+1, line)
	}
}

// Settings are the configured values that the commands of this package use.
type Settings struct {
	// ContextCap is the most lines of function context kept per file.
	ContextCap int
	// InstructionFiles are the file names checked in each directory.
	InstructionFiles []string
}

// LoadSettings returns the settings for the repository at root. The caller
// of a command constructor supplies it, so this package reads no config.
type LoadSettings func(root string) (Settings, error)

// InstructionFilesCommand is `spindle instruction-files [--tree T] [--] PATH...`.
func InstructionFilesCommand(load LoadSettings) cli.Command {
	return cli.Command{
		Name:    "instruction-files",
		Summary: "print the instruction files that govern PATHs",
		Run: func(ctx context.Context, args []string, stdout, stderr io.Writer) int {
			return instructionFilesMain(ctx, load, args, stdout, stderr)
		},
	}
}

const instructionFilesUsage = "usage: spindle instruction-files [--tree TREEISH] [--] PATH..."

func instructionFilesMain(ctx context.Context, load LoadSettings, args []string, stdout, stderr io.Writer) int {
	tree, paths, ok := parseInstructionArgs(args)
	if !ok {
		fmt.Fprintln(stderr, instructionFilesUsage)
		return 2
	}
	wd, err := os.Getwd()
	if err != nil {
		fmt.Fprintf(stderr, "spindle instruction-files: %v\n", err)
		return 2
	}
	repo, err := gitx.Open(wd)
	if err != nil {
		fmt.Fprintln(stderr, "spindle instruction-files: not inside a git repository")
		return 2
	}
	if tree != "" {
		if _, err := repo.Git(ctx, "rev-parse", "--verify", "--quiet", tree+"^{tree}"); err != nil {
			fmt.Fprintf(stderr, "spindle instruction-files: bad TREEISH: %s\n", tree)
			return 2
		}
	}
	set, err := load(repo.Root)
	if err != nil {
		fmt.Fprintf(stderr, "spindle instruction-files: load config: %v\n", err)
		return 1
	}
	files, err := InstructionFiles(ctx, repo, tree, paths, set.InstructionFiles)
	if err != nil {
		fmt.Fprintf(stderr, "spindle instruction-files: %v\n", err)
		return 1
	}
	fmt.Fprint(stdout, RenderInstructions(files))
	return 0
}

// parseInstructionArgs reads [--tree TREEISH] [--] PATH... . ok is false on
// a usage error: --tree without a value, or a flag before the paths.
func parseInstructionArgs(args []string) (tree string, paths []string, ok bool) {
	if len(args) > 0 && args[0] == "--tree" {
		if len(args) < 2 {
			return "", nil, false
		}
		tree = args[1]
		args = args[2:]
	}
	if len(args) > 0 {
		switch {
		case args[0] == "--":
			args = args[1:]
		case strings.HasPrefix(args[0], "-"):
			return "", nil, false
		}
	}
	return tree, args, true
}

// candidates lists the configured instruction file names in the root and in
// every directory on the way down to each path's directory, sorted by depth,
// then directory in byte order, then the order of names, with duplicates
// removed.
func candidates(paths, names []string) []string {
	type cand struct {
		dir  string // "" for the root
		name int    // index into names
	}
	join := func(c cand) string {
		if c.dir == "" {
			return names[c.name]
		}
		return c.dir + "/" + names[c.name]
	}
	// A repeated name would escape the dedupe below: drop it here.
	var uniq []string
	for _, n := range names {
		if !slices.Contains(uniq, n) {
			uniq = append(uniq, n)
		}
	}
	names = uniq
	var all []cand
	for _, p := range paths {
		p = strings.TrimPrefix(p, "./")
		dirs := []string{""}
		if d := bashDirname(p); d != "." {
			acc := ""
			for _, part := range strings.Split(d, "/") {
				if acc != "" {
					acc += "/"
				}
				acc += part
				dirs = append(dirs, acc)
			}
		}
		for _, d := range dirs {
			for i := range names {
				all = append(all, cand{dir: d, name: i})
			}
		}
	}
	depth := func(c cand) int { return strings.Count(join(c), "/") + 1 }
	sort.SliceStable(all, func(i, j int) bool {
		a, b := all[i], all[j]
		if da, db := depth(a), depth(b); da != db {
			return da < db
		}
		// The trailing slash keeps the order of the full paths: "pkg-x/f"
		// sorts before "pkg/f".
		if a.dir != b.dir {
			return a.dir+"/" < b.dir+"/"
		}
		return a.name < b.name
	})
	var out []string
	for i, c := range all {
		if i == 0 || c != all[i-1] {
			out = append(out, join(c))
		}
	}
	return out
}

// bashDirname matches dirname(1) on a path string: no cleaning, "." when
// there is no slash, "/" for a root path.
func bashDirname(p string) string {
	// dirname(1) ignores trailing slashes: dirname("pkg/sub/") is "pkg".
	if trimmed := strings.TrimRight(p, "/"); trimmed != "" {
		p = trimmed
	}
	i := strings.LastIndex(p, "/")
	if i < 0 {
		return "."
	}
	d := strings.TrimRight(p[:i], "/")
	if d == "" {
		return "/"
	}
	return d
}

// absPath joins a repo-root-relative path onto root without cleaning it, so
// the kernel and git resolve ".." through symlinks as the legacy script does.
func absPath(root, p string) string {
	if strings.HasPrefix(p, "/") {
		return p
	}
	return root + "/" + p
}

// inRepo reports whether p, with symlinks resolved, stays inside root. A
// working-tree read must not follow a link out of the repository.
func inRepo(root, p string) bool {
	hops := 0
	for {
		fi, err := os.Lstat(absPath(root, p))
		if err != nil || fi.Mode()&fs.ModeSymlink == 0 {
			break
		}
		if hops >= maxHops {
			return false
		}
		hops++
		t, err := os.Readlink(absPath(root, p))
		if err != nil {
			return false
		}
		if strings.HasPrefix(t, "/") {
			p = t
		} else {
			p = bashDirname(p) + "/" + t
		}
	}
	dir, err := filepath.EvalSymlinks(absPath(root, bashDirname(p)))
	if err != nil {
		return false
	}
	return strings.HasPrefix(dir+"/", root+"/")
}

// joinPath returns dir/target with "." and ".." folded away. It fails when
// target is absolute or climbs above the root.
func joinPath(dir, target string) (string, bool) {
	if strings.HasPrefix(target, "/") {
		return "", false
	}
	var out []string
	for _, part := range strings.Split(dir+"/"+target, "/") {
		switch part {
		case "", ".":
		case "..":
			if len(out) == 0 {
				return "", false
			}
			out = out[:len(out)-1]
		default:
			out = append(out, part)
		}
	}
	if len(out) == 0 {
		return "", false
	}
	return strings.Join(out, "/"), true
}

// source reads paths from the working tree or from a tree-ish.
type source struct {
	ctx  context.Context
	repo *gitx.Repo
	tree string
}

// isFile reports whether p is a regular file in the source. Working-tree
// symlinks count when they point at a regular file. Tree symlink entries
// count as blobs, so a dangling one is still listed.
func (s source) isFile(p string) (bool, error) {
	if s.tree == "" {
		fi, err := os.Stat(absPath(s.repo.Root, p))
		return err == nil && fi.Mode().IsRegular(), nil
	}
	out, err := s.repo.Git(s.ctx, "cat-file", "-t", s.tree+":"+p)
	if err != nil {
		return false, nil
	}
	return out == "blob", nil
}

// content returns p's bytes. ok is false when a tree path is a symlink that
// does not resolve to a blob.
func (s source) content(p string) (content []byte, ok bool, err error) {
	if s.tree == "" {
		b, err := os.ReadFile(absPath(s.repo.Root, p))
		if err != nil {
			return nil, false, fmt.Errorf("read %s: %w", p, err)
		}
		return b, true, nil
	}
	sha, ok, err := s.treeBlob(p)
	if err != nil || !ok {
		return nil, false, err
	}
	b, err := s.repo.Run(s.ctx, nil, "cat-file", "blob", sha)
	if err != nil {
		return nil, false, err
	}
	return b, true, nil
}

// linkTarget returns the raw target text of the tree symlink at p.
func (s source) linkTarget(p string) (string, error) {
	raw, err := s.repo.Run(s.ctx, nil, "cat-file", "blob", s.tree+":"+p)
	if err != nil {
		return "", err
	}
	return strings.TrimRight(string(raw), "\n"), nil
}

// treeBlob returns the blob SHA of p in the tree, following symlink entries
// as a working-tree read would. ok is false when p is missing, is not a blob,
// or its link chain does not end at a blob within maxHops.
func (s source) treeBlob(p string) (sha string, ok bool, err error) {
	for hops := 0; hops < maxHops; hops++ {
		out, err := s.repo.Run(s.ctx, nil, "ls-tree", s.tree, "--", p)
		if err != nil {
			return "", false, err
		}
		line, _, _ := strings.Cut(string(out), "\n")
		fields := strings.Fields(line)
		if len(fields) < 3 {
			return "", false, nil
		}
		mode, typ, blob := fields[0], fields[1], fields[2]
		switch {
		case mode == "120000":
			raw, err := s.repo.Run(s.ctx, nil, "cat-file", "blob", blob)
			if err != nil {
				return "", false, err
			}
			next, ok := joinPath(bashDirname(p), strings.TrimRight(string(raw), "\n"))
			if !ok {
				return "", false, nil
			}
			p = next
		case typ == "blob":
			return blob, true, nil
		default:
			return "", false, nil
		}
	}
	return "", false, nil
}
