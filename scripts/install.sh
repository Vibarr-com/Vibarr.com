#!/bin/sh
# Vibarr one-line SHA-256-verified installer for Linux, macOS, and FreeBSD.
#
#   curl -fsSL https://vibarr.com/install.sh | sh
#   curl -fsSL https://vibarr.com/install.sh | sh -s -- --version 1.2.3 --user
#
# Environment overrides:
#   VIBARR_VERSION         Install a specific version instead of the latest release
#   VIBARR_INSTALL_DIR     Destination folder for the vibarr binary
#   VIBARR_DOWNLOAD_BASE   Override release download prefix (for air-gapped mirrors or tests)
set -eu

# Everything runs from main, called on the last line, so a download that is cut off runs nothing.
main() {
VERSION="${VIBARR_VERSION:-}"
INSTALL_DIR="${VIBARR_INSTALL_DIR:-}"
USER_INSTALL=0
REPO="Vibarr-com/Vibarr.com"

while [ "$#" -gt 0 ]; do
  case "$1" in
    --version)
      VERSION="${2:?missing value for --version}"
      shift 2
      ;;
    --install-dir)
      INSTALL_DIR="${2:?missing value for --install-dir}"
      shift 2
      ;;
    --user)
      USER_INSTALL=1
      shift
      ;;
    -h | --help)
      echo "usage: install.sh [--version X.Y.Z] [--install-dir DIR] [--user]"
      exit 0
      ;;
    *)
      echo "error: unknown option: $1" >&2
      exit 1
      ;;
  esac
done

fetch() {
  url="$1"
  out="$2"
  if command -v curl >/dev/null 2>&1; then
    curl -fsSL --retry 3 "$url" -o "$out"
  elif command -v wget >/dev/null 2>&1; then
    wget -qO "$out" "$url"
  else
    echo "error: curl or wget is required" >&2
    exit 1
  fi
}

sha256_file() {
  file="$1"
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$file" | awk '{print $1}'
  elif command -v shasum >/dev/null 2>&1; then
    shasum -a 256 "$file" | awk '{print $1}'
  elif command -v openssl >/dev/null 2>&1; then
    openssl dgst -sha256 "$file" | awk '{print $NF}'
  else
    echo "error: sha256sum, shasum, or openssl is required to verify downloads" >&2
    exit 1
  fi
}

os_name="$(uname -s)"
arch_name="$(uname -m)"
case "${os_name}-${arch_name}" in
  Linux-x86_64 | Linux-amd64) target="linux-x64" ;;
  Linux-aarch64 | Linux-arm64) target="linux-arm64" ;;
  Linux-armv7* | Linux-armhf) target="linux-armv7" ;;
  Darwin-arm64) target="macos-apple-silicon" ;;
  Darwin-x86_64) target="macos-intel" ;;
  FreeBSD-amd64 | FreeBSD-x86_64) target="freebsd-x64" ;;
  *)
    echo "error: unsupported platform: ${os_name} ${arch_name}" >&2
    exit 1
    ;;
esac

work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT INT TERM

if [ -z "$VERSION" ]; then
  ver_file="$work/version.json"
  if fetch "https://vibarr.com/version.json" "$ver_file" 2>/dev/null; then
    VERSION="$(sed -n 's/.*"latest_version"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' "$ver_file" | head -n 1)"
  fi
  if [ -z "$VERSION" ]; then
    rel_file="$work/latest.json"
    fetch "https://api.github.com/repos/${REPO}/releases/latest" "$rel_file"
    VERSION="$(sed -n 's/.*"tag_name"[[:space:]]*:[[:space:]]*"v\{0,1\}\([^"]*\)".*/\1/p' "$rel_file" | head -n 1)"
  fi
fi

VERSION="${VERSION#v}"
if ! printf '%s\n' "$VERSION" | grep -Eq '^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.]+)?$'; then
  echo "error: could not resolve a valid Vibarr release version (got '${VERSION}')" >&2
  exit 1
fi

base_url="${VIBARR_DOWNLOAD_BASE:-https://github.com/${REPO}/releases/download/v${VERSION}}"
archive="vibarr-${VERSION}-${target}.tar.gz"

echo "Downloading Vibarr ${VERSION} (${target})..."
fetch "${base_url}/SHA256SUMS.txt" "$work/SHA256SUMS.txt"
fetch "${base_url}/${archive}" "$work/${archive}"

expected_sha="$(awk -v f="$archive" '$2 == f || $2 == ("*" f) { print $1; exit }' "$work/SHA256SUMS.txt")"
if ! printf '%s\n' "$expected_sha" | grep -Eq '^[0-9a-fA-F]{64}$'; then
  echo "error: ${archive} was not found in SHA256SUMS.txt" >&2
  exit 1
fi

actual_sha="$(sha256_file "$work/${archive}")"
expected_low="$(printf '%s' "$expected_sha" | tr 'A-F' 'a-f')"
actual_low="$(printf '%s' "$actual_sha" | tr 'A-F' 'a-f')"
if [ "$actual_low" != "$expected_low" ]; then
  echo "error: SHA-256 verification failed for ${archive}" >&2
  echo "  expected: ${expected_low}" >&2
  echo "  actual:   ${actual_low}" >&2
  exit 1
fi
echo "Verified SHA-256: ${actual_low}"

tar -C "$work" -xzf "$work/${archive}"
bin_src="$work/vibarr-${VERSION}-${target}/vibarr"
if [ ! -f "$bin_src" ]; then
  echo "error: unpacked archive did not contain vibarr binary" >&2
  exit 1
fi
chmod 0755 "$bin_src"

if [ -z "$INSTALL_DIR" ]; then
  if [ "$USER_INSTALL" -eq 1 ]; then
    INSTALL_DIR="${HOME}/.local/bin"
  elif [ "$(id -u)" -eq 0 ] || [ -w /usr/local/bin ]; then
    INSTALL_DIR="/usr/local/bin"
  elif command -v sudo >/dev/null 2>&1; then
    INSTALL_DIR="/usr/local/bin"
  else
    INSTALL_DIR="${HOME}/.local/bin"
  fi
fi

dest="${INSTALL_DIR}/vibarr"
mkdir -p "$INSTALL_DIR" 2>/dev/null || true
if [ -d "$INSTALL_DIR" ] && [ -w "$INSTALL_DIR" ]; then
  cp "$bin_src" "${dest}.tmp.$$"
  chmod 0755 "${dest}.tmp.$$"
  mv -f "${dest}.tmp.$$" "$dest"
elif command -v sudo >/dev/null 2>&1; then
  sudo mkdir -p "$INSTALL_DIR"
  sudo cp "$bin_src" "${dest}.tmp.$$"
  sudo chmod 0755 "${dest}.tmp.$$"
  sudo mv -f "${dest}.tmp.$$" "$dest"
else
  echo "error: cannot write to ${INSTALL_DIR}; run as root or use --user" >&2
  exit 1
fi

installed_ver="$("$dest" --version)"
echo "Installed ${installed_ver} to ${dest}"
echo "Start Vibarr by running: ${dest}"
}

main "$@"
