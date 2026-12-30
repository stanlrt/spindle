//go:build unix

package claude

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/atomicfile"
	"github.com/stanlrt/spindle/internal/flock"
	"github.com/stanlrt/spindle/internal/testutil"
)

// The stand-in is the test binary under the name claude. It answers the
// commands of the adapter as Claude Code 2.1.358 did in trials with real
// background sessions: the rows, the notes, the exit codes and the delays are
// copies. A call whose answer nobody has seen is a fault, which fails the
// test. So the adapter cannot come to rely on a guess, except on these, which
// the stand-in needs and no trial has shown:
//
//   - Between a resume and its process, the row stays as the stop left it.
//   - A resume reads the settings file again.
//   - The notes of a resume stand on standard output. The trials did not say.
//   - The text for an unknown option is the usual one.
//   - A command in the background has its own process group.
//   - The background service holds the outputs of the command that started it,
//     so that the adapter does not wait for their end.
//   - With closingEnv, a session needs a while to end, and refuses a resume as
//     the text of the program says. When that happens, on which output and
//     with which exit code is not known.
//
// Its sessions follow the last line of a prompt as an order:
//
//	work                  the turn goes on until the session is stopped
//	answer                the turn ends
//	env <file>            write the output of env to the file, then end the turn
//	ask                   ask the user a question
//	permission            wait for a permission
//	refused stop          end the turn after a Stop hook has refused it once
//	leave <file>          end the turn while a command runs in the background. It
//	                      waits for <file>.go and then adds a line to the file

const (
	// speedEnv makes every delay shorter by this factor. With 1 the stand-in
	// is as slow as the real one.
	speedEnv     = "SPINDLE_STANDIN_SPEED"
	defaultSpeed = 0.1
	versionEnv   = "SPINDLE_STANDIN_VERSION"
	// closingEnv is how many resumes after a stop report that the session still
	// shuts down.
	closingEnv = "SPINDLE_STANDIN_CLOSING"

	// sessionRole makes the stand-in one session.
	sessionRole = "stand-in-session"
	// serviceRole makes it the background service, which only holds outputs.
	serviceRole = "stand-in-service"
	// sessionLimit ends a session that a killed test has left.
	sessionLimit = 2 * time.Minute
)

func speed() float64 {
	if s, err := strconv.ParseFloat(os.Getenv(speedEnv), 64); err == nil {
		return s
	}
	return defaultSpeed
}

func pause(seconds float64) { time.Sleep(time.Duration(seconds * speed() * float64(time.Second))) }

// listed is a row as the session list prints it.
type listed struct {
	PID        int    `json:"pid,omitempty"`
	ID         string `json:"id,omitempty"`
	Dir        string `json:"cwd"`
	Kind       string `json:"kind"`
	StartedAt  int64  `json:"startedAt"`
	SessionID  string `json:"sessionId"`
	Name       string `json:"name,omitempty"`
	Status     string `json:"status,omitempty"`
	WaitingFor string `json:"waitingFor,omitempty"`
	State      string `json:"state,omitempty"`
}

// entry is a row with what the stand-in needs for it.
type entry struct {
	Row     listed
	Process int               // of the session, before the row shows it
	Options map[string]string // that a resume without options uses again
	Closing int               // resumes left that report the session still shuts down
}

// jobs is what the stand-in keeps in the config folder.
type jobs struct {
	// Service is the environment of the command that started the background
	// service, and nil while none runs. Every session gets it.
	Service  []string
	Process  int // of the service
	Entries  []*entry
	Commands []int // the process groups of commands in the background
	Calls    [][]string
	Faults   []string
}

func jobsFile() string { return filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), "stand-in.json") }

// update changes the jobs under a lock.
func update(change func(*jobs)) error {
	file := jobsFile()
	if _, err := os.Stat(filepath.Dir(file)); err != nil {
		return err
	}
	unlock, err := flock.Lock(file+".lock", time.Minute)
	if err != nil {
		return err
	}
	defer unlock()
	var j jobs
	if data, err := os.ReadFile(file); err == nil {
		if err := json.Unmarshal(data, &j); err != nil {
			return err
		}
	}
	change(&j)
	data, err := json.Marshal(j)
	if err != nil {
		return err
	}
	// A caller may be killed at any time.
	return atomicfile.Write(filepath.Dir(file), filepath.Base(file), data, 0o600)
}

func must(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, "stand-in:", err)
		os.Exit(70)
	}
}

// notObserved ends the stand-in and fails the test.
func notObserved(what string) {
	must(update(func(j *jobs) { j.Faults = append(j.Faults, what) }))
	must(fmt.Errorf("not observed: %s", what))
}

func (j *jobs) entry(match func(listed) bool) *entry {
	if i := slices.IndexFunc(j.Entries, func(e *entry) bool { return match(e.Row) }); i >= 0 {
		return j.Entries[i]
	}
	return nil
}

func standIn(args []string) int {
	if len(args) > 0 && args[0] == sessionRole {
		playSession(args[1], args[2])
		return 0
	}
	if len(args) > 0 && args[0] == serviceRole {
		rest()
		return 0
	}
	must(update(func(j *jobs) { j.Calls = append(j.Calls, args) }))
	switch {
	case len(args) == 0:
		playTerminal()
	case slices.Equal(args, []string{"--version"}):
		v := os.Getenv(versionEnv)
		if v == "" {
			v = "2.1.358"
		}
		fmt.Println(v + " (Claude Code)")
	case slices.Equal(args, []string{"agents", "--json", "--all"}):
		list()
	case args[0] == "stop" && len(args) == 2:
		stop(args[1])
	case slices.Contains(args, "--bg"):
		return inBackground(args)
	default:
		notObserved("claude " + strings.Join(args, " "))
	}
	return 0
}

func list() {
	rows := []listed{}
	must(update(func(j *jobs) {
		for _, e := range j.Entries {
			if e.Row.Kind != "interactive" || syscall.Kill(e.Row.PID, 0) == nil {
				rows = append(rows, e.Row)
			}
		}
	}))
	must(json.NewEncoder(os.Stdout).Encode(rows))
}

func stop(id string) {
	pause(0.3)
	known := false
	must(update(func(j *jobs) {
		e := j.entry(func(r listed) bool { return r.ID == id && r.PID != 0 })
		if known = e != nil; !known {
			return
		}
		// Only the session: its commands in the background run on.
		must(syscall.Kill(e.Process, syscall.SIGKILL))
		e.Process, e.Row.PID, e.Row.Status, e.Row.WaitingFor = 0, 0, "", ""
		if e.Row.State != "done" {
			e.Row.State = "stopped"
		}
		e.Closing, _ = strconv.Atoi(os.Getenv(closingEnv))
		if !slices.ContainsFunc(j.Entries, func(e *entry) bool { return e.Row.Kind == "background" && e.Process != 0 }) {
			must(syscall.Kill(j.Process, syscall.SIGKILL))
			j.Service, j.Process = nil, 0
		}
	}))
	if !known {
		notObserved("stop of " + id + ", which has no process")
	}
	pause(0.2)
	fmt.Println("stopped " + id)
}

// optionNames are the options with a value, in the order of the note.
var optionNames = []string{"--name", "--permission-mode", "--settings", "--model"}

// tried is how a prompt began in the trials: with a plain line of some words,
// and more lines below it.
var tried = regexp.MustCompile(`^[A-Z][a-z]+ [a-z][^\n]*\n`)

// inBackground launches or resumes a session.
func inBackground(args []string) int {
	options, resume, prompt := map[string]string{}, "", ""
	for i := 0; i < len(args); i++ {
		switch arg := args[i]; {
		case arg == "--bg":
		case (arg == "--resume" || slices.Contains(optionNames, arg)) && i+1 < len(args):
			if i++; arg == "--resume" {
				resume = args[i]
			} else {
				options[arg] = args[i]
			}
		case strings.HasPrefix(arg, "-"):
			fmt.Fprintf(os.Stderr, "error: unknown option '%s'\n", arg)
			return 1
		case prompt != "":
			notObserved("a second prompt")
		default:
			prompt = arg
		}
	}
	if prompt == "" {
		notObserved("--bg without a prompt")
	}
	if !tried.MatchString(prompt) {
		notObserved("a prompt that begins like " + prompt)
	}
	// The real one lists the path without links, and Getwd believes PWD.
	must(os.Unsetenv("PWD"))
	dir, err := os.Getwd()
	must(err)
	if resume != "" {
		return resumeSession(resume, dir, options, prompt)
	}
	if !trusts(dir) {
		fmt.Fprintf(os.Stderr, "Workspace not trusted. Run `claude` in %s once and accept the trust prompt, then retry.\n", dir)
		return 1
	}
	id, service := begin(dir, options, prompt)
	if service {
		fmt.Fprintln(os.Stderr, "Starting background service…")
	}
	pause(0.8)
	fmt.Printf("backgrounded · %s · %s\n", id, options["--name"])
	for _, line := range [][2]string{
		{"claude agents         ", "list sessions"},
		{"claude attach " + id, "open in this terminal"},
		{"claude logs " + id + "  ", "show recent output"},
		{"claude stop " + id + "  ", "stop this session"},
	} {
		fmt.Printf("  %s    %s\n", line[0], line[1])
	}
	return 0
}

// begin lists a new session and starts it.
func begin(dir string, options map[string]string, prompt string) (id string, service bool) {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	full := fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
	e := &entry{Options: options, Row: listed{
		ID: full[:8], Dir: dir, Kind: "background", StartedAt: time.Now().UnixMilli(),
		SessionID: full, Name: options["--name"], State: "working",
	}}
	must(update(func(j *jobs) {
		j.Entries = append(j.Entries, e)
		service = j.run(e, prompt)
	}))
	return e.Row.ID, service
}

// run starts the process of a session, and the service if there is none.
func (j *jobs) run(e *entry, prompt string) (service bool) {
	if service = j.Service == nil; service {
		j.Service = os.Environ()
		cmd := exec.Command(os.Args[0], serviceRole)
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		must(cmd.Start())
		j.Process = cmd.Process.Pid
	}
	var settings struct {
		Env map[string]string `json:"env"`
	}
	if file := e.Options["--settings"]; file != "" {
		if !filepath.IsAbs(file) {
			notObserved("the settings " + file)
		}
		text, err := os.ReadFile(file)
		must(err)
		must(json.Unmarshal(text, &settings))
	}
	cmd := exec.Command(os.Args[0], sessionRole, e.Row.SessionID, prompt)
	cmd.Dir, cmd.Env = e.Row.Dir, slices.Clone(j.Service)
	for name, value := range settings.Env {
		cmd.Env = append(cmd.Env, name+"="+value)
	}
	cmd.Env = append(cmd.Env, "CLAUDE_CODE_SESSION_ID="+e.Row.SessionID)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	must(cmd.Start())
	e.Process = cmd.Process.Pid
	return service
}

func resumeSession(id, dir string, options map[string]string, prompt string) int {
	var old *entry
	starting, closing := false, false
	must(update(func(j *jobs) {
		old = j.entry(func(r listed) bool { return r.SessionID == id && r.Kind == "background" })
		if old == nil {
			return
		}
		starting = old.Process != 0 && old.Row.PID == 0
		if closing = old.Process == 0 && old.Closing > 0; closing {
			old.Closing--
			return
		}
		if old.Process == 0 && len(options) == 0 {
			j.run(old, prompt)
		}
	}))
	switch {
	case old == nil:
		notObserved("resume of " + id + ", which is not listed")
	case closing:
		fmt.Fprintln(os.Stderr, "Couldn't start the session — Previous session is still shutting down — try again in a moment")
		return 1
	case starting:
		notObserved("resume of " + id + ", which is starting")
	case old.Row.PID != 0 && len(options) != 0:
		notObserved("resume of a live session with options")
	case old.Row.PID != 0:
		copy, _ := begin(dir, nil, prompt)
		fmt.Printf("note: session %s is already running in the background, so this started a copy as %s. `claude attach %s` opens the original.\n", old.Row.ID, copy, old.Row.ID)
	case len(options) != 0:
		copy, _ := begin(dir, options, prompt)
		fmt.Printf("note: background session %s keeps its own saved options, so the flags you passed started a copy as %s. Without flags, the same command continues %s itself.\n", old.Row.ID, copy, old.Row.ID)
	default:
		var saved []string
		for _, name := range optionNames {
			if old.Options[name] != "" {
				saved = append(saved, name)
			}
		}
		pause(1.1)
		fmt.Printf("note: woke session %s with its saved options (%s).\n", old.Row.ID, strings.Join(saved, ", "))
	}
	return 0
}

// trusts tells whether the main checkout of the folder has a trust record.
func trusts(dir string) bool {
	root := dir
	if out, err := exec.Command("git", "-C", dir, "rev-parse", "--path-format=absolute", "--git-common-dir").Output(); err == nil {
		root = filepath.Dir(strings.TrimSpace(string(out)))
	}
	data, err := os.ReadFile(filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), ".claude.json"))
	if err != nil {
		return false
	}
	var config struct {
		Projects map[string]map[string]any `json:"projects"`
	}
	must(json.Unmarshal(data, &config))
	return config.Projects[root]["hasTrustDialogAccepted"] == true
}

// playSession is the process of a background session.
func playSession(id, order string) {
	row := func(change func(*listed)) {
		must(update(func(j *jobs) {
			if e := j.entry(func(r listed) bool { return r.SessionID == id }); e == nil || e.Process != os.Getpid() {
				os.Exit(0) // Its launch was killed, or it has been stopped.
			} else {
				change(&e.Row)
			}
		}))
	}
	is := func(status, state, waitingFor string) {
		row(func(r *listed) { r.Status, r.State, r.WaitingFor = status, state, waitingFor })
	}
	pause(0.9)
	row(func(r *listed) { r.PID, r.StartedAt, r.Status = os.Getpid(), time.Now().UnixMilli(), "idle" })
	pause(0.6)
	is("busy", "working", "")
	order = order[strings.LastIndex(order, "\n")+1:]
	switch words := strings.Fields(order); {
	case order == "work":
	case order == "answer":
		is("idle", "done", "")
	case order == "refused stop":
		is("idle", "working", "")
	case order == "ask":
		pause(1)
		is("waiting", "blocked", "input needed")
	case order == "permission":
		pause(0.3)
		is("waiting", "blocked", "permission prompt")
	case len(words) == 2 && words[0] == "env":
		out, err := exec.Command("env").Output()
		must(err)
		must(os.WriteFile(words[1], out, 0o600))
		is("idle", "done", "")
	case len(words) == 2 && words[0] == "leave":
		// The count ends it when the test cannot.
		cmd := exec.Command("sh", "-c", `i=0
			while [ ! -e "$0.go" ] && [ $i -lt 1200 ]; do sleep 0.05; i=$((i+1)); done
			echo "$CLAUDE_CODE_SESSION_ID" >> "$0"`, words[1])
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		must(cmd.Start())
		must(update(func(j *jobs) { j.Commands = append(j.Commands, cmd.Process.Pid) }))
		is("busy", "done", "")
		_ = cmd.Wait()
		is("busy", "working", "")
		pause(2.2)
		is("idle", "done", "")
	default:
		notObserved("the order " + order)
	}
	rest()
}

// playTerminal is a session that a person runs.
func playTerminal() {
	must(os.Unsetenv("PWD"))
	dir, err := os.Getwd()
	must(err)
	must(update(func(j *jobs) {
		j.Entries = append(j.Entries, &entry{Process: os.Getpid(), Row: listed{
			PID: os.Getpid(), Dir: dir, Kind: "interactive", StartedAt: time.Now().UnixMilli(),
			SessionID: "11111111-2222-4333-8444-555555555555", Status: "idle",
		}})
	}))
	rest()
}

// rest waits to be killed, but outlives neither its test nor its limit.
func rest() {
	for end := time.Now().Add(sessionLimit); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
		if _, err := os.Stat(jobsFile()); err != nil {
			return
		}
	}
}

// scene is a stand-in with a trusted repository.
type scene struct {
	t       *testing.T
	program string
	root    string // the main checkout
	dir     string // a linked worktree of it
	harness *harness
}

// newScene also points this process to the config folder of the stand-in.
func newScene(t *testing.T) *scene {
	t.Helper()
	testutil.GitEnv(t)
	base := resolve(t.TempDir())
	config := filepath.Join(base, "config")
	if err := os.Mkdir(config, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLAUDE_CONFIG_DIR", config)
	// With go test -cover the stand-in would else warn on its standard error.
	t.Setenv("GOCOVERDIR", t.TempDir())
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	s := &scene{t: t, program: filepath.Join(config, "claude")}
	if err := os.Symlink(self, s.program); err != nil {
		t.Fatal(err)
	}
	s.root, s.dir = s.repository(filepath.Join(base, "trusted"))
	s.trust(s.root)
	s.harness = testHarness(s.program)
	t.Cleanup(s.end)
	return s
}

// testHarness is the adapter with shorter waits. A process may need longer on
// a busy machine than the speed of the stand-in says.
func testHarness(program string) *harness {
	h := newHarness(program)
	for _, d := range []*time.Duration{&h.settle, &h.stopping, &h.closing} {
		*d = time.Duration(float64(*d) * speed())
	}
	h.attach = 5 * time.Second
	h.poll = 10 * time.Millisecond
	return h
}

// repository makes one with a linked worktree.
func (s *scene) repository(base string) (root, linked string) {
	s.t.Helper()
	root, linked = filepath.Join(base, "main"), filepath.Join(base, "linked")
	if err := os.MkdirAll(root, 0o755); err != nil {
		s.t.Fatal(err)
	}
	testutil.RunGit(s.t, root, "init", "-q")
	testutil.RunGit(s.t, root, "commit", "-q", "--allow-empty", "-m", "first")
	testutil.RunGit(s.t, root, "worktree", "add", "-q", "-b", "task", linked)
	return root, linked
}

// trust writes the trust record of one folder, and no other.
func (s *scene) trust(dir string) {
	s.t.Helper()
	data, err := json.Marshal(map[string]any{"projects": map[string]any{dir: map[string]any{"hasTrustDialogAccepted": true}}})
	if err == nil {
		err = os.WriteFile(filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), ".claude.json"), data, 0o600)
	}
	if err != nil {
		s.t.Fatal(err)
	}
}

// foreignService starts the background service with an environment of its own,
// as another launch may have done before. It stays because a session does.
func (s *scene) foreignService() {
	s.t.Helper()
	s.claude([]string{"FROM=another launch"}, s.root, "--bg", says("work"))
}

// says is a prompt of another caller than the adapter.
func says(order string) string { return "Another caller says this:\n" + order }

// claude runs the stand-in without the adapter and returns its two outputs.
// env comes on top of what it needs to run at all.
func (s *scene) claude(env []string, dir string, args ...string) (stdout, stderr string) {
	s.t.Helper()
	cmd := exec.Command(s.program, args...)
	cmd.Dir, cmd.Env = dir, env
	for _, name := range []string{"PATH", "HOME", "CLAUDE_CONFIG_DIR", "GOCOVERDIR", speedEnv} {
		cmd.Env = append(cmd.Env, name+"="+os.Getenv(name))
	}
	// The service may hold the outputs, so they are files.
	var files [2]*os.File
	for i := range files {
		f, err := os.CreateTemp(s.t.TempDir(), "output")
		if err != nil {
			s.t.Fatal(err)
		}
		defer f.Close()
		files[i] = f
	}
	cmd.Stdout, cmd.Stderr = files[0], files[1]
	runErr := cmd.Run()
	var texts [2]string
	for i, f := range files {
		data, err := os.ReadFile(f.Name())
		if err != nil {
			s.t.Fatal(err)
		}
		texts[i] = string(data)
	}
	if runErr != nil {
		s.t.Fatalf("claude %v: %v\n%s", args, runErr, texts)
	}
	return texts[0], texts[1]
}

// openInTerminal starts a session as a person does.
func (s *scene) openInTerminal(t *testing.T, dir string) {
	t.Helper()
	cmd := exec.Command(s.program)
	cmd.Dir = dir
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
}

func (s *scene) jobs() jobs {
	s.t.Helper()
	var now jobs
	if err := update(func(j *jobs) { now = *j }); err != nil {
		s.t.Fatal(err)
	}
	return now
}

// end kills what is left and reports each call that nobody has observed.
func (s *scene) end() {
	j := s.jobs()
	for _, fault := range j.Faults {
		s.t.Errorf("the adapter relies on something that was not observed: %s", fault)
	}
	pids := j.Commands
	if j.Process != 0 {
		pids = append(pids, j.Process)
	}
	for _, e := range j.Entries {
		if e.Process != 0 {
			pids = append(pids, e.Process)
		}
	}
	for _, pid := range pids {
		_ = syscall.Kill(-pid, syscall.SIGKILL)
		for end := time.Now().Add(10 * time.Second); !errors.Is(syscall.Kill(-pid, 0), syscall.ESRCH); time.Sleep(5 * time.Millisecond) {
			if time.Now().After(end) {
				s.t.Errorf("process group %d is left", pid)
				break
			}
		}
	}
}
