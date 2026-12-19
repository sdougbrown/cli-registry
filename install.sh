#!/usr/bin/env sh
# install.sh — bootstrapping installer for cli-registry and cli-registry-mcp
#
# Usage:
#   curl -fsSL https://raw.githubusercontent.com/sdougbrown/cli-registry/main/install.sh | sh
#
# Downloads the latest release binaries for your platform from GitHub Releases,
# verifies the SHA-256 checksum, and installs both binaries to ~/.local/bin
# (or a directory of your choice via BINDIR).

set -eu

OWNER="sdougbrown"
REPO="cli-registry"
BINDIR="${BINDIR:-${HOME}/.local/bin}"

err()  { printf 'install: %s\n' "$*" >&2; exit 1; }
info() { printf '  %s\n' "$*"; }

OS="$(uname -s)"
ARCH="$(uname -m)"

case "$OS" in
  Darwin) OS="darwin" ;;
  Linux)  OS="linux" ;;
  *) err "unsupported OS: $OS" ;;
esac

case "$ARCH" in
  x86_64|amd64)  ARCH="amd64" ;;
  arm64|aarch64) ARCH="arm64" ;;
  *) err "unsupported architecture: $ARCH" ;;
esac

if [ "$OS" = "darwin" ] && [ "$ARCH" = "amd64" ]; then
  if [ "$(sysctl -n sysctl.proc_translated 2>/dev/null || echo 0)" = "1" ] \
    || [ "$(sysctl -n hw.optional.arm64 2>/dev/null || echo 0)" = "1" ]; then
    ARCH="arm64"
  fi
fi

info "platform: ${OS}/${ARCH}"

printf '  resolving latest release...\n'
payload="$(curl -fsSL "https://api.github.com/repos/${OWNER}/${REPO}/releases/latest")" \
  || err "could not fetch the latest release"
TAG="$(printf '%s' "$payload" | grep -oE '"tag_name"[[:space:]]*:[[:space:]]*"[^"]+"' | head -1 | sed -E 's/.*"([^"]+)"$/\1/' || true)"
[ -n "$TAG" ] || err "could not determine latest release tag"
printf '%s' "$TAG" | grep -qE '^v[0-9]+\.[0-9]+\.[0-9]+([.-][0-9A-Za-z.-]+)?$' \
  || err "unexpected tag format: $TAG"
info "latest release: ${TAG}"

case "$OS" in
  darwin) ASSET_OS="Darwin" ;;
  linux)  ASSET_OS="Linux" ;;
esac
case "$ARCH" in
  amd64) ASSET_ARCH="x86_64" ;;
  arm64) ASSET_ARCH="arm64" ;;
esac

ASSET="${REPO}_${ASSET_OS}_${ASSET_ARCH}.tar.gz"
BASE="https://github.com/${OWNER}/${REPO}/releases/download/${TAG}"

TMPDIR="$(mktemp -d)"
trap 'rm -rf "$TMPDIR"' EXIT

printf '  downloading %s...\n' "$ASSET"
curl -fsSL -o "${TMPDIR}/${ASSET}" "${BASE}/${ASSET}" \
  || err "download failed: ${BASE}/${ASSET}"

printf '  verifying checksum...\n'
curl -fsSL -o "${TMPDIR}/checksums.txt" "${BASE}/checksums.txt" \
  || err "download failed: checksums.txt"
expected="$(grep " ${ASSET}\$" "${TMPDIR}/checksums.txt" | head -1 | awk '{print $1}' || true)"
[ -n "$expected" ] || err "no checksum published for ${ASSET}"

if command -v sha256sum >/dev/null 2>&1; then
  actual="$(sha256sum "${TMPDIR}/${ASSET}" | awk '{print $1}')"
elif command -v shasum >/dev/null 2>&1; then
  actual="$(shasum -a 256 "${TMPDIR}/${ASSET}" | awk '{print $1}')"
else
  err "no sha256 utility available (need sha256sum or shasum)"
fi
[ "$actual" = "$expected" ] || err "checksum mismatch for ${ASSET}"

printf '  extracting...\n'
tar -xzf "${TMPDIR}/${ASSET}" -C "$TMPDIR"

mkdir -p "$BINDIR"
install -m 0755 "${TMPDIR}/cli-registry" "${BINDIR}/cli-registry"
install -m 0755 "${TMPDIR}/cli-registry-mcp" "${BINDIR}/cli-registry-mcp"
info "installed cli-registry and cli-registry-mcp ${TAG} -> ${BINDIR}"

case ":${PATH}:" in
  *":${BINDIR}:"*)
    info "ready: cli-registry --help"
    ;;
  *)
    printf '\n  Add %s to your PATH:\n    export PATH="%s:$PATH"\n' "$BINDIR" "$BINDIR"
    ;;
esac
