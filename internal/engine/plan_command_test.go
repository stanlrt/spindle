package engine

import (
	"strings"
	"testing"
)

// R12: a plan test or integration_test command with a pipe is refused, and
// one that runs flock anywhere but as a leading `flock <abs path>` is refused.
func TestCommandProblem(t *testing.T) {
	for _, tc := range []struct {
		name, field, cmd string
		want             string // a substring of the problem, "" for none
	}{
		{"plain", "test", "go test ./a", ""},
		{"empty", "test", "", ""},
		{"leading flock", "test", "flock /tmp/go.lock go test ./a", ""},
		{"flock chain, leading", "integration_test", "flock /tmp/go.lock go test ./a && go vet ./a", ""},
		{"pipe", "test", "go test ./a | tee out.txt", "test pipes its output"},
		{"pipe in integration", "integration_test", "go test ./a |& cat", "integration_test pipes its output"},
		{"pipe quoted is no pipe", "test", "go test -run 'a|b' ./a", ""},
		{"or is no pipe", "test", "go test ./a || true", ""},
		{"raw flock after a command", "test", "go vet ./a && flock /tmp/go.lock go test ./a", "test runs flock outside a leading"},
		{"raw flock as a wrapper", "test", "env flock /tmp/go.lock go test ./a", "test runs flock outside a leading"},
		{"relative flock path", "test", "flock go.lock go test ./a", "test runs flock outside a leading"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := commandProblem(tc.field, tc.cmd)
			if tc.want == "" && got != "" {
				t.Errorf("commandProblem(%q) = %q, want none", tc.cmd, got)
			}
			if tc.want != "" && !strings.Contains(got, tc.want) {
				t.Errorf("commandProblem(%q) = %q, want %q", tc.cmd, got, tc.want)
			}
		})
	}
}
