// Package claude runs sessions of Claude Code as its background sessions,
// through the commands of the claude program. A supervisor of Claude Code
// hosts them, so they outlive every caller.
//
// The rules here were observed with version 2.1.358. Where one was not, its
// comment says so.
package claude

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/stanlrt/spindle/internal/atomicfile"
	"github.com/stanlrt/spindle/internal/gitx"
	"github.com/stanlrt/spindle/internal/session"
)

// Name is the name of the harness in a Ref.
const Name = "claude-code"

// New returns the adapter for the claude program on the PATH.
func New() session.Harness { return newHarness("claude") }

func newHarness(program string) *harness {
	return &harness{
		program: program, limit: time.Minute, settle: 10 * time.Second, attach: 30 * time.Second,
		stopping: 5 * time.Second, closing: 10 * time.Second, poll: 200 * time.Millisecond,
	}
}

type harness struct {
	program string
	// limit ends a command of claude that gives no answer. With it, every call
	// ends by itself, also where the caller has set no deadline.
	limit time.Duration
	// settle is how long a session must be seen idle before its turn counts as
	// ended. A session that starts is idle too until it reads its prompt. That
	// took half a second in the trials, which left out the user's settings,
	// hooks and plugins. With slow ones it may take longer than settle, and
	// then Idle means that the session has not begun yet.
	settle time.Duration
	// attach is how long the process of a new or resumed session may take to
	// appear in the list. It took up to a second in the trials.
	attach time.Duration
	// stopping is how long a session may take to end after a stop command, and
	// closing how long a resume is tried again while the old process ends.
	stopping, closing time.Duration
	poll              time.Duration

	mu sync.Mutex
	// idle holds since when each session was idle at every look. A new process
	// begins again, so it calls a session idle too late and never too early.
	idle map[string]time.Time
}

// maxPrompt is the longest prompt in bytes. Claude Code takes it as an
// argument, and Linux allows 128 KiB for one, with its end mark.
const maxPrompt = 128<<10 - 1

// opening stands in front of every prompt, so that none begins like an option,
// is one word that names a command of claude, or begins with the / or ! that
// mean something in its prompt box. What --bg does with such a text was not
// tried. A plain first line with more lines below it was.
const opening = "This message comes from spindle:\n\n"

// started is the first line that a launch prints. The id is the short one.
var started = regexp.MustCompile(`(?m)^backgrounded · ([0-9a-f]{8})\b`)

// Start implements session.Harness. The Ref comes with an error when the
// session is there and has no process yet. A launch that is cut off may show
// its session a moment later: a new one was listed within 0.2 seconds.
func (h *harness) Start(ctx context.Context, l session.Launch) (session.Ref, error) {
	prompt, err := argument(l.Prompt)
	if err != nil {
		return session.Ref{}, err
	}
	config, err := settings(ctx, l.Dir, l.Env)
	if err != nil {
		return session.Ref{}, err
	}
	args := []string{"--bg"}
	for _, option := range [][2]string{{"--name", l.Name}, {"--model", l.Model}, {"--permission-mode", l.Permission}, {"--settings", config}} {
		if option[1] != "" {
			args = append(args, option[0], option[1])
		}
	}
	out, _, err := h.run(ctx, l.Dir, append(args, prompt)...)
	if err != nil {
		return session.Ref{}, err
	}
	m := started.FindStringSubmatch(out)
	if m == nil {
		return session.Ref{}, fmt.Errorf("claude --bg names no session; it printed: %s", oneLine(out))
	}
	var x row
	err = h.watch(ctx, func(rows []row) bool {
		if i := slices.IndexFunc(rows, func(x row) bool { return x.Kind == background && x.ID == m[1] }); i >= 0 {
			x = rows[i]
		}
		return x.PID != 0
	})
	if x.SessionID == "" {
		return session.Ref{}, fmt.Errorf("claude started session %s and does not list it: %w", m[1], err)
	}
	r := session.Ref{Harness: Name, ID: x.SessionID, Dir: l.Dir}
	if err != nil {
		return r, fmt.Errorf("claude started session %s and lists no process for it: %w", r.ID, err)
	}
	return r, nil
}

// fiveSeconds moves a shell command of the main agent to the background after
// five seconds. For the sessions of spindle it overrides a value of the user.
// Subagents need other variables, which were not tried together with this one.
var fiveSeconds = map[string]string{"CLAUDE_CODE_AUTO_BACKGROUND_TIMEOUT_MS": "5000"}

// settings writes the settings of a launch and returns their file. They hold
// its environment, because a session has the environment of the command that
// started the supervisor, which may be the launch of another one.
//
// A resume reads the settings again, perhaps days later. So the file has a name
// that depends only on its content, lies in the git folder that all worktrees
// share, and stays. Claude Code also takes the text itself, but by the text of
// the program that needs a file in the temp folder, and no resume was tried.
func settings(ctx context.Context, dir string, env map[string]string) (string, error) {
	all := maps.Clone(fiveSeconds)
	maps.Copy(all, env)
	data, err := json.Marshal(map[string]any{"env": all})
	if err != nil {
		return "", err
	}
	common, err := (&gitx.Repo{Root: dir}).Git(ctx, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return "", fmt.Errorf("find the place for the settings of a session: %w", err)
	}
	folder := filepath.Join(filepath.FromSlash(common), "spindle", "claude")
	if err := os.MkdirAll(folder, 0o755); err != nil {
		return "", err
	}
	name := fmt.Sprintf("settings-%x.json", sha256.Sum256(data))
	// The values may be secret.
	return filepath.Join(folder, name), atomicfile.Write(folder, name, data, 0o600)
}

// argument returns a text as claude takes it.
func argument(text string) (string, error) {
	if strings.TrimSpace(text) == "" {
		return "", errors.New("the prompt for claude is empty")
	}
	if most := maxPrompt - len(opening); len(text) > most {
		return "", fmt.Errorf("the prompt has %d bytes, and claude takes at most %d; put the text into a file and name it in the prompt", len(text), most)
	}
	return opening + text, nil
}

// Send implements session.Harness. Claude Code keeps the options of a session
// that has ended, but only for a resume without any. Else, and while the
// session lives, it starts a copy without its settings, so its hooks and
// limits may be missing.
//
// Until the process of a resumed session appears, its row says that it has
// ended, and nobody can see it come up. So when the outcome is not the one that
// is wanted, or not known, Send waits for what comes up and stops it, also
// after the end of ctx.
func (h *harness) Send(ctx context.Context, r session.Ref, text string) (session.Ref, error) {
	prompt, err := argument(text)
	if err != nil {
		return session.Ref{}, err
	}
	before, err := h.list(ctx)
	if err != nil {
		return session.Ref{}, err
	}
	switch x, ok := find(before, r.ID); {
	case !ok:
		return session.Ref{}, fmt.Errorf("claude does not know session %s", r.ID)
	case x.live():
		return session.Ref{}, fmt.Errorf("session %s has not ended; stop it first", r.ID)
	}
	err = h.resume(ctx, r, prompt)
	if setup := (*session.SetupError)(nil); errors.As(err, &setup) {
		return session.Ref{}, err // Nothing has started.
	}
	if err != nil {
		return session.Ref{}, fmt.Errorf("%w; %w", err, h.undo(ctx, r, before))
	}
	return r, nil
}

// resume returns nil when the session goes on and has a process.
func (h *harness) resume(ctx context.Context, r session.Ref, prompt string) error {
	var out string
	for end := time.Now().Add(h.closing); ; {
		stdout, stderr, err := h.run(ctx, r.Dir, "--resume", r.ID, "--bg", prompt)
		out = stdout + "\n" + stderr
		// Only read in the program: the process of the session may need a moment
		// to end after its stop.
		if strings.Contains(out, "still shutting down") && time.Now().Before(end) {
			if err := wait(ctx, h.closing/10); err != nil {
				return err
			}
			continue
		}
		if err != nil {
			return err
		}
		break
	}
	// The note of a copy has many wordings, and the program holds more notes
	// than were seen. So only the one of success counts.
	if !strings.Contains(out, "woke session "+shortID(r.ID)) {
		return fmt.Errorf("claude did not say that it woke session %s; it printed: %s", r.ID, oneLine(out))
	}
	err := h.watch(ctx, func(rows []row) bool {
		return slices.ContainsFunc(rows, func(x row) bool { return x.SessionID == r.ID && x.PID != 0 })
	})
	if err != nil {
		return fmt.Errorf("claude lists no process for session %s after its resume: %w", r.ID, err)
	}
	return nil
}

// undo stops every session that a resume has started: each new one in the
// folder, which is a copy, or else the resumed one. It returns what became of
// them. The caller may have given up, but no session must live on because of
// that.
func (h *harness) undo(ctx context.Context, r session.Ref, before []row) error {
	ctx = context.WithoutCancel(ctx)
	copied := func(x row) bool {
		_, known := find(before, x.SessionID)
		return x.Kind == background && !known && sameDir(x.Dir, r.Dir)
	}
	resumed := func(x row) bool { return x.Kind == background && x.SessionID == r.ID }
	var found []row
	err := h.watch(ctx, func(rows []row) bool {
		for _, x := range rows {
			if copied(x) && x.live() {
				found = append(found, x)
			}
		}
		if len(found) > 0 {
			return true
		}
		if i := slices.IndexFunc(rows, func(x row) bool { return resumed(x) && x.live() }); i >= 0 {
			found = []row{rows[i]}
			return true
		}
		return false
	})
	if err != nil {
		return fmt.Errorf("no session came up after that: %w", err)
	}
	var errs []error
	for _, x := range found {
		if err := h.stop(ctx, x.SessionID); err != nil {
			errs = append(errs, fmt.Errorf("session %s came up, and spindle could not stop it: %w", x.SessionID, err))
		} else {
			errs = append(errs, fmt.Errorf("session %s came up, and spindle stopped it", x.SessionID))
		}
	}
	return errors.Join(errs...)
}

// watch looks at the list until seen returns true. A look that fails is
// repeated. The error says why it gave up.
func (h *harness) watch(ctx context.Context, seen func([]row) bool) error {
	for end := time.Now().Add(h.attach); ; {
		rows, err := h.list(ctx)
		if err == nil && seen(rows) {
			return nil
		}
		if time.Now().After(end) {
			if err == nil {
				err = fmt.Errorf("waited %s", h.attach)
			}
			return err
		}
		if err := wait(ctx, h.poll); err != nil {
			return err
		}
	}
}

// Stop implements session.Harness. It ends the session and not a command that
// the session left in the background: that one runs on and can still write.
func (h *harness) Stop(ctx context.Context, r session.Ref) error { return h.stop(ctx, r.ID) }

// stopTries is how often the stop command is run before Stop gives up.
const stopTries = 3

func (h *harness) stop(ctx context.Context, id string) error {
	begin, tries := time.Now(), 0
	var asked time.Time
	var failed error // of the last stop command
	for {
		rows, err := h.list(ctx)
		if err != nil {
			return err
		}
		x, ok := find(rows, id)
		switch {
		case !ok || !x.live():
			return nil
		case x.Kind != background:
			return session.ErrInTerminal
		case x.PID == 0 && time.Since(time.UnixMilli(x.StartedAt)) < h.attach && time.Since(begin) < h.attach:
			// It is starting. Whether a stop reaches it now is not known.
		case tries > 0 && time.Since(asked) < h.stopping:
		case tries == stopTries && failed != nil:
			return fmt.Errorf("session %s has not ended: %w", id, failed)
		case tries == stopTries:
			return fmt.Errorf("session %s has not ended, although claude stop %s reported success %d times", id, x.ID, tries)
		default:
			_, _, failed = h.run(ctx, "", "stop", x.ID)
			tries, asked = tries+1, time.Now()
		}
		if err := wait(ctx, h.poll); err != nil {
			return err
		}
	}
}

func wait(ctx context.Context, d time.Duration) error {
	select {
	case <-time.After(d):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// OpenCommand implements session.Harness. The launch names the session to the
// user by this short id. With another config folder, claude does not find it.
func (h *harness) OpenCommand(r session.Ref) string {
	command := "claude attach " + shortID(r.ID)
	if dir := os.Getenv("CLAUDE_CONFIG_DIR"); dir != "" {
		command = "CLAUDE_CONFIG_DIR='" + strings.ReplaceAll(dir, "'", `'\''`) + "' " + command
	}
	return command
}

func shortID(id string) string { return id[:min(8, len(id))] }

// SessionID implements session.Harness.
func (h *harness) SessionID(getenv func(string) string) string {
	return getenv("CLAUDE_CODE_SESSION_ID")
}

// nested are the variables that Claude Code gives to the commands of a
// session. When spindle itself runs in one, a session that it starts is not a
// part of it. The list is the environment of such a command in version 2.1.358
// without what the user had set, and CLAUDE_JOB_DIR, which the program names
// for background sessions. A variable that is not in it stays, because it may
// be the user's, such as a login or a setting.
var nested = []string{
	"AI_AGENT",
	"CLAUDECODE",
	"CLAUDE_CODE_BRIDGE_SESSION_ID",
	"CLAUDE_CODE_CHILD_NOTES_DIR",
	"CLAUDE_CODE_CHILD_SESSION",
	"CLAUDE_CODE_ENTRYPOINT",
	"CLAUDE_CODE_EXECPATH",
	"CLAUDE_CODE_MESSAGING_SOCKET",
	"CLAUDE_CODE_MESSAGING_TOKEN",
	"CLAUDE_CODE_PERSONS_COREDUMP_FILTER",
	"CLAUDE_CODE_SESSION_ATTENDED",
	"CLAUDE_CODE_SESSION_ID",
	"CLAUDE_CODE_STARTER_READS_FOLDER_SETTINGS",
	"CLAUDE_EFFORT",
	"CLAUDE_JOB_DIR",
	"CLAUDE_PID",
}

// run runs claude in dir and returns what it printed to its two outputs. The
// error is a *session.SetupError if only the user can remove its cause.
func (h *harness) run(ctx context.Context, dir string, args ...string) (stdout, stderr string, err error) {
	// The supervisor that a launch starts may keep the outputs open. Files let
	// it, while pipes would make this call wait.
	var files [2]*os.File
	for i := range files {
		if files[i], err = os.CreateTemp("", "spindle-claude-"); err != nil {
			return "", "", err
		}
		defer os.Remove(files[i].Name())
		defer files[i].Close()
	}
	limited, cancel := context.WithTimeout(ctx, h.limit)
	defer cancel()
	cmd := exec.CommandContext(limited, h.program, args...)
	cmd.Dir = dir
	cmd.Env = slices.DeleteFunc(cmd.Environ(), func(v string) bool {
		name, _, _ := strings.Cut(v, "=")
		return slices.Contains(nested, name) || name == "FORCE_COLOR" // The output is read here.
	})
	cmd.Stdout, cmd.Stderr = files[0], files[1]
	runErr := cmd.Run()
	var texts [2]string
	for i, f := range files {
		// The program has moved the shared offset.
		data, err := io.ReadAll(io.NewSectionReader(f, 0, 1<<62))
		if err != nil {
			return "", "", err
		}
		texts[i] = string(data)
	}
	stdout, stderr = texts[0], texts[1]
	switch {
	case ctx.Err() != nil:
		err = fmt.Errorf("claude %s: %w", args[0], ctx.Err())
	case limited.Err() != nil:
		err = fmt.Errorf("claude %s gave no answer within %s", args[0], h.limit)
	case errors.Is(runErr, exec.ErrNotFound):
		err = &session.SetupError{Reason: "Claude Code is not installed, or not on the PATH", Fix: "install it, or add its folder to the PATH"}
	case runErr != nil && strings.Contains(stderr, "Workspace not trusted"):
		err = untrusted(mainCheckout(ctx, dir))
	case runErr != nil:
		err = fmt.Errorf("claude %s: %w: %s", args[0], runErr, oneLine(stdout+" "+stderr))
	}
	return stdout, stderr, err
}

// oneLine keeps an error on one line.
func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }
