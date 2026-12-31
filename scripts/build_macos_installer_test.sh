#!/usr/bin/env bash
# Tests the launcher inside scripts/build_macos_installer.sh: runs it with stand-ins for Vibarr,
# curl and open in a scratch home folder.
#   bash scripts/build_macos_installer_test.sh
set -euo pipefail

here="$(cd "$(dirname "$0")" && pwd)"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
failures=0

fail() {
  echo "FAIL: $1" >&2
  failures=$((failures + 1))
}

mkdir -p "$tmp/app" "$tmp/bin"
awk '/VibarrLauncher" <<.EOF.$/ { on = 1; next } on && /^EOF$/ { exit } on' "$here/build_macos_installer.sh" \
  | sed "s#^export PATH=\"#export PATH=\"$tmp/bin:#" > "$tmp/app/VibarrLauncher"
grep -q "^export PATH=\"$tmp/bin:" "$tmp/app/VibarrLauncher" || { echo "FAIL: launcher text not found" >&2; exit 1; }

cat > "$tmp/app/vibarr" <<'STUB'
#!/bin/sh
{
  echo "folder from environment: ${VIBARR_CONFIG_DIR:-none}"
  for arg in "$@"; do echo "arg: $arg"; done
} > "$OUT.tmp"
mv "$OUT.tmp" "$OUT"
STUB
# Vibarr answers once it has been started.
printf '#!/bin/sh\n[ -f "$OUT" ]\n' > "$tmp/bin/curl"
printf '#!/bin/sh\nexit 0\n' > "$tmp/bin/open"
chmod 0755 "$tmp/app/vibarr" "$tmp/bin/curl" "$tmp/bin/open"

launch() {
  # usage: launch <name> [VAR=value]
  local name="$1"
  shift
  mkdir -p "$tmp/$name"
  env -u VIBARR_CONFIG_DIR HOME="$tmp/$name" OUT="$tmp/$name.out" "$@" sh "$tmp/app/VibarrLauncher"
}

# A folder named on the command line counts as the owner's own choice, and Vibarr would then suggest
# media and downloads folders beside it, inside the hidden Library folder.
launch plain
grep -q '^arg: --no-browser$' "$tmp/plain.out" || fail "the app does not start Vibarr"
if grep -q '^arg: --config-dir' "$tmp/plain.out"; then
  fail "the app presents the standard settings folder as the owner's own choice"
fi
[ -f "$tmp/plain/Library/Application Support/Vibarr/vibarr-app.log" ] || fail "the log is not in the standard settings folder"

launch chosen VIBARR_CONFIG_DIR="$tmp/my folder"
grep -qF "folder from environment: $tmp/my folder" "$tmp/chosen.out" || fail "a settings folder set by the owner is not passed on"

grep -q '<key>LSUIElement</key>' "$here/build_macos_installer.sh" || fail "Info.plist is missing LSUIElement (causes infinite bouncing Dock icon on macOS)"

if [ "$(uname -s)" = "Darwin" ] && command -v swiftc >/dev/null 2>&1; then
  swiftc -O -swift-version 5 -framework AppKit "$here/macos/VibarrMenuBar.swift" -o "$tmp/VibarrMenuBar" \
    || fail "VibarrMenuBar.swift failed to compile"
fi

if [ "$failures" -ne 0 ]; then
  echo "$failures test(s) failed" >&2
  exit 1
fi
echo "build_macos_installer_test: ok"
