package glob

import "testing"

func TestPrefixesCollide(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want bool
	}{
		{"a/**", "a/**", true},
		{"a/**", "a/b/**", true},
		{"a/**", "ab/**", false},
		{"a", "a/b.go", true},
		{"a/", "a/b.go", true},
		{"a/x.go", "a/y.go", false},
		{"a/x*", "a/y.go", true},
		{"**", "z/q.go", true},
		{"**/*.go", "z/q.txt", true},
		{"app/[id]/page.tsx", "app/[id]/page.tsx", true},
		{"a/*/x", "a/b/y", true},
	} {
		if got := PrefixesCollide(tc.a, tc.b); got != tc.want {
			t.Errorf("PrefixesCollide(%q, %q) = %v, want %v", tc.a, tc.b, got, tc.want)
		}
		if got := PrefixesCollide(tc.b, tc.a); got != tc.want {
			t.Errorf("PrefixesCollide(%q, %q) = %v, want %v", tc.b, tc.a, got, tc.want)
		}
	}
}

// TestCommonFileImpliesPrefixes shows why no list of tracked files is needed:
// two globs that match one file always have prefixes of which one contains
// the other, so the first half of the collision rule follows from the second.
func TestCommonFileImpliesPrefixes(t *testing.T) {
	segments := []string{"a", "b", "*", "**", "?", "[ab]"}
	names := []string{"a", "b", "c", "[ab]", "*"}
	paths := func(parts []string) []string {
		var out []string
		for _, x := range parts {
			out = append(out, x)
			for _, y := range parts {
				out = append(out, x+"/"+y)
				for _, z := range parts {
					out = append(out, x+"/"+y+"/"+z)
				}
			}
		}
		return out
	}
	globs, common := paths(segments), 0
	for _, file := range paths(names) {
		var matching []string
		for _, g := range globs {
			if Match(g, file) {
				matching = append(matching, g)
			}
		}
		prefixes := map[string]string{}
		for _, g := range matching {
			prefixes[Prefix(g)] = g
		}
		for _, a := range prefixes {
			for _, b := range prefixes {
				common++
				if !PrefixesCollide(a, b) {
					t.Fatalf("%q and %q match %q, but their prefixes do not collide", a, b, file)
				}
			}
		}
	}
	if common == 0 {
		t.Fatal("no two globs matched one file; the test proves nothing")
	}
}
