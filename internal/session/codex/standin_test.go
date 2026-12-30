//go:build unix

package codex

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/stanlrt/spindle/internal/atomicfile"
	"github.com/stanlrt/spindle/internal/flock"
)

// The stand-in is the test binary invoked under the name "codex". It models
// codex-cli 0.177.4 behavior from the empirical trials (2026-12-28-codex-trials.md):
//
//   - `codex --version` prints `codex-cli 0.177.4` (configurable via env).
//   - `codex sandbox -c sandbox_mode="..." -- true` exits 0 in good folders and
//     exits 1 with the observed bwrap error in broken/untrusted folders.
//   - `codex exec --json ... <prompt>` and `codex exec resume --json ... <id> <prompt>`
//     emit the observed JSONL event stream (`thread.started`, `turn.started`,
//     `item.completed`, `turn.completed`, `turn.failed`, `error`), set
//     CODEX_SESSION_ID and CODEX_THREAD_ID on commands, and exit 1 without
//     `turn.completed` on SIGTERM/SIGINT.
//   - Any unobserved flag or subcommand fails immediately (exit 70) so the
//     adapter cannot rely on guessed CLI options.

const (
	standInVersionEnv        = "SPINDLE_CODEX_STANDIN_VERSION"
	standInRawVersionEnv     = "SPINDLE_CODEX_STANDIN_RAW_VERSION"
	standInBrokenDirEnv      = "SPINDLE_CODEX_STANDIN_BROKEN_DIR"
	standInSandboxSleepEnv   = "SPINDLE_CODEX_STANDIN_SANDBOX_SLEEP"
	standInSandboxEnvFileEnv = "SPINDLE_CODEX_STANDIN_SANDBOX_ENV_FILE"
	standInStateFileEnv      = "SPINDLE_CODEX_STANDIN_STATE"
	standInSessionLimit      = 2 * time.Minute
)

type standInState struct {
	Calls    [][]string      `json:"calls"`
	Rollouts map[string]bool `json:"rollouts"`
}

func updateStandInState(change func(*standInState)) error {
	file := os.Getenv(standInStateFileEnv)
	if file == "" {
		return nil
	}
	unlock, err := flock.Lock(file+".lock", 30*time.Second)
	if err != nil {
		return err
	}
	defer unlock()
	var st standInState
	if data, err := os.ReadFile(file); err == nil {
		if err := json.Unmarshal(data, &st); err != nil {
			return err
		}
	}
	if st.Rollouts == nil {
		st.Rollouts = map[string]bool{}
	}
	change(&st)
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	return atomicfile.Write(filepath.Dir(file), filepath.Base(file), data, 0o600)
}

func readStandInState(file string) (standInState, error) {
	var st standInState
	data, err := os.ReadFile(file)
	if err != nil {
		return st, err
	}
	err = json.Unmarshal(data, &st)
	return st, err
}

func standInFail(format string, args ...any) int {
	fmt.Fprintf(os.Stderr, "codex stand-in error: "+format+"\n", args...)
	return 70
}

func standIn(args []string) int {
	if err := updateStandInState(func(st *standInState) {
		st.Calls = append(st.Calls, slices.Clone(args))
	}); err != nil {
		return standInFail("record call: %v", err)
	}

	if len(args) == 0 {
		return standInFail("codex invoked without arguments")
	}
	switch args[0] {
	case "--version":
		if len(args) != 1 {
			return standInFail("unexpected args with --version: %v", args)
		}
		if raw := os.Getenv(standInRawVersionEnv); raw != "" {
			fmt.Println(raw)
			return 0
		}
		v := os.Getenv(standInVersionEnv)
		if v == "" {
			v = "0.177.4"
		}
		fmt.Println("codex-cli " + v)
		return 0
	case "sandbox":
		return standInSandbox(args[1:])
	case "exec":
		return standInExec(args[1:])
	default:
		return standInFail("unobserved subcommand %q (%v)", args[0], args)
	}
}

func standInSandbox(args []string) int {
	// Expect: -c sandbox_mode="<mode>" -- true
	if len(args) != 4 || args[0] != "-c" || !strings.HasPrefix(args[1], `sandbox_mode="`) || args[2] != "--" || args[3] != "true" {
		return standInFail("unexpected sandbox args: %v", args)
	}
	if envFile := os.Getenv(standInSandboxEnvFileEnv); envFile != "" {
		content := strings.Join(os.Environ(), "\n") + "\n"
		if err := atomicfile.Write(filepath.Dir(envFile), filepath.Base(envFile), []byte(content), 0o600); err != nil {
			return standInFail("write sandbox env: %v", err)
		}
	}
	if sleepStr := os.Getenv(standInSandboxSleepEnv); sleepStr != "" {
		if d, err := time.ParseDuration(sleepStr); err == nil && d > 0 {
			time.Sleep(d)
		}
	}
	if broken := os.Getenv(standInBrokenDirEnv); broken != "" {
		cwd, err := os.Getwd()
		if err == nil && sameDir(cwd, broken) {
			fmt.Fprintln(os.Stderr, "bwrap: loopback: Failed RTM_NEWADDR: Operation not permitted")
			return 1
		}
	}
	return 0
}

func standInExec(args []string) int {
	resume := false
	i := 0
	if len(args) > 0 && args[0] == "resume" {
		resume = true
		i = 1
	}

	var hasJSON, hasTrust, hasHooks, hasBypassHookTrust, hasDangerBypass bool
	var configs []string
	var positional []string
	for ; i < len(args); i++ {
		switch args[i] {
		case "--json":
			hasJSON = true
		case "--trust":
			hasTrust = true
		case "--enable":
			if i+1 >= len(args) {
				return standInFail("--enable without value")
			}
			i++
			if args[i] == "hooks" {
				hasHooks = true
			} else {
				return standInFail("unexpected --enable feature %q", args[i])
			}
		case "--dangerously-bypass-hook-trust":
			hasBypassHookTrust = true
		case "--dangerously-bypass-approvals-and-sandbox":
			hasDangerBypass = true
		case "-m":
			if i+1 >= len(args) {
				return standInFail("-m without value")
			}
			i++
		case "-c":
			if i+1 >= len(args) {
				return standInFail("-c without value")
			}
			i++
			configs = append(configs, args[i])
		case "-s", "-C":
			// Trials section 3: `codex exec resume` has no -s or -C.
			return standInFail("unobserved flag %s on exec", args[i])
		default:
			if strings.HasPrefix(args[i], "-") {
				return standInFail("unobserved flag %q", args[i])
			}
			positional = append(positional, args[i])
		}
	}

	if !hasJSON {
		return standInFail("exec without --json")
	}
	if !hasTrust {
		return standInFail("exec without --trust")
	}
	if !hasHooks {
		return standInFail("exec without --enable hooks")
	}
	if !hasBypassHookTrust {
		return standInFail("exec without --dangerously-bypass-hook-trust")
	}
	if hasDangerBypass {
		if len(configs) > 0 {
			return standInFail("exec passed both --dangerously-bypass-approvals-and-sandbox and -c %v", configs)
		}
	} else {
		if !slices.Contains(configs, `approval_policy="never"`) {
			return standInFail("exec without -c approval_policy=\"never\" (got %v)", configs)
		}
		if !slices.ContainsFunc(configs, func(c string) bool { return strings.HasPrefix(c, `sandbox_mode="`) }) {
			return standInFail("exec without -c sandbox_mode=... (got %v)", configs)
		}
	}

	var resumeID, prompt string
	if resume {
		if len(positional) != 2 {
			return standInFail("exec resume wants <id> <prompt>, got %v", positional)
		}
		resumeID, prompt = positional[0], positional[1]
	} else {
		if len(positional) != 1 {
			return standInFail("exec wants <prompt>, got %v", positional)
		}
		prompt = positional[0]
	}
	if !strings.HasPrefix(prompt, opening) {
		return standInFail("prompt lacks expected opening prefix: %q", prompt)
	}
	order := lastLine(prompt)

	if resume {
		hasRollout := false
		if err := updateStandInState(func(st *standInState) {
			hasRollout = st.Rollouts[resumeID]
		}); err != nil {
			return standInFail("read rollouts: %v", err)
		}
		if !hasRollout {
			fmt.Fprintf(os.Stderr, "thread/resume failed: no rollout found for thread id %s (code -32600)\n", resumeID)
			return 1
		}
	}

	// Pre-thread failure modes.
	switch order {
	case "exit-before-thread":
		fmt.Fprintln(os.Stderr, "codex: fatal startup failure")
		return 1
	case "corrupt-before-thread":
		fmt.Println("{corrupt json before thread")
		waitForSignal()
		return 1
	case "slow-before-thread":
		waitForSignal()
		return 1
	case "stderr-bracket":
		fmt.Fprintln(os.Stderr, "[2026-12-30T03:00:00Z WARN codex_core] starting with tracing")
	}

	threadID := resumeID
	if threadID == "" || order == "fork-on-resume" {
		threadID = newUUID()
	}

	// Emit thread.started.
	emitJSON(map[string]any{"type": "thread.started", "thread_id": threadID})

	// Record rollout unless testing the "killed before rollout saved" case.
	if order != "no-rollout" {
		if err := updateStandInState(func(st *standInState) {
			st.Rollouts[threadID] = true
		}); err != nil {
			return standInFail("save rollout: %v", err)
		}
	}

	emitJSON(map[string]any{"type": "turn.started"})

	switch {
	case order == "work" || order == "no-rollout" || order == "fork-on-resume":
		waitForSignal()
		return 1
	case order == "answer" || strings.HasPrefix(order, "-c "):
		emitJSON(map[string]any{
			"type": "item.completed",
			"item": map[string]any{"id": "item_1", "type": "agent_message", "phase": "final_answer", "text": "done"},
		})
		emitJSON(map[string]any{
			"type":  "turn.completed",
			"usage": map[string]any{"input_tokens": 10, "output_tokens": 5},
		})
		return 0
	case order == "stderr-bracket":
		fmt.Fprintln(os.Stderr, "[WARN] hook notice after thread started")
		emitJSON(map[string]any{"type": "turn.completed"})
		return 0
	case strings.HasPrefix(order, "env "):
		file := strings.TrimSpace(strings.TrimPrefix(order, "env "))
		if err := writeCommandEnv(file, threadID); err != nil {
			return standInFail("write env: %v", err)
		}
		emitJSON(map[string]any{"type": "turn.completed"})
		return 0
	case order == "turn-failed":
		emitJSON(map[string]any{"type": "error", "message": "model not found"})
		emitJSON(map[string]any{"type": "turn.failed", "error": map[string]any{"message": "model not found"}})
		return 1
	case order == "warning-item":
		fmt.Fprintln(os.Stderr, "WARNING: test notice on stderr")
		emitJSON(map[string]any{
			"type": "item.completed",
			"item": map[string]any{"id": "item_0", "type": "error", "message": "non-fatal warning"},
		})
		emitJSON(map[string]any{
			"type": "item.completed",
			"item": map[string]any{"id": "item_1", "type": "agent_message", "phase": "final_answer", "text": "first"},
		})
		emitJSON(map[string]any{
			"type": "item.completed",
			"item": map[string]any{"id": "item_2", "type": "agent_message", "phase": "final_answer", "text": "second after stop hook"},
		})
		emitJSON(map[string]any{"type": "turn.completed"})
		return 0
	case order == "corrupt-exit-0":
		fmt.Println(`{"type":"item.completed", broken}`)
		emitJSON(map[string]any{"type": "turn.completed"})
		return 0
	case order == "no-turn-completed-exit-0":
		emitJSON(map[string]any{"type": "turn.finished_renamed"})
		return 0
	default:
		return standInFail("unknown stand-in order %q", order)
	}
}

func writeCommandEnv(file, threadID string) error {
	var b strings.Builder
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		if name == "CODEX_SESSION_ID" || name == "CODEX_THREAD_ID" {
			continue
		}
		b.WriteString(entry)
		b.WriteByte('\n')
	}
	b.WriteString("CODEX_SESSION_ID=" + threadID + "\n")
	b.WriteString("CODEX_THREAD_ID=" + threadID + "\n")
	return atomicfile.Write(filepath.Dir(file), filepath.Base(file), []byte(b.String()), 0o600)
}

func emitJSON(v any) {
	data, _ := json.Marshal(v)
	fmt.Println(string(data))
}

func lastLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}

func waitForSignal() {
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, syscall.SIGTERM, syscall.SIGINT)
	select {
	case <-ch:
	case <-time.After(standInSessionLimit):
	}
}

func newUUID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}
