//go:build !unix

package jobs

import (
	"context"
	"errors"
	"time"
)

// RunBounded needs a unix process group to stop the command and its children
// together, so it refuses to run elsewhere.
func RunBounded(ctx context.Context, argv, env []string, stdin []byte, timeout time.Duration) ([]byte, error) {
	return nil, errors.New("jobs: bounded run needs a unix process group")
}
