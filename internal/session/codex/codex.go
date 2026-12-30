// Package codex runs sessions of the Codex CLI (`codex exec --json`) under
// spindle's plain job supervisor (`__supervise --plain`), so every session
// survives the death of its caller without participating in `spindle run`
// admission or cost recording.
//
// Trusted session and job state lives under `<git-common-dir>/spindle/codex/<hash>/`
// (mode 0700), outside the agent-writable worktree, so a sandboxed agent cannot
// escalate its own permission mode or environment on Send and `git clean -fdx`
// cannot drop live session state.
//
// The rules here follow the empirical trials with codex-cli 0.177.4. Items
// that could not be observed because bubblewrap cannot start user namespaces
// on the trial host are marked in comments.
package codex

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/stanlrt/spindle/internal/flock"
	"github.com/stanlrt/spindle/internal/jobs"
	"github.com/stanlrt/spindle/internal/session"
)

// Name is the name of the harness in a Ref.
const Name = "codex"

// New returns the adapter for the codex program on the PATH.
func New() session.Harness { return newHarness("codex") }

func newHarness(program string) *harness {
	return &harness{
		program:      program,
		limit:        time.Minute,
		startTimeout: time.Minute,
		stopTimeout:  15 * time.Second,
		poll:         25 * time.Millisecond,
	}
}

type harness struct {
	program string
	// limit bounds one-shot CLI checks (--version, sandbox) that give no answer.
	limit time.Duration
	// startTimeout bounds waiting for `thread.started` after launching codex exec.
	startTimeout time.Duration
	// stopTimeout bounds waiting for a stopped supervisor to finish recording exit.
	stopTimeout time.Duration
	poll        time.Duration
	// supervisor builds the detached supervisor command for jobs.Start. Nil
	// re-executes the current spindle binary with `__supervise --plain`; tests
	// override it.
	supervisor func(jobsDir, id string) (*exec.Cmd, error)
}

// maxPrompt is the longest prompt in bytes. Codex takes it as a command-line
// argument, and Linux allows 128 KiB for one, including its NUL terminator.
const maxPrompt = 128<<10 - 1

// opening stands in front of every prompt so that no prompt starts with `-`
// and looks like a CLI flag.
const opening = "This message comes from spindle:\n\n"

// lockWait bounds acquiring the per-directory send lock during Send.
const lockWait = 10 * time.Second

// defaultSandbox is the Codex sandbox mode when Launch.Permission is empty.
const defaultSandbox = "workspace-write"

// resumeStepPrefix tags job.Step for an in-flight `codex exec resume` job so
// concurrent Send and Stop calls recognize it even before `thread.started`.
const resumeStepPrefix = "resume:"

func resumeStep(id string) string { return resumeStepPrefix + id }

// Start implements session.Harness. It validates inputs, verifies the git
// repository and sandbox before creating any session state or starting a
// supervisor, so a broken sandbox returns *session.SetupError without starting
// a session.
func (h *harness) Start(ctx context.Context, l session.Launch) (session.Ref, error) {
	if err := ctx.Err(); err != nil {
		return session.Ref{}, err
	}
	if err := checkDir(l.Dir); err != nil {
		return session.Ref{}, err
	}
	prompt, err := argument(l.Prompt)
	if err != nil {
		return session.Ref{}, err
	}
	if err := validateModel(l.Model); err != nil {
		return session.Ref{}, err
	}
	mode, err := sandboxMode(l.Permission)
	if err != nil {
		return session.Ref{}, err
	}
	workDir := resolve(l.Dir)
	// Verify the git common dir exists before running subprocesses or creating state.
	if _, ok, err := stateDirFor(ctx, workDir); err != nil {
		return session.Ref{}, err
	} else if !ok {
		return session.Ref{}, fmt.Errorf("codex: %s is not inside a git repository; trusted session state requires a git repository", l.Dir)
	}
	if err := h.sandboxCheck(ctx, workDir, mode, l.Env); err != nil {
		return session.Ref{}, err
	}

	_, jDir, sDir, err := ensureStateDirs(ctx, workDir)
	if err != nil {
		return session.Ref{}, err
	}

	argv := h.execArgv(l.Model, mode, "", prompt)
	job, err := h.startJob(jDir, workDir, Name, argv, l.Env)
	if err != nil {
		return session.Ref{}, err
	}

	threadID, err := h.waitForThread(ctx, jDir, job.ID)
	if err != nil {
		return session.Ref{}, err
	}

	rec := sessionRecord{
		Version:    sessionRecordVersion,
		ID:         threadID,
		JobID:      job.ID,
		Dir:        workDir,
		Name:       l.Name,
		Model:      l.Model,
		Permission: mode,
		Env:        maps.Clone(l.Env),
	}
	if err := writeSession(sDir, rec); err != nil {
		return session.Ref{}, joinCleanup(err, h.cleanupOrphanJob(jDir, job.ID))
	}
	return session.Ref{Harness: Name, ID: threadID, Dir: l.Dir}, nil
}

// Send implements session.Harness. It refuses unknown, live, or metadata-less
// crash-recovered sessions, preserves the original session's model, sandbox
// mode and environment, and runs `codex exec resume --json` under the plain
// job supervisor.
func (h *harness) Send(ctx context.Context, r session.Ref, text string) (session.Ref, error) {
	if err := ctx.Err(); err != nil {
		return session.Ref{}, err
	}
	prompt, err := argument(text)
	if err != nil {
		return session.Ref{}, err
	}
	if !validSessionID(r.ID) {
		return session.Ref{}, fmt.Errorf("codex does not know session %q", r.ID)
	}
	if err := checkDir(r.Dir); err != nil {
		return session.Ref{}, err
	}
	workDir := resolve(r.Dir)
	stateDir, ok, err := stateDirFor(ctx, workDir)
	if err != nil {
		return session.Ref{}, err
	}
	if !ok {
		return session.Ref{}, fmt.Errorf("codex does not know session %s", r.ID)
	}
	if _, err := os.Stat(stateDir); errors.Is(err, os.ErrNotExist) {
		return session.Ref{}, fmt.Errorf("codex does not know session %s", r.ID)
	} else if err != nil {
		return session.Ref{}, fmt.Errorf("codex: stat session dir: %w", err)
	}

	jDir := jobsDirOf(stateDir)
	sDir := sessionsDirOf(stateDir)

	// Fast pre-check outside the lock: fail closed if metadata is missing
	// (never escalate a crash-recovered read-only session to workspace-write,
	// and never create a lock file for unknown IDs).
	rec, found, err := readSession(sDir, r.ID)
	if err != nil {
		return session.Ref{}, err
	}
	if !found {
		if hasJob, err := hasAnyJobForSession(stateDir, workDir, r.ID); err != nil {
			return session.Ref{}, err
		} else if hasJob {
			return session.Ref{}, fmt.Errorf("codex: session %s has no saved metadata (caller died before recording its permission and environment); start a new session instead", r.ID)
		}
		return session.Ref{}, fmt.Errorf("codex does not know session %s", r.ID)
	}
	if err := validateModel(rec.Model); err != nil {
		return session.Ref{}, err
	}
	mode, err := sandboxMode(rec.Permission)
	if err != nil {
		return session.Ref{}, err
	}

	// Run sandboxCheck outside send.lock so slow/timing-out checks do not block
	// other sessions or concurrent calls.
	if err := h.sandboxCheck(ctx, workDir, mode, rec.Env); err != nil {
		return session.Ref{}, err
	}

	// Acquire a single per-stateDir lock (keyed by resolved path) only across
	// the live-conflict check and job creation — never across waitForThread.
	lockPath := filepath.Join(stateDir, "send.lock")
	unlock, err := lockWithContext(ctx, lockPath, lockWait)
	if err != nil {
		return session.Ref{}, fmt.Errorf("codex: lock session %s: %w", r.ID, err)
	}
	rec, found, err = readSession(sDir, r.ID)
	if err != nil {
		unlock()
		return session.Ref{}, err
	}
	if !found {
		unlock()
		return session.Ref{}, fmt.Errorf("codex does not know session %s", r.ID)
	}
	live, err := sessionHasLiveJob(stateDir, workDir, r.ID, rec.JobID)
	if err != nil {
		unlock()
		return session.Ref{}, err
	}
	if live {
		unlock()
		return session.Ref{}, fmt.Errorf("codex: session %s is still live; stop it first", r.ID)
	}

	argv := h.execArgv(rec.Model, mode, r.ID, prompt)
	newJob, err := h.startJob(jDir, workDir, resumeStep(r.ID), argv, rec.Env)
	unlock()
	if err != nil {
		return session.Ref{}, err
	}

	threadID, err := h.waitForThread(ctx, jDir, newJob.ID)
	if err != nil {
		return session.Ref{}, err
	}

	updated := sessionRecord{
		Version:    sessionRecordVersion,
		ID:         threadID,
		JobID:      newJob.ID,
		Dir:        workDir,
		Name:       rec.Name,
		Model:      rec.Model,
		Permission: mode,
		Env:        maps.Clone(rec.Env),
	}
	if err := writeSession(sDir, updated); err != nil {
		return session.Ref{}, joinCleanup(err, h.cleanupOrphanJob(jDir, newJob.ID))
	}
	return session.Ref{Harness: Name, ID: threadID, Dir: r.Dir}, nil
}

// Stop implements session.Harness. It stops every live supervised job of r
// (including an in-flight resume before thread.started) and waits until
// neither the child nor its supervisor is alive. Stopping an unknown or
// already-ended session returns nil.
//
// Codex CLI has no global daemon tracking interactive terminal sessions, so
// Stop never returns session.ErrInTerminal.
func (h *harness) Stop(ctx context.Context, r session.Ref) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !validSessionID(r.ID) || r.Dir == "" {
		return nil
	}
	workDir := resolve(r.Dir)
	stateDir, ok, err := stateDirFor(ctx, workDir)
	if err != nil {
		return err
	}
	if !ok {
		return nil
	}
	if _, err := os.Stat(stateDir); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return fmt.Errorf("codex: stat session dir: %w", err)
	}

	liveJobs, err := liveJobsForSession(stateDir, workDir, r.ID)
	if err != nil {
		return err
	}
	jDir := jobsDirOf(stateDir)
	for _, job := range liveJobs {
		if err := h.stopJobAndWait(ctx, jDir, job.ID); err != nil {
			return err
		}
	}
	return nil
}

// OpenCommand implements session.Harness. Codex sessions can be opened after
// the exec turn ends with `codex resume <id>`. Uses POSIX shell quoting when
// CODEX_HOME is set or when r.ID contains non-identifier characters (matching
// session/claude; Windows shell formatting is out of scope).
func (h *harness) OpenCommand(r session.Ref) string {
	id := r.ID
	if !validSessionID(id) {
		id = shellQuote(id)
	}
	command := "codex resume " + id
	if dir := os.Getenv("CODEX_HOME"); dir != "" {
		command = "CODEX_HOME=" + shellQuote(dir) + " " + command
	}
	return command
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// SessionID implements session.Harness.
//
// From Codex v0.177.4 source (core/src/exec_env.rs; live sandbox execution is
// still open until bubblewrap works): Codex sets CODEX_SESSION_ID (shared root
// session id, matching the parent in subagents) and CODEX_THREAD_ID (current
// thread id). Prefer CODEX_SESSION_ID, falling back to CODEX_THREAD_ID only
// when CODEX_SESSION_ID is absent.
func (h *harness) SessionID(getenv func(string) string) string {
	if id := getenv("CODEX_SESSION_ID"); id != "" {
		return id
	}
	return getenv("CODEX_THREAD_ID")
}

// execArgv builds the argv for `codex exec --json` or `codex exec resume --json`.
// Resume does not accept -s or -C, so non-bypass sandbox_mode and
// approval_policy are passed via -c for both start and resume, and working
// directory comes from cwd. Both start and resume enable hooks without
// interactive per-worktree trust prompts.
func (h *harness) execArgv(model, mode, resumeID, prompt string) []string {
	argv := []string{h.program, "exec"}
	if resumeID != "" {
		argv = append(argv, "resume")
	}
	argv = append(argv, "--json", "--trust", "--enable", "hooks", "--dangerously-bypass-hook-trust")
	if model != "" {
		argv = append(argv, "-m", model)
	}
	if mode == "danger-full-access" {
		argv = append(argv, "--dangerously-bypass-approvals-and-sandbox")
	} else {
		argv = append(argv,
			"-c", fmt.Sprintf("sandbox_mode=%q", mode),
			"-c", `approval_policy="never"`,
		)
	}
	if resumeID != "" {
		argv = append(argv, resumeID)
	}
	return append(argv, prompt)
}

func (h *harness) startJob(jDir, workDir, step string, argv []string, extraEnv map[string]string) (*jobs.Job, error) {
	opts := jobs.Options{
		SupervisorCommand: func(dir, id string) (*exec.Cmd, error) {
			cmd, err := h.makeSupervisorCmd(dir, id)
			if err != nil {
				return nil, err
			}
			base := cmd.Env
			if base == nil {
				base = os.Environ()
			}
			cmd.Env = sessionEnv(base, extraEnv)
			return cmd, nil
		},
	}
	run := jobs.RunToken(workDir, Name)
	job, err := opts.Start(jDir, run, step, argv, workDir, "", 0)
	if err != nil {
		return nil, fmt.Errorf("codex: start supervised session: %w", err)
	}
	return job, nil
}

func (h *harness) makeSupervisorCmd(jDir, id string) (*exec.Cmd, error) {
	if h.supervisor != nil {
		return h.supervisor(jDir, id)
	}
	exe, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("codex: locate executable: %w", err)
	}
	return exec.Command(exe, "__supervise", "--plain", jDir, id), nil
}

// waitForThread polls job's event log until `thread.started` with a valid
// thread_id appears, the job exits, corrupt JSON is seen, or ctx/startTimeout
// expires. Any still-running orphan job is stopped on error, and any cleanup
// failure is joined into the returned error.
func (h *harness) waitForThread(ctx context.Context, jDir, jobID string) (string, error) {
	deadline := time.Now().Add(h.startTimeout)
	for {
		job, err := jobs.Get(jDir, jobID)
		if err != nil {
			return "", joinCleanup(fmt.Errorf("codex: read job %s: %w", jobID, err), h.cleanupOrphanJob(jDir, jobID))
		}
		alive := jobs.Alive(job)

		logPath, pathErr := jobLogPath(jDir, job)
		if pathErr != nil {
			return "", joinCleanup(pathErr, h.cleanupOrphanJob(jDir, jobID))
		}
		summary, logErr := parseLogFile(logPath, !alive)
		if logErr != nil && !errors.Is(logErr, os.ErrNotExist) {
			return "", joinCleanup(fmt.Errorf("codex: read event stream: %w", logErr), h.cleanupOrphanJob(jDir, jobID))
		}
		if summary.hasThreadStarted {
			if !validSessionID(summary.threadID) {
				return "", joinCleanup(fmt.Errorf("codex: invalid thread_id %q in thread.started", summary.threadID), h.cleanupOrphanJob(jDir, jobID))
			}
			return summary.threadID, nil
		}
		if summary.corruptErr != nil {
			return "", joinCleanup(fmt.Errorf("codex: corrupt event stream before thread.started (line %d): %w", summary.corruptLine, summary.corruptErr), h.cleanupOrphanJob(jDir, jobID))
		}
		if !alive {
			return "", formatEarlyExitError(job, summary)
		}
		if err := ctx.Err(); err != nil {
			return "", joinCleanup(fmt.Errorf("codex: waiting for thread.started: %w", err), h.cleanupOrphanJob(jDir, jobID))
		}
		if time.Now().After(deadline) {
			return "", joinCleanup(fmt.Errorf("codex: timed out after %s waiting for thread.started", h.startTimeout), h.cleanupOrphanJob(jDir, jobID))
		}
		if err := wait(ctx, h.poll); err != nil {
			return "", joinCleanup(fmt.Errorf("codex: waiting for thread.started: %w", err), h.cleanupOrphanJob(jDir, jobID))
		}
	}
}

func formatEarlyExitError(job jobs.Job, s streamSummary) error {
	var detail string
	switch {
	case s.hasTurnFailed && s.turnFailMsg != "":
		detail = s.turnFailMsg
	case s.topErrorMsg != "":
		detail = s.topErrorMsg
	case len(s.diagnostics) > 0:
		detail = oneLine(strings.Join(s.diagnostics, " "))
	case job.Error != "":
		detail = job.Error
	}
	code := "?"
	if job.ExitCode != nil {
		code = fmt.Sprintf("%d", *job.ExitCode)
	}
	if detail != "" {
		return fmt.Errorf("codex exited (%s) without starting a session: %s", code, detail)
	}
	return fmt.Errorf("codex exited (%s) without emitting thread.started", code)
}

func (h *harness) cleanupOrphanJob(jDir, jobID string) error {
	budget := max(2*h.stopTimeout, 20*time.Second)
	ctx, cancel := context.WithTimeout(context.Background(), budget)
	defer cancel()
	return h.stopJobAndWait(ctx, jDir, jobID)
}

func joinCleanup(cause, cleanErr error) error {
	if cleanErr == nil {
		return cause
	}
	return fmt.Errorf("%w (orphan cleanup failed: %w)", cause, cleanErr)
}

// stopJobAndWait stops jobID via jobs.Stop and waits until neither its child
// nor its supervisor is alive (jobs.Stop can return right before the
// supervisor finishes writing Ended to the job record).
func (h *harness) stopJobAndWait(ctx context.Context, jDir, jobID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { done <- jobs.Stop(jDir, jobID) }()
	select {
	case err := <-done:
		if err != nil {
			return fmt.Errorf("codex: stop job %s: %w", jobID, err)
		}
	case <-ctx.Done():
		return ctx.Err()
	}

	deadline := time.Now().Add(h.stopTimeout)
	for {
		job, err := jobs.Get(jDir, jobID)
		if err != nil {
			return fmt.Errorf("codex: check stopped job %s: %w", jobID, err)
		}
		if !jobs.Alive(job) {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("codex: job %s supervisor did not exit within %s", jobID, h.stopTimeout)
		}
		if err := wait(ctx, h.poll); err != nil {
			return err
		}
	}
}

// lockWithContext acquires an exclusive flock on path without blocking past
// ctx cancellation or timeout.
func lockWithContext(ctx context.Context, path string, timeout time.Duration) (func(), error) {
	deadline := time.Now().Add(timeout)
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		unlock, ok, err := flock.TryLock(path)
		if err != nil {
			return nil, err
		}
		if ok {
			return unlock, nil
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("lock busy for %s (%s)", timeout, path)
		}
		if err := wait(ctx, 20*time.Millisecond); err != nil {
			return nil, err
		}
	}
}

// argument validates and prepares a prompt for codex exec.
func argument(text string) (string, error) {
	if strings.TrimSpace(text) == "" {
		return "", errors.New("codex: prompt is empty")
	}
	if most := maxPrompt - len(opening); len(text) > most {
		return "", fmt.Errorf("codex: prompt has %d bytes, exceeding the %d-byte argument limit; write the text to a file and reference it in the prompt", len(text), most)
	}
	return opening + text, nil
}

// validateModel rejects model names that could be parsed as flags or contain
// whitespace/control characters.
func validateModel(model string) error {
	if model == "" {
		return nil
	}
	if len(model) > 128 {
		return fmt.Errorf("codex: model name %q is too long", model)
	}
	if strings.HasPrefix(model, "-") {
		return fmt.Errorf("codex: invalid model name %q (must not start with '-')", model)
	}
	for i := 0; i < len(model); i++ {
		c := model[i]
		if c <= 0x20 || c == 0x7f {
			return fmt.Errorf("codex: invalid model name %q (contains whitespace or control character)", model)
		}
	}
	return nil
}

// sandboxMode validates Launch.Permission and maps it to a Codex sandbox_mode.
func sandboxMode(permission string) (string, error) {
	switch permission {
	case "":
		return defaultSandbox, nil
	case "read-only", "workspace-write", "danger-full-access":
		return permission, nil
	default:
		return "", fmt.Errorf("codex: unknown permission/sandbox mode %q (want read-only, workspace-write, or danger-full-access)", permission)
	}
}

func checkDir(dir string) error {
	if dir == "" {
		return errors.New("codex: working directory is empty")
	}
	info, err := os.Stat(dir)
	if err != nil {
		return fmt.Errorf("codex: working directory %s: %w", dir, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("codex: %s is not a directory", dir)
	}
	return nil
}

// nestedEnv lists harness session variables inherited from an outer agent
// session that must not leak into a newly launched Codex session. User config
// variables such as CODEX_HOME and API keys are preserved.
var nestedEnv = []string{
	"AI_AGENT",
	"ANTIGRAVITY_AGENT",
	"ANTIGRAVITY_AGENTAPI_EXE",
	"ANTIGRAVITY_CONVERSATION_ID",
	"ANTIGRAVITY_CSRF_TOKEN",
	"ANTIGRAVITY_LS_ADDRESS",
	"ANTIGRAVITY_LS_VERSION",
	"ANTIGRAVITY_PROJECT_ID",
	"ANTIGRAVITY_ROOT_CONVERSATION_ID",
	"ANTIGRAVITY_SOURCE_METADATA",
	"ANTIGRAVITY_TRAJECTORY_ID",
	"CODEX_THREAD_ID",
	"CODEX_SESSION_ID",
	"CODEX_SANDBOX",
	"CODEX_SANDBOX_NETWORK_DISABLED",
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
	"FORCE_COLOR",
}

// sessionEnv returns base with nested harness variables stripped and extra
// variables applied (overriding any existing entry with the same key).
func sessionEnv(base []string, extra map[string]string) []string {
	out := make([]string, 0, len(base)+len(extra))
	for _, entry := range base {
		name, _, _ := strings.Cut(entry, "=")
		if slices.Contains(nestedEnv, name) {
			continue
		}
		if _, override := extra[name]; override {
			continue
		}
		out = append(out, entry)
	}
	if len(extra) > 0 {
		keys := slices.Sorted(maps.Keys(extra))
		for _, k := range keys {
			out = append(out, k+"="+extra[k])
		}
	}
	return out
}

// run runs a one-shot codex command (--version, sandbox) in dir with extraEnv
// applied and returns its stdout and stderr. Temp files instead of pipes
// prevent a lingering child descriptor from blocking cmd.Run.
func (h *harness) run(ctx context.Context, dir string, extraEnv map[string]string, args ...string) (stdout, stderr string, err error) {
	if err := ctx.Err(); err != nil {
		return "", "", err
	}
	var files [2]*os.File
	for i := range files {
		if files[i], err = os.CreateTemp("", "spindle-codex-"); err != nil {
			return "", "", err
		}
		defer os.Remove(files[i].Name())
		defer files[i].Close()
	}
	limited, cancel := context.WithTimeout(ctx, h.limit)
	defer cancel()
	cmd := exec.CommandContext(limited, h.program, args...)
	cmd.Dir = dir
	cmd.Env = sessionEnv(os.Environ(), extraEnv)
	cmd.Stdout, cmd.Stderr = files[0], files[1]
	runErr := cmd.Run()

	var texts [2]string
	for i, f := range files {
		data, readErr := io.ReadAll(io.NewSectionReader(f, 0, 1<<62))
		if readErr != nil {
			return "", "", readErr
		}
		texts[i] = string(data)
	}
	stdout, stderr = texts[0], texts[1]
	label := h.program
	if len(args) > 0 {
		label = "codex " + args[0]
	}
	switch {
	case ctx.Err() != nil:
		err = fmt.Errorf("%s: %w", label, ctx.Err())
	case limited.Err() != nil:
		err = fmt.Errorf("%s gave no answer within %s: %w", label, h.limit, errTimeout)
	case errors.Is(runErr, exec.ErrNotFound) || errors.Is(runErr, os.ErrNotExist):
		err = &session.SetupError{
			Reason: "Codex CLI is not installed, or not on the PATH",
			Fix:    "install Codex CLI, or add its folder to the PATH",
		}
	case runErr != nil:
		err = fmt.Errorf("%s: %w: %s", label, runErr, oneLine(stderr+" "+stdout))
	}
	return stdout, stderr, err
}

func wait(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// errTimeout marks a one-shot CLI call that gave no answer before h.limit.
var errTimeout = errors.New("timed out")

// oneLine keeps an error on one line.
func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }
