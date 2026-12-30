//go:build !unix

package gate

import (
	"context"
	"errors"
)

// Run is Runner's. Without a session it could not end a command together with
// its children, so it refuses.
func (Shell) Run(context.Context, Command) (Exit, error) {
	return Exit{}, errors.New("gate: running a command needs a unix session")
}
