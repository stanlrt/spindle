// Package dispatch runs the tasks of one repository. Serve reads trunk, the
// worktrees and the harnesses, steps the record of each task and starts the
// effects that the records ask for. The commands and hooks in the sessions of
// people and agents run in processes of their own. They share only files with
// Serve: the store, trunk, and the folder .spindle/ of each task worktree.
//
// One goroutine, the loop, decides everything. Whatever takes long runs beside
// it and hands its result back: a look reads something, a run does an effect.
// A run writes its progress to the store itself, where it counts only while
// the record names that run. So the loop may give up a run at any time.
package dispatch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/stanlrt/spindle/internal/executor"
	"github.com/stanlrt/spindle/internal/flock"
	"github.com/stanlrt/spindle/internal/gate"
	"github.com/stanlrt/spindle/internal/gitx"
	"github.com/stanlrt/spindle/internal/land"
	"github.com/stanlrt/spindle/internal/lifecycle"
	"github.com/stanlrt/spindle/internal/session"
	"github.com/stanlrt/spindle/internal/task"
	"github.com/stanlrt/spindle/internal/trunk"
)

// Options is what the binary gives to this package.
type Options struct {
	// Harnesses and Executors hold what control.toml may name.
	Harnesses map[string]session.Harness
	Executors map[string]func(Profile) executor.Executor
	// Publisher makes the one that shows candidates to people.
	Publisher func(context.Context, *trunk.Trunk) (land.Publisher, error)
	// GateRunner runs gates and milestone checks. Nil uses gate.Shell{} when
	// trunk has gates or a task has checks/.
	GateRunner gate.Runner
	Limits     Limits
	Now        func() time.Time
	// MaxTasks replaces max_tasks of control.toml. 0: it counts.
	MaxTasks int
	// Log takes what goes wrong while Serve goes on.
	Log func(string)
	// Ready is called by Serve and Once once startup checks pass and serve.lock
	// is held, right before the first pass.
	Ready func()

	// probe is called before and after each outside call of an effect. The crash
	// test ends the process there.
	probe func(point string)
	// childStop overrides the wait durations for ending leftover background
	// children of stopped sessions in tests. Zero fields use the defaults.
	childStop childStopConfig
}

// Limits holds every limit of the dispatcher. All are starting values, not
// measurements.
type Limits struct {
	lifecycle.Limits
	Pass      time.Duration // between two passes
	Server    time.Duration // between two looks at the server
	ClosedGap time.Duration // between two Lookups that must agree a pull request is closed
	Poll      time.Duration // between two looks at a harness
	Gap       time.Duration // between two polls that must agree that a session is gone
	Idle      time.Duration // after the end of a turn, before it counts as one without a claim
	Look      time.Duration // for a look at a harness or a worktree
	Stop      time.Duration // for the old sessions of a worktree to end
	Setup     time.Duration // for the setup command
	ServerRun time.Duration // for one try to publish or withdraw a candidate
}

// DefaultLimits returns the limits of the spec.
func DefaultLimits() Limits {
	return Limits{
		Limits: lifecycle.DefaultLimits(),
		Pass:   2 * time.Second, Server: time.Minute, ClosedGap: time.Minute, Poll: 15 * time.Second,
		Gap: 30 * time.Second, Idle: 2 * time.Minute, Look: time.Minute,
		Stop: 3 * time.Minute, Setup: 30 * time.Minute, ServerRun: 5 * time.Minute,
	}
}

// Repo is one repository with its store.
type Repo struct {
	Options
	// here is the working tree in which the command runs, main the main checkout.
	here, main string
	// dir is spindle/ in the git folder that all worktrees share.
	dir   string
	store *lifecycle.Store
}

// Open finds the repository around a folder. It creates nothing.
func Open(ctx context.Context, dir string, o Options) (*Repo, error) {
	here, err := gitx.Open(dir)
	if err != nil {
		return nil, err
	}
	common, err := here.Git(ctx, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return nil, err
	}
	trees, err := listWorktrees(ctx, here)
	if err != nil {
		return nil, err
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	o.Limits = fillLimits(o.Limits)
	if o.Log == nil {
		o.Log = func(string) {}
	}
	if o.probe == nil {
		o.probe = func(string) {}
	}
	store := filepath.Join(common, "spindle")
	return &Repo{
		Options: o, here: here.Root, main: trees[0].dir, dir: store,
		store: lifecycle.Open(store, o.Limits.Limits, o.Now),
	}, nil
}

func fillLimits(l Limits) Limits {
	d := DefaultLimits()
	if l.Limits == (lifecycle.Limits{}) {
		l.Limits = d.Limits
	}
	if l.Pass <= 0 {
		l.Pass = d.Pass
	}
	if l.Server <= 0 {
		l.Server = d.Server
	}
	if l.ClosedGap <= 0 {
		l.ClosedGap = d.ClosedGap
	}
	if l.Poll <= 0 {
		l.Poll = d.Poll
	}
	if l.Gap <= 0 {
		l.Gap = d.Gap
	}
	if l.Idle <= 0 {
		l.Idle = d.Idle
	}
	if l.Look <= 0 {
		l.Look = d.Look
	}
	if l.Stop <= 0 {
		l.Stop = d.Stop
	}
	if l.Setup <= 0 {
		l.Setup = d.Setup
	}
	if l.ServerRun <= 0 {
		l.ServerRun = d.ServerRun
	}
	return l
}

// Store holds the records of the tasks.
func (r *Repo) Store() *lifecycle.Store { return r.store }

func (r *Repo) openTrunk(ctx context.Context) (*trunk.Trunk, error) {
	return trunk.Open(ctx, r.git())
}

// git runs in the main checkout, because the worktree of a task may go at any
// time.
func (r *Repo) git() *gitx.Repo { return &gitx.Repo{Root: r.main} }

// ErrServed means that another process serves the repository.
var ErrServed = errors.New("another spindle serve runs in this repository")

// server is Serve at work. Only the loop touches its fields, except for the
// values that it hands to a goroutine.
type server struct {
	*Repo
	// ctx ends with Serve, and with it every look and run.
	ctx       context.Context
	trunk     *trunk.Trunk
	publisher land.Publisher
	// mail takes the results of looks and runs. pending counts those that are
	// still to come, looking those of looks.
	mail             chan func()
	pending, looking int

	// now is the time of the present pass. All that a pass compares with the
	// clock goes by it, or a hook proof could come too early for one step and too
	// late for the next.
	now    time.Time
	view   *view
	merges map[string]trunk.Merge // with the trunk of view, by commit

	// trunkMoved, prevGates, prevGraph record the previous trunk state across
	// one pass when trunk moved, so followGates and followSpec can detect
	// changed gates/checks.
	trunkMoved bool
	prevGates  []gate.Gate
	prevGraph  *task.Graph
	gateKeys   map[string]string // cached blockingGatesKey by commit

	looks looks
	runs  map[line]*run
	// ended holds the last run of each line that left no report.
	ended map[line]endedRun
	// launches holds the last launch run of each task that this process began.
	launches map[string]int
	// faults holds what was logged last about each subject.
	faults map[string]string
}

// newServer opens the repository for one server. done gives the lock back.
func (r *Repo) newServer(ctx context.Context) (s *server, done func(), err error) {
	if err := os.MkdirAll(r.dir, 0o755); err != nil {
		return nil, nil, err
	}
	unlock, ok, err := flock.TryLock(filepath.Join(r.dir, "serve.lock"))
	if err != nil {
		return nil, nil, err
	}
	if !ok {
		return nil, nil, ErrServed
	}
	defer func() {
		if err != nil {
			unlock()
		}
	}()
	s = &server{
		Repo: r, mail: make(chan func()), looks: newLooks(),
		runs: map[line]*run{}, ended: map[line]endedRun{}, launches: map[string]int{}, faults: map[string]string{},
		gateKeys: map[string]string{},
	}
	if r.Publisher == nil {
		return nil, nil, errors.New("dispatch: Publisher option is required")
	}
	if s.trunk, err = r.openTrunk(ctx); err != nil {
		return nil, nil, err
	}
	if s.publisher, err = r.Publisher(ctx, s.trunk); err != nil {
		return nil, nil, err
	}
	if err = s.readTrunk(ctx); err != nil {
		return nil, nil, err
	}
	if s.view.controlErr != nil {
		return nil, nil, &ControlError{s.view.controlErr}
	}
	var cancel context.CancelFunc
	s.ctx, cancel = context.WithCancel(ctx)
	return s, func() {
		cancel()
		for s.pending > 0 {
			(<-s.mail)()
		}
		unlock()
	}, nil
}

// Serve repeats passes until ctx ends.
func (r *Repo) Serve(ctx context.Context) error {
	s, done, err := r.newServer(ctx)
	if err != nil {
		return err
	}
	defer done()
	if r.Ready != nil {
		r.Ready()
	}
	tick := time.NewTicker(r.Limits.Pass)
	defer tick.Stop()
	for ctx.Err() == nil {
		s.pass()
		select {
		case <-ctx.Done():
		case report := <-s.mail:
			report()
			s.drainMail()
		case <-tick.C:
		}
	}
	return nil
}

func (s *server) drainMail() {
	for {
		select {
		case report := <-s.mail:
			report()
		default:
			return
		}
	}
}

// Once makes one pass and waits for the effects that it started. A pass that
// needs an answer of the server or a harness is made again with it.
func (r *Repo) Once(ctx context.Context) error {
	once := *r
	const never = 1 << 62
	once.Limits.Server, once.Limits.Poll = never, never // after the first time
	s, done, err := once.newServer(ctx)
	if err != nil {
		return err
	}
	defer done()
	if once.Ready != nil {
		once.Ready()
	}
	if s.ctx.Err() == nil {
		s.pass()
	}
	for s.looking > 0 {
		(<-s.mail)()
		s.drainMail()
		if s.ctx.Err() == nil {
			s.pass()
		}
	}
	for s.pending > 0 {
		(<-s.mail)()
	}
	if s.ctx.Err() == nil {
		// If a CheckGates effect completed and transitioned a task to
		// MergeReady with Publish due, run that Publish within the same --once.
		for _, rec := range s.records() {
			if e, ok := rec.Effect(lifecycle.Publish); ok && slices.Contains(rec.Due(s.Now()), e) {
				s.startEffects()
				for s.pending > 0 {
					(<-s.mail)()
				}
				break
			}
		}
		s.note() // what the effects left to read
	}
	return ctx.Err()
}

// beside does work in a goroutine of its own. The loop calls what it returns.
func (s *server) beside(work func() func()) {
	s.pending++
	go func() {
		report := work()
		s.mail <- func() {
			s.pending--
			report()
		}
	}()
}

// fault logs an error, but not again and again while it stays the same.
func (s *server) fault(subject string, err error) {
	if err == nil {
		delete(s.faults, subject)
		return
	}
	if s.ctx != nil && s.ctx.Err() != nil {
		return // the end of Serve is no fault
	}
	if text := err.Error(); s.faults[subject] != text {
		s.faults[subject] = text
		s.Log(subject + ": " + text)
	}
}

// errLate ends a context whose limit has passed on the clock of the options.
var errLate = errors.New("the time is up")

// clockStep is how often a limit looks at the clock.
const clockStep = 100 * time.Millisecond

// within ends the context after d. It goes by the clock of the options, so that
// a test can reach a long limit.
func (r *Repo) within(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancelCause(ctx)
	end := r.Now().Add(d)
	go func() {
		tick := time.NewTicker(clockStep)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				if !r.Now().Before(end) {
					cancel(errLate)
					return
				}
			}
		}
	}()
	return ctx, func() { cancel(nil) }
}

func late(ctx context.Context) bool { return errors.Is(context.Cause(ctx), errLate) }

// pause waits, but not longer than ctx.
func pause(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return context.Cause(ctx)
	case <-time.After(d):
		return nil
	}
}

// harness returns the adapter with this name.
func (r *Repo) harness(name string) (session.Harness, error) {
	if h := r.Harnesses[name]; h != nil {
		return h, nil
	}
	return nil, fmt.Errorf("this spindle has no adapter for the harness %q", name)
}

func plural(names []string) string { return strings.Join(names, ", ") }
