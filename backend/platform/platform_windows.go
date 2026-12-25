//go:build windows

package platform

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/windows"
)

const createNoWindow = 0x08000000

// IsWindows reports whether the running binary targets Windows.
func IsWindows() bool { return true }

// ConsoleEOL returns the line ending used when writing commands to BDS stdin.
func ConsoleEOL() string { return "\r\n" }

// SetHidden configures window visibility on Windows child processes.
func SetHidden(cmd *exec.Cmd, hide bool) {
	if hide {
		cmd.SysProcAttr = &syscall.SysProcAttr{
			HideWindow:    true,
			CreationFlags: createNoWindow,
		}
		return
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: false}
}

// SetHiddenPlain hides the child console window without extra creation flags.
func SetHiddenPlain(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
}

// SetProcessGroup configures a child server process for clean background execution.
func SetProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: createNoWindow,
	}
}

// KillProcessTree terminates only the owned process tree identified by cmd.
func KillProcessTree(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	killCmd := exec.Command("taskkill", "/F", "/T", "/PID", strconv.Itoa(cmd.Process.Pid))
	SetHidden(killCmd, true)
	_ = killCmd.Run()
	_ = cmd.Process.Kill()
}

// OpenFolder opens a directory in Windows Explorer.
func OpenFolder(dir string) error {
	return exec.Command("explorer.exe", dir).Start()
}

// IsElevated reports whether the current process holds Administrator privileges.
func IsElevated() bool {
	return windows.GetCurrentProcessToken().IsElevated()
}

// GetDiskFreeBytes returns available free bytes for the volume holding path.
func GetDiskFreeBytes(path string) (uint64, bool) {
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

// CheckVCRuntime verifies Microsoft Visual C++ 2015-2022 x64 runtime DLLs exist.
func CheckVCRuntime() bool {
	sysRoot := os.Getenv("SystemRoot")
	if sysRoot == "" {
		sysRoot = `C:\Windows`
	}
	_, err1 := os.Stat(filepath.Join(sysRoot, "System32", "vcruntime140.dll"))
	_, err2 := os.Stat(filepath.Join(sysRoot, "System32", "msvcp140.dll"))
	return err1 == nil && err2 == nil
}

// CheckLoopbackExempt checks whether Minecraft UWP is exempt from loopback isolation.
func CheckLoopbackExempt() bool {
	cmd := exec.Command("CheckNetIsolation.exe", "LoopbackExempt", "-s")
	SetHidden(cmd, true)
	out, err := cmd.Output()
	if err != nil {
		return false
	}
	lower := strings.ToLower(string(out))
	return strings.Contains(lower, "microsoft.minecraftuwp") || strings.Contains(lower, "s-1-15-2-1958404141")
}

// EnableLoopbackExemption adds Minecraft Bedrock UWP to Windows loopback exemptions.
func EnableLoopbackExemption() (string, error) {
	cmd := exec.Command("CheckNetIsolation.exe", "LoopbackExempt", "-a", "-n=Microsoft.MinecraftUWP_8wekyb3d8bbwe")
	SetHidden(cmd, true)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return string(out), fmt.Errorf("failed to enable loopback: %w (%s)", err, string(out))
	}
	return "Loopback exemption enabled successfully! Minecraft Bedrock on this PC can now connect to 127.0.0.1", nil
}

// InstallVCRedist downloads, verifies Authenticode signature, and silently installs VC++ x64.
func InstallVCRedist() error {
	const url = "https://aka.ms/vs/17/release/vc_redist.x64.exe"
	client := &http.Client{Timeout: 3 * time.Minute}
	resp, err := client.Get(url)
	if err != nil {
		return fmt.Errorf("ERR_NETWORK_DOWNLOAD: failed to download VC++ redistributable: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("ERR_NETWORK_HTTP: VC++ download returned HTTP %d", resp.StatusCode)
	}

	tempFile := filepath.Join(os.TempDir(), fmt.Sprintf("vc_redist_x64_%d.exe", time.Now().UnixNano()))
	defer os.Remove(tempFile)

	out, err := os.Create(tempFile)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, io.LimitReader(resp.Body, 100*1024*1024)); err != nil {
		out.Close()
		return err
	}
	if err := out.Sync(); err != nil {
		out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}

	psScript := fmt.Sprintf(`$s = Get-AuthenticodeSignature -LiteralPath '%s'; if ($s.Status -ne 'Valid' -or $s.SignerCertificate.Subject -notmatch 'Microsoft') { exit 1 }`, strings.ReplaceAll(tempFile, `'`, `''`))
	verifyCmd := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-Command", psScript)
	SetHidden(verifyCmd, true)
	if err := verifyCmd.Run(); err != nil {
		return fmt.Errorf("ERR_SIGNATURE_INVALID: downloaded VC++ installer failed Microsoft Authenticode signature check")
	}

	cmd := exec.Command(tempFile, "/install", "/quiet", "/norestart")
	SetHidden(cmd, true)
	return cmd.Run()
}

// ProtectedSystemPaths returns system and top-level user directories that must never be wiped.
func ProtectedSystemPaths() []string {
	home, _ := os.UserHomeDir()
	blocked := []string{
		strings.ToLower(os.Getenv("SystemRoot")),
		strings.ToLower(os.Getenv("ProgramFiles")),
		strings.ToLower(os.Getenv("ProgramFiles(x86)")),
		strings.ToLower(os.Getenv("USERPROFILE")),
		strings.ToLower(home),
		`c:\windows`,
		`c:\program files`,
		`c:\program files (x86)`,
		`c:\users`,
	}
	if home != "" {
		for _, sub := range []string{"desktop", "documents", "downloads", "pictures", "music", "videos"} {
			blocked = append(blocked, strings.ToLower(filepath.Join(home, sub)))
		}
	}
	return blocked
}

// AppCacheDirs returns base directories holding per-user application/WebView caches.
func AppCacheDirs() []string {
	return []string{os.Getenv("APPDATA"), os.Getenv("LOCALAPPDATA")}
}

// FindWine returns "" on Windows because Windows runs .exe binaries natively.
func FindWine() string { return "" }

// CommandForWindowsBinary prepares an exec.Cmd to run a Windows executable natively on Windows.
func CommandForWindowsBinary(exePath string, args ...string) (*exec.Cmd, error) {
	cmd := exec.Command(exePath, args...)
	SetHiddenPlain(cmd)
	return cmd, nil
}

// CommandForWindowsBinaryCtx prepares a context-bound exec.Cmd to run a Windows executable natively.
func CommandForWindowsBinaryCtx(ctx context.Context, exePath string, args ...string) (*exec.Cmd, error) {
	cmd := exec.CommandContext(ctx, exePath, args...)
	SetHiddenPlain(cmd)
	return cmd, nil
}

// IsProcessRunning reports whether an executable image name is currently active.
func IsProcessRunning(imageName string) bool {
	cmd := exec.Command("tasklist", "/FI", fmt.Sprintf("IMAGENAME eq %s", imageName), "/NH")
	SetHiddenPlain(cmd)
	out, err := cmd.Output()
	if err != nil {
		return false
	}
	return strings.Contains(strings.ToLower(string(out)), strings.ToLower(imageName))
}
