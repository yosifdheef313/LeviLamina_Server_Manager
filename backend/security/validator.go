package security

import (
	"archive/zip"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
)

var DangerousExtensions = map[string]bool{
	".exe": true,
	".bat": true,
	".cmd": true,
	".vbs": true,
	".ps1": true,
	".scr": true,
	".pif": true,
}

// SanitizeExtractPath prevents zip slip and path traversal vulnerabilities
// while still allowing legitimate filenames that contain ".." as a substring (e.g. "a..b.png").
func SanitizeExtractPath(destDir, targetPath string) (string, error) {
	if strings.ContainsRune(targetPath, 0) {
		return "", fmt.Errorf("ERR_ARCHIVE_UNSAFE: null byte in archive entry path")
	}

	// Normalize separators for consistent cross-platform segment checks
	normalized := strings.ReplaceAll(targetPath, "\\", "/")
	if strings.HasPrefix(normalized, "/") || filepath.IsAbs(targetPath) || (len(normalized) >= 2 && normalized[1] == ':') {
		return "", fmt.Errorf("ERR_ARCHIVE_UNSAFE: absolute or drive-prefixed path not allowed: %s", targetPath)
	}
	if strings.Contains(normalized, ":") {
		return "", fmt.Errorf("ERR_ARCHIVE_UNSAFE: colon/alternate data stream not allowed: %s", targetPath)
	}

	for _, seg := range strings.Split(normalized, "/") {
		if seg == ".." {
			return "", fmt.Errorf("security error: path traversal attempt detected: %s", targetPath)
		}
	}

	cleanedDest := filepath.Clean(destDir)
	cleanTarget := filepath.FromSlash(normalized)
	fullPath := filepath.Clean(filepath.Join(cleanedDest, cleanTarget))

	rel, err := filepath.Rel(cleanedDest, fullPath)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", fmt.Errorf("security error: destination escapes sandbox directory: %s", targetPath)
	}

	return fullPath, nil
}

// ExtractZipSafely extracts zip files with strict size limits, symlink rejection, and path validation
func ExtractZipSafely(zipReader *zip.Reader, targetDir string, maxSizeBytes int64, allowBinaries bool) error {
	const maxSingleFile uint64 = 500 * 1024 * 1024 // 500MB per file limit
	var totalBytes int64

	for _, file := range zipReader.File {
		// Reject symlink entries
		if file.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("security error: archive contains disallowed symlink %s", file.Name)
		}

		// Enforce size limit and prevent uint64 -> int64 overflow against zip bombs
		if file.UncompressedSize64 > maxSingleFile || file.UncompressedSize64 > math.MaxInt64-1 {
			return fmt.Errorf("file %s exceeds maximum allowed uncompressed size", file.Name)
		}

		fileSize := int64(file.UncompressedSize64)
		if maxSizeBytes > 0 && (totalBytes > maxSizeBytes || fileSize > maxSizeBytes-totalBytes) {
			return fmt.Errorf("archive exceeds total extraction size limit of %d bytes", maxSizeBytes)
		}
		totalBytes += fileSize

		// Check for forbidden executable files if allowBinaries is false
		ext := strings.ToLower(filepath.Ext(file.Name))
		if !allowBinaries && DangerousExtensions[ext] {
			return fmt.Errorf("security error: archive contains forbidden executable payload %s", file.Name)
		}

		destPath, err := SanitizeExtractPath(targetDir, file.Name)
		if err != nil {
			return err
		}

		if file.FileInfo().IsDir() {
			if err := os.MkdirAll(destPath, 0755); err != nil {
				return fmt.Errorf("failed to create directory %s: %w", destPath, err)
			}
			continue
		}

		if err := os.MkdirAll(filepath.Dir(destPath), 0755); err != nil {
			return fmt.Errorf("failed to create parent dir for %s: %w", destPath, err)
		}

		srcFile, err := file.Open()
		if err != nil {
			return fmt.Errorf("failed to open zipped file %s: %w", file.Name, err)
		}

		dstFile, err := os.OpenFile(destPath, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, file.Mode().Perm())
		if err != nil {
			srcFile.Close()
			return fmt.Errorf("failed to create target file %s: %w", destPath, err)
		}

		// Copy with limit
		copied, err := io.Copy(dstFile, io.LimitReader(srcFile, fileSize+1))
		srcFile.Close()
		dstFile.Close()

		if err != nil {
			return fmt.Errorf("error extracting %s: %w", file.Name, err)
		}
		if copied > fileSize {
			_ = os.Remove(destPath)
			return fmt.Errorf("decompression bomb detected in %s", file.Name)
		}
	}

	return nil
}
