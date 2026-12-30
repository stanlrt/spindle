//go:build unix

package agy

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

// The stand-in is the test binary invoked under the name "agy". It models
// Antigravity CLI 1.6.6 behavior observed live:
//
//   - `agy --version` prints `1.6.6` (configurable via env).
//   - `agy --output-format stream-json [--model <m>] [<perm>] [--conversation <id>] -p=<prompt>`
//     emits stream-json NDJSON (`init`, `result`), sets
//     ANTIGRAVITY_CONVERSATION_ID and ANTIGRAVITY_ROOT_CONVERSATION_ID on child
//     commands, and exits 1 without `result` on SIGTERM/SIGINT.
//   - Any unobserved flag or misplaced `-p` fails immediately (exit 70).

const (
	standInVersionEnv    = "SPINDLE_AGY_STANDIN_VERSION"
	standInRawVersionEnv = "SPINDLE_AGY_STANDIN_RAW_VERSION"
	standInSleepEnv      = "SPINDLE_AGY_STANDIN_VERSION_SLEEP"
	standInStateFileEnv  = "SPINDLE_AGY_STANDIN_STATE"
	standInSessionLimit  = 2 * time.Minute
)

type standInState struct {
	Calls         [][]string      `json:"calls"`
	Conversations map[string]bool `json:"conversations"`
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
	if st.Conversations == nil {
		st.Conversations = map[string]bool{}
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
	fmt.Fprintf(os.Stderr, "agy stand-in error: "+format+"\n", args...)
	return 70
}

func standIn(args []string) int {
	if err := updateStandInState(func(st *standInState) {
		st.Calls = append(st.Calls, slices.Clone(args))
	}); err != nil {
		return standInFail("record call: %v", err)
	}

	if len(args) == 0 {
		return standInFail("agy invoked without arguments")
	}
	if args[0] == "--version" {
		if len(args) != 1 {
			return standInFail("unexpected args with --version: %v", args)
		}
		if sleepStr := os.Getenv(standInSleepEnv); sleepStr != "" {
			if d, err := time.ParseDuration(sleepStr); err == nil && d > 0 {
				time.Sleep(d)
			}
		}
		if raw := os.Getenv(standInRawVersionEnv); raw != "" {
			fmt.Println(raw)
			return 0
		}
		v := os.Getenv(standInVersionEnv)
		if v == "" {
			v = "1.6.6"
		}
		fmt.Println(v)
		return 0
	}

	return standInPrint(args)
}

func standInPrint(args []string) int {
	var outputFormat, model, permMode, resumeID, prompt string
	var hasPrompt, hasSkipPerms bool

	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--output-format":
			if i+1 >= len(args) {
				return standInFail("--output-format without value")
			}
			i++
			outputFormat = args[i]
		case arg == "--model":
			if i+1 >= len(args) {
				return standInFail("--model without value")
			}
			i++
			model = args[i]
		case arg == "--dangerously-skip-permissions":
			hasSkipPerms = true
			permMode = "dangerously-skip-permissions"
		case arg == "--mode":
			if i+1 >= len(args) {
				return standInFail("--mode without value")
			}
			i++
			switch args[i] {
			case "auto", "accept-edits", "plan":
				permMode = args[i]
			default:
				return standInFail("unexpected --mode %q", args[i])
			}
		case arg == "--conversation":
			if i+1 >= len(args) {
				return standInFail("--conversation without value")
			}
			i++
			resumeID = args[i]
		case strings.HasPrefix(arg, "-p="):
			prompt = strings.TrimPrefix(arg, "-p=")
			hasPrompt = true
		case arg == "-p" || arg == "--print":
			return standInFail("must pass -p=<prompt>, not separate %s token", arg)
		default:
			return standInFail("unobserved arg %q in %v", arg, args)
		}
	}

	if outputFormat != "stream-json" {
		return standInFail("want --output-format stream-json, got %q", outputFormat)
	}
	if !hasPrompt {
		return standInFail("missing -p=<prompt>")
	}
	if !hasSkipPerms && permMode == "" {
		return standInFail("missing permission flag")
	}
	if !strings.HasPrefix(prompt, opening) {
		return standInFail("prompt lacks expected opening prefix: %q", prompt)
	}

	order := lastLine(prompt)

	if resumeID != "" {
		hasConv := false
		if err := updateStandInState(func(st *standInState) {
			hasConv = st.Conversations[resumeID]
		}); err != nil {
			return standInFail("read conversations: %v", err)
		}
		if !hasConv {
			fmt.Fprintf(os.Stderr, "conversation %s not found\n", resumeID)
			return 1
		}
	}

	switch order {
	case "exit-before-init":
		fmt.Fprintln(os.Stderr, "agy: fatal startup failure")
		return 1
	case "corrupt-before-init":
		fmt.Println("{corrupt json before init")
		waitForSignal()
		return 1
	case "slow-before-init":
		waitForSignal()
		return 1
	case "stderr-bracket":
		fmt.Fprintln(os.Stderr, "[WARN] startup notice before init")
	}

	convID := resumeID
	if convID == "" || order == "fork-on-resume" {
		convID = newUUID()
	}

	cwd, _ := os.Getwd()
	emitJSON(map[string]any{
		"event":           "init",
		"conversation_id": convID,
		"init": map[string]any{
			"model":           model,
			"cwd":             cwd,
			"permission_mode": permMode,
		},
	})

	if order != "no-conversation" {
		if err := updateStandInState(func(st *standInState) {
			st.Conversations[convID] = true
		}); err != nil {
			return standInFail("save conversation: %v", err)
		}
	}

	switch {
	case order == "work" || order == "no-conversation" || order == "fork-on-resume":
		waitForSignal()
		return 1
	case order == "answer" || strings.HasPrefix(order, "-p "):
		emitJSON(map[string]any{
			"event": "result",
			"result": map[string]any{
				"conversation_id":  convID,
				"status":           "SUCCESS",
				"response":         "ok",
				"duration_seconds": 0.5,
				"num_turns":        1,
				"denied_actions":   []string{},
			},
		})
		return 0
	case order == "stderr-bracket":
		fmt.Fprintln(os.Stderr, "[INFO] non-json stderr line after init")
		emitJSON(map[string]any{
			"event": "result",
			"result": map[string]any{
				"conversation_id": convID,
				"status":          "SUCCESS",
				"response":        "ok",
			},
		})
		return 0
	case strings.HasPrefix(order, "env "):
		file := strings.TrimSpace(strings.TrimPrefix(order, "env "))
		if err := writeCommandEnv(file, convID); err != nil {
			return standInFail("write env: %v", err)
		}
		emitJSON(map[string]any{
			"event": "result",
			"result": map[string]any{
				"conversation_id": convID,
				"status":          "SUCCESS",
				"response":        "ok",
			},
		})
		return 0
	case order == "denied-actions":
		emitJSON(map[string]any{
			"event": "result",
			"result": map[string]any{
				"conversation_id": convID,
				"status":          "SUCCESS",
				"response":        "done with denials",
				"denied_actions": []any{
					map[string]any{"tool": "run_command", "reason": "blocked by policy"},
				},
			},
		})
		return 0
	case order == "result-error":
		emitJSON(map[string]any{
			"event": "result",
			"result": map[string]any{
				"conversation_id": convID,
				"status":          "ERROR",
				"error":           "quota exceeded",
			},
		})
		return 1
	case order == "result-failed-status":
		emitJSON(map[string]any{
			"event": "result",
			"result": map[string]any{
				"conversation_id": convID,
				"status":          "FAILED",
			},
		})
		return 0
	case order == "corrupt-exit-0":
		fmt.Println(`{"event":"message", broken}`)
		emitJSON(map[string]any{
			"event": "result",
			"result": map[string]any{
				"conversation_id": convID,
				"status":          "SUCCESS",
			},
		})
		return 0
	case order == "no-result-exit-0":
		emitJSON(map[string]any{"event": "message", "text": "hello"})
		return 0
	default:
		return standInFail("unknown stand-in order %q", order)
	}
}

func writeCommandEnv(file, convID string) error {
	var b strings.Builder
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		if name == "ANTIGRAVITY_CONVERSATION_ID" || name == "ANTIGRAVITY_ROOT_CONVERSATION_ID" {
			continue
		}
		b.WriteString(entry)
		b.WriteByte('\n')
	}
	b.WriteString("ANTIGRAVITY_CONVERSATION_ID=" + convID + "\n")
	b.WriteString("ANTIGRAVITY_ROOT_CONVERSATION_ID=" + convID + "\n")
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
