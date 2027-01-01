#!/usr/bin/env bash
set -euo pipefail

REPO="connorhriley/kith"
VERSION="${KITH_VERSION:-latest}"
INSTALL_DIR="${KITH_INSTALL_DIR:-$HOME/.local/share/kith/bin}"
BIN_LINK_DIR="${KITH_BIN_DIR:-$HOME/.local/bin}"

OS="$(uname -s | tr '[:upper:]' '[:lower:]')"
ARCH="$(uname -m)"

case "$OS" in
  darwin) OS="darwin" ;;
  linux)  OS="linux" ;;
  *)
    echo "Unsupported OS: $OS (Kith supports macOS and Linux; use WSL on Windows)." >&2
    exit 1
    ;;
esac

case "$ARCH" in
  arm64|aarch64) ARCH="arm64" ;;
  x86_64|amd64)  ARCH="amd64" ;;
  *)
    echo "Unsupported architecture: $ARCH." >&2
    exit 1
    ;;
esac

ASSET="kith-${OS}-${ARCH}"

if [ "$VERSION" = "latest" ]; then
  BASE_URL="https://github.com/${REPO}/releases/latest/download"
else
  TAG="${VERSION#v}"
  BASE_URL="https://github.com/${REPO}/releases/download/v${TAG}"
fi

TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

sha256_file() {
  if command -v shasum >/dev/null 2>&1; then
    shasum -a 256 "$1" | awk '{print $1}'
  elif command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$1" | awk '{print $1}'
  else
    echo "Neither shasum nor sha256sum is available." >&2
    exit 1
  fi
}

verify_and_install() {
  local name="$1"
  local dest="$2"
  local expected actual
  expected="$(awk -v target="$name" '{
    f = $2; sub(/^\*/, "", f); sub(/^.*\//, "", f);
    if (f == target) { print tolower($1); exit }
  }' "$TMP/SHA256SUMS.txt")"
  if [ -z "$expected" ]; then
    echo "Checksum not found for $name in SHA256SUMS.txt" >&2
    return 1
  fi
  curl -fsSL -o "$TMP/$name" "${BASE_URL}/${name}"
  actual="$(sha256_file "$TMP/$name" | tr '[:upper:]' '[:lower:]')"
  if [ "$actual" != "$expected" ]; then
    echo "Checksum mismatch for $name: expected $expected, got $actual" >&2
    return 1
  fi
  mkdir -p "$(dirname "$dest")"
  cp "$TMP/$name" "${dest}.new"
  chmod 755 "${dest}.new"
  mv -f "${dest}.new" "$dest"
}

echo "Downloading Kith (${ASSET})..."
curl -fsSL -o "$TMP/SHA256SUMS.txt" "${BASE_URL}/SHA256SUMS.txt"
verify_and_install "$ASSET" "${INSTALL_DIR}/kith"

FLEET_ASSET="kith-fleet-${OS}-${ARCH}"
MODULES_DIR="${KITH_MODULES_DIR:-$HOME/.local/share/kith/modules}"
if [ "${KITH_NO_FLEET:-0}" != "1" ]; then
  echo "Downloading Kith Fleet module (${FLEET_ASSET})..."
  verify_and_install "$FLEET_ASSET" "${MODULES_DIR}/kith-fleet" || true
fi

if [ "$OS" = "darwin" ]; then
  echo "Downloading macOS menu bar helper (kith-menubar)..."
  verify_and_install "kith-menubar" "${INSTALL_DIR}/kith-menubar" || true
fi

if mkdir -p "$BIN_LINK_DIR" 2>/dev/null && [ -w "$BIN_LINK_DIR" ]; then
  ln -sf "${INSTALL_DIR}/kith" "${BIN_LINK_DIR}/kith"
fi

INSTALLED_VER="$("${INSTALL_DIR}/kith" version 2>/dev/null || echo unknown)"
echo "Installed Kith ${INSTALLED_VER} to ${INSTALL_DIR}/kith"
if ! command -v kith >/dev/null 2>&1; then
  echo "Add to PATH: export PATH=\"${BIN_LINK_DIR}:\$PATH\""
fi
echo "Next step: run 'kith install' to wire hooks, MCP clients, and autostart."
