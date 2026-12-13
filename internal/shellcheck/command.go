package shellcheck

import (
	"context"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/stanlrt/spindle/internal/cli"
	"github.com/stanlrt/spindle/internal/gitx"
	"github.com/stanlrt/spindle/internal/state"
)

const (
	maxInput = 1 << 20
	message  = "spindle: a run is active, so raw flock is refused: a forked child keeps the lock after its parent stops. Use: spindle run --exclusive <name> -- <cmd>"

	backgroundMessage = "spindle: a run is active, so a background or watcher command is refused here: it outlives the step and nothing reads its result. Use: spindle run --step <step> -- <cmd>, then spindle wait <job>"
	pipeMessage       = "spindle output is short; run it whole"
)

// Test seams: the input stream, the time budget and the run probe.
var (
	stdin     io.Reader = os.Stdin
	budget              = 200 * time.Millisecond
	activeRun           = runActive
	decoders  []CallDecoder
)

// Decoder extracts the shell command text from a harness hook payload; ok
// is false when the payload is not its harness's shape.
type Decoder func(payload []byte) (cmd string, ok bool)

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

// RegisterCallDecoder adds a harness adapter's call decoder.
func RegisterCallDecoder(d CallDecoder) {
	decoders = append(decoders, d)
}

// RegisterDecoder adds a decoder that yields only the command text.
func RegisterDecoder(d Decoder) {
	RegisterCallDecoder(func(p []byte) (Call, bool) {
		cmd, ok := d(p)
		return Call{Command: cmd}, ok
	})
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

// decode returns the command text of payload.
func decode(payload []byte) string {
	return decodeCall(payload).Command
}

// refusal returns the message that refuses call while a run is active, or ""
// when the call is allowed. A command that cannot be parsed is allowed.
func refusal(call Call) string {
	if hit, err := CallsFlock(call.Command); err == nil && hit {
		return message
	}
	if (call.Background || call.Watcher) && (call.Subagent || (!call.AgentKnown && !IsSpindleWait(call.Command))) {
		return backgroundMessage
	}
	if hit, err := PipesSpindleOutput(call.Command); err == nil && hit {
		return pipeMessage
	}
	return ""
}

// runActive reports whether the repo of the working directory has a run that
// has not finished.
func runActive() bool {
	repo, err := gitx.Open(".")
	if err != nil {
		return false
	}
	st, err := state.Active(repo.Root)
	if err != nil {
		return false
	}
	rs, err := st.Load()
	return err == nil && rs.Finished == nil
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
	call := decodeCall(payload)
	ctx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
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
