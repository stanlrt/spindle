package fake

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/stanlrt/spindle/internal/session"
)

// ready begins the line with which the harness tells its address.
const ready = "fake harness at "

// serve plays the harness until its standard input closes, which also happens
// when the process that started it dies. Then nobody else removes dir.
func serve(deadline, dir string) int {
	defer os.RemoveAll(dir)
	// The commands of a session may be this same binary in another role.
	os.Unsetenv(serveEnv)
	limit, err := time.ParseDuration(deadline)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	go func() {
		_, _ = io.Copy(io.Discard, os.Stdin)
		cancel()
	}()
	late := errors.New("the deadline has passed")
	ctx, stop := context.WithTimeoutCause(ctx, limit, late)
	defer stop()

	listener, err := net.Listen("unix", filepath.Join(dir, "s"))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	s := newServer(ctx, strings.TrimPrefix(filepath.Base(dir), dirPrefix))
	web := &http.Server{Handler: s.handler()}
	go func() { _ = web.Serve(listener) }()
	fmt.Println(ready + listener.Addr().String())

	<-ctx.Done()
	web.Close()
	s.mu.Lock() // no session starts any more
	s.closed = true
	s.mu.Unlock()
	s.work.Wait()
	if s.misuse != nil {
		fmt.Fprintln(os.Stderr, s.misuse)
		return 2
	}
	if context.Cause(ctx) == late {
		fmt.Fprintln(os.Stderr, late)
		return 3
	}
	return 0
}

// server is the state of the harness.
type server struct {
	ctx  context.Context // ends with the harness
	name string          // begins every session id, so that no two harnesses share one
	work sync.WaitGroup  // the sessions, their late writes included

	mu        sync.Mutex
	closed    bool
	rules     []*rule
	failPolls int
	sessions  map[string]*sess
	ids       int // how many ids were given out
	runs      []*Run
	misuse    error // a fault of the test that no caller could be told
}

func newServer(ctx context.Context, name string) *server {
	return &server{ctx: ctx, name: name, sessions: map[string]*sess{}}
}

type rule struct {
	Rule
	played int
}

// sess is one session. The mutex of the server guards its fields.
type sess struct {
	ref      session.Ref
	launch   session.Launch
	terminal bool // a person started it
	listed   time.Time
	session.Observation
	life *life
}

// life is the time from a start or resume to the end.
type life struct {
	ctx      context.Context // ends when the session must end
	end      context.CancelFunc
	over     chan struct{} // closed when the end is reported
	number   int           // counts the lives of all sessions
	children sync.WaitGroup
	changed  chan struct{} // tells the session to look at the fields below

	// Copies that only the session itself uses.
	ref session.Ref
	now Script

	// The mutex of the server guards the rest.
	run        *Run
	script     Script         // of the present turn
	background map[int]string // by process id
	notices    []string       // of background commands that have ended
	answer     *string        // to a question
	next       bool           // script is not played yet
}

// wake tells the session that something has changed.
func (l *life) wake() {
	select {
	case l.changed <- struct{}{}:
	default: // it has not looked yet since the last time
	}
}

// handle turns a method into an HTTP handler.
func handle[In, Out any](method func(context.Context, In) (Out, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// The body is read to its end, because only then the server notices
		// that the caller is gone.
		body, err := io.ReadAll(r.Body)
		var in In
		if err == nil {
			err = json.Unmarshal(body, &in)
		}
		var a answer
		if err == nil {
			var out Out
			if out, err = method(r.Context(), in); err == nil {
				a.Value, err = json.Marshal(out)
			}
		}
		if err != nil {
			a = answer{Err: err.Error(), InTerminal: errors.Is(err, session.ErrInTerminal)}
			errors.As(err, &a.Setup)
		}
		_ = json.NewEncoder(w).Encode(a)
	}
}

func (s *server) handler() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/preflight", handle(s.preflight))
	mux.Handle("/start", handle(s.start))
	mux.Handle("/find", handle(s.find))
	mux.Handle("/observe", handle(s.observe))
	mux.Handle("/send", handle(s.send))
	mux.Handle("/stop", handle(s.stop))
	mux.Handle("/play", handle(s.play))
	mux.Handle("/fail-polls", handle(s.setFailPolls))
	mux.Handle("/type", handle(s.typeText))
	mux.Handle("/kill", handle(s.kill))
	mux.Handle("/open", handle(s.open))
	mux.Handle("/runs", handle(s.listRuns))
	return mux
}

type none = struct{}

func (s *server) preflight(_ context.Context, dir string) (none, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r := s.match(dir, ""); r != nil {
		if reason := r.next().Preflight; reason != "" {
			return none{}, notReady(reason, dir)
		}
	}
	return none{}, nil
}

func notReady(reason, dir string) error {
	return &session.SetupError{Reason: reason, Fix: "run fake trust " + dir}
}

func (s *server) start(ctx context.Context, l session.Launch) (session.Ref, error) {
	check := func() error {
		if !filepath.IsAbs(l.Dir) {
			return fmt.Errorf("the folder %q is not absolute", l.Dir)
		}
		return nil
	}
	return s.begin(ctx, l.Dir, l.Prompt, check, func(script Script) *sess {
		x := s.add(l)
		s.live(x, script, l.Prompt, false)
		return x
	})
}

func (s *server) send(ctx context.Context, m message) (session.Ref, error) {
	var x *sess
	check := func() error {
		x = s.sessions[m.Ref.ID]
		switch {
		case x == nil:
			return fmt.Errorf("there is no session %s", m.Ref.ID)
		case x.State != session.Ended:
			return fmt.Errorf("session %s has not ended", m.Ref.ID)
		}
		return nil
	}
	return s.begin(ctx, m.Ref.Dir, m.Text, check, func(script Script) *sess {
		if script.Copy {
			x = s.add(x.launch)
		}
		s.live(x, script, m.Text, true)
		return x
	})
}

// begin does what start and send have in common. Only a call that check allows
// takes a script. check and create run under the lock.
func (s *server) begin(ctx context.Context, dir, text string, check func() error, create func(Script) *sess) (session.Ref, error) {
	script, ref, err := func() (Script, session.Ref, error) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.closed {
			return Script{}, session.Ref{}, errors.New("the harness ends")
		}
		if err := check(); err != nil {
			return Script{}, session.Ref{}, err
		}
		script, played := s.pick(dir, text)
		played()
		if script.Setup != "" || script.Refuse != "" || script.Hang == HangBefore {
			return script, session.Ref{}, nil
		}
		ref := create(script).ref
		ref.Dir = dir // a resume may spell it otherwise than the launch
		return script, ref, nil
	}()
	switch {
	case err != nil:
		return session.Ref{}, err
	case script.Setup != "":
		return session.Ref{}, notReady(script.Setup, dir)
	case script.Refuse != "":
		return session.Ref{}, errors.New(script.Refuse)
	case script.Hang != "":
		return session.Ref{}, s.never(ctx)
	}
	return ref, nil
}

// never returns when the caller is gone.
func (s *server) never(ctx context.Context) error {
	select {
	case <-ctx.Done():
	case <-s.ctx.Done():
	}
	return errors.New("the harness hung")
}

// pick returns the script for a launch or message, and a function that counts
// it as played. The caller holds the lock.
func (s *server) pick(dir, text string) (Script, func()) {
	r := s.match(dir, text)
	if r == nil {
		return Script{Steps: []Step{HangForever()}}, func() {}
	}
	return r.next(), func() { r.played++ }
}

func (s *server) match(dir, text string) *rule {
	for i := len(s.rules) - 1; i >= 0; i-- {
		r := s.rules[i]
		if (r.Dir == "" || samePath(r.Dir, dir)) && strings.Contains(text, r.Prompt) {
			return r
		}
	}
	return nil
}

func (r *rule) next() Script { return r.Scripts[min(r.played, len(r.Scripts)-1)] }

// add makes a new session. The caller holds the lock.
func (s *server) add(l session.Launch) *sess {
	x := &sess{ref: session.Ref{Harness: Name, ID: s.newID(), Dir: l.Dir}, launch: l}
	s.sessions[x.ref.ID] = x
	return x
}

func (s *server) newID() string {
	s.ids++
	return fmt.Sprintf("%s-%d", s.name, s.ids)
}

func (s *server) find(_ context.Context, dir string) ([]session.Ref, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.poll(); err != nil {
		return nil, err
	}
	var out []session.Ref
	inOrder := slices.SortedFunc(maps.Values(s.sessions), func(a, b *sess) int { return a.life.number - b.life.number })
	for _, x := range inOrder {
		if x.State != session.Ended && !x.hidden() && samePath(x.ref.Dir, dir) {
			r := x.ref
			r.Dir = dir
			out = append(out, r)
		}
	}
	return out, nil
}

func (s *server) observe(_ context.Context, refs []session.Ref) ([]seen, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.poll(); err != nil {
		return nil, err
	}
	var out []seen
	for _, r := range refs {
		o := session.Observation{State: session.Missing}
		if x := s.sessions[r.ID]; x != nil && !x.hidden() {
			o = x.Observation
		}
		out = append(out, seen{r, o})
	}
	return out, nil
}

func (s *server) poll() error {
	if s.failPolls > 0 {
		s.failPolls--
		return errors.New("the list of sessions is not available")
	}
	return nil
}

func (x *sess) hidden() bool { return time.Now().Before(x.listed) }

func (s *server) stop(ctx context.Context, r session.Ref) (none, error) {
	s.mu.Lock()
	x := s.sessions[r.ID]
	if x == nil || x.State == session.Ended {
		s.mu.Unlock()
		return none{}, nil
	}
	terminal, l, noStop := x.terminal, x.life, x.life.script.NoStop
	s.mu.Unlock()
	switch {
	case terminal:
		return none{}, session.ErrInTerminal
	case noStop:
		return none{}, s.never(ctx)
	}
	return none{}, l.finish(ctx)
}

// finish ends the life and waits until the end is reported.
func (l *life) finish(ctx context.Context) error {
	l.end()
	select {
	case <-l.over:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *server) kill(ctx context.Context, r session.Ref) (none, error) {
	s.mu.Lock()
	var l *life
	if x := s.sessions[r.ID]; x != nil {
		l = x.life // a resume replaces it
	}
	s.mu.Unlock()
	if l == nil {
		return none{}, fmt.Errorf("there is no session %s", r.ID)
	}
	return none{}, l.finish(ctx)
}

func (s *server) open(_ context.Context, dir string) (session.Ref, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return session.Ref{}, errors.New("the harness ends")
	}
	x := s.add(session.Launch{Name: "terminal", Dir: dir})
	x.terminal = true
	s.live(x, Script{}, "", false)
	return x.ref, nil
}

// typeText returns when the session no longer waits.
func (s *server) typeText(_ context.Context, m message) (none, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	x := s.sessions[m.Ref.ID]
	switch {
	case x != nil && x.life.ctx.Err() != nil:
		return none{}, fmt.Errorf("session %s has ended", m.Ref.ID)
	case x != nil && x.State == session.Idle:
		if err := s.turn(x, m.Text); err != nil {
			return none{}, err
		}
	case x != nil && x.State == session.NeedsInput:
		x.life.run.Texts = append(x.life.run.Texts, m.Text)
		x.life.answer = &m.Text
		x.Observation = session.Observation{State: session.Working}
	default:
		return none{}, fmt.Errorf("session %s does not wait for a person", m.Ref.ID)
	}
	x.life.wake()
	return none{}, nil
}

// turn gives a live session the script for its next message. The caller holds
// the lock.
func (s *server) turn(x *sess, text string) error {
	script, played := s.pick(x.ref.Dir, text)
	if script.Preflight != "" || script.Refuse != "" || script.Setup != "" || script.Hang != "" || script.ListAfter != 0 || script.Copy {
		return fmt.Errorf("the message %q to a live session gets a script for a launch or resume; give it a rule of its own", text)
	}
	played()
	l := x.life
	l.script, l.next = script, true
	l.run.Texts = append(l.run.Texts, text)
	x.Observation = session.Observation{State: session.Working}
	return nil
}

func (s *server) play(_ context.Context, r Rule) (none, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(r.Scripts) == 0 {
		return none{}, errors.New("a rule needs a script")
	}
	for _, script := range r.Scripts {
		if r.Prompt != "" && script.Preflight != "" {
			return none{}, fmt.Errorf("Preflight knows no prompt, so a rule for the prompt %q cannot refuse it", r.Prompt)
		}
		for _, step := range script.Linger {
			if step.Do == doAsk || step.Do == doChangeID {
				return none{}, fmt.Errorf("a session that has ended cannot do this: %s", step.Do)
			}
		}
	}
	s.rules = append(s.rules, &rule{Rule: r})
	return none{}, nil
}

func (s *server) setFailPolls(_ context.Context, n int) (none, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failPolls = n
	return none{}, nil
}

func (s *server) listRuns(context.Context, *none) ([]Run, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Run, len(s.runs))
	for i, r := range s.runs {
		out[i] = *r
		// Encoded after the unlock, while the session goes on.
		out[i].Texts, out[i].Log = slices.Clone(r.Texts), slices.Clone(r.Log)
	}
	return out, nil
}

// samePath compares two spellings of a folder. One of them may be gone.
func samePath(a, b string) bool { return resolve(a) == resolve(b) }

func resolve(path string) string {
	if real, err := filepath.EvalSymlinks(path); err == nil {
		return real
	}
	return filepath.Clean(path)
}
