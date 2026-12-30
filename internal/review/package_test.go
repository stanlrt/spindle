package review

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/gitx"
	"github.com/stanlrt/spindle/internal/testutil"
	"github.com/stanlrt/spindle/internal/workspace"
)

// reviewOracleEnv names the legacy review-package script. When set, every
// case also runs it on the same repo and must print the same bytes, and
// -update writes its output into the goldens.
const reviewOracleEnv = "REVIEW_PACKAGE_ORACLE"

const (
	nestedRule  = "# Sub rules\nNESTED_RULE: never read a whole collection in one call.\n"
	headTreeArg = "HEAD^{tree}"
)

// filler returns n indented, unique filler lines, as the legacy test does.
func filler(n int, prefix string) string {
	var b strings.Builder
	for i := 1; i <= n; i++ {
		fmt.Fprintf(&b, "  const %s%d = %d;\n", prefix, i, i)
	}
	return b.String()
}

func widgetJS() string {
	return "function renderPanel(items) {\n" + filler(12, "before") +
		"  wrapWithKey(items, () => {\n    let count = 0;\n  });\n" +
		filler(12, "after") +
		"} // end renderPanel\n\nfunction trailing() {\n  return 1;\n}\n"
}

func longJS() string {
	return "function longTail() {\n  let seed = 0;\n" + filler(60, "tail") +
		"  const farMarker = 1;\n} // end longTail\n"
}

func fileIn(t *testing.T, repo, rel, content string) {
	t.Helper()
	testutil.WriteFile(t, filepath.Join(repo, rel), content)
}

func appendIn(t *testing.T, repo, rel, content string) {
	t.Helper()
	f, err := os.OpenFile(filepath.Join(repo, rel), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(content); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func replaceIn(t *testing.T, repo, rel, old, repl string) {
	t.Helper()
	path := filepath.Join(repo, rel)
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), old) {
		t.Fatalf("%s: %q not found", rel, old)
	}
	testutil.WriteFile(t, path, strings.Replace(string(b), old, repl, 1))
}

func openRepo(t *testing.T, dir string) *gitx.Repo {
	t.Helper()
	r, err := gitx.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// pkgFixture is the legacy make_fixture, committed as c1.
func pkgFixture(t *testing.T) string {
	t.Helper()
	repo := testutil.NewRepo(t)
	fileIn(t, repo, "AGENTS.md", "# Root rules\nROOT_RULE: keep functions small.\n")
	fileIn(t, repo, "pkg/sub/AGENTS.md", nestedRule)
	fileIn(t, repo, "pkg/sub/CLAUDE.md", nestedRule)
	fileIn(t, repo, "pkg/sub/deep/AGENTS.md", "DEEP_RULE: deep only.\n")
	fileIn(t, repo, "pkg/other/AGENTS.md", "SIBLING_RULE: other only.\n")
	fileIn(t, repo, "README.md", "readme\n")
	fileIn(t, repo, "pkg/other/thing.js", "export const other = 1;\n")
	fileIn(t, repo, "pkg/sub/widget.js", widgetJS())
	fileIn(t, repo, "pkg/sub/long.js", longJS())
	testutil.CommitAll(t, repo, "c1")
	return repo
}

// pkgChange is the legacy make_change, committed as c2.
func pkgChange(t *testing.T, repo string) {
	t.Helper()
	replaceIn(t, repo, "pkg/sub/widget.js", "    let count = 0;", "    let count = items.length;")
	replaceIn(t, repo, "pkg/sub/long.js", "  let seed = 0;", "  let seed = 1;")
	fileIn(t, repo, "pkg/other/thing.js", "export const other = 2;\n")
	fileIn(t, repo, "pkg/sub/fresh.js", "function fresh() {\n"+filler(60, "fresh")+"}\n")
	testutil.CommitAll(t, repo, "c2")
}

// pkgRun is one case's inputs, for the port and for the legacy script alike.
type pkgRun struct {
	repo       string
	base, head string
	paths      []string
	cap        int
}

func committedChange(t *testing.T) pkgRun {
	t.Helper()
	repo := pkgFixture(t)
	pkgChange(t, repo)
	return pkgRun{repo: repo, base: "HEAD~1", head: "HEAD", cap: 400}
}

func buildSnapshot(t *testing.T) pkgRun {
	t.Helper()
	repo := pkgFixture(t)
	pkgChange(t, repo)
	appendIn(t, repo, "pkg/sub/AGENTS.md", "SNAPSHOT_RULE: from the working tree.\n")
	head, err := openRepo(t, repo).Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return pkgRun{repo: repo, base: testutil.RunGit(t, repo, "rev-parse", headTreeArg), head: head, cap: 400}
}

func buildConfigNoise(t *testing.T) pkgRun {
	t.Helper()
	run := committedChange(t)
	testutil.RunGit(t, run.repo, "config", "color.ui", "always")
	testutil.RunGit(t, run.repo, "config", "diff.external", "/bin/echo")
	return run
}

// buildRename: a rename with a small edit, a binary change, and a renamed
// function file whose path holds a space.
func buildRename(t *testing.T) pkgRun {
	t.Helper()
	repo := testutil.NewRepo(t)
	var seq strings.Builder
	for i := 1; i <= 30; i++ {
		fmt.Fprintf(&seq, "line %d\n", i)
	}
	fileIn(t, repo, "old.txt", seq.String())
	fileIn(t, repo, "bin.dat", "\x00\x01\x02")
	fileIn(t, repo, "old long.js", "function oldLong() {\n"+filler(60, "rl")+
		"  let mark = 0;\n"+filler(60, "rm")+"}\n")
	testutil.CommitAll(t, repo, "r1")
	testutil.RunGit(t, repo, "mv", "old.txt", "new.txt")
	replaceIn(t, repo, "new.txt", "\nline 5\n", "\nline five\n")
	fileIn(t, repo, "bin.dat", "\x00\x01\x03")
	if err := os.MkdirAll(filepath.Join(repo, "dir b"), 0o755); err != nil {
		t.Fatal(err)
	}
	testutil.RunGit(t, repo, "mv", "old long.js", "dir b/new long.js")
	replaceIn(t, repo, "dir b/new long.js", "  let mark = 0;", "  let mark = 1;")
	testutil.CommitAll(t, repo, "r2")
	return pkgRun{repo: repo, base: "HEAD~1", head: "HEAD", cap: 45}
}

func buildBig(t *testing.T) pkgRun {
	t.Helper()
	repo := testutil.NewRepo(t)
	fileIn(t, repo, "huge.js", "function huge() {\n"+filler(20000, "hg")+"  let target = 0;\n}\n")
	testutil.CommitAll(t, repo, "b1")
	replaceIn(t, repo, "huge.js", "  let target = 0;", "  let target = 1;")
	testutil.CommitAll(t, repo, "b2")
	return pkgRun{repo: repo, base: "HEAD~1", head: "HEAD", cap: 400}
}

// buildTypechange: a regular file becomes a symlink, before a capped file.
func buildTypechange(t *testing.T) pkgRun {
	t.Helper()
	repo := testutil.NewRepo(t)
	fileIn(t, repo, "a.txt", "plain\n")
	fileIn(t, repo, "z.js", "function longOne() {\n"+filler(30, "aa")+
		"  let mark = 0;\n"+filler(30, "bb")+"}\n")
	testutil.CommitAll(t, repo, "t1")
	if err := os.Remove(filepath.Join(repo, "a.txt")); err != nil {
		t.Fatal(err)
	}
	symlinkIn(t, "z.js", filepath.Join(repo, "a.txt"))
	replaceIn(t, repo, "z.js", "  let mark = 0;", "  let mark = 1;")
	testutil.CommitAll(t, repo, "t2")
	return pkgRun{repo: repo, base: "HEAD~1", head: "HEAD", cap: 45}
}

// buildFilemode: core.fileMode=false with an executable file, snapshotted.
func buildFilemode(t *testing.T) pkgRun {
	t.Helper()
	repo := testutil.NewRepo(t)
	fileIn(t, repo, "run.sh", "#!/bin/sh\necho hi\n")
	if err := os.Chmod(filepath.Join(repo, "run.sh"), 0o755); err != nil {
		t.Fatal(err)
	}
	fileIn(t, repo, "other.txt", "a\n")
	testutil.CommitAll(t, repo, "f1")
	testutil.RunGit(t, repo, "config", "core.fileMode", "false")
	appendIn(t, repo, "other.txt", "b\n")
	head, err := openRepo(t, repo).Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return pkgRun{repo: repo, base: testutil.RunGit(t, repo, "rev-parse", headTreeArg), head: head, cap: 400}
}

func hasLine(text, line string) bool {
	for _, l := range strings.Split(text, "\n") {
		if l == line {
			return true
		}
	}
	return false
}

// lineNo returns the 1-based line of text that equals line, or 0.
func lineNo(text, line string) int {
	for i, l := range strings.Split(text, "\n") {
		if l == line {
			return i + 1
		}
	}
	return 0
}

func mustLine(t *testing.T, pkg, line string) {
	t.Helper()
	if !hasLine(pkg, line) {
		t.Errorf("missing line %q", line)
	}
}

func mustHave(t *testing.T, pkg, needle string) {
	t.Helper()
	if !strings.Contains(pkg, needle) {
		t.Errorf("missing %q", needle)
	}
}

func mustLack(t *testing.T, pkg, needle string) {
	t.Helper()
	if strings.Contains(pkg, needle) {
		t.Errorf("unexpected %q", needle)
	}
}

func checkDefault(t *testing.T, pkg string) {
	mustLine(t, pkg, "## Instruction files (binding)")
	mustLine(t, pkg, "     2  ROOT_RULE: keep functions small.")
	mustLine(t, pkg, "     2  NESTED_RULE: never read a whole collection in one call.")
	mustHave(t, pkg, "SIBLING_RULE")
	mustLack(t, pkg, "DEEP_RULE")
	files := lineNo(pkg, "## Files changed")
	instr := lineNo(pkg, "## Instruction files (binding)")
	diff := lineNo(pkg, "## Diff")
	if !(files > 0 && files < instr && instr < diff) {
		t.Errorf("section order: files %d, instructions %d, diff %d", files, instr, diff)
	}
	mustLine(t, pkg, " function renderPanel(items) {")
	mustLine(t, pkg, " } // end renderPanel")
	mustLine(t, pkg, "   const farMarker = 1;")
	mustLine(t, pkg, "# Context: each hunk shows its whole enclosing function (cap: 400 lines per file)")
	mustLack(t, pkg, "# context capped:")
}

func checkCap45(t *testing.T, pkg string) {
	mustLine(t, pkg, "# context capped: pkg/sub/long.js (function context over 45 lines; -U10 shown)")
	mustLine(t, pkg, "# Context capped (-U10 shown): pkg/sub/long.js")
	mustLack(t, pkg, "farMarker")
	mustLack(t, pkg, "# context capped: pkg/sub/widget.js")
	mustLine(t, pkg, " } // end renderPanel")
	mustLack(t, pkg, "# context capped: pkg/sub/fresh.js")
}

func checkPathspec(t *testing.T, pkg string) {
	mustHave(t, pkg, "NESTED_RULE")
	mustLack(t, pkg, "SIBLING_RULE")
	mustLack(t, pkg, "pkg/sub/long.js")
}

func checkSnapshot(t *testing.T, pkg string) {
	mustLine(t, pkg, "     3  SNAPSHOT_RULE: from the working tree.")
}

func checkConfigNoise(t *testing.T, pkg string) {
	mustLine(t, pkg, " } // end renderPanel")
}

func checkRename(t *testing.T, pkg string) {
	mustLine(t, pkg, "rename to new.txt")
	mustHave(t, pkg, "Binary files")
	mustLine(t, pkg, "# context capped: dir b/new long.js (function context over 45 lines; -U10 shown)")
	mustLine(t, pkg, "# Context capped (-U10 shown): dir b/new long.js")
}

func checkBig(t *testing.T, pkg string) {
	mustHave(t, pkg, "# context capped: huge.js")
	mustHave(t, pkg, "+  let target = 1;")
}

func checkTypechange(t *testing.T, pkg string) {
	mustLine(t, pkg, "# context capped: z.js (function context over 45 lines; -U10 shown)")
	mustLack(t, pkg, "# context capped: a.txt")
}

func checkFilemode(t *testing.T, pkg string) {
	mustLine(t, pkg, "+b")
	mustLack(t, pkg, "old mode")
}

// packageCases mirrors every review-package case in
// tests/claude-code/test-sdd-review-context.sh.
var packageCases = []struct {
	name  string
	build func(t *testing.T) pkgRun
	check func(t *testing.T, pkg string)
}{
	{"default", committedChange, checkDefault},
	{"cap45", func(t *testing.T) pkgRun { r := committedChange(t); r.cap = 45; return r }, checkCap45},
	{"pathspec", func(t *testing.T) pkgRun {
		r := committedChange(t)
		r.paths = []string{"pkg/sub/widget.js"}
		return r
	}, checkPathspec},
	{"snapshot", buildSnapshot, checkSnapshot},
	{"config-noise", buildConfigNoise, checkConfigNoise},
	{"rename-binary", buildRename, checkRename},
	{"big-function", buildBig, checkBig},
	{"typechange", buildTypechange, checkTypechange},
	{"filemode", buildFilemode, checkFilemode},
}

// checkPackageGolden compares got with testdata/package/<name>.md. With
// -update it first writes the legacy output, passed as legacy, into the golden.
func checkPackageGolden(t *testing.T, name, got string, legacy *string) {
	t.Helper()
	path := filepath.Join("testdata", "package", name+".md")
	if *update {
		if legacy == nil {
			t.Fatalf("-update needs %s set to the legacy script", reviewOracleEnv)
		}
		testutil.WriteFile(t, path, *legacy)
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read golden (create with -update): %v", err)
	}
	if string(want) != got {
		t.Errorf("output differs from golden %s\n--- want\n%s\n--- got\n%s", path, want, got)
	}
}

// runLegacyPackage runs the legacy script with --print-path and returns the
// package file it names.
func runLegacyPackage(t *testing.T, script, dir string, env []string, args ...string) string {
	t.Helper()
	cmd := exec.Command(script, append([]string{"--print-path"}, args...)...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), env...)
	var out, errb bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errb
	if err := cmd.Run(); err != nil {
		t.Fatalf("legacy review-package %v: %v\n%s", args, err, errb.String())
	}
	b, err := os.ReadFile(strings.TrimSuffix(out.String(), "\n"))
	if err != nil {
		t.Fatalf("read legacy package: %v", err)
	}
	return string(b)
}

func TestBuildPackageCases(t *testing.T) {
	script := os.Getenv(reviewOracleEnv)
	for _, c := range packageCases {
		t.Run(c.name, func(t *testing.T) {
			run := c.build(t)

			var legacy *string
			if script != "" {
				args := []string{run.base, run.head}
				if len(run.paths) > 0 {
					args = append(append(args, "--"), run.paths...)
				}
				out := runLegacyPackage(t, script, run.repo,
					[]string{"SDD_CONTEXT_CAP=" + strconv.Itoa(run.cap)}, args...)
				legacy = &out
			}

			got, err := BuildPackage(context.Background(), openRepo(t, run.repo), PackageOptions{
				Base:             run.base,
				Head:             run.head,
				Paths:            run.paths,
				Cap:              run.cap,
				InstructionFiles: testNames,
				noCommitLine:     true, // the goldens are the legacy script's output
			})
			if err != nil {
				t.Fatalf("BuildPackage: %v", err)
			}
			if legacy != nil && got != *legacy {
				t.Errorf("differs from legacy script\n--- legacy\n%s\n--- go\n%s", *legacy, got)
			}
			checkPackageGolden(t, c.name, got, legacy)
			c.check(t, got)
		})
	}
}

func TestBuildPackageRejectsBadCap(t *testing.T) {
	run := committedChange(t)
	for _, cap := range []int{0, -1} {
		_, err := BuildPackage(context.Background(), openRepo(t, run.repo), PackageOptions{
			Base: "HEAD~1", Head: "HEAD", Cap: cap, InstructionFiles: testNames,
		})
		if err == nil {
			t.Errorf("cap %d: want error", cap)
		}
	}
}

func TestRootRelativePathspecs(t *testing.T) {
	root := t.TempDir()
	sub := filepath.Join(root, "pkg", "sub")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	in := []string{"widget.js", "../x.go", ":(glob)**/*.js", "/abs/y.go"}
	if got, want := rootRelativePathspecs(root, sub, in), []string{"pkg/sub/widget.js", "pkg/x.go", ":(glob)**/*.js", "/abs/y.go"}; !slices.Equal(got, want) {
		t.Errorf("from subdir = %v, want %v", got, want)
	}
	if got := rootRelativePathspecs(root, root, in); !slices.Equal(got, in) {
		t.Errorf("from root = %v, want unchanged", got)
	}
}

func TestReviewPackageCommandPathspecFromSubdir(t *testing.T) {
	run := committedChange(t)
	t.Chdir(filepath.Join(run.repo, "pkg", "sub"))
	var stdout, stderr bytes.Buffer
	if code := ReviewPackageCommand(fixedSettings).Run(context.Background(), []string{"--print-path", "HEAD~1", "HEAD", "--", "widget.js"}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d, stderr %q", code, stderr.String())
	}
	b, err := os.ReadFile(strings.TrimSuffix(stdout.String(), "\n"))
	if err != nil {
		t.Fatal(err)
	}
	checkPathspec(t, string(b))
}

func TestReviewPackageCommand(t *testing.T) {
	run := committedChange(t)
	goldenDefault, err := filepath.Abs(filepath.Join("testdata", "package", "default.md"))
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(run.repo)
	cmd := ReviewPackageCommand(fixedSettings)

	scratch, err := workspace.Scratch(run.repo)
	if err != nil {
		t.Fatal(err)
	}
	pathRE := regexp.MustCompile(`^review-[0-9a-f]{7}\.\.[0-9a-f]{7}\.md\n$`)
	pathspecRE := regexp.MustCompile(`^review-[0-9a-f]{7}\.\.[0-9a-f]{7}-[0-9a-f]{8}\.md\n$`)
	summaryRE := regexp.MustCompile(`^wrote (.+): 4 file\(s\) changed, (\d+) bytes\n$`)

	tests := []struct {
		name   string
		env    string
		args   []string
		code   int
		stderr string
		stdout func(t *testing.T, out string)
	}{
		{
			name: "print-path default name matches golden",
			args: []string{"--print-path", "HEAD~1", "HEAD"},
			stdout: func(t *testing.T, out string) {
				if !pathRE.MatchString(filepath.Base(strings.TrimSuffix(out, "\n")) + "\n") {
					t.Fatalf("stdout %q is not the default package path", out)
				}
				if filepath.Dir(strings.TrimSuffix(out, "\n")) != scratch {
					t.Fatalf("stdout %q is not under the scratch dir %s", out, scratch)
				}
				b, err := os.ReadFile(strings.TrimSuffix(out, "\n"))
				if err != nil {
					t.Fatal(err)
				}
				want, err := os.ReadFile(goldenDefault)
				if err != nil {
					t.Fatal(err)
				}
				if string(b) != string(want) {
					t.Errorf("package differs from golden default")
				}
			},
		},
		{
			name: "summary line",
			args: []string{"HEAD~1", "HEAD"},
			stdout: func(t *testing.T, out string) {
				m := summaryRE.FindStringSubmatch(out)
				if m == nil {
					t.Fatalf("stdout %q is not the summary line", out)
				}
				if filepath.Dir(m[1]) != scratch {
					t.Fatalf("summary path %s is not under the scratch dir %s", m[1], scratch)
				}
				st, err := os.Stat(m[1])
				if err != nil {
					t.Fatal(err)
				}
				if got := strconv.FormatInt(st.Size(), 10); got != m[2] {
					t.Errorf("bytes = %s, file has %s", m[2], got)
				}
			},
		},
		{
			name: "pathspec adds crc suffix",
			args: []string{"--print-path", "HEAD~1", "HEAD", "--", "pkg/sub/widget.js"},
			stdout: func(t *testing.T, out string) {
				if !pathspecRE.MatchString(filepath.Base(strings.TrimSuffix(out, "\n")) + "\n") {
					t.Fatalf("stdout %q has no pathspec suffix", out)
				}
				b, err := os.ReadFile(strings.TrimSuffix(out, "\n"))
				if err != nil {
					t.Fatal(err)
				}
				checkPathspec(t, string(b))
			},
		},
		{name: "bad BASE", args: []string{"--print-path", "nosuchrev", "HEAD"}, code: 2, stderr: "bad BASE: nosuchrev"},
		{name: "bad HEAD", args: []string{"HEAD~1", "nosuchrev"}, code: 2, stderr: "bad HEAD: nosuchrev"},
		{name: "no refs", args: nil, code: 2, stderr: "usage:"},
		{name: "one ref", args: []string{"HEAD~1"}, code: 2, stderr: "usage:"},
		{name: "junk after refs", args: []string{"HEAD~1", "HEAD", "pkg/sub/widget.js"}, code: 2, stderr: "usage:"},
		{name: "non-numeric cap", env: "abc", args: []string{"HEAD~1", "HEAD"}, code: 2, stderr: "SPINDLE_CONTEXT_CAP"},
		{name: "zero cap", env: "0", args: []string{"HEAD~1", "HEAD"}, code: 2, stderr: "SPINDLE_CONTEXT_CAP"},
		{name: "negative cap", env: "-5", args: []string{"HEAD~1", "HEAD"}, code: 2, stderr: "SPINDLE_CONTEXT_CAP"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("SPINDLE_CONTEXT_CAP", tc.env)
			var stdout, stderr bytes.Buffer
			code := cmd.Run(context.Background(), tc.args, &stdout, &stderr)
			if code != tc.code {
				t.Fatalf("exit %d, want %d; stderr %q", code, tc.code, stderr.String())
			}
			if tc.stderr != "" && !strings.Contains(stderr.String(), tc.stderr) {
				t.Errorf("stderr %q missing %q", stderr.String(), tc.stderr)
			}
			if tc.stdout != nil {
				tc.stdout(t, stdout.String())
			}
		})
	}
}

// firstParentPackage builds a FirstParent package of base..head in repo.
func firstParentPackage(t *testing.T, repo, base, head string) string {
	t.Helper()
	got, err := BuildPackage(context.Background(), openRepo(t, repo), PackageOptions{
		Base: base, Head: head, Cap: 400, InstructionFiles: testNames, FirstParent: true,
	})
	if err != nil {
		t.Fatalf("BuildPackage: %v", err)
	}
	return got
}

func TestPackageFirstParentSkipsTrunk(t *testing.T) {
	repo := testutil.NewRepo(t)
	fileIn(t, repo, "f.txt", "a\nb\nc\n")
	testutil.CommitAll(t, repo, "A")
	testutil.RunGit(t, repo, "checkout", "-q", "-b", "feat")
	fileIn(t, repo, "f.txt", "a\nFEAT\nc\n")
	testutil.CommitAll(t, repo, "B")
	gates := testutil.RunGit(t, repo, "rev-parse", "HEAD")
	testutil.RunGit(t, repo, "checkout", "-q", "main")
	fileIn(t, repo, "f.txt", "a\nTRUNK\nc\n")
	fileIn(t, repo, "trunk_only.txt", "TRUNK_ONLY_LINE\n")
	testutil.CommitAll(t, repo, "T")
	testutil.RunGit(t, repo, "checkout", "-q", "feat")
	cmd := exec.Command("git", "merge", "-q", "main", "-m", "M")
	cmd.Dir = repo
	if err := cmd.Run(); err == nil {
		t.Fatal("merge: want a conflict")
	}
	fileIn(t, repo, "f.txt", "a\nRESOLVED\nc\n")
	testutil.CommitAll(t, repo, "M")

	pkg := firstParentPackage(t, repo, gates, "HEAD")
	mustHave(t, pkg, "# First-parent commits only")
	mustHave(t, pkg, "### merge ")
	mustLine(t, pkg, "+RESOLVED")
	mustLine(t, pkg, "diff --git a/f.txt b/f.txt")
	mustLack(t, pkg, "trunk_only.txt")
	mustLack(t, pkg, "TRUNK_ONLY_LINE")

	// The plain tree diff of the same range shows the trunk commit.
	plain, err := BuildPackage(context.Background(), openRepo(t, repo), PackageOptions{
		Base: gates, Head: "HEAD", Cap: 400, InstructionFiles: testNames,
	})
	if err != nil {
		t.Fatal(err)
	}
	mustHave(t, plain, "trunk_only.txt")
}

func TestPackageFirstParentLinear(t *testing.T) {
	repo := testutil.NewRepo(t)
	fileIn(t, repo, "AGENTS.md", "# Root rules\nROOT_RULE: keep functions small.\n")
	fileIn(t, repo, "one.txt", "one\n")
	fileIn(t, repo, "two.txt", "two\n")
	testutil.CommitAll(t, repo, "A")
	base := testutil.RunGit(t, repo, "rev-parse", "HEAD")
	fileIn(t, repo, "one.txt", "ONE_EDIT\n")
	testutil.CommitAll(t, repo, "B")
	fileIn(t, repo, "two.txt", "TWO_EDIT\n")
	testutil.CommitAll(t, repo, "C")

	pkg := firstParentPackage(t, repo, base, "HEAD")
	b := lineNo(pkg, "+ONE_EDIT")
	c := lineNo(pkg, "+TWO_EDIT")
	if b == 0 || c == 0 || b > c {
		t.Fatalf("want both commits, oldest first (lines %d, %d):\n%s", b, c, pkg)
	}
	if n := strings.Count(pkg, "### commit "); n != 4 {
		t.Errorf("want 2 commit headings in each of stat and diff, got %d:\n%s", n, pkg)
	}
	mustHave(t, pkg, "ROOT_RULE")
	mustLack(t, pkg, "### working tree")

	// A tree equal to HEAD's tree holds no uncommitted edit: no segment.
	headTree := testutil.RunGit(t, repo, "rev-parse", "HEAD^{tree}")
	mustLack(t, firstParentPackage(t, repo, base, headTree), "### working tree")

	// A tree head adds the uncommitted working-tree edits after the commits.
	fileIn(t, repo, "one.txt", "WORKTREE_EDIT\n")
	testutil.RunGit(t, repo, "add", "-A")
	tree := testutil.RunGit(t, repo, "write-tree")
	pkg = firstParentPackage(t, repo, base, tree)
	w := lineNo(pkg, "+WORKTREE_EDIT")
	if w == 0 || w < lineNo(pkg, "+TWO_EDIT") {
		t.Fatalf("want the working-tree edit after the commits (line %d):\n%s", w, pkg)
	}
	mustHave(t, pkg, "### working tree (uncommitted)")

	// Nothing since base: no segments, no error.
	pkg = firstParentPackage(t, repo, "HEAD", "HEAD")
	mustLack(t, pkg, "### commit")
}

func TestPackageRemergeVersion(t *testing.T) {
	for v, want := range map[string]bool{
		"git version 2.36.0":                 true,
		"git version 2.43.0":                 true,
		"git version 3.0.1":                  true,
		"git version 2.39.3 (Apple Git-146)": true,
		"git version 2.35.8":                 false,
		"git version 1.9.0":                  false,
		"git version x":                      false,
		"":                                   false,
	} {
		if got := remergeSupported(v); got != want {
			t.Errorf("remergeSupported(%q) = %v, want %v", v, got, want)
		}
	}
}

// A first-parent range mixing a merge with plain commits shows the merge's
// conflict resolution and each plain commit, and no trunk line.
func TestPackageFirstParentMixesMergeAndCommits(t *testing.T) {
	repo := testutil.NewRepo(t)
	fileIn(t, repo, "f.txt", "a\nb\nc\n")
	testutil.CommitAll(t, repo, "A")
	testutil.RunGit(t, repo, "checkout", "-q", "-b", "feat")
	fileIn(t, repo, "f.txt", "a\nFEAT\nc\n")
	testutil.CommitAll(t, repo, "B")
	gates := testutil.RunGit(t, repo, "rev-parse", "HEAD")
	testutil.RunGit(t, repo, "checkout", "-q", "main")
	fileIn(t, repo, "f.txt", "a\nTRUNK\nc\n")
	fileIn(t, repo, "trunk_only.txt", "TRUNK_ONLY_LINE\n")
	testutil.CommitAll(t, repo, "T")
	testutil.RunGit(t, repo, "checkout", "-q", "feat")
	cmd := exec.Command("git", "merge", "-q", "main", "-m", "M")
	cmd.Dir = repo
	if err := cmd.Run(); err == nil {
		t.Fatal("merge: want a conflict")
	}
	fileIn(t, repo, "f.txt", "a\nRESOLVED\nc\n")
	testutil.CommitAll(t, repo, "M")
	fileIn(t, repo, "plain.txt", "PLAIN_COMMIT\n")
	testutil.CommitAll(t, repo, "P")

	pkg := firstParentPackage(t, repo, gates, "HEAD")
	mustHave(t, pkg, "### merge ")
	mustLine(t, pkg, "+RESOLVED")
	mustLine(t, pkg, "+PLAIN_COMMIT")
	mustLack(t, pkg, "TRUNK_ONLY_LINE")
}

// The version error of a merge range names the needed git and the one found.
func TestPackageRemergeVersionError(t *testing.T) {
	if err := remergeVersionErr("git version 2.35.8"); err == nil || !strings.Contains(err.Error(), `found "git version 2.35.8"`) {
		t.Errorf("error = %v, want the found version named", err)
	}
	if err := remergeVersionErr("git version 2.36.0"); err != nil {
		t.Errorf("supported version: %v", err)
	}
}

// TestBaseCommit checks R9: a commit base is kept as it is, and a tree base
// gets a commit of that tree on top of HEAD, so `git log` and `git merge-base`
// work on it; the same tree gives the same commit id.
func TestBaseCommit(t *testing.T) {
	repo := testutil.NewRepo(t)
	fileIn(t, repo, "f.txt", "a\n")
	testutil.CommitAll(t, repo, "A")
	head := testutil.RunGit(t, repo, "rev-parse", "HEAD")
	r := openRepo(t, repo)
	ctx := context.Background()
	if got, err := BaseCommit(ctx, r, head); err != nil || got != head {
		t.Errorf("BaseCommit(commit) = %q, %v; want %q", got, err, head)
	}
	fileIn(t, repo, "f.txt", "wave1\n")
	tree, err := r.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got, err := BaseCommit(ctx, r, tree)
	if err != nil {
		t.Fatal(err)
	}
	if typ := testutil.RunGit(t, repo, "cat-file", "-t", got); typ != "commit" {
		t.Fatalf("BaseCommit(tree) = %s, a %s; want a commit", got, typ)
	}
	if gotTree := testutil.RunGit(t, repo, "rev-parse", got+"^{tree}"); gotTree != tree {
		t.Errorf("base commit tree = %s; want %s", gotTree, tree)
	}
	if mb := testutil.RunGit(t, repo, "merge-base", got, "HEAD"); mb != head {
		t.Errorf("merge-base = %s; want HEAD %s", mb, head)
	}
	if again, err := BaseCommit(ctx, r, tree); err != nil || again != got {
		t.Errorf("BaseCommit(tree) again = %q, %v; want %q", again, err, got)
	}
	if _, err := BaseCommit(ctx, r, "nope"); err == nil {
		t.Error("BaseCommit(bad ref): want an error")
	}
}

// TestPackageStatesRealState checks R9: without any option the header says from
// the real tree state whether the changes are committed, for a commit and for
// a tree, and Delta adds the fix-wave delta scope line.
func TestPackageStatesRealState(t *testing.T) {
	repo := testutil.NewRepo(t)
	fileIn(t, repo, "f.txt", "a\n")
	testutil.CommitAll(t, repo, "A")
	base := testutil.RunGit(t, repo, "rev-parse", "HEAD")
	fileIn(t, repo, "f.txt", "b\n")
	testutil.CommitAll(t, repo, "B")
	r := openRepo(t, repo)
	ctx := context.Background()
	build := func(head string, delta bool) string {
		t.Helper()
		got, err := BuildPackage(ctx, r, PackageOptions{Base: base, Head: head, Cap: 400, Delta: delta})
		if err != nil {
			t.Fatalf("BuildPackage: %v", err)
		}
		return got
	}

	headTree := testutil.RunGit(t, repo, "rev-parse", "HEAD^{tree}")
	pkg := build(headTree, false)
	mustHave(t, pkg, "# Changes: committed (the head tree is HEAD ")
	mustLack(t, pkg, "no-commit model")
	mustLack(t, pkg, "# Scope:")
	pkg = build("HEAD", false)
	mustHave(t, pkg, "# Changes: committed (the head is a commit)")
	mustLack(t, pkg, "no-commit model")
	mustHave(t, firstParentPackage(t, repo, base, "HEAD"), "# Changes: committed (the head is a commit)")

	fileIn(t, repo, "f.txt", "c\n")
	tree, err := r.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	pkg = build(tree, true)
	mustHave(t, pkg, "# Changes: uncommitted (the head tree holds working-tree edits on top of HEAD ")
	mustHave(t, pkg, "# Scope: fix-wave delta")
	mustLine(t, pkg, "+c")

	// A wave that changed nothing still builds and states the scope.
	pkg = build(base, true)
	mustHave(t, pkg, "# Scope: fix-wave delta")
	mustHave(t, pkg, "# Changes: committed (the head is a commit)")
}
