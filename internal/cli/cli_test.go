package cli

import (
	"bytes"
	"context"
	"io"
	"strings"
	"sync"
	"testing"
)

// fixtures registers the test commands once, so the tests can run more than
// once in a process (-count=2) without tripping the duplicate-name panic.
var fixtures sync.Once

func setupFixtures() {
	fixtures.Do(func() {
		Register(Command{Name: "alpha-usage", Summary: "first one", Run: noop})
		Register(Command{Name: "zeta-usage", Summary: "last one", Run: noop})
		Register(Command{Name: "secret-usage", Summary: "hidden one", Hidden: true, Run: noop})
		Register(Command{Name: "hidden-dispatch", Hidden: true, Run: noop})
		Register(Command{Name: "lookup-test", Summary: "s", Run: noop})
		Register(Command{
			Name: "dispatch-test",
			Run: func(ctx context.Context, args []string, stdout, stderr io.Writer) int {
				if v, _ := ctx.Value(ctxKey{}).(string); v != "v" {
					stderr.Write([]byte("context not passed through"))
				}
				stdout.Write([]byte("args=" + strings.Join(args, ",")))
				return 7
			},
		})
	})
}

type ctxKey struct{}

func TestUsageSortedAndHiddenOmitted(t *testing.T) {
	setupFixtures()
	var buf bytes.Buffer
	Usage(&buf)
	out := buf.String()

	if strings.Contains(out, "secret-usage") {
		t.Errorf("hidden command listed in usage:\n%s", out)
	}
	ai := strings.Index(out, "alpha-usage")
	zi := strings.Index(out, "zeta-usage")
	if ai < 0 || zi < 0 {
		t.Fatalf("usage missing commands:\n%s", out)
	}
	if ai > zi {
		t.Errorf("usage not sorted by name:\n%s", out)
	}
	if !strings.Contains(out, "first one") {
		t.Errorf("usage missing summary:\n%s", out)
	}
}

func TestMain(t *testing.T) {
	setupFixtures()
	tests := []struct {
		name      string
		args      []string
		ctx       context.Context
		wantCode  int
		wantOut   string // substring of stdout
		wantErr   string // substring of stderr
		wantNoOut bool
		wantNoErr bool
	}{
		{name: "no args prints usage", args: nil, wantCode: 0, wantOut: "usage", wantNoErr: true},
		{name: "empty args prints usage", args: []string{}, wantCode: 0, wantOut: "usage", wantNoErr: true},
		{name: "help prints usage", args: []string{"help"}, wantCode: 0, wantOut: "usage", wantNoErr: true},
		{name: "--help prints usage", args: []string{"--help"}, wantCode: 0, wantOut: "usage", wantNoErr: true},
		{name: "-h prints usage", args: []string{"-h"}, wantCode: 0, wantOut: "usage", wantNoErr: true},
		{name: "-h after a command goes to that command", args: []string{"dispatch-test", "-h"}, wantCode: 7,
			wantOut: "args=-h", wantNoErr: true},
		{name: "unknown command", args: []string{"no-such-command-xyz"}, wantCode: 2,
			wantErr: "no-such-command-xyz", wantNoOut: true},
		{name: "unknown command prints usage on stderr", args: []string{"no-such-command-xyz"}, wantCode: 2,
			wantErr: "usage", wantNoOut: true},
		{name: "hidden command still dispatches", args: []string{"hidden-dispatch"}, wantCode: 0, wantNoErr: true},
		{name: "args and exit code passed through", args: []string{"dispatch-test", "a", "b"}, wantCode: 7,
			wantOut: "args=a,b", wantNoErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.WithValue(context.Background(), ctxKey{}, "v")
			var out, errOut bytes.Buffer
			code := Main(ctx, tt.args, &out, &errOut)
			if code != tt.wantCode {
				t.Errorf("exit = %d, want %d (stderr %q)", code, tt.wantCode, errOut.String())
			}
			if tt.wantOut != "" && !strings.Contains(out.String(), tt.wantOut) {
				t.Errorf("stdout = %q, want it to contain %q", out.String(), tt.wantOut)
			}
			if tt.wantErr != "" && !strings.Contains(errOut.String(), tt.wantErr) {
				t.Errorf("stderr = %q, want it to contain %q", errOut.String(), tt.wantErr)
			}
			if tt.wantNoOut && out.Len() != 0 {
				t.Errorf("stdout written: %q", out.String())
			}
			if tt.wantNoErr && errOut.Len() != 0 {
				t.Errorf("stderr written: %q", errOut.String())
			}
		})
	}
}

func TestLookup(t *testing.T) {
	setupFixtures()
	tests := []struct {
		name    string
		wantOK  bool
		summary string
	}{
		{"lookup-test", true, "s"},
		{"lookup-missing", false, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, ok := Lookup(tt.name)
			if ok != tt.wantOK || c.Summary != tt.summary {
				t.Errorf("Lookup(%q) = summary %q, ok %v; want %q, %v", tt.name, c.Summary, ok, tt.summary, tt.wantOK)
			}
		})
	}
}

func TestRegisterDuplicatePanics(t *testing.T) {
	setupFixtures()
	tests := []struct {
		name string
		cmd  Command
	}{
		{"duplicate name", Command{Name: "alpha-usage", Run: noop}},
		{"empty name", Command{Run: noop}},
		{"nil run", Command{Name: "nil-run-test"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Errorf("Register(%s) did not panic", tt.name)
				}
			}()
			Register(tt.cmd)
		})
	}
}

func noop(ctx context.Context, args []string, stdout, stderr io.Writer) int { return 0 }
