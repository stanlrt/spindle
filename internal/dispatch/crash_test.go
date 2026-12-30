package dispatch

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/land/landtest"
	"github.com/stanlrt/spindle/internal/lifecycle"
	"github.com/stanlrt/spindle/internal/session/fake"
)

// playServe is serve in a process of its own. It ends when its standard input
// closes, which also happens when the test dies.
func playServe(s setting, o Options) int {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		_, _ = io.Copy(io.Discard, os.Stdin)
		cancel()
	}()
	o.Log = func(line string) { fmt.Fprintln(os.Stderr, line) }
	var mu sync.Mutex
	passed := map[string]int{}
	o.probe = func(point string) {
		mu.Lock()
		passed[point]++
		point = fmt.Sprintf("%s #%d", point, passed[point])
		if s.Points != "" {
			text, _ := json.Marshal(point)
			_ = appendLine(s.Points, text)
		}
		mu.Unlock()
		if point == s.Kill {
			fmt.Println("reached")
			select {}
		}
	}
	r, err := Open(ctx, s.Repo, o)
	if err == nil {
		err = r.Serve(ctx)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

// process is a serve that a test can kill.
type process struct {
	w     *world
	cmd   *exec.Cmd
	stdin io.Closer
	out   *bufio.Reader
	errs  *os.File
}

// spawn starts serve. With a point, it stops there.
func (w *world) spawn(kill string) *process {
	w.t.Helper()
	w.Kill = kill
	file := filepath.Join(filepath.Dir(w.file), fmt.Sprintf("serve-%x.json", kill))
	data, err := json.Marshal(w.setting)
	if err != nil {
		w.t.Fatal(err)
	}
	write(w.t, file, string(data))
	w.Kill = ""
	program, err := os.Executable()
	if err != nil {
		w.t.Fatal(err)
	}
	p := &process{w: w, cmd: exec.Command(program, asRole, file, "serve")}
	if p.errs, err = os.CreateTemp(filepath.Dir(w.file), "serve-*.log"); err != nil {
		w.t.Fatal(err)
	}
	p.cmd.Stderr = p.errs
	in, err := p.cmd.StdinPipe()
	if err != nil {
		w.t.Fatal(err)
	}
	out, err := p.cmd.StdoutPipe()
	if err != nil {
		w.t.Fatal(err)
	}
	if err := p.cmd.Start(); err != nil {
		w.t.Fatal(err)
	}
	p.stdin, p.out = in, bufio.NewReader(out)
	w.t.Cleanup(func() {
		p.stdin.Close()
		_ = p.cmd.Wait()
		if w.t.Failed() {
			said, _ := os.ReadFile(p.errs.Name())
			w.t.Logf("serve said:\n%s", said)
		}
		p.errs.Close()
	})
	return p
}

// reached waits until serve is at its point. It returns false when serve ended
// first.
func (p *process) reached() bool {
	line, _ := p.out.ReadString('\n')
	return line == "reached\n"
}

func (p *process) kill() {
	_ = p.cmd.Process.Kill()
	_ = p.cmd.Wait()
}

// The correction that sends the task of a story back to work.
const correction = "use tabs"

// story is the life of a task: a claim, a correction after it, a second claim,
// and a merge. It passes every effect.
func (w *world) story(id string) {
	w.t.Helper()
	w.add(plan{id: id})
	w.finishStory(id)
}

// playStory sets the session before the correction and the one after it.
func (w *world) playStory(id string, first, second fake.Script) {
	w.t.Helper()
	w.play(id, first)
	w.fake.Play(fake.Rule{Dir: w.worktree(id), Prompt: correction, Scripts: []fake.Script{second}})
}

// finishStory is the part after the task was added.
func (w *world) finishStory(id string) {
	w.t.Helper()
	w.openPull(id)
	w.reply(id, lifecycle.Reply{Text: correction})
	w.when(id, "has done the correction", func(r lifecycle.Record) bool {
		return r.State == lifecycle.MergeReady && r.Candidate != nil && r.Candidate.Ref != "" && len(r.Undelivered()) == 0
	})
	w.merge(id)
	w.gone(id)
}

func (w *world) turns(id string) (first, second fake.Script) {
	turn := func(n string) fake.Script {
		return w.script([]fake.Step{fake.Commit(id+n+".txt", "work\n")}, w.finish("part "+n))
	}
	return turn("1"), turn("2")
}

// checkStory reads the histories after a story: nothing may have gone wrong at
// any moment, not only at its end.
func (w *world) checkStory(id string) {
	w.t.Helper()
	w.git("fetch", "-q")
	for _, n := range []string{"1", "2"} {
		if out, err := exec.Command("git", "-C", w.Repo, "cat-file", "-e", "origin/main:"+id+n+".txt").CombinedOutput(); err != nil {
			w.t.Errorf("the commit of session %s is lost: %s", n, out)
		}
	}
	w.checkSessions(id)
	w.checkClaims(id)
	if !slices.ContainsFunc(w.runs(id), func(r fake.Run) bool { return strings.Contains(strings.Join(r.Texts, "\n"), correction) }) {
		w.t.Error("no session got the correction")
	}
	merged := 0
	for i, p := range w.pulls(id) {
		if p.State == landtest.Merged {
			merged++
		} else if p.State == landtest.Open {
			w.t.Errorf("pull request %d is still open", i+1)
		}
	}
	if merged != 1 {
		w.t.Errorf("%d pull requests were merged", merged)
	}
}

// checkSessions looks for two sessions that worked in the worktree at once.
func (w *world) checkSessions(id string) {
	w.t.Helper()
	runs := w.runs(id)
	for i, r := range runs {
		if i > 0 && (runs[i-1].Ended.IsZero() || runs[i-1].Ended.After(r.Started)) {
			w.t.Errorf("session %s started at %s, but %s ended at %s", r.Ref.ID, r.Started, runs[i-1].Ref.ID, runs[i-1].Ended)
		}
	}
}

// checkClaims compares the claims that sessions made with those in the log.
func (w *world) checkClaims(id string) {
	w.t.Helper()
	proven := map[string]string{} // the session of each nonce
	taken := map[string]bool{}    // by the id of the claim
	for _, e := range w.log(id) {
		var with struct {
			Nonce, Session string
			Claim          lifecycle.Claim
		}
		_ = json.Unmarshal(e.With, &with)
		switch {
		case e.Change == "proof" && e.Dropped == "":
			proven[with.Nonce] = with.Session
		case with.Claim.ID != "" && e.Row != "":
			taken[with.Claim.ID] = true
			if proven[with.Claim.Nonce] != with.Claim.Session {
				w.t.Errorf("the claim %+v counted, but its attempt belongs to the session %q", with.Claim, proven[with.Claim.Nonce])
			}
		}
	}
	data, err := os.ReadFile(w.Claims)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		w.t.Fatal(err)
	}
	last := map[string]claim{} // a claim replaces the earlier one of its attempt
	for line := range strings.Lines(string(data)) {
		var c claim
		if err := json.Unmarshal([]byte(line), &c); err != nil {
			w.t.Fatal(err)
		}
		last[c.Nonce] = c
	}
	for _, c := range last {
		if s, ours := proven[c.Nonce]; ours && s == c.Session && !taken[c.ID] {
			w.t.Errorf("the claim %+v was valid and never counted", c.Claim)
		}
	}
}

// TestServeIsKilledAroundEachEffect runs the story once without a crash and
// notes each point around a call that leaves the store. Then it runs once more
// for each point, kills serve there and starts another one.
func TestServeIsKilledAroundEachEffect(t *testing.T) {
	t.Parallel()
	var points []string
	t.Run("nowhere", func(t *testing.T) {
		w := crashWorld(t)
		w.Points = filepath.Join(filepath.Dir(w.file), "points")
		w.spawn("")
		first, second := w.turns("a")
		w.playStory("a", first, second)
		w.story("a")
		w.checkStory("a")
		for line := range strings.Lines(string(must(os.ReadFile(w.Points)))) {
			var p string
			if err := json.Unmarshal([]byte(line), &p); err != nil {
				t.Fatal(err)
			}
			points = append(points, p)
		}
	})
	for _, e := range []lifecycle.EffectKind{lifecycle.Launch, lifecycle.Stop, lifecycle.CheckGates, lifecycle.Publish, lifecycle.Withdraw, lifecycle.Cleanup} {
		if !slices.ContainsFunc(points, func(p string) bool { return strings.Contains(p, " "+string(e)+": ") }) {
			t.Errorf("the story has no effect %q", e)
		}
	}
	for _, p := range points {
		t.Run(p, func(t *testing.T) {
			t.Parallel()
			w := crashWorld(t)
			first, second := w.turns("a")
			w.playStory("a", first, second)
			killAt(w, p)
			w.story("a")
			w.checkStory("a")
		})
	}
}

func crashWorld(t *testing.T) *world {
	return newWorld(t, controlFile, "setup = \"echo ready > .spindle/ready\"\n"+control)
}

// killAt starts serve, kills it at the point and starts another one. The test
// fails when serve does not get there.
func killAt(w *world, point string) {
	w.t.Helper()
	p := w.spawn(point)
	next := make(chan struct{})
	go func() {
		defer close(next)
		if p.reached() {
			p.kill()
			w.spawn("")
		} else {
			w.t.Errorf("serve never got to %q", point)
		}
	}()
	w.t.Cleanup(func() {
		p.stdin.Close()
		<-next
	})
}

// The harness misbehaves, and serve is killed at the worst moment for that.
func TestAHarnessMisbehavesAroundACrash(t *testing.T) {
	t.Parallel()
	const started = "after launch: start the session"
	hidden := func(w *world) fake.Script {
		return fake.Script{Steps: []fake.Step{fake.HangForever()}, ListAfter: w.Limits.Gap / 2}
	}
	for _, tc := range []struct {
		name  string
		point string
		// bend changes the sessions before the correction, or those after it.
		bend func(w *world, first, second *[]fake.Script)
	}{
		// The next serve must find the hidden session before it starts another.
		{"a session is listed late", started + " #1", func(w *world, first, _ *[]fake.Script) {
			*first = slices.Insert(*first, 0, hidden(w))
		}},
		{"a resume starts a copy that is listed late", started + " #2", func(w *world, _, second *[]fake.Script) {
			*second = slices.Insert(*second, 0, hidden(w))
			(*second)[0].Copy, (*second)[1].Copy = true, true
		}},
		{"a session claims before it is listed", started + " #1", func(w *world, first, _ *[]fake.Script) {
			w.Limits.Gap = time.Second
			w.save()
			(*first)[0].ListAfter = 10 * w.Limits.Gap
		}},
		{"a session claims and ends while serve is down", started + " #1", func(_ *world, first, _ *[]fake.Script) {
			(*first)[0].Steps = append((*first)[0].Steps, fake.End())
		}},
		{"a session claims after its end was reported", "after stop: stop the session #1", func(w *world, first, _ *[]fake.Script) {
			(*first)[0].Linger = []fake.Step{fake.Exec(w.spindle("task", "finish", "--report", reportFile)...)}
		}},
		{"polls fail", started + " #1", func(w *world, _, _ *[]fake.Script) { w.fake.FailPolls(4) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := crashWorld(t)
			turn1, turn2 := w.turns("a")
			first, second := []fake.Script{turn1}, []fake.Script{turn2}
			tc.bend(w, &first, &second)
			w.play("a", first...)
			w.fake.Play(fake.Rule{Dir: w.worktree("a"), Prompt: correction, Scripts: second})
			killAt(w, tc.point)
			w.story("a")
			w.checkStory("a")
		})
	}
}

// serve is killed while the harness does not answer a start. The session came up
// all the same, and its hook proof is enough to go on with it.
func TestServeIsKilledWhileAStartHangs(t *testing.T) {
	t.Parallel()
	w := crashWorld(t)
	_, second := w.turns("a")
	first := w.held(commit("a1.txt"), w.finish("part 1"))
	first.Hang = fake.HangAfter
	w.playStory("a", first, second)
	w.add(plan{id: "a"})
	p := w.spawn("")
	w.until("the hook wrote its proof", func() bool { return exists(inWorkspace(w.worktree("a"), seenFile)) })
	p.kill()
	w.spawn("")
	w.reaches("a", lifecycle.Building) // the session goes on before it claims
	w.release("a")
	w.finishStory("a")
	w.checkStory("a")
	if n := len(w.runs("a")); n != 2 {
		t.Errorf("%d sessions, want one for each part", n)
	}
}

// serve is killed before it could note its pull request, and the user merges that
// one. The next serve must not publish the work again.
func TestTheUserMergesWhileServeIsDown(t *testing.T) {
	t.Parallel()
	w := crashWorld(t)
	w.play("a", w.builds("a"))
	w.add(plan{id: "a"})
	p := w.spawn("after publish: publish the candidate #1")
	if !p.reached() {
		t.Fatal("serve published nothing")
	}
	p.kill()
	if err := w.Server.Merge(w.pulls("a")[0].URL); err != nil {
		t.Fatal(err)
	}
	w.spawn("")
	w.gone("a")
	if pulls := w.pulls("a"); len(pulls) != 1 {
		t.Errorf("pull requests %+v", pulls)
	}
}

// A person cancels the task while its session starts, and serve is killed.
func TestATaskIsClosedDuringAStart(t *testing.T) {
	t.Parallel()
	w := crashWorld(t)
	w.play("a", fake.Script{Steps: []fake.Step{fake.HangForever()}, Hang: fake.HangAfter, ListAfter: w.Limits.Gap / 2})
	w.add(plan{id: "a"})
	p := w.spawn("")
	w.until("the session is there", func() bool { return len(w.runs("a")) == 1 })
	p.kill()
	if _, err := w.open().Cancel(context.Background(), "a"); err != nil {
		t.Fatal(err)
	}
	w.spawn("")
	w.gone("a")
	if runs := w.runs("a"); len(runs) != 1 || runs[0].Ended.IsZero() {
		t.Errorf("runs %+v", runs)
	}
}

// Every launch is refused, with a crash in between. The task names its blocker.
func TestAHarnessRefusesEveryLaunch(t *testing.T) {
	t.Parallel()
	w := crashWorld(t)
	first, second := w.turns("a")
	w.play("a", fake.Script{Refuse: "no more memory"})
	w.add(plan{id: "a"})
	killAt(w, "after launch: start the session #1")
	if r := w.reaches("a", lifecycle.Blocked); !strings.Contains(r.Reason, "no more memory") {
		t.Errorf("reason %q", r.Reason)
	}
	w.playStory("a", first, second)
	w.reply("a", lifecycle.Reply{})
	w.finishStory("a")
	w.checkStory("a")
}

// A command that prepares the worktree survives the serve that started it. The
// next serve ends it before it goes on.
func TestServeIsKilledWhileACommandRuns(t *testing.T) {
	t.Parallel()
	// The command notes that it runs, and waits. Only the first one waits.
	command := func(w *world) string {
		dir := filepath.Dir(w.file)
		return fmt.Sprintf(`if [ -e %[1]s/pid ] && kill -0 $(cat %[1]s/pid) 2>/dev/null; then touch %[1]s/two-at-once; fi; `+
			`if [ ! -e %[1]s/pid ]; then echo $$ > %[1]s/pid.new; mv %[1]s/pid.new %[1]s/pid; while :; do sleep 0.05; done; fi`, dir)
	}
	for name, prepare := range map[string]func(w *world){
		"the setup": func(w *world) {
			w.push(controlFile, "setup = '''"+command(w)+"'''\n"+control)
		},
		"the creation of the worktree": func(w *world) {
			w.push(".gitattributes", "slow.txt filter=slow\n", "slow.txt", "x\n")
			w.git("config", "filter.slow.smudge", command(w)+"; cat")
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			prepare(w)
			first, second := w.turns("a")
			w.playStory("a", first, second)
			w.add(plan{id: "a"})
			p := w.spawn("")
			pid := filepath.Join(filepath.Dir(w.file), "pid")
			w.until("the command runs", func() bool { return exists(pid) })
			p.kill()
			w.spawn("")
			w.finishStory("a")
			w.checkStory("a")
			if exists(filepath.Join(filepath.Dir(pid), "two-at-once")) {
				t.Error("the command ran twice at once")
			}
		})
	}
}

// serve dies during every start, and no session ever shows a hook proof. The
// number of sessions has a limit, and the task tells the user.
func TestServeDiesDuringEveryStart(t *testing.T) {
	t.Parallel()
	w := crashWorld(t)
	w.play("a", fake.Script{Steps: []fake.Step{fake.HangForever()}})
	w.add(plan{id: "a"})
	most := 1 + w.Limits.Interruptions
	for n := 1; ; n++ {
		p := w.spawn("after launch: start the session #1")
		reached := make(chan bool, 1)
		go func() { reached <- p.reached() }()
		over := false
		w.until("serve starts a session or gives up", func() bool {
			select {
			case <-reached:
				return true
			default:
				over = w.record("a").State == lifecycle.Blocked
				return over
			}
		})
		if over {
			break
		}
		p.kill()
		if n > most {
			t.Fatalf("serve starts a session for the %dth time", n+1)
		}
	}
	r := w.when("a", "has stopped its last session", func(r lifecycle.Record) bool { return len(r.Effects) == 0 })
	if !strings.Contains(r.Reason, "ended again and again") {
		t.Errorf("reason %q", r.Reason)
	}
	if n := len(w.runs("a")); n != most {
		t.Errorf("%d sessions, want %d", n, most)
	}
	if h := w.harness(); len(h.Failures) > 0 {
		t.Errorf("the harness is blamed: %+v", h)
	}
	w.checkSessions("a")
}
