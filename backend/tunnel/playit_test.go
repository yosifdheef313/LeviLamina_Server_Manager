package tunnel

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"levilamina-server-manager/backend/models"
)

func TestPickPlayitAssets_PrefersSignedX64(t *testing.T) {
	assets := []ghAsset{
		{Name: "playit-windows-x86_64.exe", URL: "unsigned-cli"},
		{Name: "playit-windows-x86_64-signed.exe", URL: "signed-cli"},
		{Name: "playitd-windows-x86_64.exe", URL: "unsigned-d"},
		{Name: "playitd-windows-x86_64-signed.exe", URL: "signed-d"},
	}
	cli, d := pickPlayitAssetsForPlatform(assets, "windows", "amd64")
	if cli == nil || cli.URL != "signed-cli" {
		t.Fatalf("expected signed cli, got %+v", cli)
	}
	if d == nil || d.URL != "signed-d" {
		t.Fatalf("expected signed daemon, got %+v", d)
	}
}

func TestPickPlayitAssets_LinuxAmd64(t *testing.T) {
	assets := []ghAsset{
		{Name: "playit-cli-linux-amd64", URL: "linux-cli"},
		{Name: "playit-linux-amd64", URL: "linux-d"},
		{Name: "playit-windows-x86_64-signed.exe", URL: "win-cli"},
	}
	cli, d := pickPlayitAssetsForPlatform(assets, "linux", "amd64")
	if cli == nil || cli.URL != "linux-cli" {
		t.Fatalf("expected linux cli, got %+v", cli)
	}
	if d == nil || d.URL != "linux-d" {
		t.Fatalf("expected linux daemon, got %+v", d)
	}
}

func TestHandleIPCMessage_RunningLifecycleAndStats(t *testing.T) {
	m := NewPlayitManager(t.TempDir())
	runningMsg := `{
		"message_kind": "event",
		"data": {
			"ipc_version": 3,
			"event": {
				"type": "lifecycle",
				"data": {
					"state": "running",
					"data": {
						"version": "2.1.1",
						"account_status": "verified",
						"login_link": "https://playit.gg/account/tunnels",
						"tunnels": [
							{
								"id": "abc",
								"display_address": "test-server.gl.at.ply.gg:12345",
								"destination": "127.0.0.1:19132",
								"is_disabled": false
							}
						]
					}
				}
			}
		}
	}`
	m.handleIPCMessage([]byte(runningMsg))

	statsMsg := `{
		"message_kind": "event",
		"data": {
			"ipc_version": 3,
			"event": {
				"type": "stats",
				"data": {"bytes_in": 4096, "bytes_out": 8192, "active_tcp": 0, "active_udp": 3}
			}
		}
	}`
	m.handleIPCMessage([]byte(statsMsg))

	st := m.GetStatus()
	if st.State != "online" {
		t.Fatalf("expected online, got %s", st.State)
	}
	if len(st.Tunnels) != 1 || st.Tunnels[0].DisplayAddress != "test-server.gl.at.ply.gg:12345" {
		t.Fatalf("unexpected tunnels: %+v", st.Tunnels)
	}
	if st.ActiveUDP != 3 || st.BytesIn != 4096 || st.BytesOut != 8192 {
		t.Fatalf("unexpected stats: %+v", st)
	}
}

func TestClaimAssignableSecret_UsesAssignableAgentType(t *testing.T) {
	var seenAgentType string
	setupCalls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/claim/setup":
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			seenAgentType = body["agent_type"]
			setupCalls++
			_, _ = w.Write([]byte(`{"status":"success","data":"UserAccepted"}`))
		case "/claim/exchange":
			_, _ = w.Write([]byte(`{"status":"success","data":{"secret_key":"abc123secret"}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	m := NewPlayitManager(t.TempDir())
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	secret, err := m.claimAssignableSecret(ctx, srv.URL, "deadbeef01", "playit 2.1.1")
	if err != nil {
		t.Fatalf("claimAssignableSecret failed: %v", err)
	}
	if seenAgentType != "assignable" {
		t.Fatalf("expected agent_type=assignable, got %q", seenAgentType)
	}
	if setupCalls == 0 || secret != "abc123secret" {
		t.Fatalf("unexpected result: calls=%d secret=%q", setupCalls, secret)
	}
}

func TestHandleIPCMessage_SecretErrorAndLogError(t *testing.T) {
	m := NewPlayitManager(t.TempDir())
	m.status.HasSecret = true
	m.handleIPCMessage([]byte(`{"message_kind":"response","data":{"ipc_version":3,"request_id":2,"response":{"type":"error","data":{"code":"secret_write_failed","message":"The secret is not valid."}}}}`))
	st := m.GetStatus()
	if st.HasSecret {
		t.Fatalf("expected HasSecret=false after secret_write_failed")
	}
	if !strings.Contains(st.Error, "secret_write_failed") {
		t.Fatalf("expected error to include code, got %q", st.Error)
	}

	m.handleIPCMessage([]byte(`{"message_kind":"event","data":{"ipc_version":3,"event":{"type":"log","data":{"level":"error","message":"origin refused"}}}}`))
	st = m.GetStatus()
	if !strings.Contains(st.Error, "origin refused") {
		t.Fatalf("expected log error surfaced, got %q", st.Error)
	}
}

func TestParsePlayitSecretFile(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "playit.toml")

	_ = os.WriteFile(p, []byte("# comment\nsecret_key = \"super-secret-1\"\n"), 0600)
	if got := parsePlayitSecretFile(p); got != "super-secret-1" {
		t.Fatalf("expected super-secret-1, got %q", got)
	}

	_ = os.WriteFile(p, []byte("secret = 'alt-secret-2' # inline\n"), 0600)
	if got := parsePlayitSecretFile(p); got != "alt-secret-2" {
		t.Fatalf("expected alt-secret-2, got %q", got)
	}
}

func TestEnsureBedrockTunnel_CreatesOnceAndReusesExisting(t *testing.T) {
	var createCalls int
	var gotAuth string
	var gotType, gotProto string
	var gotPort float64
	hasTunnel := false

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		gotAuth = r.Header.Get("Authorization")
		switch r.URL.Path {
		case "/agents/rundata":
			if hasTunnel {
				_, _ = w.Write([]byte(`{"status":"success","data":{"agent_id":"ag-1","account_status":"verified","tunnels":[{"id":"t-1"}],"pending":[]}}`))
				return
			}
			_, _ = w.Write([]byte(`{"status":"success","data":{"agent_id":"ag-1","account_status":"verified","tunnels":[],"pending":[]}}`))
		case "/tunnels/create":
			createCalls++
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			gotType, _ = body["tunnel_type"].(string)
			gotProto, _ = body["port_type"].(string)
			if origin, ok := body["origin"].(map[string]any); ok {
				if data, ok := origin["data"].(map[string]any); ok {
					gotPort, _ = data["local_port"].(float64)
				}
			}
			hasTunnel = true
			_, _ = w.Write([]byte(`{"status":"success","data":{"id":"t-1"}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	m := NewPlayitManager(t.TempDir())
	m.apiBase = srv.URL
	m.agentSecret = "test-agent-key"

	st := m.EnsureBedrockTunnel(19140)
	if st.AutoSetupState != "created" {
		t.Fatalf("expected created, got %q (%q)", st.AutoSetupState, st.AutoSetupMessage)
	}
	if createCalls != 1 {
		t.Fatalf("expected 1 create call, got %d", createCalls)
	}
	if gotAuth != "Agent-Key test-agent-key" {
		t.Fatalf("unexpected auth header: %q", gotAuth)
	}
	if gotType != "minecraft-bedrock" || gotProto != "udp" || int(gotPort) != 19140 {
		t.Fatalf("unexpected create payload: type=%q proto=%q port=%v", gotType, gotProto, gotPort)
	}

	// Second call must reuse the existing tunnel without creating a duplicate.
	st = m.EnsureBedrockTunnel(19140)
	if st.AutoSetupState != "exists" || createCalls != 1 {
		t.Fatalf("expected exists with 1 total call, got state=%q calls=%d", st.AutoSetupState, createCalls)
	}
}

func TestEnsureBedrockTunnel_GracefulErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/agents/rundata":
			_, _ = w.Write([]byte(`{"status":"success","data":{"agent_id":"ag-1","account_status":"verified","tunnels":[],"pending":[]}}`))
		case "/tunnels/create":
			_, _ = w.Write([]byte(`{"status":"fail","data":"RequiresVerifiedAccount"}`))
		}
	}))
	defer srv.Close()

	m := NewPlayitManager(t.TempDir())
	m.apiBase = srv.URL
	m.agentSecret = "secret"

	st := m.EnsureBedrockTunnel(19132)
	if st.AutoSetupState != "needs_verification" {
		t.Fatalf("expected needs_verification, got %q (%q)", st.AutoSetupState, st.AutoSetupMessage)
	}
	if st, _ := classifyTunnelCreateError("AgentNotSelfManaged"); st != "manual_required" {
		t.Fatalf("expected manual_required for AgentNotSelfManaged, got %q", st)
	}
}

func TestIsUDPPortInUse_AndReconnectResetOnStop(t *testing.T) {
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatalf("failed to bind test udp socket: %v", err)
	}
	port := conn.LocalAddr().(*net.UDPAddr).Port
	if !isUDPPortInUse(port) {
		_ = conn.Close()
		t.Fatalf("expected port %d to be reported in use", port)
	}
	_ = conn.Close()
	if isUDPPortInUse(port) {
		t.Fatalf("expected port %d to be free after close", port)
	}

	m := NewPlayitManager(t.TempDir())
	m.wantRunning = true
	m.fatalStop = false
	m.reconnectAttempt = 3
	m.status.Reconnecting = true
	m.status.ReconnectAttempt = 3
	if err := m.Stop(); err != nil {
		t.Fatalf("Stop failed: %v", err)
	}
	st := m.GetStatus()
	if m.wantRunning || !m.fatalStop || st.Reconnecting || st.ReconnectAttempt != 0 || st.State != "stopped" {
		t.Fatalf("expected reconnect state cleared on Stop, got want=%v fatal=%v status=%+v", m.wantRunning, m.fatalStop, st)
	}
	if reconnectDelay(1) != 2*time.Second || reconnectDelay(5) != 30*time.Second {
		t.Fatalf("unexpected backoff schedule")
	}
}

func TestEnrichFromRundata_ResolvesNetherNetAllocatedPort(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"success","data":{"account_status":"email-not-verified","tunnels":[{"id":"t-nn","tunnel_type":"nethernet-with-signaling","proto":"both","assigned_domain":"example.tun.ply.gg","local_ip":"127.0.0.1","local_port":19132,"port":{"from":62049,"to":62050}}]}}`))
	}))
	defer srv.Close()

	m := NewPlayitManager(t.TempDir())
	m.apiBase = srv.URL
	m.agentSecret = "secret"
	m.status.State = "online"
	m.status.NetworkProfile = "Public"
	m.status.NetworkInterface = "Ethernet"
	m.status.ServerTransport = "raknet"
	// Simulate playitd omitting :62049 in IPC display_address.
	m.status.Tunnels = []models.PlayitTunnelInfo{{ID: "t-nn", DisplayAddress: "example.tun.ply.gg"}}

	m.enrichFromRundata(true)
	st := m.GetStatus()
	if len(st.Tunnels) != 1 {
		t.Fatalf("expected 1 tunnel")
	}
	got := st.Tunnels[0]
	if got.ExternalHost != "example.tun.ply.gg" || got.ExternalPort != 62049 || got.DisplayAddress != "example.tun.ply.gg:62049" {
		t.Fatalf("expected enriched host/port 62049, got %+v", got)
	}
	if got.TunnelType != "nethernet-with-signaling" || got.LocalPort != 19132 {
		t.Fatalf("unexpected metadata: %+v", got)
	}
	if !strings.Contains(st.DiagSummary, "Public") || !strings.Contains(st.DiagSummary, "62049") || !strings.Contains(st.DiagSummary, "email") {
		t.Fatalf("expected smart diag summary to mention Public, 62049, and email, got %q", st.DiagSummary)
	}
}
