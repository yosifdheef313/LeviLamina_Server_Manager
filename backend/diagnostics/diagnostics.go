// Package diagnostics provides structured ERR_* error checks and one-click
// auto-fixes modeled after LiteLDev/LeviLauncher's internal/diagnose package.
package diagnostics

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unicode"

	"golang.org/x/sys/windows"

	"levilamina-server-manager/backend/lip"
	"levilamina-server-manager/backend/models"
	"levilamina-server-manager/backend/server"
)

const (
	diskFailBytes = 3 << 30  // 3 GiB (matches LeviLauncher thresholds)
	diskWarnBytes = 10 << 30 // 10 GiB
)

type Engine struct {
	lipClient *lip.LipClient
}

func NewEngine(lipClient *lip.LipClient) *Engine {
	return &Engine{lipClient: lipClient}
}

func isElevated() bool {
	return windows.GetCurrentProcessToken().IsElevated()
}

func hasNonASCII(s string) bool {
	for _, r := range s {
		if r > unicode.MaxASCII {
			return true
		}
	}
	return false
}

func getDiskFreeBytes(path string) (uint64, bool) {
	if path == "" {
		return 0, false
	}
	dir := filepath.Clean(path)
	for {
		if _, err := os.Stat(dir); err == nil {
			break
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return 0, false
		}
		dir = parent
	}
	p, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return 0, false
	}
	var freeAvail, totalBytes, totalFree uint64
	if err := windows.GetDiskFreeSpaceEx(p, &freeAvail, &totalBytes, &totalFree); err != nil {
		return 0, false
	}
	return freeAvail, true
}

func checkVCRuntime() bool {
	sysRoot := os.Getenv("SystemRoot")
	if sysRoot == "" {
		sysRoot = `C:\Windows`
	}
	_, err1 := os.Stat(filepath.Join(sysRoot, "System32", "vcruntime140.dll"))
	_, err2 := os.Stat(filepath.Join(sysRoot, "System32", "msvcp140.dll"))
	return err1 == nil && err2 == nil
}

func checkLoopbackExempt() bool {
	cmd := exec.Command("CheckNetIsolation.exe", "LoopbackExempt", "-s")
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
	out, err := cmd.Output()
	if err != nil {
		return false
	}
	lower := strings.ToLower(string(out))
	return strings.Contains(lower, "microsoft.minecraftuwp") || strings.Contains(lower, "s-1-15-2-1958404141")
}

func probeEndpoint(ctx context.Context, rawURL string) (int, error) {
	pctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(pctx, http.MethodHead, rawURL, nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("User-Agent", "LeviLaminaServerManager/1.2.1")
	client := &http.Client{Timeout: 4 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	return resp.StatusCode, nil
}

// Run executes all structured environment & server health checks.
func (e *Engine) Run(ctx context.Context, serverID, serverPath string) *models.DiagnosticReport {
	report := &models.DiagnosticReport{
		CheckedAt: time.Now().Format(time.RFC3339),
		ServerID:  serverID,
		IsAdmin:   isElevated(),
		Checks:    make([]models.DiagnosticCheck, 0, 12),
	}

	add := func(c models.DiagnosticCheck) {
		if c.Status == "fail" {
			report.FailCount++
		} else if c.Status == "warn" {
			report.WarnCount++
		}
		report.Checks = append(report.Checks, c)
	}

	// 1. VC++ Runtime
	if checkVCRuntime() {
		add(models.DiagnosticCheck{
			Code: "ERR_VCRUNTIME_MISSING", Category: "runtime",
			Title: "Visual C++ 2015-2022 Runtime (x64)", Status: "ok",
			Message: "Installed (vcruntime140.dll & msvcp140.dll found).",
		})
	} else {
		add(models.DiagnosticCheck{
			Code: "ERR_VCRUNTIME_MISSING", Category: "runtime",
			Title: "Visual C++ 2015-2022 Runtime (x64)", Status: "fail",
			Message:     "Missing required Microsoft Visual C++ x64 runtime. BDS and LeviLamina cannot launch without it.",
			AutoFixable: true, FixLabel: "Install VC++ Runtime",
		})
	}

	// 2. LIP Package Manager (mandatory & auto-updated)
	if e.lipClient != nil {
		lipPath, found := e.lipClient.FindLipPath(serverPath)
		if !found {
			add(models.DiagnosticCheck{
				Code: "ERR_LIP_MISSING", Category: "tooling",
				Title: "LIP Package Manager", Status: "fail",
				Message:     "LIP CLI is missing. It is required for LeviLamina and Bedrinth mod installs.",
				AutoFixable: true, FixLabel: "Install Latest LIP",
			})
		} else {
			curVer, _ := e.lipClient.GetVersion(serverPath)
			latestVer, lErr := e.lipClient.GetLatestVersion(ctx)
			if lErr == nil && curVer != "" && lip.CompareVersions(curVer, latestVer) < 0 {
				add(models.DiagnosticCheck{
					Code: "ERR_LIP_OUTDATED", Category: "tooling",
					Title: "LIP Package Manager", Status: "warn",
					Message:     fmt.Sprintf("Installed v%s is older than latest v%s.", curVer, latestVer),
					Detail:      lipPath,
					AutoFixable: true, FixLabel: "Update LIP Now",
					Params: map[string]string{"current": curVer, "latest": latestVer},
				})
			} else {
				add(models.DiagnosticCheck{
					Code: "ERR_LIP_MISSING", Category: "tooling",
					Title: "LIP Package Manager", Status: "ok",
					Message: fmt.Sprintf("Ready (v%s).", curVer),
					Detail:  lipPath,
				})
			}
		}
	}

	// 3. Server path & binary checks
	if serverPath != "" {
		if hasNonASCII(serverPath) {
			add(models.DiagnosticCheck{
				Code: "ERR_NON_ASCII_PATH", Category: "storage",
				Title: "Server Path Encoding", Status: "warn",
				Message: "Server path contains non-ASCII characters. Some BDS/LeviLamina mods fail to load from non-ASCII paths.",
				Detail:  serverPath,
			})
		}
		if strings.Contains(strings.ToLower(serverPath), "onedrive") {
			add(models.DiagnosticCheck{
				Code: "ERR_ONEDRIVE_PATH", Category: "storage",
				Title: "Cloud Sync Conflict (OneDrive)", Status: "warn",
				Message: "Server folder is inside OneDrive. Cloud sync can lock LevelDB files and corrupt worlds.",
				Detail:  serverPath,
			})
		}

		// Write access probe
		probe := filepath.Join(serverPath, fmt.Sprintf(".llsm_diag_%d.tmp", time.Now().UnixNano()))
		if err := os.WriteFile(probe, []byte("ok"), 0644); err != nil {
			add(models.DiagnosticCheck{
				Code: "ERR_PERMISSION_DENIED", Category: "storage",
				Title: "Server Folder Write Access", Status: "fail",
				Message: "Cannot write to server folder. Check permissions or move out of Program Files.",
				Detail:  err.Error(),
			})
		} else {
			_ = os.Remove(probe)
			add(models.DiagnosticCheck{
				Code: "ERR_PERMISSION_DENIED", Category: "storage",
				Title: "Server Folder Write Access", Status: "ok",
				Message: "Server directory is writable.",
			})
		}

		// Disk free space
		if free, ok := getDiskFreeBytes(serverPath); ok {
			gb := float64(free) / (1024 * 1024 * 1024)
			if free < diskFailBytes {
				add(models.DiagnosticCheck{
					Code: "ERR_DISK_LOW", Category: "storage",
					Title: "Disk Space", Status: "fail",
					Message: fmt.Sprintf("Critically low disk space (%.1f GB free). At least 3 GB is required.", gb),
				})
			} else if free < diskWarnBytes {
				add(models.DiagnosticCheck{
					Code: "ERR_DISK_LOW", Category: "storage",
					Title: "Disk Space", Status: "warn",
					Message: fmt.Sprintf("Low disk space (%.1f GB free). Recommended: 10+ GB.", gb),
				})
			} else {
				add(models.DiagnosticCheck{
					Code: "ERR_DISK_LOW", Category: "storage",
					Title: "Disk Space", Status: "ok",
					Message: fmt.Sprintf("%.1f GB free.", gb),
				})
			}
		}

		// BDS & LeviLamina binaries
		_, bdsErr := os.Stat(filepath.Join(serverPath, "bedrock_server.exe"))
		_, modErr := os.Stat(filepath.Join(serverPath, "bedrock_server_mod.exe"))
		if bdsErr != nil && modErr != nil {
			add(models.DiagnosticCheck{
				Code: "ERR_BDS_MISSING", Category: "server",
				Title: "Bedrock Dedicated Server Core", Status: "fail",
				Message:     "bedrock_server.exe was not found in this server folder.",
				AutoFixable: true, FixLabel: "Download & Setup BDS",
			})
		} else {
			add(models.DiagnosticCheck{
				Code: "ERR_BDS_MISSING", Category: "server",
				Title: "Bedrock Dedicated Server Core", Status: "ok",
				Message: "Server executable present.",
			})
		}
		if modErr != nil {
			add(models.DiagnosticCheck{
				Code: "ERR_LL_MISSING", Category: "server",
				Title: "LeviLamina Loader", Status: "warn",
				Message:     "bedrock_server_mod.exe not found (vanilla BDS mode).",
				AutoFixable: true, FixLabel: "Install LeviLamina",
			})
		} else {
			add(models.DiagnosticCheck{
				Code: "ERR_LL_MISSING", Category: "server",
				Title: "LeviLamina Loader", Status: "ok",
				Message: "LeviLamina modloader present.",
			})
		}

		// Server properties + port check
		port := 19132
		if props, err := server.LoadProperties(serverPath); err == nil {
			port = props.GetInt("server-port", 19132)
			port6 := props.GetInt("server-portv6", port+1)
			transport := props.Get("transport", "")
			if transport == "" || strings.EqualFold(transport, "nethernet") || port == port6 || port <= 0 || port > 65535 {
				add(models.DiagnosticCheck{
					Code: "ERR_PROPS_INVALID", Category: "server",
					Title: "server.properties Network Settings", Status: "warn",
					Message:     "Transport or IPv4/IPv6 port settings should be corrected (raknet + distinct ports).",
					AutoFixable: true, FixLabel: "Fix Properties",
				})
			}
		}
		if conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4zero, Port: port}); err != nil {
			add(models.DiagnosticCheck{
				Code: "ERR_PORT_IN_USE", Category: "network",
				Title: fmt.Sprintf("UDP Port %d", port), Status: "warn",
				Message: fmt.Sprintf("UDP port %d is currently bound (possibly by your running server or another app).", port),
				Detail:  err.Error(),
			})
		} else {
			conn.Close()
			add(models.DiagnosticCheck{
				Code: "ERR_PORT_IN_USE", Category: "network",
				Title: fmt.Sprintf("UDP Port %d", port), Status: "ok",
				Message: fmt.Sprintf("UDP port %d is available.", port),
			})
		}
	}

	// 4. Windows UWP loopback exemption
	if checkLoopbackExempt() {
		add(models.DiagnosticCheck{
			Code: "ERR_LOOPBACK_MISSING", Category: "network",
			Title: "Minecraft Localhost Loopback Exemption", Status: "ok",
			Message: "Minecraft UWP loopback exemption is registered.",
		})
	} else {
		add(models.DiagnosticCheck{
			Code: "ERR_LOOPBACK_MISSING", Category: "network",
			Title: "Minecraft Localhost Loopback Exemption", Status: "warn",
			Message:     "Loopback exemption not detected; joining 127.0.0.1 from this PC may fail.",
			AutoFixable: true, FixLabel: "Enable Loopback",
		})
	}

	// 5. Upstream connectivity probes (GitHub + LeviMC v5 mod index)
	if status, err := probeEndpoint(ctx, "https://levimc.org/api/v5/mods/index.json"); err != nil || status >= 400 {
		detail := ""
		if err != nil {
			detail = err.Error()
		} else {
			detail = fmt.Sprintf("HTTP %d", status)
		}
		add(models.DiagnosticCheck{
			Code: "ERR_PKG_INDEX_UNAVAILABLE", Category: "network",
			Title: "Bedrinth Mod Index (levimc.org)", Status: "warn",
			Message: "Unable to reach https://levimc.org/api/v5/mods/index.json.",
			Detail:  detail,
		})
	} else {
		add(models.DiagnosticCheck{
			Code: "ERR_PKG_INDEX_UNAVAILABLE", Category: "network",
			Title: "Bedrinth Mod Index (levimc.org)", Status: "ok",
			Message: "Reachable.",
		})
	}

	if status, err := probeEndpoint(ctx, "https://api.github.com/"); err != nil || status >= 500 {
		detail := ""
		if err != nil {
			detail = err.Error()
		} else {
			detail = fmt.Sprintf("HTTP %d", status)
		}
		add(models.DiagnosticCheck{
			Code: "ERR_NETWORK_GITHUB", Category: "network",
			Title: "GitHub API", Status: "warn",
			Message: "GitHub API is unreachable or slow; lip/loader/app updates may fail.",
			Detail:  detail,
		})
	} else {
		add(models.DiagnosticCheck{
			Code: "ERR_NETWORK_GITHUB", Category: "network",
			Title: "GitHub API", Status: "ok",
			Message: "Reachable.",
		})
	}

	return report
}
