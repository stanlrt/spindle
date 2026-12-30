package shellcheck

import "testing"

func TestRewriteFlockChain(t *testing.T) {
	for _, tc := range []struct {
		name, cmd, rewritten, lock string
		ok                         bool
	}{
		{"one lock, plain second segment", "flock /tmp/a.lock make a && make b", "make a && make b", "/tmp/a.lock", true},
		{"same lock in both segments", "flock /tmp/a.lock make a && flock /tmp/a.lock make b", "make a && make b", "/tmp/a.lock", true},
		{"two lock paths", "flock /tmp/a.lock make a && flock /tmp/b.lock make b", "", "", false},
		{"no flock", "make a && make b", "", "", false},
		{"&& in quotes is one segment", "flock /tmp/a.lock sh -c 'x && y'", "sh -c 'x && y'", "/tmp/a.lock", true},
		{"&& in a subshell does not split", "( flock /tmp/a.lock make a && make b )", "", "", false},
		{"subshell after && stays raw", "flock /tmp/a.lock make a && (flock /tmp/a.lock make b)", "", "", false},
		{"semicolon is no chain", "make a; flock /tmp/a.lock make b", "", "", false},
		{"&& in a comment is no chain", "make a # x && flock /tmp/a.lock make b", "", "", false},
		{"pipe is no chain", "make a | flock /tmp/a.lock make b", "", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, lock, ok := RewriteFlockChain(tc.cmd)
			if ok != tc.ok || got != tc.rewritten || lock != tc.lock {
				t.Errorf("RewriteFlockChain(%q) = (%q, %q, %v), want (%q, %q, %v)", tc.cmd, got, lock, ok, tc.rewritten, tc.lock, tc.ok)
			}
		})
	}
}

func TestChainSegments(t *testing.T) {
	for _, tc := range []struct {
		cmd  string
		want []string
	}{
		{"a && b", []string{"a", "b"}},
		{"( a ) && ( b )", []string{"( a )", "( b )"}},
		{"( a && b ) && c", []string{"( a && b )", "c"}},
		{"a && ( b && c )", []string{"a", "( b && c )"}},
		{"a || b && c", []string{"a || b", "c"}},
		{"a;  b && c", []string{"a;  b", "c"}},
	} {
		got, err := chainSegments(tc.cmd)
		if err != nil {
			t.Fatalf("chainSegments(%q): %v", tc.cmd, err)
		}
		if len(got) != len(tc.want) {
			t.Errorf("chainSegments(%q) = %q, want %q", tc.cmd, got, tc.want)
			continue
		}
		for i := range got {
			if got[i] != tc.want[i] {
				t.Errorf("chainSegments(%q) = %q, want %q", tc.cmd, got, tc.want)
				break
			}
		}
	}
}
