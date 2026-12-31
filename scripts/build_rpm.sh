#!/usr/bin/env bash
# Builds RPM packages (vibarr-<version>-linux-x64.rpm and vibarr-<version>-linux-arm64.rpm)
# wrapping pre-built reproducible Linux binaries + deploy/vibarr.service + /etc/default/vibarr.
#
# Batch from OUT_DIR (default dist-release):
#   OUT_DIR=dist-release scripts/build_rpm.sh [version]
#
# Single target:
#   scripts/build_rpm.sh --version 1.2.3 --name linux-x64 --binary path/to/vibarr --out out.rpm
set -euo pipefail
umask 022
export LC_ALL=C TZ=UTC

root="$(cd "$(dirname "$0")/.." && pwd)"
version=""
name=""
binary_path=""
out_rpm=""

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
    --binary)
      binary_path="${2:?missing value for --binary}"
      shift 2
      ;;
    --out)
      out_rpm="${2:?missing value for --out}"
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

if ! command -v rpmbuild >/dev/null 2>&1; then
  echo "error: rpmbuild is required (on Ubuntu/Debian: sudo apt-get install -y rpm)" >&2
  exit 1
fi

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
export SOURCE_DATE_EPOCH="$epoch"

# RPM Version forbids hyphens; encode pre-release tags in Release while keeping output filename exact.
rpm_version="${version%%-*}"
if [[ "$version" == *-* ]]; then
  prerelease="${version#*-}"
  prerelease="${prerelease//-/.}"
  rpm_release="0.${prerelease}"
else
  rpm_release="1"
fi

map_rpm_arch() {
  case "$1" in
    linux-x64 | x86_64 | amd64) echo "x86_64" ;;
    linux-arm64 | aarch64 | arm64) echo "aarch64" ;;
    *)
      echo "error: unsupported RPM target \"$1\"" >&2
      exit 1
      ;;
  esac
}

build_one_rpm() {
  local target_label="$1"
  local bin_file="$2"
  local dest_file="$3"
  local rpm_arch
  rpm_arch="$(map_rpm_arch "$target_label")"

  if [ ! -f "$bin_file" ]; then
    echo "error: binary not found: $bin_file" >&2
    exit 1
  fi

  local work
  work="$(mktemp -d)"
  mkdir -p "$work/BUILD" "$work/RPMS" "$work/SOURCES" "$work/SPECS" "$work/SRPMS" "$work/STAGE"

  install -d -m 0755 "$work/STAGE/usr/bin"
  install -d -m 0755 "$work/STAGE/usr/lib/systemd/system"
  install -d -m 0755 "$work/STAGE/etc/default"
  install -d -m 0755 "$work/STAGE/etc/sysconfig"
  install -d -m 0755 "$work/STAGE/usr/share/doc/vibarr"

  install -m 0755 "$bin_file" "$work/STAGE/usr/bin/vibarr"
  install -m 0644 "$root/deploy/vibarr.service" "$work/STAGE/usr/lib/systemd/system/vibarr.service"
  install -m 0644 "$root/LICENSE" "$work/STAGE/usr/share/doc/vibarr/LICENSE"
  install -m 0644 "$root/README.md" "$work/STAGE/usr/share/doc/vibarr/README.md"
  install -m 0644 "$root/THIRD_PARTY_NOTICES.txt" "$work/STAGE/usr/share/doc/vibarr/THIRD_PARTY_NOTICES.txt"

  cat > "$work/STAGE/etc/default/vibarr" <<'EOF'
# Defaults for the Vibarr systemd service (/usr/lib/systemd/system/vibarr.service).
# 127.0.0.1: only this computer can connect. After creating the owner account, use 0.0.0.0 to let
# other devices on your network in, then run: sudo systemctl restart vibarr
VIBARR_HOST=127.0.0.1
#VIBARR_PORT=9705
EOF
  chmod 0644 "$work/STAGE/etc/default/vibarr"
  cat > "$work/STAGE/etc/sysconfig/vibarr" <<'EOF'
# Settings here win over the same settings in /etc/default/vibarr. Use only one of the two files.
EOF
  chmod 0644 "$work/STAGE/etc/sysconfig/vibarr"

  cat > "$work/SPECS/vibarr.spec" <<EOF
%global debug_package %{nil}
%global __os_install_post %{nil}
%global _build_id_links none
%global _binary_payload w9.gzdio

Name:           vibarr
Version:        ${rpm_version}
Release:        ${rpm_release}
Summary:        Single-binary self-hosted media automation platform
License:        GPL-3.0-only
URL:            https://vibarr.com
AutoReqProv:    no

%description
Vibarr is a fast, privacy-first, single-binary self-hosted media automation
platform with an embedded web interface, built-in Usenet and BitTorrent
downloaders, Queue Guard, Direct-Play Web Player, hardware-accelerated video
optimization, Live TV, and multi-user household permissions.

%install
rm -rf %{buildroot}
mkdir -p %{buildroot}
cp -a "${work}/STAGE/." %{buildroot}/

%post
if ! getent group vibarr >/dev/null 2>&1; then
    groupadd --system vibarr
fi
if ! getent passwd vibarr >/dev/null 2>&1; then
    useradd --system --gid vibarr --home-dir /var/lib/vibarr --no-create-home --shell /usr/sbin/nologin vibarr
fi
for grp in video render; do
    if getent group "\$grp" >/dev/null 2>&1; then
        usermod -aG "\$grp" vibarr >/dev/null 2>&1 || true
    fi
done
if [ ! -d /var/lib/vibarr ]; then
    install -d -m 0700 -o vibarr -g vibarr /var/lib/vibarr
else
    chown vibarr:vibarr /var/lib/vibarr >/dev/null 2>&1 || true
    chmod 0700 /var/lib/vibarr >/dev/null 2>&1 || true
fi
if [ ! -e /var/lib/vibarr-data ] && [ ! -L /var/lib/vibarr-data ]; then
    install -d -m 0755 -o vibarr -g vibarr /var/lib/vibarr-data
fi
if [ -d /run/systemd/system ] && command -v systemctl >/dev/null 2>&1; then
    systemctl daemon-reload >/dev/null 2>&1 || true
    if [ "\$1" -eq 1 ]; then
        systemctl enable --now vibarr.service >/dev/null 2>&1 || true
    elif [ "\$1" -ge 2 ]; then
        systemctl try-restart vibarr.service >/dev/null 2>&1 || true
    fi
fi
if [ "\$1" -eq 1 ] && grep -q '^VIBARR_HOST=127\.0\.0\.1' /etc/default/vibarr 2>/dev/null; then
    cat <<'NOTICE'
Vibarr only accepts connections from this computer until you allow other devices.
  1. Open http://localhost:9705 here and create the owner account. If this is a server without a
     screen, run this on your own computer first, then open the same address there:
       ssh -L 9705:127.0.0.1:9705 <user>@<this-server>
  2. To let other devices in, set VIBARR_HOST=0.0.0.0 in /etc/default/vibarr, then run:
       sudo systemctl restart vibarr
Log, with the one-time setup token the setup page asks for: sudo journalctl -u vibarr
NOTICE
fi

%preun
if [ "\$1" -eq 0 ] && [ -d /run/systemd/system ] && command -v systemctl >/dev/null 2>&1; then
    systemctl --no-reload disable --now vibarr.service >/dev/null 2>&1 || true
fi

%postun
if [ -d /run/systemd/system ] && command -v systemctl >/dev/null 2>&1; then
    systemctl daemon-reload >/dev/null 2>&1 || true
fi

%files
%defattr(-,root,root,-)
%attr(0755,root,root) /usr/bin/vibarr
%attr(0644,root,root) /usr/lib/systemd/system/vibarr.service
%config(noreplace) %attr(0600,root,root) /etc/default/vibarr
%config(noreplace) %attr(0600,root,root) /etc/sysconfig/vibarr
%dir /usr/share/doc/vibarr
%doc /usr/share/doc/vibarr/LICENSE
%doc /usr/share/doc/vibarr/README.md
%doc /usr/share/doc/vibarr/THIRD_PARTY_NOTICES.txt
EOF

  rpmbuild \
    --define "_topdir ${work}" \
    --define "use_source_date_epoch_as_buildtime 1" \
    --define "clamp_mtime_to_source_date_epoch 1" \
    --target "$rpm_arch" \
    -bb "$work/SPECS/vibarr.spec" >/dev/null

  local built_rpm
  built_rpm="$(find "$work/RPMS" -name '*.rpm' -type f | head -n 1)"
  if [ -z "$built_rpm" ] || [ ! -f "$built_rpm" ]; then
    echo "error: rpmbuild did not produce an RPM for ${target_label}" >&2
    rm -rf "$work"
    exit 1
  fi

  mkdir -p "$(dirname "$dest_file")"
  cp "$built_rpm" "$dest_file"
  rm -rf "$work"
}

if [ -n "$binary_path" ]; then
  if [ -z "$name" ]; then
    echo "error: --name <linux-x64|linux-arm64> is required with --binary" >&2
    exit 1
  fi
  if [ -z "$out_rpm" ]; then
    out_rpm="${OUT_DIR:-$root/dist-release}/vibarr-${version}-${name}.rpm"
  fi
  echo "packaging $(basename "$out_rpm")"
  build_one_rpm "$name" "$binary_path" "$out_rpm"
  exit 0
fi

out_dir="${OUT_DIR:-$root/dist-release}"
extract_work="$(mktemp -d)"
trap 'rm -rf "$extract_work"' EXIT

for target_name in linux-x64 linux-arm64; do
  tarball="$out_dir/vibarr-${version}-${target_name}.tar.gz"
  if [ ! -f "$tarball" ]; then
    echo "error: missing $tarball (build portable archives first or pass --binary)" >&2
    exit 1
  fi
  mkdir -p "$extract_work/$target_name"
  tar -C "$extract_work/$target_name" -xzf "$tarball"
  bin="$extract_work/$target_name/vibarr-${version}-${target_name}/vibarr"
  dest="$out_dir/vibarr-${version}-${target_name}.rpm"
  echo "packaging $(basename "$dest")"
  build_one_rpm "$target_name" "$bin" "$dest"
done
