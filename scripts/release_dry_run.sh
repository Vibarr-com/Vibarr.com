#!/usr/bin/env bash
# Rehearses a release on this machine. Nothing is published, pushed or tagged.
# It builds every download (portable .tar.gz/.zip archives and Debian .deb packages) twice
# and checks that both builds are byte for byte the same, that the checksums match, that
# each archive and .deb holds the expected files and nothing else, and that the download
# for this machine reports its version and starts.
# The web interface must already be built (cd frontend && npm ci && npm run build).
#
#   scripts/release_dry_run.sh            version comes from version.txt
#   scripts/release_dry_run.sh 1.2.3      explicit version
#
# OUT_DIR=<folder> keeps the downloads there; without it they are deleted at the end.
# SMOKE_PORT=<port> is where the start check listens (default 19705).
set -euo pipefail
export LC_ALL=C

root="$(cd "$(dirname "$0")/.." && pwd)"
version="${1:-$(tr -d ' \r\n' < "$root/version.txt")}"
version="${version#v}"

work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
first="${OUT_DIR:-$work/first}"
case "$first" in
  /*) ;;
  *) first="$root/$first" ;;
esac
second="$work/second"

checksums() {
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$@"
  else
    shasum -a 256 "$@"
  fi
}

verify_deb_contents() {
  local deb_path="$1"
  local expected_ver="$2"
  python3 - "$deb_path" "$expected_ver" <<'PY'
import io
import os
import sys
import tarfile

deb_path, expected_ver = sys.argv[1:3]
base = os.path.basename(deb_path)
if base.endswith("-linux-x64.deb"):
    want_arch = "amd64"
elif base.endswith("-linux-arm64.deb"):
    want_arch = "arm64"
elif base.endswith("-linux-armv7.deb"):
    want_arch = "armhf"
else:
    raise SystemExit(f"unexpected deb filename: {base}")

raw = open(deb_path, "rb").read()
if not raw.startswith(b"!<arch>\n"):
    raise SystemExit(f"{base}: missing ar magic")

pos = 8
members = []
payloads = {}
while pos < len(raw):
    if pos + 60 > len(raw):
        raise SystemExit(f"{base}: truncated ar header")
    hdr = raw[pos : pos + 60]
    if hdr[58:60] != b"`\n":
        raise SystemExit(f"{base}: invalid ar header trailer")
    name = hdr[0:16].decode("ascii").strip().rstrip("/")
    size = int(hdr[48:58].decode("ascii").strip())
    pos += 60
    data = raw[pos : pos + size]
    if len(data) != size:
        raise SystemExit(f"{base}: truncated ar payload for {name}")
    members.append(name)
    payloads[name] = data
    pos += size + (size % 2)

if members != ["debian-binary", "control.tar.gz", "data.tar.gz"]:
    raise SystemExit(f"{base}: unexpected ar members {members}")
if payloads["debian-binary"] != b"2.0\n":
    raise SystemExit(f"{base}: unexpected debian-binary version")

with tarfile.open(fileobj=io.BytesIO(payloads["control.tar.gz"]), mode="r:gz") as ctf:
    cnames = sorted(m.name for m in ctf.getmembers() if m.isfile())
    want_ctrl = sorted(["./conffiles", "./control", "./md5sums", "./postinst", "./postrm", "./prerm"])
    if cnames != want_ctrl:
        raise SystemExit(f"{base}: unexpected control files {cnames}")
    ctrl = ctf.extractfile("./control").read().decode("utf-8")
    if f"Package: vibarr\n" not in ctrl or f"Version: {expected_ver}\n" not in ctrl or f"Architecture: {want_arch}\n" not in ctrl:
        raise SystemExit(f"{base}: control metadata mismatch:\n{ctrl}")

with tarfile.open(fileobj=io.BytesIO(payloads["data.tar.gz"]), mode="r:gz") as dtf:
    dnames = sorted(m.name for m in dtf.getmembers() if m.isfile())
    want_data = sorted([
        "./etc/default/vibarr",
        "./lib/systemd/system/vibarr.service",
        "./usr/bin/vibarr",
        "./usr/share/doc/vibarr/LICENSE",
        "./usr/share/doc/vibarr/README.md",
        "./usr/share/doc/vibarr/THIRD_PARTY_NOTICES.txt",
    ])
    if dnames != want_data:
        raise SystemExit(f"{base}: unexpected data files {dnames}")
    bin_info = dtf.getmember("./usr/bin/vibarr")
    if (bin_info.mode & 0o777) != 0o755 or bin_info.size <= 0:
        raise SystemExit(f"{base}: /usr/bin/vibarr invalid mode/size")
PY
}

echo "== first build"
OUT_DIR="$first" bash "$root/scripts/build_release.sh" "$version"
echo
echo "== second build"
OUT_DIR="$second" bash "$root/scripts/build_release.sh" "$version" >/dev/null

echo "== both builds are the same"
if ! diff "$first/SHA256SUMS.txt" "$second/SHA256SUMS.txt"; then
  echo "error: building twice gave different files" >&2
  exit 1
fi
echo "yes"

echo "== checksums"
(cd "$first" && checksums -c SHA256SUMS.txt)

echo "== archive contents"
count=0
for archive in "$first"/vibarr-*; do
  base="$(basename "$archive")"
  case "$base" in
    *.zip)
      folder="${base%.zip}"
      program="vibarr.exe"
      listing="$(unzip -Z1 "$archive")"
      listing="$(sed 's|/$||' <<<"$listing" | grep -vx "$folder" | sort)"
      want="$(printf '%s\n' "$folder/LICENSE" "$folder/README.md" "$folder/THIRD_PARTY_NOTICES.txt" "$folder/$program" | sort)"
      if [ "$listing" != "$want" ]; then
        echo "error: ${base} does not hold exactly the program and its documents:" >&2
        echo "$listing" >&2
        exit 1
      fi
      ;;
    *.tar.gz)
      folder="${base%.tar.gz}"
      program="vibarr"
      listing="$(tar -tzf "$archive")"
      listing="$(sed 's|/$||' <<<"$listing" | grep -vx "$folder" | sort)"
      want="$(printf '%s\n' "$folder/LICENSE" "$folder/README.md" "$folder/THIRD_PARTY_NOTICES.txt" "$folder/$program" | sort)"
      if [ "$listing" != "$want" ]; then
        echo "error: ${base} does not hold exactly the program and its documents:" >&2
        echo "$listing" >&2
        exit 1
      fi
      ;;
    *.deb)
      verify_deb_contents "$archive" "$version"
      ;;
    *)
      echo "error: ${base} is not a release download" >&2
      exit 1
      ;;
  esac
  echo "${base}: ok"
  count=$((count + 1))
done
if [ "$count" -ne "$(grep -c . "$first/SHA256SUMS.txt")" ]; then
  echo "error: SHA256SUMS.txt does not list every download" >&2
  exit 1
fi

echo "== the download for this machine starts"
case "$(uname -s)-$(uname -m)" in
  Linux-x86_64) host="linux-x64" ;;
  Linux-aarch64 | Linux-arm64) host="linux-arm64" ;;
  Linux-armv7*) host="linux-armv7" ;;
  Darwin-arm64) host="macos-apple-silicon" ;;
  Darwin-x86_64) host="macos-intel" ;;
  FreeBSD-amd64) host="freebsd-x64" ;;
  MINGW*-x86_64 | MSYS*-x86_64) host="windows-x64" ;;
  *) host="" ;;
esac
if [ -n "$host" ]; then
  portable="$work/portable"
  mkdir -p "$portable"
  for f in "$first"/*.tar.gz "$first"/*.zip; do
    [ -e "$f" ] && ln -s "$f" "$portable/$(basename "$f")"
  done
  OUT_DIR="$portable" bash "$root/scripts/smoke_test.sh" "$host"
else
  echo "skipped: no download matches $(uname -s) $(uname -m)"
fi

echo
echo "The dry run passed. Nothing was published."
