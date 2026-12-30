#!/usr/bin/env bash
# Tests for scripts/build_deb.sh: builds a package around a dummy binary and runs its
# maintainer scripts against a scratch folder with recording stubs.
#   bash scripts/build_deb_test.sh
set -euo pipefail

here="$(cd "$(dirname "$0")" && pwd)"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
failures=0

fail() {
  echo "FAIL: $1" >&2
  failures=$((failures + 1))
}

printf '#!/bin/sh\necho "vibarr 1.2.3"\n' > "$tmp/vibarr"
SOURCE_DATE_EPOCH=1700000000 bash "$here/build_deb.sh" --version 1.2.3 --name linux-x64 \
  --binary "$tmp/vibarr" --out "$tmp/vibarr.deb"

python3 - "$tmp/vibarr.deb" "$tmp/pkg" <<'PY'
import io
import os
import sys
import tarfile

deb, out = sys.argv[1:3]
raw = open(deb, "rb").read()
assert raw[:8] == b"!<arch>\n"
pos = 8
while pos < len(raw):
    name = raw[pos:pos + 16].decode().strip()
    size = int(raw[pos + 48:pos + 58].decode().strip())
    body = raw[pos + 60:pos + 60 + size]
    pos += 60 + size + (size % 2)
    if name.endswith(".tar.gz"):
        dest = os.path.join(out, name[:-len(".tar.gz")])
        os.makedirs(dest, exist_ok=True)
        with tarfile.open(fileobj=io.BytesIO(body), mode="r:gz") as tf:
            with open(os.path.join(dest, "LISTING"), "w") as listing:
                for member in tf.getmembers():
                    listing.write(f"{member.mode:04o} {member.uname} {member.name}\n")
                    if member.isfile():
                        target = os.path.join(dest, member.name)
                        os.makedirs(os.path.dirname(target), exist_ok=True)
                        with open(target, "wb") as fh:
                            fh.write(tf.extractfile(member).read())
PY

# Stubs record what the maintainer scripts ask the system to do.
stubs="$tmp/stubs"
mkdir -p "$stubs" "$tmp/run"
for cmd in groupadd useradd usermod chown; do
  printf '#!/bin/sh\necho "%s $*" >> "$CALLS"\nexit 0\n' "$cmd" > "$stubs/$cmd"
done
cat > "$stubs/systemctl" <<'STUB'
#!/bin/sh
echo "systemctl $*" >> "$CALLS"
case "$*" in
  *is-enabled*) [ "${SERVICE_ENABLED:-0}" = 1 ] ;;
esac
STUB
printf '#!/bin/sh\nexit 0\n' > "$stubs/getent"
chmod 0755 "$stubs"/*

run_script() {
  # usage: run_script <name> <args...>; system paths are pointed at the scratch folder.
  local script="$1"
  shift
  sed -e "s#/run/systemd/system#$tmp/run#g" -e "s#/var/lib/vibarr#$tmp/state#g" \
    -e "s#/etc/systemd/system#$tmp/etc-systemd#g" \
    -e "/grep/s#/etc/default/vibarr#$tmp/settings#g" \
    -e 's# -o vibarr -g vibarr##' "$tmp/pkg/control/$script" > "$tmp/$script"
  : > "$tmp/calls"
  CALLS="$tmp/calls" PATH="$stubs:$PATH" sh "$tmp/$script" "$@"
}

# The service starts at once with no owner account, so it must not be reachable from other devices yet.
cp "$tmp/pkg/data/etc/default/vibarr" "$tmp/settings"
grep -q "^VIBARR_HOST=127.0.0.1$" "$tmp/settings" || fail "a fresh install lets any device on the network create the owner account"

run_script postinst configure "" > "$tmp/fresh.out"
for hint in http://localhost:9705 "ssh -L 9705:127.0.0.1:9705" VIBARR_HOST=0.0.0.0 /etc/default/vibarr \
  "sudo systemctl restart vibarr" "sudo journalctl -u vibarr"; do
  grep -qF -- "$hint" "$tmp/fresh.out" || fail "the install message does not mention: $hint"
done
grep -q "^systemctl enable" "$tmp/calls" || fail "a fresh install does not enable the service"
grep -Eq "^systemctl (enable --now|start|restart)" "$tmp/calls" || fail "a fresh install does not start the service"
[ -d "$tmp/state" ] || fail "a fresh install does not create the data folder"
mode="$(python3 -c 'import os,sys; print(oct(os.stat(sys.argv[1]).st_mode & 0o777))' "$tmp/state")"
[ "$mode" = "0o700" ] || fail "the data folder is not private (mode $mode)"
# Vibarr suggests its media and downloads folders inside this one, and the service may not create it.
[ -d "$tmp/state-data" ] || fail "a fresh install does not create the media and downloads folder"

echo "keep me" > "$tmp/state/vibarr.db"
printf 'VIBARR_HOST=0.0.0.0\n' > "$tmp/settings"
run_script postinst configure 1.2.2 > "$tmp/upgrade.out"
[ ! -s "$tmp/upgrade.out" ] || fail "an upgrade says other devices cannot connect although the admin allowed them"
if grep -Eq "^systemctl (enable|start|restart)" "$tmp/calls"; then
  fail "an upgrade turns a service back on that the admin switched off: $(tr '\n' ';' < "$tmp/calls")"
fi
grep -q "^systemctl try-restart" "$tmp/calls" || fail "an upgrade does not restart a running service"

run_script prerm remove
grep -q "^systemctl stop" "$tmp/calls" || fail "removing the package leaves the service running"
if grep -q "^systemctl .*disable" "$tmp/calls"; then
  fail "removing the package forgets that the service was enabled"
fi
run_script postrm remove
SERVICE_ENABLED=1 run_script postinst configure 1.2.3
grep -q "^systemctl restart" "$tmp/calls" || fail "installing again after a removal leaves an enabled service stopped"

mkdir -p "$tmp/etc-systemd/multi-user.target.wants"
ln -s /nonexistent "$tmp/etc-systemd/multi-user.target.wants/vibarr.service"
run_script prerm remove
run_script postrm purge
[ ! -L "$tmp/etc-systemd/multi-user.target.wants/vibarr.service" ] || fail "purging the package leaves the service enabled"
[ -f "$tmp/state/vibarr.db" ] || fail "removing the package deleted user data"

grep -q "^0755 root ./usr/bin/vibarr$" "$tmp/pkg/data/LISTING" || fail "the binary is not root-owned 0755"
# The settings file can hold the one-time setup token, so only root may read it.
grep -q "^0600 root ./etc/default/vibarr$" "$tmp/pkg/data/LISTING" || fail "the settings file is readable by every local user"
grep -q "^User=vibarr$" "$tmp/pkg/data/lib/systemd/system/vibarr.service" || fail "the service does not run as the vibarr user"

if [ "$failures" -ne 0 ]; then
  echo "$failures test(s) failed" >&2
  exit 1
fi
echo "build_deb_test: ok"
