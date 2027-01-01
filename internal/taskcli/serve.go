package taskcli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/stanlrt/spindle/internal/dispatch"
	"github.com/stanlrt/spindle/internal/lifecycle"
	"github.com/stanlrt/spindle/internal/taskstatus"
)

// lockTries and lockPause cover a `spindle status` that holds the lock of serve
// for a moment.
const (
	lockTries = 10
	lockPause = 50 * time.Millisecond
)

func (c *call) serve() int {
	flags := newFlags()
	once := flags.Bool("once", false, "")
	untilDone := flags.Bool("until-done", false, "")
	most := flags.Int("max-tasks", 0, "")
	rest, code, done := c.parse(serveUsage, flags, c.args, false)
	if done {
		return code
	}
	if len(rest) > 0 {
		return c.misused(serveUsage, "serve takes no arguments")
	}
	if *once && *untilDone {
		return c.misused(serveUsage, "--once and --until-done cannot be used together")
	}
	given := false
	flags.Visit(func(f *flag.Flag) { given = given || f.Name == "max-tasks" })
	if given && *most < 1 {
		return c.misused(serveUsage, "--max-tasks must be 1 or more")
	}
	if len(c.options.Harnesses) == 0 {
		return c.refuse("this version of spindle has no adapter for any harness yet, so serve cannot start a session. "+
			"You can already add tasks; a later version runs them", addUsage, cancelUsage, statusUsage)
	}
	c.options.MaxTasks = *most
	out := &lines{now: c.options.Now}
	c.options.Log = func(line string) { out.write(c.stderr, "problem: "+line) }
	var (
		r       *dispatch.Repo
		from    int64
		started bool
		stop    func()
	)
	c.options.Ready = func() {
		started = true
		switch {
		case *once:
			out.write(c.stdout, "spindle serve makes one pass")
		case *untilDone:
			out.write(c.stdout, "spindle serve runs until all runnable tasks settle; Ctrl-C stops it, and the sessions go on")
		default:
			out.write(c.stdout, "spindle serve starts; Ctrl-C stops it, and the sessions go on")
		}
		stop = c.follow(r.Store(), from, out)
	}
	r, err := c.open()
	if err != nil {
		return c.fail(err)
	}
	for try := range lockTries {
		serving, err := r.Serving()
		if err != nil {
			return c.fail(err)
		}
		if !serving {
			break
		}
		if try == lockTries-1 {
			return c.fail(dispatch.ErrServed, statusUsage)
		}
		if !sleepCtx(c.ctx, lockPause) {
			if *once {
				return failed
			}
			return ok
		}
	}
	from, err = r.Store().HistoryEnd()
	if err != nil {
		return c.fail(err)
	}
	run := r.Serve
	switch {
	case *once:
		run = r.Once
	case *untilDone:
		run = r.ServeUntilDone
	}
	for range lockTries {
		if err = run(c.ctx); !errors.Is(err, dispatch.ErrServed) {
			break
		}
		if !sleepCtx(c.ctx, lockPause) {
			break
		}
	}
	if stop != nil {
		stop()
	}
	switch {
	case c.ctx.Err() != nil:
		if started {
			out.write(c.stdout, "stopped; the sessions go on, and the next spindle serve takes them over")
		}
		if *once {
			return failed // the pass is not complete
		}
	case err != nil:
		return c.fail(err, statusUsage)
	case *once:
		out.write(c.stdout, "the pass is complete")
	case *untilDone:
		b, berr := r.Board(c.ctx)
		switch {
		case berr != nil:
			out.write(c.stdout, "settled; run spindle status for details")
		case !b.Busy():
			out.write(c.stdout, "done: 0 open tasks remain")
		default:
			out.write(c.stdout, "settled: remaining tasks wait for a person")
			b.Input.Width = widthOf(c.stdout)
			fmt.Fprint(c.stdout, taskstatus.Overview(b.Input))
		}
	}
	return ok
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// lines keeps the output of several goroutines in whole lines.
type lines struct {
	mu  sync.Mutex
	now func() time.Time
}

func (l *lines) write(w io.Writer, text string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now
	if now == nil {
		now = time.Now
	}
	fmt.Fprintln(w, now().Format(time.TimeOnly)+"  "+text)
}

// followEvery is how often serve looks for new lines in the log.
const followEvery = 200 * time.Millisecond

// follow prints what the log gets, also from the commands of people and agents.
// stop prints the rest first.
func (c *call) follow(store *lifecycle.Store, from int64, out *lines) (stop func()) {
	refusals := map[string]string{} // the last one of each task
	problem := ""
	print := func() {
		happened, next, err := store.History(from)
		if err != nil {
			if problem != err.Error() {
				problem = err.Error()
				out.write(c.stderr, "problem: the log cannot be read: "+problem)
			}
			return
		}
		from = next
		for _, h := range happened {
			text := tell(h)
			if h.Event == "" && refusals[h.Task] == text {
				continue // serve tries once a minute
			}
			refusals[h.Task] = text
			out.write(c.stdout, text)
		}
	}
	end, ended := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(ended)
		tick := time.NewTicker(followEvery)
		defer tick.Stop()
		for {
			select {
			case <-end:
				print()
				return
			case <-tick.C:
				print()
			}
		}
	}()
	return func() { close(end); <-ended }
}

// longest is the number of characters that a line of serve may repeat.
const longest = 240

// tell is what happened, in one line.
func tell(h lifecycle.Happening) string {
	task := strings.Join(strings.Fields(taskstatus.Event{Text: h.Task}.String()), " ")
	text := strings.Join(strings.Fields(taskstatus.Event{Event: h.Event, Text: h.Text}.String()), " ")
	if short := []rune(text); len(short) > longest {
		text = string(short[:longest]) + "..."
	}
	if h.To == lifecycle.Blocked && h.From != lifecycle.Blocked {
		text += " (waits for you: spindle status " + task + ")"
	}
	return task + ": " + text
}
