// Package process provides OS-level supervision, Win32 resource accounting,
// and real-time tick telemetry for Minecraft: Bedrock Dedicated Server (BDS).
package process

import (
	"runtime"
	"sync"
	"time"

	"levilamina-server-manager/backend/models"
)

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

	memMB, totalCPUTime, hasCPU := sampleProcessStats(pid)

	pm.mu.Lock()
	defer pm.mu.Unlock()

	if memMB > 0 {
		pm.currentMemMB = memMB
	}

	if hasCPU {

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
