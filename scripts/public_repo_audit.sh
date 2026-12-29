#!/usr/bin/env bash
# Automated pre-publish and CI guard for the public Vibarr repository.
# Scans all git-tracked files for private keys, API tokens, databases/secrets,
# personal machine paths, internal note filenames, and unapproved references.
set -euo pipefail
export LC_ALL=C

root="$(cd "$(dirname "$0")/.." && pwd)"
cd "$root"

python3 - "$@" <<'PY'
import os
import re
import subprocess
import sys

cmd = ["git", "ls-files", "-z"]
if "--all" in sys.argv[1:]:
    cmd = ["git", "ls-files", "-z", "--cached", "--others", "--exclude-standard"]
files_raw = subprocess.check_output(cmd).decode("utf-8", errors="surrogateescape")
tracked_files = sorted(set(f for f in files_raw.split("\0") if f))

errors = []

# 1. Forbidden secret/database/certificate file extensions (outside synthetic */testdata/* fixtures)
forbidden_ext_re = re.compile(
    r"(^|/)\.env(\..+)?$|\.(db|db-wal|db-shm|sqlite|sqlite3|pem|p12|pfx|vbrbak|decstream)$",
    re.IGNORECASE,
)

# 2. Internal planning / note markdown filenames that must never enter the public repo
forbidden_note_re = re.compile(
    r"(^|/)([c]laude|[a]gents|[g]emini|[c]opilot|[c]ursor|overnight_log|takeover|mission|memory)\.md$"
    r"|(^|/)[^/]*([a]udit|[r]oadmap|[h]andoff)[^/]*\.md$",
    re.IGNORECASE,
)

# 3. Secret keys & live credentials
secret_patterns = [
    ("private key block", re.compile(r"-----BEGIN [A-Z0-9 ]*PRIVATE [K]EY-----")),
    ("GitHub token", re.compile(r"\b(gh[pousr]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,})\b")),
    ("AWS access key ID", re.compile(r"\bAKIA[0-9A-Z]{16}\b")),
    ("Slack token", re.compile(r"\bxox[baprs]-[A-Za-z0-9-]{10,}\b")),
    ("Stripe live secret key", re.compile(r"\b[sr]k_live_[A-Za-z0-9]{16,}\b")),
]

# 4. Personal machine paths
users_path_re = re.compile(r"/[U]sers/")
volumes_path_re = re.compile(r"/[V]olumes/(?!Media\b)")

# 5. Clean-room rules (competitor & AI/tool references)
banned_competitor_re = re.compile(r"\b([c]leanuparr|[t]darr|[p]lexguide)\b", re.IGNORECASE)
legacy_project_re = re.compile(r"\b[h]untarr\b", re.IGNORECASE)
issue_ref_re = re.compile(
    r"\b(SABnzbd|NZBGet|qBittorrent|Transmission|Sonarr|Radarr|Prowlarr|Jellyfin|Plex|Overseerr|Bazarr) ?#[0-9]+"
)
coauthor_re = re.compile(r"[C]o-Authored-By:", re.IGNORECASE)
ai_model_re = re.compile(
    r"\b([a]nthropic|[c]laude|[c]hatgpt|[o]penai|[g]emini|[c]odex|[c]opilot|[d]eepseek)\b",
    re.IGNORECASE,
)

legacy_project_allowed = {"frontend/src/components/SetupWizard.svelte"}
ai_client_allowed = {"frontend/src/components/settings/McpSettings.svelte"}


def is_locale_file(path: str) -> bool:
    return path.startswith("frontend/src/lib/locales/") and path.endswith(".js")


for path in tracked_files:
    is_testdata = "/testdata/" in ("/" + path)
    if path.endswith(".env.example"):
        pass
    elif forbidden_ext_re.search(path) and not is_testdata:
        errors.append(f"{path}: forbidden tracked secret/database/archive file")

    if forbidden_note_re.search(path):
        errors.append(f"{path}: internal note/planning document must not be tracked")

    if path == "scripts/public_repo_audit.sh" or not os.path.isfile(path):
        continue

    try:
        raw = open(path, "rb").read()
    except OSError as exc:
        errors.append(f"{path}: unable to read file: {exc}")
        continue

    # Skip binary files after checking for PEM headers in raw bytes
    if b"\x00" in raw[:8192]:
        if b"PRIVATE KEY-----" in raw:
            errors.append(f"{path}: binary file contains a private key header")
        continue

    text = raw.decode("utf-8", errors="replace")
    for lineno, line in enumerate(text.splitlines(), start=1):
        for label, pat in secret_patterns:
            if pat.search(line):
                errors.append(f"{path}:{lineno}: detected {label}")
        if users_path_re.search(line):
            errors.append(f"{path}:{lineno}: personal macOS user-home path reference")
        if volumes_path_re.search(line):
            errors.append(f"{path}:{lineno}: personal mounted-volume path reference")
        if banned_competitor_re.search(line):
            errors.append(f"{path}:{lineno}: unapproved competitor reference")
        if legacy_project_re.search(line) and path not in legacy_project_allowed and not is_locale_file(path):
            errors.append(f"{path}:{lineno}: unapproved legacy project reference outside SetupWizard")
        if issue_ref_re.search(line):
            errors.append(f"{path}:{lineno}: external project issue reference")
        if coauthor_re.search(line):
            errors.append(f"{path}:{lineno}: co-author trailer inside tracked file")
        if ai_model_re.search(line) and path not in ai_client_allowed and not is_locale_file(path):
            errors.append(f"{path}:{lineno}: unapproved AI/model name reference")

if errors:
    print("public_repo_audit: FAILED with the following findings:", file=sys.stderr)
    for err in errors:
        print(f"  - {err}", file=sys.stderr)
    sys.exit(1)

print(f"public_repo_audit: OK ({len(tracked_files)} tracked files checked)")
PY
