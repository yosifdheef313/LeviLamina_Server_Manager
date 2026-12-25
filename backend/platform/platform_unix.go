//go:build !windows

package platform

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
)

// IsWindows reports whether the running binary targets Windows.
func IsWindows() bool { return false }

// ConsoleEOL returns the line ending used when writing commands to BDS stdin.
func ConsoleEOL() string { return "\n" }

// SetHidden is a no-op on Unix (GUI processes do not spawn console windows).
func SetHidden(_ *exec.Cmd, _ bool) {}

// SetHiddenPlain is a no-op on Unix.
func SetHiddenPlain(_ *exec.Cmd) {}

// SetProcessGroup places the child into its own process group so stopping or
// crashing can cleanly terminate the entire subtree (including Wine helpers).
func SetProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

// KillProcessTree terminates only the owned process group identified by cmd.
func KillProcessTree(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	_ = cmd.Process.Kill()
}

// OpenFolder opens a directory using the desktop's default file manager.
func OpenFolder(dir string) error {
	return exec.Command("xdg-open", dir).Start()
}

// IsElevated reports whether the current process runs as root.
func IsElevated() bool {
	return os.Geteuid() == 0
}

// GetDiskFreeBytes returns available free bytes for the filesystem holding path.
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
	var stat syscall.Statfs_t
	if err := syscall.Statfs(dir, &stat); err != nil {
		return 0, false
	}
	return stat.Bavail * uint64(stat.Bsize), true
}

// CheckVCRuntime reports whether a Wine runtime is available on Linux to run
// Windows BDS/LeviLamina binaries (lip v0.41+ installs Wine + VC++ automatically).
func CheckVCRuntime() bool {
	return FindWine() != ""
}

// CheckLoopbackExempt is not applicable on Linux (no UWP loopback isolation).
func CheckLoopbackExempt() bool { return true }

// EnableLoopbackExemption is a no-op on Linux because Linux does not enforce UWP loopback isolation.
func EnableLoopbackExemption() (string, error) {
	return "Loopback exemption is not required on Linux.", nil
}

// InstallVCRedist guides Linux users to Wine / LIP's managed runtime.
func InstallVCRedist() error {
	if FindWine() != "" {
		return nil
	}
	return fmt.Errorf("ERR_WINE_MISSING: Wine is required on Linux to run Windows LeviLamina servers and Marketplace tools. Install Wine via your package manager (e.g. 'sudo apt install wine') or run automated server setup so LIP installs its managed Wine runtime")
}

// ProtectedSystemPaths returns system and top-level user directories that must never be wiped.
func ProtectedSystemPaths() []string {
	home, _ := os.UserHomeDir()
	blocked := []string{
		"/", "/bin", "/boot", "/dev", "/etc", "/home", "/lib", "/lib64",
		"/media", "/mnt", "/opt", "/proc", "/root", "/run", "/sbin",
		"/srv", "/sys", "/tmp", "/usr", "/var",
	}
	if home != "" {
		blocked = append(blocked, strings.ToLower(filepath.Clean(home)))
		for _, sub := range []string{"desktop", "documents", "downloads", "pictures", "music", "videos"} {
			blocked = append(blocked, strings.ToLower(filepath.Join(home, sub)))
		}
	}
	return blocked
}

// AppCacheDirs returns base XDG directories holding per-user application/WebKit caches.
func AppCacheDirs() []string {
	home, _ := os.UserHomeDir()
	dirs := []string{os.Getenv("XDG_CONFIG_HOME"), os.Getenv("XDG_CACHE_HOME"), os.Getenv("XDG_DATA_HOME")}
	if home != "" {
		dirs = append(dirs,
			filepath.Join(home, ".config"),
			filepath.Join(home, ".cache"),
			filepath.Join(home, ".local", "share"),
		)
	}
	return dirs
}

func isExecutableFile(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && !fi.IsDir() && fi.Mode()&0111 != 0
}

// FindWine discovers a usable Wine binary from WINE_BINARY, PATH, or lip's managed runtime dirs.
func FindWine() string {
	if env := strings.TrimSpace(os.Getenv("WINE_BINARY")); env != "" && isExecutableFile(env) {
		return env
	}
	for _, name := range []string{"wine", "wine64"} {
		if p, err := exec.LookPath(name); err == nil && isExecutableFile(p) {
			return p
		}
	}
	home, _ := os.UserHomeDir()
	if home == "" {
		return ""
	}
	roots := []string{
		filepath.Join(home, ".llsm", "wine"),
		filepath.Join(home, ".llsm", "tools"),
		filepath.Join(home, ".local", "share", "lip"),
		filepath.Join(home, ".cache", "lip"),
		filepath.Join(home, ".lip"),
	}
	for _, root := range roots {
		if _, err := os.Stat(root); err != nil {
			continue
		}
		var found string
		_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || found != "" {
				return nil
			}
			rel, _ := filepath.Rel(root, p)
			if strings.Count(rel, string(filepath.Separator)) > 5 {
				return filepath.SkipDir
			}
			base := d.Name()
			if (base == "wine" || base == "wine64") && filepath.Base(filepath.Dir(p)) == "bin" && isExecutableFile(p) {
				found = p
				return fs.SkipAll
			}
			return nil
		})
		if found != "" {
			return found
		}
	}
	return ""
}

func wineEnv() []string {
	env := os.Environ()
	hasPrefix := false
	hasDebug := false
	hasOverride := false
	for _, kv := range env {
		if strings.HasPrefix(kv, "WINEPREFIX=") {
			hasPrefix = true
		} else if strings.HasPrefix(kv, "WINEDEBUG=") {
			hasDebug = true
		} else if strings.HasPrefix(kv, "WINEDLLOVERRIDES=") {
			hasOverride = true
		}
	}
	if !hasPrefix {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			prefix := filepath.Join(home, ".llsm", "wineprefix")
			_ = os.MkdirAll(prefix, 0755)
			env = append(env, "WINEPREFIX="+prefix)
		}
	}
	if !hasDebug {
		env = append(env, "WINEDEBUG=-all")
	}
	if !hasOverride {
		env = append(env, "WINEDLLOVERRIDES=mscoree,mshtml=")
	}
	return env
}

// CommandForWindowsBinary wraps a Windows .exe invocation in Wine on Linux.
func CommandForWindowsBinary(exePath string, args ...string) (*exec.Cmd, error) {
	wine := FindWine()
	if wine == "" {
		return nil, fmt.Errorf("ERR_WINE_MISSING: Wine is required on Linux to run %s. Install Wine (e.g. 'sudo apt install wine') or run server setup so LIP installs its managed Wine runtime", filepath.Base(exePath))
	}
	allArgs := make([]string, 0, len(args)+1)
	allArgs = append(allArgs, exePath)
	allArgs = append(allArgs, args...)
	cmd := exec.Command(wine, allArgs...)
	cmd.Env = wineEnv()
	return cmd, nil
}

// CommandForWindowsBinaryCtx wraps a context-bound Windows .exe invocation in Wine on Linux.
func CommandForWindowsBinaryCtx(ctx context.Context, exePath string, args ...string) (*exec.Cmd, error) {
	wine := FindWine()
	if wine == "" {
		return nil, fmt.Errorf("ERR_WINE_MISSING: Wine is required on Linux to run %s. Install Wine (e.g. 'sudo apt install wine') or run server setup so LIP installs its managed Wine runtime", filepath.Base(exePath))
	}
	allArgs := make([]string, 0, len(args)+1)
	allArgs = append(allArgs, exePath)
	allArgs = append(allArgs, args...)
	cmd := exec.CommandContext(ctx, wine, allArgs...)
	cmd.Env = wineEnv()
	return cmd, nil
}

// IsProcessRunning reports whether a process matching imageName is active on Linux.
func IsProcessRunning(imageName string) bool {
	cmd := exec.Command("pgrep", "-fi", imageName)
	return cmd.Run() == nil
}
