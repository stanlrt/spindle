package jobs

import (
	"fmt"
	"strconv"
)

// timevalToken formats a kernel start time (seconds and microseconds since the
// epoch) as a start token. It is exact, so two processes that share a PID never
// share a token.
func timevalToken(sec, usec int64) string {
	return strconv.FormatInt(sec, 10) + "." + fmt.Sprintf("%06d", usec)
}

// filetimeToken formats a Windows FILETIME (100 ns ticks since 1601) split in
// its two 32-bit halves. A process creation time is exact, so it is the start
// token that tells a reused PID from the process a record names.
func filetimeToken(high, low uint32) string {
	return strconv.FormatUint(uint64(high)<<32|uint64(low), 10)
}
