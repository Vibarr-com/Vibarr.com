#!/usr/bin/env python3
"""Bump Vibarr version across version.txt, manifest.json, frontend/package.json and its lockfile.

Usage:
    python3 scripts/bump_version.py patch   # 0.0.1 -> 0.0.2
    python3 scripts/bump_version.py minor   # 0.0.x -> 0.1.0
    python3 scripts/bump_version.py major   # 0.x.y -> 1.0.0
    python3 scripts/bump_version.py 0.2.0   # explicit version
"""

from datetime import datetime, timezone
import json
from pathlib import Path
import re
import sys


ROOT = Path(__file__).resolve().parent.parent
VERSION_FILE = ROOT / "version.txt"
MANIFEST_FILE = ROOT / "manifest.json"
PKG_FILE = ROOT / "frontend" / "package.json"
PKG_LOCK_FILE = ROOT / "frontend" / "package-lock.json"
GO_CONFIG_FILE = ROOT / "internal" / "config" / "config.go"
SEMVER_RE = re.compile(r"^(\d+)\.(\d+)\.(\d+)$")


def read_version() -> tuple[int, int, int]:
    raw = VERSION_FILE.read_text(encoding="utf-8").strip()
    m = SEMVER_RE.match(raw)
    if not m:
        raise ValueError(f"Invalid version in {VERSION_FILE}: {raw!r}")
    return int(m.group(1)), int(m.group(2)), int(m.group(3))


def main() -> int:
    if len(sys.argv) != 2:
        print(__doc__.strip())
        return 1

    arg = sys.argv[1].strip()
    major, minor, patch = read_version()

    if arg == "patch":
        new_ver = f"{major}.{minor}.{patch + 1}"
    elif arg == "minor":
        new_ver = f"{major}.{minor + 1}.0"
    elif arg == "major":
        new_ver = f"{major + 1}.0.0"
    elif SEMVER_RE.match(arg):
        new_ver = arg
    else:
        print(f"Unsupported bump target: {arg!r}")
        return 1

    VERSION_FILE.write_text(new_ver + "\n", encoding="utf-8")

    for path in (MANIFEST_FILE, PKG_FILE):
        if path.exists():
            data = json.loads(path.read_text(encoding="utf-8"))
            data["version"] = new_ver
            if path == MANIFEST_FILE:
                data["updated"] = datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")
            path.write_text(json.dumps(data, indent=2) + "\n", encoding="utf-8")

    if PKG_LOCK_FILE.exists():
        lock_src = PKG_LOCK_FILE.read_text(encoding="utf-8")
        data = json.loads(lock_src)
        data["version"] = new_ver
        if "" in data.get("packages", {}):
            data["packages"][""]["version"] = new_ver
        PKG_LOCK_FILE.write_text(json.dumps(data, indent=2, ensure_ascii=False) + "\n", encoding="utf-8")

    if GO_CONFIG_FILE.exists():
        go_src = GO_CONFIG_FILE.read_text(encoding="utf-8")
        go_src = re.sub(r'var Version = "[^"]+"', f'var Version = "{new_ver}"', go_src, count=1)
        GO_CONFIG_FILE.write_text(go_src, encoding="utf-8")

    print(f"Bumped Vibarr version: {major}.{minor}.{patch} -> {new_ver}")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
