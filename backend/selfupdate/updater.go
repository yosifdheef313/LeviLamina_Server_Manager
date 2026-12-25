// Package selfupdate handles dynamic in-app updates for LeviLamina Server Manager
// itself, modeled after LiteLDev/LeviLauncher's internal/update flow.
//
// It downloads the standalone Windows executable asset directly (never launching
// the NSIS setup wizard), verifies its SHA-256 digest when provided by GitHub,
// elevates silently only if the install folder requires admin rights, replaces
// the binary in-place once the previous process exits, and restarts automatically.
package selfupdate

import (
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
	"strconv"
	"strings"
	"time"

	"levilamina-server-manager/backend/lip"
	"levilamina-server-manager/backend/models"
	"levilamina-server-manager/backend/platform"
)

const (
	// CurrentVersion must stay in sync with frontend/package.json and project.nsi.
	CurrentVersion = "1.3.0"
	RepoOwner      = "yosifdheef313"
	RepoName       = "LeviLamina_Server_Manager"

	FlagApplyUpdate       = "--apply-update"
	FlagPostUpdateRestart = "--post-update-restart"
)

type ProgressEvent struct {
	Phase      string  `json:"phase"`
	Downloaded int64   `json:"downloaded"`
	Total      int64   `json:"total"`
	Percent    float64 `json:"percent"`
}

type githubRelease struct {
	TagName     string `json:"tag_name"`
	Name        string `json:"name"`
	Body        string `json:"body"`
	HTMLURL     string `json:"html_url"`
	PublishedAt string `json:"published_at"`
	Prerelease  bool   `json:"prerelease"`
	Assets      []struct {
		Name               string `json:"name"`
		BrowserDownloadURL string `json:"browser_download_url"`
		Size               int64  `json:"size"`
		Digest             string `json:"digest"`
	} `json:"assets"`
}

// GetCurrentVersion returns the compiled application version.
func GetCurrentVersion() string {
	return CurrentVersion
}

// CheckForAppUpdate queries GitHub Releases for a newer standalone binary release.
func CheckForAppUpdate(ctx context.Context) *models.AppUpdateInfo {
	return checkFromURL(ctx, fmt.Sprintf("https://api.github.com/repos/%s/%s/releases/latest", RepoOwner, RepoName))
}

func checkFromURL(ctx context.Context, apiURL string) *models.AppUpdateInfo {
	info := &models.AppUpdateInfo{
		CurrentVersion: CurrentVersion,
		LatestVersion:  CurrentVersion,
	}

	reqCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, "GET", apiURL, nil)
	if err != nil {
		info.Error = fmt.Sprintf("ERR_UPDATE_RELEASE_UNAVAILABLE: %v", err)
		return info
	}
	req.Header.Set("User-Agent", "LeviLaminaServerManager/"+CurrentVersion)
	req.Header.Set("Accept", "application/vnd.github+json")

	client := &http.Client{Timeout: 12 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		info.Error = fmt.Sprintf("ERR_UPDATE_RELEASE_UNAVAILABLE: %v", err)
		return info
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		info.Error = fmt.Sprintf("ERR_UPDATE_RELEASE_UNAVAILABLE: GitHub returned HTTP %d", resp.StatusCode)
		return info
	}

	var rel githubRelease
	if err := json.NewDecoder(resp.Body).Decode(&rel); err != nil {
		info.Error = fmt.Sprintf("ERR_UPDATE_RELEASE_UNAVAILABLE: invalid release JSON: %v", err)
		return info
	}

	latest := strings.TrimLeft(strings.TrimSpace(rel.TagName), "vV")
	info.LatestVersion = latest
	info.ReleaseNotes = rel.Body
	info.ReleaseURL = rel.HTMLURL
	info.PublishedAt = rel.PublishedAt

	// Prefer the standalone platform binary asset so NO setup wizard pops up during self-update!
	for _, a := range rel.Assets {
		if matchStandaloneAsset(a.Name) {
			info.AssetName = a.Name
			info.AssetURL = a.BrowserDownloadURL
			info.AssetSize = a.Size
			if strings.HasPrefix(strings.ToLower(a.Digest), "sha256:") {
				info.AssetSHA256 = strings.TrimPrefix(strings.ToLower(a.Digest), "sha256:")
			}
			break
		}
	}

	if latest != "" && lip.CompareVersions(latest, CurrentVersion) > 0 {
		info.HasUpdate = true
	}
	return info
}

func canWriteDir(dir string) bool {
	probe := filepath.Join(dir, fmt.Sprintf(".llsm_write_test_%d.tmp", time.Now().UnixNano()))
	f, err := os.Create(probe)
	if err != nil {
		return false
	}
	_ = f.Close()
	_ = os.Remove(probe)
	return true
}

// DownloadAndApply downloads the standalone release executable to ~/.llsm/updates,
// verifies its SHA-256 hash if available, spawns the staged executable in hidden
// --apply-update mode (elevating via UAC only if needed), and returns nil so the
// caller exits cleanly and the updated app relaunches automatically.
func DownloadAndApply(ctx context.Context, llsmDir string, onProgress func(ProgressEvent)) (*models.AppUpdateInfo, error) {
	if onProgress == nil {
		onProgress = func(ProgressEvent) {}
	}
	onProgress(ProgressEvent{Phase: "checking", Percent: 0})

	info := CheckForAppUpdate(ctx)
	if info.Error != "" {
		return info, fmt.Errorf("%s", info.Error)
	}
	if !info.HasUpdate {
		return info, fmt.Errorf("ERR_UPDATE_NOT_AVAILABLE: already running latest version v%s", CurrentVersion)
	}
	if info.AssetURL == "" {
		return info, fmt.Errorf("ERR_UPDATE_ASSET_MISSING: standalone executable asset (%s) not found in release v%s", ExeAssetName, info.LatestVersion)
	}

	targetExe, err := os.Executable()
	if err != nil {
		return info, fmt.Errorf("ERR_UPDATE_INSTALL_FAILED: cannot locate running executable: %w", err)
	}
	if resolved, rErr := filepath.EvalSymlinks(targetExe); rErr == nil {
		targetExe = resolved
	}

	updDir := filepath.Join(llsmDir, "updates")
	if err := os.MkdirAll(updDir, 0755); err != nil {
		return info, fmt.Errorf("ERR_UPDATE_WRITE_FAILED: %w", err)
	}
	stagedExe := filepath.Join(updDir, stagedFilename(info.LatestVersion))
	partial := stagedExe + ".part"
	_ = os.Remove(partial)

	onProgress(ProgressEvent{Phase: "downloading", Total: info.AssetSize, Percent: 0})
	if err := downloadWithProgress(ctx, info.AssetURL, partial, info.AssetSHA256, onProgress); err != nil {
		_ = os.Remove(partial)
		return info, err
	}
	if err := os.Rename(partial, stagedExe); err != nil {
		_ = os.Remove(partial)
		return info, fmt.Errorf("ERR_UPDATE_WRITE_FAILED: %w", err)
	}
	_ = os.Chmod(stagedExe, 0755)

	onProgress(ProgressEvent{Phase: "restarting", Downloaded: info.AssetSize, Total: info.AssetSize, Percent: 100})

	pidStr := strconv.Itoa(os.Getpid())
	args := []string{FlagApplyUpdate, stagedExe, targetExe, pidStr}

	if canWriteDir(filepath.Dir(targetExe)) {
		cmd := exec.Command(stagedExe, args...)
		platform.SetHidden(cmd, true)
		if err := cmd.Start(); err != nil {
			return info, fmt.Errorf("ERR_UPDATE_RESTART_FAILED: failed to launch updater: %w", err)
		}
	} else {
		// Install folder (e.g. Program Files) requires elevation — run staged helper elevated, no setup wizard.
		if err := runElevated(stagedExe, args); err != nil {
			return info, fmt.Errorf("ERR_UPDATE_ADMIN_REQUIRED: elevation required to update %s: %w", filepath.Dir(targetExe), err)
		}
	}

	return info, nil
}

func downloadWithProgress(ctx context.Context, downloadURL, destPath, expectedSHA string, onProgress func(ProgressEvent)) error {
	reqCtx, cancel := context.WithTimeout(ctx, 15*time.Minute)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, "GET", downloadURL, nil)
	if err != nil {
		return fmt.Errorf("ERR_UPDATE_DOWNLOAD_FAILED: %w", err)
	}
	req.Header.Set("User-Agent", "LeviLaminaServerManager/"+CurrentVersion)
	req.Header.Set("Accept", "application/octet-stream")

	resp, err := (&http.Client{}).Do(req)
	if err != nil {
		return fmt.Errorf("ERR_UPDATE_DOWNLOAD_FAILED: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("ERR_UPDATE_DOWNLOAD_FAILED: server returned HTTP %d", resp.StatusCode)
	}

	out, err := os.OpenFile(destPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0755)
	if err != nil {
		return fmt.Errorf("ERR_UPDATE_WRITE_FAILED: %w", err)
	}

	hasher := sha256.New()
	total := resp.ContentLength
	var downloaded int64
	buf := make([]byte, 32*1024)
	lastEmit := time.Now().Add(-time.Second)

	for {
		n, rErr := resp.Body.Read(buf)
		if n > 0 {
			if _, wErr := out.Write(buf[:n]); wErr != nil {
				out.Close()
				return fmt.Errorf("ERR_UPDATE_WRITE_FAILED: %w", wErr)
			}
			hasher.Write(buf[:n])
			downloaded += int64(n)
			if time.Since(lastEmit) >= 120*time.Millisecond {
				pct := 0.0
				if total > 0 {
					pct = float64(downloaded) * 100.0 / float64(total)
					if pct > 99.5 {
						pct = 99.5
					}
				}
				onProgress(ProgressEvent{Phase: "downloading", Downloaded: downloaded, Total: total, Percent: pct})
				lastEmit = time.Now()
			}
		}
		if rErr == io.EOF {
			break
		}
		if rErr != nil {
			out.Close()
			return fmt.Errorf("ERR_UPDATE_DOWNLOAD_FAILED: %w", rErr)
		}
	}

	if err := out.Sync(); err != nil {
		out.Close()
		return fmt.Errorf("ERR_UPDATE_WRITE_FAILED: %w", err)
	}
	if err := out.Close(); err != nil {
		return fmt.Errorf("ERR_UPDATE_WRITE_FAILED: %w", err)
	}

	if expectedSHA != "" {
		got := hex.EncodeToString(hasher.Sum(nil))
		if !strings.EqualFold(got, strings.TrimSpace(expectedSHA)) {
			return fmt.Errorf("ERR_CHECKSUM_MISMATCH: update SHA-256 mismatch (expected %s, got %s)", expectedSHA, got)
		}
	}
	onProgress(ProgressEvent{Phase: "verifying", Downloaded: downloaded, Total: downloaded, Percent: 100})
	return nil
}

// HandleHelperInvocation runs before wails.Run() when the binary is launched
// with `--apply-update <stagedExe> <targetExe> <oldPID>`. Returns true if handled.
func HandleHelperInvocation(args []string) bool {
	if len(args) < 5 || args[1] != FlagApplyUpdate {
		return false
	}
	stagedExe := args[2]
	targetExe := args[3]
	oldPID, _ := strconv.Atoi(args[4])

	// Wait up to 30 seconds for the old app instance to release its exe file lock.
	if oldPID > 0 {
		waitForPIDExit(oldPID, 30*time.Second)
	}
	time.Sleep(350 * time.Millisecond)

	bakExe := targetExe + ".bak"
	_ = os.Remove(bakExe)

	// Retry replacement briefly in case antivirus or Windows still holds a handle.
	var copyErr error
	for attempt := 0; attempt < 20; attempt++ {
		if err := replaceFile(stagedExe, targetExe, bakExe); err == nil {
			copyErr = nil
			break
		} else {
			copyErr = err
			time.Sleep(250 * time.Millisecond)
		}
	}

	if copyErr != nil {
		// Restore backup if move succeeded partially
		if _, statErr := os.Stat(bakExe); statErr == nil {
			_ = os.Rename(bakExe, targetExe)
		}
		return true
	}

	// Launch the newly installed app immediately with zero setup wizard!
	cmd := exec.Command(targetExe, FlagPostUpdateRestart)
	_ = cmd.Start()
	return true
}

// CleanupLeftovers removes any `.bak` binary or staged update artifacts on startup.
func CleanupLeftovers(llsmDir string) {
	if exe, err := os.Executable(); err == nil {
		_ = os.Remove(exe + ".bak")
	}
	_ = os.RemoveAll(filepath.Join(llsmDir, "updates"))
}

func replaceFile(stagedExe, targetExe, bakExe string) error {
	if _, err := os.Stat(targetExe); err == nil {
		if err := os.Rename(targetExe, bakExe); err != nil {
			return err
		}
	}
	in, err := os.Open(stagedExe)
	if err != nil {
		return err
	}
	defer in.Close()

	out, err := os.OpenFile(targetExe, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	if err := out.Sync(); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}
