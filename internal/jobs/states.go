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
// processes are gone without an exit (lost), admission failed (125), the
// command was not found (127), its scope was out-of-memory killed, or an
// external kill (SIGKILL 137 or SIGTERM 143 that spindle did not send) ended
// it. Any other signal exit (abort 134, segfault 139) is the command's own
// crash and a result. A job spindle stopped itself (Stopped, as a stale
// result's job) is not an infrastructure exit.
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
	return infraCode(*j.ExitCode)
}

// infraCode reports an exit code that is no result of the command.
func infraCode(c int) bool {
	return c == ExitAdmitDenied || c == ExitNotFound || ExternalKill(c)
}

// ExternalKill reports an exit code of a kill by SIGKILL or SIGTERM. A caller
// must know the job was not Stopped by spindle.
func ExternalKill(c int) bool { return c == 128+9 || c == 128+15 }
