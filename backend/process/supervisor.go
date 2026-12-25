package process

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"levilamina-server-manager/backend/models"
	"levilamina-server-manager/backend/platform"
)

type OutputListener func(line string)
type StatusListener func(status models.ServerStatus, exitCode int)

var (
	playerConnectRegex    = regexp.MustCompile(`Player connected:\s*([^,]+),\s*xuid:\s*([0-9a-zA-Z_-]+)`)
	playerDisconnectRegex = regexp.MustCompile(`Player disconnected:\s*([^,]+),\s*xuid:\s*([0-9a-zA-Z_-]+)`)
	serverLagRegex        = regexp.MustCompile(`Running\s+(\d+)ms\s+behind,\s+skipping\s+(\d+)\s+tick`)
	tpsLogRegex           = regexp.MustCompile(`(?i)(?:^|[\s\[\]|,;])(?:current\s+|server\s+|avg\.?\s*)?(?:tps|ticks\s+per\s+second)\s*[:=]\s*([0-9]+(?:\.[0-9]+)?)\b`)
	msptLogRegex          = regexp.MustCompile(`(?i)(?:^|[\s\[\]|,;])(?:avg\.?\s*)?(?:mspt|tick\s+time)\s*[:=]\s*([0-9]+(?:\.[0-9]+)?)\s*ms\b`)
	chatLineRegex         = regexp.MustCompile(`(?:^|\]\s+)<[^>\r\n]+>\s`)
)

type ProcessSupervisor struct {
	mu                   sync.RWMutex
	cmd                  *exec.Cmd
	stdin                io.WriteCloser
	status               models.ServerStatus
	serverPath           string
	serverPort           int
	job                  *processJob
	startTime            time.Time
	intentionalStop      bool
	portConflictDetected bool
	outputListeners      []OutputListener
	statusListeners      []StatusListener
	recentLogs           []string
	maxLogLines          int
	restartCount         int
	lastRestart          time.Time
	autoRestart          bool
	activePlayers        map[string]models.ServerPlayer
	lastReportedTPS      *float64
	lastTPSTime          time.Time
	lastReportedMSPT     *float64
	lastMSPTTime         time.Time
}

func NewProcessSupervisor() *ProcessSupervisor {
	return &ProcessSupervisor{
		status:        models.StatusOffline,
		maxLogLines:   2000,
		recentLogs:    make([]string, 0, 2000),
		activePlayers: make(map[string]models.ServerPlayer),
	}
}

func (ps *ProcessSupervisor) AddOutputListener(l OutputListener) {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	ps.outputListeners = append(ps.outputListeners, l)
}

func (ps *ProcessSupervisor) AddStatusListener(l StatusListener) {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	ps.statusListeners = append(ps.statusListeners, l)
}

func (ps *ProcessSupervisor) GetStatus() models.ServerStatus {
	ps.mu.RLock()
	defer ps.mu.RUnlock()
	return ps.status
}

func (ps *ProcessSupervisor) GetRecentLogs() []string {
	ps.mu.RLock()
	defer ps.mu.RUnlock()
	copied := make([]string, len(ps.recentLogs))
	copy(copied, ps.recentLogs)
	return copied
}

func (ps *ProcessSupervisor) GetPID() int {
	ps.mu.RLock()
	defer ps.mu.RUnlock()
	if ps.cmd != nil && ps.cmd.Process != nil {
		return ps.cmd.Process.Pid
	}
	return 0
}

func (ps *ProcessSupervisor) GetUptime() int64 {
	ps.mu.RLock()
	defer ps.mu.RUnlock()
	if ps.status == models.StatusOnline && !ps.startTime.IsZero() {
		return int64(time.Since(ps.startTime).Seconds())
	}
	return 0
}

// Start launches the Bedrock server executable.
// It prioritizes 'bedrock_server_mod.exe' (the LeviLamina modloader entrypoint)
// and falls back to vanilla 'bedrock_server.exe'.
//
// Lifecycle steps:
// 1. Reads configured IPv4 and IPv6 ports from server.properties.
// 2. Kills any orphaned BDS processes left behind from abnormal terminations.
// 3. Polls the Windows network stack until UDP ports are completely unbindable (avoiding WinError 10048).
// 4. Pipes stdin/stdout/stderr and sets CREATE_NO_WINDOW for clean GUI embedding.
// 5. Spawns asynchronous log streaming workers and an exit watcher.
func (ps *ProcessSupervisor) Start(serverPath string, autoRestart bool) error {
	ps.mu.Lock()
	if ps.status == models.StatusOnline || ps.status == models.StatusStarting {
		ps.mu.Unlock()
		return fmt.Errorf("server is already running")
	}

	ps.serverPath = serverPath
	ps.autoRestart = autoRestart
	ps.intentionalStop = false
	ps.portConflictDetected = false
	ps.lastReportedTPS = nil
	ps.lastTPSTime = time.Time{}
	ps.lastReportedMSPT = nil
	ps.lastMSPTTime = time.Time{}

	// Parse server.properties to determine configured Bedrock UDP ports
	targetPort := 19132
	targetPortV6 := 19133
	if propsData, err := os.ReadFile(filepath.Join(serverPath, "server.properties")); err == nil {
		for _, line := range strings.Split(string(propsData), "\n") {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(line, "server-port=") {
				if p, pErr := strconv.Atoi(strings.TrimPrefix(line, "server-port=")); pErr == nil && p > 0 && p <= 65535 {
					targetPort = p
				}
			} else if strings.HasPrefix(line, "server-portv6=") {
				if p, pErr := strconv.Atoi(strings.TrimPrefix(line, "server-portv6=")); pErr == nil && p > 0 && p <= 65535 {
					targetPortV6 = p
				}
			}
		}
	}
	ps.serverPort = targetPort

	// Clean up any previous process tree owned by this supervisor via its Job Object
	// (never kill unrelated bedrock_server.exe processes running elsewhere on the PC).
	if ps.job != nil {
		_ = ps.job.Terminate(1)
		_ = ps.job.Close()
		ps.job = nil
	}

	// Wait up to 2 seconds for Windows networking stack to release UDP sockets
	portReady := false
	for attempt := 0; attempt < 8; attempt++ {
		c4, err4 := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4zero, Port: targetPort})
		if err4 != nil {
			time.Sleep(250 * time.Millisecond)
			continue
		}
		c4.Close()

		c6, err6 := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4zero, Port: targetPortV6})
		if err6 != nil {
			time.Sleep(250 * time.Millisecond)
			continue
		}
		c6.Close()
		portReady = true
		break
	}
	if !portReady {
		ps.mu.Unlock()
		return fmt.Errorf("ERR_PORT_IN_USE: UDP port %d (or IPv6 port %d) is already in use by another process", targetPort, targetPortV6)
	}

	// Executable selection: prioritize LeviLamina loader binary over stock BDS
	exeName := "bedrock_server_mod.exe"
	if _, err := os.Stat(filepath.Join(serverPath, exeName)); os.IsNotExist(err) {
		exeName = "bedrock_server.exe"
		if _, err := os.Stat(filepath.Join(serverPath, exeName)); os.IsNotExist(err) {
			ps.mu.Unlock()
			return fmt.Errorf("neither bedrock_server_mod.exe nor bedrock_server.exe found in %s", serverPath)
		}
	}

	fullExePath := filepath.Join(serverPath, exeName)
	var cmd *exec.Cmd
	if platform.IsWindows() {
		cmd = exec.Command(fullExePath)
	} else {
		// On Linux, prefer LiteLDev's native `lip run` when initialized by lip v0.41+
		// (manages its own Wine + VC++ runtime); otherwise launch under Wine directly.
		if lipBin := findLinuxLipForRun(serverPath); lipBin != "" {
			if _, err := os.Stat(filepath.Join(serverPath, ".lip", "state.json")); err == nil {
				cmd = exec.Command(lipBin, "run")
			}
		}
		if cmd == nil {
			var wErr error
			cmd, wErr = platform.CommandForWindowsBinary(fullExePath)
			if wErr != nil {
				ps.mu.Unlock()
				return wErr
			}
		}
	}
	cmd.Dir = serverPath
	platform.SetProcessGroup(cmd)

	// Establish bidirectional standard I/O pipes
	stdin, err := cmd.StdinPipe()
	if err != nil {
		ps.mu.Unlock()
		return fmt.Errorf("failed to create stdin pipe: %w", err)
	}

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		stdin.Close()
		ps.mu.Unlock()
		return fmt.Errorf("failed to create stdout pipe: %w", err)
	}

	stderr, err := cmd.StderrPipe()
	if err != nil {
		stdin.Close()
		stdout.Close()
		ps.mu.Unlock()
		return fmt.Errorf("failed to create stderr pipe: %w", err)
	}

	if err := cmd.Start(); err != nil {
		stdin.Close()
		stdout.Close()
		stderr.Close()
		ps.mu.Unlock()
		return fmt.Errorf("ERR_SERVER_START_FAILED: failed to start server process: %w", err)
	}

	// Attach the child process to a Windows Job Object with KILL_ON_JOB_CLOSE
	// so crashing/exiting the manager never leaves an orphaned BDS process behind.
	if job, jErr := newKillOnCloseJob(); jErr == nil {
		if aErr := job.AssignPID(cmd.Process.Pid); aErr == nil {
			ps.job = job
		} else {
			_ = job.Close()
		}
	}

	ps.cmd = cmd
	ps.stdin = stdin
	ps.status = models.StatusStarting
	ps.startTime = time.Now()
	ps.mu.Unlock()

	ps.broadcastStatus(models.StatusStarting, 0)

	// Stream stdout & stderr concurrently in background goroutines
	go ps.readStream(stdout)
	go ps.readStream(stderr)

	// Await process exit to trigger auto-restart or crash reporting
	go ps.waitProcess(cmd)

	return nil
}

func (ps *ProcessSupervisor) readStream(reader io.Reader) {
	scanner := bufio.NewScanner(reader)
	for scanner.Scan() {
		line := scanner.Text()
		timestamped := fmt.Sprintf("[%s] %s", time.Now().Format("15:04:05"), line)

		ps.mu.Lock()
		if len(ps.recentLogs) >= ps.maxLogLines {
			ps.recentLogs = ps.recentLogs[1:]
		}
		ps.recentLogs = append(ps.recentLogs, timestamped)

		// Detect online ready state from server log
		if ps.status == models.StatusStarting && (containsAny(line, "Server started.", "Server ready", "IPv4 supported")) {
			ps.status = models.StatusOnline
			listeners := make([]StatusListener, len(ps.statusListeners))
			copy(listeners, ps.statusListeners)
			ps.mu.Unlock()
			for _, l := range listeners {
				l(models.StatusOnline, 0)
			}
		} else {
			ps.mu.Unlock()
		}

		// Detect player connects and disconnects
		if m := playerConnectRegex.FindStringSubmatch(line); len(m) == 3 {
			pName := strings.TrimSpace(m[1])
			pXuid := strings.TrimSpace(m[2])
			now := time.Now()
			ps.mu.Lock()
			ps.activePlayers[pName] = models.ServerPlayer{
				Name:        pName,
				XUID:        pXuid,
				IsOnline:    true,
				ConnectedAt: &now,
			}
			ps.mu.Unlock()
		} else if m := playerDisconnectRegex.FindStringSubmatch(line); len(m) == 3 {
			pName := strings.TrimSpace(m[1])
			ps.mu.Lock()
			delete(ps.activePlayers, pName)
			ps.mu.Unlock()
		}

		ps.parseTickMetrics(line)

		if strings.Contains(line, "may be in use by another process") {
			ps.mu.Lock()
			ps.portConflictDetected = true
			ps.mu.Unlock()
		}

		ps.broadcastOutput(timestamped)
	}
}

func (ps *ProcessSupervisor) parseTickMetrics(line string) {
	// Ignore player chat lines ("<Player> tps: 5") so chat cannot spoof telemetry.
	if chatLineRegex.MatchString(line) {
		return
	}

	now := time.Now()

	// Detect server lag warnings: "Running 500ms behind, skipping 10 tick(s)"
	if lm := serverLagRegex.FindStringSubmatch(line); len(lm) == 3 {
		behindMs, _ := strconv.ParseFloat(lm[1], 64)
		skippedTicks, _ := strconv.ParseFloat(lm[2], 64)
		if skippedTicks > 0 {
			tickMs := 50.0 + (behindMs / skippedTicks)
			tps := 1000.0 / tickMs
			if tps > 20.0 {
				tps = 20.0
			}
			ps.mu.Lock()
			ps.lastReportedTPS = &tps
			ps.lastTPSTime = now
			ps.lastReportedMSPT = &tickMs
			ps.lastMSPTTime = now
			ps.mu.Unlock()
			return
		}
	}

	// Parse TPS and MSPT independently so we never fabricate MSPT = 1000 / TPS
	// (e.g. a healthy 20 TPS server is not necessarily at 50 ms MSPT).
	var parsedTPS *float64
	if tm := tpsLogRegex.FindStringSubmatch(line); len(tm) == 2 {
		if tVal, err := strconv.ParseFloat(tm[1], 64); err == nil && tVal > 0 && tVal <= 25.0 {
			if tVal > 20.0 {
				tVal = 20.0
			}
			parsedTPS = &tVal
		}
	}

	var parsedMSPT *float64
	if mm := msptLogRegex.FindStringSubmatch(line); len(mm) == 2 {
		if mVal, err := strconv.ParseFloat(mm[1], 64); err == nil && mVal > 0 && mVal <= 10000.0 {
			parsedMSPT = &mVal
		}
	}

	if parsedTPS != nil || parsedMSPT != nil {
		ps.mu.Lock()
		if parsedTPS != nil {
			ps.lastReportedTPS = parsedTPS
			ps.lastTPSTime = now
		}
		if parsedMSPT != nil {
			ps.lastReportedMSPT = parsedMSPT
			ps.lastMSPTTime = now
		}
		ps.mu.Unlock()
	}
}

// GetTickMetrics returns real TPS and MSPT metrics reported by BDS lag warnings
// or server profiler plugins (e.g. LeviOptimize). Each metric expires independently
// after 15 seconds and is never synthesized from the other or faked when unreported.
func (ps *ProcessSupervisor) GetTickMetrics() (*float64, *float64, bool) {
	ps.mu.RLock()
	defer ps.mu.RUnlock()

	if ps.status != models.StatusOnline {
		return nil, nil, false
	}

	var tps, mspt *float64
	measured := false
	if ps.lastReportedTPS != nil && !ps.lastTPSTime.IsZero() && time.Since(ps.lastTPSTime) < 15*time.Second {
		v := *ps.lastReportedTPS
		tps = &v
		measured = true
	}
	if ps.lastReportedMSPT != nil && !ps.lastMSPTTime.IsZero() && time.Since(ps.lastMSPTTime) < 15*time.Second {
		v := *ps.lastReportedMSPT
		mspt = &v
		measured = true
	}

	return tps, mspt, measured
}

// GetServerPort returns the configured IPv4 UDP port of the active server.
func (ps *ProcessSupervisor) GetServerPort() int {
	ps.mu.RLock()
	defer ps.mu.RUnlock()
	if ps.serverPort > 0 {
		return ps.serverPort
	}
	return 19132
}

func (ps *ProcessSupervisor) waitProcess(cmd *exec.Cmd) {
	err := cmd.Wait()

	exitCode := 0
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			exitCode = exitErr.ExitCode()
		} else {
			exitCode = -1
		}
	}

	ps.mu.Lock()
	ps.activePlayers = make(map[string]models.ServerPlayer)
	ps.lastReportedTPS = nil
	ps.lastTPSTime = time.Time{}
	ps.lastReportedMSPT = nil
	ps.lastMSPTTime = time.Time{}
	wasIntentional := ps.intentionalStop
	var newStatus models.ServerStatus
	if wasIntentional {
		newStatus = models.StatusOffline
	} else {
		newStatus = models.StatusCrashed
	}
	ps.status = newStatus
	ps.cmd = nil
	ps.stdin = nil
	if ps.job != nil {
		_ = ps.job.Close()
		ps.job = nil
	}
	autoRestart := ps.autoRestart && !wasIntentional
	serverPath := ps.serverPath

	// Protect against crash loop and port conflicts
	if autoRestart {
		if ps.portConflictDetected {
			autoRestart = false
			ps.recentLogs = append(ps.recentLogs, "[PORT CONFLICT] Server failed to bind UDP port (in use by another process). Auto-restart disabled.")
		} else {
			now := time.Now()
			if now.Sub(ps.lastRestart) > 60*time.Second {
				ps.restartCount = 0
			}
			ps.restartCount++
			ps.lastRestart = now
			if ps.restartCount > 3 {
				autoRestart = false // Stop infinite crash loops
				ps.recentLogs = append(ps.recentLogs, "[CRASH LOOP DETECTED] Server crashed 3 times within 60 seconds. Auto-restart disabled.")
			}
		}
	}
	ps.mu.Unlock()

	ps.broadcastStatus(newStatus, exitCode)

	if autoRestart {
		time.Sleep(3 * time.Second)
		_ = ps.Start(serverPath, true)
	}
}

// Stop gracefully stops the server by sending "stop" command, with timeout fallback to kill
func (ps *ProcessSupervisor) Stop(ctx context.Context) error {
	ps.mu.Lock()
	if ps.cmd == nil || ps.cmd.Process == nil {
		ps.status = models.StatusOffline
		ps.mu.Unlock()
		return nil
	}
	ps.intentionalStop = true
	ps.status = models.StatusStopping
	stdin := ps.stdin
	cmd := ps.cmd
	ps.mu.Unlock()

	ps.broadcastStatus(models.StatusStopping, 0)

	// Send "stop" command to stdin
	if stdin != nil {
		_, _ = stdin.Write([]byte("stop" + platform.ConsoleEOL()))
	}

	done := make(chan struct{})
	go func() {
		for {
			ps.mu.RLock()
			currentCmd := ps.cmd
			ps.mu.RUnlock()
			if currentCmd == nil {
				close(done)
				return
			}
			time.Sleep(200 * time.Millisecond)
		}
	}()

	forceKillOwned := func() {
		ps.mu.Lock()
		job := ps.job
		ps.job = nil
		ps.mu.Unlock()
		if job != nil {
			_ = job.Terminate(1)
			_ = job.Close()
		}
		if cmd != nil && cmd.Process != nil {
			platform.KillProcessTree(cmd)
		}
	}

	select {
	case <-done:
		return nil
	case <-time.After(10 * time.Second):
		// Force kill only the process tree we own if not stopped within 10s
		forceKillOwned()
		return nil
	case <-ctx.Done():
		forceKillOwned()
		return ctx.Err()
	}
}

// SendCommand sends command string to server stdin
func (ps *ProcessSupervisor) SendCommand(cmdText string) error {
	ps.mu.RLock()
	defer ps.mu.RUnlock()

	if ps.stdin == nil || ps.status != models.StatusOnline && ps.status != models.StatusStarting {
		return fmt.Errorf("server is not currently running")
	}

	_, err := ps.stdin.Write([]byte(cmdText + platform.ConsoleEOL()))
	return err
}

func findLinuxLipForRun(serverPath string) string {
	candidates := []string{filepath.Join(serverPath, "lip")}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		candidates = append(candidates, filepath.Join(home, ".llsm", "tools", "lip"))
	}
	for _, c := range candidates {
		if fi, err := os.Stat(c); err == nil && !fi.IsDir() && fi.Mode()&0111 != 0 {
			return c
		}
	}
	if p, err := exec.LookPath("lip"); err == nil {
		return p
	}
	return ""
}

func (ps *ProcessSupervisor) broadcastOutput(line string) {
	ps.mu.RLock()
	listeners := make([]OutputListener, len(ps.outputListeners))
	copy(listeners, ps.outputListeners)
	ps.mu.RUnlock()

	for _, l := range listeners {
		l(line)
	}
}

func (ps *ProcessSupervisor) broadcastStatus(s models.ServerStatus, exitCode int) {
	ps.mu.RLock()
	listeners := make([]StatusListener, len(ps.statusListeners))
	copy(listeners, ps.statusListeners)
	ps.mu.RUnlock()

	for _, l := range listeners {
		l(s, exitCode)
	}
}

func containsAny(s string, substrs ...string) bool {
	for _, sub := range substrs {
		if sub != "" && strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

func (ps *ProcessSupervisor) GetActivePlayers() []models.ServerPlayer {
	ps.mu.RLock()
	defer ps.mu.RUnlock()
	players := make([]models.ServerPlayer, 0, len(ps.activePlayers))
	for _, p := range ps.activePlayers {
		players = append(players, p)
	}
	return players
}

func (ps *ProcessSupervisor) GetServerPath() string {
	ps.mu.RLock()
	defer ps.mu.RUnlock()
	return ps.serverPath
}

