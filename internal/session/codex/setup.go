package codex

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/stanlrt/spindle/internal/session"
)

// minVersion is the Codex CLI version observed in the empirical trials
// (codex-cli 0.177.4).
var minVersion = []int{0, 177, 4}

var versionPattern = regexp.MustCompile(`(\d+)\.(\d+)\.(\d+)`)

// Preflight implements session.Harness. It verifies that codex is installed
// at a supported version and that `codex sandbox -- true` succeeds in dir.
// Without a working sandbox, Codex sessions appear to succeed while every
// shell command fails before starting.
//
// Note: `codex sandbox ... -- true` assumes a POSIX `true` executable (Unix
// hosts, matching the trial environment).
func (h *harness) Preflight(ctx context.Context, dir string) error {
	return h.PreflightPermission(ctx, dir, defaultSandbox)
}

// PreflightPermission implements session.PermissionPreflighter. It checks the
// Codex CLI version and runs the sandbox probe for the configured permission
// mode (skipping the bwrap probe under danger-full-access).
func (h *harness) PreflightPermission(ctx context.Context, dir, permission string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	mode, err := sandboxMode(permission)
	if err != nil {
		return err
	}
	if err := h.checkVersion(ctx, nil); err != nil {
		return err
	}
	if err := checkDir(dir); err != nil {
		return err
	}
	if mode == "danger-full-access" {
		return nil
	}
	return h.sandboxCheck(ctx, dir, mode, nil)
}

func (h *harness) checkVersion(ctx context.Context, env map[string]string) error {
	out, stderr, err := h.run(ctx, "", env, "--version")
	if err != nil {
		return err
	}
	text := strings.TrimSpace(out)
	if text == "" {
		text = strings.TrimSpace(stderr)
	}
	m := versionPattern.FindStringSubmatch(text)
	if m == nil {
		return fmt.Errorf("codex --version printed no version: %s", oneLine(text))
	}
	got := make([]int, 0, 3)
	for _, part := range m[1:] {
		n, err := strconv.Atoi(part)
		if err != nil {
			return fmt.Errorf("codex --version printed %s: %w", m[0], err)
		}
		got = append(got, n)
	}
	if slices.Compare(got, minVersion) < 0 {
		return &session.SetupError{
			Reason: fmt.Sprintf("Codex CLI %s is too old, spindle needs %d.%d.%d", m[0], minVersion[0], minVersion[1], minVersion[2]),
			Fix:    "update Codex CLI to at least " + fmt.Sprintf("%d.%d.%d", minVersion[0], minVersion[1], minVersion[2]),
		}
	}
	return nil
}

// sandboxCheck runs `codex sandbox -c sandbox_mode="<mode>" -- true` in dir
// (no model call, with env applied) and returns a *session.SetupError with an
// actionable fix if the sandbox cannot execute commands.
//
// When mode is "danger-full-access" (explicit opt-out from bwrap/seatbelt,
// e.g. inside an already-isolated container), `codex sandbox` is skipped and
// only the binary/version check runs.
func (h *harness) sandboxCheck(ctx context.Context, dir, mode string, env map[string]string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if mode == "danger-full-access" {
		return h.checkVersion(ctx, env)
	}
	cfg := fmt.Sprintf("sandbox_mode=%q", mode)
	stdout, stderr, err := h.run(ctx, dir, env, "sandbox", "-c", cfg, "--", "true")
	if err == nil {
		return nil
	}
	// Context cancellation, timeouts, and binary-not-found setup errors pass through as-is.
	if ctx.Err() != nil || errors.Is(err, errTimeout) {
		return err
	}
	var setup *session.SetupError
	if errors.As(err, &setup) {
		return err
	}
	detail := oneLine(stderr + " " + stdout)
	reason := fmt.Sprintf("Codex sandbox cannot run commands in %s", dir)
	if detail != "" {
		reason += ": " + detail
	}
	verify := fmt.Sprintf("codex sandbox -c 'sandbox_mode=%q' -- true", mode)
	fix := "fix the Codex sandbox setup and verify with: " + verify
	if looksLikeBwrapUserns(detail) {
		fix = "allow /usr/bin/bwrap to create unprivileged user namespaces (for example via an AppArmor profile for bwrap), then verify with: " + verify
	}
	return &session.SetupError{Reason: reason, Fix: fix}
}

func looksLikeBwrapUserns(detail string) bool {
	lower := strings.ToLower(detail)
	for _, needle := range []string{"bwrap", "rtm_newaddr", "uid map", "userns", "apparmor", "operation not permitted", "permission denied"} {
		if strings.Contains(lower, needle) {
			return true
		}
	}
	return false
}
