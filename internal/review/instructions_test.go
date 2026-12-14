package review

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/stanlrt/spindle/internal/gitx"
	"github.com/stanlrt/spindle/internal/testutil"
)

// update rewrites the goldens from the legacy script. It needs oracleEnv, so
// goldens never come from this package's own output.
var update = flag.Bool("update", false, "rewrite testdata/instructions goldens from the legacy instruction-files script (needs "+oracleEnv+")")

// oracleEnv names the legacy instruction-files script
// (superpowers-custom/skills/subagent-driven-development/scripts/instruction-files).
// When set, every case also runs the script on the same fixture and must
// print the same bytes.
const oracleEnv = "INSTRUCTION_FILES_ORACLE"

// headTree marks a case whose tree is HEAD^{tree}, resolved per fixture.
const headTree = "HEAD^{tree}"

func writeIn(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func symlinkIn(t *testing.T, target, link string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
}

// newTestRepo makes an empty repo at a fresh temp path and returns its
// physical path, as git reports it.
func newTestRepo(t *testing.T) string {
	t.Helper()
	testutil.GitEnv(t)
	repo := filepath.Join(t.TempDir(), "repo")
	if err := os.Mkdir(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	testutil.RunGit(t, repo, "init", "-q", "-b", "main")
	phys, err := filepath.EvalSymlinks(repo)
	if err != nil {
		t.Fatal(err)
	}
	return phys
}

func commitAll(t *testing.T, repo, msg string) {
	t.Helper()
	testutil.RunGit(t, repo, "add", "-A")
	testutil.RunGit(t, repo, "commit", "-q", "-m", msg)
}

// buildBasic: instruction files at several depths. uncommitted appends a
// rule to pkg/sub/AGENTS.md after the commit, so only the working tree has it.
func buildBasic(uncommitted bool) func(t *testing.T) string {
	return func(t *testing.T) string {
		repo := newTestRepo(t)
		writeIn(t, filepath.Join(repo, "AGENTS.md"), "# Root rules\nROOT_RULE: keep functions small.\n")
		nested := "# Sub rules\nNESTED_RULE: never read a whole collection in one call.\n"
		writeIn(t, filepath.Join(repo, "pkg", "sub", "AGENTS.md"), nested)
		writeIn(t, filepath.Join(repo, "pkg", "sub", "CLAUDE.md"), nested)
		writeIn(t, filepath.Join(repo, "pkg", "sub", "deep", "AGENTS.md"), "DEEP_RULE: deep only.\n")
		writeIn(t, filepath.Join(repo, "pkg", "other", "AGENTS.md"), "SIBLING_RULE: other only.\n")
		writeIn(t, filepath.Join(repo, "README.md"), "readme\n")
		writeIn(t, filepath.Join(repo, "pkg", "other", "thing.js"), "export const other = 1;\n")
		writeIn(t, filepath.Join(repo, "pkg", "sub", "widget.js"), "function trailing() {\n  return 1;\n}\n")
		commitAll(t, repo, "c1")
		if uncommitted {
			f, err := os.OpenFile(filepath.Join(repo, "pkg", "sub", "AGENTS.md"), os.O_APPEND|os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.WriteString("UNCOMMITTED_RULE: working tree only.\n"); err != nil {
				t.Fatal(err)
			}
			if err := f.Close(); err != nil {
				t.Fatal(err)
			}
		}
		return repo
	}
}

// buildLinks: symlinked instruction files, a dangling one, and a path with a space.
func buildLinks(t *testing.T) string {
	repo := newTestRepo(t)
	writeIn(t, filepath.Join(repo, "AGENTS.md"), "LINK_RULE: root.\n")
	symlinkIn(t, "AGENTS.md", filepath.Join(repo, "CLAUDE.md"))
	writeIn(t, filepath.Join(repo, "sub", "AGENTS.md"), "SUB_RULE: sub.\n")
	symlinkIn(t, "../AGENTS.md", filepath.Join(repo, "sub", "CLAUDE.md"))
	symlinkIn(t, "../../missing", filepath.Join(repo, "sub2", "CLAUDE.md"))
	writeIn(t, filepath.Join(repo, "sp ace", "AGENTS.md"), "SPACE_RULE: spaced.\n")
	commitAll(t, repo, "links")
	return repo
}

// buildOutside: symlinks that resolve outside the repository. The target
// text must never be printed.
func buildOutside(t *testing.T) string {
	repo := newTestRepo(t)
	outside := filepath.Join(filepath.Dir(repo), "outside.md")
	writeIn(t, outside, "SECRET_OUTSIDE: do not print.\n")
	writeIn(t, filepath.Join(repo, "AGENTS.md"), "IN_RULE: inside.\n")
	symlinkIn(t, outside, filepath.Join(repo, "d", "CLAUDE.md"))
	symlinkIn(t, "../../outside.md", filepath.Join(repo, "e", "CLAUDE.md"))
	commitAll(t, repo, "ol")
	return repo
}

// buildEscape: a tracked directory symlink that leads outside the repository,
// with a ../ link target inside it. The target must not be read.
func buildEscape(t *testing.T) string {
	repo := newTestRepo(t)
	base := filepath.Dir(repo)
	outd := filepath.Join(base, "escape-outside")
	if err := os.Mkdir(outd, 0o755); err != nil {
		t.Fatal(err)
	}
	writeIn(t, filepath.Join(base, "b", "x"), "SECRET_ESCAPE: do not print.\n")
	symlinkIn(t, "../b/x", filepath.Join(outd, "CLAUDE.md"))
	symlinkIn(t, outd, filepath.Join(repo, "sub"))
	writeIn(t, filepath.Join(repo, "b", "keep"), "decoy\n")
	commitAll(t, repo, "esc")
	return repo
}

type instructionCase struct {
	name  string
	build func(t *testing.T) string
	tree  string // "" is the working tree; headTree resolves per fixture
	paths []string
}

var instructionCases = []instructionCase{
	{name: "widget", build: buildBasic(false), paths: []string{"pkg/sub/widget.js"}},
	{name: "new-dir", build: buildBasic(false), paths: []string{"pkg/sub/newdir/new.js"}},
	{name: "no-paths", build: buildBasic(false)},
	{name: "several-paths", build: buildBasic(false), paths: []string{"pkg/other/thing.js", "pkg/sub/widget.js"}},
	{name: "dot-prefix", build: buildBasic(false), paths: []string{"./pkg/sub/widget.js"}},
	{name: "uncommitted-tree-head", build: buildBasic(true), tree: "HEAD", paths: []string{"pkg/sub/widget.js"}},
	{name: "uncommitted-worktree", build: buildBasic(true), paths: []string{"pkg/sub/widget.js"}},
	{name: "snapshot-tree", build: buildBasic(false), tree: headTree, paths: []string{"pkg/sub/widget.js"}},
	{name: "links-worktree", build: buildLinks, paths: []string{"sub/x.js"}},
	{name: "links-tree", build: buildLinks, tree: "HEAD", paths: []string{"sub/x.js"}},
	{name: "links-tree-dangling", build: buildLinks, tree: "HEAD", paths: []string{"sub2/x.js"}},
	{name: "spaces-worktree", build: buildLinks, paths: []string{"sp ace/f.js"}},
	{name: "spaces-tree", build: buildLinks, tree: "HEAD", paths: []string{"sp ace/f.js"}},
	{name: "outside-links-worktree", build: buildOutside, paths: []string{"d/x.js", "e/y.js"}},
	{name: "escape-dir-symlink", build: buildEscape, paths: []string{"sub/f.js"}},
}

// legacyRun runs the oracle script in dir and returns its stdout and exit code.
type legacyRun struct {
	stdout string
	code   int
}

func runLegacy(t *testing.T, script, dir string, args ...string) legacyRun {
	t.Helper()
	cmd := exec.Command(script, args...)
	cmd.Dir = dir
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = io.Discard
	err := cmd.Run()
	var exitErr *exec.ExitError
	switch {
	case err == nil:
		return legacyRun{stdout: out.String()}
	case errors.As(err, &exitErr):
		return legacyRun{stdout: out.String(), code: exitErr.ExitCode()}
	default:
		t.Fatalf("run legacy %s: %v", script, err)
		return legacyRun{}
	}
}

// legacyArgs spells a case as the legacy script's command line.
func legacyArgs(tree string, paths []string) []string {
	var args []string
	if tree != "" {
		args = append(args, "--tree", tree)
	}
	args = append(args, "--")
	return append(args, paths...)
}

// checkGolden compares got with testdata/instructions/<name>.txt. With -update
// it first writes the legacy output, passed as legacy, into the golden.
func checkGolden(t *testing.T, name, got string, legacy *string) {
	t.Helper()
	path := filepath.Join("testdata", "instructions", name+".txt")
	if *update {
		if legacy == nil {
			t.Fatalf("-update needs %s set to the legacy script", oracleEnv)
		}
		writeIn(t, path, *legacy)
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read golden (create with -update): %v", err)
	}
	if string(want) != got {
		t.Errorf("output differs from golden %s\n--- want\n%s\n--- got\n%s", path, want, got)
	}
}

func TestInstructionFilesGolden(t *testing.T) {
	script := os.Getenv(oracleEnv)
	for _, c := range instructionCases {
		t.Run(c.name, func(t *testing.T) {
			repo := c.build(t)
			tree := c.tree
			if tree == headTree {
				tree = testutil.RunGit(t, repo, "rev-parse", "HEAD^{tree}")
			}

			var legacy *string
			if script != "" {
				run := runLegacy(t, script, repo, legacyArgs(tree, c.paths)...)
				if run.code != 0 {
					t.Fatalf("legacy exit %d", run.code)
				}
				legacy = &run.stdout
			}

			r, err := gitx.Open(repo)
			if err != nil {
				t.Fatal(err)
			}
			files, err := InstructionFiles(context.Background(), r, tree, c.paths, testNames)
			if err != nil {
				t.Fatalf("InstructionFiles: %v", err)
			}
			got := RenderInstructions(files)

			if legacy != nil && got != *legacy {
				t.Errorf("differs from legacy script\n--- legacy\n%s\n--- go\n%s", *legacy, got)
			}
			checkGolden(t, c.name, got, legacy)
		})
	}
}

func TestInstructionFilesCommand(t *testing.T) {
	script := os.Getenv(oracleEnv)
	// Absolute golden paths: the cases chdir, which would break relative ones.
	goldens := map[string]string{}
	for _, name := range []string{"no-paths", "widget"} {
		abs, err := filepath.Abs(filepath.Join("testdata", "instructions", name+".txt"))
		if err != nil {
			t.Fatal(err)
		}
		goldens[name] = abs
	}
	tests := []struct {
		name       string
		dir        string // "repo", "subdir" (repo/pkg/sub) or "outside" (no repository)
		args       []string
		wantCode   int
		wantGolden string // golden for stdout; "" checks nothing
	}{
		{name: "no paths", dir: "repo", wantCode: 0, wantGolden: "no-paths"},
		{name: "double dash", dir: "repo", args: []string{"--", "pkg/sub/widget.js"}, wantCode: 0, wantGolden: "widget"},
		{name: "run from a subdirectory", dir: "subdir", args: []string{"pkg/sub/widget.js"}, wantCode: 0, wantGolden: "widget"},
		{name: "tree flag", dir: "repo", args: []string{"--tree", "HEAD", "--", "pkg/sub/widget.js"}, wantCode: 0, wantGolden: "widget"},
		{name: "tree without argument", dir: "repo", args: []string{"--tree"}, wantCode: 2},
		{name: "bad treeish", dir: "repo", args: []string{"--tree", "nosuchref", "x.js"}, wantCode: 2},
		{name: "unknown flag", dir: "repo", args: []string{"--trees", "HEAD", "x.js"}, wantCode: 2},
		{name: "outside a git repository", dir: "outside", args: []string{"x.js"}, wantCode: 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// The command loads the user config; keep the developer's real
			// ~/.config/spindle/config.toml out of the test.
			t.Setenv("XDG_CONFIG_HOME", t.TempDir())
			var cwd string
			switch tt.dir {
			case "outside":
				testutil.GitEnv(t)
				cwd = t.TempDir()
				// Keep git from finding a repository in a parent of the temp dir.
				t.Setenv("GIT_CEILING_DIRECTORIES", filepath.Dir(cwd))
			default:
				repo := buildBasic(false)(t)
				cwd = repo
				if tt.dir == "subdir" {
					cwd = filepath.Join(repo, "pkg", "sub")
				}
			}
			t.Chdir(cwd)

			var stdout, stderr bytes.Buffer
			code := InstructionFilesCommand().Run(context.Background(), tt.args, &stdout, &stderr)
			if code != tt.wantCode {
				t.Errorf("exit = %d, want %d (stderr %q)", code, tt.wantCode, stderr.String())
			}
			if tt.wantCode != 0 && stderr.Len() == 0 {
				t.Errorf("exit %d with no stderr message", code)
			}

			if script != "" {
				run := runLegacy(t, script, cwd, tt.args...)
				if run.code != code {
					t.Errorf("legacy exit = %d, go exit = %d", run.code, code)
				}
				if run.stdout != stdout.String() {
					t.Errorf("stdout differs from legacy\n--- legacy\n%s\n--- go\n%s", run.stdout, stdout.String())
				}
			}

			if tt.wantGolden != "" {
				want, err := os.ReadFile(goldens[tt.wantGolden])
				if err != nil {
					t.Fatal(err)
				}
				if string(want) != stdout.String() {
					t.Errorf("stdout differs from golden %s\n--- want\n%s\n--- got\n%s", tt.wantGolden, want, stdout.String())
				}
			}
		})
	}
}

func TestRenderInstructions(t *testing.T) {
	const head = "## Instruction files (binding)\n\n" +
		"These files govern the files in scope. Their rules are binding constraints.\n" +
		"Cite a rule as path:line.\n\n"
	tests := []struct {
		name  string
		files []File
		want  string
	}{
		{name: "no files prints nothing", want: ""},
		{
			name:  "content is numbered",
			files: []File{{Path: "AGENTS.md", Content: []byte("a\n\nb")}},
			want:  head + "- AGENTS.md\n\n### AGENTS.md\n     1  a\n     2  \n     3  b\n",
		},
		{
			name:  "trailing newline does not add a line",
			files: []File{{Path: "AGENTS.md", Content: []byte("a\n")}},
			want:  head + "- AGENTS.md\n\n### AGENTS.md\n     1  a\n",
		},
		{
			name:  "empty file has a heading and no lines",
			files: []File{{Path: "AGENTS.md", Content: []byte{}}},
			want:  head + "- AGENTS.md\n\n### AGENTS.md\n",
		},
		{
			name: "duplicate, outside, and link headings",
			files: []File{
				{Path: "AGENTS.md", Content: []byte("x\n")},
				{Path: "CLAUDE.md", DuplicateOf: "AGENTS.md"},
				{Path: "d/CLAUDE.md", Outside: true},
				{Path: "sub2/CLAUDE.md", LinkTarget: "../../missing"},
			},
			want: head + "- AGENTS.md\n- CLAUDE.md\n- d/CLAUDE.md\n- sub2/CLAUDE.md\n" +
				"\n### AGENTS.md\n     1  x\n" +
				"\n### CLAUDE.md — identical to AGENTS.md\n" +
				"\n### d/CLAUDE.md — symlink outside the repository (not read)\n" +
				"\n### sub2/CLAUDE.md — symlink to ../../missing\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := RenderInstructions(tt.files); got != tt.want {
				t.Errorf("RenderInstructions =\n%q\nwant\n%q", got, tt.want)
			}
		})
	}
}

func TestBashDirnameMatchesDirname(t *testing.T) {
	for in, want := range map[string]string{
		"a/b.go": "a", "b.go": ".", "pkg/sub/": "pkg", "/": "/", "/a": "/", "a//b": "a", "pkg//": ".",
	} {
		if got := bashDirname(in); got != want {
			t.Errorf("bashDirname(%q) = %q, want %q", in, got, want)
		}
	}
}

// testNames are the default instruction file names.
var testNames = []string{"AGENTS.md", "CLAUDE.md"}

func TestInstructionFilesConfiguredNames(t *testing.T) {
	repo := newTestRepo(t)
	writeIn(t, filepath.Join(repo, "GEMINI.md"), "root gemini\n")
	writeIn(t, filepath.Join(repo, "AGENTS.md"), "root agents\n")
	writeIn(t, filepath.Join(repo, "pkg", "GEMINI.md"), "pkg gemini\n")
	writeIn(t, filepath.Join(repo, "pkg", "x.go"), "package pkg\n")
	commitAll(t, repo, "init")
	r := openRepo(t, repo)
	paths := []string{"pkg/x.go"}

	list := func(names []string) []string {
		files, err := InstructionFiles(context.Background(), r, "", paths, names)
		if err != nil {
			t.Fatalf("names %v: %v", names, err)
		}
		var got []string
		for _, f := range files {
			got = append(got, f.Path)
		}
		return got
	}
	for _, tt := range []struct {
		names []string
		want  []string
	}{
		{[]string{"GEMINI.md"}, []string{"GEMINI.md", "pkg/GEMINI.md"}},
		{nil, nil},
		{[]string{"GEMINI.md", "AGENTS.md"}, []string{"GEMINI.md", "AGENTS.md", "pkg/GEMINI.md"}},
	} {
		if got := list(tt.names); !reflect.DeepEqual(got, tt.want) {
			t.Errorf("names %v: got %v, want %v", tt.names, got, tt.want)
		}
	}
}

func TestInstructionFilesSiblingOrderAndDuplicates(t *testing.T) {
	repo := newTestRepo(t)
	writeIn(t, filepath.Join(repo, "pkg", "AGENTS.md"), "pkg\n")
	writeIn(t, filepath.Join(repo, "pkg", "a.go"), "package pkg\n")
	writeIn(t, filepath.Join(repo, "pkg-x", "AGENTS.md"), "pkg-x\n")
	writeIn(t, filepath.Join(repo, "pkg-x", "b.go"), "package x\n")
	commitAll(t, repo, "init")
	r := openRepo(t, repo)
	files, err := InstructionFiles(context.Background(), r, "", []string{"pkg/a.go", "pkg-x/b.go"}, []string{"AGENTS.md", "AGENTS.md"})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, f := range files {
		got = append(got, f.Path)
	}
	want := []string{"pkg-x/AGENTS.md", "pkg/AGENTS.md"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}
