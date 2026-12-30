package termwidth

import "testing"

func TestWidthAndCut(t *testing.T) {
	tests := []struct {
		s    string
		want int
	}{{"abc", 3}, {"⌛ x", 4}, {"⏸", 2}, {"日本", 4}, {"é", 1}, {"", 0}}
	for _, tc := range tests {
		if got := Width(tc.s); got != tc.want {
			t.Errorf("Width(%q) = %d, want %d", tc.s, got, tc.want)
		}
	}
	if got := Cut("日本語", 5); got != "日本" {
		t.Errorf("Cut = %q", got)
	}
	if got := Cut("abc", 0); got != "" {
		t.Errorf("Cut 0 = %q", got)
	}
}
