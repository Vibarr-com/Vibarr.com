#!/usr/bin/env bash
# Unpacks one release download and checks that it reports its version, starts and answers.
#   scripts/smoke_test.sh linux-x64
#
# OUT_DIR=<folder> reads the downloads from there instead of dist-release/.
# SMOKE_PORT=<port> listens there instead of 19705.
set -euo pipefail

name="${1:?usage: smoke_test.sh <download name, for example linux-x64>}"
cd "$(dirname "$0")/.."
downloads="${OUT_DIR:-dist-release}"
port="${SMOKE_PORT:-19705}"

work="$(mktemp -d)"
server_pid=""
cleanup() {
  if [ -n "$server_pid" ]; then
    kill "$server_pid" 2>/dev/null || true
    wait "$server_pid" 2>/dev/null || true
  fi
  rm -rf "$work" 2>/dev/null || true
}
trap cleanup EXIT

archive="$(ls "$downloads"/vibarr-*-"${name}".* | head -n 1)"
case "$archive" in
  *.zip)
    if command -v unzip >/dev/null 2>&1; then
      unzip -q "$archive" -d "$work"
    elif command -v pwsh >/dev/null 2>&1; then
      pwsh -NoProfile -Command "Expand-Archive -LiteralPath '$(cygpath -w "$archive" 2>/dev/null || echo "$archive")' -DestinationPath '$(cygpath -w "$work" 2>/dev/null || echo "$work")' -Force"
    elif command -v powershell >/dev/null 2>&1; then
      powershell -NoProfile -Command "Expand-Archive -LiteralPath '$(cygpath -w "$archive" 2>/dev/null || echo "$archive")' -DestinationPath '$(cygpath -w "$work" 2>/dev/null || echo "$work")' -Force"
    else
      python3 -m zipfile -e "$archive" "$work"
    fi
    ;;
  *) tar -C "$work" -xzf "$archive" ;;
esac

binary="$(ls "$work"/vibarr-*/vibarr* | head -n 1)"
want="$(basename "$archive")"
want="${want#vibarr-}"
want="vibarr ${want%-"${name}".*}"
got="$("$binary" --version | tr -d '\r')"
echo "$got"
if [ "$got" != "$want" ]; then
  echo "error: the download reports \"${got}\", expected \"${want}\"" >&2
  exit 1
fi

if curl -fsS "http://127.0.0.1:${port}/api/v1/health" >/dev/null 2>&1; then
  echo "error: port ${port} is already answering before vibarr started" >&2
  exit 1
fi

"$binary" --host 127.0.0.1 --port "$port" --config-dir "$work/config" >"$work/server.log" 2>&1 &
server_pid=$!

for _ in $(seq 1 60); do
  if curl -fsS "http://127.0.0.1:${port}/api/v1/health" >/dev/null 2>&1; then
    if ! kill -0 "$server_pid" 2>/dev/null; then
      echo "error: port ${port} answered, but the started vibarr process exited" >&2
      break
    fi
    echo "vibarr answered on port ${port}"
    exit 0
  fi
  if ! kill -0 "$server_pid" 2>/dev/null; then
    break
  fi
  sleep 1
done

echo "vibarr did not answer; its log follows" >&2
cat "$work/server.log" >&2
exit 1
