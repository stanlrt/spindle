package state

import "time"

// ChartState is the stored statechart configuration of a run (S17.8). It
// holds chart data only; report-derived facts live in RunState.Findings and
// RunState.Waves.
type ChartState struct {
	// Config lists the active states, sorted.
	Config []string  `json:"config,omitempty"`
	Seen   ChartSeen `json:"seen"`
	// Review is the current plan-review episode.
	Review    ReviewEpisode `json:"review"`
	GatesHead string        `json:"gates_head,omitempty"`
	// Entered maps each active main state to its entry time.
	Entered map[string]time.Time `json:"entered,omitempty"`
	// Pass counts saved passes; ledger keys are <Pass>/<n>.
	Pass int64 `json:"pass,omitempty"`
}

// ChartSeen records what the chart already reacted to.
type ChartSeen struct {
	// Done maps the id of every applied done record to its end time.
	Done map[string]time.Time `json:"done,omitempty"`
	// ReplanSteps lists the running replan steps.
	ReplanSteps []string `json:"replan_steps,omitempty"`
}

// ReviewEpisode is one plan-review episode. Interruptions counts the replans
// that interrupted this episode, for the __e<episode>i<k> rename.
type ReviewEpisode struct {
	Episode       int  `json:"episode,omitempty"`
	Round         int  `json:"round,omitempty"`
	Interruptions int  `json:"interruptions,omitempty"`
	Interrupted   bool `json:"interrupted,omitempty"`
}

// Wave is one fix wave: the finding ids and gate/<name>@<scope tree> entries
// given to it, and the ids reported after it. Severe lists the input ids that
// were critical or important when the wave was recorded; convergence judges
// the inputs by this snapshot, not by the ledger's later severities.
type Wave struct {
	N      int      `json:"n"`
	Inputs []string `json:"inputs,omitempty"`
	Severe []string `json:"severe,omitempty"`
	After  []string `json:"after,omitempty"`
}

// Finding states.
const (
	FindingOpen     = "open"
	FindingFixed    = "fixed"
	FindingAccepted = "accepted"
)

// Finding is one reviewer finding. State is FindingOpen, FindingFixed or
// FindingAccepted. ID is the finding's key in the run: <step id>/<report
// finding id> for a reported id, or the generated <step id>__a<n>#<k>. Runs
// written before keys were step-qualified hold bare report ids; they load
// as they are. Line is the report's line, nil when the report gives none.
type Finding struct {
	ID       string `json:"id"`
	Severity string `json:"severity"`
	Report   string `json:"report"`
	Path     string `json:"path"`
	Line     *int   `json:"line,omitempty"`
	Summary  string `json:"summary"`
	State    string `json:"state"`
}

// Clone returns a deep copy of c. A nil c gives nil; nil slices and maps stay
// nil.
func (c *ChartState) Clone() *ChartState {
	if c == nil {
		return nil
	}
	out := *c
	out.Config = cloneStrings(c.Config)
	out.Seen.ReplanSteps = cloneStrings(c.Seen.ReplanSteps)
	out.Seen.Done = cloneTimes(c.Seen.Done)
	out.Entered = cloneTimes(c.Entered)
	return &out
}

func cloneStrings(s []string) []string {
	if s == nil {
		return nil
	}
	return append([]string{}, s...)
}

func cloneTimes(m map[string]time.Time) map[string]time.Time {
	if m == nil {
		return nil
	}
	out := make(map[string]time.Time, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}
