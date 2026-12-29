#!/usr/bin/env bash
# Tests for scripts/generate_version_json.sh.
#   bash scripts/generate_version_json_test.sh
set -euo pipefail

here="$(cd "$(dirname "$0")" && pwd)"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
failures=0
unset MIN_RECOMMENDED_VERSION SECURITY_UPDATE

expect() {
  # usage: expect <what> <minimum> <security> [VAR=value ...]
  local what="$1" minimum="$2" security="$3" got
  shift 3
  env PUBLISHED_AT=2026-01-02T03:04:05Z "$@" \
    bash "$here/generate_version_json.sh" 1.2.3 "$tmp/version.json"
  got="$(python3 -c 'import json,sys; d=json.load(open(sys.argv[1])); print(d["latest_version"], "[%s]" % d["min_recommended_version"], d["security_update"])' "$tmp/version.json")"
  if [ "$got" != "1.2.3 [$minimum] $security" ]; then
    echo "FAIL: $what: got $got" >&2
    failures=$((failures + 1))
  fi
}

# Every install below the minimum is told that the update is urgent.
tracked="$(tr -d ' \r\n' < "$here/min_recommended_version.txt")"
expect "an ordinary release raises no alarm" "${tracked#v}" False
expect "an empty minimum stays empty" "" False MIN_RECOMMENDED_VERSION=
expect "a given minimum is used" 1.2.2 True MIN_RECOMMENDED_VERSION=v1.2.2 SECURITY_UPDATE=true
if MIN_RECOMMENDED_VERSION=soon bash "$here/generate_version_json.sh" 1.2.3 "$tmp/version.json" 2>/dev/null; then
  echo "FAIL: a minimum that is not a version was accepted" >&2
  failures=$((failures + 1))
fi

if [ "$failures" -ne 0 ]; then
  echo "$failures test(s) failed" >&2
  exit 1
fi
echo "generate_version_json_test: ok"
