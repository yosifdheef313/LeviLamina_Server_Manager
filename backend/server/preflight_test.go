package server

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPreflightEngine_SanitizesPropertiesAndGeneratesFiles(t *testing.T) {
	tempDir := t.TempDir()

	// Setup a server.properties with missing portv6 and nethernet transport
	propsContent := "server-name=TestServer\ntransport=nethernet\nserver-port=19132\nwhite-list=true\n"
	_ = os.WriteFile(filepath.Join(tempDir, "server.properties"), []byte(propsContent), 0644)

	pe := NewPreflightEngine()
	report, err := pe.RunPreflight(tempDir, nil)
	if err != nil {
		t.Fatalf("RunPreflight failed: %v", err)
	}

	if !report.Success {
		t.Fatalf("expected report.Success to be true")
	}

	// Verify server.properties has been sanitized
	props, err := LoadProperties(tempDir)
	if err != nil {
		t.Fatalf("failed to reload properties: %v", err)
	}

	if props.Get("transport", "") != "raknet" {
		t.Errorf("expected transport=raknet, got %s", props.Get("transport", ""))
	}

	if props.Get("server-portv6", "") != "19133" {
		t.Errorf("expected server-portv6=19133, got %s", props.Get("server-portv6", ""))
	}

	// Verify whitelist.json and permissions.json exist
	if _, err := os.Stat(filepath.Join(tempDir, "whitelist.json")); os.IsNotExist(err) {
		t.Errorf("expected whitelist.json to be created")
	}
	if _, err := os.Stat(filepath.Join(tempDir, "permissions.json")); os.IsNotExist(err) {
		t.Errorf("expected permissions.json to be created")
	}
}

func TestPreflightEngine_PreservesNetherNetOn12651Plus(t *testing.T) {
	tempDir := t.TempDir()
	_ = os.MkdirAll(filepath.Join(tempDir, ".lip"), 0755)
	_ = os.WriteFile(filepath.Join(tempDir, ".lip", "state.json"), []byte(`{"game":"1.26.60.0"}`), 0644)
	_ = os.WriteFile(filepath.Join(tempDir, "server.properties"), []byte("server-name=Modern\ntransport=nethernet\nserver-port=19132\nserver-portv6=19133\n"), 0644)

	pe := NewPreflightEngine()
	report, err := pe.RunPreflight(tempDir, nil)
	if err != nil {
		t.Fatalf("RunPreflight failed: %v", err)
	}
	if report.ServerTransport != "nethernet" {
		t.Fatalf("expected ServerTransport=nethernet preserved, got %q", report.ServerTransport)
	}
	props, _ := LoadProperties(tempDir)
	if props.Get("transport", "") != "nethernet" {
		t.Fatalf("expected server.properties transport=nethernet preserved, got %q", props.Get("transport", ""))
	}
}
