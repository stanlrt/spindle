package gate

// Shell is the Runner that starts each command with "sh -c" in a session of its
// own. At the end it kills every process of that session, which holds what
// "timeout" and the job control of a shell put into other process groups. On
// Linux it also finds a process that left the session, as "setsid" does,
// because such a process inherits a variable that names the run.
//
// These escape: on Linux a process that both left the session and dropped its
// environment, and on other systems every one that left the session. A process
// that another program starts on request, such as a service manager, is no
// child of the command and escapes too.
type Shell struct{}

var _ Runner = Shell{}
