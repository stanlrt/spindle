package gate

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/testutil"
	"github.com/stanlrt/spindle/internal/trunk"
)

func (p *project) prover() Prover {
	return Prover{Trunk: p.trunk, Runner: Shell{}, Logs: filepath.Join(p.t.TempDir(), "logs")}
}

func (p *project) prove(pr Prover, g Gate) Proof {
	p.t.Helper()
	proof, err := pr.Prove(context.Background(), g, p.commit)
	if err != nil {
		p.t.Fatal(err)
	}
	return proof
}

// wantUntouched checks that nothing is left of the checkouts and that the
// checkout of the user is as before.
func (p *project) wantUntouched() {
	p.t.Helper()
	if got := testutil.RunGit(p.t, p.dir, "worktree", "list", "--porcelain"); strings.Count(got, "worktree ") != 1 {
		p.t.Errorf("checkouts are left:\n%s", got)
	}
	if got := testutil.RunGit(p.t, p.dir, "status", "--porcelain"); got != "" {
		p.t.Errorf("the checkout of the user changed:\n%s", got)
	}
}

const breakRule = "--- a/src/a\n+++ b/src/a\n@@ -1 +1 @@\n-good\n+bad\n"

func patch(data string) Plant { return Plant{Name: "p", Patch: []byte(data)} }

func command(script string) Plant {
	return Plant{Name: "p", Folder: []trunk.File{{Path: "run", Data: []byte("#!/bin/sh\n" + script + "\n"), Exec: true}, {Path: "data/new", Data: []byte("bad\n")}}}
}

// TestProve has one gate for each way in which a proof ends.
func TestProve(t *testing.T) {
	const check = "grep -q good src/a"
	p := smallProject(t, map[string]string{"src/a": "good\n", "tools/check": check + "\n", "other": "good\n", ".gitignore": "*.tmp\n"})
	for _, tc := range []struct {
		name, cmd string
		plant     Plant
		fault     string // "" when there is none
		unknown   string
	}{
		{"patch", check, patch(breakRule), "", ""},
		{"command", check, command(`cp "$(dirname "$0")/data/new" src/a`), "", ""},
		{"command that adds a file", "test ! -e src/b", command("touch src/b"), "", ""},
		{"gate that reads the commit", `git show "$SPINDLE_COMMIT:src/a" | grep -q good`, patch(breakRule), "", ""},
		{"gate that reads HEAD", "git show HEAD:src/a | grep -q good", patch(breakRule), "", ""},

		{"gate that fails on the commit", "false", patch(breakRule), "on the unmodified commit it failed: it ended with exit code 1; see ", ""},
		{"gate that misses the plant", "true", patch(breakRule), `on the plant "p" it passed: it ended with exit code 0`, ""},
		{"gate that changes its inputs", "echo >> src/a", patch(breakRule), `it changes its own inputs ["src/a"]`, ""},
		{"patch that no longer applies", check, patch(strings.Replace(breakRule, "-good", "-old", 1)), `the plant "p" does not apply: `, ""},
		{"empty patch", check, patch(""), `the plant "p" does not apply: `, ""},
		{"command that changes nothing", check, command("echo good > src/a"), `the plant "p" changes nothing that git stores`, ""},
		{"command that changes an ignored file", check, command("echo > x.tmp"), `the plant "p" changes nothing that git stores`, ""},
		{"command that fails", check, command("echo bad > src/a; exit 1"), `the plant "p" could not be applied: its command ended with exit code 1; see `, ""},

		{"command that breaks the check", "sh tools/check", command("rm tools/check"), `the plant "p" changes ["tools/check"], which the gate owns`, ""},
		{"command that replaces the check", "sh tools/check", command("echo exit 1 > tools/check"), `the plant "p" changes ["tools/check"], which the gate owns`, ""},
		{"command that changes the check and an input", "sh tools/check", command("echo bad > src/a; echo exit 1 > tools/check"), `the plant "p" changes ["tools/check"], which the gate owns`, ""},
		{"command that changes no input", "grep -q good other", command("echo bad > other"), `the plant "p" changes only ["other"], which no glob of the inputs matches`, ""},
		{"gate that counts the files of the checkout", `test "$(ls -A | wc -l)" = 5`, command("touch src/b"), `on the plant "p" it passed`, ""},

		{"gate that is killed on the plant", check + " || kill -9 $$", patch(breakRule), "", `on the plant "p" it failed: signal 9 ended it; see `},
		{"gate whose child is killed on the plant", check + " || sh -c 'kill -9 $$' || exit $?", patch(breakRule), "", `on the plant "p" it failed: it ended with exit code 137; see `},
		{"gate that misses a program on the plant", check + " || no-such-program", patch(breakRule), "", `on the plant "p" it failed: it ended with exit code 127; see `},
		{"gate that cannot start a program on the plant", check + " || ./src/a", patch(breakRule), "", `on the plant "p" it failed: it ended with exit code 126; see `},
		{"gate that is killed on the commit", "kill -9 $$", patch(breakRule), "", "on the unmodified commit it failed: signal 9 ended it; see "},
		{"command that is killed", check, command("kill -9 $$"), "", `the plant "p" could not be applied: its command `},
		{"gate that never runs", "exit 75", patch(breakRule), "", "on the unmodified commit it could not run: "},
		{"gate that cannot run on the plant", check + " || exit 75", patch(breakRule), "", `on the plant "p" it could not run: `},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := Gate{Name: "g", Cmd: tc.cmd, Inputs: []string{"src/**", "tools/**"}, Owns: []string{"tools/check"}, Budget: time.Minute, Plants: []Plant{tc.plant}}
			proof := p.prove(p.prover(), g)
			if proof.Proven() != (tc.fault == "" && tc.unknown == "") {
				t.Errorf("Proven = %t: %+v", proof.Proven(), proof)
			}
			wantOnly(t, "faults", proof.Faults, tc.fault)
			wantOnly(t, "unknown", proof.Unknown, tc.unknown)
			p.wantUntouched()
		})
	}
}

func wantOnly(t *testing.T, what string, got []string, want string) {
	t.Helper()
	if want == "" && len(got) == 0 {
		return
	}
	if want == "" || len(got) != 1 || !strings.Contains(got[0], want) {
		t.Errorf("%s = %q, want %q", what, got, want)
	}
}

// A time limit says nothing about the rule. Read as a failure, it would prove
// a gate that hangs on every plant.
func TestProveCountsNoTimeLimitAsAFailure(t *testing.T) {
	p := smallProject(t, map[string]string{"src/a": "good\n"})
	g := Gate{Name: "g", Cmd: "grep -q good src/a || sleep 600", Inputs: []string{"src/**"}, Budget: time.Second, Plants: []Plant{patch(breakRule)}}
	proof := p.prove(p.prover(), g)
	wantOnly(t, "faults", proof.Faults, "")
	wantOnly(t, "unknown", proof.Unknown, "it was ended after 3s")
	p.wantUntouched()
}

// slowPlants is a Shell under which the command of each plant is too slow.
type slowPlants struct{ Shell }

func (s slowPlants) Run(ctx context.Context, c Command) (Exit, error) {
	if strings.HasSuffix(c.Line, "/run'") {
		return Exit{TimedOut: true}, nil
	}
	return s.Shell.Run(ctx, c)
}

func TestProveCountsNoSlowPlantAsAFault(t *testing.T) {
	p := smallProject(t, map[string]string{"src/a": "good\n"})
	pr := p.prover()
	pr.Runner = slowPlants{}
	proof := p.prove(pr, Gate{Name: "g", Cmd: "grep -q good src/a", Inputs: []string{"src/**"}, Budget: time.Minute, Plants: []Plant{command("echo bad > src/a")}})
	wantOnly(t, "faults", proof.Faults, "")
	wantOnly(t, "unknown", proof.Unknown, `the plant "p" could not be applied: its command was ended at its time limit; see `)
}

// A gate that looks at all files must see no trace of the proof, or it could
// fail on a plant without finding it.
func TestProveAddsNoFile(t *testing.T) {
	p := smallProject(t, map[string]string{"src/a": "good\n"})
	lists := t.TempDir()
	cmd := "find . -name .git -prune -o -print | sort > '" + lists + "'/$(cat src/a); grep -q good src/a"
	if proof := p.prove(p.prover(), Gate{Name: "g", Cmd: cmd, Inputs: []string{"src/**"}, Budget: time.Minute, Plants: []Plant{command("echo bad > src/a; touch src/b")}}); !proof.Proven() {
		t.Errorf("proof = %+v", proof)
	}
	before, after := readFile(t, filepath.Join(lists, "good")), readFile(t, filepath.Join(lists, "bad"))
	if after != before+"./src/b\n" {
		t.Errorf("files on the commit:\n%son the plant:\n%swant src/b as the only new one", before, after)
	}
}

// The checkout of a gate is whole although that of the user is not.
func TestProveFromASparseCheckout(t *testing.T) {
	p := smallProject(t, map[string]string{"src/a": "bad\n", "docs/x": "x\n"})
	testutil.RunGit(t, p.dir, "sparse-checkout", "set", "docs")
	proof := p.prove(p.prover(), Gate{Name: "g", Cmd: "! grep -r bad src", Inputs: []string{"src/**"}, Budget: time.Minute, Plants: []Plant{patch(breakRule)}})
	wantOnly(t, "faults", proof.Faults, "on the unmodified commit it failed: it ended with exit code 1; see ")
	if _, err := os.Stat(filepath.Join(p.dir, "src")); err == nil {
		t.Error("the checkout of the user is no longer sparse")
	}
	p.wantUntouched()
}

// Git sets such variables for its hooks, and they name the user's repository.
func TestProveIgnoresTheVariablesOfGit(t *testing.T) {
	for name, file := range map[string]string{"GIT_DIR": ".git", "GIT_INDEX_FILE": ".git/index"} {
		t.Run(name, func(t *testing.T) {
			p := smallProject(t, map[string]string{"src/a": "good\n"})
			write(t, filepath.Join(p.dir, "src/mine"), "staged\n")
			testutil.RunGit(t, p.dir, "add", "-A")
			state := func() string {
				return testutil.RunGit(t, p.dir, "status", "--porcelain") + "\n" + testutil.RunGit(t, p.dir, "rev-parse", "main", "HEAD") + "\n" + testutil.RunGit(t, p.dir, "symbolic-ref", "HEAD")
			}
			before := state()
			t.Setenv(name, filepath.Join(p.dir, file))
			proof := p.prove(p.prover(), Gate{Name: "g", Cmd: `test -z "$` + name + `" || exit 75; grep -q good src/a`, Inputs: []string{"src/**"}, Budget: time.Minute, Plants: []Plant{patch(breakRule)}})
			os.Unsetenv(name)
			if !proof.Proven() {
				t.Errorf("proof = %+v", proof)
			}
			if after := state(); after != before {
				t.Errorf("the checkout of the user was\n%s\nand is\n%s", before, after)
			}
		})
	}
}

func TestProveRemovesReadOnlyFolders(t *testing.T) {
	p := smallProject(t, map[string]string{"src/a": "good\n", ".gitignore": "cache/\n"})
	pr, temp := p.prover(), t.TempDir()
	t.Setenv("TMPDIR", temp)
	readOnly := "mkdir -p cache/in && touch cache/in/file && chmod -R a-w cache"
	breaks := command("echo bad > src/a; cd \"$(dirname \"$0\")\" && chmod a-w data .")
	proof := p.prove(pr, Gate{Name: "g", Cmd: readOnly + "; grep -q good src/a", Inputs: []string{"src/**"}, Budget: time.Minute, Plants: []Plant{breaks}})
	if !proof.Proven() || len(proof.Left) != 0 {
		t.Errorf("proof = %+v", proof)
	}
	if left, err := os.ReadDir(temp); err != nil || len(left) != 0 {
		t.Errorf("left in the folder for temporary files: %v, %v", left, err)
	}
	p.wantUntouched()
}

func TestProveKeepsItsVerdictWhenAFolderIsLeft(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root may write to a read-only folder")
	}
	p := smallProject(t, map[string]string{"src/a": "good\n"})
	pr, temp := p.prover(), t.TempDir()
	t.Setenv("TMPDIR", temp)
	t.Cleanup(func() { _ = os.Chmod(temp, 0o700) })
	cmd := "grep -q good src/a || { chmod a-w '" + temp + "'; exit 1; }"
	proof := p.prove(pr, Gate{Name: "g", Cmd: cmd, Inputs: []string{"src/**"}, Budget: time.Minute, Plants: []Plant{patch(breakRule)}})
	if !proof.Proven() {
		t.Errorf("proof = %+v", proof)
	}
	wantOnly(t, "left", proof.Left, " is left: ")
}

func TestProveKeepsLogsApart(t *testing.T) {
	p := smallProject(t, map[string]string{"src/a": "good\n"})
	pr := p.prover()
	pr.Setup = "pwd"
	plant := patch(breakRule)
	plant.Name = "clean"
	seen := map[string]bool{}
	for _, name := range []string{"one", "two"} {
		if proof := p.prove(pr, Gate{Name: name, Cmd: "pwd; grep -q good src/a", Versions: "pwd", Inputs: []string{"src/**"}, Budget: time.Minute, Plants: []Plant{plant}}); !proof.Proven() {
			t.Errorf("proof = %+v", proof)
		}
	}
	for _, name := range []string{"one", "two"} {
		for _, log := range []string{"setup-_clean", "_clean", "setup-clean", "plant-clean"} {
			seen[readFile(t, filepath.Join(pr.Logs, name, log+".log"))] = true
		}
	}
	// The setup and the gate print the same checkout, and there are four.
	if len(seen) != 4 {
		t.Errorf("the logs name the checkouts %v, want 4", seen)
	}
}

func TestProveTriesEveryPlant(t *testing.T) {
	p := smallProject(t, map[string]string{"src/a": "good\n"})
	missed, caught, stale := command("touch src/b"), patch(breakRule), patch("x")
	missed.Name, stale.Name = "missed", "stale"
	proof := p.prove(p.prover(), Gate{Name: "g", Cmd: "grep -q good src/a", Inputs: []string{"src/**"}, Budget: time.Minute, Plants: []Plant{missed, caught, stale}})
	if len(proof.Faults) != 2 || !strings.Contains(proof.Faults[0], `"missed"`) || !strings.Contains(proof.Faults[1], `"stale"`) {
		t.Errorf("faults = %q, want those of missed and stale", proof.Faults)
	}
}

func TestProveKey(t *testing.T) {
	p := smallProject(t, map[string]string{"src/a": "good\n"})
	version := filepath.Join(t.TempDir(), "version")
	write(t, version, "1.0\n")
	g := Gate{Name: "g", Cmd: "grep -q good src/a", Versions: "cat '" + version + "'", Inputs: []string{"src/**"}, Budget: time.Minute, Plants: []Plant{patch(breakRule)}}
	first, again := p.prove(p.prover(), g), p.prove(p.prover(), g)
	write(t, version, "1.1\n")
	if newer := p.prove(p.prover(), g); first.Key != again.Key || newer.Key == first.Key || !newer.Proven() {
		t.Errorf("keys = %s, %s and with a newer tool %s", first.Key, again.Key, newer.Key)
	}
	pr := p.prover()
	pr.Setup = "true"
	if other := p.prove(pr, g); other.Key == p.prove(p.prover(), g).Key {
		t.Error("the setup command does not change the key")
	}
	if (Proof{}).Proven() {
		t.Error("an empty proof counts as proven")
	}
}

// Each checkout gets the setup, whose files are in no plant.
func TestProveSetup(t *testing.T) {
	p := smallProject(t, map[string]string{"src/a": "good\n", ".gitignore": "deps/\n"})
	pr := p.prover()
	pr.Setup = "mkdir deps && echo installed > deps/tool"
	g := Gate{Name: "g", Cmd: "test -e deps/tool || exit 75; grep -q good src/a", Inputs: []string{"**"}, Budget: time.Minute, Plants: []Plant{patch(breakRule)}}
	if proof := p.prove(pr, g); !proof.Proven() {
		t.Errorf("proof = %+v", proof)
	}

	for setup, want := range map[string]string{
		"echo no net; exit 9": "the setup command ended with exit code 9; see " + pr.log(g, "setup-_clean"),
		"touch visible":       `["visible"] differ; if a setup command made them, let git ignore them`,
	} {
		pr.Setup = setup
		proof, err := pr.Prove(context.Background(), g, p.commit)
		if err == nil || !strings.Contains(err.Error(), want) || proof.Proven() {
			t.Errorf("setup %q: %+v, %v; want %q", setup, proof, err, want)
		}
	}
	p.wantUntouched()
}

func TestProveLeavesNothingWhenItIsStopped(t *testing.T) {
	p := smallProject(t, map[string]string{"src/a": "good\n"})
	temp := t.TempDir()
	t.Setenv("TMPDIR", temp)
	started := filepath.Join(t.TempDir(), "started")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		for ctx.Err() == nil {
			if _, err := os.Stat(started); err == nil {
				cancel()
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()
	g := Gate{Name: "g", Cmd: "touch '" + started + "'; sleep 600", Inputs: []string{"src/**"}, Budget: time.Minute, Plants: []Plant{patch(breakRule)}}
	proof, err := p.prover().Prove(ctx, g, p.commit)
	if !errors.Is(err, context.Canceled) || proof.Proven() {
		t.Errorf("proof = %+v, %v; want the error of the context", proof, err)
	}
	if left, err := os.ReadDir(temp); err != nil || len(left) != 0 {
		t.Errorf("left in the folder for temporary files: %v, %v", left, err)
	}
	p.wantUntouched()
}

// The hooks and the file monitor of the user do not run, and a gate without a plant proves nothing.
func TestProveEdges(t *testing.T) {
	p := smallProject(t, map[string]string{"src/a": "good\n"})
	ran := filepath.Join(t.TempDir(), "ran")
	hook := filepath.Join(p.dir, ".git", "hooks", "post-checkout")
	write(t, hook, "#!/bin/sh\ntouch '"+ran+"'\n")
	if err := os.Chmod(hook, 0o755); err != nil {
		t.Fatal(err)
	}
	monitored := filepath.Join(t.TempDir(), "monitored")
	monitor := filepath.Join(t.TempDir(), "monitor")
	write(t, monitor, "#!/bin/sh\npwd >> '"+monitored+"'\nexit 1\n")
	if err := os.Chmod(monitor, 0o755); err != nil {
		t.Fatal(err)
	}
	testutil.RunGit(t, p.dir, "config", "core.fsmonitor", monitor)
	testutil.RunGit(t, p.dir, "status")
	if err := os.Remove(monitored); err != nil {
		t.Fatalf("the file monitor does not work: %v", err)
	}
	g := Gate{Name: "g", Cmd: "grep -q good src/a", Inputs: []string{"src/**"}, Budget: time.Minute, Plants: []Plant{patch(breakRule), command("echo bad > src/a")}}
	g.Plants[1].Name = "q"
	if proof := p.prove(p.prover(), g); !proof.Proven() {
		t.Errorf("proof = %+v", proof)
	}
	if _, err := os.Stat(ran); err == nil {
		t.Error("the hook of the user ran")
	}
	if where, err := os.ReadFile(monitored); err == nil {
		t.Errorf("the file monitor of the user ran in\n%s", where)
	}
	g.Plants = nil
	if _, err := p.prover().Prove(context.Background(), g, p.commit); err == nil {
		t.Error("a gate without a plant was proven")
	}
	if got := testutil.RunGit(t, p.dir, "branch", "--list"); strings.Count(got, "\n") != 0 {
		t.Errorf("branches are left:\n%s", got)
	}
}
