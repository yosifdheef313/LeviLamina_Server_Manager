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
	playitReleaseAPI  = "https://api.github.com/repos/playit-cloud/playit-agent/releases/latest"
	playitAPIBase     = "https://api.playit.gg"
	playitIPCVersion  = 3
	publicIPIfURL     = "https://api.ipify.org"
	maxBinarySizeByte = 64 * 1024 * 1024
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
	mu          sync.Mutex
	llsmDir     string
	httpClient  *http.Client
	status      models.PlayitStatus
	emit        func(models.PlayitStatus)
	cmd         *exec.Cmd
	stdin       io.WriteCloser
	cancelRun   context.CancelFunc
	claimCancel context.CancelFunc
	reqSeq      atomic.Uint64
}

func NewPlayitManager(llsmDir string) *PlayitManager {
	if strings.TrimSpace(llsmDir) == "" {
		home, _ := os.UserHomeDir()
		llsmDir = filepath.Join(home, ".llsm")
	}
	m := &PlayitManager{
		llsmDir: llsmDir,
		httpClient: &http.Client{
			Timeout: 60 * time.Second,
		},
		status: models.PlayitStatus{
			State:   "stopped",
			Tunnels: []models.PlayitTunnelInfo{},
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
	m.mu.Lock()
	defer m.mu.Unlock()
	m.refreshDiskFlagsLocked()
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
	req.Header.Set("User-Agent", "LeviLaminaServerManager/1.3.0")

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
	req.Header.Set("User-Agent", "LeviLaminaServerManager/1.3.0")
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
// automatically starts the browser claim flow if no agent secret is saved yet.
func (m *PlayitManager) Start() (models.PlayitStatus, error) {
	m.mu.Lock()
	if m.cmd != nil && m.cmd.Process != nil {
		snap := m.snapshotLocked()
		m.mu.Unlock()
		return snap, nil
	}
	m.status.State = "starting"
	m.status.Error = ""
	m.status.Message = "Preparing Playit.gg tunnel..."
	m.publishLocked()
	m.mu.Unlock()

	dlCtx, dlCancel := context.WithTimeout(context.Background(), 2*time.Minute)
	if err := m.EnsureInstalled(dlCtx); err != nil {
		dlCancel()
		m.mu.Lock()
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
	m.status.Error = ""
	m.status.Message = "Connecting to Playit.gg..."
	m.publishLocked()
	snap := m.snapshotLocked()
	m.mu.Unlock()

	go m.readLoop(cmd, stdout)
	go m.readStderr(cmd, stderr)
	go func() {
		_ = cmd.Wait()
		m.mu.Lock()
		if m.cmd == cmd {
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
			if m.status.State != "error" {
				m.status.State = "stopped"
				m.status.Message = "Tunnel stopped"
			}
			m.status.ActiveUDP = 0
			m.status.ActiveTCP = 0
			m.publishLocked()
		}
		m.mu.Unlock()
	}()

	// Subscribe to live status/lifecycle/stats updates over IPC v3.
	_ = m.sendRequest(map[string]any{"type": "subscribe"})
	return snap, nil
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
	if m.claimCancel != nil {
		m.claimCancel()
		m.claimCancel = nil
	}
	cmd := m.cmd
	stdin := m.stdin
	cancel := m.cancelRun
	m.cmd = nil
	m.stdin = nil
	m.cancelRun = nil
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
	m.status.HasSecret = false
	m.status.ClaimURL = ""
	m.status.ClaimCode = ""
	m.status.Tunnels = []models.PlayitTunnelInfo{}
	m.status.AccountStatus = ""
	m.status.LoginLink = ""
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
		m.status.Message = "Open the claim link in your browser to link this server once."
		m.publishLocked()
		m.mu.Unlock()

		agentVer := m.status.AgentVersion
		if agentVer == "" {
			agentVer = "2.1.1"
		}
		secret, err := m.claimAssignableSecret(claimCtx, playitAPIBase, code, "playit "+agentVer)
		if err != nil {
			if claimCtx.Err() != nil {
				return
			}
			m.setClaimError(err)
			return
		}

		m.mu.Lock()
		m.status.ClaimURL = ""
		m.status.ClaimCode = ""
		m.status.State = "connecting"
		m.status.Error = ""
		m.status.Message = "Account approved! Saving key and connecting tunnel..."
		m.publishLocked()
		m.mu.Unlock()

		// Do not mark HasSecret=true until playitd confirms set_secret succeeded over IPC.
		if err := m.sendRequest(map[string]any{"type": "set_secret", "secret": secret}); err != nil {
			m.setClaimError(fmt.Errorf("ERR_TUNNEL_CLAIM: failed sending secret to playitd: %w", err))
		}
	}()
}

type playitAPIResponse struct {
	Status string          `json:"status"`
	Data   json.RawMessage `json:"data"`
}

func (m *PlayitManager) postPlayitAPI(ctx context.Context, apiBase, path string, payload any) (*playitAPIResponse, error) {
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(apiBase, "/")+path, bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "LeviLaminaServerManager/1.3.0")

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
	m.mu.Lock()
	switch lc.State {
	case "waiting_for_secret":
		m.status.HasSecret = false
		needClaim = true
	case "has_invalid_secret":
		m.status.HasSecret = false
		m.status.State = "error"
		m.status.Error = "ERR_TUNNEL_AUTH: Saved Playit.gg secret is invalid. Reset account to re-link."
		m.status.Message = "Invalid Playit.gg secret"
	case "disabled_over_limit":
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
			m.status.State = "online"
			m.status.Error = ""
			m.status.ClaimURL = ""
			m.status.ClaimCode = ""
			if len(tunnels) == 0 {
				if len(ag.PendingTunnels) > 0 {
					m.status.Message = fmt.Sprintf("Tunnel pending (%s)...", ag.PendingTunnels[0].StatusMsg)
				} else {
					m.status.Message = "Connected! Add a Minecraft Bedrock UDP tunnel in your Playit dashboard."
				}
			} else {
				m.status.Message = fmt.Sprintf("Online (%d tunnel%s active)", len(tunnels), plural(len(tunnels)))
			}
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
	req.Header.Set("User-Agent", "LeviLaminaServerManager/1.3.0")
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
