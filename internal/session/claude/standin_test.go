//go:build unix

package claude

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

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
	// ownerPIDEnv names the test runner PID so stand-in daemons self-terminate
	// promptly if the test binary is killed before t.Cleanup runs.
	ownerPIDEnv = "SPINDLE_STANDIN_OWNER_PID"

	// sessionRole makes the stand-in one session.
	sessionRole = "stand-in-session"
	// serviceRole makes it the background service, which only holds outputs.
	serviceRole = "stand-in-service"
	// sessionLimit ends a session that a killed test has left.
	sessionLimit = 2 * time.Minute
)

func openExtraFDs() []int {
	for _, dir := range []string{"/proc/self/fd", "/dev/fd"} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		var fds []int
		for _, e := range entries {
			fd, err := strconv.Atoi(e.Name())
			if err == nil && fd > 2 {
				fds = append(fds, fd)
			}
		}
		return fds
	}
	fds := make([]int, 0, 1021)
	for fd := 3; fd < 1024; fd++ {
		fds = append(fds, fd)
	}
	return fds
}

// closeOnExecExtraFDs marks all open file descriptors above stderr (> 2)
// close-on-exec so child processes (stand-in-service, stand-in-session,
// wrapped scripts, background commands) never inherit external file
// descriptors such as an outer `flock` lock held by the caller of `go test`.
func closeOnExecExtraFDs() {
	for _, fd := range openExtraFDs() {
		syscall.CloseOnExec(fd)
	}
}

// closeInheritedExtraFDs closes any file descriptor above stderr (> 2) that
// lacks FD_CLOEXEC (meaning it was inherited from an external caller rather
// than opened by the Go runtime), leaving FDs that already carry FD_CLOEXEC
// (such as Go runtime FDs) untouched.
func closeInheritedExtraFDs() {
	for _, fd := range openExtraFDs() {
		flags, err := unix.FcntlInt(uintptr(fd), unix.F_GETFD, 0)
		if err != nil {
			continue
		}
		if flags&unix.FD_CLOEXEC == 0 {
			_ = syscall.Close(fd)
		}
	}
}

func configDir() string { return os.Getenv("CLAUDE_CONFIG_DIR") }

func closedFile(dir string) string { return filepath.Join(dir, "stand-in.closed") }

func pidsFile(dir string) string { return filepath.Join(dir, "stand-in.pids") }

func appendPID(dir string, pid int) {
	if dir == "" || pid <= 0 {
		return
	}
	f, err := os.OpenFile(pidsFile(dir), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return
	}
	_, _ = fmt.Fprintf(f, "%d\n", pid)
	_ = f.Close()
}

func readPIDs(dir string) []int {
	data, err := os.ReadFile(pidsFile(dir))
	if err != nil {
		return nil
	}
	var pids []int
	for _, line := range strings.Fields(string(data)) {
		if pid, err := strconv.Atoi(line); err == nil && pid > 0 {
			pids = append(pids, pid)
		}
	}
	return pids
}

func sceneAlive() bool {
	if pidStr := os.Getenv(ownerPIDEnv); pidStr != "" {
		if pid, err := strconv.Atoi(pidStr); err == nil && pid > 0 {
			if errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
				return false
			}
		}
	}
	dir := configDir()
	if dir == "" {
		return false
	}
	if _, err := os.Stat(dir); err != nil {
		return false
	}
	if _, err := os.Stat(closedFile(dir)); err == nil {
		return false
	}
	return true
}

func notifyShutdown() <-chan struct{} {
	stopCh := make(chan struct{})
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGTERM, syscall.SIGINT)
	go func() {
		<-sigCh
		close(stopCh)
		os.Exit(0)
	}()
	return stopCh
}

func daemonPause(seconds float64, stopCh <-chan struct{}) bool {
	d := time.Duration(seconds * speed() * float64(time.Second))
	if d <= 0 {
		return sceneAlive()
	}
	deadline := time.Now().Add(d)
	timer := time.NewTimer(min(d, 25*time.Millisecond))
	defer timer.Stop()
	for {
		if !sceneAlive() {
			return false
		}
		select {
		case <-stopCh:
			return false
		case <-timer.C:
		}
		rem := time.Until(deadline)
		if rem <= 0 {
			return sceneAlive()
		}
		timer.Reset(min(rem, 25*time.Millisecond))
	}
}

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
	Tracked  []int // every daemon/command PID started for this scene
	Closed   bool  // set by scene.end under the jobs lock to stop new spawns
	Calls    [][]string
	Faults   []string
}

func jobsFile() string { return filepath.Join(configDir(), "stand-in.json") }

// update changes the jobs under a lock.
func update(change func(*jobs)) error {
	return updateFile(jobsFile(), change)
}

func updateFile(file string, change func(*jobs)) error {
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
	closeInheritedExtraFDs()
	if len(args) > 0 && args[0] == sessionRole {
		stopCh := notifyShutdown()
		appendPID(configDir(), os.Getpid())
		if !sceneAlive() {
			return 0
		}
		playSession(args[1], args[2], stopCh)
		return 0
	}
	if len(args) > 0 && args[0] == serviceRole {
		stopCh := notifyShutdown()
		appendPID(configDir(), os.Getpid())
		rest(stopCh)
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
	var killed []int
	must(update(func(j *jobs) {
		e := j.entry(func(r listed) bool { return r.ID == id && r.PID != 0 })
		if known = e != nil; !known {
			return
		}
		// Only the session: its commands in the background run on.
		if err := syscall.Kill(e.Process, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
			must(err)
		}
		killed = append(killed, e.Process)
		e.Process, e.Row.PID, e.Row.Status, e.Row.WaitingFor = 0, 0, "", ""
		if e.Row.State != "done" {
			e.Row.State = "stopped"
		}
		e.Closing, _ = strconv.Atoi(os.Getenv(closingEnv))
		if !slices.ContainsFunc(j.Entries, func(e *entry) bool { return e.Row.Kind == "background" && e.Process != 0 }) {
			if j.Process != 0 {
				if err := syscall.Kill(j.Process, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
					must(err)
				}
				killed = append(killed, j.Process)
			}
			j.Service, j.Process = nil, 0
		}
	}))
	if !known {
		notObserved("stop of " + id + ", which has no process")
	}
	for _, pid := range killed {
		waitPIDGone(pid, 5*time.Second)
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
	if j.Closed || !sceneAlive() {
		return false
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
	if service = j.Service == nil; service {
		j.Service = os.Environ()
		cmd := exec.Command(os.Args[0], serviceRole)
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		must(cmd.Start())
		j.Process = cmd.Process.Pid
		j.Tracked = append(j.Tracked, cmd.Process.Pid)
		appendPID(configDir(), cmd.Process.Pid)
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
	j.Tracked = append(j.Tracked, cmd.Process.Pid)
	appendPID(configDir(), cmd.Process.Pid)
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
func playSession(id, order string, stopCh <-chan struct{}) {
	row := func(change func(*listed)) {
		must(update(func(j *jobs) {
			if j.Closed {
				os.Exit(0)
			}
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
	if !daemonPause(0.9, stopCh) {
		return
	}
	row(func(r *listed) { r.PID, r.StartedAt, r.Status = os.Getpid(), time.Now().UnixMilli(), "idle" })
	if !daemonPause(0.6, stopCh) {
		return
	}
	is("busy", "working", "")
	order = order[strings.LastIndex(order, "\n")+1:]
	switch words := strings.Fields(order); {
	case order == "work":
	case order == "answer":
		is("idle", "done", "")
	case order == "refused stop":
		is("idle", "working", "")
	case order == "ask":
		if !daemonPause(1, stopCh) {
			return
		}
		is("waiting", "blocked", "input needed")
	case order == "permission":
		if !daemonPause(0.3, stopCh) {
			return
		}
		is("waiting", "blocked", "permission prompt")
	case len(words) == 2 && words[0] == "env":
		out, err := exec.Command("env").Output()
		must(err)
		must(os.WriteFile(words[1], out, 0o600))
		is("idle", "done", "")
	case len(words) == 2 && words[0] == "leave":
		if !sceneAlive() {
			return
		}
		// The count ends it when the test cannot.
		cmd := exec.Command("sh", "-c", `i=0
			while [ ! -e "$0.go" ] && [ $i -lt 1200 ]; do
				if [ -n "$SPINDLE_STANDIN_OWNER_PID" ] && ! kill -0 "$SPINDLE_STANDIN_OWNER_PID" 2>/dev/null; then exit 0; fi
				sleep 0.05; i=$((i+1))
			done
			echo "$CLAUDE_CODE_SESSION_ID" >> "$0"`, words[1])
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		must(cmd.Start())
		appendPID(configDir(), cmd.Process.Pid)
		must(update(func(j *jobs) {
			j.Commands = append(j.Commands, cmd.Process.Pid)
			j.Tracked = append(j.Tracked, cmd.Process.Pid)
		}))
		is("busy", "done", "")
		_ = cmd.Wait()
		if !sceneAlive() {
			return
		}
		is("busy", "working", "")
		if !daemonPause(2.2, stopCh) {
			return
		}
		is("idle", "done", "")
	default:
		notObserved("the order " + order)
	}
	rest(stopCh)
}

// playTerminal is a session that a person runs.
func playTerminal() {
	stopCh := notifyShutdown()
	appendPID(configDir(), os.Getpid())
	if !sceneAlive() {
		return
	}
	must(os.Unsetenv("PWD"))
	dir, err := os.Getwd()
	must(err)
	closed := false
	must(update(func(j *jobs) {
		if j.Closed {
			closed = true
			return
		}
		j.Entries = append(j.Entries, &entry{Process: os.Getpid(), Row: listed{
			PID: os.Getpid(), Dir: dir, Kind: "interactive", StartedAt: time.Now().UnixMilli(),
			SessionID: "11111111-2222-4333-8444-555555555555", Status: "idle",
		}})
		j.Tracked = append(j.Tracked, os.Getpid())
	}))
	if closed {
		return
	}
	rest(stopCh)
}

// rest waits to be killed, but outlives neither its test nor its limit.
func rest(stopCh <-chan struct{}) {
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	deadline := time.Now().Add(sessionLimit)
	for time.Now().Before(deadline) {
		if !sceneAlive() {
			return
		}
		select {
		case <-stopCh:
			return
		case <-ticker.C:
		}
	}
}

// scene is a stand-in with a trusted repository.
type scene struct {
	t       *testing.T
	config  string
	program string
	root    string // the main checkout
	dir     string // a linked worktree of it
	harness *harness
}

func (s *scene) jobsFile() string { return filepath.Join(s.config, "stand-in.json") }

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
	t.Setenv(ownerPIDEnv, strconv.Itoa(os.Getpid()))
	// With go test -cover the stand-in would else warn on its standard error.
	t.Setenv("GOCOVERDIR", t.TempDir())
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	s := &scene{t: t, config: config, program: filepath.Join(config, "claude")}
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
		err = os.WriteFile(filepath.Join(s.config, ".claude.json"), data, 0o600)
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
	for _, name := range []string{"PATH", "HOME", "CLAUDE_CONFIG_DIR", "GOCOVERDIR", speedEnv, ownerPIDEnv} {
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
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	appendPID(s.config, cmd.Process.Pid)
	t.Cleanup(func() {
		pid := cmd.Process.Pid
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()
		_ = syscall.Kill(-pid, syscall.SIGTERM)
		select {
		case <-done:
		case <-time.After(500 * time.Millisecond):
			_ = syscall.Kill(-pid, syscall.SIGKILL)
			<-done
		}
	})
}

func (s *scene) jobs() jobs {
	s.t.Helper()
	var now jobs
	if err := updateFile(s.jobsFile(), func(j *jobs) { now = *j }); err != nil {
		s.t.Fatal(err)
	}
	return now
}

func pidAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	return !errors.Is(syscall.Kill(pid, 0), syscall.ESRCH)
}

func pgidAlive(pid, ourPGID int) bool {
	return pid > 0 && pid != ourPGID && !errors.Is(syscall.Kill(-pid, 0), syscall.ESRCH)
}

func pidOrGroupAlive(pid, ourPGID int) bool {
	return pidAlive(pid) || pgidAlive(pid, ourPGID)
}

func waitPIDGone(pid int, limit time.Duration) {
	for end := time.Now().Add(limit); pidAlive(pid); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			return
		}
	}
}

// isSceneProcess checks whether a still-running PID belongs to this scene
// before signaling historical ledger entries, avoiding any risk of signaling a
// recycled OS PID.
func isSceneProcess(pid int, config, program string) bool {
	if _, err := os.Stat("/proc/self"); err != nil {
		// Non-procfs Unix fallback: only signal if pid is its own process group.
		pgid, err := syscall.Getpgid(pid)
		return err == nil && pgid == pid
	}
	for _, name := range []string{"cmdline", "environ"} {
		data, err := os.ReadFile(fmt.Sprintf("/proc/%d/%s", pid, name))
		if err != nil {
			continue
		}
		text := string(data)
		if (config != "" && strings.Contains(text, config)) || (program != "" && strings.Contains(text, program)) {
			return true
		}
	}
	return false
}

func signalProcessOrGroup(pid, selfPID, ourPGID int, sig syscall.Signal) {
	if pid <= 0 || pid == selfPID {
		return
	}
	if pid != ourPGID {
		_ = syscall.Kill(-pid, sig)
	}
	_ = syscall.Kill(pid, sig)
}

type cleanupTarget struct {
	pid       int
	groupOnly bool // true when leader pid already exited but process group -pid is still alive
}

func (ct cleanupTarget) alive(ourPGID int) bool {
	if ct.groupOnly {
		return pgidAlive(ct.pid, ourPGID)
	}
	return pidOrGroupAlive(ct.pid, ourPGID)
}

func (ct cleanupTarget) signal(selfPID, ourPGID int, sig syscall.Signal) {
	if ct.pid <= 0 || ct.pid == selfPID {
		return
	}
	if ct.groupOnly {
		if ct.pid != ourPGID {
			_ = syscall.Kill(-ct.pid, sig)
		}
		return
	}
	signalProcessOrGroup(ct.pid, selfPID, ourPGID, sig)
}

func terminateProcesses(targets []cleanupTarget, grace, hard time.Duration) error {
	selfPID := os.Getpid()
	ourPGID, _ := syscall.Getpgid(0)

	var remaining []cleanupTarget
	seen := map[int]bool{}
	for _, ct := range targets {
		if ct.pid <= 0 || ct.pid == selfPID || seen[ct.pid] {
			continue
		}
		seen[ct.pid] = true
		if ct.alive(ourPGID) {
			remaining = append(remaining, ct)
		}
	}
	if len(remaining) == 0 {
		return nil
	}

	for _, ct := range remaining {
		ct.signal(selfPID, ourPGID, syscall.SIGTERM)
	}
	waitUntil := func(limit time.Duration) {
		for end := time.Now().Add(limit); len(remaining) > 0; time.Sleep(5 * time.Millisecond) {
			remaining = slices.DeleteFunc(remaining, func(ct cleanupTarget) bool {
				return !ct.alive(ourPGID)
			})
			if len(remaining) == 0 || time.Now().After(end) {
				return
			}
		}
	}
	waitUntil(grace)
	if len(remaining) == 0 {
		return nil
	}

	for _, ct := range remaining {
		ct.signal(selfPID, ourPGID, syscall.SIGKILL)
	}
	waitUntil(hard)
	if len(remaining) > 0 {
		left := make([]int, len(remaining))
		for i, ct := range remaining {
			left[i] = ct.pid
		}
		return fmt.Errorf("process groups still alive after SIGKILL: %v", left)
	}
	return nil
}

func (s *scene) collectCleanupPIDs(candidates []int) []cleanupTarget {
	selfPID := os.Getpid()
	ourPGID, _ := syscall.Getpgid(0)
	seen := map[int]bool{}
	var targets []cleanupTarget
	all := append(slices.Clone(candidates), readPIDs(s.config)...)
	for _, pid := range all {
		if pid <= 0 || pid == selfPID || seen[pid] {
			continue
		}
		seen[pid] = true
		if pidAlive(pid) {
			if isSceneProcess(pid, s.config, s.program) {
				targets = append(targets, cleanupTarget{pid: pid})
			}
			continue
		}
		// Leader already exited, but orphaned children may still run in process
		// group -pid. POSIX/Linux will not recycle PID pid while PGID pid has
		// live members, so signaling -pid is safe.
		if pgidAlive(pid, ourPGID) {
			targets = append(targets, cleanupTarget{pid: pid, groupOnly: true})
		}
	}
	return targets
}

// end closes the scene, stops all stand-in child processes (SIGTERM -> SIGKILL)
// and waits for exit, and reports each call that nobody has observed.
func (s *scene) end() {
	// Mark closed immediately so daemons polling sceneAlive() begin exiting
	// even if the jobs lock is contended.
	_ = os.WriteFile(closedFile(s.config), nil, 0o600)

	var j jobs
	if err := updateFile(s.jobsFile(), func(cur *jobs) {
		cur.Closed = true
		j = *cur
	}); err != nil {
		s.t.Errorf("cleanup could not lock stand-in state: %v", err)
	}
	for _, fault := range j.Faults {
		s.t.Errorf("the adapter relies on something that was not observed: %s", fault)
	}

	var candidates []int
	if j.Process > 0 {
		candidates = append(candidates, j.Process)
	}
	candidates = append(candidates, j.Commands...)
	for _, e := range j.Entries {
		if e.Process > 0 {
			candidates = append(candidates, e.Process)
		}
	}
	candidates = append(candidates, j.Tracked...)

	for pass := 0; pass < 2; pass++ {
		targets := s.collectCleanupPIDs(candidates)
		if len(targets) == 0 {
			break
		}
		if err := terminateProcesses(targets, 500*time.Millisecond, 10*time.Second); err != nil {
			s.t.Errorf("stand-in cleanup: %v", err)
		}
		candidates = nil
	}
}
