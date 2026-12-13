//go:build windows

package admit

import (
	"runtime"
	"syscall"
	"unsafe"
)

var procGlobalMemoryStatusEx = syscall.NewLazyDLL("kernel32.dll").NewProc("GlobalMemoryStatusEx")

// memoryStatusEx mirrors the Win32 MEMORYSTATUSEX structure.
type memoryStatusEx struct {
	Length               uint32
	MemoryLoad           uint32
	TotalPhys            uint64
	AvailPhys            uint64
	TotalPageFile        uint64
	AvailPageFile        uint64
	TotalVirtual         uint64
	AvailVirtual         uint64
	AvailExtendedVirtual uint64
}

// Host samples total and available memory with GlobalMemoryStatusEx. Load and
// pressure are unknown.
func Host() (Sample, error) {
	s := Sample{Cores: runtime.NumCPU(), Load1: -1, MemTotalKB: -1, MemAvailableKB: -1, CPUPressure10: -1, MemPressure10: -1}
	var m memoryStatusEx
	m.Length = uint32(unsafe.Sizeof(m))
	if r, _, err := procGlobalMemoryStatusEx.Call(uintptr(unsafe.Pointer(&m))); r == 0 {
		return s, err
	}
	s.MemTotalKB = int64(m.TotalPhys / 1024)
	s.MemAvailableKB = int64(m.AvailPhys / 1024)
	return s, nil
}
