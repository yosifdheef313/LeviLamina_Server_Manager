#!/usr/bin/env bash
set -euo pipefail

APP_NAME="LeviLamina Server Manager"
BIN_NAME="LeviLaminaServerManager-linux-amd64"
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
INSTALL_DIR="${LLSM_INSTALL_DIR:-$HOME/.local/share/levilamina-server-manager}"
BIN_LINK="${HOME}/.local/bin/levilamina-server-manager"
DESKTOP_FILE="${HOME}/.local/share/applications/levilamina-server-manager.desktop"

mkdir -p "$INSTALL_DIR" "${HOME}/.local/bin" "${HOME}/.local/share/applications"

install -m 755 "${SCRIPT_DIR}/${BIN_NAME}" "${INSTALL_DIR}/${BIN_NAME}"
if [[ -f "${SCRIPT_DIR}/icon.png" ]]; then
  install -m 644 "${SCRIPT_DIR}/icon.png" "${INSTALL_DIR}/icon.png"
fi

ln -sf "${INSTALL_DIR}/${BIN_NAME}" "$BIN_LINK"

cat > "$DESKTOP_FILE" <<EOF
[Desktop Entry]
Type=Application
Name=${APP_NAME}
Comment=Manage Minecraft Bedrock LeviLamina servers (via LIP + Wine)
Exec=${INSTALL_DIR}/${BIN_NAME}
Icon=${INSTALL_DIR}/icon.png
Terminal=false
Categories=Game;Utility;
StartupWMClass=LeviLaminaServerManager
EOF

chmod 644 "$DESKTOP_FILE"
if command -v update-desktop-database >/dev/null 2>&1; then
  update-desktop-database "${HOME}/.local/share/applications" >/dev/null 2>&1 || true
fi

echo "Installed ${APP_NAME} to ${INSTALL_DIR}"
echo "Launch it from your application menu or run: ${BIN_LINK}"
echo "Note: LeviLamina servers run through Wine (LIP v0.41+ installs Wine automatically, or install 'wine' via your package manager)."
