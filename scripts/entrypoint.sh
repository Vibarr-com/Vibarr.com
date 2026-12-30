#!/bin/sh
# Vibarr Docker Entrypoint — non-root by default (PUID=1000, PGID=1000, UMASK=002)
# Automatically grants render/video device access when /dev/dri GPUs are passed in.
set -e

umask "${UMASK:-002}"

is_mount() {
    awk -v p="$1" '$5 == p { found = 1 } END { exit !found }' /proc/self/mountinfo 2>/dev/null
}

if [ "${VIBARR_CONFIG_DIR:-/config}" = /config ] && [ -r /proc/self/mountinfo ] && ! is_mount /config; then
    echo "[vibarr] WARNING: nothing is mapped to /config, so the database and settings live inside the container and are erased when it is updated or re-created. Map a folder or volume to /config (docker run -v <folder>:/config)."
fi

if [ "$(id -u)" -ne 0 ]; then
    exec /usr/local/bin/vibarr "$@"
fi

PUID=${PUID:-1000}
PGID=${PGID:-1000}

if [ "$PUID" -eq 0 ]; then
    echo "[vibarr] WARNING: Running as root (PUID=0 set)"
    exec /usr/local/bin/vibarr "$@"
fi

if { [ "$(id -g vibarr)" != "$PGID" ] || [ "$(id -u vibarr)" != "$PUID" ]; } && [ ! -w /etc/passwd ]; then
    echo "[vibarr] ERROR: the container's file system is read-only, so PUID=$PUID/PGID=$PGID cannot be applied. Run it with --user $PUID:$PGID (compose: user: \"$PUID:$PGID\") instead of PUID/PGID."
    exit 1
fi

# Re-map the built-in vibarr user to PUID/PGID (e.g. Unraid 99:100) so gosu runs it BY NAME: a bare
# numeric "uid:gid" with no /etc/passwd entry gets no supplementary groups, which silently drops the
# render/video groups added below and breaks Intel/AMD /dev/dri hardware transcoding.
if [ "$(id -g vibarr)" != "$PGID" ]; then
    groupmod -o -g "$PGID" vibarr
fi
if [ "$(id -u vibarr)" != "$PUID" ]; then
    usermod -o -u "$PUID" vibarr
fi

# Change ownership only when something under /config belongs to another user (for example files
# written during an earlier run as root); avoid multi-link hardlinks and cross-mount traversal.
if [ -d /config ] && [ -n "$(find /config -xdev \( -type d -o -links 1 \) \( ! -user "$PUID" -o ! -group "$PGID" \) -print -quit 2>/dev/null)" ]; then
    find /config -xdev \( -type d -o -links 1 \) \( ! -user "$PUID" -o ! -group "$PGID" \) -exec chown -h "$PUID:$PGID" {} +
fi

# Docker creates a missing host folder for a bind mount owned by root, which Vibarr could not write to.
# Take over /data only while it is still empty; a folder that already holds files is never changed.
if [ -d /data ] && [ -z "$(ls -A /data 2>/dev/null)" ] && [ "$(stat -c '%u:%g' /data 2>/dev/null)" != "$PUID:$PGID" ]; then
    chown "$PUID:$PGID" /data 2>/dev/null || true
fi
if is_mount /data && ! gosu vibarr test -w /data 2>/dev/null; then
    echo "[vibarr] WARNING: user $PUID:$PGID cannot write to /data. On the host, give that user write access to the folder mapped to /data (for example chown $PUID:$PGID <folder>), or set PUID/PGID to the folder's owner."
fi

# Ensure container user can access passed-in Intel/AMD /dev/dri/renderD* GPU nodes
if [ -d /dev/dri ]; then
    for dev in /dev/dri/renderD* /dev/dri/card*; do
        [ -e "$dev" ] || continue
        DEV_GID=$(stat -c '%g' "$dev" 2>/dev/null || true)
        if [ -n "$DEV_GID" ] && [ "$DEV_GID" != "0" ]; then
            if ! getent group "$DEV_GID" >/dev/null 2>&1; then
                groupadd -g "$DEV_GID" "gpu_${DEV_GID}" 2>/dev/null || true
            fi
            GRP_NAME=$(getent group "$DEV_GID" | cut -d: -f1)
            [ -n "$GRP_NAME" ] && usermod -aG "$GRP_NAME" vibarr 2>/dev/null || true
        fi
    done
fi

if command -v gosu >/dev/null 2>&1; then
    exec gosu vibarr /usr/local/bin/vibarr "$@"
fi
exec su-exec vibarr /usr/local/bin/vibarr "$@"
