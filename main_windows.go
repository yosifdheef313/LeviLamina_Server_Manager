//go:build windows

package main

import (
	"unsafe"

	"github.com/wailsapp/wails/v2/pkg/options/linux"
	"github.com/wailsapp/wails/v2/pkg/options/windows"
	syswindows "golang.org/x/sys/windows"
)

var (
	user32              = syswindows.NewLazySystemDLL("user32.dll")
	procSetForeground   = user32.NewProc("SetForegroundWindow")
	procShowWindowAsync = user32.NewProc("ShowWindowAsync")
	procFindWindowW     = user32.NewProc("FindWindowW")
)

const swRestore = 9

func showNativeError(title, msg string) {
	titlePtr, _ := syswindows.UTF16PtrFromString(title)
	msgPtr, _ := syswindows.UTF16PtrFromString(msg)
	syswindows.MessageBox(0, msgPtr, titlePtr, syswindows.MB_OK|syswindows.MB_ICONERROR)
}

// forceWindowToFront uses Win32 to reliably restore and foreground the existing
// window, bypassing Windows focus-steal prevention heuristics.
func forceWindowToFront() {
	titlePtr, _ := syswindows.UTF16PtrFromString("LeviLamina Server Manager")
	hwnd, _, _ := procFindWindowW.Call(uintptr(unsafe.Pointer(nil)), uintptr(unsafe.Pointer(titlePtr)))
	if hwnd != 0 {
		procShowWindowAsync.Call(hwnd, swRestore)
		procSetForeground.Call(hwnd)
	}
}

func platformWindowsOptions() *windows.Options {
	return &windows.Options{
		WebviewIsTransparent:              false,
		WindowIsTranslucent:               false,
		BackdropType:                      windows.Mica,
		DisableFramelessWindowDecorations: false,
		ResizeDebounceMS:                  10,
	}
}

func platformLinuxOptions() *linux.Options {
	return nil
}

func runtimeHintMessage() string {
	return "If Microsoft Edge WebView2 is not installed on this machine, please install the Microsoft Edge WebView2 Runtime."
}
