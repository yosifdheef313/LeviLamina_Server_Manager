package selfupdate

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestCheckFromURL_DetectsNewStandaloneExe(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"tag_name": "v9.9.9",
			"body": "Test release notes",
			"html_url": "https://example.com/release",
			"assets": [
				{"name": "LeviLaminaServerManager-amd64-installer.exe", "browser_download_url": "https://example.com/setup.exe", "size": 100},
				{"name": "LeviLaminaServerManager.exe", "browser_download_url": "https://example.com/app.exe", "size": 200, "digest": "sha256:abcdef"}
			]
		}`))
	}))
	defer srv.Close()

	info := checkFromURL(context.Background(), srv.URL)
	if info.Error != "" {
		t.Fatalf("unexpected error: %s", info.Error)
	}
	if !info.HasUpdate {
		t.Fatal("expected HasUpdate=true")
	}
	if info.AssetName != "LeviLaminaServerManager.exe" {
		t.Fatalf("expected standalone exe to be preferred over installer, got %s", info.AssetName)
	}
	if info.AssetSHA256 != "abcdef" {
		t.Fatalf("expected parsed sha256 digest, got %q", info.AssetSHA256)
	}
}

func TestReplaceFile_ReplacesAndCreatesBackup(t *testing.T) {
	dir := t.TempDir()
	staged := filepath.Join(dir, "new.exe")
	target := filepath.Join(dir, "app.exe")
	bak := target + ".bak"

	_ = os.WriteFile(target, []byte("old-binary"), 0755)
	_ = os.WriteFile(staged, []byte("new-binary"), 0755)

	if err := replaceFile(staged, target, bak); err != nil {
		t.Fatalf("replaceFile failed: %v", err)
	}
	got, _ := os.ReadFile(target)
	if string(got) != "new-binary" {
		t.Fatalf("expected new-binary, got %q", string(got))
	}
	gotBak, _ := os.ReadFile(bak)
	if string(gotBak) != "old-binary" {
		t.Fatalf("expected old-binary in backup, got %q", string(gotBak))
	}
}
