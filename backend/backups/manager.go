package backups

import (
	"archive/zip"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"levilamina-server-manager/backend/models"
	"levilamina-server-manager/backend/security"
)

type BackupManager struct {
	llsmDir string
}

func NewBackupManager() *BackupManager {
	home, _ := os.UserHomeDir()
	return &BackupManager{
		llsmDir: filepath.Join(home, ".llsm"),
	}
}

func NewBackupManagerWithDir(llsmDir string) *BackupManager {
	return &BackupManager{llsmDir: llsmDir}
}

func (bm *BackupManager) repoFor(serverID string) *BackupRepository {
	return NewBackupRepository(DefaultRepoDir(bm.llsmDir, serverID))
}

// CreateBackup creates a deduplicated EMB1 snapshot (default compression level 3,
// per-chunk zlib with raw fallback, SHA-256 verified) outside the live server folder.
func (bm *BackupManager) CreateBackup(serverID, serverName, serverPath, backupType, worldName, description string) (*models.Backup, error) {
	return bm.CreateBackupWithCompression(serverID, serverName, serverPath, backupType, worldName, description, emb1DefaultLevel)
}

// CreateBackupWithCompression allows selecting zlib compression level (0-9).
func (bm *BackupManager) CreateBackupWithCompression(serverID, serverName, serverPath, backupType, worldName, description string, level int) (*models.Backup, error) {
	if strings.EqualFold(backupType, "WORLD") && worldName != "" {
		if err := validateWorldName(worldName); err != nil {
			return nil, err
		}
	}
	return bm.repoFor(serverID).Create(serverID, serverName, serverPath, backupType, worldName, description, level)
}

// CreateLegacyZipBackup builds a standalone compressed .zip archive (used for exports/tests).
func (bm *BackupManager) CreateLegacyZipBackup(serverID, serverName, serverPath, backupType, worldName, description string) (*models.Backup, error) {
	backupsDir := filepath.Join(serverPath, "backups")
	if err := os.MkdirAll(backupsDir, 0755); err != nil {
		return nil, fmt.Errorf("failed to create backups folder: %w", err)
	}

	timestamp := time.Now().Format("2006-01-02_15-04-05")
	var fileName string
	var sourceDir string

	if backupType == "WORLD" && worldName != "" {
		if err := validateWorldName(worldName); err != nil {
			return nil, err
		}
		fileName = fmt.Sprintf("backup_%s_%s_%s.zip", sanitizeForFileName(serverName), sanitizeForFileName(worldName), timestamp)
		sourceDir = filepath.Join(serverPath, "worlds", worldName)
	} else {
		fileName = fmt.Sprintf("backup_%s_FULL_%s.zip", sanitizeForFileName(serverName), timestamp)
		sourceDir = serverPath
	}

	destZip := filepath.Join(backupsDir, fileName)
	tmpZip := destZip + ".tmp"
	zipFile, err := os.Create(tmpZip)
	if err != nil {
		return nil, fmt.Errorf("failed to create backup file %s: %w", destZip, err)
	}
	cleanup := true
	defer func() {
		if cleanup {
			zipFile.Close()
			_ = os.Remove(tmpZip)
		}
	}()

	archive := zip.NewWriter(zipFile)

	err = filepath.Walk(sourceDir, func(path string, info os.FileInfo, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(serverPath, path)
		if err == nil {
			slash := strings.ReplaceAll(rel, "\\", "/")
			if shouldExcludeRel(slash) {
				if info.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
		}

		relPath, err := filepath.Rel(sourceDir, path)
		if err != nil || relPath == "." {
			return nil
		}

		header, err := zip.FileInfoHeader(info)
		if err != nil {
			return err
		}
		header.Name = strings.ReplaceAll(relPath, "\\", "/")
		if info.IsDir() {
			header.Name += "/"
		} else {
			header.Method = zip.Deflate
		}

		writer, err := archive.CreateHeader(header)
		if err != nil {
			return err
		}
		if !info.IsDir() {
			file, err := os.Open(path)
			if err != nil {
				return err
			}
			_, copyErr := io.Copy(writer, file)
			file.Close()
			if copyErr != nil {
				return copyErr
			}
		}
		return nil
	})

	if err != nil {
		_ = archive.Close()
		return nil, fmt.Errorf("error during backup archiving: %w", err)
	}
	if err := archive.Close(); err != nil {
		return nil, err
	}
	if err := zipFile.Sync(); err != nil {
		return nil, err
	}
	fi, _ := zipFile.Stat()
	if err := zipFile.Close(); err != nil {
		return nil, err
	}
	if err := os.Rename(tmpZip, destZip); err != nil {
		return nil, err
	}
	cleanup = false

	var finalSize int64
	if fi != nil {
		finalSize = fi.Size()
	}

	return &models.Backup{
		ID:          fileName,
		ServerID:    serverID,
		ServerName:  serverName,
		FileName:    fileName,
		FilePath:    destZip,
		CreatedAt:   time.Now(),
		SizeBytes:   finalSize,
		Format:      "zip",
		Type:        backupType,
		Description: description,
		WorldName:   worldName,
	}, nil
}

// ListBackups combines deduplicated EMB1 snapshots with any legacy .zip archives.
func (bm *BackupManager) ListBackups(serverID, serverName, serverPath string) ([]models.Backup, error) {
	backups := make([]models.Backup, 0)

	if repoList, err := bm.repoFor(serverID).List(serverID); err == nil {
		backups = append(backups, repoList...)
	}

	backupsDir := filepath.Join(serverPath, "backups")
	if entries, err := os.ReadDir(backupsDir); err == nil {
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(strings.ToLower(e.Name()), ".zip") {
				continue
			}
			fi, err := e.Info()
			if err != nil {
				continue
			}

			bType := "FULL"
			if strings.Contains(e.Name(), "PRE_INSTALL") {
				bType = "PRE_INSTALL"
			} else if strings.Contains(e.Name(), "PRE_UPDATE") {
				bType = "PRE_UPDATE"
			} else if strings.Contains(e.Name(), "WORLD") {
				bType = "WORLD"
			}

			backups = append(backups, models.Backup{
				ID:          e.Name(),
				ServerID:    serverID,
				ServerName:  serverName,
				FileName:    e.Name(),
				FilePath:    filepath.Join(backupsDir, e.Name()),
				CreatedAt:   fi.ModTime(),
				SizeBytes:   fi.Size(),
				Format:      "zip",
				Type:        bType,
				Description: "Legacy ZIP Backup",
			})
		}
	}

	sort.Slice(backups, func(i, j int) bool {
		return backups[i].CreatedAt.After(backups[j].CreatedAt)
	})

	return backups, nil
}

// RestoreBackup restores either an EMB1 snapshot (by ID or manifest path) or a legacy .zip archive.
func (bm *BackupManager) RestoreBackup(serverID, serverPath, backupIDOrPath string) error {
	if isValidBackupID(backupIDOrPath) {
		return bm.repoFor(serverID).Restore(backupIDOrPath, serverPath)
	}
	if strings.HasSuffix(strings.ToLower(backupIDOrPath), ".json") {
		id := strings.TrimSuffix(filepath.Base(backupIDOrPath), ".json")
		if isValidBackupID(id) {
			return bm.repoFor(serverID).Restore(id, serverPath)
		}
	}

	file, err := os.Open(backupIDOrPath)
	if err != nil {
		return fmt.Errorf("failed to open backup archive: %w", err)
	}
	defer file.Close()

	fi, err := file.Stat()
	if err != nil {
		return err
	}

	zr, err := zip.NewReader(file, fi.Size())
	if err != nil {
		return fmt.Errorf("ERR_BACKUP_CORRUPT: invalid backup zip file: %w", err)
	}

	return security.ExtractZipSafely(zr, serverPath, 10*1024*1024*1024, true)
}

func (bm *BackupManager) VerifyBackup(serverID, backupID, mode string) error {
	return bm.repoFor(serverID).Verify(backupID, mode)
}

func (bm *BackupManager) ExportBackupZip(serverID, backupID, destZip string) error {
	return bm.repoFor(serverID).ExportZip(backupID, destZip)
}

func (bm *BackupManager) DeleteBackup(serverID, serverPath, backupID string) error {
	if isValidBackupID(backupID) {
		return bm.repoFor(serverID).Delete(backupID)
	}
	if strings.Contains(backupID, "/") || strings.Contains(backupID, "\\") || strings.Contains(backupID, "..") {
		return fmt.Errorf("ERR_ARCHIVE_UNSAFE: invalid backup filename")
	}
	return os.Remove(filepath.Join(serverPath, "backups", backupID))
}

func (bm *BackupManager) SetBackupPinned(serverID, backupID string, pinned bool) error {
	return bm.repoFor(serverID).SetPinned(backupID, pinned)
}

// PruneOldBackups prunes both the EMB1 repository and any legacy .zip backups.
func (bm *BackupManager) PruneOldBackups(serverID, serverPath string, maxRetained int) (int, error) {
	if maxRetained <= 0 {
		return 0, nil
	}
	deletedCount := 0
	if n, err := bm.repoFor(serverID).Prune(serverID, maxRetained); err == nil {
		deletedCount += n
	}

	backupsDir := filepath.Join(serverPath, "backups")
	entries, err := os.ReadDir(backupsDir)
	if err != nil {
		if os.IsNotExist(err) {
			return deletedCount, nil
		}
		return deletedCount, err
	}

	type fileWithTime struct {
		name    string
		modTime time.Time
	}
	var zipFiles []fileWithTime
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(strings.ToLower(e.Name()), ".zip") {
			continue
		}
		if fi, err := e.Info(); err == nil {
			zipFiles = append(zipFiles, fileWithTime{name: e.Name(), modTime: fi.ModTime()})
		}
	}
	if len(zipFiles) > maxRetained {
		sort.Slice(zipFiles, func(i, j int) bool {
			return zipFiles[i].modTime.Before(zipFiles[j].modTime)
		})
		for i := 0; i < len(zipFiles)-maxRetained; i++ {
			if err := os.Remove(filepath.Join(backupsDir, zipFiles[i].name)); err == nil {
				deletedCount++
			}
		}
	}
	return deletedCount, nil
}

func sanitizeForFileName(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return "backup"
	}
	replacer := strings.NewReplacer(
		" ", "_",
		"/", "_",
		"\\", "_",
		":", "_",
		"*", "_",
		"?", "_",
		"\"", "_",
		"<", "_",
		">", "_",
		"|", "_",
	)
	out := replacer.Replace(s)
	if len(out) > 64 {
		out = out[:64]
	}
	return out
}
