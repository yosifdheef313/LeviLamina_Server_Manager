// Package lip provides a programmatic interface to LeviMC's official 'lip'
// package manager for LeviLamina mod and plugin distribution. It dynamically
// installs and updates 'lip' so users never have to manage it manually.
package lip

import (
	"archive/zip"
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
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"levilamina-server-manager/backend/platform"
)

// BinaryName returns the platform-native lip executable filename.
func BinaryName() string {
	if runtime.GOOS == "windows" {
		return "lip.exe"
	}
	return "lip"
}

var semverExtractRe = regexp.MustCompile(`(\d+\.\d+(?:\.\d+)?)`)

// LipClient encapsulates discovery, mandatory auto-installation, auto-updating,
// and command dispatch for the 'lip' CLI.
type LipClient struct {
	customLipPath string
	mu            sync.Mutex
	lastChecked   time.Time
	cachedRelease *lipReleaseInfo
	preferMirror  bool
}

type lipReleaseInfo struct {
	TagName   string
	Version   string
	AssetURL  string
	AssetSHA  string
	AssetName string
}

// NewLipClient creates an unconfigured LipClient instance.
func NewLipClient() *LipClient {
	return &LipClient{}
}

// CommandResult represents the structured standard I/O and exit status of a lip invocation.
type CommandResult struct {
	Success  bool   `json:"success"`
	ExitCode int    `json:"exitCode"`
	Stdout   string `json:"stdout"`
	Stderr   string `json:"stderr"`
	Error    string `json:"error,omitempty"`
}

// SetPreferMirror controls whether optional proxy mirrors are tried before official GitHub.
func (c *LipClient) SetPreferMirror(prefer bool) {
	c.mu.Lock()
	c.preferMirror = prefer
	c.mu.Unlock()
}

// FindLipPath locates the lip binary via multi-tier discovery:
// 1. Explicitly configured path override
// 2. Managed toolchain directory (~/.llsm/tools/lip.exe)
// 3. Active server instance directory (serverPath/lip.exe)
// 4. System %PATH% environment variable
// 5. Standard Windows installation paths
func (c *LipClient) FindLipPath(serverPath string) (string, bool) {
	c.mu.Lock()
	custom := c.customLipPath
	c.mu.Unlock()

	if custom != "" {
		if fi, err := os.Stat(custom); err == nil && !fi.IsDir() && fi.Size() > 1000 {
			return custom, true
		}
	}

	userHome, _ := os.UserHomeDir()
	binName := BinaryName()
	appToolLip := filepath.Join(userHome, ".llsm", "tools", binName)
	if fi, err := os.Stat(appToolLip); err == nil && !fi.IsDir() && fi.Size() > 1000 {
		return appToolLip, true
	}

	if serverPath != "" {
		localServerLip := filepath.Join(serverPath, binName)
		if fi, err := os.Stat(localServerLip); err == nil && !fi.IsDir() && fi.Size() > 1000 {
			return localServerLip, true
		}
	}

	if p, err := exec.LookPath(binName); err == nil {
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() && fi.Size() > 1000 {
			return p, true
		}
	}
	if p, err := exec.LookPath("lip"); err == nil {
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() && fi.Size() > 1000 {
			return p, true
		}
	}

	standardPaths := []string{
		`C:\Program Files\lip\lip.exe`,
		`C:\Program Files (x86)\lip\lip.exe`,
	}
	if runtime.GOOS != "windows" {
		standardPaths = []string{
			"/usr/local/bin/lip",
			"/usr/bin/lip",
			filepath.Join(userHome, ".local", "bin", "lip"),
		}
	} else if localAppData := os.Getenv("LOCALAPPDATA"); localAppData != "" {
		standardPaths = append(standardPaths, filepath.Join(localAppData, "Programs", "lip", "lip.exe"))
	}
	for _, sp := range standardPaths {
		if fi, err := os.Stat(sp); err == nil && !fi.IsDir() && fi.Size() > 1000 {
			return sp, true
		}
	}

	return "", false
}

// GetVersion returns normalized LIP version string from the discovered binary.
func (c *LipClient) GetVersion(serverPath string) (string, error) {
	lipPath, found := c.FindLipPath(serverPath)
	if !found {
		return "", fmt.Errorf("ERR_LIP_MISSING: lip binary not found")
	}
	return queryBinaryVersion(lipPath)
}

func queryBinaryVersion(exePath string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, exePath, "--version")
	platform.SetHidden(cmd, true)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("failed to query lip version: %w", err)
	}
	raw := strings.TrimSpace(string(out))
	if m := semverExtractRe.FindStringSubmatch(raw); len(m) == 2 {
		return m[1], nil
	}
	return raw, nil
}

// CompareVersions returns >0 if a>b, <0 if a<b, 0 if equal.
func CompareVersions(a, b string) int {
	clean := func(v string) []int {
		v = strings.TrimLeft(strings.TrimSpace(v), "vV")
		if m := semverExtractRe.FindStringSubmatch(v); len(m) == 2 {
			v = m[1]
		}
		parts := strings.Split(v, ".")
		nums := make([]int, 0, len(parts))
		for _, p := range parts {
			n, _ := strconv.Atoi(p)
			nums = append(nums, n)
		}
		return nums
	}
	pa, pb := clean(a), clean(b)
	maxLen := len(pa)
	if len(pb) > maxLen {
		maxLen = len(pb)
	}
	for i := 0; i < maxLen; i++ {
		var x, y int
		if i < len(pa) {
			x = pa[i]
		}
		if i < len(pb) {
			y = pb[i]
		}
		if x != y {
			return x - y
		}
	}
	return 0
}

// GetLatestVersion fetches (and caches for 6h) the latest upstream lip version from GitHub.
func (c *LipClient) GetLatestVersion(ctx context.Context) (string, error) {
	rel, err := c.fetchLatestRelease(ctx, false)
	if err != nil {
		return "", err
	}
	return rel.Version, nil
}

func (c *LipClient) fetchLatestRelease(ctx context.Context, force bool) (*lipReleaseInfo, error) {
	c.mu.Lock()
	if !force && c.cachedRelease != nil && time.Since(c.lastChecked) < 6*time.Hour {
		rel := *c.cachedRelease
		c.mu.Unlock()
		return &rel, nil
	}
	c.mu.Unlock()

	reqCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, "GET", "https://api.github.com/repos/LiteLDev/lip/releases/latest", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "LeviLaminaServerManager/1.3.0")
	req.Header.Set("Accept", "application/vnd.github+json")

	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("ERR_NETWORK_HTTP: GitHub API returned HTTP %d for lip release", resp.StatusCode)
	}

	var release struct {
		TagName string `json:"tag_name"`
		Assets  []struct {
			Name               string `json:"name"`
			BrowserDownloadURL string `json:"browser_download_url"`
			Digest             string `json:"digest"`
		} `json:"assets"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&release); err != nil {
		return nil, err
	}

	info := &lipReleaseInfo{
		TagName: release.TagName,
		Version: strings.TrimLeft(strings.TrimSpace(release.TagName), "vV"),
	}
	for _, a := range release.Assets {
		name := strings.ToLower(a.Name)
		matched := false
		if runtime.GOOS == "windows" {
			matched = strings.Contains(name, "win") && strings.Contains(name, "x64") && strings.HasSuffix(name, ".zip") && !strings.Contains(name, "arm")
		} else {
			wantArch := "x64"
			if runtime.GOARCH == "arm64" {
				wantArch = "arm64"
			}
			matched = strings.Contains(name, "linux") && strings.Contains(name, wantArch) &&
				(strings.HasSuffix(name, ".tar.xz") || strings.HasSuffix(name, ".tar.gz") || strings.HasSuffix(name, ".zip"))
		}
		if matched {
			info.AssetName = a.Name
			info.AssetURL = a.BrowserDownloadURL
			if strings.HasPrefix(strings.ToLower(a.Digest), "sha256:") {
				info.AssetSHA = strings.TrimPrefix(strings.ToLower(a.Digest), "sha256:")
			}
			break
		}
	}
	if info.AssetURL == "" {
		return nil, fmt.Errorf("ERR_LIP_MISSING: no %s asset found in lip release %s", runtime.GOOS, release.TagName)
	}

	c.mu.Lock()
	c.cachedRelease = info
	c.lastChecked = time.Now()
	c.mu.Unlock()

	cp := *info
	return &cp, nil
}

// EnsureLatestLip guarantees lip.exe is installed AND updated to the latest upstream
// release. If offline while a working lip.exe already exists, it keeps using the
// existing binary rather than blocking server management.
func (c *LipClient) EnsureLatestLip(ctx context.Context, serverPath string, onProgress func(string)) (string, error) {
	if onProgress == nil {
		onProgress = func(string) {}
	}

	existingPath, found := c.FindLipPath(serverPath)
	currentVer := ""
	if found {
		if v, err := queryBinaryVersion(existingPath); err == nil {
			currentVer = v
		}
	}

	rel, relErr := c.fetchLatestRelease(ctx, false)
	if relErr != nil {
		if found {
			onProgress(fmt.Sprintf("Using installed LIP v%s (offline check skipped)", currentVer))
			return existingPath, nil
		}
		return "", fmt.Errorf("ERR_LIP_MISSING: lip is not installed and release check failed: %w", relErr)
	}

	if found && currentVer != "" && CompareVersions(currentVer, rel.Version) >= 0 {
		c.mu.Lock()
		c.customLipPath = existingPath
		c.mu.Unlock()
		if serverPath != "" {
			serverLip := filepath.Join(serverPath, BinaryName())
			if !strings.EqualFold(filepath.Clean(existingPath), filepath.Clean(serverLip)) {
				if _, err := os.Stat(serverLip); os.IsNotExist(err) {
					_ = copyLipFile(existingPath, serverLip)
					_ = os.Chmod(serverLip, 0755)
				}
			}
		}
		return existingPath, nil
	}

	if found {
		onProgress(fmt.Sprintf("Updating LIP from v%s to v%s...", currentVer, rel.Version))
	} else {
		onProgress(fmt.Sprintf("Installing mandatory LIP v%s...", rel.Version))
	}

	installedPath, err := c.downloadAndInstallRelease(ctx, rel)
	if err != nil {
		if found {
			onProgress(fmt.Sprintf("LIP update failed (%v); keeping installed v%s", err, currentVer))
			return existingPath, nil
		}
		return "", err
	}

	if serverPath != "" {
		serverLip := filepath.Join(serverPath, BinaryName())
		if !strings.EqualFold(filepath.Clean(installedPath), filepath.Clean(serverLip)) {
			_ = copyLipFile(installedPath, serverLip)
			_ = os.Chmod(serverLip, 0755)
		}
	}

	onProgress(fmt.Sprintf("LIP v%s ready", rel.Version))
	return installedPath, nil
}

// InstallLipBinary dynamically downloads and installs/updates the latest lip release.
func (c *LipClient) InstallLipBinary() (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	rel, err := c.fetchLatestRelease(ctx, true)
	if err != nil {
		return "", err
	}
	return c.downloadAndInstallRelease(ctx, rel)
}

func (c *LipClient) downloadAndInstallRelease(ctx context.Context, rel *lipReleaseInfo) (string, error) {
	userHome, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	toolsDir := filepath.Join(userHome, ".llsm", "tools")
	if err := os.MkdirAll(toolsDir, 0755); err != nil {
		return "", err
	}
	targetExe := filepath.Join(toolsDir, BinaryName())

	// Official GitHub FIRST; proxy mirror only as secondary fallback (unless user opted in).
	candidateURLs := []string{rel.AssetURL}
	mirrorURL := "https://ghproxy.net/" + rel.AssetURL
	c.mu.Lock()
	preferMirror := c.preferMirror
	c.mu.Unlock()
	if preferMirror {
		candidateURLs = []string{mirrorURL, rel.AssetURL}
	} else {
		candidateURLs = append(candidateURLs, mirrorURL)
	}

	client := &http.Client{Timeout: 90 * time.Second}
	var body []byte
	var lastErr error

	for _, downloadURL := range candidateURLs {
		req, err := http.NewRequestWithContext(ctx, "GET", downloadURL, nil)
		if err != nil {
			lastErr = err
			continue
		}
		req.Header.Set("User-Agent", "LeviLaminaServerManager/1.3.0")

		resp, err := client.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		if resp.StatusCode != http.StatusOK {
			lastErr = fmt.Errorf("HTTP error %d downloading %s", resp.StatusCode, downloadURL)
			resp.Body.Close()
			continue
		}
		data, rErr := io.ReadAll(io.LimitReader(resp.Body, 150*1024*1024))
		resp.Body.Close()
		if rErr != nil {
			lastErr = rErr
			continue
		}
		if len(data) < 1024 {
			lastErr = fmt.Errorf("downloaded archive too small (%d bytes)", len(data))
			continue
		}
		if rel.AssetSHA != "" {
			sum := sha256.Sum256(data)
			got := hex.EncodeToString(sum[:])
			if !strings.EqualFold(got, rel.AssetSHA) {
				lastErr = fmt.Errorf("ERR_CHECKSUM_MISMATCH: lip sha256 mismatch (expected %s, got %s)", rel.AssetSHA, got)
				continue
			}
		}
		body = data
		lastErr = nil
		break
	}

	if lastErr != nil || len(body) == 0 {
		return "", fmt.Errorf("ERR_NETWORK_DOWNLOAD: failed to download lip binary: %w", lastErr)
	}

	tmpExe := targetExe + ".tmp"
	binName := BinaryName()
	lowerAsset := strings.ToLower(rel.AssetName)
	foundExe := false

	if strings.HasSuffix(lowerAsset, ".tar.xz") || strings.HasSuffix(lowerAsset, ".tar.gz") {
		tmpArchive := filepath.Join(toolsDir, "lip-download.tar")
		if strings.HasSuffix(lowerAsset, ".tar.xz") {
			tmpArchive += ".xz"
		} else {
			tmpArchive += ".gz"
		}
		if err := os.WriteFile(tmpArchive, body, 0644); err != nil {
			return "", err
		}
		defer os.Remove(tmpArchive)

		extractDir, mkErr := os.MkdirTemp(toolsDir, "lip-extract-*")
		if mkErr != nil {
			return "", mkErr
		}
		defer os.RemoveAll(extractDir)

		tarFlag := "-xzf"
		if strings.HasSuffix(lowerAsset, ".tar.xz") {
			tarFlag = "-xJf"
		}
		tarCmd := exec.CommandContext(ctx, "tar", tarFlag, tmpArchive, "-C", extractDir)
		if out, tErr := tarCmd.CombinedOutput(); tErr != nil {
			return "", fmt.Errorf("ERR_ARCHIVE_CORRUPT: failed to extract %s: %w (%s)", rel.AssetName, tErr, string(out))
		}
		_ = filepath.WalkDir(extractDir, func(p string, d os.DirEntry, wErr error) error {
			if wErr != nil || d.IsDir() || foundExe {
				return nil
			}
			if strings.EqualFold(d.Name(), binName) {
				if cErr := copyLipFile(p, tmpExe); cErr == nil {
					_ = os.Chmod(tmpExe, 0755)
					foundExe = true
				}
			}
			return nil
		})
	} else {
		zr, err := zip.NewReader(bytes.NewReader(body), int64(len(body)))
		if err != nil {
			return "", fmt.Errorf("ERR_ARCHIVE_CORRUPT: invalid lip zip archive: %w", err)
		}
		for _, f := range zr.File {
			if strings.EqualFold(filepath.Base(f.Name), binName) {
				rc, err := f.Open()
				if err != nil {
					return "", err
				}
				out, err := os.OpenFile(tmpExe, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0755)
				if err != nil {
					rc.Close()
					return "", err
				}
				_, copyErr := io.Copy(out, io.LimitReader(rc, 200*1024*1024))
				rc.Close()
				syncErr := out.Sync()
				closeErr := out.Close()
				if copyErr != nil || syncErr != nil || closeErr != nil {
					_ = os.Remove(tmpExe)
					if copyErr != nil {
						return "", copyErr
					}
					if syncErr != nil {
						return "", syncErr
					}
					return "", closeErr
				}
				foundExe = true
				break
			}
		}
	}
	if !foundExe {
		_ = os.Remove(tmpExe)
		return "", fmt.Errorf("ERR_ARCHIVE_CORRUPT: %s not found inside downloaded release archive", binName)
	}

	// Verify the freshly staged binary runs cleanly before replacing the active one
	if _, err := queryBinaryVersion(tmpExe); err != nil {
		_ = os.Remove(tmpExe)
		return "", fmt.Errorf("ERR_LIP_BAD_BINARY: downloaded %s failed self-check: %w", binName, err)
	}

	if err := os.Rename(tmpExe, targetExe); err != nil {
		_ = os.Remove(tmpExe)
		return "", err
	}

	c.mu.Lock()
	c.customLipPath = targetExe
	c.mu.Unlock()
	return targetExe, nil
}

// RunLipCommand automatically ensures the latest lip binary is available before running args.
func (c *LipClient) RunLipCommand(ctx context.Context, serverPath string, args ...string) (*CommandResult, error) {
	lipPath, err := c.EnsureLatestLip(ctx, serverPath, nil)
	if err != nil {
		return &CommandResult{
			Success:  false,
			ExitCode: -1,
			Error:    err.Error(),
		}, err
	}

	cmd := exec.CommandContext(ctx, lipPath, args...)
	if serverPath != "" {
		cleanDir := filepath.Clean(serverPath)
		_ = os.MkdirAll(cleanDir, 0755)
		if info, err := os.Stat(cleanDir); err == nil && info.IsDir() {
			cmd.Dir = cleanDir
		}
	}
	platform.SetHidden(cmd, true)

	var stdoutBuf, stderrBuf bytes.Buffer
	cmd.Stdout = &stdoutBuf
	cmd.Stderr = &stderrBuf

	runErr := cmd.Run()
	res := &CommandResult{
		ExitCode: 0,
		Stdout:   stdoutBuf.String(),
		Stderr:   stderrBuf.String(),
	}
	if runErr != nil {
		res.Success = false
		if exitErr, ok := runErr.(*exec.ExitError); ok {
			res.ExitCode = exitErr.ExitCode()
		} else {
			res.ExitCode = -1
		}
		res.Error = runErr.Error()
	} else {
		res.Success = true
	}

	return res, nil
}

// InstallPackage runs `lip install <pkg> -y`
func (c *LipClient) InstallPackage(ctx context.Context, serverPath, pkgIdentifier string) (*CommandResult, error) {
	return c.RunLipCommand(ctx, serverPath, "install", pkgIdentifier, "-y")
}

// UpdatePackage runs `lip update <pkg> -y`
func (c *LipClient) UpdatePackage(ctx context.Context, serverPath, pkgIdentifier string) (*CommandResult, error) {
	return c.RunLipCommand(ctx, serverPath, "update", pkgIdentifier, "-y")
}

func copyLipFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	if err := os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
		return err
	}
	tmp := dst + ".tmp"
	out, err := os.Create(tmp)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, dst)
}
