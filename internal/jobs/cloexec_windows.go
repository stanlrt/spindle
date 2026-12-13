//go:build windows

package jobs

// MarkCloseOnExec does nothing on Windows: handles are not inherited unless a
// start asks for it.
func MarkCloseOnExec() {}
