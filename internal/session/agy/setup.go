package agy

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/stanlrt/spindle/internal/session"
)

// minVersion is the minimum Antigravity CLI version supported by spindle.
var minVersion = []int{1, 6, 0}

var versionPattern = regexp.MustCompile(`(\d+)\.(\d+)\.(\d+)`)

// Preflight implements session.Harness. It verifies that agy is installed at a
// supported version (>= 1.6.0) and that dir exists and is a directory.
func (h *harness) Preflight(ctx context.Context, dir string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := h.checkVersion(ctx, nil); err != nil {
		return err
	}
	return checkDir(dir)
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
		return fmt.Errorf("agy --version printed no version: %s", oneLine(text))
	}
	got := make([]int, 0, 3)
	for _, part := range m[1:] {
		n, err := strconv.Atoi(part)
		if err != nil {
			return fmt.Errorf("agy --version printed %s: %w", m[0], err)
		}
		got = append(got, n)
	}
	if slices.Compare(got, minVersion) < 0 {
		return &session.SetupError{
			Reason: fmt.Sprintf("Antigravity CLI %s is too old, spindle needs %d.%d.%d", m[0], minVersion[0], minVersion[1], minVersion[2]),
			Fix:    fmt.Sprintf("update Antigravity CLI to at least %d.%d.%d", minVersion[0], minVersion[1], minVersion[2]),
		}
	}
	return nil
}
