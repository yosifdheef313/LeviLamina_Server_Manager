# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/)
and this project adheres to [Semantic Versioning](https://semver.org/).

## [Unreleased]

## [1.4.0] - 2026-12-26

### Added

- **Playit.gg Auto-Setup & Reliability**: One-time browser claim link auto-open, automatic Bedrock UDP tunnel provisioning (`POST /agents/rundata` + `POST /tunnels/create` targeting `127.0.0.1:<server.port>`, with graceful fallback on unverified accounts or restricted API scopes), automatic `playitd` reconnect with exponential backoff (up to 5 retries, cancelled cleanly on Stop/fatal auth error), live UDP port readiness probing, a 4-step live setup checklist, **Retry Auto-Setup** and **Reconnect** controls, and a one-click **Copy Invite for Friends** button.
- **Smart Network Profile & Live Relay Diagnostics**: Detects the active OS network profile (`Public` / `Private` / `Domain` + adapter on Windows; `ufw` / `firewalld` on Linux), adds a live end-to-end RakNet UDP relay probe (**Run Smart Check**) reporting reachability, RTT, and BDS version, and displays actionable diagnostics with **Fix Firewall** and **Re-check** controls.

### Fixed

- **Windows Public Profile Firewall Auto-Fix**: Preflight firewall rules now cover `private,domain,public` when the host's active network profile is `Public` (instead of `private,domain` only).
- **Playit.gg `nethernet-with-signaling` Allocated Port Display**: Enriches tunnels from `POST /agents/rundata` so `nethernet-with-signaling` always displays its real allocated external port instead of falling back to `19132`.
- **Matched BDS + LeviLamina Setup & Modern Transport Handling**: Runs `lip setup --loader levilamina --accept-eula -y` first so BDS and LeviLamina versions always match (fixing the `1.21.60` vs `26.60.14` mismatch), replaces broken `minecraft.net` HTML scraping with Mojang's official JSON download API (`serverBedrockWindows`), uses versioned `bds-<version>.zip` caches instead of unversioned `bds-cache.zip`, prefers `server-release` over `server-debug`, and preserves `transport=nethernet` on BDS `1.26.51+`.

## [1.3.0] - 2026-12-25

### Added

- **Linux Support (via LIP + Wine)**: Added native Linux desktop build (`LeviLaminaServerManager-linux-amd64` + `.tar.gz` with `install.sh` desktop installer) using Wails v2 / WebKit2GTK 4.1. Uses cross-platform OS helpers (`backend/platform`), Unix process-group supervision, native Linux `lip` v0.41+/v0.50+ (`tar.xz` auto-install + `lip run` managed Wine runtime), Wine wrapper for `rustcoin.exe` / Marketplace and legacy LeviLamina servers, native Linux Playit.gg binaries (`playit-linux-amd64` / `playit-cli-linux-amd64`), Linux in-app self-update (`pkexec` only when needed), `xdg-open` folder launch, and `ufw` / `firewalld` diagnostics.
- **Optional Public Access & Remote Play (`Playit.gg` + Port Forwarding)**: Added a collapsible **Public Access & Remote Play** panel on the Dashboard with automatic `Playit.gg` v2+ stdio IPC tunneling (SHA-256 verified binary download, one-time browser claim, live address & traffic stats, optional auto-start defaulting off, unlink account) plus a **Port Forwarding** tab with LAN IP, on-demand public IP reveal, router checklist, and firewall repair. Explicitly notes that Playit.gg ping depends on user location and relay distance.
- **Custom Themed Setup Install Location**: Added a borderless rounded light/emerald **Install Location** input box and themed `Browse` button directly on the NSIS installer Welcome page, plus matching borderless styling on the Custom Directory page.

### Fixed

- **Installer Hover Timer Cleanup**: Ensured `WelcomeBrowseBtn` hover logic runs strictly inside `pg.WelcomeTimer` and cleaned up stray blocks across other installer/uninstaller timers.
- **Installer Blank Window Fix**: Replaced post-creation `GetWindowLong`/`SetWindowLong`/`SWP_FRAMECHANGED` edit-border stripping with direct borderless `nsDialogs::CreateControl "EDIT"`, added `WS_CLIPCHILDREN` (`0x92000000`) to `$HWNDPARENT` so the `#F0F0F0` parent background never paints over child pages, and explicitly called `ShowWindow` + `RedrawWindow` before `nsDialogs::Show`.
- **TPS/MSPT Reporting Accuracy**: Fixed a bug in TPS reporting where the Dashboard showed fake `20.0 (Nominal)` / `Nominal (< 50 ms)` fallbacks when unmeasured, `TPS = 20.0` fabricated `MSPT = 50.0 ms`, values up to `25.0` weren't clamped to `20.0`, loose regexes could match player chat, and `en`/`ar` tooltips incorrectly attributed TPS to UDP RakNet ping. TPS and MSPT are now tracked and expired independently with tightened regexes and honest `Not reported` display.
- **Playit.gg Tunnel Join Fix**: Replaced `playit.exe claim exchange` (which created a `self-managed` agent) with Playit's `/claim/setup` (`agent_type: "assignable"`) + `/claim/exchange` API so dashboard tunnels assign properly; waited for `playitd` to confirm `set_secret`; surfaced `account_status`, `pending_tunnels`, daemon `log`/`stderr` errors, and local destination port mismatches; and split the Bedrock tunnel display into separate **Server Address** and **Port** copy boxes (since Bedrock requires them separately).

## [1.2.1] - 2026-12-25

### Fixed

- **Installer & Uninstaller Zombie Process**: Fixed `project.nsi` exit handlers (`pg.OnClose`, `pg.OnFinish`, `pg.OnFinishClose`, `un.CancelUninstall`, `un.OnFinishClose`) that previously hid the window and sent `WM_CLOSE` while `IDCANCEL` was disabled, leaving invisible installer/uninstaller processes locking the `.exe`. Replaced with clean `AdvancePage` / `CancelWizard` transitions, added `.onUserAbort` / `un.onUserAbort` timer cleanup, and removed recursive `GetAsyncKeyState` polling inside `pg.FinishTimer`.
- **Invisible Uninstall Finish Page**: Restored window visibility via `MakeCustomWindow` at the start of `un.FinishPage` after `un.InstFilesShow` hides it.
- **Uninstaller Safety & Metadata**: Bumped `INFO_PRODUCTVERSION` to `1.2.1`, defaulted destructive server/data removal checkboxes to unchecked, stopped killing unrelated `bedrock_server.exe` / `bedrock_server_mod.exe` processes globally, removed orphan `HKCU` `DisplayIcon` write on `HKLM` installs (while cleaning any leftover `HKCU` key during uninstall), and added `InstallLocation` to `HKLM`.

## [1.2.0] - 2026-12-25

### Added

- **Deduplicated `EMB1` Backup Repository**: Content-addressed 1 MiB chunk store with per-chunk zlib compression (levels 0–9, default 3), raw fallback for incompressible data, SHA-256 integrity verification (`full`/`recover`), atomic staging restores, standalone `.zip` export, backup pinning, and ref-counted garbage collection while preserving legacy `.zip` restores.
- **Structured Error Codes & Auto-Fix Diagnostics**: Added `ERR_*` diagnostic engine (VC++ runtime, LIP version, paths, write permissions, disk space, server binaries, `server.properties`, UDP port, loopback exemption, and network reachability) plus error-code badges and one-click **Auto-Fix** actions across toasts and Settings.
- **Automatic In-App Self-Update**: Downloads the standalone `LeviLaminaServerManager.exe` asset directly from GitHub Releases, verifies SHA-256, replaces the running binary in place (elevating only when needed), and restarts automatically without launching a setup wizard.
- **Scale-Safe Frameless Window Resize Handles**: Added `ResizeHandles` so dragging any window border or corner works accurately across every GUI scale from 75% to 150%.

### Changed

- **Mandatory Dynamic LIP Management**: `lip` now checks the latest `LiteLDev/lip` release dynamically, verifies SHA-256 checksums, validates `--version` on the staged binary before swapping, and automatically installs or updates on startup and before package operations.
- **Continuous GUI Size Scale Slider**: Replaced fixed preset steps with a smooth `75%`–`150%` slider (`0.5%` step), direct numeric input, Reset button, and improved card/filter-bar wrapping at high zoom levels.
- **Live Telemetry Honesty**: Removed fabricated TPS/MSPT jitter; unmeasured metrics now show `N/A` / `UNREPORTED` with real UDP RakNet ping latency when available.
- **Dynamic Version Labels**: Replaced hardcoded `v2.0.0` labels with live backend version (`v1.2.0`).

### Fixed

- **Bedrinth Catalog Index (v5)**: Switched from dead `lipr.levimc.org` / `pkg.levimc.org` endpoints to `https://levimc.org/api/v5/mods/index.json` (`https://levimc.org/mods/`), added v5 `versions[].variants` parsing (preferring `server` + `win-x64` versions), explicit error banner with Retry, `server`/`client` badges, download counts, and a `Server Only` filter.
- **Process & Data Safety**: Attached a Win32 Job Object to BDS processes (replacing global `taskkill /IM`), removed silent `"Bedrock level"` directory deletions and forced `allow-cheats=true` overrides, fixed `LoopbackExemption` typo, tightened archive extraction checks, replaced destructive cache purge with `ClearCacheOnly()`, and eliminated double-quit race on exit.

## [1.1.1] - 2026-09-29

### Added

- **Automated CI/CD Workflow**: Added GitHub Actions workflow to automatically compile and release Windows installer binaries on published releases and main pushes.

### Changed

- **Author and Metadata**: Updated author and company metadata to `yosifdheef313` across the application, installer, and build scripts.
- **Ecosystem Links**: Renamed legacy LiteLDev references to LeviMC and updated broken links across the About page to active resources.
- **Changelog Standards**: Formatted changelog structure to adhere to the Keep a Changelog standard.

## [1.1.0] - 2026-09-28

This update focuses on making the addon store much more reliable, fixing search issues, preventing download failures, and making the download experience smoother.

### Added

- **Live MCPEDL Search**: The search bar now queries MCPEDL's live catalog directly. You can now search for any mod or addon (like guns, furniture, backpacks, shaders, or maps) and find real results right away, instead of only browsing whatever was on the first page.
- **Quick-Search Chips**: Added one-click search chips for popular addon topics (Furniture, Backpacks, Weapons, Guns, Zombies, Shaders, Vehicles, and SkyBlock).
- **New Download Progress Bar**: Replaced the small spinning wheel with a full animated progress bar. It shows you the progress percentage and download animation across all addon pages so you can see that your file is actively downloading.
- **In-Tab Catalog Sync**: Added a "Check Updates & Sync" button at the top of the MCPEDL tab so you can refresh the catalog and get the latest uploads without restarting the app.
- **Default Operator Cheats**: When creating a new server, operator permissions now have cheats enabled by default so you can use server commands right after joining.

### Fixed

- **Fixed the "HTTP 403 Forbidden" Download Error**: Some addons would fail to install with a 403 error because of outdated download links. We updated the downloader to resolve the official ForgeCDN file mirrors directly and added automatic retries if a link ever expires.
- **Fixed Download Timeouts on Large Addons**: Large addon packages (15MB to 50MB+) sometimes timed out after 15 seconds. The downloader now has a dedicated client with a 10-minute timeout so large worlds and heavy packs finish downloading reliably.
- **No More Duplicate Cards on "Load More"**: Clicking "Load More" previously repeated some cards on screen. We added item deduplication so only new addons are appended to your list.
- **Clean App Shutdown**: Addressed an issue where background processes (like the uninstaller or server helpers) could stay running in Task Manager after exiting. The manager now shuts down all related processes completely when closed.
- **RAM Percentage & Progress Bar Alignment**: Fixed how memory percentage was calculated and ensured the progress bar displays correctly from left to right in both English and Arabic views.
- **BDS Setup Checks**: Improved server setup validation so newly downloaded server archives are checked and cached properly.

## [1.0.0] - 2026-09-28

The first public release of LeviLamina Server Manager!
- Clean desktop control panel to start, stop, and restart Bedrock Dedicated Server instances with LeviLamina.
- Native `lip` package manager support to install and update LeviLamina plugins directly from the UI.
- Live server telemetry showing actual TPS, MSPT, CPU, and RAM usage.
- Drag-and-drop installer for `.mcaddon` and `.mcpack` files with automatic world configuration.
- Built-in world manager and zip backup tool.
- Windows Job Object integration to keep child server processes tied to the manager and prevent orphaned background tasks.
- Multilingual support including English and Arabic.

[Unreleased]: https://github.com/yosifdheef313/LeviLamina_Server_Manager/compare/v1.4.0...HEAD
[1.4.0]: https://github.com/yosifdheef313/LeviLamina_Server_Manager/compare/v1.3.0...v1.4.0
[1.3.0]: https://github.com/yosifdheef313/LeviLamina_Server_Manager/compare/v1.2.1...v1.3.0
[1.2.1]: https://github.com/yosifdheef313/LeviLamina_Server_Manager/compare/v1.2.0...v1.2.1
[1.2.0]: https://github.com/yosifdheef313/LeviLamina_Server_Manager/compare/v1.1.1...v1.2.0
[1.1.1]: https://github.com/yosifdheef313/LeviLamina_Server_Manager/compare/v1.1.0...v1.1.1
[1.1.0]: https://github.com/yosifdheef313/LeviLamina_Server_Manager/compare/v1.0.0...v1.1.0
[1.0.0]: https://github.com/yosifdheef313/LeviLamina_Server_Manager/releases/tag/v1.0.0
