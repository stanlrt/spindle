package gate

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/testutil"
)

// fixed is a Runner that gives one answer to every command.
type fixed struct {
	exit Exit
	err  error
	got  *Command
}

func (f fixed) Run(_ context.Context, c Command) (Exit, error) {
	if f.got != nil {
		*f.got = c
	}
	return f.exit, f.err
}

func TestRunJudgesTheExit(t *testing.T) {
	p := smallProject(t, map[string]string{"src/a": "a\n"})
	for _, tc := range []struct {
		exit Exit
		want Outcome
		why  string
	}{
		{Exit{}, Passed, "exit code 0"},
		{Exit{Code: 1}, Failed, "exit code 1; see the.log"},
		{Exit{Code: 74}, Failed, "exit code 74"},
		{Exit{Code: 75}, CouldNotRun, "exit code 75; see the.log"},
		{Exit{Code: 76}, Failed, "exit code 76"},
		{Exit{Code: 137}, Failed, "exit code 137"},
		{Exit{Code: 137, Signaled: true}, Failed, "signal 9 ended it; see the.log"},
		{Exit{Code: 0, TimedOut: true}, CouldNotRun, "ended after 1m0s, three times its budget; see the.log"},
	} {
		var got Command
		res, err := Run(context.Background(), fixed{exit: tc.exit, got: &got}, p.checkout(), Gate{Name: "g", Cmd: "check it", Budget: 20 * time.Second, Inputs: []string{"src/**"}}, "the.log")
		if err != nil || res.Outcome != tc.want || res.Exit != tc.exit || !strings.Contains(res.Why, tc.why) || len(res.Changed) != 0 {
			t.Errorf("%+v: result = %+v, %v; want %s because of %q", tc.exit, res, err, tc.want, tc.why)
		}
		if got.Line != "check it" || got.Dir != p.dir || got.Limit != time.Minute || got.Log != "the.log" || !slices.Equal(got.Env, []string{"SPINDLE_COMMIT=" + p.commit}) {
			t.Errorf("command = %+v", got)
		}
	}
	broken := errors.New("broken")
	if _, err := Run(context.Background(), fixed{err: broken}, p.checkout(), Gate{}, ""); !errors.Is(err, broken) {
		t.Errorf("error = %v, want that of the runner", err)
	}
}

func TestRunNeedsACleanCheckout(t *testing.T) {
	g := Gate{Name: "g", Cmd: "true", Budget: time.Minute, Inputs: []string{"src/**"}, Owns: []string{"tools/check"}}
	for _, tc := range []struct {
		name   string
		change func(t *testing.T, p *project)
		want   string // "" when the run goes on
	}{
		{"changed input", func(t *testing.T, p *project) { write(t, filepath.Join(p.dir, "src/a b"), "x") }, `["src/a b"] differ`},
		{"staged input", func(t *testing.T, p *project) {
			write(t, filepath.Join(p.dir, "src/a b"), "x")
			testutil.RunGit(t, p.dir, "add", "-A")
		}, `["src/a b"] differ`},
		{"deleted input", func(t *testing.T, p *project) { os.Remove(filepath.Join(p.dir, "src/a b")) }, `["src/a b"] differ`},
		{"new input", func(t *testing.T, p *project) { write(t, filepath.Join(p.dir, "src/new/c"), "x") }, `["src/new/c"] differ`},
		{"changed file of the check", func(t *testing.T, p *project) { write(t, filepath.Join(p.dir, "tools/check"), "true\n") }, `["tools/check"] differ`},
		{"input outside a sparse checkout", func(t *testing.T, p *project) { testutil.RunGit(t, p.dir, "sparse-checkout", "set", "tools") }, `["src/a b"] differ`},
		{"input that is assumed to be unchanged", func(t *testing.T, p *project) {
			testutil.RunGit(t, p.dir, "update-index", "--assume-unchanged", "src/a b")
			write(t, filepath.Join(p.dir, "src/a b"), "x")
		}, `["src/a b"] differ`},
		{"another commit", func(t *testing.T, p *project) { testutil.RunGit(t, p.dir, "commit", "-q", "--allow-empty", "-m", "x") }, `["HEAD"] differ`},
		{"ignored file", func(t *testing.T, p *project) { write(t, filepath.Join(p.dir, "src/x.tmp"), "x") }, ""},
		{"file outside the inputs", func(t *testing.T, p *project) { write(t, filepath.Join(p.dir, "other"), "x") }, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := smallProject(t, map[string]string{"src/a b": "a\n", "tools/check": "false\n", ".gitignore": "*.tmp\n"})
			tc.change(t, p)
			_, err := Run(context.Background(), fixed{}, p.checkout(), g, "")
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Errorf("error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestRunNamesChangedInputs(t *testing.T) {
	p := smallProject(t, map[string]string{"src/a": "a\n", "tools/check": "false\n"})
	g := Gate{Name: "g", Cmd: "echo b > src/a; echo c > other; echo true > tools/check", Budget: time.Minute, Inputs: []string{"src/**"}, Owns: []string{"tools/check"}}
	res, err := Run(context.Background(), Shell{}, p.checkout(), g, filepath.Join(t.TempDir(), "log"))
	if err != nil || !slices.Equal(res.Changed, []string{"src/a", "tools/check"}) {
		t.Errorf("result = %+v, %v; want src/a and tools/check as changed", res, err)
	}
}

func TestVersions(t *testing.T) {
	p := smallProject(t, map[string]string{"version": "1.2\n"})
	log := filepath.Join(t.TempDir(), "log")
	for _, tc := range []struct{ cmd, want, fault string }{
		{"", "", ""},
		{"cat version", "1.2\n", ""},
		{"echo 1.0; echo warning $$ >&2", "1.0\n", ""},
		{"nosuchtool --version | head -1", "", "the versions command printed nothing to its standard output; see " + log},
		{"exit 4", "", "the versions command ended with exit code 4; see " + log},
	} {
		got, err := Versions(context.Background(), Shell{}, p.checkout(), Gate{Versions: tc.cmd, Budget: time.Minute}, log)
		if got != tc.want || (err == nil) != (tc.fault == "") || err != nil && !strings.Contains(err.Error(), tc.fault) {
			t.Errorf("Versions(%q) = %q, %v", tc.cmd, got, err)
		}
	}
}
