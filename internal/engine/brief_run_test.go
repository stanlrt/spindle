package engine

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/config"
	"github.com/stanlrt/spindle/internal/graph"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/plan"
	"github.com/stanlrt/spindle/internal/state"
)

// R12: every fixer brief gets a run line under its own step id.

// TestBriefRunLineParentFix checks that a parent fix brief ends with the run
// line of the command its parent check runs: the integration test plus the
// scoped gate over the parent's leaf files.
func TestBriefRunLineParentFix(t *testing.T) {
	e := newEnv(t)
	e.write("spindle.toml", "[[gates.always]]\nname = \"vet\"\ncmd = \"make vet\"\nscoped = \"vet {dirs}\"\n")
	e.git("add", "spindle.toml")
	e.git("commit", "-q", "-m", "gate")
	e.parentCheckReady()
	e.runCmd("parent-1/check", "exit 1")
	b, err := os.ReadFile(e.step(e.next(), "parent-1/fix-1").Brief)
	if err != nil {
		t.Fatal(err)
	}
	want := "\n\n## Run\n\nspindle run --step parent-1/fix-1 -- sh -c 'true && vet ./p'\n\nCopy this line; never type a step id.\n"
	if !strings.HasSuffix(string(b), want) {
		t.Errorf("parent fix brief does not end with the parent check run line:\n%s", b)
	}
}

// TestRunCommandsParent checks the parent fix commands directly: none for a
// parent with no integration test, else the parent check command over the
// fix's scope.
func TestRunCommandsParent(t *testing.T) {
	cfg := config.Defaults()
	cfg.Gates["always"] = []config.Gate{{Name: "vet", Cmd: "make vet", Scoped: "vet {dirs}"}}
	pl := &plan.Plan{Tasks: map[model.TaskID]*plan.Task{
		"1":   {ID: "1", Children: []model.TaskID{"1.1"}},
		"1.1": {ID: "1.1", Parent: "1", Files: []string{"src/a.go"}, Test: "go test ./src"},
	}}
	p := &pass{cfg: cfg, plan: pl}
	s := &model.Step{ID: "parent-1/fix-1", Role: model.RoleFixer, Task: "1"}
	rec := &state.StepRecord{ID: s.ID, Scope: []string{"src/a.go"}}

	got, err := p.runCommands(s, rec, "")
	if err != nil || got != nil {
		t.Errorf("no integration test: runCommands = %q, %v; want none", got, err)
	}

	pl.Tasks["1"].IntegrationTest = "make it"
	got, err = p.runCommands(s, rec, "")
	if want := []string{"make it && vet ./src"}; err != nil || !slices.Equal(got, want) {
		t.Errorf("runCommands = %q, %v; want %q", got, err, want)
	}
}

// TestBriefRunLineFinalFix checks that a final fix brief ends with one run
// line per gate that applies to the branch, in walker.gates order: the
// always gate, then the gate of the class the branch touches; the gate of a
// class it does not touch gets no line.
func TestBriefRunLineFinalFix(t *testing.T) {
	e := loadStall(t, "sequential-final-checks")
	e.write("spindle.toml", "[classes]\ntext = [\"*.txt\"]\nnever = [\"nowhere/**\"]\n\n"+
		"[[gates.always]]\nname = \"lint\"\ncmd = \"make lint\"\n\n"+
		"[[gates.text]]\nname = \"unit\"\ncmd = \"make unit\"\n\n"+
		"[[gates.never]]\nname = \"skip\"\ncmd = \"make skip\"\n")
	e.git("add", "spindle.toml")
	e.git("commit", "-q", "-m", "gates")
	at := e.finalReviews(1, finalFail)
	d, err := Next(context.Background(), e.root, stageAt(at))
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(e.step(d, "final/fix-1").Brief)
	if err != nil {
		t.Fatal(err)
	}
	want := "\n\n## Run\n\nspindle run --step final/fix-1 -- sh -c 'make lint'\n" +
		"spindle run --step final/fix-1 -- sh -c 'make unit'\n\nCopy these lines; never type a step id.\n"
	if !strings.HasSuffix(string(b), want) {
		t.Errorf("final fix brief does not end with the gate run lines:\n%s", b)
	}
}

// TestBriefRunLineFlockRewrite checks R11 and R12: a plan test command of
// the form `VAR=value flock <path> <cmd>` becomes a run line that takes the
// lock through spindle run --exclusive, with no raw flock and no pipe.
func TestBriefRunLineFlockRewrite(t *testing.T) {
	e := newEnv(t)
	e.startPlan(tk{"1", "One", files("a.txt"), "test = \"GOFLAGS=-p=1 flock /tmp/spindle-test.lock go test ./x\"\nrisk = []\n"})
	b, err := os.ReadFile(e.step(e.next(), "task-1/implement").Brief)
	if err != nil {
		t.Fatal(err)
	}
	want := "\n\n## Run\n\nspindle run --step task-1/implement --exclusive /tmp/spindle-test.lock -- sh -c 'env GOFLAGS=-p=1 go test ./x'\n\nCopy this line; never type a step id.\n"
	if !strings.HasSuffix(string(b), want) {
		t.Errorf("implement brief does not end with the rewritten run line:\n%s", b)
	}
	run := section(string(b), "## Run")
	if strings.Contains(run, "flock") || strings.Contains(run, "|") {
		t.Errorf("run section has a raw flock or a pipe:\n%s", run)
	}
}

// TestRunLineFor checks the R11 run line directly: a lock path that needs
// quoting is quoted, and a command RewriteFlock refuses keeps the plain
// RunLine.
func TestRunLineFor(t *testing.T) {
	sh := []string{"sh", "-c"}
	if got, want := runLineFor("s/x", sh, "flock '/tmp/a b.lock' make"), "spindle run --step s/x --exclusive '/tmp/a b.lock' -- sh -c 'make'"; got != want {
		t.Errorf("runLineFor = %q, want %q", got, want)
	}
	if got, want := runLineFor("s/x", sh, "make check"), "spindle run --step s/x -- sh -c 'make check'"; got != want {
		t.Errorf("runLineFor no flock = %q, want %q", got, want)
	}
	// The rewritten line quotes the shell and the command as graph.RunLine
	// does: only the --exclusive option sits between them.
	for _, c := range []string{`echo "it's"`, `echo a b`, `echo $HOME`, `echo ''`, `printf '%s' "x y"`} {
		plain := graph.RunLine("s/x", []string{"/bin/my sh", "-c"}, c)
		got := runLineFor("s/x", []string{"/bin/my sh", "-c"}, "flock /tmp/a.lock "+c)
		if want := strings.Replace(plain, " -- ", " --exclusive /tmp/a.lock -- ", 1); got != want {
			t.Errorf("runLineFor quoting of %q = %q, want %q", c, got, want)
		}
	}
	for _, tc := range []struct{ name, cmd, want string }{
		{"leaf chain, one lock",
			`GOFLAGS=-p=1 flock /tmp/go.lock go test ./a && GOFLAGS=-p=1 flock /tmp/go.lock go test ./b`,
			`spindle run --step s/x --exclusive /tmp/go.lock -- sh -c 'env GOFLAGS=-p=1 go test ./a && env GOFLAGS=-p=1 go test ./b'`},
		{"chain with a step that takes no lock",
			`flock /tmp/go.lock go test ./a && sh check.sh './p q'`,
			`spindle run --step s/x --exclusive /tmp/go.lock -- sh -c 'go test ./a && sh check.sh '\''./p q'\'''`},
		{"two lock paths stay raw",
			`flock /tmp/a.lock make a && flock /tmp/b.lock make b`,
			`spindle run --step s/x -- sh -c 'flock /tmp/a.lock make a && flock /tmp/b.lock make b'`},
		{"relative lock path stays raw",
			`flock /tmp/a.lock make a && flock a.lock make b`,
			`spindle run --step s/x -- sh -c 'flock /tmp/a.lock make a && flock a.lock make b'`},
		{"&& inside quotes is not a chain",
			`flock /tmp/a.lock sh -c 'x && y'`,
			`spindle run --step s/x --exclusive /tmp/a.lock -- sh -c 'sh -c '\''x && y'\'''`},
		{"flock only as an argument",
			`flock /tmp/go.lock go test ./a && sh .spindle/scoped-check.sh ./internal/flock ./internal/engine`,
			`spindle run --step s/x --exclusive /tmp/go.lock -- sh -c 'go test ./a && sh .spindle/scoped-check.sh ./internal/flock ./internal/engine'`},
		{"flock argument alone is no lock",
			`sh .spindle/scoped-check.sh ./internal/flock ./internal/engine`,
			`spindle run --step s/x -- sh -c 'sh .spindle/scoped-check.sh ./internal/flock ./internal/engine'`},
		{"env wrapper flock stays raw",
			`GOFLAGS=-p=1 flock /tmp/go.lock go test ./a && env GOFLAGS=-p=1 flock /tmp/go.lock go test ./b`,
			`spindle run --step s/x -- sh -c 'GOFLAGS=-p=1 flock /tmp/go.lock go test ./a && env GOFLAGS=-p=1 flock /tmp/go.lock go test ./b'`},
		{"subshell flock stays raw",
			`flock /tmp/go.lock go test ./a && (flock /tmp/go.lock make)`,
			`spindle run --step s/x -- sh -c 'flock /tmp/go.lock go test ./a && (flock /tmp/go.lock make)'`},
		{"sh -c flock stays raw",
			`flock /tmp/go.lock go test ./a && sh -c 'flock /tmp/go.lock make'`,
			`spindle run --step s/x -- sh -c 'flock /tmp/go.lock go test ./a && sh -c '\''flock /tmp/go.lock make'\'''`},
		{"chain with no flock",
			`make a && make b`,
			`spindle run --step s/x -- sh -c 'make a && make b'`},
	} {
		if got := runLineFor("s/x", sh, tc.cmd); got != tc.want {
			t.Errorf("%s: runLineFor = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// TestRunLineParentFlock checks R11 on a parent fix line: the parent check
// command `<integration test> && <scoped gate>` whose integration test takes
// a flock becomes one run line that takes the lock through --exclusive and
// holds no raw flock.
func TestRunLineParentFlock(t *testing.T) {
	cfg := config.Defaults()
	cfg.Gates["always"] = []config.Gate{{Name: "vet", Cmd: "make vet", Scoped: "sh .spindle/scoped-check.sh {dirs}"}}
	pl := &plan.Plan{Tasks: map[model.TaskID]*plan.Task{
		"1": {ID: "1", Children: []model.TaskID{"1.1"},
			IntegrationTest: "PATH=/x:$PATH GOFLAGS=-p=1 flock /tmp/go-heavy.lock go test ./src"},
		"1.1": {ID: "1.1", Parent: "1", Files: []string{"src/a.go"}, Test: "go test ./src"},
	}}
	p := &pass{cfg: cfg, plan: pl}
	s := &model.Step{ID: "parent-1/fix-1", Role: model.RoleFixer, Task: "1"}
	cmds, err := p.runCommands(s, &state.StepRecord{ID: s.ID, Scope: []string{"src/a.go"}}, "")
	if err != nil || len(cmds) != 1 {
		t.Fatalf("runCommands = %q, %v; want one command", cmds, err)
	}
	got := runLineFor(s.ID, []string{"sh", "-c"}, cmds[0])
	want := `spindle run --step parent-1/fix-1 --exclusive /tmp/go-heavy.lock -- sh -c ` +
		`'env PATH=/x:$PATH GOFLAGS=-p=1 go test ./src && sh .spindle/scoped-check.sh ./src'`
	if got != want {
		t.Errorf("parent fix run line = %q, want %q", got, want)
	}
	if strings.Contains(got, "flock") {
		t.Errorf("parent fix run line has a raw flock: %s", got)
	}
}
