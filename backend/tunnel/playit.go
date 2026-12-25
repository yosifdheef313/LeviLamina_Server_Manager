package tunnel

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"levilamina-server-manager/backend/models"
	"levilamina-server-manager/backend/platform"
)

const (
	playitReleaseAPI    = "https://api.github.com/repos/playit-cloud/playit-agent/releases/latest"
	playitAPIBase       = "https://api.playit.gg"
	playitIPCVersion    = 3
	publicIPIfURL       = "https://api.ipify.org"
	maxBinarySizeByte   = 64 * 1024 * 1024
	defaultBedrockPort  = 19132
	maxPlayitReconnects = 5
)

type ghRelease struct {
	TagName string    `json:"tag_name"`
	Assets  []ghAsset `json:"assets"`
}

type ghAsset struct {
	Name   string `json:"name"`
	URL    string `json:"browser_download_url"`
	Size   int64  `json:"size"`
	Digest string `json:"digest"`
}

// PlayitManager downloads, verifies, claims, and supervises the official signed
// playitd / playit v2+ binaries via native JSON-lines IPC over stdio (no Windows
// service installation required, and playitd exits automatically when stdin closes).
type PlayitManager struct {
	mu                     sync.Mutex
	llsmDir                string
	apiBase                string
	httpClient             *http.Client
	status                 models.PlayitStatus
	emit                   func(models.PlayitStatus)
	openBrowser            func(string)
	cmd                    *exec.Cmd
	stdin                  io.WriteCloser
	cancelRun              context.CancelFunc
	claimCancel            context.CancelFunc
	reconnectCancel        context.CancelFunc
	probeCancel            context.CancelFunc
	reqSeq                 atomic.Uint64
	targetPort             int
	wantRunning            bool
	fatalStop              bool
	reconnectAttempt       int
	agentSecret            string
	pendingSecret          string
	autoCreateAttempted    bool
	autoCreateRunning      bool
	lastAutoOpenedClaimURL string
	lastRundataAt          time.Time
	rundataCache           map[string]rundataTunnelMeta
	rundataRunning         bool
	probeRelayRunning      bool
	lastRelayProbeAt       time.Time
}

type rundataTunnelMeta struct {
	ID              string
	TunnelType      string
	Proto           string
	AssignedDomain  string
	CustomDomain    string
	ExternalPort    int
	ExternalPortEnd int
	LocalIP         string
	LocalPort       int
}

func NewPlayitManager(llsmDir string) *PlayitManager {
	if strings.TrimSpace(llsmDir) == "" {
		home, _ := os.UserHomeDir()
		llsmDir = filepath.Join(home, ".llsm")
	}
	m := &PlayitManager{
		llsmDir: llsmDir,
		apiBase: playitAPIBase,
		httpClient: &http.Client{
			Timeout: 60 * time.Second,
		},
		targetPort: defaultBedrockPort,
		status: models.PlayitStatus{
			State:         "stopped",
			Tunnels:       []models.PlayitTunnelInfo{},
			TargetPort:    defaultBedrockPort,
			MaxReconnects: maxPlayitReconnects,
		},
	}
	m.refreshDiskFlagsLocked()
	return m
}

func (m *PlayitManager) SetListener(fn func(models.PlayitStatus)) {
	m.mu.Lock()
	m.emit = fn
	m.mu.Unlock()
}

// SetBrowserOpener registers a callback invoked once per newly generated claim URL.
func (m *PlayitManager) SetBrowserOpener(fn func(url string)) {
	m.mu.Lock()
	m.openBrowser = fn
	m.mu.Unlock()
}

func normalizePort(port int) int {
	if port <= 0 || port > 65535 {
		return defaultBedrockPort
	}
	return port
}

// SetTargetPort updates the local Bedrock UDP port monitored and used for tunnel auto-setup.
func (m *PlayitManager) SetTargetPort(port int) models.PlayitStatus {
	port = normalizePort(port)
	ready := isUDPPortInUse(port)
	m.mu.Lock()
	changed := m.targetPort != port || m.status.TargetPort != port || m.status.LocalServerReady != ready
	m.targetPort = port
	m.status.TargetPort = port
	m.status.LocalServerReady = ready
	if changed {
		m.publishLocked()
	}
	snap := m.snapshotLocked()
	m.mu.Unlock()
	return snap
}

func (m *PlayitManager) getTargetPort() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return normalizePort(m.targetPort)
}

// isUDPPortInUse probes whether a local server is actively bound to the given UDP port.
// Sockets created for probing are closed immediately so the game server is never blocked.
func isUDPPortInUse(port int) bool {
	port = normalizePort(port)
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port})
	if err != nil {
		return true
	}
	_ = conn.Close()
	// Also probe 0.0.0.0 in case the OS permits binding loopback alongside a wildcard socket.
	connAll, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4zero, Port: port})
	if err != nil {
		return true
	}
	_ = connAll.Close()
	return false
}

// parsePlayitSecretFile extracts the agent secret from playit.toml without logging or exposing it.
func parsePlayitSecretFile(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	for _, rawLine := range strings.Split(string(data), "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if idx := strings.IndexByte(line, '#'); idx >= 0 {
			line = strings.TrimSpace(line[:idx])
		}
		eq := strings.IndexByte(line, '=')
		if eq <= 0 {
			continue
		}
		key := strings.TrimSpace(strings.ToLower(line[:eq]))
		if key != "secret_key" && key != "secret" {
			continue
		}
		val := strings.TrimSpace(line[eq+1:])
		val = strings.Trim(val, `"'`)
		if val != "" {
			return val
		}
	}
	return ""
}

func (m *PlayitManager) loadSecretLocked() string {
	if m.agentSecret != "" {
		return m.agentSecret
	}
	if sec := parsePlayitSecretFile(m.secretPath()); sec != "" {
		m.agentSecret = sec
		return sec
	}
	return ""
}

func isUnverifiedAccountStatus(status string) bool {
	s := strings.ToLower(strings.TrimSpace(status))
	if s == "" {
		return false
	}
	return strings.Contains(s, "guest") || strings.Contains(s, "not-verified") || strings.Contains(s, "not_verified") || strings.Contains(s, "unverified")
}

func reconnectDelay(attempt int) time.Duration {
	switch attempt {
	case 1:
		return 2 * time.Second
	case 2:
		return 4 * time.Second
	case 3:
		return 8 * time.Second
	case 4:
		return 15 * time.Second
	default:
		return 30 * time.Second
	}
}

func (m *PlayitManager) binDir() string { return filepath.Join(m.llsmDir, "bin") }
func (m *PlayitManager) cliPath() string {
	if runtime.GOOS == "windows" {
		return filepath.Join(m.binDir(), "playit.exe")
	}
	return filepath.Join(m.binDir(), "playit")
}
func (m *PlayitManager) daemonPath() string {
	if runtime.GOOS == "windows" {
		return filepath.Join(m.binDir(), "playitd.exe")
	}
	return filepath.Join(m.binDir(), "playitd")
}
func (m *PlayitManager) stateDir() string   { return filepath.Join(m.llsmDir, "playit") }
func (m *PlayitManager) secretPath() string { return filepath.Join(m.stateDir(), "playit.toml") }

func (m *PlayitManager) refreshDiskFlagsLocked() {
	_, cliErr := os.Stat(m.cliPath())
	_, dErr := os.Stat(m.daemonPath())
	m.status.Installed = cliErr == nil && dErr == nil
	fi, err := os.Stat(m.secretPath())
	m.status.HasSecret = err == nil && fi.Size() > 0
}

func (m *PlayitManager) snapshotLocked() models.PlayitStatus {
	cp := m.status
	if m.status.Tunnels != nil {
		cp.Tunnels = make([]models.PlayitTunnelInfo, len(m.status.Tunnels))
		copy(cp.Tunnels, m.status.Tunnels)
	} else {
		cp.Tunnels = []models.PlayitTunnelInfo{}
	}
	return cp
}

func (m *PlayitManager) publishLocked() {
	m.status.UpdatedAt = time.Now().Format(time.RFC3339)
	cb := m.emit
	snap := m.snapshotLocked()
	if cb != nil {
		go cb(snap)
	}
}

func (m *PlayitManager) GetStatus() models.PlayitStatus {
	port := m.getTargetPort()
	ready := isUDPPortInUse(port)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.refreshDiskFlagsLocked()
	m.status.TargetPort = port
	m.status.LocalServerReady = ready
	m.status.MaxReconnects = maxPlayitReconnects
	return m.snapshotLocked()
}

func hiddenCmd(ctx context.Context, name string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, name, args...)
	platform.SetHidden(cmd, true)
	return cmd
}

func pickPlayitAssets(assets []ghAsset) (cli, daemon *ghAsset) {
	return pickPlayitAssetsForPlatform(assets, runtime.GOOS, runtime.GOARCH)
}

func pickPlayitAssetsForPlatform(assets []ghAsset, goos, goarch string) (cli, daemon *ghAsset) {
	pick := func(preferred, fallback string) *ghAsset {
		var fb *ghAsset
		for i := range assets {
			name := strings.ToLower(assets[i].Name)
			if name == preferred {
				return &assets[i]
			}
			if fallback != "" && name == fallback {
				fb = &assets[i]
			}
		}
		return fb
	}
	if goos == "windows" {
		cli = pick("playit-windows-x86_64-signed.exe", "playit-windows-x86_64.exe")
		daemon = pick("playitd-windows-x86_64-signed.exe", "playitd-windows-x86_64.exe")
		return cli, daemon
	}
	arch := "amd64"
	if goarch == "arm64" {
		arch = "aarch64"
	}
	// Per playit-cloud/playit-agent build-release.yml, playit-linux-<arch> is playitd
	// and playit-cli-linux-<arch> is playit-cli.
	cli = pick("playit-cli-linux-"+arch, "")
	daemon = pick("playit-linux-"+arch, "")
	return cli, daemon
}

func parseSHA256Digest(digest string) string {
	d := strings.TrimSpace(strings.ToLower(digest))
	d = strings.TrimPrefix(d, "sha256:")
	if len(d) == 64 {
		return d
	}
	return ""
}

func (m *PlayitManager) downloadVerified(ctx context.Context, asset ghAsset, destPath string) error {
	if err := os.MkdirAll(filepath.Dir(destPath), 0755); err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, "GET", asset.URL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "LeviLaminaServerManager/1.4.0")

	resp, err := m.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d downloading %s", resp.StatusCode, asset.Name)
	}

	tmpPath := destPath + ".tmp"
	f, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0755)
	if err != nil {
		return err
	}
	hasher := sha256.New()
	written, copyErr := io.Copy(io.MultiWriter(f, hasher), io.LimitReader(resp.Body, maxBinarySizeByte))
	closeErr := f.Close()
	if copyErr != nil || closeErr != nil || written == 0 {
		_ = os.Remove(tmpPath)
		if copyErr != nil {
			return copyErr
		}
		if closeErr != nil {
			return closeErr
		}
		return fmt.Errorf("empty download for %s", asset.Name)
	}

	expected := parseSHA256Digest(asset.Digest)
	if expected != "" {
		actual := hex.EncodeToString(hasher.Sum(nil))
		if actual != expected {
			_ = os.Remove(tmpPath)
			return fmt.Errorf("ERR_TUNNEL_HASH_MISMATCH: SHA-256 mismatch for %s (got %s, want %s)", asset.Name, actual, expected)
		}
	}

	_ = os.Remove(destPath)
	if err := os.Rename(tmpPath, destPath); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}

// EnsureInstalled downloads the latest signed Playit CLI and daemon binaries if missing.
func (m *PlayitManager) EnsureInstalled(ctx context.Context) error {
	m.mu.Lock()
	m.refreshDiskFlagsLocked()
	alreadyInstalled := m.status.Installed
	m.mu.Unlock()
	if alreadyInstalled {
		return nil
	}

	m.mu.Lock()
	m.status.State = "downloading"
	m.status.Error = ""
	m.status.Message = "Downloading official signed Playit.gg agent..."
	m.publishLocked()
	m.mu.Unlock()

	req, err := http.NewRequestWithContext(ctx, "GET", playitReleaseAPI, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "LeviLaminaServerManager/1.4.0")
	req.Header.Set("Accept", "application/vnd.github+json")

	resp, err := m.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("ERR_TUNNEL_DOWNLOAD: failed to query Playit release API: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("ERR_TUNNEL_DOWNLOAD: GitHub API returned HTTP %d", resp.StatusCode)
	}
	var rel ghRelease
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4*1024*1024)).Decode(&rel); err != nil {
		return fmt.Errorf("ERR_TUNNEL_DOWNLOAD: invalid release metadata: %w", err)
	}

	cliAsset, daemonAsset := pickPlayitAssets(rel.Assets)
	if cliAsset == nil || daemonAsset == nil {
		return fmt.Errorf("ERR_TUNNEL_DOWNLOAD: Windows x64 binaries not found in Playit release %s", rel.TagName)
	}

	if err := m.downloadVerified(ctx, *cliAsset, m.cliPath()); err != nil {
		return err
	}
	if err := m.downloadVerified(ctx, *daemonAsset, m.daemonPath()); err != nil {
		return err
	}

	m.mu.Lock()
	m.status.Installed = true
	m.status.AgentVersion = strings.TrimPrefix(rel.TagName, "v")
	m.status.Message = fmt.Sprintf("Installed Playit.gg agent v%s", m.status.AgentVersion)
	m.publishLocked()
	m.mu.Unlock()
	return nil
}

// Start ensures Playit binaries are present, spawns playitd over stdio IPC, and
// automatically links the account / provisions a Bedrock UDP tunnel.
func (m *PlayitManager) Start() (models.PlayitStatus, error) {
	return m.StartForPort(m.getTargetPort())
}

// StartForPort starts the Playit.gg tunnel targeting the specified local Bedrock UDP port.
func (m *PlayitManager) StartForPort(port int) (models.PlayitStatus, error) {
	port = normalizePort(port)
	ready := isUDPPortInUse(port)

	m.mu.Lock()
	m.targetPort = port
	m.status.TargetPort = port
	m.status.LocalServerReady = ready
	m.status.MaxReconnects = maxPlayitReconnects
	m.wantRunning = true
	m.fatalStop = false

	if m.cmd != nil && m.cmd.Process != nil {
		needEnsure := m.status.State == "online" && len(m.status.Tunnels) == 0 && m.status.PendingTunnels == 0 && !m.autoCreateAttempted && !m.autoCreateRunning && !isUnverifiedAccountStatus(m.status.AccountStatus)
		m.publishLocked()
		snap := m.snapshotLocked()
		m.mu.Unlock()
		if needEnsure {
			go m.ensureBedrockTunnel(port, false)
		}
		return snap, nil
	}

	if m.reconnectCancel != nil {
		m.reconnectCancel()
		m.reconnectCancel = nil
	}
	m.reconnectAttempt = 0
	m.status.Reconnecting = false
	m.status.ReconnectAttempt = 0
	m.autoCreateAttempted = false
	m.status.AutoSetupState = ""
	m.status.AutoSetupMessage = ""
	m.status.State = "starting"
	m.status.Error = ""
	m.status.Message = "Preparing Playit.gg tunnel..."
	m.publishLocked()
	m.mu.Unlock()

	dlCtx, dlCancel := context.WithTimeout(context.Background(), 2*time.Minute)
	if err := m.EnsureInstalled(dlCtx); err != nil {
		dlCancel()
		m.mu.Lock()
		m.wantRunning = false
		m.status.State = "error"
		m.status.Error = err.Error()
		m.status.Message = "Failed to install Playit.gg agent"
		m.publishLocked()
		snap := m.snapshotLocked()
		m.mu.Unlock()
		return snap, err
	}
	dlCancel()

	if err := os.MkdirAll(m.stateDir(), 0755); err != nil {
		return m.GetStatus(), err
	}

	return m.spawnDaemon(false)
}

// Reconnect cleanly restarts playitd and resets auto-reconnect and tunnel setup guards.
func (m *PlayitManager) Reconnect(port int) (models.PlayitStatus, error) {
	_ = m.Stop()
	return m.StartForPort(port)
}

func (m *PlayitManager) startPortProbeLocked() {
	if m.probeCancel != nil {
		return
	}
	probeCtx, cancel := context.WithCancel(context.Background())
	m.probeCancel = cancel
	go func() {
		ticker := time.NewTicker(2 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-probeCtx.Done():
				return
			case <-ticker.C:
				port := m.getTargetPort()
				ready := isUDPPortInUse(port)
				m.mu.Lock()
				if m.status.LocalServerReady != ready || m.status.TargetPort != port {
					m.status.LocalServerReady = ready
					m.status.TargetPort = port
					m.publishLocked()
				}
				m.mu.Unlock()
			}
		}
	}()
}

func (m *PlayitManager) stopPortProbeLocked() {
	if m.probeCancel != nil {
		m.probeCancel()
		m.probeCancel = nil
	}
}

func (m *PlayitManager) spawnDaemon(isReconnect bool) (models.PlayitStatus, error) {
	runCtx, cancelRun := context.WithCancel(context.Background())
	cmd := hiddenCmd(runCtx, m.daemonPath(), "--ipc", "stdio", "--secret-path", m.secretPath())
	stdin, err := cmd.StdinPipe()
	if err != nil {
		cancelRun()
		return m.GetStatus(), err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		cancelRun()
		return m.GetStatus(), err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		_ = stdin.Close()
		cancelRun()
		return m.GetStatus(), err
	}

	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		cancelRun()
		m.mu.Lock()
		m.status.State = "error"
		m.status.Error = fmt.Sprintf("ERR_TUNNEL_START: %v", err)
		m.status.Message = "Failed to launch playitd"
		m.status.Reconnecting = false
		m.publishLocked()
		snap := m.snapshotLocked()
		m.mu.Unlock()
		return snap, err
	}

	m.mu.Lock()
	m.cmd = cmd
	m.stdin = stdin
	m.cancelRun = cancelRun
	m.status.State = "connecting"
	if !isReconnect {
		m.status.Error = ""
		m.status.Message = "Connecting to Playit.gg..."
	} else {
		m.status.Message = fmt.Sprintf("Reconnecting to Playit.gg (attempt %d/%d)...", m.reconnectAttempt, maxPlayitReconnects)
	}
	m.startPortProbeLocked()
	m.publishLocked()
	snap := m.snapshotLocked()
	m.mu.Unlock()

	go m.readLoop(cmd, stdout)
	go m.readStderr(cmd, stderr)
	go m.waitForDaemonExit(cmd)

	// Subscribe to live status/lifecycle/stats updates over IPC v3.
	_ = m.sendRequest(map[string]any{"type": "subscribe"})
	return snap, nil
}

func (m *PlayitManager) waitForDaemonExit(cmd *exec.Cmd) {
	_ = cmd.Wait()
	m.mu.Lock()
	if m.cmd != cmd {
		m.mu.Unlock()
		return
	}
	m.cmd = nil
	m.stdin = nil
	if m.claimCancel != nil {
		m.claimCancel()
		m.claimCancel = nil
	}
	if m.cancelRun != nil {
		m.cancelRun()
		m.cancelRun = nil
	}
	m.status.ActiveUDP = 0
	m.status.ActiveTCP = 0

	shouldReconnect := m.wantRunning && !m.fatalStop
	if shouldReconnect && m.reconnectAttempt < maxPlayitReconnects {
		m.reconnectAttempt++
		attempt := m.reconnectAttempt
		delay := reconnectDelay(attempt)
		reconnCtx, reconnCancel := context.WithCancel(context.Background())
		m.reconnectCancel = reconnCancel
		m.status.State = "connecting"
		m.status.Reconnecting = true
		m.status.ReconnectAttempt = attempt
		m.status.MaxReconnects = maxPlayitReconnects
		m.status.Message = fmt.Sprintf("Tunnel dropped — reconnecting in %ds (attempt %d/%d)...", int(delay.Seconds()), attempt, maxPlayitReconnects)
		m.publishLocked()
		m.mu.Unlock()

		go func() {
			select {
			case <-reconnCtx.Done():
				return
			case <-time.After(delay):
			}
			m.mu.Lock()
			if !m.wantRunning || m.fatalStop || m.cmd != nil {
				m.mu.Unlock()
				return
			}
			m.reconnectCancel = nil
			m.mu.Unlock()
			_, _ = m.spawnDaemon(true)
		}()
		return
	}

	m.stopPortProbeLocked()
	m.status.Reconnecting = false
	if shouldReconnect && m.reconnectAttempt >= maxPlayitReconnects {
		m.wantRunning = false
		m.status.State = "error"
		m.status.Error = "ERR_TUNNEL_CRASHED: playitd exited repeatedly. Click Reconnect to try again."
		m.status.Message = "Connection lost after multiple retries"
	} else if m.status.State != "error" {
		m.status.State = "stopped"
		m.status.Message = "Tunnel stopped"
	}
	m.publishLocked()
	m.mu.Unlock()
}

func (m *PlayitManager) sendRequest(req map[string]any) error {
	m.mu.Lock()
	w := m.stdin
	m.mu.Unlock()
	if w == nil {
		return fmt.Errorf("playitd stdin not connected")
	}
	env := map[string]any{
		"ipc_version": playitIPCVersion,
		"request_id":  m.reqSeq.Add(1),
		"request":     req,
	}
	b, err := json.Marshal(env)
	if err != nil {
		return err
	}
	b = append(b, '\n')
	_, err = w.Write(b)
	return err
}

func (m *PlayitManager) Stop() error {
	m.mu.Lock()
	m.wantRunning = false
	m.fatalStop = true
	if m.reconnectCancel != nil {
		m.reconnectCancel()
		m.reconnectCancel = nil
	}
	if m.claimCancel != nil {
		m.claimCancel()
		m.claimCancel = nil
	}
	m.stopPortProbeLocked()
	cmd := m.cmd
	stdin := m.stdin
	cancel := m.cancelRun
	m.cmd = nil
	m.stdin = nil
	m.cancelRun = nil
	m.reconnectAttempt = 0
	m.lastAutoOpenedClaimURL = ""
	m.status.Reconnecting = false
	m.status.ReconnectAttempt = 0
	m.status.State = "stopped"
	m.status.ClaimURL = ""
	m.status.ClaimCode = ""
	m.status.Message = "Tunnel stopped"
	m.status.ActiveUDP = 0
	m.status.ActiveTCP = 0
	m.publishLocked()
	m.mu.Unlock()

	if stdin != nil {
		_ = stdin.Close()
	}
	if cancel != nil {
		cancel()
	}
	if cmd != nil && cmd.Process != nil {
		done := make(chan struct{})
		go func() {
			_, _ = cmd.Process.Wait()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			_ = cmd.Process.Kill()
		}
	}
	return nil
}

// ResetAccount clears the saved Playit secret so the user can link a different account or re-claim.
func (m *PlayitManager) ResetAccount() error {
	m.mu.Lock()
	running := m.stdin != nil
	m.mu.Unlock()
	if running {
		_ = m.sendRequest(map[string]any{"type": "reset_secret"})
		_ = m.Stop()
	}
	_ = os.Remove(m.secretPath())
	m.mu.Lock()
	m.rundataCache = nil
	m.lastRundataAt = time.Time{}
	m.lastRelayProbeAt = time.Time{}
	m.agentSecret = ""
	m.pendingSecret = ""
	m.autoCreateAttempted = false
	m.lastAutoOpenedClaimURL = ""
	m.status.HasSecret = false
	m.status.ClaimURL = ""
	m.status.ClaimCode = ""
	m.status.Tunnels = []models.PlayitTunnelInfo{}
	m.status.PendingTunnels = 0
	m.status.AccountStatus = ""
	m.status.LoginLink = ""
	m.status.AutoSetupState = ""
	m.status.AutoSetupMessage = ""
	m.status.RelayReachable = nil
	m.status.RelayPingMs = 0
	m.status.RelayVersion = ""
	m.status.DiagSummary = ""
	m.status.Error = ""
	m.status.Message = "Playit.gg account unlinked. Click Start Tunnel to link again."
	m.publishLocked()
	m.mu.Unlock()
	return nil
}

func (m *PlayitManager) startClaimFlow() {
	m.mu.Lock()
	if m.claimCancel != nil || m.cmd == nil {
		m.mu.Unlock()
		return
	}
	claimCtx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	m.claimCancel = cancel
	cli := m.cliPath()
	m.status.State = "needs_claim"
	m.status.Message = "Generating one-time Playit.gg claim link..."
	m.publishLocked()
	m.mu.Unlock()

	go func() {
		defer func() {
			m.mu.Lock()
			if m.claimCancel != nil {
				m.claimCancel()
				m.claimCancel = nil
			}
			m.mu.Unlock()
		}()

		codeOut, err := hiddenCmd(claimCtx, cli, "claim", "generate").Output()
		if err != nil {
			if claimCtx.Err() != nil {
				return
			}
			m.setClaimError(fmt.Errorf("ERR_TUNNEL_CLAIM: failed to generate claim code: %w", err))
			return
		}
		code := strings.TrimSpace(string(codeOut))
		if code == "" {
			m.setClaimError(fmt.Errorf("ERR_TUNNEL_CLAIM: empty claim code returned"))
			return
		}

		urlOut, err := hiddenCmd(claimCtx, cli, "claim", "url", code, "--name", "LeviLamina Server Manager").Output()
		claimURL := strings.TrimSpace(string(urlOut))
		if err != nil || !strings.HasPrefix(claimURL, "https://") {
			claimURL = "https://playit.gg/claim/" + code
		}

		m.mu.Lock()
		m.status.State = "needs_claim"
		m.status.ClaimCode = code
		m.status.ClaimURL = claimURL
		m.status.Message = "Opened claim link in your browser — approve this server once."
		openFn := m.openBrowser
		shouldOpen := openFn != nil && claimURL != "" && m.lastAutoOpenedClaimURL != claimURL
		if shouldOpen {
			m.lastAutoOpenedClaimURL = claimURL
		}
		apiBase := m.apiBase
		if apiBase == "" {
			apiBase = playitAPIBase
		}
		agentVer := m.status.AgentVersion
		m.publishLocked()
		m.mu.Unlock()

		if shouldOpen {
			go openFn(claimURL)
		}

		if agentVer == "" {
			agentVer = "2.1.1"
		}
		secret, err := m.claimAssignableSecret(claimCtx, apiBase, code, "playit "+agentVer)
		if err != nil {
			if claimCtx.Err() != nil {
				return
			}
			m.setClaimError(err)
			return
		}

		m.mu.Lock()
		m.pendingSecret = secret
		m.status.ClaimURL = ""
		m.status.ClaimCode = ""
		m.status.State = "connecting"
		m.status.Error = ""
		m.status.Message = "Account approved! Saving key and connecting tunnel..."
		m.publishLocked()
		m.mu.Unlock()

		// Do not mark HasSecret=true until playitd confirms set_secret succeeded over IPC.
		if err := m.sendRequest(map[string]any{"type": "set_secret", "secret": secret}); err != nil {
			m.mu.Lock()
			m.pendingSecret = ""
			m.mu.Unlock()
			m.setClaimError(fmt.Errorf("ERR_TUNNEL_CLAIM: failed sending secret to playitd: %w", err))
		}
	}()
}

type playitAPIResponse struct {
	Status string          `json:"status"`
	Data   json.RawMessage `json:"data"`
}

func (m *PlayitManager) postPlayitAPI(ctx context.Context, apiBase, path string, payload any) (*playitAPIResponse, error) {
	return m.postPlayitAPIAuth(ctx, apiBase, path, "", payload)
}

func (m *PlayitManager) postPlayitAPIAuth(ctx context.Context, apiBase, path, secret string, payload any) (*playitAPIResponse, error) {
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(apiBase, "/")+path, bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "LeviLaminaServerManager/1.4.0")
	if strings.TrimSpace(secret) != "" {
		req.Header.Set("Authorization", "Agent-Key "+strings.TrimSpace(secret))
	}

	resp, err := m.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	var out playitAPIResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1024*1024)).Decode(&out); err != nil {
		return nil, fmt.Errorf("HTTP %d invalid API response: %w", resp.StatusCode, err)
	}
	return &out, nil
}

// EnsureBedrockTunnel checks the linked Playit.gg account and automatically provisions a
// Minecraft Bedrock UDP tunnel pointing to 127.0.0.1:<port> when none exists yet.
func (m *PlayitManager) EnsureBedrockTunnel(port int) models.PlayitStatus {
	port = normalizePort(port)
	m.SetTargetPort(port)
	m.ensureBedrockTunnel(port, true)
	return m.GetStatus()
}

func (m *PlayitManager) ensureBedrockTunnel(port int, manual bool) {
	port = normalizePort(port)
	m.mu.Lock()
	if m.autoCreateRunning {
		m.mu.Unlock()
		return
	}
	if !manual && m.autoCreateAttempted {
		m.mu.Unlock()
		return
	}
	secret := m.loadSecretLocked()
	apiBase := m.apiBase
	if apiBase == "" {
		apiBase = playitAPIBase
	}
	if secret == "" {
		if manual {
			m.status.AutoSetupState = "failed"
			m.status.AutoSetupMessage = "Link your Playit.gg account first before creating a tunnel."
			m.publishLocked()
		}
		m.mu.Unlock()
		return
	}
	m.autoCreateAttempted = true
	m.autoCreateRunning = true
	m.status.AutoSetupState = "working"
	m.status.AutoSetupMessage = fmt.Sprintf("Checking account and creating Bedrock UDP tunnel for 127.0.0.1:%d...", port)
	m.publishLocked()
	m.mu.Unlock()

	defer func() {
		m.mu.Lock()
		m.autoCreateRunning = false
		m.mu.Unlock()
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	// 1. Inspect current agent ID, account verification status, and existing tunnels.
	rdRes, err := m.postPlayitAPIAuth(ctx, apiBase, "/agents/rundata", secret, map[string]any{})
	if err != nil {
		m.setAutoSetupResult("failed", fmt.Sprintf("Could not reach Playit.gg API (%v). Retry or add the tunnel in the dashboard.", err))
		return
	}
	if rdRes.Status != "success" {
		state, msg := classifyTunnelCreateError(string(rdRes.Data))
		m.setAutoSetupResult(state, msg)
		return
	}

	var rundata struct {
		AgentID       string            `json:"agent_id"`
		AccountStatus string            `json:"account_status"`
		Tunnels       []json.RawMessage `json:"tunnels"`
		Pending       []json.RawMessage `json:"pending"`
	}
	if err := json.Unmarshal(rdRes.Data, &rundata); err != nil {
		m.setAutoSetupResult("failed", "Received unexpected agent metadata from Playit.gg.")
		return
	}

	if isUnverifiedAccountStatus(rundata.AccountStatus) {
		m.mu.Lock()
		m.status.AccountStatus = rundata.AccountStatus
		m.mu.Unlock()
		m.setAutoSetupResult("needs_verification", "Verify your email on Playit.gg first, then click Retry Auto-Setup.")
		return
	}

	if len(rundata.Tunnels) > 0 {
		m.setAutoSetupResult("exists", "Bedrock tunnel already exists on your Playit.gg account.")
		return
	}
	if len(rundata.Pending) > 0 {
		m.setAutoSetupResult("created", "Your Playit.gg tunnel is pending activation — it will appear here automatically.")
		return
	}
	if strings.TrimSpace(rundata.AgentID) == "" {
		m.setAutoSetupResult("manual_required", "Playit.gg did not return an agent ID for auto-setup. Add the tunnel once in the dashboard.")
		return
	}

	// 2. Provision a Minecraft Bedrock (UDP) tunnel targeting 127.0.0.1:<port>.
	createPayload := map[string]any{
		"name":        "LeviLamina Bedrock Server",
		"tunnel_type": "minecraft-bedrock",
		"port_type":   "udp",
		"port_count":  1,
		"origin": map[string]any{
			"type": "agent",
			"data": map[string]any{
				"agent_id":   rundata.AgentID,
				"local_ip":   "127.0.0.1",
				"local_port": port,
			},
		},
		"enabled": true,
	}
	crRes, err := m.postPlayitAPIAuth(ctx, apiBase, "/tunnels/create", secret, createPayload)
	if err != nil {
		m.setAutoSetupResult("failed", fmt.Sprintf("Failed to create tunnel automatically (%v). Click Retry or open the dashboard.", err))
		return
	}
	if crRes.Status != "success" {
		state, msg := classifyTunnelCreateError(string(crRes.Data))
		m.setAutoSetupResult(state, msg)
		return
	}

	m.setAutoSetupResult("created", fmt.Sprintf("Created Bedrock UDP tunnel for 127.0.0.1:%d — waiting for Playit.gg to assign your address...", port))
}

// SetNetworkContext attaches the detected OS network profile and server transport
// so smart diagnostics can evaluate firewall/tunnel compatibility accurately.
func (m *PlayitManager) SetNetworkContext(profile, iface, transport string) models.PlayitStatus {
	m.mu.Lock()
	m.status.NetworkProfile = strings.TrimSpace(profile)
	m.status.NetworkInterface = strings.TrimSpace(iface)
	m.status.ServerTransport = strings.ToLower(strings.TrimSpace(transport))
	m.updateDiagSummaryLocked()
	m.publishLocked()
	snap := m.snapshotLocked()
	m.mu.Unlock()
	return snap
}

// RefreshStatus queries /agents/rundata for exact allocated ports/tunnel types and
// runs a live end-to-end RakNet UDP ping against the external Playit endpoint.
func (m *PlayitManager) RefreshStatus(port int) models.PlayitStatus {
	m.SetTargetPort(port)
	m.enrichFromRundata(true)
	m.probeActiveRelay(true)
	m.mu.Lock()
	m.updateDiagSummaryLocked()
	m.publishLocked()
	snap := m.snapshotLocked()
	m.mu.Unlock()
	return snap
}

func (m *PlayitManager) enrichFromRundata(force bool) {
	m.mu.Lock()
	if m.rundataRunning {
		m.mu.Unlock()
		return
	}
	if !force && !m.lastRundataAt.IsZero() && time.Since(m.lastRundataAt) < 15*time.Second {
		m.mu.Unlock()
		return
	}
	secret := m.loadSecretLocked()
	apiBase := m.apiBase
	if apiBase == "" {
		apiBase = playitAPIBase
	}
	if secret == "" {
		m.mu.Unlock()
		return
	}
	m.rundataRunning = true
	m.mu.Unlock()

	defer func() {
		m.mu.Lock()
		m.rundataRunning = false
		m.mu.Unlock()
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	res, err := m.postPlayitAPIAuth(ctx, apiBase, "/agents/rundata", secret, map[string]any{})
	if err != nil || res.Status != "success" {
		return
	}

	var parsed struct {
		AccountStatus string `json:"account_status"`
		Tunnels       []struct {
			ID             string `json:"id"`
			TunnelType     string `json:"tunnel_type"`
			Proto          string `json:"proto"`
			AssignedDomain string `json:"assigned_domain"`
			CustomDomain   string `json:"custom_domain"`
			LocalIP        string `json:"local_ip"`
			LocalPort      int    `json:"local_port"`
			Port           struct {
				From int `json:"from"`
				To   int `json:"to"`
			} `json:"port"`
		} `json:"tunnels"`
	}
	if err := json.Unmarshal(res.Data, &parsed); err != nil {
		return
	}

	cache := make(map[string]rundataTunnelMeta, len(parsed.Tunnels))
	for _, t := range parsed.Tunnels {
		meta := rundataTunnelMeta{
			ID:              t.ID,
			TunnelType:      t.TunnelType,
			Proto:           t.Proto,
			AssignedDomain:  strings.TrimSpace(t.AssignedDomain),
			CustomDomain:    strings.TrimSpace(t.CustomDomain),
			ExternalPort:    t.Port.From,
			ExternalPortEnd: t.Port.To,
			LocalIP:         strings.TrimSpace(t.LocalIP),
			LocalPort:       t.LocalPort,
		}
		if t.ID != "" {
			cache[t.ID] = meta
		}
		if meta.AssignedDomain != "" {
			cache[strings.ToLower(meta.AssignedDomain)] = meta
		}
	}

	m.mu.Lock()
	m.rundataCache = cache
	m.lastRundataAt = time.Now()
	if parsed.AccountStatus != "" {
		m.status.AccountStatus = parsed.AccountStatus
	}
	m.applyRundataToTunnelsLocked()
	m.updateDiagSummaryLocked()
	m.publishLocked()
	m.mu.Unlock()
}

func splitHostPortLoose(raw string) (host string, port int) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", 0
	}
	if h, pStr, err := net.SplitHostPort(raw); err == nil {
		var p int
		if _, err := fmt.Sscanf(pStr, "%d", &p); err == nil && p > 0 && p <= 65535 {
			return strings.TrimSpace(h), p
		}
	}
	idx := strings.LastIndexByte(raw, ':')
	if idx > 0 && idx < len(raw)-1 {
		var p int
		if _, err := fmt.Sscanf(strings.TrimSpace(raw[idx+1:]), "%d", &p); err == nil && p > 0 && p <= 65535 {
			return strings.TrimSpace(raw[:idx]), p
		}
	}
	return raw, 0
}

func (m *PlayitManager) applyRundataToTunnelsLocked() {
	for i := range m.status.Tunnels {
		t := &m.status.Tunnels[i]
		parsedHost, parsedPort := splitHostPortLoose(t.DisplayAddress)
		if t.ExternalHost == "" {
			t.ExternalHost = parsedHost
		}
		if t.ExternalPort == 0 && parsedPort > 0 {
			t.ExternalPort = parsedPort
		}
		_, destPort := splitHostPortLoose(t.Destination)
		if t.LocalPort == 0 && destPort > 0 {
			t.LocalPort = destPort
		}

		var meta rundataTunnelMeta
		var ok bool
		if m.rundataCache != nil {
			meta, ok = m.rundataCache[t.ID]
			if !ok && parsedHost != "" {
				meta, ok = m.rundataCache[strings.ToLower(parsedHost)]
			}
		}
		if ok {
			host := meta.CustomDomain
			if host == "" {
				host = meta.AssignedDomain
			}
			if host != "" {
				t.ExternalHost = host
			}
			if meta.ExternalPort > 0 {
				t.ExternalPort = meta.ExternalPort
				t.ExternalPortEnd = meta.ExternalPortEnd
			}
			if meta.TunnelType != "" {
				t.TunnelType = meta.TunnelType
			}
			if meta.Proto != "" {
				t.Proto = meta.Proto
			}
			if meta.LocalPort > 0 {
				t.LocalPort = meta.LocalPort
				if t.Destination == "" {
					ip := meta.LocalIP
					if ip == "" {
						ip = "127.0.0.1"
					}
					t.Destination = fmt.Sprintf("%s:%d", ip, meta.LocalPort)
				}
			}
			if t.ExternalHost != "" && t.ExternalPort > 0 {
				t.DisplayAddress = fmt.Sprintf("%s:%d", t.ExternalHost, t.ExternalPort)
			}
		}
	}
}

// probeRakNetRelay sends a standard Bedrock RakNet Unconnected Ping to host:port and
// parses the server version and measured RTT from the 0x1C Unconnected Pong reply.
func probeRakNetRelay(host string, port int, timeout time.Duration) (reachable bool, rttMs int, version string) {
	host = strings.TrimSpace(host)
	if host == "" || port <= 0 || port > 65535 {
		return false, 0, ""
	}
	if timeout <= 0 {
		timeout = 2 * time.Second
	}
	addr, err := net.ResolveUDPAddr("udp4", fmt.Sprintf("%s:%d", host, port))
	if err != nil {
		return false, 0, ""
	}
	conn, err := net.DialUDP("udp4", nil, addr)
	if err != nil {
		return false, 0, ""
	}
	defer conn.Close()

	ping := []byte{
		0x01,
		0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x01,
		0x00, 0xff, 0xff, 0x00, 0xfe, 0xfe, 0xfe, 0xfe, 0xfd, 0xfd, 0xfd, 0xfd, 0x12, 0x34, 0x56, 0x78,
		0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x02,
	}
	_ = conn.SetDeadline(time.Now().Add(timeout))
	start := time.Now()
	if _, err := conn.Write(ping); err != nil {
		return false, 0, ""
	}
	buf := make([]byte, 2048)
	n, err := conn.Read(buf)
	if err != nil || n < 35 || buf[0] != 0x1C {
		return false, 0, ""
	}
	rtt := int(time.Since(start).Milliseconds())
	motd := string(buf[35:n])
	parts := strings.Split(motd, ";")
	ver := ""
	if len(parts) >= 4 {
		ver = strings.TrimSpace(parts[3])
	}
	return true, rtt, ver
}

func (m *PlayitManager) probeActiveRelay(force bool) {
	m.mu.Lock()
	if m.probeRelayRunning {
		m.mu.Unlock()
		return
	}
	if !force && !m.lastRelayProbeAt.IsZero() && time.Since(m.lastRelayProbeAt) < 20*time.Second {
		m.mu.Unlock()
		return
	}
	if len(m.status.Tunnels) == 0 || !m.status.LocalServerReady {
		if force {
			m.status.RelayReachable = nil
			m.status.RelayPingMs = 0
			m.status.RelayVersion = ""
		}
		m.mu.Unlock()
		return
	}
	t := m.status.Tunnels[0]
	host := t.ExternalHost
	port := t.ExternalPort
	if host == "" || port == 0 {
		host, port = splitHostPortLoose(t.DisplayAddress)
	}
	if host == "" || port == 0 {
		m.mu.Unlock()
		return
	}
	m.probeRelayRunning = true
	m.mu.Unlock()

	defer func() {
		m.mu.Lock()
		m.probeRelayRunning = false
		m.mu.Unlock()
	}()

	ok, rtt, ver := probeRakNetRelay(host, port, 2500*time.Millisecond)
	m.mu.Lock()
	m.lastRelayProbeAt = time.Now()
	m.status.RelayReachable = &ok
	m.status.RelayPingMs = rtt
	m.status.RelayVersion = ver
	m.updateDiagSummaryLocked()
	m.publishLocked()
	m.mu.Unlock()
}

func (m *PlayitManager) updateDiagSummaryLocked() {
	parts := make([]string, 0, 3)
	if isUnverifiedAccountStatus(m.status.AccountStatus) {
		parts = append(parts, "Verify your Playit.gg email to keep auto-setup and tunnels reliable.")
	}
	if strings.EqualFold(m.status.NetworkProfile, "Public") {
		iface := m.status.NetworkInterface
		if iface == "" {
			iface = "active adapter"
		}
		parts = append(parts, fmt.Sprintf("Windows network on %s is Public — run Fix Firewall as Admin if direct/LAN joins fail.", iface))
	}
	if len(m.status.Tunnels) > 0 {
		t := m.status.Tunnels[0]
		if strings.Contains(strings.ToLower(t.TunnelType), "nethernet") && m.status.ServerTransport == "raknet" {
			verNote := ""
			if m.status.RelayVersion != "" {
				verNote = fmt.Sprintf(" (server BDS %s)", m.status.RelayVersion)
			}
			parts = append(parts, fmt.Sprintf("Tunnel type is %s while server uses raknet%s. Share port %d (not 19132), and make sure friends match the server version.", t.TunnelType, verNote, t.ExternalPort))
		}
		if m.status.RelayReachable != nil {
			if *m.status.RelayReachable {
				if m.status.RelayPingMs > 200 {
					parts = append(parts, fmt.Sprintf("Tunnel verified live (%d ms relay RTT — high due to relay distance; Port Forwarding gives lower ping).", m.status.RelayPingMs))
				} else {
					parts = append(parts, fmt.Sprintf("Tunnel verified live (%d ms RTT).", m.status.RelayPingMs))
				}
			} else if m.status.LocalServerReady {
				parts = append(parts, "Tunnel endpoint did not answer RakNet ping — check Playit.gg email verification, local port, or click Reconnect.")
			}
		}
	}
	m.status.DiagSummary = strings.Join(parts, " ")
}

func (m *PlayitManager) setAutoSetupResult(state, message string) {
	m.mu.Lock()
	m.status.AutoSetupState = state
	m.status.AutoSetupMessage = message
	if state == "created" && m.status.State == "online" && len(m.status.Tunnels) == 0 {
		m.status.Message = message
	}
	m.publishLocked()
	m.mu.Unlock()
}

func classifyTunnelCreateError(raw string) (state, message string) {
	clean := strings.TrimSpace(raw)
	if len(clean) > 160 {
		clean = clean[:160] + "..."
	}
	lower := strings.ToLower(clean)
	switch {
	case strings.Contains(lower, "requiresverifiedaccount") || strings.Contains(lower, "not_verified") || strings.Contains(lower, "unverified") || strings.Contains(lower, "email"):
		return "needs_verification", "Playit.gg requires a verified email before auto-creating a tunnel. Verify your email, then click Retry Auto-Setup."
	case strings.Contains(lower, "agentnotselfmanaged") || strings.Contains(lower, "scopenotallowed") || strings.Contains(lower, "unauthorized") || strings.Contains(lower, "forbidden") || strings.Contains(lower, "not_allowed"):
		return "manual_required", "Playit.gg does not allow auto-creating tunnels with this agent key. Click Open Playit Dashboard to add one Minecraft Bedrock (UDP) tunnel once."
	case strings.Contains(lower, "premium") || strings.Contains(lower, "limit") || strings.Contains(lower, "over_limit"):
		return "manual_required", "Your Playit.gg account hit its tunnel limit or requires an upgrade. Manage your tunnels in the dashboard."
	default:
		if clean == "" {
			return "failed", "Automatic tunnel creation was rejected by Playit.gg. Try Retry Auto-Setup or open the dashboard."
		}
		return "failed", fmt.Sprintf("Auto-create rejected (%s). Click Retry Auto-Setup or add it once in the dashboard.", clean)
	}
}

// claimAssignableSecret uses Playit's official /claim/setup (agent_type="assignable")
// and /claim/exchange endpoints so dashboard tunnels can be assigned directly to this
// agent (unlike `playit.exe claim exchange`, which creates a self-managed agent).
func (m *PlayitManager) claimAssignableSecret(ctx context.Context, apiBase, code, version string) (string, error) {
	// 1. Wait until user opens and approves the claim URL in their browser.
	for {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		res, err := m.postPlayitAPI(ctx, apiBase, "/claim/setup", map[string]string{
			"code":       code,
			"agent_type": "assignable",
			"version":    version,
		})
		if err != nil {
			select {
			case <-ctx.Done():
				return "", ctx.Err()
			case <-time.After(2 * time.Second):
				continue
			}
		}
		if res.Status == "success" {
			var state string
			if json.Unmarshal(res.Data, &state) == nil {
				switch state {
				case "WaitingForUserVisit":
					m.mu.Lock()
					if m.status.State == "needs_claim" {
						m.status.Message = "Open the claim link in your browser to link this server once."
						m.publishLocked()
					}
					m.mu.Unlock()
				case "WaitingForUser":
					m.mu.Lock()
					if m.status.State == "needs_claim" {
						m.status.Message = "Approve this server in your browser to finish linking..."
						m.publishLocked()
					}
					m.mu.Unlock()
				case "UserAccepted":
					goto exchange
				case "UserRejected":
					return "", fmt.Errorf("ERR_TUNNEL_CLAIM: setup was rejected in your browser")
				}
			}
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(1 * time.Second):
		}
	}

exchange:
	// 2. Exchange the approved claim code for the agent secret key.
	for {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		res, err := m.postPlayitAPI(ctx, apiBase, "/claim/exchange", map[string]string{
			"code": code,
		})
		if err == nil && res.Status == "success" {
			var keyData struct {
				SecretKey string `json:"secret_key"`
			}
			if json.Unmarshal(res.Data, &keyData) == nil && strings.TrimSpace(keyData.SecretKey) != "" {
				return strings.TrimSpace(keyData.SecretKey), nil
			}
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(1500 * time.Millisecond):
		}
	}
}

func (m *PlayitManager) setClaimError(err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.status.State = "error"
	m.status.Error = err.Error()
	m.status.Message = "Could not link Playit.gg account"
	m.publishLocked()
}

func (m *PlayitManager) readLoop(cmd *exec.Cmd, stdout io.Reader) {
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		m.handleIPCMessage([]byte(line))
	}
}

func (m *PlayitManager) readStderr(_ *exec.Cmd, stderr io.Reader) {
	scanner := bufio.NewScanner(stderr)
	scanner.Buffer(make([]byte, 0, 16*1024), 256*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		lower := strings.ToLower(line)
		if strings.Contains(lower, " error ") || strings.Contains(lower, "failed") || strings.Contains(lower, "unreachable") {
			m.mu.Lock()
			if m.status.State == "error" || m.status.Error == "" {
				m.status.Error = line
				m.publishLocked()
			}
			m.mu.Unlock()
		}
	}
}

type ipcEnvelope struct {
	MessageKind string          `json:"message_kind"`
	Data        json.RawMessage `json:"data"`
}

type ipcResponseData struct {
	Response struct {
		Type string          `json:"type"`
		Data json.RawMessage `json:"data"`
	} `json:"response"`
}

type ipcEventData struct {
	Event struct {
		Type string          `json:"type"`
		Data json.RawMessage `json:"data"`
	} `json:"event"`
}

type ipcSubscribePayload struct {
	Snapshot struct {
		Status    ipcStatusPayload `json:"status"`
		Lifecycle json.RawMessage  `json:"lifecycle"`
		Stats     ipcStatsPayload  `json:"stats"`
	} `json:"snapshot"`
}

type ipcStatusPayload struct {
	Phase     string `json:"phase"`
	Version   string `json:"version"`
	HasSecret bool   `json:"has_secret"`
	LastError *struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"last_error"`
}

type ipcStatsPayload struct {
	BytesIn   uint64 `json:"bytes_in"`
	BytesOut  uint64 `json:"bytes_out"`
	ActiveTCP uint32 `json:"active_tcp"`
	ActiveUDP uint32 `json:"active_udp"`
}

type ipcLifecyclePayload struct {
	State string          `json:"state"`
	Data  json.RawMessage `json:"data"`
}

type ipcAgentState struct {
	Version        string `json:"version"`
	AccountStatus  string `json:"account_status"`
	LoginLink      string `json:"login_link"`
	PendingTunnels []struct {
		ID        string `json:"id"`
		StatusMsg string `json:"status_msg"`
	} `json:"pending_tunnels"`
	Tunnels []struct {
		ID             string `json:"id"`
		DisplayAddress string `json:"display_address"`
		Destination    string `json:"destination"`
		IsDisabled     bool   `json:"is_disabled"`
		DisabledReason string `json:"disabled_reason"`
	} `json:"tunnels"`
}

func (m *PlayitManager) handleIPCMessage(raw []byte) {
	var env ipcEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return
	}
	switch env.MessageKind {
	case "response":
		var resp ipcResponseData
		if err := json.Unmarshal(env.Data, &resp); err != nil {
			return
		}
		if resp.Response.Type == "subscribe" {
			var sub ipcSubscribePayload
			if err := json.Unmarshal(resp.Response.Data, &sub); err != nil {
				return
			}
			m.applyStatus(sub.Snapshot.Status)
			m.applyStats(sub.Snapshot.Stats)
			m.applyLifecycle(sub.Snapshot.Lifecycle)
		} else if resp.Response.Type == "set_secret" {
			m.mu.Lock()
			if m.pendingSecret != "" {
				m.agentSecret = m.pendingSecret
				m.pendingSecret = ""
			}
			m.autoCreateAttempted = false
			m.status.HasSecret = true
			m.status.Error = ""
			m.status.Message = "Account linked! Connecting tunnel..."
			m.publishLocked()
			m.mu.Unlock()
		} else if resp.Response.Type == "error" {
			var se struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			}
			if json.Unmarshal(resp.Response.Data, &se) == nil && se.Message != "" {
				m.mu.Lock()
				if strings.Contains(strings.ToLower(se.Code), "secret") {
					m.pendingSecret = ""
					m.agentSecret = ""
					m.status.HasSecret = false
					m.status.State = "error"
				}
				m.status.Error = fmt.Sprintf("ERR_TUNNEL_IPC: %s (%s)", se.Message, se.Code)
				m.publishLocked()
				m.mu.Unlock()
			}
		}
	case "event":
		var ev ipcEventData
		if err := json.Unmarshal(env.Data, &ev); err != nil {
			return
		}
		switch ev.Event.Type {
		case "status":
			var st ipcStatusPayload
			if json.Unmarshal(ev.Event.Data, &st) == nil {
				m.applyStatus(st)
			}
		case "stats":
			var stats ipcStatsPayload
			if json.Unmarshal(ev.Event.Data, &stats) == nil {
				m.applyStats(stats)
			}
		case "lifecycle":
			m.applyLifecycle(ev.Event.Data)
		case "log":
			var lg struct {
				Level   string `json:"level"`
				Message string `json:"message"`
			}
			if json.Unmarshal(ev.Event.Data, &lg) == nil && strings.EqualFold(lg.Level, "error") && lg.Message != "" {
				m.mu.Lock()
				m.status.Error = fmt.Sprintf("ERR_TUNNEL_AGENT: %s", lg.Message)
				m.publishLocked()
				m.mu.Unlock()
			}
		}
	}
}

func (m *PlayitManager) applyStatus(st ipcStatusPayload) {
	m.mu.Lock()
	if st.Version != "" {
		m.status.AgentVersion = st.Version
	}
	m.status.HasSecret = st.HasSecret
	if st.LastError != nil && st.LastError.Message != "" {
		m.status.Error = fmt.Sprintf("ERR_TUNNEL_%s: %s", strings.ToUpper(st.LastError.Code), st.LastError.Message)
	}
	m.publishLocked()
	m.mu.Unlock()
}

func (m *PlayitManager) applyStats(stats ipcStatsPayload) {
	m.mu.Lock()
	m.status.BytesIn = stats.BytesIn
	m.status.BytesOut = stats.BytesOut
	m.status.ActiveTCP = stats.ActiveTCP
	m.status.ActiveUDP = stats.ActiveUDP
	m.publishLocked()
	m.mu.Unlock()
}

func (m *PlayitManager) applyLifecycle(raw json.RawMessage) {
	if len(raw) == 0 {
		return
	}
	var lc ipcLifecyclePayload
	if err := json.Unmarshal(raw, &lc); err != nil {
		return
	}
	needClaim := false
	triggerAutoCreate := false
	targetPort := m.getTargetPort()
	localReady := isUDPPortInUse(targetPort)

	m.mu.Lock()
	m.status.TargetPort = targetPort
	m.status.LocalServerReady = localReady
	switch lc.State {
	case "waiting_for_secret":
		m.status.HasSecret = false
		needClaim = true
	case "has_invalid_secret":
		m.fatalStop = true
		m.agentSecret = ""
		m.pendingSecret = ""
		m.status.HasSecret = false
		m.status.Reconnecting = false
		m.status.State = "error"
		m.status.Error = "ERR_TUNNEL_AUTH: Saved Playit.gg secret is invalid. Reset account to re-link."
		m.status.Message = "Invalid Playit.gg secret"
	case "disabled_over_limit":
		m.fatalStop = true
		m.status.Reconnecting = false
		m.status.State = "error"
		m.status.Error = "ERR_TUNNEL_LIMIT: Playit.gg agent disabled (account agent limit reached)."
		m.status.Message = "Account agent limit reached"
	case "starting":
		if m.status.State != "needs_claim" {
			m.status.State = "connecting"
			m.status.Message = "Connecting to Playit.gg..."
		}
	case "running":
		var ag ipcAgentState
		if json.Unmarshal(lc.Data, &ag) == nil {
			if ag.Version != "" {
				m.status.AgentVersion = ag.Version
			}
			m.status.AccountStatus = ag.AccountStatus
			m.status.LoginLink = ag.LoginLink
			m.status.PendingTunnels = len(ag.PendingTunnels)
			m.reconnectAttempt = 0
			m.status.Reconnecting = false
			m.status.ReconnectAttempt = 0
			m.lastAutoOpenedClaimURL = ""

			tunnels := make([]models.PlayitTunnelInfo, 0, len(ag.Tunnels))
			for _, t := range ag.Tunnels {
				tunnels = append(tunnels, models.PlayitTunnelInfo{
					ID:             t.ID,
					DisplayAddress: t.DisplayAddress,
					Destination:    t.Destination,
					IsDisabled:     t.IsDisabled,
					DisabledReason: t.DisabledReason,
				})
			}
			m.status.Tunnels = tunnels
			m.applyRundataToTunnelsLocked()
			m.status.State = "online"
			m.status.Error = ""
			m.status.ClaimURL = ""
			m.status.ClaimCode = ""
			m.updateDiagSummaryLocked()
			needEnrich := len(tunnels) > 0 && m.loadSecretLocked() != ""
			needProbe := len(tunnels) > 0 && localReady
			if len(tunnels) == 0 {
				if len(ag.PendingTunnels) > 0 {
					m.status.Message = fmt.Sprintf("Tunnel pending (%s)...", ag.PendingTunnels[0].StatusMsg)
				} else if isUnverifiedAccountStatus(ag.AccountStatus) {
					m.status.AutoSetupState = "needs_verification"
					m.status.AutoSetupMessage = "Verify your email on Playit.gg first, then click Retry Auto-Setup."
					m.status.Message = "Verify your Playit.gg email to finish tunnel setup."
				} else {
					if !m.autoCreateAttempted && !m.autoCreateRunning && m.loadSecretLocked() != "" {
						triggerAutoCreate = true
						m.status.Message = fmt.Sprintf("Connected! Setting up Bedrock UDP tunnel for port %d...", targetPort)
					} else if m.status.AutoSetupMessage != "" {
						m.status.Message = m.status.AutoSetupMessage
					} else {
						m.status.Message = "Connected! Add a Minecraft Bedrock UDP tunnel in your Playit dashboard."
					}
				}
			} else {
				if m.status.AutoSetupState == "needs_verification" || m.status.AutoSetupState == "manual_required" || m.status.AutoSetupState == "failed" || m.status.AutoSetupState == "working" {
					m.status.AutoSetupState = "exists"
					m.status.AutoSetupMessage = ""
				}
				m.status.Message = fmt.Sprintf("Online (%d tunnel%s active)", len(tunnels), plural(len(tunnels)))
			}
			m.publishLocked()
			m.mu.Unlock()

			if needEnrich {
				go func() {
					m.enrichFromRundata(false)
					if needProbe {
						m.probeActiveRelay(false)
					}
				}()
			} else if needProbe {
				go m.probeActiveRelay(false)
			} else if triggerAutoCreate {
				go m.ensureBedrockTunnel(targetPort, false)
			}
			return
		}
	case "stopping":
		m.status.State = "stopped"
		m.status.Message = "Tunnel stopping..."
	case "error":
		var se struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		}
		if json.Unmarshal(lc.Data, &se) == nil && se.Message != "" {
			m.status.Error = fmt.Sprintf("ERR_TUNNEL_%s: %s", strings.ToUpper(se.Code), se.Message)
		}
		m.status.State = "error"
		m.status.Message = "Playit.gg tunnel error"
	}
	m.publishLocked()
	m.mu.Unlock()

	if needClaim {
		m.startClaimFlow()
	} else if triggerAutoCreate {
		go m.ensureBedrockTunnel(targetPort, false)
	}
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

// FetchPublicIP performs an on-demand public IPv4 lookup for the manual Port Forwarding helper.
func FetchPublicIP(ctx context.Context) (string, error) {
	client := &http.Client{Timeout: 8 * time.Second}
	req, err := http.NewRequestWithContext(ctx, "GET", publicIPIfURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "LeviLaminaServerManager/1.4.0")
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 128))
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(body)), nil
}
