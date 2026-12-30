package lifecycle

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

// typed runs a listed command line through Check, with and without its
// optional parts.
func typed(t *testing.T, line string) []Request {
	t.Helper()
	line = strings.TrimPrefix(line, "spindle ")
	i := slices.IndexFunc(usages, func(u usage) bool { return strings.HasPrefix(line, string(u.command)+" ") })
	if i < 0 {
		t.Fatalf("%q is no command of the table", line)
	}
	full := Request{Command: usages[i].command}
	full.Fresh, full.Now = strings.Contains(line, "--fresh"), strings.Contains(line, "--now")
	if strings.Contains(line, "/<name>") {
		full.Condition = "dialog"
	}
	if strings.Contains(line, `"`) {
		full.Text = "x"
	}
	short := full
	if strings.Contains(line, "[--now]") || strings.Contains(line, "--now]") {
		short.Now = false
	}
	if strings.Contains(line, "[--fresh]") {
		short.Fresh = false
	}
	if strings.Contains(line, `["`) {
		short.Text = ""
	}
	return []Request{full, short}
}

// TestEveryCommandInEveryState runs each command with each set of arguments.
// It is allowed, or the refusal lists valid commands. Each listed one works.
func TestEveryCommandInEveryState(t *testing.T) {
	commands := []Command{CommandStatus, CommandAdd, CommandFinish, CommandBlock, CommandReply, CommandApprove, CommandReopen, CommandCancel}
	records := recordInEachState()
	for name, r := range map[string]Record{
		"not launched":      dispatched(),
		"kept correction":   with(owing(building()), func(r *Record) { r.State, r.Slot = Done, false }),
		"kept worktree":     with(building(), func(r *Record) { r.State, r.Slot, r.Kept = Cancelled, false, "not clean" }),
		"candidate to come": publishing(),
		"part landing":      with(merging(), func(r *Record) { r.LandingPart = "dialog" }),
		"claimed building":  with(building(), func(r *Record) { r.Accepted = "c1" }),
	} {
		records[State(name)] = r
	}
	for name, r := range records {
		for _, situation := range []Situation{{}, {NeededBy: []string{"b"}}, {HasApproved: true}} {
			for _, by := range []Role{User, Builder} {
				for _, c := range commands {
					for flags := range 16 {
						q := Request{Command: c, By: by, Fresh: flags&1 != 0, Now: flags&2 != 0}
						if flags&4 != 0 {
							q.Text = "x"
						}
						if flags&8 != 0 {
							q.Condition = "dialog"
						}
						checkAnswer(t, string(name), r, q, situation)
					}
				}
			}
		}
	}
}

func checkAnswer(t *testing.T, name string, r Record, q Request, s Situation) {
	t.Helper()
	err := Check(r, q, s)
	if q.Command == CommandReply && q.By == User {
		// The reply itself must give the same answer.
		res, applied := Apply(r, facts(), Reply{Text: q.Text, Fresh: q.Fresh, Now: q.Now})
		if (applied == nil) != (err == nil) || applied == nil && res.Row == "" {
			t.Errorf("%s: %+v: the table says %v, the chart fired %q with %v", name, q, err, res.Row, applied)
		}
	}
	if q.Command == CommandApprove && q.By == User {
		res, applied := Apply(r, facts(), Approve{Condition: q.Condition, ReviewKey: "rk1", By: "user"})
		if (applied == nil) != (err == nil) || applied == nil && res.Row == "" {
			t.Errorf("%s: %+v: the table says %v, the chart fired %q with %v", name, q, err, res.Row, applied)
		}
	}
	if err == nil {
		return
	}
	var refusal *Refusal
	if !errors.As(err, &refusal) || refusal.Why == "" || len(refusal.Valid) == 0 {
		t.Fatalf("%s: %+v: no way out in %v", name, q, err)
	}
	for _, line := range refusal.Valid {
		if strings.Contains(line, "<id>") {
			t.Errorf("%s: %q does not name the task", name, line)
		}
		for _, listed := range typed(t, line) {
			listed.By = q.By
			if err := Check(r, listed, s); err != nil {
				t.Errorf("%s: %+v lists %q, but %+v is refused: %v", name, q, line, listed, err)
			}
		}
	}
}

// The commands that become events are possible where the chart has a row.
func TestCommandsMatchChart(t *testing.T) {
	for _, tc := range []struct {
		command Command
		event   Event
	}{{CommandReply, EventReply}, {CommandApprove, EventApprove}, {CommandFinish, EventFinish}, {CommandBlock, EventBlock}} {
		for _, s := range states {
			listed := slices.ContainsFunc(usages, func(u usage) bool {
				return u.command == tc.command && slices.Contains(u.states, s)
			})
			if listed != hasRow(s, tc.event) {
				t.Errorf("%s in %s: the command table says %v, the chart %v", tc.command, s, listed, !listed)
			}
		}
	}
}

func TestRefusalText(t *testing.T) {
	for _, tc := range []struct {
		name string
		r    Record
		q    Request
		s    Situation
		want string
	}{
		{"wrong state", recordInEachState()[Done], Request{Command: CommandReply, Text: "x"}, Situation{},
			"refused: a is done; reply is not possible now\nvalid now:\n  spindle status a"},
		{"wrong arguments", building(), Request{Command: CommandReply, Text: "x", Fresh: true}, Situation{NeededBy: []string{"b", "c"}},
			"refused: a is building; a session works, so --fresh needs --now\nvalid now:\n  spindle status a\n" +
				"  spindle task reply a \"<text>\" [[--fresh] --now]\n  spindle task add [--now] <dir>"},
		{"other tasks", published(), Request{Command: CommandCancel}, Situation{NeededBy: []string{"b", "c"}},
			"refused: a is merge_ready; needed by b, c\nvalid now:\n  spindle status a\n" +
				"  spindle task reply a \"<text>\" [--fresh]\n  spindle task approve a\n  spindle task add --now <dir>"},
		{"merging refuses reply", merging(), Request{Command: CommandReply, Text: "x"}, Situation{},
			"refused: a is merging; reply is not possible now\nvalid now:\n  spindle status a\n  spindle task approve a/<name>"},
		{"merging without accepted claim refuses reply", with(merging(), func(r *Record) { r.Accepted = "" }), Request{Command: CommandReply, Text: "x"}, Situation{},
			"refused: a is merging; reply is not possible now\nvalid now:\n  spindle status a"},
		{"wrong role", building(), Request{Command: CommandCancel, By: Builder}, Situation{},
			"refused: a is building; task cancel is for the user only\nvalid now:\n  spindle status a\n" +
				"  spindle task finish --report <file>\n  spindle task block \"<reason or question>\""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := Check(tc.r, tc.q, tc.s)
			if err == nil || err.Error() != tc.want {
				t.Errorf("got:\n%v\nwant:\n%s", err, tc.want)
			}
		})
	}
}
