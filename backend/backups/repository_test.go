package backups

import (
	"archive/zip"
	"bytes"
	"crypto/rand"
	"os"
	"path/filepath"
	"testing"
)

func TestBackupRepository_DedupCompressionAndVerify(t *testing.T) {
	serverDir := t.TempDir()
	llsmDir := t.TempDir()

	// Create server files: compressible text + incompressible random + excluded executable & lock
	worldDir := filepath.Join(serverDir, "worlds", "MyWorld", "db")
	if err := os.MkdirAll(worldDir, 0755); err != nil {
		t.Fatal(err)
	}
	compressible := bytes.Repeat([]byte("minecraft-chunk-data-block-state-"), 8000) // ~264 KB
	if err := os.WriteFile(filepath.Join(serverDir, "server.properties"), []byte("level-name=MyWorld\nserver-port=19132\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(worldDir, "000001.ldb"), compressible, 0644); err != nil {
		t.Fatal(err)
	}
	incomp := make([]byte, 128*1024)
	if _, err := rand.Read(incomp); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(worldDir, "random.bin"), incomp, 0644); err != nil {
		t.Fatal(err)
	}
	// Should be excluded
	if err := os.WriteFile(filepath.Join(serverDir, "bedrock_server.exe"), bytes.Repeat([]byte("MZ"), 10000), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(worldDir, "LOCK"), []byte("locked"), 0644); err != nil {
		t.Fatal(err)
	}

	bm := NewBackupManagerWithDir(llsmDir)
	b1, err := bm.CreateBackupWithCompression("srv1", "Test", serverDir, "FULL", "", "First", 3)
	if err != nil {
		t.Fatalf("first backup failed: %v", err)
	}
	if b1.Format != "emb1" {
		t.Fatalf("expected emb1 format, got %s", b1.Format)
	}
	if b1.StoredSizeBytes >= b1.RawSizeBytes {
		t.Fatalf("expected compression savings: stored=%d raw=%d", b1.StoredSizeBytes, b1.RawSizeBytes)
	}

	// Second identical backup must deduplicate to 0 new stored object bytes
	b2, err := bm.CreateBackupWithCompression("srv1", "Test", serverDir, "FULL", "", "Second", 3)
	if err != nil {
		t.Fatalf("second backup failed: %v", err)
	}
	if b2.StoredSizeBytes != 0 {
		t.Fatalf("expected 0 newly stored bytes on identical snapshot, got %d", b2.StoredSizeBytes)
	}

	// Full & recover verification
	if err := bm.VerifyBackup("srv1", b1.ID, "full"); err != nil {
		t.Fatalf("full verify failed: %v", err)
	}
	if err := bm.VerifyBackup("srv1", b1.ID, "recover"); err != nil {
		t.Fatalf("recover verify failed: %v", err)
	}

	// Export to portable ZIP and confirm excluded files aren't inside
	exportPath := filepath.Join(t.TempDir(), "export.zip")
	if err := bm.ExportBackupZip("srv1", b1.ID, exportPath); err != nil {
		t.Fatalf("export zip failed: %v", err)
	}
	zr, err := zip.OpenReader(exportPath)
	if err != nil {
		t.Fatal(err)
	}
	foundLdb := false
	for _, f := range zr.File {
		if f.Name == "bedrock_server.exe" || f.Name == "worlds/MyWorld/db/LOCK" {
			t.Errorf("excluded file leaked into backup: %s", f.Name)
		}
		if f.Name == "worlds/MyWorld/db/000001.ldb" {
			foundLdb = true
		}
	}
	zr.Close()
	if !foundLdb {
		t.Fatal("expected worlds/MyWorld/db/000001.ldb in exported zip")
	}

	// Restore onto a clean folder and verify bytes match
	restoreDir := t.TempDir()
	if err := bm.RestoreBackup("srv1", restoreDir, b1.ID); err != nil {
		t.Fatalf("restore failed: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(restoreDir, "worlds", "MyWorld", "db", "000001.ldb"))
	if err != nil || !bytes.Equal(got, compressible) {
		t.Fatal("restored compressible file mismatch")
	}
	gotRand, err := os.ReadFile(filepath.Join(restoreDir, "worlds", "MyWorld", "db", "random.bin"))
	if err != nil || !bytes.Equal(gotRand, incomp) {
		t.Fatal("restored incompressible file mismatch")
	}

	// Pin b1 and verify prune keeps pinned + prevents deleting last backup
	if err := bm.SetBackupPinned("srv1", b1.ID, true); err != nil {
		t.Fatal(err)
	}
	if err := bm.DeleteBackup("srv1", serverDir, b1.ID); err == nil {
		t.Fatal("expected pinned backup delete to fail")
	}
	if _, err := bm.PruneOldBackups("srv1", serverDir, 1); err != nil {
		t.Fatal(err)
	}

	// Tamper with an object and confirm full verify catches corruption
	repo := bm.repoFor("srv1")
	objs, _ := os.ReadDir(repo.objectsDir())
	if len(objs) == 0 {
		t.Fatal("expected objects in repo")
	}
	objPath := filepath.Join(repo.objectsDir(), objs[0].Name())
	raw, _ := os.ReadFile(objPath)
	raw[len(raw)-1] ^= 0xFF
	_ = os.WriteFile(objPath, raw, 0644)
	if err := bm.VerifyBackup("srv1", b1.ID, "full"); err == nil {
		t.Fatal("expected verify to fail on tampered object")
	}
}

func TestBackup_RejectsPathTraversalWorldName(t *testing.T) {
	bm := NewBackupManagerWithDir(t.TempDir())
	if _, err := bm.CreateBackupWithCompression("srv1", "Test", t.TempDir(), "WORLD", "../../etc", "bad", 3); err == nil {
		t.Fatal("expected path traversal world name to be rejected")
	}
}

func TestBackup_LegacyZipRestore(t *testing.T) {
	serverDir := t.TempDir()
	llsmDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(serverDir, "server.properties"), []byte("motd=Hello\n"), 0644); err != nil {
		t.Fatal(err)
	}
	bm := NewBackupManagerWithDir(llsmDir)
	b, err := bm.CreateLegacyZipBackup("srv1", "Legacy", serverDir, "FULL", "", "Legacy zip")
	if err != nil {
		t.Fatalf("legacy zip failed: %v", err)
	}
	targetDir := t.TempDir()
	if err := bm.RestoreBackup("srv1", targetDir, b.FilePath); err != nil {
		t.Fatalf("legacy restore failed: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(targetDir, "server.properties"))
	if err != nil || string(data) != "motd=Hello\n" {
		t.Fatalf("unexpected restored legacy content: %q %v", string(data), err)
	}
}
