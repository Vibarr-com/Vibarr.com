#!/usr/bin/env bash
# Tests for scripts/build_rpm.sh: captures the generated spec with a stand-in rpmbuild and
# runs its install scriptlet against a scratch folder with recording stubs.
#   bash scripts/build_rpm_test.sh
set -euo pipefail

here="$(cd "$(dirname "$0")" && pwd)"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
failures=0

fail() {
  echo "FAIL: $1" >&2
  failures=$((failures + 1))
}

fake="$tmp/fake"
mkdir -p "$fake"
cat > "$fake/rpmbuild" <<'STUB'
#!/bin/sh
topdir=""
spec=""
while [ "$#" -gt 0 ]; do
  case "$1" in
    --define)
      case "$2" in _topdir\ *) topdir="${2#_topdir }" ;; esac
      shift 2
      ;;
    -bb)
      spec="$2"
      shift 2
      ;;
    *) shift ;;
  esac
done
cp "$spec" "$SPEC_OUT"
cp -R "$topdir/STAGE/etc" "$ETC_OUT"
mkdir -p "$topdir/RPMS/x86_64"
echo rpm > "$topdir/RPMS/x86_64/vibarr.rpm"
STUB
chmod 0755 "$fake/rpmbuild"

printf '#!/bin/sh\necho "vibarr 1.2.3"\n' > "$tmp/vibarr"
SPEC_OUT="$tmp/vibarr.spec" ETC_OUT="$tmp/etc" PATH="$fake:$PATH" SOURCE_DATE_EPOCH=1700000000 \
  bash "$here/build_rpm.sh" --version 1.2.3 --name linux-x64 --binary "$tmp/vibarr" --out "$tmp/vibarr.rpm" >/dev/null

section() {
  awk -v want="%$1" '/^%[a-z]+$/ || /^%files/ { on = ($0 == want); next } on' "$tmp/vibarr.spec"
}

stubs="$tmp/stubs"
mkdir -p "$stubs" "$tmp/run"
for cmd in systemctl groupadd useradd usermod chown; do
  printf '#!/bin/sh\necho "%s $*" >> "$CALLS"\nexit 0\n' "$cmd" > "$stubs/$cmd"
done
printf '#!/bin/sh\nexit 0\n' > "$stubs/getent"
chmod 0755 "$stubs"/*

run_section() {
  # usage: run_section <name> <count>; system paths are pointed at the scratch folder.
  section "$1" | sed -e "s#/run/systemd/system#$tmp/run#g" -e "s#/var/lib/vibarr#$tmp/state#g" \
    -e "s#/etc/default/vibarr#$tmp/etc/default/vibarr#g" \
    -e 's# -o vibarr -g vibarr##' > "$tmp/$1.sh"
  : > "$tmp/calls"
  CALLS="$tmp/calls" PATH="$stubs:$PATH" sh "$tmp/$1.sh" "$2"
}

run_section post 1 > "$tmp/fresh.out"
for hint in http://localhost:9705 "ssh -L 9705:127.0.0.1:9705" VIBARR_HOST=0.0.0.0 \
  "sudo systemctl restart vibarr" "sudo journalctl -u vibarr"; do
  grep -qF -- "$hint" "$tmp/fresh.out" || fail "the install message does not mention: $hint"
done
grep -q "^systemctl enable --now" "$tmp/calls" || fail "a fresh install does not enable and start the service"
[ -d "$tmp/state" ] || fail "a fresh install does not create the data folder"
mode="$(python3 -c 'import os,sys; print(oct(os.stat(sys.argv[1]).st_mode & 0o777))' "$tmp/state")"
[ "$mode" = "0o700" ] || fail "the data folder is not private (mode $mode)"
# Vibarr suggests its media and downloads folders inside this one, and the service may not create it.
[ -d "$tmp/state-data" ] || fail "a fresh install does not create the media and downloads folder"

# The service account owns the data folder, so root must not write through a link placed there.
echo "keep me" > "$tmp/state/vibarr.db"
rm -f "$tmp/state/.rpm-install"
ln -s "$tmp/outside" "$tmp/state/.rpm-install"
run_section post 2
[ ! -e "$tmp/outside" ] || fail "the install scriptlet wrote through a link inside the data folder"
if grep -Eq "^systemctl (enable|start|restart)" "$tmp/calls"; then
  fail "an upgrade turns a service back on that the admin switched off"
fi

run_section preun 0
run_section postun 0
[ -f "$tmp/state/vibarr.db" ] || fail "removing the package deleted user data"

grep -q '^%config(noreplace) .*/etc/sysconfig/vibarr$' "$tmp/vibarr.spec" || fail "an upgrade would replace the edited settings file"

# The service reads /etc/sysconfig/vibarr last, so an active line there would undo the owner's change
# in /etc/default/vibarr without a word.
if grep -q '^[A-Z]' "$tmp/etc/sysconfig/vibarr"; then
  fail "the second settings file overrides what the owner sets in the first"
fi
grep -q '^VIBARR_HOST=127\.0\.0\.1$' "$tmp/etc/default/vibarr" || fail "a fresh install does not default to 127.0.0.1"

# The settings files can hold the one-time setup token, so only root may read them.
for settings in /etc/default/vibarr /etc/sysconfig/vibarr; do
  grep -q "^%config(noreplace) %attr(0600,root,root) $settings\$" "$tmp/vibarr.spec" || fail "$settings is readable by every local user"
done

if [ "$failures" -ne 0 ]; then
  echo "$failures test(s) failed" >&2
  exit 1
fi
echo "build_rpm_test: ok"
