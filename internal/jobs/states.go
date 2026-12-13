package jobs

// The strings State returns. StateExited is the prefix of "exit <code>" and
// "exit ?".
const (
	StateQueued         = "queued"
	StateRunning        = "running"
	StateExited         = "exit"
	StateStopped        = "stopped"
	StateLost           = "lost"
	StateDeadlineMissed = "deadline missed"
)

// Exit codes the supervisor records itself.
const (
	// ExitAdmitDenied: admission returned an error.
	ExitAdmitDenied = admitDeniedExitCode
	// ExitNotFound: the command could not be started.
	ExitNotFound = notFoundExitCode
	// ExitStopped: Stop ended the job (128 + SIGTERM).
	ExitStopped = stoppedExitCode
)

// InfraExit reports whether j ended without a result of its own: its
// processes are gone without an exit (lost), admission failed (125), a signal
// ended it that spindle did not send, or its scope was out-of-memory killed.
// A job spindle stopped itself (Stopped, as a stale result's job) is not an
// infrastructure exit.
func InfraExit(j *Job) bool {
	if j.Stopped {
		return false
	}
	if j.Ended == nil {
		return !supervisorAlive(*j) && !childAlive(*j)
	}
	if j.OOMKilled || j.ExitCode == nil {
		return true
	}
	c := *j.ExitCode
	return c == ExitAdmitDenied || (c > 128 && c <= 128+64)
}
