//go:build !linux

package dispatch

import "context"

// endSessionChildren is a no-op outside Linux: finding background commands that
// outlived Harness.Stop relies on reading /proc/<pid>/environ to match each
// harness's session ID environment variable, and non-Linux platforms have no
// portable unprivileged equivalent.
func endSessionChildren(context.Context, []sessionGroup, childStopConfig) error { return nil }
