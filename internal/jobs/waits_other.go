//go:build !linux

package jobs

// WaitsOn names what the processes wait on. Only Linux exposes the locks and
// wait channels it reads; elsewhere it returns "".
func WaitsOn(pids []int) string { return "" }

// treeCPUTicks sums the CPU ticks of pids. It reports false off Linux.
func treeCPUTicks(pids []int) (ticks uint64, ok bool) { return 0, false }
