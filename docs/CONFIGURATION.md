# Vibarr Configuration, CLI Flags & Recovery Reference

For quick-start guides, screenshots, and platform installers, see **[vibarr.com](https://vibarr.com/#install)** and the main [README](../README.md).

## Where Your Data Lives

| System | Config & Database Folder |
|---|---|
| **Docker & Unraid** | `/config` (mapped host volume) |
| **Windows** | `%ProgramData%\Vibarr` (`C:\ProgramData\Vibarr`) |
| **macOS** | `~/Library/Application Support/Vibarr` |
| **Linux & FreeBSD** | `$XDG_CONFIG_HOME/vibarr` or `~/.config/vibarr` |

Override anytime with `--config-dir` or `VIBARR_CONFIG_DIR`. Keep `.vibarr.key` (or `VIBARR_MASTER_PASSPHRASE` + `.vibarr.salt`) alongside your databases so encrypted credentials remain readable.

## Updating & Rollback

- **Pre-Upgrade Safety:** Before any schema change, Vibarr automatically saves `backups/vibarr_preupgrade_<date>.db`.
- **Docker Compose:** `docker compose pull && docker compose up -d`
- **Unraid:** Docker tab → **Check for Updates** → **apply update**
- **Native Binary:** Stop Vibarr, replace the `vibarr` binary, and start it again.

### Backup & Restore CLI (Without the Web UI)

```bash
export VIBARR_BACKUP_PASSPHRASE='your-backup-passphrase'
vibarr backup verify  --file /path/to/backup.vbrbak
vibarr backup restore --file /path/to/backup.vbrbak --config-dir /path/to/data-folder
```

## CLI Flags & Environment Variables

| Flag | Env Var | Default | Description |
|---|---|---|---|
| `--host` | `VIBARR_HOST` | `0.0.0.0` | Listen address (`127.0.0.1` by default in `.deb`/`.rpm` services) |
| `--port` | `VIBARR_PORT` | `9705` | HTTP port |
| `--config-dir` | `VIBARR_CONFIG_DIR` | OS default | SQLite databases, backups, and config directory |
| `--no-browser` | `VIBARR_NO_BROWSER` | `false` | Do not auto-open the browser on desktop start |
| `--version` | — | — | Print the version and exit |
| `--dev-reset` | `VIBARR_DEV_RESET` | `false` | **Local testing only:** exposes a reset button on login. Never enable on exposed/shared instances |
| — | `VIBARR_BASE_URL` | — | Reverse-proxy subpath (e.g. `/vibarr`) |
| — | `VIBARR_COOKIE_SECURE` | `false` | Set `true` behind HTTPS reverse proxies |
| — | `VIBARR_SESSION_TTL_HOURS` | `168` | Session lifetime in hours (`1`–`8760`) |
| — | `VIBARR_SETUP_TOKEN` | random | Optional custom one-time setup token (`>= 16` chars) |
| — | `VIBARR_LAN_CIDRS` | — | Explicit comma-separated LAN CIDRs for home-network checks |
| — | `VIBARR_ALLOWED_HOSTS` | — | Extra hostnames accepted for local-network checks |
| — | `VIBARR_TRUSTED_ORIGINS` | — | Extra trusted HTTPS origins for reverse-proxy CSRF & Passkeys |
| — | `VIBARR_DISABLE_PROXY_AUTH` | — | Set `1` to ignore reverse-proxy auth headers if locked out |
| — | `VIBARR_MASTER_PASSPHRASE` | — | Argon2id-stretched vault passphrase (`>= 12` chars; keep `.vibarr.salt`) |
| — | `VIBARR_MASTER_KEY` | — | Raw 32-byte vault key (64 hex chars or base64) |
| — | `VIBARR_VAULT_ACCEPT_KEY_LOSS` | — | One-start escape hatch if the vault key is permanently lost |
| — | `VIBARR_START_WITH_EMPTY_DATABASE` | — | One-start escape hatch to recreate a missing database in an existing config dir |
| — | `VIBARR_MAX_CONNS_PER_IP` | `512` | Max simultaneous connections per client IP (`0` = unlimited) |
| — | `VIBARR_DISABLE_CLOUDFLARE` | — | Set `1` to bypass Cloudflare Access enforcement if locked out |
| — | `VIBARR_DISABLE_DESKTOP`, `VIBARR_DISABLE_PINNED_APPS`, `VIBARR_DISABLE_CLOUD_DRIVES`, `VIBARR_DISABLE_MCP`, `VIBARR_DISABLE_IPTV`, `VIBARR_DISABLE_EXCHANGE` | — | Hard-lock any optional surface off for all users including the owner |
| — | `VIBARR_BROWSER_URL` | — | Default live browser stream URL for Desktop Mode |
| — | `VIBARR_BACKUP_PASSPHRASE` | — | Passphrase for `vibarr backup verify` / `restore` |
| — | `GOMEMLIMIT` | `512MiB` | Go soft memory target |
| — | `PUID` / `PGID` / `UMASK` / `TZ` | `1000`/`1000`/`002`/`UTC` | Docker non-root runtime identity and timezone |

## Safety-Refusal Escape Switches

| Env Var | When Vibarr asks for it |
|---|---|
| `VIBARR_RESTORE_OLDER_BACKUP=1` | Database is damaged and the newest valid backup is older than 24 hours |
| `VIBARR_ACKNOWLEDGE_UNREADABLE_JOURNAL=1` | An interrupted restore left an unreadable journal file |
| `VIBARR_ALLOW_UNSAFE_DB_FS=1` | Config folder is on a network/FUSE filesystem (local SSD/pool strongly recommended) |
| `VIBARR_ALLOW_NO_INSTANCE_LOCK=1` | Config folder filesystem does not support file locks |
