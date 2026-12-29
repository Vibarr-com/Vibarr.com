#!/usr/bin/env bash
# Generates version.json matching the centralized Vibarr update-checker schema
# (suitable for vibarr.com/version.json and GitHub Release assets).
#
#   scripts/generate_version_json.sh <version> [out_path]
#
# Installs older than the version in scripts/min_recommended_version.txt see the update as an urgent
# security update. Leave that file empty for ordinary releases; before a security release, write
# the first safe version in it.
set -euo pipefail
umask 022
export LC_ALL=C TZ=UTC

root="$(cd "$(dirname "$0")/.." && pwd)"
version="${1:-$(tr -d ' \r\n' < "$root/version.txt")}"
version="${version#v}"
if ! [[ "$version" =~ ^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.]+)?$ ]]; then
  echo "error: \"${version}\" is not a valid version such as 1.2.3 or 1.2.3-rc.1" >&2
  exit 1
fi

out_path="${2:-${OUT_DIR:-$root/dist-release}/version.json}"
if [ -d "$out_path" ]; then
  out_path="${out_path%/}/version.json"
fi
mkdir -p "$(dirname "$out_path")"

min_recommended="${MIN_RECOMMENDED_VERSION-$(tr -d ' \r\n' < "$root/scripts/min_recommended_version.txt")}"
min_recommended="${min_recommended#v}"
if [ -n "$min_recommended" ] && ! [[ "$min_recommended" =~ ^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.]+)?$ ]]; then
  echo "error: the minimum version \"${min_recommended}\" is not a valid version such as 1.2.3" >&2
  exit 1
fi
security_update="${SECURITY_UPDATE:-false}"
repo="${RELEASE_REPO:-Vibarr-com/Vibarr.com}"
release_url="${RELEASE_URL:-https://github.com/${repo}/releases/tag/v${version}}"
release_notes_url="${RELEASE_NOTES_URL:-https://github.com/${repo}/releases/tag/v${version}}"
summary="${RELEASE_SUMMARY:-Vibarr ${version} is available.}"

if [ -n "${PUBLISHED_AT:-}" ]; then
  published_at="$PUBLISHED_AT"
else
  epoch="${SOURCE_DATE_EPOCH:-$(git -C "$root" log -1 --format=%ct 2>/dev/null || true)}"
  if [[ "$epoch" =~ ^[0-9]+$ ]] && [ "$epoch" -ge 315532800 ]; then
    published_at="$(python3 -c 'import datetime, sys; print(datetime.datetime.fromtimestamp(int(sys.argv[1]), datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"))' "$epoch")"
  else
    published_at="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
  fi
fi

python3 - "$out_path" "$version" "$min_recommended" "$security_update" "$published_at" "$release_url" "$release_notes_url" "$summary" <<'PY'
import json
import sys

out_path, latest, min_rec, sec_raw, pub_at, rel_url, notes_url, summary = sys.argv[1:9]
sec_bool = sec_raw.strip().lower() in ("1", "true", "yes", "on")

doc = {
    "latest_version": latest,
    "min_recommended_version": min_rec,
    "security_update": sec_bool,
    "published_at": pub_at,
    "release_url": rel_url,
    "release_notes_url": notes_url,
    "summary": summary,
}

with open(out_path, "w", encoding="utf-8", newline="\n") as fh:
    json.dump(doc, fh, indent=2)
    fh.write("\n")
PY
