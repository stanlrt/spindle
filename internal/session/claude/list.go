package claude

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/stanlrt/spindle/internal/session"
)

// row is one session in the list of Claude Code. A field that is missing there
// is empty.
type row struct {
	// PID is missing once the process has ended, and for up to a second before
	// a new one has begun.
	PID        int    `json:"pid"`
	ID         string `json:"id"` // the short id of a background session
	SessionID  string `json:"sessionId"`
	Dir        string `json:"cwd"`
	Kind       string `json:"kind"`
	StartedAt  int64  `json:"startedAt"` // in milliseconds, of the row and then of the process
	Status     string `json:"status"`    // what the process does
	State      string `json:"state"`     // what became of the last turn
	WaitingFor string `json:"waitingFor"`
}

// background is the Kind of a session that the supervisor hosts. Every other
// one belongs to a terminal or to the caller of claude -p.
const background = "background"

// check refuses a row in a form that was never seen. An absent field must not
// pass for an answer: a version that names the process otherwise would make
// every session look ended.
func (x row) check() error {
	hosted := x.Kind == background
	for _, field := range []struct {
		name    string
		missing bool
	}{
		{"kind", x.Kind == ""},
		{"sessionId", x.SessionID == ""},
		{"cwd", x.Dir == ""},
		{"startedAt", x.StartedAt == 0},
		{"id", hosted && x.ID == ""},
		{"state", hosted && x.State == ""},
		// Every interactive row that was seen had one.
		{"pid", x.PID == 0 && (!hosted || x.Status != "")},
	} {
		if field.missing {
			return fmt.Errorf("the row of session %q lacks %s", x.SessionID, field.name)
		}
	}
	return nil
}

// errForm goes with every list that spindle cannot read.
const errForm = "claude printed its session list in a form that this spindle does not know, so nobody can tell which sessions live; update spindle: %w"

// list reads the sessions, also those that have ended.
func (h *harness) list(ctx context.Context) ([]row, error) {
	out, _, err := h.run(ctx, "", "agents", "--json", "--all")
	if err != nil {
		return nil, err
	}
	var rows []row
	if err := json.Unmarshal([]byte(out), &rows); err != nil {
		return nil, fmt.Errorf(errForm, err)
	}
	if rows == nil {
		return nil, fmt.Errorf(errForm, errors.New("it is null"))
	}
	for _, x := range rows {
		if err := x.check(); err != nil {
			return nil, fmt.Errorf(errForm, err)
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	before := h.idle
	h.idle = map[string]time.Time{}
	for _, x := range rows {
		if x.PID == 0 || x.Kind != background || x.Status != "idle" {
			continue
		}
		since, ok := before[x.SessionID]
		if !ok {
			since = time.Now()
		}
		h.idle[x.SessionID] = since
	}
	return rows, nil
}

// ended holds what State says of a session without a process that has ended.
// "failed" was only read in the program.
var ended = []string{"done", "stopped", "blocked", "failed"}

// live tells whether the session of a row may run. Its process decides first,
// because State stays "done" when a session is stopped after its turn. Without
// a process, a session that is said to work may be starting, or its process may
// be about to come back. Only a row that says so has ended.
func (x row) live() bool { return x.PID != 0 || !slices.Contains(ended, x.State) }

// find returns the row of a session. A live one comes first: a person may go
// on in a terminal with a session that has ended in the background.
func find(rows []row, id string) (row, bool) {
	var found row
	for _, x := range rows {
		if x.SessionID == id && (found.SessionID == "" || x.live()) {
			found = x
		}
	}
	return found, found.SessionID != ""
}

// Find implements session.Harness.
func (h *harness) Find(ctx context.Context, dir string) ([]session.Ref, error) {
	rows, err := h.list(ctx)
	if err != nil {
		return nil, err
	}
	var refs []session.Ref
	for _, x := range rows {
		r := session.Ref{Harness: Name, ID: x.SessionID, Dir: dir}
		if x.live() && sameDir(x.Dir, dir) && !slices.Contains(refs, r) {
			refs = append(refs, r)
		}
	}
	return refs, nil
}

// sameDir tells whether two paths lead to one folder. Claude Code lists the
// path without links. A folder that is gone has only its name.
func sameDir(a, b string) bool {
	infoA, errA := os.Stat(a)
	infoB, errB := os.Stat(b)
	if errA != nil || errB != nil {
		return filepath.Clean(a) == filepath.Clean(b)
	}
	return os.SameFile(infoA, infoB)
}

// Observe implements session.Harness.
func (h *harness) Observe(ctx context.Context, refs []session.Ref) (map[session.Ref]session.Observation, error) {
	out := make(map[session.Ref]session.Observation, len(refs))
	if len(refs) == 0 {
		return out, nil
	}
	rows, err := h.list(ctx)
	if err != nil {
		return nil, err
	}
	for _, r := range refs {
		out[r] = session.Observation{State: session.Missing}
		if x, ok := find(rows, r.ID); ok {
			out[r] = h.observation(x)
		}
	}
	return out, nil
}

// noProcess is the detail of a session that may be starting. How long that may
// take is for the caller to say.
const noProcess = "claude lists no process for it, and no end"

// observation reads a row. Status decides while the process lives. State does
// not: it says "done" while a command still runs in the background, and stays
// at "working" after a Stop hook has refused the end of a turn. That is also
// the row of a session that has not read its first prompt, so Idle can mean
// "has not begun yet", see settle.
func (h *harness) observation(x row) session.Observation {
	switch {
	case !x.live():
		return session.Observation{State: session.Ended, Detail: x.State}
	case x.PID == 0:
		return session.Observation{State: session.Working, Detail: noProcess}
	case x.Status == "busy":
		return session.Observation{State: session.Working}
	case x.Status == "waiting" || x.State == "blocked":
		// WaitingFor names the kind of the prompt, not its text.
		return session.Observation{State: session.NeedsInput, Detail: x.WaitingFor}
	case x.Kind != background:
		return session.Observation{State: session.Working, Detail: "a terminal or claude -p runs it"}
	case x.Status == "idle":
		h.mu.Lock()
		defer h.mu.Unlock()
		if since, ok := h.idle[x.SessionID]; ok && time.Since(since) >= h.settle {
			return session.Observation{State: session.Idle}
		}
		return session.Observation{State: session.Working}
	}
	return session.Observation{State: session.Working, Detail: fmt.Sprintf("claude reports the unknown status %q", x.Status)}
}
