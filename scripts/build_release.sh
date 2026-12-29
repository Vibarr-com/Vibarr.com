#!/usr/bin/env bash
# Builds every deterministic cross-platform release download: portable .tar.gz/.zip
# archives, reproducible Debian .deb packages, plus SHA256SUMS.txt.
# The web interface must already be built (cd frontend && npm ci && npm run build).
# Building the same source twice gives the same files, byte for byte.
#
#   scripts/build_release.sh            version comes from version.txt
#   scripts/build_release.sh 1.2.3      explicit version
#
# OUT_DIR=<folder> writes there instead of dist-release/.
set -euo pipefail
umask 022
export LC_ALL=C TZ=UTC
export PATH="${PATH}:${HOME:-}/.local/go/bin"

root="$(cd "$(dirname "$0")/.." && pwd)"
cd "$root"
version="${1:-$(tr -d ' \r\n' < version.txt)}"
version="${version#v}"
if ! [[ "$version" =~ ^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.]+)?$ ]]; then
  echo "error: \"${version}\" is not a version such as 1.2.3 or 1.2.3-rc.1" >&2
  exit 1
fi
out="${OUT_DIR:-dist-release}"

if ! ls internal/web/dist/assets/*.js >/dev/null 2>&1; then
  echo "error: the web interface is not built; run: cd frontend && npm ci && npm run build" >&2
  exit 1
fi

# goos/goarch/name used in the download's file name
targets=(
  "linux/amd64/linux-x64"
  "linux/arm64/linux-arm64"
  "linux/arm/linux-armv7"
  "darwin/arm64/macos-apple-silicon"
  "darwin/amd64/macos-intel"
  "windows/amd64/windows-x64"
  "windows/arm64/windows-arm64"
  "freebsd/amd64/freebsd-x64"
)

# Every file in every archive carries one fixed time: the commit's, or SOURCE_DATE_EPOCH when set.
epoch="${SOURCE_DATE_EPOCH:-$(git log -1 --format=%ct 2>/dev/null || true)}"
if ! [[ "$epoch" =~ ^[0-9]+$ ]] || [ "$epoch" -lt 315532800 ]; then
  epoch=315532800
fi
if date --version >/dev/null 2>&1; then
  stamp="$(date -u -d "@${epoch}" +%Y%m%d%H%M.%S)"
else
  stamp="$(date -u -r "${epoch}" +%Y%m%d%H%M.%S)"
fi
if tar --version 2>/dev/null | grep -q GNU; then
  tar_owner=(--owner=0 --group=0 --numeric-owner)
else
  tar_owner=(--uid 0 --gid 0 --uname "" --gname "")
fi

mkdir -p "$out"
rm -rf "$out/stage" "$out"/vibarr-*.tar.gz "$out"/vibarr-*.zip "$out"/vibarr-*.deb "$out/SHA256SUMS.txt"
ldflags="-s -w -X github.com/vibarr/vibarr/internal/config.Version=${version}"
expected="SHA256SUMS.txt"
sizes=""

for target in "${targets[@]}"; do
  IFS=/ read -r goos goarch name <<<"$target"
  folder="vibarr-${version}-${name}"
  stage="$out/stage/$folder"
  mkdir -p "$stage"
  binary="vibarr"
  if [ "$goos" = "windows" ]; then
    binary="vibarr.exe"
  fi
  echo "building ${name}"
  CGO_ENABLED=0 GOOS="$goos" GOARCH="$goarch" GOARM=7 \
    go build -trimpath -buildvcs=false -ldflags "$ldflags" -o "$stage/$binary" ./cmd/vibarr
  cp LICENSE README.md THIRD_PARTY_NOTICES.txt "$stage/"
  chmod 755 "$stage" "$stage/$binary"
  chmod 644 "$stage/LICENSE" "$stage/README.md" "$stage/THIRD_PARTY_NOTICES.txt"
  touch -t "$stamp" "$stage"/* "$stage"
  files=("$folder/LICENSE" "$folder/README.md" "$folder/THIRD_PARTY_NOTICES.txt" "$folder/$binary")
  if [ "$goos" = "windows" ]; then
    archive="${folder}.zip"
    (cd "$out/stage" && printf '%s\n' "${files[@]}" | zip -q -X -@ "../$archive")
  else
    archive="${folder}.tar.gz"
    tar -C "$out/stage" --format=ustar "${tar_owner[@]}" --no-recursion -cf - "$folder" "${files[@]}" \
      | gzip -9 -n > "$out/$archive"
  fi
  expected="${expected}"$'\n'"${archive}"
  sizes="${sizes}$(printf '%-26s %10d %10d' "$name" "$(wc -c < "$stage/$binary")" "$(wc -c < "$out/$archive")")"$'\n'

  if [ "$goos" = "linux" ]; then
    deb_file="${folder}.deb"
    echo "packaging ${deb_file}"
    SOURCE_DATE_EPOCH="$epoch" bash "$root/scripts/build_deb.sh" \
      --version "$version" \
      --name "$name" \
      --binary "$stage/$binary" \
      --out "$out/$deb_file"
    expected="${expected}"$'\n'"${deb_file}"
    sizes="${sizes}$(printf '%-26s %10d %10d' "${name} (.deb)" "$(wc -c < "$stage/$binary")" "$(wc -c < "$out/$deb_file")")"$'\n'
  fi
done

rm -rf "$out/stage"
cd "$out"
if command -v sha256sum >/dev/null 2>&1; then
  sha256sum vibarr-* > SHA256SUMS.txt
else
  shasum -a 256 vibarr-* > SHA256SUMS.txt
fi

# The folder is what gets published: it must hold the downloads and their checksums, nothing else.
actual="$(ls -A)"
if [ "$actual" != "$(sort <<<"$expected")" ]; then
  echo "error: ${out} does not hold exactly the release files:" >&2
  echo "$actual" >&2
  exit 1
fi

cat SHA256SUMS.txt
printf '\n%-26s %10s %10s\n%s' "download" "program" "archive" "$sizes"
