//go:build !linux && !darwin

package jobs

// Windows and the other platforms have no process tags, no owner and no
// sweep: every lookup reports nothing.

func listProcs() ([]TagProc, error) { return nil, nil }

func procParent(pid int) (int, bool) { return 0, false }

func procName(pid int) string { return "" }

func procUID(pid int) (int, bool) { return 0, false }

func sessionLeader() (int, bool) { return 0, false }
