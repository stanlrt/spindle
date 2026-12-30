//go:build !linux

package fake

// marked finds nothing here: only Linux shows the environment of a process.
// The deadline and the pipe to the test still end the harness and its sessions.
func marked(string) []leftover { return nil }
