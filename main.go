package main

import (
	"context"
	"embed"
	"fmt"
	"os"

	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"

	"levilamina-server-manager/backend"
	"levilamina-server-manager/backend/selfupdate"
)

//go:embed all:frontend/dist
var assets embed.FS

func main() {
	// Handle headless self-update replacement before creating any GUI or taking the single-instance lock.
	if selfupdate.HandleHelperInvocation(os.Args) {
		os.Exit(0)
	}

	app, err := backend.NewApp()
	if err != nil {
		showNativeError("LeviLamina Server Manager - Startup Error",
			fmt.Sprintf("Failed to initialize application database and subsystems:\n\n%v\n\nPlease ensure your user profile directory (~/.llsm) is writable.", err))
		return
	}

	err = wails.Run(&options.App{
		Title:     "LeviLamina Server Manager",
		Width:     1320,
		Height:    860,
		MinWidth:  880,
		MinHeight: 560,
		Frameless: true,
		AssetServer: &assetserver.Options{
			Assets: assets,
		},
		BackgroundColour: &options.RGBA{R: 243, G: 245, B: 248, A: 255},
		OnStartup:        app.Startup,
		OnShutdown: func(ctx context.Context) {
			app.Shutdown(ctx)
		},
		OnBeforeClose: func(ctx context.Context) bool {
			// Allow graceful shutdown to finish in OnShutdown without racing os.Exit.
			app.Shutdown(ctx)
			return false
		},
		Bind: []interface{}{
			app,
		},
		DragAndDrop: &options.DragAndDrop{
			EnableFileDrop: true,
		},
		Windows: platformWindowsOptions(),
		Linux:   platformLinuxOptions(),
		// Single-instance lock: if this app is already running, the second launch
		// is silently dropped and the original window is restored & focused instead.
		SingleInstanceLock: &options.SingleInstanceLock{
			UniqueId: "e3b0c442-98fc-1c14-b39f-4c8c3b2e8e7d",
			OnSecondInstanceLaunch: func(data options.SecondInstanceData) {
				app.BringToFront()
				forceWindowToFront()
			},
		},
	})

	if err != nil {
		showNativeError("LeviLamina Server Manager - Runtime Error",
			fmt.Sprintf("Application encountered an unrecoverable window/rendering error:\n\n%v\n\n%s", err, runtimeHintMessage()))
	}
	os.Exit(0)
}
