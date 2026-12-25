package server

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"levilamina-server-manager/backend/lip"
	"levilamina-server-manager/backend/platform"
	"levilamina-server-manager/backend/security"
)

var bdsVersionRegex = regexp.MustCompile(`bedrock-server-([0-9\.]+)\.zip`)

const mojangBDSLinksAPI = "https://net-secondary.web.minecraft-services.net/api/v1.0/download/links"

// resolveLatestBDSDownloadURL queries Mojang's official JSON download API instead of
// scraping minecraft.net HTML (which no longer embeds static download URLs).
func resolveLatestBDSDownloadURL(ctx context.Context) (url string, version string) {
	req, err := http.NewRequestWithContext(ctx, "GET", mojangBDSLinksAPI, nil)
	if err != nil {
		return "", ""
	}
	req.Header.Set("User-Agent", "LeviLaminaServerManager/1.4.0")
	client := &http.Client{Timeout: 12 * time.Second}
	resp, err := client.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		if resp != nil {
			resp.Body.Close()
		}
		return "", ""
	}
	defer resp.Body.Close()

	var payload struct {
		Result struct {
			Links []struct {
				DownloadType string `json:"downloadType"`
				DownloadURL  string `json:"downloadUrl"`
			} `json:"links"`
		} `json:"result"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 2*1024*1024)).Decode(&payload); err != nil {
		return "", ""
	}
	for _, l := range payload.Result.Links {
		if l.DownloadType == "serverBedrockWindows" && strings.HasPrefix(l.DownloadURL, "https://") {
			ver := ""
			if m := bdsVersionRegex.FindStringSubmatch(l.DownloadURL); len(m) > 1 {
				ver = m[1]
			}
			return l.DownloadURL, ver
		}
	}
	return "", ""
}

type SetupProgressCallback func(step int, totalSteps int, percent int, status string)

type ServerSetupEngine struct {
	lipClient *lip.LipClient
}

func NewServerSetupEngine(lipClient *lip.LipClient) *ServerSetupEngine {
	return &ServerSetupEngine{
		lipClient: lipClient,
	}
}

// GitHubRelease represents GitHub API release response
type GitHubRelease struct {
	TagName string        `json:"tag_name"`
	Assets  []GitHubAsset `json:"assets"`
}

type GitHubAsset struct {
	Name               string `json:"name"`
	BrowserDownloadURL string `json:"browser_download_url"`
	Size               int64  `json:"size"`
}

// CheckServerFiles verifies if bedrock_server_mod.exe or bedrock_server.exe exist
func (se *ServerSetupEngine) CheckServerFiles(serverPath string) (hasBDS bool, hasLeviLamina bool) {
	if _, err := os.Stat(filepath.Join(serverPath, "bedrock_server.exe")); err == nil {
		hasBDS = true
	}
	if _, err := os.Stat(filepath.Join(serverPath, "bedrock_server_mod.exe")); err == nil {
		hasLeviLamina = true
	}
	return
}

// AutomateServerSetup downloads BDS, installs LeviLamina, and installs LIP
func (se *ServerSetupEngine) AutomateServerSetup(ctx context.Context, serverPath string, progress SetupProgressCallback) error {
	if err := os.MkdirAll(serverPath, 0755); err != nil {
		return fmt.Errorf("failed to access server directory: %w", err)
	}

	totalSteps := 4

	// ---------------- Step 1: Ensure Latest LIP First so `lip setup` can match BDS + LeviLamina ----------------
	userHome, _ := os.UserHomeDir()
	cacheDir := filepath.Join(userHome, ".llsm", "cache")

	// Back up existing configuration files so setup never overwrites custom settings
	var origPropsData, origWhitelistData, origPermissionsData []byte
	if data, err := os.ReadFile(filepath.Join(serverPath, "server.properties")); err == nil && len(data) > 0 {
		origPropsData = data
	}
	if data, err := os.ReadFile(filepath.Join(serverPath, "whitelist.json")); err == nil && len(data) > 0 {
		origWhitelistData = data
	}
	if data, err := os.ReadFile(filepath.Join(serverPath, "permissions.json")); err == nil && len(data) > 0 {
		origPermissionsData = data
	}
	restoreConfigs := func() {
		if len(origPropsData) > 0 {
			_ = os.WriteFile(filepath.Join(serverPath, "server.properties"), origPropsData, 0644)
		}
		if len(origWhitelistData) > 0 {
			_ = os.WriteFile(filepath.Join(serverPath, "whitelist.json"), origWhitelistData, 0644)
		}
		if len(origPermissionsData) > 0 {
			_ = os.WriteFile(filepath.Join(serverPath, "permissions.json"), origPermissionsData, 0644)
		}
	}

	bdsExePath := filepath.Join(serverPath, "bedrock_server.exe")
	bdsAlreadyPresent := false
	if fi, err := os.Stat(bdsExePath); err == nil && fi.Size() > 10*1024*1024 {
		bdsAlreadyPresent = true
		progress(1, totalSteps, 25, "Bedrock Dedicated Server binary already present.")
	} else {
		progress(1, totalSteps, 10, "Preparing matched BDS + LeviLamina runtime...")
	}

	lipPath, lipErr := se.lipClient.EnsureLatestLip(ctx, serverPath, func(msg string) {
		progress(1, totalSteps, 15, msg)
	})
	if lipPath != "" {
		serverLip := filepath.Join(serverPath, lip.BinaryName())
		if !strings.EqualFold(filepath.Clean(lipPath), filepath.Clean(serverLip)) {
			if _, err := os.Stat(serverLip); os.IsNotExist(err) {
				_ = copyFile(lipPath, serverLip)
				_ = os.Chmod(serverLip, 0755)
			}
		}
	}

	// Fast, version-safe path: let LIP v0.50+ pick and install the newest BDS version
	// that matches LeviLamina (prevents mismatched BDS 1.21.60 + LeviLamina 26.60.x).
	if !bdsAlreadyPresent && lipErr == nil {
		progress(1, totalSteps, 22, "Installing matched Bedrock Server + LeviLamina via LIP...")
		setupCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
		res, sErr := se.lipClient.RunLipCommand(setupCtx, serverPath, "setup", "--loader", "levilamina", "--accept-eula", "-y")
		cancel()
		if sErr == nil && res != nil && res.Success {
			if fi, err := os.Stat(bdsExePath); err == nil && fi.Size() > 10*1024*1024 {
				bdsAlreadyPresent = true
				restoreConfigs()
				progress(2, totalSteps, 60, "Matched BDS and LeviLamina installed cleanly via LIP.")
			}
		}
	}

	var bdsData []byte

	if !bdsAlreadyPresent {
		dynamicURL, dynamicVer := resolveLatestBDSDownloadURL(ctx)
		versionedCache := filepath.Join(cacheDir, "bds-cache.zip")
		if dynamicVer != "" {
			versionedCache = filepath.Join(cacheDir, "bds-"+dynamicVer+".zip")
		}

		// Fast Path 1: Reuse local cache ONLY if it matches the resolved latest version.
		if dynamicVer != "" {
			if fi, err := os.Stat(versionedCache); err == nil && fi.Size() > 20*1024*1024 {
				if data, err := os.ReadFile(versionedCache); err == nil {
					if _, zErr := zip.NewReader(bytes.NewReader(data), int64(len(data))); zErr == nil {
						bdsData = data
						progress(1, totalSteps, 25, fmt.Sprintf("Loaded BDS v%s from local cache.", dynamicVer))
					}
				}
			}
		}

		// Fast Path 2: Download from Mojang's official JSON API URL first.
		if len(bdsData) == 0 {
			bdsUrls := make([]string, 0, 2)
			if dynamicURL != "" {
				bdsUrls = append(bdsUrls, dynamicURL)
			} else {
				bdsUrls = append(bdsUrls, "https://www.minecraft.net/bedrockdedicatedserver/bin-win/bedrock-server-1.21.60.10.zip")
			}

			client := &http.Client{Timeout: 90 * time.Second}
			for _, url := range bdsUrls {
				req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
				if err != nil {
					continue
				}
				req.Header.Set("User-Agent", "LeviLaminaServerManager/1.4.0")

				resp, err := client.Do(req)
				if err == nil && resp.StatusCode == http.StatusOK {
					data, readErr := io.ReadAll(resp.Body)
					resp.Body.Close()
					if readErr == nil && len(data) > 20*1024*1024 {
						if _, zErr := zip.NewReader(bytes.NewReader(data), int64(len(data))); zErr == nil {
							bdsData = data
							_ = os.MkdirAll(cacheDir, 0755)
							_ = os.WriteFile(versionedCache, data, 0644)
							break
						}
					}
				} else if resp != nil {
					resp.Body.Close()
				}
			}
		}
	}

	// ---------------- Step 2: Extract BDS into Server Directory ----------------
	if bdsAlreadyPresent {
		progress(2, totalSteps, 50, "Bedrock Dedicated Server runtime files verified.")
	} else if len(bdsData) > 0 {
		progress(2, totalSteps, 35, "Extracting Bedrock Dedicated Server files...")
		zr, err := zip.NewReader(bytes.NewReader(bdsData), int64(len(bdsData)))
		if err != nil {
			return fmt.Errorf("failed to read BDS archive: %w", err)
		}

		// Extract safely, allowing binaries (.exe, .dll) for the server itself
		if err := security.ExtractZipSafely(zr, serverPath, 2*1024*1024*1024, true); err != nil {
			return fmt.Errorf("failed to extract BDS files: %w", err)
		}
		restoreConfigs()
	} else {
		return fmt.Errorf("ERR_BDS_MISSING: could not download Bedrock Dedicated Server from network. Check your internet connection and retry")
	}

	// ---------------- Step 3: Download & Install LeviLamina Loader ----------------
	hasLL := false
	if _, err := os.Stat(filepath.Join(serverPath, "bedrock_server_mod.exe")); err == nil {
		hasLL = true
	}
	if !hasLL {
		if _, err := os.Stat(filepath.Join(serverPath, "tooth_lock.json")); err == nil {
			hasLL = true
		}
	}

	if hasLL {
		progress(3, totalSteps, 75, "LeviLamina mod loader already installed and verified.")
	} else {
		progress(3, totalSteps, 60, "Downloading LeviLamina mod loader from GitHub releases...")

		client := &http.Client{Timeout: 90 * time.Second}
		llAssetUrl, err := se.findLatestLeviLaminaAsset(ctx)
		if err == nil && llAssetUrl != "" {
			req, err := http.NewRequestWithContext(ctx, "GET", llAssetUrl, nil)
			if err == nil {
				req.Header.Set("User-Agent", "LeviLaminaServerManager/1.0")
				resp, err := client.Do(req)
				if err == nil && resp.StatusCode == http.StatusOK {
					llData, err := io.ReadAll(resp.Body)
					resp.Body.Close()
					if err == nil && len(llData) > 0 {
						progress(3, totalSteps, 75, "Extracting LeviLamina framework files...")
						zr, err := zip.NewReader(bytes.NewReader(llData), int64(len(llData)))
						if err != nil {
							return fmt.Errorf("ERR_LL_MISSING: invalid LeviLamina release archive: %w", err)
						}
						if err := security.ExtractZipSafely(zr, serverPath, 1024*1024*1024, true); err != nil {
							return fmt.Errorf("ERR_LL_MISSING: failed to extract LeviLamina archive: %w", err)
						}
					}
				} else if resp != nil {
					resp.Body.Close()
				}
			}
		}
	}

	// ---------------- Step 4: Verify LIP Package Manager (Mandatory) ----------------
	if lipErr != nil {
		progress(4, totalSteps, 85, "Ensuring latest LIP package manager is installed and up to date...")
		lipPath, lipErr = se.lipClient.EnsureLatestLip(ctx, serverPath, func(msg string) {
			progress(4, totalSteps, 87, msg)
		})
		if lipErr != nil {
			return fmt.Errorf("ERR_LIP_MISSING: failed to install or update mandatory LIP CLI: %w", lipErr)
		}
		if lipPath != "" {
			serverLip := filepath.Join(serverPath, lip.BinaryName())
			if !strings.EqualFold(filepath.Clean(lipPath), filepath.Clean(serverLip)) {
				if _, err := os.Stat(serverLip); os.IsNotExist(err) {
					_ = copyFile(lipPath, serverLip)
					_ = os.Chmod(serverLip, 0755)
				}
			}
		}
	}

	// On Linux, let LIP v0.41+/v0.50+ initialize `.lip/state.json`, Wine, and VC++ runtime
	// so `lip run` launches the Windows LeviLamina server seamlessly with zero manual setup.
	if !platform.IsWindows() {
		if _, err := os.Stat(filepath.Join(serverPath, ".lip", "state.json")); os.IsNotExist(err) {
			progress(4, totalSteps, 90, "Preparing managed Wine & LeviLamina runtime via LIP...")
			installCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
			_, _ = se.lipClient.RunLipCommand(installCtx, serverPath, "install", "--accept-eula", "github.com/LiteLDev/LeviLamina", "-y")
			cancel()
		}
	}

	// Final check: if neither bedrock_server_mod.exe nor tooth.json exists, install LeviLamina via LIP
	hasMod := false
	if _, err := os.Stat(filepath.Join(serverPath, "bedrock_server_mod.exe")); err == nil {
		hasMod = true
	}
	if !hasMod {
		if _, err := os.Stat(filepath.Join(serverPath, "tooth.json")); err == nil {
			hasMod = true
		}
	}
	if !hasMod {
		progress(4, totalSteps, 92, "Finalizing LeviLamina setup via LIP...")
		installCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		_, _ = se.lipClient.InstallPackage(installCtx, serverPath, "github.com/LiteLDev/LeviLamina")
		cancel()
	}

	// Ensure valid default transport & preserve user's existing worlds and allow-cheats choice
	if props, err := LoadProperties(serverPath); err == nil {
		lvl := strings.TrimSpace(props.Get("level-name", ""))
		if lvl == "" {
			targetWorld := "World"
			if entries, rErr := os.ReadDir(filepath.Join(serverPath, "worlds")); rErr == nil {
				for _, e := range entries {
					if e.IsDir() {
						targetWorld = e.Name()
						break
					}
				}
			}
			props.Set("level-name", targetWorld)
			worldDir := filepath.Join(serverPath, "worlds", targetWorld)
			_ = os.MkdirAll(worldDir, 0755)
			_ = os.WriteFile(filepath.Join(worldDir, "levelname.txt"), []byte(targetWorld), 0644)
		}
		if props.Get("transport", "") == "" || (strings.EqualFold(props.Get("transport", ""), "nethernet") && !serverUsesNativeNetherNet(serverPath)) {
			props.Set("transport", "raknet")
		}
		if props.Get("allow-cheats", "") == "" {
			props.Set("allow-cheats", "false")
		}
		_ = props.Save()
	}

	progress(4, totalSteps, 100, "Automated setup complete! Server is ready to start.")
	return nil
}

func (se *ServerSetupEngine) findLatestLeviLaminaAsset(ctx context.Context) (string, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", "https://api.github.com/repos/LiteLDev/LeviLamina/releases/latest", nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "LeviLaminaServerManager/1.0")

	client := &http.Client{Timeout: 15 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("HTTP error %d fetching GitHub releases", resp.StatusCode)
	}

	var rel GitHubRelease
	if err := json.NewDecoder(resp.Body).Decode(&rel); err != nil {
		return "", err
	}

	// Prefer server-release-windows-x64.zip over debug builds.
	var fallback string
	for _, a := range rel.Assets {
		name := strings.ToLower(a.Name)
		if strings.Contains(name, "server") && strings.Contains(name, "windows") && strings.HasSuffix(name, ".zip") {
			if strings.Contains(name, "release") {
				return a.BrowserDownloadURL, nil
			}
			if fallback == "" {
				fallback = a.BrowserDownloadURL
			}
		}
	}
	if fallback != "" {
		return fallback, nil
	}

	if len(rel.Assets) > 0 {
		return rel.Assets[0].BrowserDownloadURL, nil
	}

	return "", fmt.Errorf("no matching LeviLamina server asset found in release %s", rel.TagName)
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	if err := os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
		return err
	}

	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	defer out.Close()

	_, err = io.Copy(out, in)
	return err
}
