package fake

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/session"
)

// brokenEnv names the fault of the adapter in a test binary that plays a run
// of the contract.
const brokenEnv = "SPINDLE_FAKE_TEST_BROKEN"

// broken is an adapter with one fault.
type broken struct {
	session.Harness
	fault string
	// listed holds the ids that Find has returned.
	listed map[string]bool
	// before holds the id under which a resumed session began.
	before map[string]string
	// launched holds the folder of each session as its launch spelled it.
	launched map[string]string
	// wasIdle holds the ids that were idle when Stop was called.
	wasIdle map[string]bool
}

// The modes of TestContract, as go test names them.
const (
	plain     = "plain"
	listsLate = "lists_late"
	copies    = "copies_on_resume"
)

const (
	noFault = "none"
	// bareSubject makes a subject without its optional fields.
	bareSubject = "a bare subject"
	// brokenTimeout replaces the timeout of the contract, because many faults
	// are seen only when the time is up.
	brokenTimeout = 3 * time.Second
)

// faults names the part of the contract that must catch each fault, and a
// piece of what it says then.
var faults = []struct{ fault, mode, part, want string }{
	{"Start returns another spelling of the folder", plain, "a_started_session_is_found_and_works", "/work/.} for the folder"},
	{"OpenCommand names no session", plain, "a_started_session_is_found_and_works", `the open command "fake open" does not name`},
	{"Find ignores the folder", plain, "a_session_is_found_only_in_its_own_folder", "/work is found in /"},
	{"Find returns the path of its harness", plain, "a_folder_is_the_same_under_each_of_its_paths", "waited 0s for this: the harness lists what is live"},
	{"Send returns the folder of the launch", plain, "a_folder_is_the_same_under_each_of_its_paths", "Send turned"},
	{"Send returns the path of its harness", plain, "a_folder_is_the_same_under_each_of_its_paths", "Send turned"},
	{"Find returns one session", plain, "two_sessions_in_one_folder_are_both_found", "waited 0s for this: the harness lists what is live"},
	{"Stop ends every session of the folder", plain, "two_sessions_in_one_folder_are_both_found", "after the stop of its neighbour the session is ended"},
	{"Observe always says working", plain, "a_turn_that_ends_is_seen", "this: the turn ends; the session is working"},
	{"Find leaves out idle sessions", plain, "a_turn_that_ends_is_seen", "which waits for its next message"},
	{"Send takes an idle session", plain, "a_turn_that_ends_is_seen", "Send to a session that waits for its next message gave no error"},
	{"Stop leaves an idle session", plain, "a_turn_that_ends_is_seen", "has not ended: it is idle"},
	{"an idle session cannot be resumed", plain, "a_turn_that_ends_is_seen", "Send: the turn had ended"},
	{"a question looks like work", plain, "a_session_that_asks_needs_input", "this: the session needs input; the session is working"},
	{"Observe tells no question", plain, "a_session_that_asks_needs_input", `the detail is "", want the question`},
	{"Stop hides that a person runs the session", plain, "a_session_in_a_terminal_is_not_stopped", "Stop of a session in a terminal returned <nil>"},
	{"Stop does nothing", plain, "a_stopped_session_has_ended", "has not ended: it is"},
	{"Stop knows only what was listed", listsLate, "a_stopped_session_has_ended", "has not ended: it is"},
	{"Send starts nothing", plain, "a_stopped_session_can_be_resumed", "waited 0s for this: the harness lists what is live"},
	{"Send drops the text", plain, "a_stopped_session_can_be_resumed", "this: the session writes its environment; open"},
	{"a resumed session shows its commands the old id", copies, "a_stopped_session_can_be_resumed", "its commands see the session"},
	{"Send hides a refusal", plain, "a_live_or_unknown_session_is_not_resumed", "Send to a live session gave no error"},
	{"a refused Send starts a session", listsLate, "a_live_or_unknown_session_is_not_resumed", "after two refused messages Find returned"},
	{"Observe leaves out what is missing", plain, "an_unknown_session_is_missing", "want one missing and one working session"},
	{"a session ends with its caller", plain, "a_session_outlives_a_caller_that_is_killed", "waited 0s for this: the harness lists what is live"},
	{"SessionID knows nothing", plain, "a_command_knows_its_session", `its commands see the session ""`},
	{"Start drops the environment", plain, "a_command_knows_its_session", `its commands see SPINDLE_CONTRACT_VARIABLE=""`},
	{"a setup fault is an ordinary error", plain, "a_folder_that_is_not_set_up_is_refused", "want a *SetupError"},
	{"a refused Start starts a session", listsLate, "a_folder_that_is_not_set_up_is_refused", "a refused start left"},
	{"a failed poll looks like an answer", plain, "a_call_that_is_cancelled_fails", "Find returned [] and no error"},
	{"Stop hides that it was cancelled", plain, "a_call_that_is_cancelled_fails", "Stop returned no error"},
	{"Send hides that it was cancelled", plain, "a_call_that_is_cancelled_fails", "Send returned no error"},
	{"a resume that is cut off brings up a session later", plain, "a_call_that_is_cut_off_hides_no_session", "after a call that was cut off"},
	{"DecodeHook accepts everything", plain, "hook_payloads_are_read", "and no error"},
}

// The faults of a TestMain that leaves out a call.
const (
	noFakeMain     = "TestMain does not call fake.Main"
	noContractMain = "TestMain does not call sessiontest.Main"
)

func maybeBroken(h session.Harness) session.Harness {
	if fault := os.Getenv(brokenEnv); fault != "" {
		return broken{h, fault, map[string]bool{}, map[string]string{}, map[string]string{}, map[string]bool{}}
	}
	return h
}

func TestContractCatchesABrokenAdapter(t *testing.T) {
	for _, f := range faults {
		t.Run(f.fault, func(t *testing.T) {
			t.Parallel()
			wantFailure(t, f.fault, f.mode, f.part, f.want)
		})
	}
	// Without a fault the same parts pass in the same time.
	t.Run(noFault, func(t *testing.T) {
		t.Parallel()
		var modes, parts []string
		for _, f := range faults {
			modes, parts = append(modes, f.mode), append(parts, f.part)
		}
		if out, err := runContract(noFault, strings.Join(modes, "|"), strings.Join(parts, "|")); err != nil {
			t.Errorf("a healthy adapter fails: %v\n%s", err, out)
		}
	})
}

// TestGapsOfASubjectAreShown checks that a part which cannot run says so.
func TestGapsOfASubjectAreShown(t *testing.T) {
	parts := []string{
		"a_session_that_asks_needs_input",
		"a_session_in_a_terminal_is_not_stopped",
		"a_command_knows_its_session",
		"a_folder_that_is_not_set_up_is_refused",
	}
	out, err := runContract(bareSubject, plain, strings.Join(parts, "|"))
	if err != nil {
		t.Errorf("the run gives %v", err)
	}
	for _, part := range parts {
		if !strings.Contains(out, "--- SKIP: TestContract/plain/"+part) {
			t.Errorf("%s is not skipped:\n%s", part, out)
		}
	}
}

// TestForgottenMainIsNamed also shows that the test binary does not start
// itself again and again.
func TestForgottenMainIsNamed(t *testing.T) {
	const part = "a_session_outlives_a_caller_that_is_killed"
	wantFailure(t, noFakeMain, plain, part, "does TestMain call fake.Main?")
	wantFailure(t, noContractMain, plain, part, "does TestMain call sessiontest.Main?")
}

// wantFailure checks that the fault makes this part of the contract fail for
// the reason that is wanted.
func wantFailure(t *testing.T, fault, mode, part, want string) {
	t.Helper()
	out, err := runContract(fault, mode, part)
	failed := "--- FAIL: TestContract/" + mode + "/" + part
	if err == nil || !strings.Contains(out, failed) || !strings.Contains(out, want) {
		t.Errorf("with this fault: %s, the run gives %v without %q or without %q:\n%s", fault, err, failed, want, out)
	}
}

// runContract runs parts of the contract with the fault in a new process. mode
// and part are alternatives as go test takes them.
func runContract(fault, mode, part string) (string, error) {
	cmd := self("^TestContract$/^("+mode+")$/^("+part+")$", brokenEnv+"="+fault)
	cmd.Args = append(cmd.Args, "-test.v")
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// hasty starts sessions also after its caller has given up. The interface
// allows that, so the contract must end them.
type hasty struct{ session.Harness }

func (h hasty) Start(ctx context.Context, l session.Launch) (session.Ref, error) {
	r, err := h.Harness.Start(context.WithoutCancel(ctx), l)
	return r, errors.Join(err, ctx.Err())
}

func (h hasty) Send(ctx context.Context, r session.Ref, text string) (session.Ref, error) {
	next, err := h.Harness.Send(context.WithoutCancel(ctx), r, text)
	return next, errors.Join(err, ctx.Err())
}

func (b broken) Start(ctx context.Context, l session.Launch) (session.Ref, error) {
	if b.fault == "Start drops the environment" || b.fault == bareSubject {
		l.Env = nil
	}
	r, err := b.Harness.Start(ctx, l)
	b.launched[r.ID] = l.Dir
	switch {
	case b.fault == "Start returns another spelling of the folder":
		r.Dir += "/."
	case b.fault == "a session ends with its caller" && err == nil:
		err = b.Harness.Stop(ctx, r)
	case b.fault == "a setup fault is an ordinary error" && err != nil:
		err = errors.New(err.Error())
	case b.fault == "a refused Start starts a session" && err != nil:
		b.stray(l.Dir)
	}
	return r, err
}

// stray starts a session of which the caller learns nothing.
func (b broken) stray(dir string) {
	if _, err := b.Harness.Start(context.Background(), session.Launch{Dir: dir, Prompt: "stray"}); err != nil {
		panic(err)
	}
}

func (b broken) OpenCommand(r session.Ref) string {
	if b.fault == "OpenCommand names no session" {
		return "fake open"
	}
	return b.Harness.OpenCommand(r)
}

func (b broken) Find(ctx context.Context, dir string) ([]session.Ref, error) {
	if b.fault == "Find ignores the folder" {
		dir = strings.TrimSuffix(strings.TrimSuffix(dir, "-2"), "/sub")
	}
	refs, err := b.Harness.Find(ctx, dir)
	for i, r := range refs {
		b.listed[r.ID] = true
		if b.fault == "Find returns the path of its harness" {
			refs[i].Dir = resolve(r.Dir)
		}
	}
	switch {
	case b.fault == "a failed poll looks like an answer":
		err = nil
	case b.fault == "Find returns one session" && len(refs) > 1:
		refs = refs[:1]
	case b.fault == "Find leaves out idle sessions":
		refs = slices.DeleteFunc(refs, func(r session.Ref) bool { return b.is(ctx, r, session.Idle) })
	}
	return refs, err
}

func (b broken) is(ctx context.Context, r session.Ref, state session.State) bool {
	got, err := b.Harness.Observe(ctx, []session.Ref{r})
	return err == nil && got[r].State == state
}

func (b broken) Observe(ctx context.Context, refs []session.Ref) (map[session.Ref]session.Observation, error) {
	got, err := b.Harness.Observe(ctx, refs)
	for r, o := range got {
		switch {
		case b.fault == "Observe always says working",
			b.fault == "a question looks like work" && o.State == session.NeedsInput:
			got[r] = session.Observation{State: session.Working}
		case b.fault == "Observe tells no question":
			got[r] = session.Observation{State: o.State}
		case b.fault == "Observe leaves out what is missing" && o.State == session.Missing:
			delete(got, r)
		}
	}
	return got, err
}

func (b broken) Send(ctx context.Context, r session.Ref, text string) (session.Ref, error) {
	switch {
	case b.fault == "Send starts nothing":
		return r, nil
	case b.fault == "a resume that is cut off brings up a session later":
		if end, ok := ctx.Deadline(); ok && time.Until(end) < time.Second {
			<-ctx.Done()
			time.AfterFunc(200*time.Millisecond, func() { b.stray(r.Dir) })
			return r, ctx.Err()
		}
	case b.fault == "Send drops the text":
		text = ""
	case b.fault == "Send takes an idle session" && b.is(ctx, r, session.Idle):
		return r, nil
	case b.fault == "an idle session cannot be resumed" && b.wasIdle[r.ID]:
		return r, errors.New("the turn had ended")
	}
	next, err := b.Harness.Send(ctx, r, text)
	switch {
	case b.fault == "Send hides a refusal",
		b.fault == "Send hides that it was cancelled" && ctx.Err() != nil:
		return r, nil
	case b.fault == "a refused Send starts a session" && err != nil:
		b.stray(r.Dir)
	case b.fault == "Send returns the folder of the launch":
		next.Dir = b.launched[r.ID]
		b.launched[next.ID] = next.Dir
	case b.fault == "Send returns the path of its harness":
		next.Dir = resolve(next.Dir)
	}
	b.before[next.ID] = r.ID
	return next, err
}

func (b broken) Stop(ctx context.Context, r session.Ref) error {
	b.wasIdle[r.ID] = b.wasIdle[r.ID] || b.is(ctx, r, session.Idle)
	switch {
	case b.fault == "Stop does nothing",
		b.fault == "Stop leaves an idle session" && b.wasIdle[r.ID],
		b.fault == "Stop knows only what was listed" && !b.listed[r.ID]:
		return nil
	case b.fault == "Stop ends every session of the folder":
		refs, err := b.Harness.Find(ctx, r.Dir)
		for _, other := range refs {
			err = errors.Join(err, b.Harness.Stop(ctx, other))
		}
		return err
	}
	err := b.Harness.Stop(ctx, r)
	if b.fault == "Stop hides that a person runs the session" && errors.Is(err, session.ErrInTerminal) ||
		b.fault == "Stop hides that it was cancelled" && ctx.Err() != nil {
		return nil
	}
	return err
}

func (b broken) SessionID(getenv func(string) string) string {
	if b.fault == "SessionID knows nothing" {
		return ""
	}
	id := b.Harness.SessionID(getenv)
	if b.fault == "a resumed session shows its commands the old id" && b.before[id] != "" {
		return b.before[id]
	}
	return id
}

func (b broken) DecodeHook(event string, payload []byte) (session.HookInput, error) {
	in, err := b.Harness.DecodeHook(event, payload)
	if b.fault == "DecodeHook accepts everything" {
		err = nil
	}
	return in, err
}
