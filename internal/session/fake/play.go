package fake

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/stanlrt/spindle/internal/session"
)

// retry is the wait between two looks at a file or two claims.
const retry = 10 * time.Millisecond

// live begins a life of the session. The caller holds the lock.
func (s *server) live(x *sess, script Script, text string, resumed bool) {
	ctx, end := context.WithCancel(s.ctx)
	l := &life{
		ctx: ctx, end: end, over: make(chan struct{}), number: len(s.runs), changed: make(chan struct{}, 1),
		ref: x.ref, script: script, background: map[int]string{},
		run: &Run{Ref: x.ref, Launch: x.launch, Resumed: resumed, Texts: []string{text}, Started: time.Now()},
	}
	x.life, x.listed = l, time.Now().Add(script.ListAfter)
	x.Observation = session.Observation{State: session.Working}
	s.runs = append(s.runs, l.run)
	s.work.Add(1)
	go func() {
		defer s.work.Done()
		s.turns(x, l)
	}()
}

// turns plays scripts until the session ends.
func (s *server) turns(x *sess, l *life) {
	for s.steps(x, l) && s.rest(x, l) {
	}
	l.end()
	l.children.Wait()
	s.mu.Lock()
	x.Observation = session.Observation{State: session.Ended}
	l.run.Ended = time.Now()
	l.now = l.script // a turn that never began counts too
	s.mu.Unlock()
	close(l.over)
	for _, step := range l.now.Linger {
		_, _ = s.do(s.ctx, x, l, step)
	}
	l.children.Wait() // those that Linger started
}

// steps does the steps of a turn and tells whether the session goes on.
func (s *server) steps(x *sess, l *life) bool {
	s.mu.Lock()
	l.now = l.script
	s.mu.Unlock()
	for _, step := range l.now.Steps {
		if l.ctx.Err() != nil || step.Do == doEnd {
			return false
		}
		out, err := s.do(l.ctx, x, l, step)
		var exit *exec.ExitError
		if l.now.HeedStop && step.Do == doHook && step.Text == session.HookStop && errors.As(err, &exit) && exit.ExitCode() == 2 {
			s.mu.Lock()
			s.tell(x, out)
			s.mu.Unlock()
			break
		}
	}
	return l.ctx.Err() == nil
}

// tell begins a turn that no caller asked for. The caller holds the lock.
func (s *server) tell(x *sess, text string) {
	if err := s.turn(x, text); err != nil {
		s.misuse = err
		x.life.end()
	}
}

// rest ends a turn, unless the next one has begun, and waits for the next one.
// It returns false when the session must end.
func (s *server) rest(x *sess, l *life) bool {
	for l.ctx.Err() == nil {
		s.mu.Lock()
		if !l.next && len(l.notices) > 0 {
			s.tell(x, l.notices[0])
			l.notices = l.notices[1:]
		}
		if l.next {
			l.next = false
			s.mu.Unlock()
			return true
		}
		x.Observation = session.Observation{State: session.Idle}
		if l.script.Busy && len(l.background) > 0 {
			x.State = session.Working
		}
		s.mu.Unlock()
		select {
		case <-l.changed:
		case <-l.ctx.Done():
		}
	}
	return false
}

func (s *server) ask(ctx context.Context, x *sess, l *life, question string) (string, error) {
	s.mu.Lock()
	x.Observation = session.Observation{State: session.NeedsInput, Detail: question}
	s.mu.Unlock()
	for {
		select {
		case <-l.changed:
		case <-ctx.Done():
			return "", ctx.Err()
		}
		s.mu.Lock()
		answer := l.answer
		l.answer = nil
		s.mu.Unlock()
		if answer != nil {
			return *answer, nil
		}
	}
}

// changeID keeps the session and its life under a new id.
func (s *server) changeID(x *sess, l *life) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	old := x.ref.ID
	delete(s.sessions, old)
	x.ref.ID = s.newID()
	s.sessions[x.ref.ID] = x
	l.ref, l.run.Ref = x.ref, x.ref
	return old + " is now " + x.ref.ID
}

// do does one step and logs it.
func (s *server) do(ctx context.Context, x *sess, l *life, step Step) (string, error) {
	out, err := s.act(ctx, x, l, step)
	line := fmt.Sprintf("%s %s: ", step.Do, strings.Join(append([]string{step.Path + step.Text}, step.Args...), " "))
	if err != nil {
		line += err.Error()
	} else {
		line += "ok"
	}
	out = strings.TrimSpace(out)
	if out != "" {
		line += "\n" + out
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	l.run.Log = append(l.run.Log, line)
	return out, err
}

func (s *server) act(ctx context.Context, x *sess, l *life, step Step) (string, error) {
	path := step.Path
	if !filepath.IsAbs(path) {
		path = filepath.Join(l.ref.Dir, path)
	}
	switch step.Do {
	case doWrite:
		return "", write(path, step.Text)
	case doCommit:
		return s.commit(ctx, l, path, step)
	case doExec:
		return s.exec(ctx, l, nil, step.Args)
	case doClaim:
		return s.claim(ctx, l, step.Args)
	case doHook:
		return s.hook(ctx, l, step)
	case doChangeID:
		return s.changeID(x, l), nil
	case doBackground:
		return "", s.background(ctx, l, step.Args)
	case doAwait:
		for {
			if _, err := os.Stat(path); err == nil {
				return "", nil
			}
			if err := pause(ctx); err != nil {
				return "", err
			}
		}
	case doAsk:
		return s.ask(ctx, x, l, step.Text)
	case doHang:
		<-ctx.Done()
		return "", ctx.Err()
	case doEnd:
		return "", nil
	}
	return "", fmt.Errorf("unknown step %q", step.Do)
}

func pause(ctx context.Context) error {
	select {
	case <-time.After(retry):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func write(path, text string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(text), 0o644)
}

func (s *server) commit(ctx context.Context, l *life, path string, step Step) (string, error) {
	if err := write(path, step.Text); err != nil {
		return "", err
	}
	if out, err := s.exec(ctx, l, nil, []string{"git", "add", "--", path}); err != nil {
		return out, err
	}
	if _, err := s.exec(ctx, l, nil, []string{"git", "diff", "--cached", "--quiet", "--", path}); err == nil {
		return "nothing to commit", nil
	}
	return s.exec(ctx, l, nil, []string{
		"git", "-c", "user.name=fake", "-c", "user.email=fake@example.com", "-c", "commit.gpgSign=false",
		"commit", "-q", "-m", "fake: " + step.Path, "--", path,
	})
}

func (s *server) claim(ctx context.Context, l *life, args []string) (string, error) {
	for {
		out, err := s.exec(ctx, l, nil, args)
		if err == nil || pause(ctx) != nil {
			return out, err
		}
	}
}

func (s *server) hook(ctx context.Context, l *life, step Step) (string, error) {
	p := payload{SessionID: l.ref.ID, Dir: l.ref.Dir, Source: step.Source}
	if step.Text == session.HookStart && p.Source == "" {
		p.Source = "startup"
		if l.run.Resumed {
			p.Source = "resume"
		}
	}
	if !l.now.HideBackground {
		s.mu.Lock()
		p.Background = slices.Sorted(maps.Values(l.background))
		s.mu.Unlock()
	}
	data, err := json.Marshal(p)
	if err != nil {
		return "", err
	}
	return s.exec(ctx, l, data, step.Args)
}

// command prepares a command of the session, in a process group of its own.
func (l *life) command(ctx context.Context, args []string) (*exec.Cmd, error) {
	if len(args) == 0 {
		return nil, errors.New("the step names no command")
	}
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	cmd.Dir = l.ref.Dir
	cmd.Env = os.Environ()
	if !l.now.DropEnv {
		for name, value := range l.run.Launch.Env {
			cmd.Env = append(cmd.Env, name+"="+value)
		}
	}
	if !l.now.HideID {
		cmd.Env = append(cmd.Env, sessionEnv+"="+l.ref.ID)
	}
	ownGroup(cmd)
	return cmd, nil
}

func (s *server) exec(ctx context.Context, l *life, stdin []byte, args []string) (string, error) {
	cmd, err := l.command(ctx, args)
	if err != nil {
		return "", err
	}
	cmd.Stdin = bytes.NewReader(stdin)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		return "", err
	}
	err = cmd.Wait()
	killGroup(cmd)
	return out.String(), err
}

func (s *server) background(ctx context.Context, l *life, args []string) error {
	cmd, err := l.command(ctx, args)
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	s.mu.Lock()
	l.background[cmd.Process.Pid] = strings.Join(args, " ")
	s.mu.Unlock()
	wake := l.now.Wake
	l.children.Add(1)
	go func() {
		defer l.children.Done()
		_ = cmd.Wait()
		killGroup(cmd)
		s.mu.Lock()
		defer s.mu.Unlock()
		delete(l.background, cmd.Process.Pid)
		if wake {
			l.notices = append(l.notices, Notice(args...))
		}
		l.wake()
	}()
	return nil
}
