// Package backups implements a content-addressed, deduplicated, chunk-compressed
// backup repository modeled after endstone-manager's EMB1 format alongside full
// backwards compatibility for legacy standalone .zip backups.
package backups

import (
	"archive/zip"
	"bytes"
	"compress/zlib"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"levilamina-server-manager/backend/models"
)

const (
	emb1Magic          = "EMB1"
	emb1Schema         = 1
	emb1ChunkSize      = 1024 * 1024 // 1 MiB per chunk (matches endstone-manager)
	emb1MaxFileBytes   = 64 * 1024 * 1024 * 1024
	emb1MaxBackupBytes = 1024 * 1024 * 1024 * 1024
	emb1MaxEntries     = 250000
	emb1MaxDepth       = 32
	emb1DefaultLevel   = 3 // Fast & compact default matching endstone-manager
)

// BackupRepository stores deduplicated EMB1 objects under objects/<sha256> and
// snapshot manifests under manifests/<id>.json outside the live server folder.
type BackupRepository struct {
	mu      sync.Mutex
	rootDir string
}

type manifestRecord struct {
	Schema           int             `json:"schema"`
	ID               string          `json:"id"`
	ServerID         string          `json:"serverId"`
	ServerName       string          `json:"serverName"`
	Type             string          `json:"type"`
	WorldName        string          `json:"worldName,omitempty"`
	Description      string          `json:"description"`
	CreatedAt        time.Time       `json:"createdAt"`
	CompletedAt      time.Time       `json:"completedAt"`
	DurationMs       int64           `json:"durationMs"`
	CompressionLevel int             `json:"compressionLevel"`
	RawBytes         int64           `json:"rawBytes"`
	StoredBytes      int64           `json:"storedBytes"`
	Verification     string          `json:"verification"`
	VerifiedAt       *time.Time      `json:"verifiedAt,omitempty"`
	Pinned           bool            `json:"pinned"`
	Excluded         []string        `json:"excluded,omitempty"`
	Entries          []manifestEntry `json:"entries"`
}

type manifestEntry struct {
	Path      string `json:"path"`
	Directory bool   `json:"directory"`
	Size      int64  `json:"size,omitempty"`
	Hash      string `json:"hash,omitempty"`
	ModTime   int64  `json:"modTime,omitempty"`
}

// DefaultRepoDir returns a deterministic external repository directory under
// <llsmDir>/backups/<sha256(serverID)[:24]> so backups never overlap the server folder.
func DefaultRepoDir(llsmDir, serverID string) string {
	sum := sha256.Sum256([]byte(serverID))
	return filepath.Join(llsmDir, "backups", "repo-"+hex.EncodeToString(sum[:])[:24])
}

func NewBackupRepository(rootDir string) *BackupRepository {
	return &BackupRepository{rootDir: filepath.Clean(rootDir)}
}

func (r *BackupRepository) objectsDir() string   { return filepath.Join(r.rootDir, "objects") }
func (r *BackupRepository) manifestsDir() string { return filepath.Join(r.rootDir, "manifests") }
func (r *BackupRepository) manifestPath(id string) string {
	return filepath.Join(r.manifestsDir(), id+".json")
}
func (r *BackupRepository) objectPath(hash string) string {
	return filepath.Join(r.objectsDir(), hash)
}

func (r *BackupRepository) ensureDirs() error {
	if err := os.MkdirAll(r.objectsDir(), 0755); err != nil {
		return err
	}
	return os.MkdirAll(r.manifestsDir(), 0755)
}

func isHex64(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func newBackupID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
}

func isValidBackupID(id string) bool {
	if len(id) != 36 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if i == 8 || i == 13 || i == 18 || i == 23 {
			if c != '-' {
				return false
			}
			continue
		}
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func isSafeRelPath(rel string) bool {
	if rel == "" || strings.ContainsRune(rel, 0) {
		return false
	}
	slash := strings.ReplaceAll(rel, "\\", "/")
	if strings.HasPrefix(slash, "/") || (len(slash) >= 2 && slash[1] == ':') || strings.Contains(slash, ":") {
		return false
	}
	for _, seg := range strings.Split(slash, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return false
		}
	}
	return true
}

// shouldExcludeRel mirrors endstone-manager's exclusions so backups stay small
// and free of ephemeral locks, caches, or duplicatable BDS binaries.
func shouldExcludeRel(slashRel string) bool {
	lower := strings.ToLower(slashRel)
	parts := strings.Split(lower, "/")
	top := parts[0]

	switch top {
	case "runtime", "runtimes", "venv", "backups", "cache", "caches", "tmp", "temp":
		return true
	}

	for _, part := range parts {
		switch part {
		case "__pycache__", "bedrock_server", "bedrock_server.exe", "bedrock_server.exe.bak",
			"bedrock_server_mod.exe", "lock", "session.json", "ipc", "companion-auth.json",
			"endstone_manager_bridge.dll", "lip.exe":
			return true
		}
		if strings.HasSuffix(part, ".tmp") || strings.HasSuffix(part, ".pid") || strings.HasSuffix(part, ".lock") {
			return true
		}
	}
	return false
}

func validateWorldName(worldName string) error {
	w := strings.TrimSpace(worldName)
	if w == "" || w == "." || w == ".." || strings.ContainsRune(w, 0) ||
		strings.Contains(w, "/") || strings.Contains(w, "\\") || strings.Contains(w, ":") || strings.Contains(w, "..") {
		return fmt.Errorf("ERR_INVALID_WORLD_NAME: invalid world name for backup")
	}
	return nil
}

func pathOverlaps(a, b string) bool {
	ca := strings.ToLower(filepath.Clean(a))
	cb := strings.ToLower(filepath.Clean(b))
	if ca == cb {
		return true
	}
	sep := string(filepath.Separator)
	return strings.HasPrefix(ca, cb+sep) || strings.HasPrefix(cb, ca+sep)
}

func writeAtomic(path string, data []byte, perm os.FileMode) error {
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, perm)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, path)
}

func (r *BackupRepository) encodeObject(srcPath string, info os.FileInfo, level int) (hash string, rawSize int64, storedDelta int64, err error) {
	in, err := os.Open(srcPath)
	if err != nil {
		return "", 0, 0, err
	}
	defer in.Close()

	if err := r.ensureDirs(); err != nil {
		return "", 0, 0, err
	}

	tmpFile, err := os.CreateTemp(r.rootDir, ".object-*.tmp")
	if err != nil {
		return "", 0, 0, err
	}
	tmpPath := tmpFile.Name()
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			tmpFile.Close()
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := tmpFile.Write([]byte(emb1Magic)); err != nil {
		return "", 0, 0, err
	}

	hasher := sha256.New()
	rawBuf := make([]byte, emb1ChunkSize)
	var total int64
	var compBuf bytes.Buffer
	var header [9]byte

	for {
		n, rErr := io.ReadFull(in, rawBuf)
		if n > 0 {
			chunk := rawBuf[:n]
			if total+int64(n) > info.Size() {
				return "", 0, 0, fmt.Errorf("ERR_BACKUP_SOURCE_CHANGED: source grew during backup: %s", srcPath)
			}
			hasher.Write(chunk)

			data := chunk
			flag := byte(0) // raw
			if level > 0 {
				compBuf.Reset()
				zw, zErr := zlib.NewWriterLevel(&compBuf, level)
				if zErr == nil {
					_, wErr := zw.Write(chunk)
					cErr := zw.Close()
					if wErr == nil && cErr == nil && compBuf.Len() > 0 && compBuf.Len() < len(chunk) {
						data = compBuf.Bytes()
						flag = 1 // zlib
					}
				}
			}

			binary.LittleEndian.PutUint32(header[0:4], uint32(len(chunk)))
			binary.LittleEndian.PutUint32(header[4:8], uint32(len(data)))
			header[8] = flag
			if _, err := tmpFile.Write(header[:]); err != nil {
				return "", 0, 0, err
			}
			if _, err := tmpFile.Write(data); err != nil {
				return "", 0, 0, err
			}
			total += int64(n)
		}
		if rErr == io.EOF || rErr == io.ErrUnexpectedEOF {
			break
		}
		if rErr != nil {
			return "", 0, 0, rErr
		}
	}

	// Ensure source file wasn't mutated while we streamed it
	after, err := os.Stat(srcPath)
	if err != nil || total != info.Size() || after.Size() != info.Size() || !after.ModTime().Equal(info.ModTime()) {
		return "", 0, 0, fmt.Errorf("ERR_BACKUP_SOURCE_CHANGED: source changed mid-backup: %s", srcPath)
	}
	if err := tmpFile.Sync(); err != nil {
		return "", 0, 0, err
	}
	tmpInfo, err := tmpFile.Stat()
	if err != nil {
		return "", 0, 0, err
	}
	storedBytes := tmpInfo.Size()
	if err := tmpFile.Close(); err != nil {
		return "", 0, 0, err
	}
	cleanupTmp = false

	hash = hex.EncodeToString(hasher.Sum(nil))
	target := r.objectPath(hash)

	// Deduplication: if identical content object already exists, verify its header/integrity
	// and discard the newly staged duplicate.
	if _, statErr := os.Stat(target); statErr == nil {
		_ = os.Remove(tmpPath)
		if vErr := r.decodeObject(hash, total, nil, true); vErr != nil {
			return "", 0, 0, fmt.Errorf("ERR_BACKUP_CORRUPT: existing object %s failed integrity check: %w", hash[:12], vErr)
		}
		return hash, total, 0, nil
	}

	if err := os.Rename(tmpPath, target); err != nil {
		_ = os.Remove(tmpPath)
		return "", 0, 0, fmt.Errorf("ERR_BACKUP_WRITE_FAILED: could not publish object %s: %w", hash[:12], err)
	}
	return hash, total, storedBytes, nil
}

func (r *BackupRepository) decodeObject(hash string, expected int64, dst io.Writer, full bool) error {
	if !isHex64(hash) {
		return fmt.Errorf("ERR_BACKUP_CORRUPT: invalid object hash")
	}
	in, err := os.Open(r.objectPath(hash))
	if err != nil {
		return fmt.Errorf("ERR_BACKUP_CORRUPT: missing backup object %s: %w", hash[:12], err)
	}
	defer in.Close()

	var magic [4]byte
	if _, err := io.ReadFull(in, magic[:]); err != nil || string(magic[:]) != emb1Magic {
		return fmt.Errorf("ERR_BACKUP_CORRUPT: invalid EMB1 object header for %s", hash[:12])
	}
	if !full {
		return nil
	}

	hasher := sha256.New()
	var total int64
	var header [9]byte

	for {
		_, err := io.ReadFull(in, header[:])
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("ERR_BACKUP_CORRUPT: truncated chunk header in %s: %w", hash[:12], err)
		}

		rawLen := int64(binary.LittleEndian.Uint32(header[0:4]))
		storedLen := int64(binary.LittleEndian.Uint32(header[4:8]))
		flag := header[8]

		if (flag != 0 && flag != 1) || rawLen <= 0 || rawLen > emb1ChunkSize ||
			storedLen <= 0 || storedLen > emb1ChunkSize ||
			rawLen > expected-total || (flag == 0 && rawLen != storedLen) {
			return fmt.Errorf("ERR_BACKUP_CORRUPT: invalid chunk bounds in %s", hash[:12])
		}

		stored := make([]byte, storedLen)
		if _, err := io.ReadFull(in, stored); err != nil {
			return fmt.Errorf("ERR_BACKUP_CORRUPT: truncated chunk payload in %s: %w", hash[:12], err)
		}

		var plain []byte
		if flag == 1 {
			zr, zErr := zlib.NewReader(bytes.NewReader(stored))
			if zErr != nil {
				return fmt.Errorf("ERR_BACKUP_CORRUPT: invalid zlib chunk in %s: %w", hash[:12], zErr)
			}
			// Read strictly rawLen+1 bytes to guard against decompression bombs
			limited, rErr := io.ReadAll(io.LimitReader(zr, rawLen+1))
			closeErr := zr.Close()
			if rErr != nil || closeErr != nil || int64(len(limited)) != rawLen {
				return fmt.Errorf("ERR_BACKUP_CORRUPT: zlib chunk size mismatch in %s", hash[:12])
			}
			plain = limited
		} else {
			plain = stored
		}

		hasher.Write(plain)
		if dst != nil {
			if _, err := dst.Write(plain); err != nil {
				return err
			}
		}
		total += rawLen
	}

	if total != expected || hex.EncodeToString(hasher.Sum(nil)) != hash {
		return fmt.Errorf("ERR_BACKUP_CORRUPT: SHA-256 or size verification failed for %s", hash[:12])
	}
	return nil
}

func (r *BackupRepository) readManifest(id string) (*manifestRecord, error) {
	if !isValidBackupID(id) {
		return nil, fmt.Errorf("ERR_BACKUP_CORRUPT: invalid backup ID %q", id)
	}
	data, err := os.ReadFile(r.manifestPath(id))
	if err != nil {
		return nil, err
	}
	var m manifestRecord
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("ERR_BACKUP_CORRUPT: malformed manifest %s: %w", id, err)
	}
	if m.Schema != emb1Schema || m.ID != id || len(m.Entries) == 0 || len(m.Entries) > emb1MaxEntries {
		return nil, fmt.Errorf("ERR_BACKUP_CORRUPT: unsupported or invalid manifest %s", id)
	}

	var bytesTotal int64
	seen := make(map[string]bool, len(m.Entries))
	for _, e := range m.Entries {
		if !isSafeRelPath(e.Path) || shouldExcludeRel(e.Path) {
			return nil, fmt.Errorf("ERR_BACKUP_CORRUPT: unsafe entry in manifest %s: %s", id, e.Path)
		}
		key := strings.ToLower(e.Path)
		if seen[key] {
			return nil, fmt.Errorf("ERR_BACKUP_CORRUPT: duplicate entry in manifest %s: %s", id, e.Path)
		}
		seen[key] = true
		if !e.Directory {
			if e.Size < 0 || e.Size > emb1MaxFileBytes || e.Size > emb1MaxBackupBytes-bytesTotal || !isHex64(e.Hash) {
				return nil, fmt.Errorf("ERR_BACKUP_CORRUPT: invalid file record in manifest %s: %s", id, e.Path)
			}
			bytesTotal += e.Size
		}
	}
	if bytesTotal != m.RawBytes {
		return nil, fmt.Errorf("ERR_BACKUP_CORRUPT: manifest byte total mismatch for %s", id)
	}
	return &m, nil
}

// Create builds a new deduplicated EMB1 snapshot for either the full server or a single world.
func (r *BackupRepository) Create(serverID, serverName, serverPath, backupType, worldName, description string, compressionLevel int) (*models.Backup, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if pathOverlaps(serverPath, r.rootDir) {
		return nil, fmt.Errorf("ERR_BACKUP_OVERLAP: backup repository must live outside the server directory")
	}
	if compressionLevel < 0 || compressionLevel > 9 {
		compressionLevel = emb1DefaultLevel
	}

	var scanRoot string
	var prefix string
	if strings.EqualFold(backupType, "WORLD") && strings.TrimSpace(worldName) != "" {
		if err := validateWorldName(worldName); err != nil {
			return nil, err
		}
		scanRoot = filepath.Join(serverPath, "worlds", strings.TrimSpace(worldName))
		if _, err := os.Stat(scanRoot); err != nil {
			return nil, fmt.Errorf("ERR_BACKUP_SOURCE_MISSING: world folder %q not found: %w", worldName, err)
		}
		prefix = "worlds/" + strings.TrimSpace(worldName)
	} else {
		scanRoot = serverPath
	}

	if err := r.ensureDirs(); err != nil {
		return nil, err
	}

	start := time.Now().UTC()
	var entries []manifestEntry
	var excluded []string
	var rawTotal, storedTotal int64
	seen := make(map[string]bool)

	if prefix != "" {
		parts := strings.Split(prefix, "/")
		cur := ""
		for _, p := range parts {
			if cur == "" {
				cur = p
			} else {
				cur += "/" + p
			}
			entries = append(entries, manifestEntry{Path: cur, Directory: true})
			seen[strings.ToLower(cur)] = true
		}
	}

	err := filepath.Walk(scanRoot, func(path string, info os.FileInfo, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if len(entries) >= emb1MaxEntries {
			return fmt.Errorf("ERR_BACKUP_LIMIT: exceeded maximum entry limit (%d)", emb1MaxEntries)
		}
		rel, err := filepath.Rel(scanRoot, path)
		if err != nil || rel == "." {
			return nil
		}
		slash := strings.ReplaceAll(rel, "\\", "/")
		if prefix != "" {
			slash = prefix + "/" + slash
		}
		if strings.Count(slash, "/") > emb1MaxDepth {
			if info.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if info.Mode()&os.ModeSymlink != 0 || !isSafeRelPath(slash) || shouldExcludeRel(slash) {
			if len(excluded) < 200 {
				excluded = append(excluded, slash)
			}
			if info.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		key := strings.ToLower(slash)
		if seen[key] {
			return fmt.Errorf("ERR_BACKUP_COLLISION: case-colliding path: %s", slash)
		}
		seen[key] = true

		if info.IsDir() {
			entries = append(entries, manifestEntry{
				Path:      slash,
				Directory: true,
				ModTime:   info.ModTime().UnixMilli(),
			})
			return nil
		}

		if !info.Mode().IsRegular() {
			return nil
		}
		if info.Size() > emb1MaxFileBytes || info.Size() > emb1MaxBackupBytes-rawTotal {
			return fmt.Errorf("ERR_BACKUP_LIMIT: file too large: %s", slash)
		}

		hash, fSize, delta, err := r.encodeObject(path, info, compressionLevel)
		if err != nil {
			return err
		}
		rawTotal += fSize
		storedTotal += delta
		entries = append(entries, manifestEntry{
			Path:    slash,
			Size:    fSize,
			Hash:    hash,
			ModTime: info.ModTime().UnixMilli(),
		})
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(entries) == 0 {
		return nil, fmt.Errorf("ERR_BACKUP_EMPTY: no backupable files found in %s", scanRoot)
	}

	sort.Slice(entries, func(i, j int) bool { return entries[i].Path < entries[j].Path })

	id, err := newBackupID()
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	m := manifestRecord{
		Schema:           emb1Schema,
		ID:               id,
		ServerID:         serverID,
		ServerName:       serverName,
		Type:             backupType,
		WorldName:        worldName,
		Description:      description,
		CreatedAt:        start,
		CompletedAt:      now,
		DurationMs:       now.Sub(start).Milliseconds(),
		CompressionLevel: compressionLevel,
		RawBytes:         rawTotal,
		StoredBytes:      storedTotal,
		Verification:     "Verified (write)",
		Pinned:           false,
		Excluded:         excluded,
		Entries:          entries,
	}

	encoded, err := json.Marshal(m)
	if err != nil {
		return nil, err
	}
	if err := writeAtomic(r.manifestPath(id), encoded, 0644); err != nil {
		return nil, err
	}

	b := manifestToModel(&m, r.manifestPath(id))
	return &b, nil
}

func manifestToModel(m *manifestRecord, path string) models.Backup {
	displaySize := m.StoredBytes
	if displaySize == 0 && m.RawBytes > 0 {
		// Fully deduplicated snapshot occupies effectively zero new object bytes
		displaySize = 0
	}
	return models.Backup{
		ID:               m.ID,
		ServerID:         m.ServerID,
		ServerName:       m.ServerName,
		FileName:         fmt.Sprintf("snapshot_%s_%s.emb1", m.Type, m.CreatedAt.Local().Format("2006-01-02_15-04-05")),
		FilePath:         path,
		CreatedAt:        m.CreatedAt,
		SizeBytes:        displaySize,
		RawSizeBytes:     m.RawBytes,
		StoredSizeBytes:  m.StoredBytes,
		CompressionLevel: m.CompressionLevel,
		Format:           "emb1",
		Type:             m.Type,
		Description:      m.Description,
		WorldName:        m.WorldName,
		Verification:     m.Verification,
		Pinned:           m.Pinned,
	}
}

// List returns all valid EMB1 snapshots for the given server sorted newest first.
func (r *BackupRepository) List(serverID string) ([]models.Backup, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	entries, err := os.ReadDir(r.manifestsDir())
	if err != nil {
		if os.IsNotExist(err) {
			return []models.Backup{}, nil
		}
		return nil, err
	}

	var out []models.Backup
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		id := strings.TrimSuffix(e.Name(), ".json")
		m, err := r.readManifest(id)
		if err != nil {
			continue
		}
		if serverID != "" && m.ServerID != serverID {
			continue
		}
		out = append(out, manifestToModel(m, r.manifestPath(id)))
	}

	sort.Slice(out, func(i, j int) bool {
		return out[i].CreatedAt.After(out[j].CreatedAt)
	})
	return out, nil
}

// Verify checks a snapshot with "quick" (headers only), "full" (all chunk zlib + SHA-256),
// or "recover" (full reconstruction into a disposable temp directory).
func (r *BackupRepository) Verify(id, mode string) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	m, err := r.readManifest(id)
	if err != nil {
		return err
	}

	var vErr error
	switch strings.ToLower(mode) {
	case "quick":
		checked := make(map[string]bool)
		for _, e := range m.Entries {
			if e.Directory || checked[e.Hash] {
				continue
			}
			checked[e.Hash] = true
			if vErr = r.decodeObject(e.Hash, e.Size, nil, false); vErr != nil {
				break
			}
		}
	case "recover":
		tmpDir, tErr := os.MkdirTemp("", "llsm-verify-*")
		if tErr != nil {
			return tErr
		}
		defer os.RemoveAll(tmpDir)
		vErr = r.materialize(m, tmpDir)
	default:
		checked := make(map[string]bool)
		for _, e := range m.Entries {
			if e.Directory || checked[e.Hash] {
				continue
			}
			checked[e.Hash] = true
			if vErr = r.decodeObject(e.Hash, e.Size, nil, true); vErr != nil {
				break
			}
		}
	}

	now := time.Now().UTC()
	m.VerifiedAt = &now
	if vErr != nil {
		m.Verification = "Verification failed"
	} else if strings.EqualFold(mode, "recover") {
		m.Verification = "Files reconstructed"
	} else if strings.EqualFold(mode, "quick") {
		if m.Verification == "" {
			m.Verification = "Quick check OK"
		}
	} else {
		m.Verification = "Integrity verified"
	}
	if data, jErr := json.Marshal(m); jErr == nil {
		_ = writeAtomic(r.manifestPath(id), data, 0644)
	}
	return vErr
}

func (r *BackupRepository) materialize(m *manifestRecord, targetDir string) error {
	for _, e := range m.Entries {
		if !isSafeRelPath(e.Path) {
			return fmt.Errorf("ERR_ARCHIVE_UNSAFE: unsafe path in backup: %s", e.Path)
		}
		dest := filepath.Join(targetDir, filepath.FromSlash(e.Path))
		if e.Directory {
			if err := os.MkdirAll(dest, 0755); err != nil {
				return err
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(dest), 0755); err != nil {
			return err
		}
		out, err := os.OpenFile(dest, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0644)
		if err != nil {
			return err
		}
		dErr := r.decodeObject(e.Hash, e.Size, out, true)
		cErr := out.Close()
		if dErr != nil {
			_ = os.Remove(dest)
			return dErr
		}
		if cErr != nil {
			return cErr
		}
	}
	return nil
}

// Restore verifies every chunk into a staging folder first, then atomically copies
// the verified files into serverPath so a corrupt backup never leaves a half-restored world.
func (r *BackupRepository) Restore(id, serverPath string) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	if pathOverlaps(serverPath, r.rootDir) {
		return fmt.Errorf("ERR_BACKUP_OVERLAP: restore target overlaps backup repository")
	}
	m, err := r.readManifest(id)
	if err != nil {
		return err
	}

	stageDir, err := os.MkdirTemp("", "llsm-restore-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stageDir)

	if err := r.materialize(m, stageDir); err != nil {
		return err
	}

	// Apply staged files into serverPath
	return filepath.Walk(stageDir, func(src string, info os.FileInfo, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(stageDir, src)
		if err != nil || rel == "." {
			return nil
		}
		dst := filepath.Join(serverPath, rel)
		if info.IsDir() {
			return os.MkdirAll(dst, 0755)
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
			return err
		}
		data, err := os.ReadFile(src)
		if err != nil {
			return err
		}
		return writeAtomic(dst, data, 0644)
	})
}

// ExportZip reconstructs a verified EMB1 snapshot into a portable standalone .zip archive.
func (r *BackupRepository) ExportZip(id, destZip string) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	m, err := r.readManifest(id)
	if err != nil {
		return err
	}

	if err := os.MkdirAll(filepath.Dir(destZip), 0755); err != nil {
		return err
	}
	tmpZip := destZip + ".tmp"
	zf, err := os.Create(tmpZip)
	if err != nil {
		return err
	}
	cleanup := true
	defer func() {
		if cleanup {
			zf.Close()
			_ = os.Remove(tmpZip)
		}
	}()

	zw := zip.NewWriter(zf)
	for _, e := range m.Entries {
		if e.Directory {
			if _, err := zw.Create(e.Path + "/"); err != nil {
				zw.Close()
				return err
			}
			continue
		}
		hdr := &zip.FileHeader{
			Name:   e.Path,
			Method: zip.Deflate,
		}
		if e.ModTime > 0 {
			hdr.Modified = time.UnixMilli(e.ModTime)
		}
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			zw.Close()
			return err
		}
		if err := r.decodeObject(e.Hash, e.Size, w, true); err != nil {
			zw.Close()
			return err
		}
	}
	if err := zw.Close(); err != nil {
		return err
	}
	if err := zf.Sync(); err != nil {
		return err
	}
	if err := zf.Close(); err != nil {
		return err
	}
	cleanup = false
	return os.Rename(tmpZip, destZip)
}

// SetPinned toggles whether a snapshot is protected from automatic pruning/deletion.
func (r *BackupRepository) SetPinned(id string, pinned bool) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	m, err := r.readManifest(id)
	if err != nil {
		return err
	}
	m.Pinned = pinned
	data, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return writeAtomic(r.manifestPath(id), data, 0644)
}

// Delete removes an unpinned snapshot as long as at least one other snapshot remains
// for the server, then garbage-collects unreferenced content objects.
func (r *BackupRepository) Delete(id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	target, err := r.readManifest(id)
	if err != nil {
		return err
	}
	if target.Pinned {
		return fmt.Errorf("ERR_BACKUP_PINNED: unpin this backup before deleting it")
	}

	entries, err := os.ReadDir(r.manifestsDir())
	if err != nil {
		return err
	}
	otherCount := 0
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		oid := strings.TrimSuffix(e.Name(), ".json")
		if oid == id {
			continue
		}
		if om, rErr := r.readManifest(oid); rErr == nil && om.ServerID == target.ServerID {
			otherCount++
		}
	}
	if otherCount == 0 {
		return fmt.Errorf("ERR_BACKUP_LAST_USABLE: keep at least one backup for this server")
	}

	if err := os.Remove(r.manifestPath(id)); err != nil {
		return err
	}
	return r.gcObjectsLocked()
}

// Prune removes the oldest unpinned snapshots exceeding maxRetained (always preserving
// pinned snapshots and at least 1 backup), then garbage-collects unreferenced objects.
func (r *BackupRepository) Prune(serverID string, maxRetained int) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if maxRetained <= 0 {
		return 0, nil
	}

	entries, err := os.ReadDir(r.manifestsDir())
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, err
	}

	var list []*manifestRecord
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		id := strings.TrimSuffix(e.Name(), ".json")
		if m, rErr := r.readManifest(id); rErr == nil && (serverID == "" || m.ServerID == serverID) {
			list = append(list, m)
		}
	}

	sort.Slice(list, func(i, j int) bool {
		return list[i].CreatedAt.After(list[j].CreatedAt)
	})

	if len(list) <= maxRetained {
		return 0, nil
	}

	deleted := 0
	for i := maxRetained; i < len(list); i++ {
		if list[i].Pinned {
			continue
		}
		if err := os.Remove(r.manifestPath(list[i].ID)); err == nil {
			deleted++
		}
	}
	if deleted > 0 {
		_ = r.gcObjectsLocked()
	}
	return deleted, nil
}

func (r *BackupRepository) gcObjectsLocked() error {
	referenced := make(map[string]bool)
	entries, err := os.ReadDir(r.manifestsDir())
	if err != nil {
		return err
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		id := strings.TrimSuffix(e.Name(), ".json")
		m, rErr := r.readManifest(id)
		if rErr != nil {
			// Pause GC if any manifest is unreadable so we never delete live objects.
			return fmt.Errorf("ERR_BACKUP_CORRUPT: GC paused due to unreadable manifest %s: %w", id, rErr)
		}
		for _, item := range m.Entries {
			if item.Hash != "" {
				referenced[item.Hash] = true
			}
		}
	}

	objs, err := os.ReadDir(r.objectsDir())
	if err != nil {
		return err
	}
	for _, o := range objs {
		if o.IsDir() {
			continue
		}
		name := o.Name()
		if isHex64(name) && !referenced[name] {
			_ = os.Remove(r.objectPath(name))
		}
	}
	return nil
}
