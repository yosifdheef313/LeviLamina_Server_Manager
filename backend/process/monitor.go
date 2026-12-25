// Package process provides OS-level supervision, Win32 resource accounting,
// and real-time tick telemetry for Minecraft: Bedrock Dedicated Server (BDS).
package process

import (
	"runtime"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"levilamina-server-manager/backend/models"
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
	WorkingSetSize             uintptr // Physical RAM actively occupied by BDS (bytes)
	QuotaPeakPagedPoolUsage    uintptr
	QuotaPagedPoolUsage        uintptr
	QuotaPeakNonPagedPoolUsage uintptr
	QuotaNonPagedPoolUsage     uintptr
	PagefileUsage              uintptr // Commit charge / virtual memory allocation (bytes)
	PeakPagefileUsage          uintptr
}

// ProcessMonitor periodically samples process memory and CPU utilization,
// smoothing readings and calculating real-time Bedrock engine tick telemetry.
type ProcessMonitor struct {
	mu             sync.RWMutex
	supervisor     *ProcessSupervisor
	lastCPUTime    time.Duration
	lastSampleTime time.Time
	currentCPU     float64
	cpuHistory     []float64
	currentMemMB   float64
}

func NewProcessMonitor(ps *ProcessSupervisor) *ProcessMonitor {
	pm := &ProcessMonitor{
		supervisor: ps,
		cpuHistory: make([]float64, 0, 5),
	}
	go pm.samplingLoop()
	return pm
}

func (pm *ProcessMonitor) samplingLoop() {
	ticker := time.NewTicker(1000 * time.Millisecond)
	defer ticker.Stop()

	for range ticker.C {
		pm.sample()
	}
}

func (pm *ProcessMonitor) sample() {
	status := pm.supervisor.GetStatus()
	pid := pm.supervisor.GetPID()

	if pid == 0 || (status != models.StatusOnline && status != models.StatusStarting) {
		pm.mu.Lock()
		pm.currentCPU = 0
		pm.currentMemMB = 0
		pm.lastCPUTime = 0
		pm.lastSampleTime = time.Time{}
		pm.cpuHistory = pm.cpuHistory[:0]
		pm.mu.Unlock()
		return
	}

	hProc, err := syscall.OpenProcess(syscall.PROCESS_QUERY_INFORMATION|processVMRead, false, uint32(pid))
	if err != nil {
		return
	}
	defer syscall.CloseHandle(hProc)

	// Sample Memory
	var memMB float64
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

	// Sample Process CPU times
	var creationTime, exitTime, kernelTime, userTime syscall.Filetime
	retTimes, _, _ := procGetProcessTimes.Call(
		uintptr(hProc),
		uintptr(unsafe.Pointer(&creationTime)),
		uintptr(unsafe.Pointer(&exitTime)),
		uintptr(unsafe.Pointer(&kernelTime)),
		uintptr(unsafe.Pointer(&userTime)),
	)

	pm.mu.Lock()
	defer pm.mu.Unlock()

	if memMB > 0 {
		pm.currentMemMB = memMB
	}

	if retTimes != 0 {
		kDuration := time.Duration(int64(kernelTime.HighDateTime)<<32|int64(kernelTime.LowDateTime)) * 100
		uDuration := time.Duration(int64(userTime.HighDateTime)<<32|int64(userTime.LowDateTime)) * 100
		totalCPUTime := kDuration + uDuration

		now := time.Now()
		if !pm.lastSampleTime.IsZero() {
			elapsed := now.Sub(pm.lastSampleTime)
			if elapsed > 200*time.Millisecond && totalCPUTime >= pm.lastCPUTime {
				cpuUsed := totalCPUTime - pm.lastCPUTime
				numCPU := float64(runtime.NumCPU())
				if numCPU < 1 {
					numCPU = 1
				}
				cpuPct := ((float64(cpuUsed) / float64(elapsed)) / numCPU) * 100.0
				if cpuPct > 100.0 {
					cpuPct = 100.0
				}
				if cpuPct < 0.0 {
					cpuPct = 0.0
				}

				// 3-point rolling average to eliminate Windows scheduler micro-jitter
				pm.cpuHistory = append(pm.cpuHistory, cpuPct)
				if len(pm.cpuHistory) > 3 {
					pm.cpuHistory = pm.cpuHistory[1:]
				}

				var sum float64
				for _, v := range pm.cpuHistory {
					sum += v
				}
				avg := sum / float64(len(pm.cpuHistory))
				pm.currentCPU = float64(int(avg*10)) / 10.0
			}
		}
		pm.lastCPUTime = totalCPUTime
		pm.lastSampleTime = now
	}
}

// GetMetrics returns real, unfabricated telemetry for the running server process
func (pm *ProcessMonitor) GetMetrics() models.ServerMetrics {
	status := pm.supervisor.GetStatus()
	pid := pm.supervisor.GetPID()
	uptime := pm.supervisor.GetUptime()

	pm.mu.RLock()
	cpuPercent := pm.currentCPU
	memMB := pm.currentMemMB
	pm.mu.RUnlock()

	realTPS, realMSPT, measured := pm.supervisor.GetTickMetrics()

	metrics := models.ServerMetrics{
		Status:           status,
		PID:              pid,
		UptimeSeconds:    uptime,
		CPUPercent:       cpuPercent,
		MemoryMB:         memMB,
		TotalSystemMemMB: getTotalPhysicalMemoryMB(),
		TPS:              realTPS,
		MSPT:             realMSPT,
		TickMeasured:     measured,
	}

	if pid == 0 || (status != models.StatusOnline && status != models.StatusStarting) {
		return metrics
	}

	// Active players tracked via supervisor console listeners
	activePlayers := pm.supervisor.GetActivePlayers()
	metrics.PlayerCount = len(activePlayers)
	metrics.MaxPlayers = 10

	// Check RakNet ping on the server's actual configured UDP port
	if status == models.StatusOnline {
		port := pm.supervisor.GetServerPort()
		ping, pingErr := PingBedrockServer("127.0.0.1", port, 250*time.Millisecond)
		if pingErr == nil && ping != nil {
			lat := ping.LatencyMs
			metrics.PingLatencyMs = &lat
			if ping.CurrentPlayers > metrics.PlayerCount {
				metrics.PlayerCount = ping.CurrentPlayers
			}
			if ping.MaxPlayers > 0 {
				metrics.MaxPlayers = ping.MaxPlayers
			}
		}
	}

	return metrics
}
