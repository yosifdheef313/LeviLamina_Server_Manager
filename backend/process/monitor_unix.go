//go:build !windows

package process

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

const linuxClockTick = 10 * time.Millisecond // USER_HZ=100 on standard Linux kernels

func getTotalPhysicalMemoryMB() float64 {
	data, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 16384.0
	}
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, "MemTotal:") {
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				if kb, pErr := strconv.ParseFloat(fields[1], 64); pErr == nil && kb > 0 {
					return kb / 1024.0
				}
			}
		}
	}
	return 16384.0
}

func readProcRSSAndCPU(pid int) (memMB float64, totalCPU time.Duration, ok bool) {
	statusData, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
	if err != nil {
		return 0, 0, false
	}
	for _, line := range strings.Split(string(statusData), "\n") {
		if strings.HasPrefix(line, "VmRSS:") {
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				if kb, pErr := strconv.ParseFloat(fields[1], 64); pErr == nil {
					memMB = kb / 1024.0
				}
			}
			break
		}
	}

	statData, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return memMB, 0, memMB > 0
	}
	s := string(statData)
	rp := strings.LastIndexByte(s, ')')
	if rp < 0 || rp+2 >= len(s) {
		return memMB, 0, memMB > 0
	}
	fields := strings.Fields(s[rp+2:])
	// After ") ", field[11] is utime (14th column) and field[12] is stime (15th column).
	if len(fields) > 12 {
		utime, uErr := strconv.ParseInt(fields[11], 10, 64)
		stime, sErr := strconv.ParseInt(fields[12], 10, 64)
		if uErr == nil && sErr == nil {
			totalCPU = time.Duration(utime+stime) * linuxClockTick
			return memMB, totalCPU, true
		}
	}
	return memMB, 0, memMB > 0
}

// sampleProcessStats sums RSS and CPU across the process and its descendants so
// metrics stay accurate when the server runs through `lip run` + Wine.
func sampleProcessStats(pid int) (memMB float64, totalCPU time.Duration, hasCPU bool) {
	seen := make(map[int]bool)
	queue := []int{pid}
	for len(queue) > 0 && len(seen) < 64 {
		cur := queue[0]
		queue = queue[1:]
		if cur <= 0 || seen[cur] {
			continue
		}
		seen[cur] = true
		m, c, ok := readProcRSSAndCPU(cur)
		if ok {
			memMB += m
			totalCPU += c
			hasCPU = true
		}
		if children, err := os.ReadFile(fmt.Sprintf("/proc/%d/task/%d/children", cur, cur)); err == nil {
			for _, f := range strings.Fields(string(children)) {
				if cpid, pErr := strconv.Atoi(f); pErr == nil && !seen[cpid] {
					queue = append(queue, cpid)
				}
			}
		}
	}
	return memMB, totalCPU, hasCPU
}
