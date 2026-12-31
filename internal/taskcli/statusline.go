package taskcli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/stanlrt/spindle/internal/dispatch"
	"github.com/stanlrt/spindle/internal/gitx"
	"github.com/stanlrt/spindle/internal/lifecycle"
)

const statuslineLocalTimeout = 500 * time.Millisecond

// StatuslineSegment renders a compact, local-only one-line statusline segment
// for a task-graph repository (zero network or git-fetch calls). It returns ""
// when dir is not inside a git repository configured with .spindle.toml.
func StatuslineSegment(ctx context.Context, dir string, lookup func(string) (string, bool)) string {
	if dir == "" {
		return ""
	}
	repo, err := gitx.Open(dir)
	if err != nil {
		return ""
	}
	if _, err := os.Stat(filepath.Join(repo.Root, dispatch.ControlFile)); err != nil {
		return ""
	}
	if ctx == nil {
		ctx = context.Background()
	}
	localCtx, cancel := context.WithTimeout(ctx, statuslineLocalTimeout)
	defer cancel()
	commonDir, err := repo.Git(localCtx, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil || commonDir == "" {
		return "spindle: ready"
	}
	store := lifecycle.Open(filepath.Join(commonDir, "spindle"), lifecycle.DefaultLimits(), time.Now)
	records, recErr := store.Records()
	unreadable := countUnreadableErrors(recErr)
	return formatTaskGraphStatusline(records, unreadable, useASCIIStatusline(lookup))
}

func useASCIIStatusline(lookup func(string) (string, bool)) bool {
	if lookup == nil {
		return false
	}
	if v, _ := lookup("SPINDLE_ASCII"); v == "1" {
		return true
	}
	if v, _ := lookup("TERM"); v == "linux" || v == "dumb" {
		return true
	}
	return false
}

func countUnreadableErrors(err error) int {
	if err == nil {
		return 0
	}
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		n := 0
		for _, e := range joined.Unwrap() {
			var u *lifecycle.UnreadableError
			if errors.As(e, &u) {
				n++
			}
		}
		return n
	}
	var u *lifecycle.UnreadableError
	if errors.As(err, &u) {
		return 1
	}
	return 0
}

func formatTaskGraphStatusline(records []lifecycle.Record, unreadable int, ascii bool) string {
	var starting, building, checking, reviewing, mergeReady, merging, blocked int
	for _, r := range records {
		switch r.State {
		case lifecycle.Starting:
			starting++
		case lifecycle.Building:
			building++
		case lifecycle.Checking:
			checking++
		case lifecycle.Reviewing:
			reviewing++
		case lifecycle.MergeReady:
			mergeReady++
		case lifecycle.Merging:
			merging++
		case lifecycle.Blocked:
			blocked++
		case lifecycle.Planned, lifecycle.Done, lifecycle.Cancelled:
			// Not active in the local store.
		}
	}
	var parts []string
	appendCount := func(n int, label string) {
		if n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", n, label))
		}
	}
	appendCount(building, "building")
	appendCount(starting, "starting")
	appendCount(checking, "checking")
	appendCount(reviewing, "review")
	appendCount(mergeReady, "merge-ready")
	appendCount(merging, "merging")
	appendCount(blocked, "blocked")
	appendCount(unreadable, "unreadable")
	if len(parts) == 0 {
		return "spindle: ready"
	}
	sep := " · "
	if ascii {
		sep = " | "
	}
	return "spindle: " + strings.Join(parts, sep)
}
