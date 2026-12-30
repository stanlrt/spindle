package trunk

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
)

// ErrNoAnswer means that the server could not be reached or did not say what
// it did. The same call may succeed later.
var ErrNoAnswer = errors.New("no answer from the server")

// RefusedError means that the server answered and said no. Trying again does
// not help.
type RefusedError struct {
	// Reason is the answer of the server.
	Reason string
	// Branch carries the commit on the remote instead, so that a pull request
	// can bring it to trunk. It is empty when there is no such branch.
	Branch string
}

func (e *RefusedError) Error() string { return "the server refused: " + e.Reason }

// HookError means that a hook of the user stopped git before the server heard
// of the push.
type HookError struct{ Hook, Reason string }

func (e *HookError) Error() string {
	return "the " + e.Hook + " hook of this repository stopped the push: " + e.Reason
}

// serverEnv is for the commands that talk to the server. Their messages are
// read, so they must be in English, and nobody is there to type a password.
var serverEnv = []string{"LC_ALL=C", "GIT_TERMINAL_PROMPT=0"}

// server runs a git command that talks to the remote. The error is a
// *RefusedError or ErrNoAnswer.
func (t *Trunk) server(ctx context.Context, args ...string) ([]byte, error) {
	out, err := t.repo.Run(ctx, serverEnv, args...)
	return out, explain(ctx, err)
}

// explain tells a refusal from a server that gave no answer.
func explain(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	if words := gitWords(err); ctx.Err() == nil && denied.MatchString(words) {
		return &RefusedError{Reason: words}
	}
	return fmt.Errorf("%w: %w", ErrNoAnswer, err)
}

// denied matches the words of git for a server that knows who asks, or wants
// to, and lets nobody in. Unknown words count as no answer.
var denied = regexp.MustCompile(`returned error: 40[13]|HTTP 40[13]|Authentication failed|could not read (Username|Password)|` +
	`Permission to .* denied|Permission denied \(|Host key verification failed|Repository not found|repository '.*' not found`)

var exitStatus = regexp.MustCompile(`^.*?: exit status \d+: `)

// gitWords returns what git itself said in an error of gitx.
func gitWords(err error) string { return exitStatus.ReplaceAllString(err.Error(), "") }

// stoppedByHook tells whether a hook of the user ended a push. Git has no words
// of its own for that. The caller has seen that no ref was reported.
func (t *Trunk) stoppedByHook(ctx context.Context, err error) bool {
	if ctx.Err() != nil || !strings.Contains(err.Error(), "failed to push some refs") {
		return false
	}
	hook, pathErr := t.repo.Git(ctx, "rev-parse", "--git-path", "hooks/pre-push")
	if pathErr != nil {
		return false
	}
	if !filepath.IsAbs(hook) {
		hook = filepath.Join(t.repo.Root, hook)
	}
	info, statErr := os.Stat(hook)
	return statErr == nil && (runtime.GOOS == "windows" || info.Mode()&0o111 != 0)
}

// pause waits before a new try, a little longer each time. Commands of another
// process hold a lock only for a moment.
func pause(ctx context.Context, try int) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(200 * time.Millisecond << try):
		return nil
	}
}
