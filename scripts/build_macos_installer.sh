#!/usr/bin/env bash
# Builds macOS native installers (vibarr-<version>-<arch>.pkg and vibarr-<version>-<arch>.dmg)
# wrapping Vibarr into a clean Vibarr.app bundle.
# Automatically codesigns and notarizes when APPLE_DEVELOPER_ID_APP / APPLE_DEVELOPER_ID_INSTALLER
# / APPLE_NOTARY_KEY_ID secrets are present, and skips signing cleanly when unset.
#
#   OUT_DIR=dist-release scripts/build_macos_installer.sh [version] [arch_name] [binary_path]
set -euo pipefail
umask 022
export LC_ALL=C COPYFILE_DISABLE=1

if [ "$(uname -s)" != "Darwin" ]; then
  echo "error: build_macos_installer.sh must run on macOS" >&2
  exit 1
fi

root="$(cd "$(dirname "$0")/.." && pwd)"
version="${1:-$(tr -d ' \r\n' < "$root/version.txt")}"
version="${version#v}"
if ! [[ "$version" =~ ^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.]+)?$ ]]; then
  echo "error: \"${version}\" is not a valid version such as 1.2.3 or 1.2.3-rc.1" >&2
  exit 1
fi

default_arch="macos-apple-silicon"
if [ "$(uname -m)" = "x86_64" ]; then
  default_arch="macos-intel"
fi
arch_name="${2:-$default_arch}"
binary_arg="${3:-}"
out_dir="${OUT_DIR:-$root/dist-release}"
mkdir -p "$out_dir"
out_dir="$(cd "$out_dir" && pwd)"

work="$(mktemp -d)"
temp_keychain=""
cleanup() {
  if [ -n "$temp_keychain" ]; then
    security delete-keychain "$temp_keychain" >/dev/null 2>&1 || true
  fi
  rm -rf "$work" 2>/dev/null || true
}
trap cleanup EXIT

if [ -n "$binary_arg" ]; then
  if [ ! -f "$binary_arg" ]; then
    echo "error: binary not found: $binary_arg" >&2
    exit 1
  fi
  src_bin="$binary_arg"
else
  tarball="$out_dir/vibarr-${version}-${arch_name}.tar.gz"
  if [ ! -f "$tarball" ]; then
    echo "error: missing $tarball (pass binary_path as 3rd argument or run build_release.sh first)" >&2
    exit 1
  fi
  mkdir -p "$work/unpack"
  tar -C "$work/unpack" -xzf "$tarball"
  src_bin="$work/unpack/vibarr-${version}-${arch_name}/vibarr"
fi

# Bundle version for Info.plist / pkgbuild (strip any pre-release suffix for CFBundleVersion)
short_version="${version%%-*}"

app_dir="$work/pkgroot/Applications/Vibarr.app"
mkdir -p "$app_dir/Contents/MacOS" "$app_dir/Contents/Resources"

install -m 0755 "$src_bin" "$app_dir/Contents/MacOS/vibarr"
install -m 0644 "$root/deploy/com.vibarr.server.plist" "$app_dir/Contents/Resources/com.vibarr.server.plist"
install -m 0644 "$root/LICENSE" "$app_dir/Contents/Resources/LICENSE"
install -m 0644 "$root/README.md" "$app_dir/Contents/Resources/README.md"
install -m 0644 "$root/THIRD_PARTY_NOTICES.txt" "$app_dir/Contents/Resources/THIRD_PARTY_NOTICES.txt"

swift_src="$root/scripts/macos/VibarrMenuBar.swift"
swift_target="arm64-apple-macos13.0"
if [ "$arch_name" = "macos-intel" ]; then
  swift_target="x86_64-apple-macos13.0"
fi

if [ -f "$swift_src" ] && command -v swiftc >/dev/null 2>&1; then
  echo "compiling native macOS menu bar launcher ($swift_target)"
  swiftc -O -swift-version 5 -target "$swift_target" -framework AppKit \
    "$swift_src" -o "$app_dir/Contents/MacOS/VibarrLauncher"
  chmod 0755 "$app_dir/Contents/MacOS/VibarrLauncher"
else
  cat > "$app_dir/Contents/MacOS/VibarrLauncher" <<'EOF'
#!/bin/sh
set -eu

DIR="$(cd "$(dirname "$0")" && pwd)"
export PATH="/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin"

CONFIG_DIR="${VIBARR_CONFIG_DIR:-$HOME/Library/Application Support/Vibarr}"
PORT="${VIBARR_PORT:-9705}"
URL="http://127.0.0.1:${PORT}"

if [ ! -d "$CONFIG_DIR" ]; then
  mkdir -p "$CONFIG_DIR"
  chmod 700 "$CONFIG_DIR"
fi

LOG_FILE="$CONFIG_DIR/vibarr-app.log"

# Before the owner account exists, the link carries the setup token Vibarr printed at its last start.
open_vibarr() {
  token=""
  if curl -fsS "${URL}/api/v1/auth/status" 2>/dev/null | grep -q '"setup_required":true'; then
    token="$(sed -n 's/^\[auth\] One-time Setup Token[^:]*: //p' "$LOG_FILE" 2>/dev/null | tail -n 1)"
  fi
  case "$token" in
    ""|*[!A-Za-z0-9._~-]*) open "$URL" ;;
    *) open "${URL}/#setup=${token}" ;;
  esac
}

if curl -fsS "${URL}/api/v1/health" >/dev/null 2>&1; then
  open_vibarr
  exit 0
fi

if [ -f "$LOG_FILE" ] && [ "$(wc -c < "$LOG_FILE" 2>/dev/null || echo 0)" -gt 10485760 ]; then
  mv -f "$LOG_FILE" "${LOG_FILE}.1" 2>/dev/null || true
fi

# Start Vibarr detached, wait until it responds, open the browser, and exit 0 so macOS
# never bounces a Dock icon and clicking Vibarr.app again always reopens the browser.
nohup "$DIR/vibarr" --no-browser >>"$LOG_FILE" 2>&1 </dev/null &

i=0
while [ "$i" -lt 60 ]; do
  if curl -fsS "${URL}/api/v1/health" >/dev/null 2>&1; then
    open_vibarr
    exit 0
  fi
  sleep 0.25
  i=$((i + 1))
done
open "$URL"
exit 0
EOF
  chmod 0755 "$app_dir/Contents/MacOS/VibarrLauncher"
fi

icon_key=""
logo_png="$root/frontend/public/logo/256.png"
if [ -f "$logo_png" ] && command -v sips >/dev/null 2>&1 && command -v iconutil >/dev/null 2>&1; then
  iconset="$work/Vibarr.iconset"
  mkdir -p "$iconset"
  sips -z 16 16 "$logo_png" --out "$iconset/icon_16x16.png" >/dev/null 2>&1 || true
  sips -z 32 32 "$logo_png" --out "$iconset/icon_16x16@2x.png" >/dev/null 2>&1 || true
  sips -z 32 32 "$logo_png" --out "$iconset/icon_32x32.png" >/dev/null 2>&1 || true
  sips -z 64 64 "$logo_png" --out "$iconset/icon_32x32@2x.png" >/dev/null 2>&1 || true
  sips -z 128 128 "$logo_png" --out "$iconset/icon_128x128.png" >/dev/null 2>&1 || true
  sips -z 256 256 "$logo_png" --out "$iconset/icon_128x128@2x.png" >/dev/null 2>&1 || true
  sips -z 256 256 "$logo_png" --out "$iconset/icon_256x256.png" >/dev/null 2>&1 || true
  if iconutil -c icns "$iconset" -o "$app_dir/Contents/Resources/Vibarr.icns" >/dev/null 2>&1; then
    icon_key="  <key>CFBundleIconFile</key>
  <string>Vibarr</string>"
  fi
  sips -z 36 36 "$logo_png" --out "$app_dir/Contents/Resources/MenuBarIcon.png" >/dev/null 2>&1 || true
fi

cat > "$app_dir/Contents/Info.plist" <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>CFBundleName</key>
  <string>Vibarr</string>
  <key>CFBundleDisplayName</key>
  <string>Vibarr</string>
  <key>CFBundleIdentifier</key>
  <string>com.vibarr.app</string>
  <key>CFBundleVersion</key>
  <string>${short_version}</string>
  <key>CFBundleShortVersionString</key>
  <string>${version}</string>
  <key>CFBundlePackageType</key>
  <string>APPL</string>
  <key>CFBundleExecutable</key>
  <string>VibarrLauncher</string>
${icon_key}
  <key>LSMinimumSystemVersion</key>
  <string>13.0</string>
  <key>LSUIElement</key>
  <true/>
  <key>NSLocalNetworkUsageDescription</key>
  <string>Vibarr connects to local network media servers, download clients, and NAS shares you configure.</string>
  <key>NSHighResolutionCapable</key>
  <true/>
</dict>
</plist>
EOF

# Strip extended attributes and AppleDouble sidecars (e.g. when building from external volumes)
xattr -cr "$work/pkgroot" 2>/dev/null || true
find "$work/pkgroot" -name '._*' -delete 2>/dev/null || true

# Optional certificate import for CI runners when base64 P12 is provided
if [ -n "${APPLE_SIGNING_CERT_P12_BASE64:-}" ] && [ -n "${APPLE_SIGNING_CERT_PASSWORD:-}" ]; then
  p12_file="$work/signing.p12"
  printf '%s' "$APPLE_SIGNING_CERT_P12_BASE64" | base64 --decode > "$p12_file"
  chmod 0600 "$p12_file"
  kc_pass="$(head -c 24 /dev/urandom | base64)"
  temp_keychain="$work/vibarr-signing.keychain-db"
  security create-keychain -p "$kc_pass" "$temp_keychain"
  security set-keychain-settings -lut 21600 "$temp_keychain"
  security unlock-keychain -p "$kc_pass" "$temp_keychain"
  security import "$p12_file" -k "$temp_keychain" -P "$APPLE_SIGNING_CERT_PASSWORD" -T /usr/bin/codesign -T /usr/bin/productsign
  security set-key-partition-list -S apple-tool:,apple:,codesign: -s -k "$kc_pass" "$temp_keychain" >/dev/null
  # Prepend temporary keychain to user search list
  existing_kcs="$(security list-keychains -d user | tr -d '"' | awk '{$1=$1};1')"
  # shellcheck disable=SC2086
  security list-keychains -d user -s "$temp_keychain" $existing_kcs
fi

if [ -n "${APPLE_DEVELOPER_ID_APP:-}" ]; then
  echo "codesigning Vibarr.app with Developer ID Application"
  codesign --force --options runtime --timestamp --sign "$APPLE_DEVELOPER_ID_APP" "$app_dir/Contents/MacOS/vibarr"
  codesign --force --options runtime --timestamp --sign "$APPLE_DEVELOPER_ID_APP" "$app_dir/Contents/MacOS/VibarrLauncher"
  codesign --force --options runtime --timestamp --sign "$APPLE_DEVELOPER_ID_APP" "$app_dir"
else
  echo "ad-hoc signing Vibarr.app (APPLE_DEVELOPER_ID_APP not set)"
  codesign --force --deep --sign - "$app_dir" >/dev/null 2>&1 || true
fi

out_pkg="$out_dir/vibarr-${version}-${arch_name}.pkg"
out_dmg="$out_dir/vibarr-${version}-${arch_name}.dmg"
rm -f "$out_pkg" "$out_dmg"

pkgbuild --analyze --root "$work/pkgroot" "$work/component.plist" >/dev/null
if [ -x /usr/libexec/PlistBuddy ]; then
  /usr/libexec/PlistBuddy -c "Set :0:BundleIsRelocatable false" "$work/component.plist" >/dev/null 2>&1 || true
fi

unsigned_pkg="$work/vibarr-unsigned.pkg"
echo "building $(basename "$out_pkg")"
pkgbuild \
  --root "$work/pkgroot" \
  --component-plist "$work/component.plist" \
  --identifier "com.vibarr.pkg" \
  --version "$short_version" \
  --install-location "/" \
  "$unsigned_pkg" >/dev/null

if [ -n "${APPLE_DEVELOPER_ID_INSTALLER:-}" ]; then
  echo "signing $(basename "$out_pkg") with Developer ID Installer"
  productsign --sign "$APPLE_DEVELOPER_ID_INSTALLER" --timestamp "$unsigned_pkg" "$out_pkg" >/dev/null
else
  mv "$unsigned_pkg" "$out_pkg"
fi

mkdir -p "$work/dmgroot"
cp -R "$app_dir" "$work/dmgroot/Vibarr.app"
ln -s /Applications "$work/dmgroot/Applications"

echo "building $(basename "$out_dmg")"
if ! hdiutil create -volname "Vibarr ${version}" -srcfolder "$work/dmgroot" -ov -fs HFS+ -format UDZO "$out_dmg" >/dev/null 2>&1; then
  hdiutil create -volname "Vibarr ${version}" -srcfolder "$work/dmgroot" -ov -format UDZO "$out_dmg" >/dev/null
fi

if [ -n "${APPLE_DEVELOPER_ID_APP:-}" ]; then
  codesign --force --timestamp --sign "$APPLE_DEVELOPER_ID_APP" "$out_dmg"
fi

if [ -n "${APPLE_NOTARY_KEY_ID:-}" ] && [ -n "${APPLE_NOTARY_ISSUER_ID:-}" ] && { [ -n "${APPLE_NOTARY_PRIVATE_KEY:-}" ] || [ -n "${APPLE_NOTARY_KEY_PATH:-}" ]; }; then
  notary_key="${APPLE_NOTARY_KEY_PATH:-$work/AuthKey.p8}"
  if [ -z "${APPLE_NOTARY_KEY_PATH:-}" ]; then
    printf '%s\n' "$APPLE_NOTARY_PRIVATE_KEY" > "$notary_key"
    chmod 0600 "$notary_key"
  fi
  if [ -n "${APPLE_DEVELOPER_ID_INSTALLER:-}" ]; then
    echo "submitting $(basename "$out_pkg") for Apple notarization"
    xcrun notarytool submit "$out_pkg" --key "$notary_key" --key-id "$APPLE_NOTARY_KEY_ID" --issuer "$APPLE_NOTARY_ISSUER_ID" --wait
    xcrun stapler staple "$out_pkg"
  fi
  if [ -n "${APPLE_DEVELOPER_ID_APP:-}" ]; then
    echo "submitting $(basename "$out_dmg") for Apple notarization"
    xcrun notarytool submit "$out_dmg" --key "$notary_key" --key-id "$APPLE_NOTARY_KEY_ID" --issuer "$APPLE_NOTARY_ISSUER_ID" --wait
    xcrun stapler staple "$out_dmg"
  fi
else
  echo "skipping Apple notarization (APPLE_NOTARY_KEY_ID / APPLE_NOTARY_ISSUER_ID / APPLE_NOTARY_PRIVATE_KEY not set)"
fi

echo "created:"
ls -lh "$out_pkg" "$out_dmg"
