//go:build !windows

package selfupdate

import (
	"fmt"
	"os/exec"
	"strings"
	"syscall"
	"time"
)

const (
	// ExeAssetName is the standalone Linux release binary updated in place.
	ExeAssetName = "LeviLaminaServerManager-linux-amd64"
)

func matchStandaloneAsset(name string) bool {
	lower := strings.ToLower(name)
	if strings.EqualFold(name, ExeAssetName) {
		return true
	}
	return strings.Contains(lower, "linux") &&
		(strings.Contains(lower, "amd64") || strings.Contains(lower, "x86_64")) &&
		!strings.HasSuffix(lower, ".tar.gz") &&
		!strings.HasSuffix(lower, ".zip") &&
		!strings.HasSuffix(lower, ".exe")
}

func stagedFilename(version string) string {
	return fmt.Sprintf("LeviLaminaServerManager-linux-amd64-v%s", version)
}

func waitForPIDExit(pid int, timeout time.Duration) {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		err := syscall.Kill(pid, 0)
		if err != nil {
			return
		}
		time.Sleep(150 * time.Millisecond)
	}
}

func runElevated(exePath string, args []string) error {
	pkexec, err := exec.LookPath("pkexec")
	if err != nil {
		return fmt.Errorf("pkexec not found: %w", err)
	}
	allArgs := append([]string{exePath}, args...)
	return exec.Command(pkexec, allArgs...).Start()
}
