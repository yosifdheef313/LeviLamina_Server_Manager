// Package server manages server configuration files (server.properties),
// preflight network diagnostics, and world synchronization.
package server

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"levilamina-server-manager/backend/models"
	"levilamina-server-manager/backend/platform"
)

// PreflightEngine performs automated pre-launch diagnostics and auto-repair.
// It verifies VC++ runtimes, OneDrive folder conflicts, Windows UWP loopback exemptions,
// server.properties validity, and Windows Firewall inbound UDP rules.
type PreflightEngine struct{}

// NewPreflightEngine creates a new PreflightEngine instance.
func NewPreflightEngine() *PreflightEngine {
	return &PreflightEngine{}
}

// RunPreflight diagnoses and automatically resolves network, firewall, loopback,
// and configuration issues before the server process is launched.
func (pe *PreflightEngine) RunPreflight(serverPath string, addonSync func(string) error) (*models.JoinHealthReport, error) {
	isAdmin := isRunningAsAdmin()

	report := &models.JoinHealthReport{
		Success:           true,
		FixedIssues:       make([]string, 0),
		Warnings:          make([]string, 0),
		PortIPv4:          19132,
		PortIPv6:          19133,
		IsAdmin:           isAdmin,
		VCRedistInstalled: checkVCRedist(),
	}

	// ---------------- 0. Detect Active OS Network Profile ----------------
	netProf := DetectActiveNetworkProfile()
	report.NetworkProfile = netProf.Profile
	report.NetworkInterface = netProf.InterfaceAlias
	report.IPv4Connectivity = netProf.IPv4Connectivity
	report.IPv6Connectivity = netProf.IPv6Connectivity

	// ---------------- 1. Check Visual C++ Redistributable (or Wine on Linux) ----------------
	if !report.VCRedistInstalled {
		if platform.IsWindows() {
			report.Warnings = append(report.Warnings, "Microsoft Visual C++ 2015-2022 Redistributable (x64) was not found in System32. Bedrock Dedicated Server requires this runtime to launch. Download from https://aka.ms/vs/17/release/vc_redist.x64.exe if BDS fails to start.")
		} else {
			report.Warnings = append(report.Warnings, "Wine was not found on this Linux system. LeviLamina runs the Windows server under Wine (install 'wine' via your package manager, or run automated setup so LIP installs its managed Wine runtime).")
		}
	}

	// ---------------- 2. Check Server Folder Health & OneDrive Lock ----------------
	checkServerFolderHealth(serverPath, report)

	// ---------------- 3. Fix Windows UWP Loopback Exemption ----------------
	// This is the #1 reason why hosts/friends on Windows 10/11 cannot join local servers ("Unable to connect to world")
	pe.fixLoopbackExemption(report, isAdmin)

	// ---------------- 4. Inspect & Sanitize server.properties ----------------
	props, err := LoadProperties(serverPath)
	if err == nil {
		modified := false

		// Smart transport detection: keep nethernet on BDS 1.26.51+ (where it is native),
		// and default empty/legacy servers to raknet.
		currTransport := strings.ToLower(strings.TrimSpace(props.Get("transport", "")))
		if currTransport == "" || (currTransport == "nethernet" && !serverUsesNativeNetherNet(serverPath)) {
			props.Set("transport", "raknet")
			currTransport = "raknet"
			modified = true
			report.FixedIssues = append(report.FixedIssues, "Corrected server network transport protocol to 'raknet' for reliable external connections.")
		}
		report.ServerTransport = currTransport

		// Read and validate IPv4 port
		p4, p4Err := strconv.Atoi(props.Get("server-port", "19132"))
		if p4Err != nil || p4 <= 0 || p4 > 65535 {
			p4 = 19132
			props.Set("server-port", "19132")
			modified = true
			report.FixedIssues = append(report.FixedIssues, "Restored valid default IPv4 server-port (19132).")
		}
		report.PortIPv4 = p4

		// Read and validate IPv6 port (must be distinct from IPv4 port)
		p6Str := props.Get("server-portv6", "")
		p6, p6Err := strconv.Atoi(p6Str)
		if p6Str == "" || p6Err != nil || p6 <= 0 || p6 > 65535 || p6 == p4 {
			p6 = p4 + 1
			if p6 > 65535 {
				p6 = p4 - 1
			}
			props.Set("server-portv6", strconv.Itoa(p6))
			modified = true
			report.FixedIssues = append(report.FixedIssues, fmt.Sprintf("Configured distinct IPv6 port (%d) to prevent port binding collisions.", p6))
		}
		report.PortIPv6 = p6

		// Check Whitelist / Allowlist status and files (BDS 1.21 uses allow-list, older uses white-list)
		allowListActive := strings.EqualFold(props.Get("allow-list", "false"), "true") ||
			strings.EqualFold(props.Get("white-list", "false"), "true")

		if allowListActive {
			wlPath := filepath.Join(serverPath, "whitelist.json")
			alPath := filepath.Join(serverPath, "allowlist.json")
			if _, wlErr := os.Stat(wlPath); os.IsNotExist(wlErr) {
				_ = os.WriteFile(wlPath, []byte("[]"), 0644)
			}
			if _, alErr := os.Stat(alPath); os.IsNotExist(alErr) {
				_ = os.WriteFile(alPath, []byte("[]"), 0644)
			}
			report.Warnings = append(report.Warnings, "Player allow-list is ENABLED. Only players explicitly registered in allowlist.json or whitelist.json can connect.")
		}

		// Ensure permissions.json exists
		permPath := filepath.Join(serverPath, "permissions.json")
		if _, permErr := os.Stat(permPath); os.IsNotExist(permErr) {
			_ = os.WriteFile(permPath, []byte("[]"), 0644)
			report.FixedIssues = append(report.FixedIssues, "Created missing permissions.json file.")
		}

		// Validate max-players
		maxP, maxErr := strconv.Atoi(props.Get("max-players", "10"))
		if maxErr != nil || maxP <= 0 {
			props.Set("max-players", "10")
			modified = true
			report.FixedIssues = append(report.FixedIssues, "Restored valid default max-players count (10).")
		}

		// Clean server-name of newlines that break RakNet pong ping
		sName := props.Get("server-name", "Dedicated Server")
		cleanName := strings.ReplaceAll(strings.ReplaceAll(sName, "\r", ""), "\n", " ")
		cleanName = strings.TrimSpace(cleanName)
		if cleanName == "" {
			cleanName = "Dedicated Server"
		}
		if cleanName != sName {
			props.Set("server-name", cleanName)
			modified = true
			report.FixedIssues = append(report.FixedIssues, "Cleaned illegal newline characters from 'server-name'.")
		}

		if modified {
			_ = props.Save()
			report.PropertiesFixed = true
		} else {
			report.PropertiesFixed = true
		}
	} else {
		report.Warnings = append(report.Warnings, fmt.Sprintf("Could not parse server.properties: %v", err))
	}

	// ---------------- 5. Configure Windows Defender Firewall Rules ----------------
	pe.configureFirewallRules(serverPath, report.PortIPv4, report.PortIPv6, report, isAdmin)

	// ---------------- 6. Synchronize Resource/Behavior Packs (valid_known_packs.json) ----------------
	if addonSync != nil {
		if syncErr := addonSync(serverPath); syncErr == nil {
			report.PacksSynced = true
		} else {
			report.Warnings = append(report.Warnings, fmt.Sprintf("Failed to sync pack registry: %v", syncErr))
		}
	}

	// ---------------- 7. Test Port Availability & Clean Lingering Instances ----------------
	pe.verifyPortsAndCleanZombies(report.PortIPv4, report)

	// ---------------- 8. Detect Local LAN IP & Join Guidance ----------------
	lanIP := getPreferredLanIP()
	if lanIP != "" {
		report.LanIP = lanIP
		report.FixedIssues = append(report.FixedIssues, fmt.Sprintf("Detected local LAN address: %s. Other players on your local Wi-Fi or LAN can connect using this IP on port %d.", lanIP, report.PortIPv4))
	}

	return report, nil
}

func isRunningAsAdmin() bool {
	return platform.IsElevated()
}

func checkVCRedist() bool {
	return platform.CheckVCRuntime()
}

func checkServerFolderHealth(serverPath string, report *models.JoinHealthReport) {
	lowerPath := strings.ToLower(serverPath)
	if strings.Contains(lowerPath, "onedrive") {
		report.Warnings = append(report.Warnings, "Server folder is located inside Microsoft OneDrive. Background cloud sync locks Minecraft LevelDB database files, causing crashes and world corruption. Move the server folder to a local directory (e.g. C:\\MinecraftServers).")
	}

	probeFile := filepath.Join(serverPath, fmt.Sprintf(".llsm_probe_%d.tmp", time.Now().UnixNano()))
	if err := os.WriteFile(probeFile, []byte("ok"), 0644); err != nil {
		report.Warnings = append(report.Warnings, fmt.Sprintf("Write access to server folder is restricted (%v). Server files may fail to save properly.", err))
	} else {
		_ = os.Remove(probeFile)
	}

	bdsExe := filepath.Join(serverPath, "bedrock_server.exe")
	if info, err := os.Stat(bdsExe); err == nil {
		if info.Size() < 100*1024 {
			report.Warnings = append(report.Warnings, "bedrock_server.exe appears corrupted or incomplete (file size is less than 100KB). Please reinstall BDS core files.")
		}
	}
}

func getPreferredLanIP() string {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return ""
	}
	for _, a := range addrs {
		if ipnet, ok := a.(*net.IPNet); ok && !ipnet.IP.IsLoopback() {
			if ip4 := ipnet.IP.To4(); ip4 != nil {
				if ip4[0] == 192 && ip4[1] == 168 {
					return ip4.String()
				}
				if ip4[0] == 10 {
					return ip4.String()
				}
				if ip4[0] == 172 && ip4[1] >= 16 && ip4[1] <= 31 {
					return ip4.String()
				}
			}
		}
	}
	for _, a := range addrs {
		if ipnet, ok := a.(*net.IPNet); ok && !ipnet.IP.IsLoopback() {
			if ip4 := ipnet.IP.To4(); ip4 != nil {
				return ip4.String()
			}
		}
	}
	return ""
}

func serverUsesNativeNetherNet(serverPath string) bool {
	// Detect BDS 1.26.51+ via .lip/state.json or LeviLamina manifest version when present.
	statePath := filepath.Join(serverPath, ".lip", "state.json")
	if data, err := os.ReadFile(statePath); err == nil {
		lower := strings.ToLower(string(data))
		if strings.Contains(lower, "1.26.5") || strings.Contains(lower, "1.26.6") || strings.Contains(lower, "1.26.7") || strings.Contains(lower, "26.6") || strings.Contains(lower, "26.7") {
			return true
		}
	}
	return false
}

func (pe *PreflightEngine) verifyPortsAndCleanZombies(targetPort int, report *models.JoinHealthReport) {
	testConn, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.ParseIP("0.0.0.0"), Port: targetPort})
	if err != nil {
		// Never kill unrelated bedrock_server.exe processes globally; report clearly instead.
		report.PortsAvailable = false
		report.Warnings = append(report.Warnings, fmt.Sprintf("ERR_PORT_IN_USE: UDP port %d is currently in use by another process. Stop the conflicting server or change server-port in Configuration.", targetPort))
	} else {
		testConn.Close()
		report.PortsAvailable = true
	}
}
