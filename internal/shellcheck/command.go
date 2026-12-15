package shellcheck

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"time"

	"github.com/stanlrt/spindle/internal/cli"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/runbind"
	"github.com/stanlrt/spindle/internal/state"
)

const (
	maxInput = 1 << 20
	// flockRefused starts every raw flock refusal; flockMessage ends it when
	// the command cannot be rewritten (see flockRefusal).
	flockRefused = "spindle: a run is active, so raw flock is refused: a forked child keeps the lock after its parent stops. Use: spindle run --exclusive "
	flockMessage = flockRefused + "<absolute lock path> -- <cmd>"

	backgroundMessage = "spindle: a run is active, so a background or watcher command is refused here: it outlives the step and nothing reads its result. Use: spindle run --step <step> -- <cmd>, then spindle wait <job>"
	pipeMessage       = "spindle output is short; run it whole"
)

// Test seams: the input stream, the time budget and the run probe.
var (
	stdin     io.Reader = os.Stdin
	budget              = 200 * time.Millisecond
	activeRun           = runActive
	decoders  []CallDecoder

	agentDecoders []agentDecoder
)

// AgentDecoder extracts the step id of an agent call (the first line of the
// subagent prompt) from a harness hook payload; ok is false when the payload
// is not its harness's agent-call shape.
type AgentDecoder func(payload []byte) (step string, ok bool)

type agentDecoder struct {
	harness string
	decode  AgentDecoder
}

// RegisterAgentDecoder adds a harness adapter's agent-call decoder, as
// RegisterCallDecoder does for shell calls. A decoder whose function is
// already registered is not added again.
func RegisterAgentDecoder(harness string, d func(payload []byte) (step string, ok bool)) {
	p := reflect.ValueOf(d).Pointer()
	for _, e := range agentDecoders {
		if reflect.ValueOf(e.decode).Pointer() == p {
			return
		}
	}
	agentDecoders = append(agentDecoders, agentDecoder{harness: harness, decode: d})
}

// decodeAgent returns the first accepting agent decoder's step and harness.
func decodeAgent(payload []byte) (step, harness string, ok bool) {
	for _, d := range agentDecoders {
		if step, ok := d.decode(payload); ok {
			return step, d.harness, true
		}
	}
	return "", "", false
}

// writeDispatch records that the harness dispatched step's agent, when step
// is a running agent step of the bound run. The first fact of an attempt
// stays. Every error is ignored: the hook fails open.
func writeDispatch(step, harness string) {
	step = strings.TrimSpace(step)
	root, ok, _ := runbind.Find(".")
	if !ok || step == "" {
		return
	}
	st, err := state.Active(root)
	if err != nil {
		return
	}
	rs, err := st.Load()
	if err != nil {
		return
	}
	rec := rs.Steps[step]
	if rec == nil || rec.Kind != model.StepKindAgent || rec.State != state.StepRunning {
		return
	}
	path := st.DispatchPath(step, rec.Attempt)
	data, err := json.Marshal(map[string]string{
		"dispatched": time.Now().UTC().Format(time.RFC3339),
		"harness":    harness,
	})
	if err != nil {
		return
	}
	dir := filepath.Dir(path)
	if os.MkdirAll(dir, 0o755) != nil {
		return
	}
	sweepDispatchTemps(dir)
	tmp, err := os.CreateTemp(dir, ".dispatch-*")
	if err != nil {
		return
	}
	defer os.Remove(tmp.Name())
	_, werr := tmp.Write(data)
	if cerr := tmp.Close(); werr != nil || cerr != nil {
		return
	}
	// Link fails when the fact exists, so the first dispatch time stays.
	_ = os.Link(tmp.Name(), path)
}

// sweepDispatchTemps removes the temp files of dispatch writes that a budget
// or a process exit cut short before their deferred Remove ran. Only
// files older than a minute go, so a write in progress is never removed.
func sweepDispatchTemps(dir string) {
	stale, _ := filepath.Glob(filepath.Join(dir, ".dispatch-*"))
	for _, p := range stale {
		if fi, err := os.Stat(p); err == nil && time.Since(fi.ModTime()) > time.Minute {
			_ = os.Remove(p)
		}
	}
}

// Call is one shell tool call of the agent: the command text and what the
// harness says about how and by whom it runs. AgentKnown is false when the
// harness cannot tell a subagent from the controller.
type Call struct {
	Command                                   string
	Background, Watcher, Subagent, AgentKnown bool
}

// CallDecoder extracts a Call from a harness hook payload; ok is false when
// the payload is not its harness's shape.
type CallDecoder func(payload []byte) (call Call, ok bool)

// RegisterCallDecoder adds a harness adapter's call decoder. A decoder whose
// function is already registered is not added again, so a harness install
// that runs twice keeps one decoder. Identity is the function's code, so two
// closures made from one literal count as one decoder.
func RegisterCallDecoder(d CallDecoder) {
	p := reflect.ValueOf(d).Pointer()
	for _, e := range decoders {
		if reflect.ValueOf(e).Pointer() == p {
			return
		}
	}
	decoders = append(decoders, d)
}

// decodeCall returns the first accepting decoder's call, else the payload
// itself as the command of a call with no caller information.
func decodeCall(payload []byte) Call {
	for _, d := range decoders {
		if call, ok := d(payload); ok {
			return call
		}
	}
	return Call{Command: string(payload)}
}

// DecodeCall returns the call that the registered decoders read from payload,
// or the payload as a bare command.
func DecodeCall(payload []byte) Call {
	return decodeCall(payload)
}

// refusal returns the message that refuses call while a run is active, or ""
// when the call is allowed. A command that cannot be parsed is allowed.
func refusal(call Call) string {
	if hit, err := CallsFlock(call.Command); err == nil && hit {
		return flockRefusal(call.Command)
	}
	if (call.Background || call.Watcher) && (call.Subagent || (!call.AgentKnown && !IsSpindleWait(call.Command))) {
		return backgroundMessage
	}
	if hit, err := PipesSpindleOutput(call.Command); err == nil && hit {
		return pipeMessage
	}
	return ""
}

// flockRefusal returns the refusal of a raw flock command: it names the
// rewritten spindle run command when RewriteFlock can rewrite cmd, else the
// general form with an absolute lock path.
func flockRefusal(cmd string) string {
	if rewritten, path, ok := RewriteFlock(cmd); ok {
		return flockRefused + shellQuote(path) + " -- " + rewritten
	}
	return flockMessage
}

// runActive reports whether the run of the working directory's repo, or else
// the run bound to the caller, has not finished, in the order runbind.Find
// checks them. Find returns only a run that exists and is unfinished. No repo
// run and no binding mean no active run.
func runActive() bool {
	_, ok, _ := runbind.Find(".")
	return ok
}

// CheckShellCommand is `spindle check-shell`: it reads stdin (at most 1 MB),
// decodes it with the first decoder that accepts it (else treats it as the
// command text), and exits 2 with the message on stderr when the call is
// refused (see refusal) and a run is active. Every error exits 0.
func CheckShellCommand() cli.Command {
	return cli.Command{
		Name:    "check-shell",
		Summary: "pre-tool hook: refuse raw flock, subagent background commands and truncated spindle output while a run is active",
		Run:     checkShellMain,
	}
}

func checkShellMain(ctx context.Context, _ []string, _, stderr io.Writer) int {
	payload, err := io.ReadAll(io.LimitReader(stdin, maxInput+1))
	if err != nil || len(payload) > maxInput {
		return 0
	}
	ctx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	if step, harness, ok := decodeAgent(payload); ok {
		done := make(chan struct{})
		go func() { defer close(done); writeDispatch(step, harness) }()
		select {
		case <-done:
		case <-ctx.Done():
		}
		return 0
	}
	call := decodeCall(payload)
	probe := activeRun
	refuse := make(chan string, 1)
	go func() {
		if msg := refusal(call); msg != "" && probe() {
			refuse <- msg
			return
		}
		refuse <- ""
	}()
	select {
	case msg := <-refuse:
		if msg != "" {
			fmt.Fprintln(stderr, msg)
			return 2
		}
	case <-ctx.Done():
	}
	return 0
}
