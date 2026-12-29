#!/bin/sh
# Tests for scripts/install.sh. Runs offline against a local fake release.
#   sh scripts/install_test.sh
set -eu

here="$(cd "$(dirname "$0")" && pwd)"
installer="$here/install.sh"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
failures=0

fail() {
  echo "FAIL: $1" >&2
  failures=$((failures + 1))
}

sha256_of() {
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$1" | awk '{print $1}'
  else
    shasum -a 256 "$1" | awk '{print $1}'
  fi
}

# A fake release for linux-x64 served from a local folder.
release="$tmp/release"
pkg="vibarr-1.2.3-linux-x64"
mkdir -p "$release/$pkg"
printf '#!/bin/sh\necho "vibarr 1.2.3"\n' > "$release/$pkg/vibarr"
chmod 0755 "$release/$pkg/vibarr"
tar -C "$release" -czf "$release/$pkg.tar.gz" "$pkg"
good_sha="$(sha256_of "$release/$pkg.tar.gz")"

# Stubs: a fixed platform, and a sudo that only records that it was called.
stubs="$tmp/stubs"
mkdir -p "$stubs"
cat > "$stubs/uname" <<'STUB'
#!/bin/sh
case "${1:-}" in
  -m) echo x86_64 ;;
  *) echo Linux ;;
esac
STUB
cat > "$stubs/sudo" <<'STUB'
#!/bin/sh
echo "sudo $*" >> "$SUDO_LOG"
exit 1
STUB
chmod 0755 "$stubs/uname" "$stubs/sudo"

run_installer() {
  # usage: run_installer <home> [installer args...]
  home="$1"
  shift
  mkdir -p "$home"
  HOME="$home" PATH="$stubs:$PATH" SUDO_LOG="$tmp/sudo.log" \
    VIBARR_VERSION=1.2.3 VIBARR_DOWNLOAD_BASE="file://$release" \
    sh "$installer" "$@"
}

write_sums() {
  printf '%s  %s\n' "$1" "$pkg.tar.gz" > "$release/SHA256SUMS.txt"
}

test_installs_verified_binary() {
  write_sums "$good_sha"
  home="$tmp/home-ok"
  mkdir -p "$home/bin"
  run_installer "$home" --install-dir "$home/bin" > "$tmp/out.txt" 2>&1 || fail "install with a good checksum failed"
  [ -x "$home/bin/vibarr" ] || fail "binary was not installed"
  grep -q "Verified SHA-256" "$tmp/out.txt" || fail "checksum was not reported as verified"
}

test_wrong_checksum_installs_nothing() {
  write_sums "0000000000000000000000000000000000000000000000000000000000000000"
  home="$tmp/home-bad"
  mkdir -p "$home/bin"
  if run_installer "$home" --install-dir "$home/bin" > "$tmp/out.txt" 2>&1; then
    fail "install succeeded with a wrong checksum"
  fi
  [ ! -e "$home/bin/vibarr" ] || fail "binary installed despite a wrong checksum"
}

test_missing_checksum_file_installs_nothing() {
  rm -f "$release/SHA256SUMS.txt"
  home="$tmp/home-nosums"
  mkdir -p "$home/bin"
  if run_installer "$home" --install-dir "$home/bin" > "$tmp/out.txt" 2>&1; then
    fail "install succeeded without a checksum file"
  fi
  [ ! -e "$home/bin/vibarr" ] || fail "binary installed without a checksum file"
}

test_unlisted_archive_installs_nothing() {
  printf '%s  %s\n' "$good_sha" "some-other-file.tar.gz" > "$release/SHA256SUMS.txt"
  home="$tmp/home-unlisted"
  mkdir -p "$home/bin"
  if run_installer "$home" --install-dir "$home/bin" > "$tmp/out.txt" 2>&1; then
    fail "install succeeded although the archive is not in the checksum file"
  fi
  [ ! -e "$home/bin/vibarr" ] || fail "binary installed although the archive is not in the checksum file"
}

test_new_folder_in_home_needs_no_sudo() {
  [ "$(id -u)" -ne 0 ] || return 0
  write_sums "$good_sha"
  home="$tmp/home-newdir"
  rm -f "$tmp/sudo.log"
  run_installer "$home" --install-dir "$home/apps/bin" > "$tmp/out.txt" 2>&1 || fail "install into a new folder in the home folder failed"
  [ -x "$home/apps/bin/vibarr" ] || fail "binary was not installed into the new folder"
  [ ! -e "$tmp/sudo.log" ] || fail "sudo was used for a folder the user can create"
}

test_cut_off_download_does_nothing() {
  write_sums "$good_sha"
  total="$(wc -l < "$installer" | tr -d ' ')"
  for keep in 60 100 120 140 $((total - 1)); do
    home="$tmp/home-cut-$keep"
    mkdir -p "$home/bin"
    head -n "$keep" "$installer" | HOME="$home" PATH="$stubs:$PATH" SUDO_LOG="$tmp/sudo.log" \
      VIBARR_VERSION=1.2.3 VIBARR_DOWNLOAD_BASE="file://$release" VIBARR_INSTALL_DIR="$home/bin" \
      sh > "$tmp/out.txt" 2>&1 || true
    if grep -q "Downloading" "$tmp/out.txt" || [ -e "$home/bin/vibarr" ]; then
      fail "a script cut off after $keep lines still ran"
    fi
  done
}

test_installs_verified_binary
test_wrong_checksum_installs_nothing
test_missing_checksum_file_installs_nothing
test_unlisted_archive_installs_nothing
test_new_folder_in_home_needs_no_sudo
test_cut_off_download_does_nothing

if [ "$failures" -ne 0 ]; then
  echo "$failures test(s) failed" >&2
  exit 1
fi
echo "install_test: ok"
