package glob

import (
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

func TestMatch(t *testing.T) {
	tests := []struct {
		pattern, path string
		want          bool
	}{
		// anchored at the root: *.md matches root files only
		{"*.md", "README.md", true},
		{"*.md", "docs/README.md", false},
		// ** as a whole segment matches zero or more segments
		{"**/*.md", "README.md", true},
		{"**/*.md", "a/b/c.md", true},
		{"**/*.md", "a/b/c.go", false},
		{"a/**/z.go", "a/z.go", true},
		{"a/**/z.go", "a/b/c/z.go", true},
		{"a/**/z.go", "b/z.go", false},
		// docs/** matches everything under docs/
		{"docs/**", "docs/plans/x.md", true},
		{"docs/**", "docs/x", true},
		{"docs/**", "docs/a/b", true},
		{"docs/**", "docs", false},
		{"docs/**", "other/docs/x", false},
		{"**", "a/b", true},
		{"**", "", false},
		{"a/**/b", "a/b", true},
		{"a/**/b", "a/x/y/b", true},
		// a literal name matches the path and everything under it
		{"sub", "sub", true},
		{"sub", "sub/b.md", true},
		{"sub/", "sub/b.md", true},
		{"sub", "sub.txt", false},
		{"sub", "d/sub/b.md", false},
		// the empty pattern is the whole tree
		{"", "a/b", true},
		{"", "x", true},
		// * and ? stay within one segment
		{"a/*.go", "a/b.go", true},
		{"a/*.go", "a/b/c.go", false},
		{"a?c", "abc", true},
		{"a?c", "a/c", false},
		{"a*", "a/b", false},
		// literal paths
		{"go.mod", "go.mod", true},
		{"go.mod", "x/go.mod", false},
		// malformed pattern never matches
		{"[", "a", false},
		// a literal name with wildcard characters matches itself
		{"app/[id]/page.tsx", "app/[id]/page.tsx", true},
		{"app/[id]/page.tsx", "app/i/page.tsx", true},
		{"app/[id]", "app/[id]/page.tsx", true},
	}
	for _, tt := range tests {
		if got := Match(tt.pattern, tt.path); got != tt.want {
			t.Errorf("Match(%q, %q) = %v, want %v", tt.pattern, tt.path, got, tt.want)
		}
	}
}

func TestLiteralPathspec(t *testing.T) {
	tests := []struct {
		in, want string
	}{
		{"app/[id]/page.tsx", ":(literal)app/[id]/page.tsx"},
		{"*.md", ":(literal)*.md"},
		{"plain/path.go", ":(literal)plain/path.go"},
	}
	for _, tt := range tests {
		if got := LiteralPathspec(tt.in); got != tt.want {
			t.Errorf("LiteralPathspec(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestToPathspec(t *testing.T) {
	tests := []struct {
		in, want string
	}{
		{"*.md", ":(glob)*.md"},
		{"docs/**", ":(glob)docs/**"},
		{"a?b", ":(glob)a?b"},
		{"x[12].go", ":(glob)x[12].go"},
		{"plain/path.go", ":(glob)plain/path.go"},
		{"sub", ":(glob)sub"},
	}
	for _, tt := range tests {
		if got := ToPathspec(tt.in); got != tt.want {
			t.Errorf("ToPathspec(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

// TestPathspecMatchesGit checks that git, given ToPathspec output, selects
// exactly the files Match selects, for literal, directory and recursive patterns.
func TestPathspecMatchesGit(t *testing.T) {
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_AUTHOR_NAME", "t")
	t.Setenv("GIT_AUTHOR_EMAIL", "t@example.com")
	t.Setenv("GIT_COMMITTER_NAME", "t")
	t.Setenv("GIT_COMMITTER_EMAIL", "t@example.com")

	dir := t.TempDir()
	files := []string{"sub", "sub.txt", "lib/a.go", "lib/x/b.md", "d/sub/z.go", "docs/a/x.txt", "docs/top.md", "README.md", "x/y/c.md", "ab/c", "a1", "a/b", "a/q/r/b", "x/y/c1.go", "app/[id]/page.tsx", "app/i/page.tsx"}
	for _, f := range files {
		p := filepath.Join(dir, filepath.FromSlash(f))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{{"init", "-q"}, {"add", "-A"}} {
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}

	for _, pattern := range []string{"lib", "lib/", "sub", "docs/**", "**/*.md", "lib/**", "*.md", "", "a*", "a?", "a/**/b", "**", "x/**/c.md", "x/y/c?.go", "x/y/c[0-9].go", "d/sub", "docs", "app/[id]/page.tsx", "app/[id]"} {
		cmd := exec.Command("git", "-C", dir, "ls-files", "-z", "--", ToPathspec(pattern))
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("git ls-files %s: %v", pattern, err)
		}
		var gitSet []string
		for _, f := range strings.Split(string(out), "\x00") {
			if f != "" {
				gitSet = append(gitSet, f)
			}
		}
		var matchSet []string
		for _, f := range files {
			if Match(pattern, f) {
				matchSet = append(matchSet, f)
			}
		}
		sort.Strings(gitSet)
		sort.Strings(matchSet)
		if strings.Join(gitSet, ",") != strings.Join(matchSet, ",") {
			t.Errorf("pattern %q: git selected %q, Match selected %q", pattern, gitSet, matchSet)
		}
		if len(matchSet) == 0 {
			t.Errorf("pattern %q selected nothing; the case proves nothing", pattern)
		}
	}
}
