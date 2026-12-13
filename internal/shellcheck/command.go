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
)

// Test seams: the input stream, the time budget and the run probe.
var (
	stdin     io.Reader = os.Stdin
	budget              = 200 * time.Millisecond
	activeRun           = runActive
	decoders  []Decoder
)

// Decoder extracts the shell command text from a harness hook payload; ok
// is false when the payload is not its harness's shape.
type Decoder func(payload []byte) (cmd string, ok bool)

// RegisterDecoder adds a harness adapter's payload decoder.
func RegisterDecoder(d Decoder) {
	decoders = append(decoders, d)
}

// decode returns the command text of payload: the first accepting decoder's
// result, else the payload itself.
func decode(payload []byte) string {
	for _, d := range decoders {
		if cmd, ok := d(payload); ok {
			return cmd
		}
	}
	return string(payload)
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
// command text), and exits 2 with the message on stderr when CallsFlock is
// true and a run is active. Every error exits 0.
func CheckShellCommand() cli.Command {
	return cli.Command{
		Name:    "check-shell",
		Summary: "pre-tool hook: refuse raw flock while a run is active",
		Run:     checkShellMain,
	}
}

func checkShellMain(ctx context.Context, _ []string, _, stderr io.Writer) int {
	payload, err := io.ReadAll(io.LimitReader(stdin, maxInput+1))
	if err != nil || len(payload) > maxInput {
		return 0
	}
	cmd := decode(payload)
	ctx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	probe := activeRun
	refuse := make(chan bool, 1)
	go func() {
		hit, err := CallsFlock(cmd)
		refuse <- err == nil && hit && probe()
	}()
	select {
	case yes := <-refuse:
		if yes {
			fmt.Fprintln(stderr, message)
			return 2
		}
	case <-ctx.Done():
	}
	return 0
}
