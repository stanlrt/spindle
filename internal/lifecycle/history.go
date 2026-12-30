package lifecycle

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Happening is a line of the log that tells a person something.
type Happening struct {
	At   time.Time
	Task string
	// Event is empty when no event of the chart fired. Text then stands alone.
	Event Event
	Text  string
	// From and To are the states around it.
	From, To State
}

// History reads the log from a byte offset, 0 for all of it. next is the offset
// for the following call. Steps that were refused, that did not count or that
// say nothing to a person are left out.
func (s *Store) History(from int64) (out []Happening, next int64, err error) {
	f, err := os.Open(filepath.Join(s.dir, logFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, from, err
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil {
		return nil, from, err
	} else if info.Size() < from {
		from = 0 // a person deleted the log, and it began again
	}
	data, err := io.ReadAll(io.NewSectionReader(f, from, 1<<62))
	if err != nil {
		return nil, from, err
	}
	// A line that is still being written comes with the next call.
	data = data[:bytes.LastIndexByte(data, '\n')+1]
	type place struct{ step, at int }
	last := map[string]place{}
	for line := range bytes.Lines(data) {
		var e historyEntry
		if json.Unmarshal(line, &e) != nil {
			continue // cut off by a crash
		}
		h, told := e.happening()
		if e.Step > 0 {
			// Two lines with one number: a crash undid the first step.
			if p, ok := last[e.Task]; ok && p.step == e.Step && p.at >= 0 {
				out[p.at].Task = ""
			}
			last[e.Task] = place{e.Step, -1}
		}
		if !told {
			continue
		}
		if e.Step > 0 {
			last[e.Task] = place{e.Step, len(out)}
		}
		out = append(out, h)
	}
	kept := out[:0]
	for _, h := range out {
		if h.Task != "" {
			kept = append(kept, h)
		}
	}
	return kept, from + int64(len(data)), nil
}

// HistoryEnd is the offset behind the last line of the log.
func (s *Store) HistoryEnd() (int64, error) {
	info, err := os.Stat(filepath.Join(s.dir, logFile))
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return info.Size(), nil
}

// historyEntry is the part of a logEntry that History reads. With has the
// fields of every change that it knows.
type historyEntry struct {
	logEntry
	With struct {
		Text   string     `json:"text"`
		Ref    string     `json:"ref"`
		Reason string     `json:"reason"`
		Kept   string     `json:"kept"`
		Kind   EffectKind `json:"kind"`
	} `json:"with"`
}

func (e historyEntry) happening() (Happening, bool) {
	h := Happening{At: e.At, Task: e.Task, From: e.From, To: e.To}
	if e.Dropped != "" || e.Refused != "" {
		return h, false
	}
	if parts := strings.Split(e.Row, "/"); len(parts) > 1 {
		h.Event, h.Text = Event(parts[1]), e.With.Text
		return h, true
	}
	switch e.Change {
	case "published":
		h.Text = "its pull request waits for you to merge it: " + e.With.Ref
	case "launchrefused":
		h.Text = "cannot start: " + e.With.Reason
	case "tryagain":
		h.Text = "the effect " + string(e.With.Kind) + " failed and is tried again: " + e.With.Reason
	case "reopened":
		h.Text = "is open on the main branch again"
	case "cleanedup":
		h.Text = "is cleaned up"
		if e.With.Kept != "" {
			h.Text = "the cleanup left something behind: " + e.With.Kept
		}
	default:
		return h, false
	}
	return h, true
}
