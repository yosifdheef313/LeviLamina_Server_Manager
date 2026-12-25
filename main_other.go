//go:build !windows

package main

import (
	"fmt"
	"os"
	"os/exec"

	"github.com/wailsapp/wails/v2/pkg/options/linux"
	"github.com/wailsapp/wails/v2/pkg/options/windows"
)

func showNativeError(title, msg string) {
	fmt.Fprintf(os.Stderr, "%s: %s\n", title, msg)
	if p, err := exec.LookPath("zenity"); err == nil {
		_ = exec.Command(p, "--error", "--title="+title, "--text="+msg).Run()
		return
	}
	if p, err := exec.LookPath("kdialog"); err == nil {
		_ = exec.Command(p, "--title", title, "--error", msg).Run()
	}
}

func forceWindowToFront() {}

func platformWindowsOptions() *windows.Options {
	return nil
}

func platformLinuxOptions() *linux.Options {
	return &linux.Options{
		WindowIsTranslucent: false,
		WebviewGpuPolicy:    linux.WebviewGpuPolicyOnDemand,
	}
}

func runtimeHintMessage() string {
	return "Please ensure GTK3 and WebKit2GTK (libwebkit2gtk-4.1-0) are installed on this system."
}
