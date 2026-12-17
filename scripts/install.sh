#!/bin/sh
# Zero-dependency installer for t3-gov (`gov` or `fleetd`).
# Verifies SHA-256 against GitHub Release checksums.txt and installs atomically
# (safe for Apple Silicon AMFI code-signing validation).
#
# Usage:
#   curl -fsSL https://raw.githubusercontent.com/vivekkhimani/t3-gov/main/scripts/install.sh | sh
#   GOV_VERSION=v0.1.0 BIN=fleetd INSTALL_DIR=/usr/local/bin sh install.sh

set -eu

REPO="${GOV_REPO:-vivekkhimani/t3-gov}"
BIN="${BIN:-gov}"
INSTALL_DIR="${INSTALL_DIR:-$HOME/.local/bin}"
VERSION="${GOV_VERSION:-latest}"

case "$BIN" in
  gov|fleetd) ;;
  *)
    echo "error: unsupported BIN='$BIN' (expected 'gov' or 'fleetd')" >&2
    exit 1
    ;;
esac

OS="$(uname -s | tr '[:upper:]' '[:lower:]')"
case "$OS" in
  darwin|linux) ;;
  *)
    echo "error: unsupported OS '$OS' (supported: darwin, linux)" >&2
    exit 1
    ;;
esac

ARCH="$(uname -m)"
case "$ARCH" in
  x86_64|amd64) ARCH="amd64" ;;
  arm64|aarch64) ARCH="arm64" ;;
  *)
    echo "error: unsupported architecture '$ARCH' (supported: amd64, arm64)" >&2
    exit 1
    ;;
esac

if ! command -v curl >/dev/null 2>&1; then
  echo "error: curl is required" >&2
  exit 1
fi

if [ "$VERSION" = "latest" ]; then
  VERSION="$(curl -fsSL "https://api.github.com/repos/${REPO}/releases/latest" \
    | sed -n 's/.*"tag_name":[[:space:]]*"\([^"]*\)".*/\1/p' | head -n 1)"
  if [ -z "$VERSION" ]; then
    echo "error: could not resolve latest release tag for ${REPO}" >&2
    exit 1
  fi
fi

VER_NO_V="${VERSION#v}"
ARCHIVE="${BIN}_${VER_NO_V}_${OS}_${ARCH}.tar.gz"
BASE_URL="https://github.com/${REPO}/releases/download/${VERSION}"

TMP_DIR="$(mktemp -d)"
trap 'rm -rf "$TMP_DIR"' EXIT INT TERM

echo "Downloading ${BIN} ${VERSION} (${OS}/${ARCH})..."
curl -fsSL "${BASE_URL}/${ARCHIVE}" -o "${TMP_DIR}/${ARCHIVE}"
curl -fsSL "${BASE_URL}/checksums.txt" -o "${TMP_DIR}/checksums.txt"

EXPECTED_SHA="$(awk -v f="$ARCHIVE" '$2 == f { print $1 }' "${TMP_DIR}/checksums.txt")"
if [ -z "$EXPECTED_SHA" ]; then
  echo "error: ${ARCHIVE} not found in checksums.txt" >&2
  exit 1
fi

if command -v sha256sum >/dev/null 2>&1; then
  ACTUAL_SHA="$(sha256sum "${TMP_DIR}/${ARCHIVE}" | awk '{ print $1 }')"
elif command -v shasum >/dev/null 2>&1; then
  ACTUAL_SHA="$(shasum -a 256 "${TMP_DIR}/${ARCHIVE}" | awk '{ print $1 }')"
else
  echo "error: neither sha256sum nor shasum found to verify download" >&2
  exit 1
fi

if [ "$EXPECTED_SHA" != "$ACTUAL_SHA" ]; then
  echo "error: SHA-256 mismatch for ${ARCHIVE}" >&2
  echo "  expected: ${EXPECTED_SHA}" >&2
  echo "  actual:   ${ACTUAL_SHA}" >&2
  exit 1
fi

tar -xzf "${TMP_DIR}/${ARCHIVE}" -C "${TMP_DIR}"
mkdir -p "$INSTALL_DIR"

# Atomic replace avoids Apple Silicon AMFI SIGKILL (exit 137) on overwritten Mach-O binaries.
TMP_TARGET="${INSTALL_DIR}/.${BIN}.tmp.$$"
cp "${TMP_DIR}/${BIN}" "$TMP_TARGET"
chmod 0755 "$TMP_TARGET"
mv -f "$TMP_TARGET" "${INSTALL_DIR}/${BIN}"

echo "Installed ${BIN} ${VERSION} to ${INSTALL_DIR}/${BIN}"
case ":$PATH:" in
  *":${INSTALL_DIR}:"*) ;;
  *)
    echo ""
    echo "Add ${INSTALL_DIR} to your PATH:"
    echo "  export PATH=\"${INSTALL_DIR}:\$PATH\""
    ;;
esac

if [ "$BIN" = "gov" ]; then
  echo ""
  echo "Next steps:"
  echo "  gov doctor                       # read-only RAM & harness audit (zero config)"
  echo "  gov init --t3                    # auto-detect stack & generate gov.toml"
  echo "  gov daemon start                 # start background governor"
  echo "  gov install --harness all        # wire <10ms PreToolUse hooks"
fi
