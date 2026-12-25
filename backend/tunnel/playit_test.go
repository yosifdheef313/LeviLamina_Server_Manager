package tunnel

import (
	"testing"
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
