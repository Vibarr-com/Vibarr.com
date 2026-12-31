#!/usr/bin/env bash
# Builds deterministic, byte-for-byte reproducible Debian (.deb) packages on Linux or macOS
# without requiring dpkg-deb or fpm. Uses standard ar + tar + gzip with SOURCE_DATE_EPOCH.
#
# Single target:
#   scripts/build_deb.sh --version 1.2.3 --name linux-x64 --binary path/to/vibarr --out out.deb
#
# Batch from OUT_DIR (default dist-release):
#   OUT_DIR=dist-release scripts/build_deb.sh [version]
set -euo pipefail
umask 022
export LC_ALL=C TZ=UTC

root="$(cd "$(dirname "$0")/.." && pwd)"
version=""
name=""
deb_arch=""
binary_path=""
out_deb=""

while [ "$#" -gt 0 ]; do
  case "$1" in
    --version)
      version="${2:?missing value for --version}"
      shift 2
      ;;
    --name)
      name="${2:?missing value for --name}"
      shift 2
      ;;
    --arch)
      deb_arch="${2:?missing value for --arch}"
      shift 2
      ;;
    --binary)
      binary_path="${2:?missing value for --binary}"
      shift 2
      ;;
    --out)
      out_deb="${2:?missing value for --out}"
      shift 2
      ;;
    -*)
      echo "error: unknown option $1" >&2
      exit 1
      ;;
    *)
      if [ -z "$version" ]; then
        version="$1"
        shift
      else
        echo "error: unexpected argument $1" >&2
        exit 1
      fi
      ;;
  esac
done

if [ -z "$version" ]; then
  version="$(tr -d ' \r\n' < "$root/version.txt")"
fi
version="${version#v}"
if ! [[ "$version" =~ ^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.]+)?$ ]]; then
  echo "error: \"${version}\" is not a valid version such as 1.2.3 or 1.2.3-rc.1" >&2
  exit 1
fi

epoch="${SOURCE_DATE_EPOCH:-$(git -C "$root" log -1 --format=%ct 2>/dev/null || true)}"
if ! [[ "$epoch" =~ ^[0-9]+$ ]] || [ "$epoch" -lt 315532800 ]; then
  epoch=315532800
fi

map_arch() {
  case "$1" in
    linux-x64 | amd64 | x86_64) echo "amd64" ;;
    linux-arm64 | arm64 | aarch64) echo "arm64" ;;
    linux-armv7 | armhf | armv7l) echo "armhf" ;;
    *)
      echo "error: unsupported Debian target \"$1\"" >&2
      exit 1
      ;;
  esac
}

build_one_deb() {
  local pkg_version="$1"
  local arch="$2"
  local bin_file="$3"
  local dest_file="$4"

  if [ ! -f "$bin_file" ]; then
    echo "error: binary not found: $bin_file" >&2
    exit 1
  fi
  mkdir -p "$(dirname "$dest_file")"

  python3 - "$root" "$pkg_version" "$arch" "$bin_file" "$dest_file" "$epoch" <<'PY'
import gzip
import hashlib
import io
import os
import sys
import tarfile

root, version, arch, bin_path, out_path, epoch_str = sys.argv[1:7]
epoch = int(epoch_str)


def read_bytes(path: str) -> bytes:
    with open(path, "rb") as fh:
        return fh.read()


binary_bytes = read_bytes(bin_path)
service_bytes = read_bytes(os.path.join(root, "deploy", "vibarr.service"))
license_bytes = read_bytes(os.path.join(root, "LICENSE"))
readme_bytes = read_bytes(os.path.join(root, "README.md"))
notices_bytes = read_bytes(os.path.join(root, "THIRD_PARTY_NOTICES.txt"))

default_env = (
    "# Defaults for the Vibarr systemd service (/lib/systemd/system/vibarr.service).\n"
    "# 127.0.0.1: only this computer can connect. After creating the owner account, use 0.0.0.0 to let\n"
    "# other devices in, then run: sudo systemctl restart vibarr\n"
    "VIBARR_HOST=127.0.0.1\n"
    "VIBARR_PORT=9705\n"
    "VIBARR_CONFIG_DIR=/var/lib/vibarr\n"
    "VIBARR_NO_BROWSER=1\n"
).encode("utf-8")

data_files = [
    ("etc/default/vibarr", 0o600, default_env),
    ("lib/systemd/system/vibarr.service", 0o644, service_bytes),
    ("usr/bin/vibarr", 0o755, binary_bytes),
    ("usr/share/doc/vibarr/LICENSE", 0o644, license_bytes),
    ("usr/share/doc/vibarr/README.md", 0o644, readme_bytes),
    ("usr/share/doc/vibarr/THIRD_PARTY_NOTICES.txt", 0o644, notices_bytes),
]

data_dirs = [
    ".",
    "./etc",
    "./etc/default",
    "./lib",
    "./lib/systemd",
    "./lib/systemd/system",
    "./usr",
    "./usr/bin",
    "./usr/share",
    "./usr/share/doc",
    "./usr/share/doc/vibarr",
]


def make_tar_gz(dirs, files) -> bytes:
    raw = io.BytesIO()
    with gzip.GzipFile(filename="", mode="wb", fileobj=raw, compresslevel=9, mtime=epoch) as gz:
        with tarfile.open(mode="w", fileobj=gz, format=tarfile.GNU_FORMAT) as tf:
            for d in dirs:
                ti = tarfile.TarInfo(name=d if d == "." else d)
                ti.type = tarfile.DIRTYPE
                ti.mode = 0o755
                ti.uid = 0
                ti.gid = 0
                ti.uname = "root"
                ti.gname = "root"
                ti.mtime = epoch
                ti.size = 0
                tf.addfile(ti)
            for rel, mode, payload in files:
                name = rel if rel.startswith("./") else "./" + rel
                ti = tarfile.TarInfo(name=name)
                ti.type = tarfile.REGTYPE
                ti.mode = mode
                ti.uid = 0
                ti.gid = 0
                ti.uname = "root"
                ti.gname = "root"
                ti.mtime = epoch
                ti.size = len(payload)
                tf.addfile(ti, io.BytesIO(payload))
    return raw.getvalue()


total_bytes = sum(len(payload) for _, _, payload in data_files)
installed_kib = max(1, (total_bytes + 1023) // 1024)

deb_version = version.replace("-", "~", 1)
control_text = (
    f"Package: vibarr\n"
    f"Version: {deb_version}\n"
    f"Section: net\n"
    f"Priority: optional\n"
    f"Architecture: {arch}\n"
    f"Installed-Size: {installed_kib}\n"
    f"Maintainer: Vibarr Project <admin9705@vibarr.com>\n"
    f"Homepage: https://vibarr.com\n"
    f"Description: Single-binary self-hosted media automation platform\n"
    f" Vibarr is a fast, privacy-first, single-binary self-hosted media\n"
    f" automation platform with an embedded web interface, built-in Usenet\n"
    f" and BitTorrent downloaders, Queue Guard, Direct-Play Web Player,\n"
    f" hardware-accelerated video optimization, Live TV, and household RBAC.\n"
).encode("utf-8")

conffiles_text = b"/etc/default/vibarr\n"

md5_lines = []
for rel, _, payload in sorted(data_files, key=lambda item: item[0]):
    digest = hashlib.md5(payload).hexdigest()
    md5_lines.append(f"{digest}  {rel}\n")
md5sums_text = "".join(md5_lines).encode("utf-8")

postinst_text = (
    "#!/bin/sh\n"
    "set -e\n"
    "if [ \"$1\" = \"configure\" ]; then\n"
    "    if ! getent group vibarr >/dev/null 2>&1; then\n"
    "        groupadd --system vibarr\n"
    "    fi\n"
    "    if ! getent passwd vibarr >/dev/null 2>&1; then\n"
    "        useradd --system --gid vibarr --home-dir /var/lib/vibarr --no-create-home --shell /usr/sbin/nologin vibarr\n"
    "    fi\n"
    "    for grp in video render; do\n"
    "        if getent group \"$grp\" >/dev/null 2>&1; then\n"
    "            usermod -aG \"$grp\" vibarr >/dev/null 2>&1 || true\n"
    "        fi\n"
    "    done\n"
    "    if [ ! -d /var/lib/vibarr ]; then\n"
    "        install -d -m 0700 -o vibarr -g vibarr /var/lib/vibarr\n"
    "    else\n"
    "        chown vibarr:vibarr /var/lib/vibarr >/dev/null 2>&1 || true\n"
    "        chmod 0700 /var/lib/vibarr >/dev/null 2>&1 || true\n"
    "    fi\n"
    "    if [ ! -e /var/lib/vibarr-data ] && [ ! -L /var/lib/vibarr-data ]; then\n"
    "        install -d -m 0755 -o vibarr -g vibarr /var/lib/vibarr-data\n"
    "    fi\n"
    "    if [ -d /run/systemd/system ] && command -v systemctl >/dev/null 2>&1; then\n"
    "        systemctl daemon-reload >/dev/null 2>&1 || true\n"
    "        if [ -z \"$2\" ]; then\n"
    "            systemctl enable --now vibarr.service >/dev/null 2>&1 || true\n"
    "        elif systemctl is-enabled --quiet vibarr.service >/dev/null 2>&1; then\n"
    "            systemctl restart vibarr.service >/dev/null 2>&1 || true\n"
    "        else\n"
    "            systemctl try-restart vibarr.service >/dev/null 2>&1 || true\n"
    "        fi\n"
    "    fi\n"
    "    if grep -q '^VIBARR_HOST=127\\.0\\.0\\.1' /etc/default/vibarr 2>/dev/null; then\n"
    "        cat <<'EOF'\n"
    "Vibarr only accepts connections from this computer until you allow other devices.\n"
    "  1. Open http://localhost:9705 here and create the owner account. If this is a server without a\n"
    "     screen, run this on your own computer first, then open the same address there:\n"
    "       ssh -L 9705:127.0.0.1:9705 <user>@<this-server>\n"
    "  2. To let other devices in, set VIBARR_HOST=0.0.0.0 in /etc/default/vibarr, then run:\n"
    "       sudo systemctl restart vibarr\n"
    "Log, with the one-time setup token the setup page asks for: sudo journalctl -u vibarr\n"
    "EOF\n"
    "    fi\n"
    "fi\n"
    "exit 0\n"
).encode("utf-8")

prerm_text = (
    "#!/bin/sh\n"
    "set -e\n"
    "case \"$1\" in\n"
    "    remove|deconfigure)\n"
    "        if [ -d /run/systemd/system ] && command -v systemctl >/dev/null 2>&1; then\n"
    "            systemctl stop vibarr.service >/dev/null 2>&1 || true\n"
    "        fi\n"
    "        ;;\n"
    "esac\n"
    "exit 0\n"
).encode("utf-8")

postrm_text = (
    "#!/bin/sh\n"
    "set -e\n"
    "if [ \"$1\" = \"purge\" ]; then\n"
    "    rm -f /etc/systemd/system/multi-user.target.wants/vibarr.service\n"
    "fi\n"
    "if [ -d /run/systemd/system ] && command -v systemctl >/dev/null 2>&1; then\n"
    "    systemctl daemon-reload >/dev/null 2>&1 || true\n"
    "fi\n"
    "exit 0\n"
).encode("utf-8")

control_files = [
    ("./conffiles", 0o644, conffiles_text),
    ("./control", 0o644, control_text),
    ("./md5sums", 0o644, md5sums_text),
    ("./postinst", 0o755, postinst_text),
    ("./postrm", 0o755, postrm_text),
    ("./prerm", 0o755, prerm_text),
]

control_tar_gz = make_tar_gz(["."], control_files)
data_tar_gz = make_tar_gz(data_dirs, data_files)
debian_binary = b"2.0\n"


def ar_member(member_name: str, payload: bytes) -> bytes:
    if len(member_name) > 16:
        raise ValueError(f"ar member name too long: {member_name}")
    header = (
        f"{member_name:<16}"
        f"{epoch:<12d}"
        f"{0:<6d}"
        f"{0:<6d}"
        f"{'100644':<8}"
        f"{len(payload):<10d}"
        "`\n"
    ).encode("ascii")
    if len(header) != 60:
        raise AssertionError(f"invalid ar header size: {len(header)}")
    pad = b"\n" if (len(payload) % 2 == 1) else b""
    return header + payload + pad


deb_bytes = (
    b"!<arch>\n"
    + ar_member("debian-binary", debian_binary)
    + ar_member("control.tar.gz", control_tar_gz)
    + ar_member("data.tar.gz", data_tar_gz)
)

with open(out_path, "wb") as out_fh:
    out_fh.write(deb_bytes)
PY
}

if [ -n "$binary_path" ]; then
  if [ -z "$deb_arch" ]; then
    if [ -z "$name" ]; then
      echo "error: specify --arch or --name with --binary" >&2
      exit 1
    fi
    deb_arch="$(map_arch "$name")"
  else
    deb_arch="$(map_arch "$deb_arch")"
  fi
  if [ -z "$out_deb" ]; then
    label="${name:-linux-${deb_arch}}"
    out_deb="${OUT_DIR:-$root/dist-release}/vibarr-${version}-${label}.deb"
  fi
  build_one_deb "$version" "$deb_arch" "$binary_path" "$out_deb"
  exit 0
fi

out_dir="${OUT_DIR:-$root/dist-release}"
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

for target_name in linux-x64 linux-arm64 linux-armv7; do
  tarball="$out_dir/vibarr-${version}-${target_name}.tar.gz"
  if [ ! -f "$tarball" ]; then
    echo "error: missing $tarball (build portable archives first or pass --binary)" >&2
    exit 1
  fi
  extract_dir="$work/$target_name"
  mkdir -p "$extract_dir"
  tar -C "$extract_dir" -xzf "$tarball"
  extracted_bin="$extract_dir/vibarr-${version}-${target_name}/vibarr"
  arch="$(map_arch "$target_name")"
  dest="$out_dir/vibarr-${version}-${target_name}.deb"
  echo "packaging $(basename "$dest") (${arch})"
  build_one_deb "$version" "$arch" "$extracted_bin" "$dest"
done
