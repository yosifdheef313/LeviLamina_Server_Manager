//go:build windows

package process

import (
	"syscall"
	"time"
	"unsafe"
)

var (
	modpsapi                 = syscall.NewLazyDLL("psapi.dll")
	procGetProcessMemoryInfo = modpsapi.NewProc("GetProcessMemoryInfo")
	modkernel32              = syscall.NewLazyDLL("kernel32.dll")
	procGetProcessTimes      = modkernel32.NewProc("GetProcessTimes")
	procGlobalMemoryStatusEx = modkernel32.NewProc("GlobalMemoryStatusEx")
)

type memoryStatusEx struct {
	cbSize                  uint32
	dwMemoryLoad            uint32
	ullTotalPhys            uint64
	ullAvailPhys            uint64
	ullTotalPageFile        uint64
	ullAvailPageFile        uint64
	ullTotalVirtual         uint64
	ullAvailVirtual         uint64
	ullAvailExtendedVirtual uint64
}

func getTotalPhysicalMemoryMB() float64 {
	var ms memoryStatusEx
	ms.cbSize = uint32(unsafe.Sizeof(ms))
	ret, _, _ := procGlobalMemoryStatusEx.Call(uintptr(unsafe.Pointer(&ms)))
	if ret != 0 && ms.ullTotalPhys > 0 {
		return float64(ms.ullTotalPhys) / (1024.0 * 1024.0)
	}
	return 16384.0
}

const processVMRead = 0x0010

// PROCESS_MEMORY_COUNTERS maps the native Win32 memory counters structure
// returned by psapi.dll!GetProcessMemoryInfo.
type PROCESS_MEMORY_COUNTERS struct {
	CB                         uint32
	PageFaultCount             uint32
	PeakWorkingSetSize         uintptr
	WorkingSetSize             uintptr
	QuotaPeakPagedPoolUsage    uintptr
	QuotaPagedPoolUsage        uintptr
	QuotaPeakNonPagedPoolUsage uintptr
	QuotaNonPagedPoolUsage     uintptr
	PagefileUsage              uintptr
	PeakPagefileUsage          uintptr
}

func sampleProcessStats(pid int) (memMB float64, totalCPU time.Duration, hasCPU bool) {
	hProc, err := syscall.OpenProcess(syscall.PROCESS_QUERY_INFORMATION|processVMRead, false, uint32(pid))
	if err != nil {
		return 0, 0, false
	}
	defer syscall.CloseHandle(hProc)

	var memCounters PROCESS_MEMORY_COUNTERS
	memCounters.CB = uint32(unsafe.Sizeof(memCounters))
	ret, _, _ := procGetProcessMemoryInfo.Call(
		uintptr(hProc),
		uintptr(unsafe.Pointer(&memCounters)),
		uintptr(memCounters.CB),
	)
	if ret != 0 {
		memMB = float64(memCounters.WorkingSetSize) / (1024.0 * 1024.0)
	}

	var creationTime, exitTime, kernelTime, userTime syscall.Filetime
	retTimes, _, _ := procGetProcessTimes.Call(
		uintptr(hProc),
		uintptr(unsafe.Pointer(&creationTime)),
		uintptr(unsafe.Pointer(&exitTime)),
		uintptr(unsafe.Pointer(&kernelTime)),
		uintptr(unsafe.Pointer(&userTime)),
	)
	if retTimes != 0 {
		kDuration := time.Duration(int64(kernelTime.HighDateTime)<<32|int64(kernelTime.LowDateTime)) * 100
		uDuration := time.Duration(int64(userTime.HighDateTime)<<32|int64(userTime.LowDateTime)) * 100
		totalCPU = kDuration + uDuration
		hasCPU = true
	}
	return memMB, totalCPU, hasCPU
}
