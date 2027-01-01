package dispatch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/executor"
	"github.com/stanlrt/spindle/internal/executor/big"
	"github.com/stanlrt/spindle/internal/gate"
	"github.com/stanlrt/spindle/internal/gitx"
	"github.com/stanlrt/spindle/internal/land"
	"github.com/stanlrt/spindle/internal/land/landtest"
	"github.com/stanlrt/spindle/internal/lifecycle"
	"github.com/stanlrt/spindle/internal/session"
	"github.com/stanlrt/spindle/internal/session/fake"
	"github.com/stanlrt/spindle/internal/testutil"
	"github.com/stanlrt/spindle/internal/trunk"
)

// asRole is the first argument of a test binary that plays spindle for a test.
const asRole = "as"

func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == asRole {
		os.Exit(playRole(os.Args[2], os.Args[3:]))
	}
	// For the whole process, because the tests run in parallel.
	for name, value := range map[string]string{
		"GIT_CONFIG_GLOBAL": os.DevNull, "GIT_CONFIG_NOSYSTEM": "1",
		"GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@example.com",
		"GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@example.com",
	} {
		os.Setenv(name, value)
	}
	os.Exit(fake.Main(m.Run))
}

// setting is what the processes of one test share.
type setting struct {
	Repo    string // the main checkout
	Server  landtest.Server
	Harness string // the address of the fake
	// Clock is a file with the time by which the clock is ahead.
	Clock  string
	Limits Limits
	// Claims is a file that gets each claim that a session made.
	Claims string
	// Points is a file that gets each point that serve passes. At Kill, serve
	// stops and waits to be killed.
	Points, Kill string `json:",omitempty"`
	// EnableReview runs real end reviews (used by PR 5 tests).
	EnableReview bool `json:",omitempty"`
	// EnableDirectLand uses land.Direct backend (used by PR 5 tests).
	EnableDirectLand bool `json:",omitempty"`
	// ExtraHarnesses maps additional harness names to fake harness addresses.
	ExtraHarnesses map[string]string `json:",omitempty"`
}

func (s setting) options() Options {
	harnesses := map[string]session.Harness{fake.Name: fake.Connect(s.Harness)}
	for name, addr := range s.ExtraHarnesses {
		harnesses[name] = fake.Connect(addr)
	}
	return Options{
		Harnesses: harnesses,
		Executors: map[string]func(Profile) executor.Executor{
			"big": func(p Profile) executor.Executor { return big.Executor{Model: p.Model, Permission: p.Permission} },
		},
		Publisher: func(_ context.Context, t *trunk.Trunk) (land.Publisher, error) {
			return land.PullRequests{Trunk: t, Server: s.Server}, nil
		},
		Limits: s.Limits,
		Now: func() time.Time {
			data, _ := os.ReadFile(s.Clock)
			ahead, _ := time.ParseDuration(string(data))
			return time.Now().Add(ahead)
		},
		disableReview: !s.EnableReview,
	}
}

// playRole is spindle as the sessions of the fake harness call it, and as the
// crash test starts it. The command line of the real one comes later.
func playRole(file string, args []string) int {
	fail := func(err error) int {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	var s setting
	data, err := os.ReadFile(file)
	if err == nil {
		err = json.Unmarshal(data, &s)
	}
	if err != nil {
		return fail(err)
	}
	ctx := context.Background()
	o := s.options()
	if args[0] == "serve" {
		if s.EnableDirectLand {
			o.Backend = func(_ context.Context, t *trunk.Trunk) (land.Backend, error) {
				return land.Direct{Trunk: t}, nil
			}
		}
		return playServe(s, o)
	}
	r, err := Open(ctx, ".", o)
	if err != nil {
		return fail(err)
	}
	switch strings.Join(args[:2], " ") {
	case "task finish":
		err = r.Finish(ctx, os.Getenv, args[3])
	case "task block":
		err = r.Block(ctx, os.Getenv, args[2])
	case "task reply":
		_, err = r.Reply(ctx, args[2], lifecycle.Reply{Text: args[3]})
	case "gate run":
		tierStr := ""
		for i := 2; i < len(args); i++ {
			if args[i] == "--tier" && i+1 < len(args) {
				tierStr = args[i+1]
				i++
			}
		}
		var tier gate.Tier
		tier, err = gate.ParseTier(tierStr)
		if err == nil {
			var rep gate.TierReport
			rep, _, _, err = r.GateRun(ctx, tier)
			if err == nil && !rep.BlockingPassed() {
				err = errors.New("gate run failed")
			}
		}
	case "gate evidence":
		var req gate.EvidenceRequest
		for i := 2; i < len(args); i++ {
			switch args[i] {
			case "--capability":
				i++
				if i < len(args) {
					req.Capability = args[i]
				}
			case "--url":
				i++
				if i < len(args) {
					req.URL = args[i]
				}
			case "--console-errors":
				i++
				if i < len(args) {
					req.ConsoleErrors, err = strconv.Atoi(args[i])
				}
			case "--network-errors":
				i++
				if i < len(args) {
					req.NetworkErrors, err = strconv.Atoi(args[i])
				}
			case "--screenshot":
				i++
				if i < len(args) {
					req.Screenshots = append(req.Screenshots, args[i])
				}
			case "--note":
				i++
				if i < len(args) {
					req.Note = args[i]
				}
			}
		}
		if err == nil {
			var rec gate.EvidenceReceipt
			rec, err = r.GateEvidence(ctx, req)
			if err == nil && (rec.ConsoleErrors > 0 || rec.NetworkErrors > 0) {
				err = fmt.Errorf("console_errors=%d network_errors=%d", rec.ConsoleErrors, rec.NetworkErrors)
			}
		}
	case "hook session-start", "hook stop":
		payload, err := io.ReadAll(os.Stdin)
		if err != nil {
			return fail(err)
		}
		if args[1] == "stop" {
			refusal, err := r.Stop(ctx, payload)
			if err != nil {
				return fail(err)
			}
			if refusal != "" {
				fmt.Fprint(os.Stderr, refusal)
				return 2
			}
			return 0
		}
		text, err := r.SessionStart(ctx, payload)
		if err != nil {
			return fail(err)
		}
		fmt.Print(text)
		return 0
	default:
		err = fmt.Errorf("no role %q", args)
	}
	if err != nil {
		return fail(err)
	}
	if args[1] == "finish" || args[1] == "block" {
		data, err := os.ReadFile(inWorkspace(r.here, claimFile))
		if err == nil {
			err = appendLine(s.Claims, data)
		}
		if err != nil {
			return fail(err)
		}
	}
	return 0
}

func appendLine(path string, text []byte) error {
	var line bytes.Buffer
	if err := json.Compact(&line, text); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	line.WriteByte('\n')
	_, err = f.Write(line.Bytes())
	return errors.Join(err, f.Close())
}

// quick shortens the waits between two looks or tries. The limits after which
// something counts as failed keep their length, so that a slow machine reaches
// none. A test that wants one moves the clock.
func quick() Limits {
	l := DefaultLimits()
	l.Pass, l.Server, l.Poll = 20*time.Millisecond, 100*time.Millisecond, 30*time.Millisecond
	l.Gap, l.ClosedGap, l.Idle, l.Retry = 150*time.Millisecond, 150*time.Millisecond, 150*time.Millisecond, 100*time.Millisecond
	return l
}

// world is a repository with its remote, a harness and a pull request server.
type world struct {
	setting
	t    *testing.T
	fake *fake.Fake
	// file holds the setting for the other processes.
	file string
	mu   sync.Mutex
	logs []string
	// probe is that of the serve in this process.
	probe     func(point string)
	childStop childStopConfig
	// backend overrides Backend in openIn when non-nil.
	backend func(context.Context, *trunk.Trunk) (land.Backend, error)
	// extraHarnesses registers additional harnesses (e.g. second vendor) in openIn.
	extraHarnesses map[string]session.Harness
}

const control = "max_tasks = 2\n\n[profiles.big]\nharness = \"fake\"\n"

// testLimit ends a test that hangs. No test passes or fails by it otherwise.
const testLimit = 4 * time.Minute

func newWorld(t *testing.T, files ...string) *world {
	t.Helper()
	dir := t.TempDir()
	remote, seed, repo := filepath.Join(dir, "remote.git"), filepath.Join(dir, "seed"), filepath.Join(dir, "repo")
	testutil.RunGit(t, dir, "init", "-q", "--bare", "-b", "main", remote)
	testutil.RunGit(t, dir, "init", "-q", "-b", "main", seed)
	files = append([]string{controlFile, control, "app.txt", "one\n"}, files...)
	for i := 0; i < len(files); i += 2 {
		write(t, filepath.Join(seed, files[i]), files[i+1])
	}
	testutil.RunGit(t, seed, "add", "-A")
	testutil.RunGit(t, seed, "commit", "-q", "-m", "init")
	testutil.RunGit(t, seed, "push", "-q", remote, "main")
	testutil.RunGit(t, dir, "clone", "-q", remote, repo)
	for _, name := range []string{"pulls", "shared"} {
		if err := os.Mkdir(filepath.Join(dir, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	w := &world{t: t, fake: fake.Start(t, testLimit), file: filepath.Join(dir, "shared", "setting.json")}
	w.setting = setting{
		Repo: repo, Server: landtest.Server{Dir: filepath.Join(dir, "pulls"), Repo: remote}, Harness: w.fake.Address(),
		Clock: filepath.Join(dir, "shared", "clock"), Claims: filepath.Join(dir, "shared", "claims"), Limits: quick(),
	}
	w.save()
	t.Cleanup(func() {
		if t.Failed() {
			w.dump()
		}
	})
	return w
}

// save writes the setting for the other processes.
func (w *world) save() {
	w.t.Helper()
	data, err := json.Marshal(w.setting)
	if err != nil {
		w.t.Fatal(err)
	}
	write(w.t, w.file, string(data))
}

func write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func (w *world) dump() {
	data, _ := os.ReadFile(filepath.Join(w.Repo, ".git", "spindle", "log.jsonl"))
	for line := range strings.Lines(string(data)) {
		if len(line) > 600 {
			line = line[:600] + "..."
		}
		w.t.Log(strings.TrimSpace(line))
	}
	if upkeepData, err := os.ReadFile(filepath.Join(w.Repo, ".git", "spindle", "upkeep.json")); err == nil {
		w.t.Log("upkeep.json: " + strings.TrimSpace(string(upkeepData)))
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, line := range w.logs {
		w.t.Log("serve: " + line)
	}
}

// open is spindle in the main checkout.
func (w *world) open() *Repo { w.t.Helper(); return w.openIn(w.Repo) }

func (w *world) openIn(dir string) *Repo {
	w.t.Helper()
	o := w.options()
	if w.EnableDirectLand && w.backend == nil {
		o.Backend = func(_ context.Context, t *trunk.Trunk) (land.Backend, error) {
			return land.Direct{Trunk: t}, nil
		}
	}
	if w.backend != nil {
		o.Backend = w.backend
	}
	for name, h := range w.extraHarnesses {
		o.Harnesses[name] = h
	}
	o.probe = w.probe
	o.childStop = w.childStop
	o.Log = func(line string) {
		w.mu.Lock()
		defer w.mu.Unlock()
		w.logs = append(w.logs, line)
	}
	r, err := Open(context.Background(), dir, o)
	if err != nil {
		w.t.Fatal(err)
	}
	return r
}

// serve runs Serve in this process until the test ends or stop is called.
func (w *world) serve() (stop func()) {
	w.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	ended := make(chan error, 1)
	r := w.open()
	go func() { ended <- r.Serve(ctx) }()
	stop = sync.OnceFunc(func() {
		cancel()
		if err := <-ended; err != nil {
			w.t.Errorf("serve: %v", err)
		}
	})
	w.t.Cleanup(stop)
	return stop
}

// later moves the clock of every process.
func (w *world) later(d time.Duration) {
	w.t.Helper()
	data, _ := os.ReadFile(w.Clock)
	ahead, _ := time.ParseDuration(string(data))
	write(w.t, w.Clock+".new", (ahead + d).String())
	if err := os.Rename(w.Clock+".new", w.Clock); err != nil {
		w.t.Fatal(err)
	}
}

// until waits for something that must happen.
func (w *world) until(what string, cond func() bool) {
	w.t.Helper()
	for end := time.Now().Add(90 * time.Second); !cond(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			w.t.Fatalf("this does not happen: %s", what)
		}
	}
}

func (w *world) record(id string) lifecycle.Record {
	w.t.Helper()
	r, err := w.open().store.Record(id)
	if err != nil {
		w.t.Fatal(err)
	}
	return r
}

// reaches waits until the task is in the state, and returns its record.
func (w *world) reaches(id string, s lifecycle.State) lifecycle.Record {
	w.t.Helper()
	return w.when(id, "is "+string(s), func(r lifecycle.Record) bool { return r.State == s })
}

func (w *world) when(id, what string, cond func(lifecycle.Record) bool) (r lifecycle.Record) {
	w.t.Helper()
	store := w.open().store
	w.until(id+" "+what, func() bool {
		var err error
		r, err = store.Record(id)
		return err == nil && cond(r)
	})
	return r
}

func (w *world) git(args ...string) string {
	w.t.Helper()
	return testutil.RunGit(w.t, w.Repo, args...)
}

// fetch updates refs/remotes/origin/main to match the test server without
// failing if a running serve goroutine wins the ref lock concurrently.
func (w *world) fetch() {
	w.t.Helper()
	want := strings.TrimSpace(testutil.RunGit(w.t, w.Server.Repo, "rev-parse", "refs/heads/main"))
	deadline := time.Now().Add(5 * time.Second)
	var lastErr error
	var lastOut []byte
	for {
		if got := strings.TrimSpace(w.git("rev-parse", "refs/remotes/origin/main")); got == want {
			return
		}
		cmd := exec.Command("git", "-C", w.Repo, "fetch", "-q")
		out, err := cmd.CombinedOutput()
		if err == nil {
			return
		}
		lastErr, lastOut = err, out
		if got := strings.TrimSpace(w.git("rev-parse", "refs/remotes/origin/main")); got == want {
			return
		}
		if time.Now().After(deadline) {
			w.t.Fatalf("git fetch -q: %v\n%s", lastErr, lastOut)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// worktree is where the task is built.
func (w *world) worktree(id string) string { return filepath.Join(w.Repo+".spindle", id) }

// plan is a task to add.
type plan struct {
	id      string
	needs   []string
	touches string // its own file by default
	more    string // lines of task.toml before the conditions
	spec    string
}

// write writes the folder of the task, and returns it.
func (p plan) write(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), p.id)
	if p.touches == "" {
		p.touches = p.id + ".txt"
	}
	var needs []string
	for _, n := range p.needs {
		needs = append(needs, strconv.Quote(n))
	}
	write(t, filepath.Join(dir, "task.toml"), fmt.Sprintf("title = \"Title of %s\"\nneeds = [%s]\ntouches = [%q]\n%s\n[[accept]]\nrule = \"it works\"\ncheck = \"true\"\ndeliverable = true\n",
		p.id, strings.Join(needs, ", "), p.touches, p.more))
	if p.spec == "" {
		p.spec = "# Spec of " + p.id + "\n\n## Decisions\n\n- Keep it simple.\n"
	}
	write(t, filepath.Join(dir, "spec.md"), p.spec)
	return dir
}

// add puts tasks on trunk.
func (w *world) add(plans ...plan) {
	w.t.Helper()
	q := AddRequest{SkipCheckVerify: true}
	for _, p := range plans {
		q.Dirs = append(q.Dirs, p.write(w.t))
	}
	if _, err := w.open().Add(context.Background(), q); err != nil {
		w.t.Fatal(err)
	}
}

// addSerial puts an intentionally serialized batch of tasks on trunk with AllowSerial.
func (w *world) addSerial(plans ...plan) {
	w.t.Helper()
	q := AddRequest{AllowSerial: true, SkipCheckVerify: true}
	for _, p := range plans {
		q.Dirs = append(q.Dirs, p.write(w.t))
	}
	if _, err := w.open().Add(context.Background(), q); err != nil {
		w.t.Fatal(err)
	}
}

func (w *world) reply(id string, reply lifecycle.Reply) {
	w.t.Helper()
	if _, err := w.open().Reply(context.Background(), id, reply); err != nil {
		w.t.Fatal(err)
	}
}

// spindle is the command line of a session that runs spindle.
func (w *world) spindle(args ...string) []string {
	program, err := os.Executable()
	if err != nil {
		w.t.Fatal(err)
	}
	return append([]string{program, asRole, w.file}, args...)
}

// The steps of sessions.

func (w *world) hookStart() fake.Step {
	return fake.Hook(session.HookStart, w.spindle("hook", "session-start")...)
}

func (w *world) hookStop() fake.Step {
	return fake.Hook(session.HookStop, w.spindle("hook", "stop")...)
}

const reportFile = ".spindle/report.toml"

func report(interfaceText string) string {
	return fmt.Sprintf("summary = \"does it\"\ninterface = %q\nnot_done = \"None\"\n\n[[evidence]]\nrule = \"it works\"\nproof = \"ran it\"\n", interfaceText)
}

// finish are the steps that claim the end.
func (w *world) finish(interfaceText string) []fake.Step {
	return []fake.Step{
		fake.Write(reportFile, report(interfaceText)),
		fake.Claim(w.spindle("task", "finish", "--report", reportFile)...),
		w.hookStop(),
	}
}

func (w *world) block(question string) []fake.Step {
	return []fake.Step{fake.Claim(w.spindle("task", "block", question)...), w.hookStop()}
}

// script is a turn that begins with the hook proof.
func (w *world) script(steps ...[]fake.Step) fake.Script {
	return fake.Script{Steps: append([]fake.Step{w.hookStart()}, slices.Concat(steps...)...)}
}

// builds is a session that writes one file and claims the end.
func (w *world) builds(id string) fake.Script {
	return w.script([]fake.Step{fake.Commit(id+".txt", "work on "+id+"\n")}, w.finish("the file "+id+".txt"))
}

// play sets the turns of the sessions of a task.
func (w *world) play(id string, scripts ...fake.Script) {
	w.t.Helper()
	w.fake.Play(fake.Rule{Dir: w.worktree(id), Scripts: scripts})
}

// runs returns the sessions of a task, in the order of their start.
func (w *world) runs(id string) []fake.Run {
	w.t.Helper()
	var out []fake.Run
	for _, r := range w.fake.Runs() {
		if samePath(r.Ref.Dir, w.worktree(id)) {
			out = append(out, r)
		}
	}
	return out
}

// pulls returns the pull requests of a task, the oldest first.
func (w *world) pulls(id string) []landtest.Pull {
	w.t.Helper()
	all, err := w.Server.Pulls()
	if err != nil {
		w.t.Fatal(err)
	}
	return slices.DeleteFunc(all, func(p landtest.Pull) bool { return p.Branch != trunk.CandidateBranch(id) })
}

// openPull waits for the pull request of the task.
func (w *world) openPull(id string) landtest.Pull {
	w.t.Helper()
	r := w.when(id, "has a pull request", func(r lifecycle.Record) bool {
		return r.State == lifecycle.MergeReady && r.Candidate != nil && r.Candidate.Ref != ""
	})
	for _, p := range w.pulls(id) {
		if p.URL == r.Candidate.Ref {
			return p
		}
	}
	w.t.Fatalf("no pull request %s", r.Candidate.Ref)
	return landtest.Pull{}
}

// merge is the user who merges the pull request of the task.
func (w *world) merge(id string) {
	w.t.Helper()
	if err := w.Server.Merge(w.openPull(id).URL); err != nil {
		w.t.Fatal(err)
	}
}

// gone waits until nothing of the task is left but its closing line.
func (w *world) gone(id string) {
	w.t.Helper()
	w.until(id+" is cleaned up", func() bool {
		_, err := os.Stat(filepath.Join(w.Repo, ".git", "spindle", "tasks", id+".json"))
		return errors.Is(err, os.ErrNotExist)
	})
	if exists(w.worktree(id)) {
		w.t.Errorf("the worktree of %s is left", id)
	}
	if out, err := exec.Command("git", "-C", w.Repo, "rev-parse", "--verify", "--quiet", trunk.BuilderBranch(id)).Output(); err == nil {
		w.t.Errorf("the branch of %s is left at %s", id, out)
	}
}

// entry is a line of the log.
type entry struct {
	Task    string          `json:"task"`
	Change  string          `json:"change"`
	With    json.RawMessage `json:"with"`
	From    lifecycle.State `json:"from"`
	To      lifecycle.State `json:"to"`
	Attempt int             `json:"attempt"`
	Row     string          `json:"row"`
	Dropped string          `json:"dropped"`
}

func (w *world) log(id string) []entry {
	w.t.Helper()
	data, err := os.ReadFile(filepath.Join(w.Repo, ".git", "spindle", "log.jsonl"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		w.t.Fatal(err)
	}
	var out []entry
	for line := range bytes.Lines(data) {
		var e entry
		if err := json.Unmarshal(line, &e); err == nil && e.Task == id {
			out = append(out, e)
		}
	}
	return out
}

// rows lists the rows that fired for a task.
func (w *world) rows(id string) []string {
	w.t.Helper()
	var out []string
	for _, e := range w.log(id) {
		if e.Row != "" {
			out = append(out, e.Row)
		}
	}
	return out
}

// push is a commit of somebody else on trunk. It retries on concurrent trunk
// pushes (such as background upkeep commits) by fetching, resetting onto
// origin/main, re-applying files, and pushing again.
func (w *world) push(files ...string) {
	w.t.Helper()
	dir := filepath.Join(w.t.TempDir(), "other")
	testutil.RunGit(w.t, w.Repo, "clone", "-q", w.Server.Repo, dir)
	var lastErr error
	var lastOut []byte
	for attempt := range 8 {
		if attempt > 0 {
			time.Sleep(25 * time.Millisecond)
			testutil.RunGit(w.t, dir, "fetch", "-q", "origin", "main")
			testutil.RunGit(w.t, dir, "reset", "-q", "--hard", "origin/main")
			testutil.RunGit(w.t, dir, "clean", "-fdq")
		}
		for i := 0; i < len(files); i += 2 {
			write(w.t, filepath.Join(dir, files[i]), files[i+1])
		}
		testutil.RunGit(w.t, dir, "add", "-A")
		testutil.RunGit(w.t, dir, "commit", "-q", "-m", "by somebody else")
		cmd := exec.Command("git", "-C", dir, "push", "-q", "origin", "HEAD:main")
		cmd.Env = append(gitx.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1")
		out, err := cmd.CombinedOutput()
		if err == nil {
			return
		}
		lastErr, lastOut = err, out
	}
	w.t.Fatalf("git push -q origin HEAD:main after retries: %v\n%s", lastErr, lastOut)
}

func commit(name string) []fake.Step { return []fake.Step{fake.Commit(name, "work\n")} }

func (w *world) harness() lifecycle.Harness {
	w.t.Helper()
	hs, err := w.open().store.Harnesses()
	if err != nil {
		w.t.Fatal(err)
	}
	return hs[fake.Name]
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// held is a session that shows its hook proof, waits until the test lets it go,
// and does the steps then.
func (w *world) held(steps ...[]fake.Step) fake.Script {
	return w.script(append([][]fake.Step{{fake.Await(".spindle/go")}}, steps...)...)
}

func (w *world) release(id string) {
	w.t.Helper()
	write(w.t, inWorkspace(w.worktree(id), "go"), "")
}
