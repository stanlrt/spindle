package lifecycle

import (
	"maps"
	"slices"
	"time"
)

// Refused is why a harness or a profile takes no launch, with the command that
// fixes it. It is no failure of the task.
type Refused struct {
	Reason string    `json:"reason,omitempty"`
	At     time.Time `json:"at,omitzero"`
}

// waits reports whether it is too early to try again.
func (r Refused) waits(now time.Time, every time.Duration) bool {
	return r.Reason != "" && now.Before(r.At.Add(every))
}

// Failure is a task that a failure of its harness blocked.
type Failure struct {
	Task   string `json:"task"`
	Reason string `json:"reason"`
	// At is the first of these blocks.
	At time.Time `json:"at"`
	// Try lets the task start sessions although the harness is stopped. A reply
	// sets it, and the next such block ends it.
	Try bool `json:"try,omitempty"`
}

// Harness is what the tasks together know about one harness.
type Harness struct {
	// Failures holds the open tasks that were blocked in a row.
	Failures []Failure `json:"failures,omitempty"`
	// StoppedAt is set while the harness is stopped.
	StoppedAt time.Time `json:"stopped_at,omitzero"`
	Refusal   Refused   `json:"refusal,omitzero"`
}

// Stopped reports whether the harness starts and resumes nothing.
func (h Harness) Stopped() bool { return !h.StoppedAt.IsZero() }

func (h Harness) failure(task string) int {
	return slices.IndexFunc(h.Failures, func(f Failure) bool { return f.Task == task })
}

// allows reports whether a stop lets the task start a session.
func (h Harness) allows(task string) bool {
	i := h.failure(task)
	return !h.Stopped() || i >= 0 && h.Failures[i].Try
}

// Harnesses holds each harness by its name. Its methods return a changed copy.
type Harnesses map[string]Harness

func (hs Harnesses) clone() Harnesses {
	out := Harnesses{}
	for name, h := range hs {
		h.Failures = slices.Clone(h.Failures)
		out[name] = h
	}
	return out
}

// mayStart reports whether a session for the task may start on the harness.
func (hs Harnesses) mayStart(name, task string, f Facts) bool {
	h := hs[name]
	return h.allows(task) && !h.Refusal.waits(f.Now, f.Limits.Retry)
}

// blocked notes that a failure of the harness blocked a task. From the second
// task in a row on, the harness is stopped.
func (hs Harnesses) blocked(name string, f Failure, limit int) Harnesses {
	out := hs.clone()
	h := out[name]
	if i := h.failure(f.Task); i >= 0 {
		h.Failures[i].Reason, h.Failures[i].Try = f.Reason, false
	} else {
		h.Failures = append(h.Failures, f)
	}
	if !h.Stopped() && len(h.Failures) >= limit {
		h.StoppedAt = f.At
	}
	out[name] = h
	return out
}

// worked notes a commit or a valid claim of a session that was launched at the
// given time. It proves that the harness works only if the session started
// after the first failure of the row, or after the stop.
func (hs Harnesses) worked(name string, launched time.Time) Harnesses {
	h, ok := hs[name]
	if !ok || len(h.Failures) == 0 {
		return hs
	}
	since := h.Failures[0].At
	if h.Stopped() {
		since = h.StoppedAt
	}
	if !launched.After(since) {
		return hs
	}
	out := hs.clone()
	out[name] = Harness{Refusal: h.Refusal}
	return out
}

// tried lets a task that is in a row start sessions again.
func (hs Harnesses) tried(task string) Harnesses {
	out := hs.clone()
	for _, h := range out {
		if i := h.failure(task); i >= 0 {
			h.Failures[i].Try = true
		}
	}
	return out
}

// closed takes a task out of every row. A stop ends with its last task.
func (hs Harnesses) closed(task string) Harnesses {
	out := hs.clone()
	for name, h := range out {
		if i := h.failure(task); i >= 0 {
			h.Failures = slices.Delete(h.Failures, i, i+1)
			if len(h.Failures) == 0 {
				h.Failures, h.StoppedAt = nil, time.Time{}
			}
			out[name] = h
		}
	}
	return out
}

// refused sets why the harness takes no launch, or clears it.
func (hs Harnesses) refused(name string, r Refused) Harnesses {
	if hs[name].Refusal == r {
		return hs
	}
	out := hs.clone()
	h := out[name]
	h.Refusal = r
	out[name] = h
	return out
}

func (hs Harnesses) equal(other Harnesses) bool {
	return maps.EqualFunc(hs, other, func(a, b Harness) bool {
		return a.StoppedAt.Equal(b.StoppedAt) && a.Refusal == b.Refusal && slices.Equal(a.Failures, b.Failures)
	})
}
