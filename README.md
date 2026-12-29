# Vibarr

**Vibarr** ([vibarr.com](https://vibarr.com) · [GitHub](https://github.com/Vibarr-com/Vibarr.com) · [Downloads](https://github.com/Vibarr-com/Vibarr.com/releases) · [Report a problem](https://github.com/Vibarr-com/Vibarr.com/issues)) is a unified, single-binary, self-hosted media automation platform built for long-term reliability across Docker, NAS, macOS, Windows, and Linux.

## Key Features
- **Single Static Go Binary (`CGO_ENABLED=0`):** Pure-Go WAL SQLite (`vibarr.db`, `activity.db` and `cache.db`), serialized writer, `VACUUM INTO` integrity-verified backups, encrypted `.vbrbak` offsite backup export/restore (AES-256-GCM + Argon2id), and no required runtime dependencies (FFmpeg and yt-dlp are optional, for transcoding, Live TV remuxing and channel archiving).
- **Embedded Svelte 5 UI (`go:embed`):** Midnight-slate & luminous indigo frosted-glass interface compiled straight into one executable on port **`9705`**, split into long-cached vendor/i18n chunks and served with relative asset paths so it works behind any reverse-proxy subpath (e.g. `/vibarr/`).
- **Movies Multi-Version Slots & Plain-English Intent Profiles:** Track 4K DV Remux, 1080p Direct-Play, and custom editions under one unified title with explain-why scoring and a built-in Custom Intent Profile Builder.
- **Canonical TV & Anime + TMDB Air-Date Sync:** Unified TVDB SxxExx, Scene, and Anime Absolute numbering with 1-click TMDB metadata sync, Air-Date Guard protection, and an inline episode editor.
- **Release Calendar & RFC 5545 `.ics` Feed:** Month Grid & Upcoming Agenda views for TV episodes and Sports events with RBAC-filtered iCalendar export.
- **End-to-End Download & Hardlink Import Pipeline:** Built-in Usenet and BitTorrent downloaders (no separate download app is needed, and none can be connected), Queue Guard (finds stalled or stuck downloads, gives them strikes and replaces them with another release), malware hygiene guard, and atomic hardlink-first importer.
- **Built-In Direct-Play Web Player & Hardware Video Optimizer:** Path-jailed HTTP Range streaming, real-time SRT/VTT subtitle sync, Continue Watching progress, ffprobe stream inspector, and hardware-accelerated FFmpeg transcoding (`VideoToolbox` / `NVENC` / `VAAPI` / `QSV`).
- **Live TV / IPTV:** M3U/M3U8 channel playlists, XMLTV program guides, and a guarded stream proxy/remuxer that plays channels in the built-in web player.
- **Sports & Live Events + Creator / YouTube Channels:** Dedicated sports schedule tracking and hardened `yt-dlp` channel archiving.
- **Multi-User Household RBAC & Allowlist-First Kids Profiles:** Owner, Member, and Kid roles with rolling weekly request quotas, personal/global blacklists, and fail-closed Kids allowlists.
- **VPN Kill-Switch, Native MCP Server & Observability:** Gluetun tunnel kill-switch for torrents, WireGuard `.conf` security validator, scoped JSON-RPC MCP server for AI assistants, Activity History Explorer, Live System Logs SSE, outbound webhooks, and one-click Radarr/Sonarr/Prowlarr migration bridge.

## Install

Pick the download for your computer from the [Releases page](https://github.com/Vibarr-com/Vibarr.com/releases).
Each download is named `vibarr-<version>-<name>`:

| Computer | Download |
|---|---|
| Windows (most PCs) | `vibarr-<version>-windows-x64.zip` |
| Windows on ARM | `vibarr-<version>-windows-arm64.zip` |
| Mac with Apple chip (M1 or newer) | `vibarr-<version>-macos-apple-silicon.tar.gz` |
| Mac with Intel chip | `vibarr-<version>-macos-intel.tar.gz` |
| Linux (most PCs and servers) | `vibarr-<version>-linux-x64.tar.gz` |
| Linux on ARM 64-bit (Raspberry Pi 4/5 with a 64-bit system) | `vibarr-<version>-linux-arm64.tar.gz` |
| Linux on ARM 32-bit (older Raspberry Pi) | `vibarr-<version>-linux-armv7.tar.gz` |
| FreeBSD | `vibarr-<version>-freebsd-x64.tar.gz` |

`SHA256SUMS.txt` on the same page lets you check the download. For example on Linux or macOS:
`shasum -a 256 vibarr-*.tar.gz` and compare the result with the line in `SHA256SUMS.txt`.

When you start Vibarr by double-clicking it, a small text window opens and your browser opens Vibarr.
The window shows the address and where your folders are. Keep it open while you use Vibarr.

### Windows
1. Right-click the `.zip` file and choose **Extract All**.
2. Double-click `vibarr.exe` in the extracted folder.
3. Windows may show "Windows protected your PC". The program is not code-signed yet.
   Click **More info**, then **Run anyway**.
4. Windows Firewall may ask about network access. Allow it on private networks if other devices
   in your home should reach Vibarr. If only this PC should use it, start it with `vibarr.exe --host 127.0.0.1`.
5. To stop Vibarr, click its window and press **Ctrl+C**. Closing the window also stops it.

To start Vibarr when you sign in: press **Win+R**, type `shell:startup` and press Enter. Right-click `vibarr.exe`,
choose **Create shortcut** (on Windows 11 first **Show more options**) and move the shortcut into the folder that
opened. To keep the browser from opening each time, right-click the shortcut, choose **Properties** and add
` --no-browser` at the end of **Target**.

### macOS
1. Double-click the `.tar.gz` file. You get a folder with the `vibarr` program. Move the folder where you want to keep it.
2. Double-click `vibarr`. The first time, macOS says it cannot check the program, because it is not signed by Apple
   yet. Click **Done**, open **System Settings → Privacy & Security**, scroll down and click **Open Anyway** next to
   "vibarr was blocked", then confirm.
3. A Terminal window opens and your browser opens Vibarr. To stop Vibarr, close that Terminal window (or press
   **Ctrl+C** in it).

To start Vibarr when you log in: **System Settings → General → Login Items**, click **+** and choose `vibarr`.

### Linux and FreeBSD
```bash
tar -xzf vibarr-<version>-linux-x64.tar.gz
cd vibarr-<version>-linux-x64
./vibarr
```
On a desktop the browser opens by itself; on a server, open the address the program prints.
To start it with the computer as your user, save this as `~/.config/systemd/user/vibarr.service`
(change the path to where you put `vibarr`):
```ini
[Unit]
Description=Vibarr
After=network-online.target

[Service]
ExecStart=/home/you/vibarr/vibarr --no-browser
Restart=on-failure

[Install]
WantedBy=default.target
```
Then run `systemctl --user enable --now vibarr` and, so it also runs when you are not logged in,
`sudo loginctl enable-linger $USER`.

### Docker
The image is `ghcr.io/vibarr-com/vibarr.com`. With Docker Compose, use the `docker-compose.yml` in this
repository and run:
```bash
docker compose up -d
```
Or with plain Docker:
```bash
docker run -d --name vibarr --init \
  -p 9705:9705 \
  -v vibarr-config:/config \
  -v /path/to/your/data:/data \
  -e PUID=1000 -e PGID=1000 -e TZ=UTC \
  --restart unless-stopped \
  ghcr.io/vibarr-com/vibarr.com:latest
```
- **Always map `/config` and `/data`.** Vibarr only sees folders you map into the container. Anything saved inside the
  container itself is erased when it is updated; Vibarr refuses such folders and says so under
  **Root Folders & Paths**, which also suggests folders from what you mapped.
- Keep downloads and media under **one shared `/data` mount** (e.g. `/data/staging` for downloads and `/data/media`
  for the library), so imports are instant hardlinks. Separate `/downloads`
  and `/movies` mounts cannot hardlink.
- Set `PUID`/`PGID` to the owner of your data folder on the host (`id` shows yours; Unraid uses `99`/`100`).
  An empty `/data` is handed to that user on start; a folder that already holds files is never changed.
- Read-only container (`--read-only`): use `--user <uid>:<gid>` instead of `PUID`/`PGID`, plus `--tmpfs /tmp`.
- First start: the setup page asks for a one-time **setup token**. It is in the log: `docker logs vibarr`
  (Unraid: Docker tab, click the Vibarr icon, then **Logs**).

**Hardware transcoding (optional, multi-GPU):** `docker-compose.yml` ships commented blocks for NVIDIA (`nvidia-container-toolkit`; `NVIDIA_VISIBLE_DEVICES=all` or `0,1`) and Intel Quick Sync / Arc / AMD VAAPI (`/dev/dri:/dev/dri`). Uncomment the one that matches your host.

### Unraid
Copy [`deploy/unraid-template.xml`](deploy/unraid-template.xml) to
`/boot/config/plugins/dockerMan/templates-user/my-vibarr.xml` on your server. Then open the **Docker** tab,
click **Add Container**, pick **vibarr** under Template and fill in **AppData Config** with a folder on one of your
pools, for example `/mnt/cache/appdata/vibarr` if your pool is named `cache`. Vibarr does not start with its databases
on a `/mnt/user` path. Check the other paths and click **Apply**.

### Build from source
You need Node.js 22 and Go (the version in `go.mod`, or newer). [CONTRIBUTING.md](CONTRIBUTING.md) lists the checks a
change must pass.
```bash
cd frontend && npm ci && npm run build && cd ..
CGO_ENABLED=0 go build -o bin/vibarr ./cmd/vibarr
./bin/vibarr --host 127.0.0.1 --port 9705
```

## First start

1. Started by double-click, Vibarr opens your browser by itself. Otherwise open http://localhost:9705 on the same
   computer, or `http://<your-computer>:9705` from another device.
2. The setup wizard asks you to create the **owner** account. This is the admin account.
3. **Do this right away.** Creating the owner account takes the **one-time setup token**, wherever you connect from,
   so nobody else can claim your server first. When Vibarr opens your browser by itself, the token is already filled
   in. Otherwise Vibarr prints it, and a link that contains it, when it starts: in its window, in `docker logs vibarr`,
   in `sudo journalctl -u vibarr` for the Linux service (`journalctl --user -u vibarr` when it runs as your user), or in
   `$(brew --prefix)/var/log/vibarr.log` for the Homebrew service. You can choose the token yourself with
   `VIBARR_SETUP_TOKEN` (at least 16 characters).
   Do not open the port to the internet before setup is done. To be safe, you can start Vibarr with
   `--host 127.0.0.1` (only this computer can connect) for the setup, then restart it without that flag.

### Your first 10 minutes

What the wizard asks, in order:

1. **Welcome**, then, where Desktop Mode is offered, **Interface**: the classic layout or Desktop Mode.
2. **Account**: a username and a password of at least 8 characters for the owner.
3. **2FA**: scan the code with an authenticator app, or choose **Skip for now**.
4. **Auth**: how people sign in. **Login Mode** is the recommended choice. The other choices skip the sign-in on
   your home network, switch it off completely, or leave it to a reverse proxy; pick one of those only if you know
   why you need it.
5. **Workspace**: up to six short pages about what you want to use (media, stack, sources, playback, users, tools).
   **Use recommended settings** answers them for you.
6. **Recovery**: a recovery key. Save it somewhere safe; typed with your password in place of the 2FA code, it
   signs you in once if you lose your 2FA device. Vibarr keeps only a hash of it. If you forget the password, put a
   text file named `reset-owner-password` in the settings folder with the new password on its first line, then
   restart Vibarr.

After the wizard, nothing downloads yet. Vibarr needs three things from you. The walkthrough on Home (**Get Your
Stack Running**) has a **Set Up** button for each and ticks them off:

1. **Folders:** check **Settings → Sources & Folders → Root Folders & Paths**. In Docker, use folders under a
   path you mapped into the container (normally `/data`).
2. **A downloader:** open **Activity → Download Queue**, then **Settings → Downloaders**, and add the login of your
   Usenet provider. Vibarr does not come with one. To use torrents as well or instead, press **Change in Mode
   Wizard** on that page.
3. **An indexer:** add at least one under **Settings → Sources & Folders → Indexers**. None is set up for you.

Then add a movie or a show and watch it arrive under **Activity → Download Queue**. Playing files in the browser
works without extra programs when the browser can play the file as it is; converting video and Live TV remuxing
need FFmpeg on the computer (the Docker image includes it).

Later, under **Settings → Security & Keys → 2FA & Privacy**, you can turn on 2FA if you skipped it and add a
passkey. Passkeys only work at an https address you listed under Trusted Origins on that page, or at
`http://localhost` on the computer Vibarr runs on.

## Where your data lives

Vibarr keeps its databases, backups, logs and its key file in one folder:

| System | Folder |
|---|---|
| Docker and Unraid | `/config` inside the container (the volume you mount there) |
| Windows | `%ProgramData%\Vibarr` (usually `C:\ProgramData\Vibarr`) |
| macOS | `~/Library/Application Support/Vibarr` |
| Linux and FreeBSD | `$XDG_CONFIG_HOME/vibarr`, or `~/.config/vibarr` when that is not set |

If a writable `/config` folder exists, Vibarr uses it on every system. You can choose another folder with
`--config-dir` or `VIBARR_CONFIG_DIR`.

Your library and downloads go where you choose under **Settings → Sources & Folders → Root Folders & Paths**.
Until you choose, Vibarr suggests `Vibarr/media` and `Vibarr/staging` in your home folder. In Docker, and on any
Linux, macOS or FreeBSD computer that has a `/data` folder, it suggests `/data/media` and `/data/staging`.
Without a `/data` folder, a new install started with `--config-dir` suggests `<that folder>-data/media` and
`<that folder>-data/staging` instead, so a second copy of Vibarr never shares the first one's downloads.

To move the data folder: stop Vibarr, move the whole folder, then start Vibarr with `--config-dir` (or
`VIBARR_CONFIG_DIR`) set to the new place. Your library and downloads folders stay where they are. Keep the `.vibarr.key` file with the databases: without it, saved passwords
and API keys cannot be read.

Saved passwords, API keys, IPTV links and 2FA secrets can only be read with the vault key: the `.vibarr.key` file, or
`VIBARR_MASTER_PASSPHRASE` / `VIBARR_MASTER_KEY` (see below). Keep it with every copy of the databases; `.vbrbak` exports
carry what they need. Switching between the key file and a variable on an existing install stops startup instead of
losing data. A `.vibarr.key.next` file only appears while the key is being changed and is settled on the next start;
do not delete it by hand.

## Updating

Make a backup in Vibarr first (**Settings → Maintenance → Backup / Restore**). Your data folder is not touched by an
update.

- **Windows, macOS, Linux, FreeBSD:** stop Vibarr, replace the `vibarr` program with the one from the new
  download, start it again.
- **Docker Compose:** `docker compose pull && docker compose up -d`
- **Docker:** `docker pull ghcr.io/vibarr-com/vibarr.com:latest`, then remove and start the container again with the
  same `docker run` command.
- **Unraid:** on the Docker tab, click **Check for Updates**, then **apply update**.

Before an update changes the database, Vibarr saves a copy as `backups/vibarr_preupgrade_<date>.db` in the data
folder. On a large database the first start after an update can take a few minutes before the page answers.

**Coming from 0.0.258 or older (including 0.0.190):** Vibarr now downloads by itself and no longer sends downloads to
SABnzbd, NZBGet, qBittorrent or Transmission. On the first start those entries are switched off, downloads they had
not finished are ended so the titles are searched again, and Home and the **Downloaders** page (**Activity →
Download Queue → Settings → Downloaders**) say what to do: add your
Usenet provider login (the one SABnzbd or NZBGet used), or turn on the built-in torrent client. Files in your library,
your accounts, indexers, requests and history are kept.

**Going back to an older version:** an older Vibarr refuses a database that a newer one has upgraded, and names the
newest copy saved before an update that it can open. To use it, stop Vibarr, move `vibarr.db`, `vibarr.db-wal` and
`vibarr.db-shm` out of the data folder, copy that file in as `vibarr.db` and start the older version. Changes made
after the update are not in that copy. Version 0.0.190 does not check this and starts on the newer database anyway; the copy is the safer way
back.

## Privacy and outbound connections

Vibarr sends no analytics, usage statistics or crash reports.

These connections happen by default, without any setup:
- **TMDB API** (`api.themoviedb.org`): Vibarr's server asks TMDB for movie and TV details, search results and
  posters. This already happens the first time someone opens the login or setup page, which shows posters
  in the background.
- **TMDB images** (`image.tmdb.org`): the browser of the person using Vibarr loads posters and backgrounds
  straight from TMDB.
- **Update check** (`vibarr.com`, or `github.com` when that does not answer): shortly after the start and about every
  12 hours, Vibarr's server reads a small file with the newest version number. The request carries no version, ID or
  other details about your install, and nothing is installed by itself. Switch it off under
  **Settings → General → Check for Updates**.
- **Apple iTunes Search** (`itunes.apple.com`): when someone opens a title's page, Vibarr's server searches for the
  title's name to find a 30-second theme preview. You can turn this off under **Settings → General** (local
  `theme.mp3` / `theme.m4a` files in your library always work offline).

There is no switch to turn TMDB off yet. Vibarr needs it for movie and TV information. If you do not want
these calls, block both hosts in your firewall; posters and new metadata will then be missing.

Every other outbound connection only happens after you set it up or press a button: indexers, Usenet servers,
torrent trackers and peers, notifications and webhooks, e-mail, IPTV playlists and guides, VPN, YouTube channel
archiving and Cloudflare. **Settings → Security & Keys → 2FA & Privacy → Network Ledger** in Vibarr lists every
outside host it has contacted and why.

## Flags & Environment Variables

| Flag | Env Var | Default | Description |
|---|---|---|---|
| `--host` | `VIBARR_HOST` | `0.0.0.0` | Listen address |
| `--port` | `VIBARR_PORT` | `9705` | HTTP port |
| `--config-dir` | `VIBARR_CONFIG_DIR` | see [Where your data lives](#where-your-data-lives) | SQLite databases, backups, and config directory |
| `--no-browser` | `VIBARR_NO_BROWSER` | `false` | Do not open the browser when Vibarr is started from a terminal window or by double-click. The variable counts as set with any value except `0` and `false` |
| `--version` | — | — | Print the version and exit |
| `--dev-reset` | `VIBARR_DEV_RESET` (`1` or `true`) | `false` | **Local testing only:** exposes a reset button on login to wipe all data. **Never enable on an internet-exposed or shared instance.** |
| — | `VIBARR_BASE_URL` | — | Subpath when Vibarr runs behind a reverse proxy, e.g. `/vibarr` |
| — | `VIBARR_COOKIE_SECURE` | `false` | Set to `true` when the reverse proxy serves HTTPS, so sign-in cookies are only sent over HTTPS |
| — | `VIBARR_SESSION_TTL_HOURS` | `168` | How many hours a sign-in lasts (a whole number from 1 to 8760) |
| — | `VIBARR_SETUP_TOKEN` | random | The one-time setup token for creating the owner account. At least 16 characters; a shorter value is ignored and a random token is printed instead. Only used until the owner account exists |
| — | `VIBARR_LAN_CIDRS` | — | Comma-separated addresses or ranges (for example `192.168.1.0/24`). When set, only these count as "directly on your home network" for sign-in modes that trust the home network. Needed on Kubernetes, where a home device and an internet visitor look the same, and useful wherever the container runtime hides the real client address. Never list the addresses of your nodes or of a proxy |
| — | `VIBARR_ALLOWED_HOSTS` | — | Comma-separated extra host names Vibarr accepts as its own address for those same home-network checks, next to local names, your Trusted Origins and your Cloudflare host |
| — | `VIBARR_DISABLE_PROXY_AUTH` | — | Set to `1` to ignore sign-in headers from a reverse proxy if a proxy-auth setting keeps you out. A sign-in header that arrives with Cloudflare's own headers only counts when the Cloudflare page is set to the reverse proxy setup, because a bare tunnel passes on whatever a visitor sends |
| — | `VIBARR_TRUSTED_ORIGINS` | — | Comma-separated extra trusted origins for reverse-proxy CSRF checks |
| — | `VIBARR_MASTER_PASSPHRASE` | — | **Recommended** when you want to type your own secret instead of using the `.vibarr.key` file. At least 12 characters; it is stretched with Argon2id and a random salt kept in `.vibarr.salt` in the config directory. Keep that file with the databases: the same passphrase without it cannot read saved credentials. Takes priority over `VIBARR_MASTER_KEY` |
| — | `VIBARR_MASTER_KEY` | — | A random 32-byte key written as 64 hex characters or base64, used instead of the `.vibarr.key` file (for example `openssl rand -hex 32`). For a phrase you made up, use `VIBARR_MASTER_PASSPHRASE` instead. A value set before raw keys were supported keeps working unchanged: Vibarr recognises it on the first start after the update and logs a warning. Other text is still accepted with a warning, but is weaker than a passphrase |
| — | `VIBARR_VAULT_ACCEPT_KEY_LOSS` | — | Set to `1` for one start only when the vault key is lost for good and Vibarr refuses to start: saved credentials must then be entered again and 2FA is switched off for accounts whose secret can no longer be read |
| — | `VIBARR_START_WITH_EMPTY_DATABASE` | — | Set to `1` for one start only when `vibarr.db` is gone or empty, no backup is left, and you want to begin again with an empty database. Without it Vibarr refuses to start in a folder that was in use, so a lost database never turns into a fresh install |
| — | `VIBARR_MAX_CONNS_PER_IP` | `512` | Most connections one client address may hold open at once (`0` = no cap) |
| — | `VIBARR_DISABLE_CLOUDFLARE` | — | Set to `1` and restart if a Cloudflare requirement turned on under **Settings → Security & Keys → 2FA & Privacy → Protect with Cloudflare** keeps you out: "require sign-in", "only through Cloudflare" and Cloudflare identity sign-in are then not enforced for that run. Your saved settings stay; fix them, remove the variable, restart. It cannot be triggered by a request |
| — | `VIBARR_DISABLE_DESKTOP`, `VIBARR_DISABLE_PINNED_APPS`, `VIBARR_DISABLE_CLOUD_DRIVES`, `VIBARR_DISABLE_MCP`, `VIBARR_DISABLE_IPTV`, `VIBARR_DISABLE_EXCHANGE` | — | Set one to `1` (`true`, `yes` and `on` also work) to lock that part of Vibarr off for everyone, the owner included: Desktop Mode, pinned web apps, cloud drives, the MCP server, Live TV (IPTV) or Library Exchange. It cannot be switched back on in the app while the variable is set |
| — | `VIBARR_BROWSER_URL` | — | Desktop Mode browser: the `http://` or `https://` address of a live browser stream to use when none is saved in the app |
| — | `VIBARR_BACKUP_PASSPHRASE` | — | Only read by `vibarr backup verify` and `vibarr backup restore` (see below): the passphrase of the `.vbrbak` file |
| — | `GOMEMLIMIT` | `512MiB` | Go's soft memory target. Vibarr sets 512 MiB when you do not; it is a target, not a hard cap |
| — | `PUID` / `PGID` / `UMASK` / `TZ` | `1000` / `1000` / `002` / `UTC` | Docker non-root runtime identity and timezone |

A wrong value in `VIBARR_PORT`, `VIBARR_COOKIE_SECURE`, `VIBARR_SESSION_TTL_HOURS` or `VIBARR_BASE_URL` stops the start
with a message that names the variable.

### Switches for a start that is refused

Vibarr stops instead of guessing when starting could lose data. The message names the switch. The first two are
for one start: set the switch, start Vibarr, then remove it. The last two are checked on every start, so they are
needed for as long as the data folder stays on that drive.

| Env Var | When Vibarr asks for it |
|---|---|
| `VIBARR_RESTORE_OLDER_BACKUP=1` | The database is damaged, the newest backups do not pass their check, and the newest good backup is more than a day older. Restores that older backup |
| `VIBARR_ACKNOWLEDGE_UNREADABLE_JOURNAL=1` | A restore was interrupted and its notes file is damaged. Sets the file aside after you have checked the databases yourself |
| `VIBARR_ALLOW_UNSAFE_DB_FS=1` | The data folder is on a network or FUSE drive, where the databases can be corrupted. Better: move the data folder to a local disk |
| `VIBARR_ALLOW_NO_INSTANCE_LOCK=1` | The data folder's drive cannot lock files, so Vibarr cannot make sure only one copy is running. Better: move the data folder to a local disk |

`VIBARR_VAULT_ACCEPT_KEY_LOSS` and `VIBARR_START_WITH_EMPTY_DATABASE` in the table above are switches of the same kind.

### Check or restore a backup file without the web page

```bash
export VIBARR_BACKUP_PASSPHRASE='the passphrase of the file'
vibarr backup verify  --file /path/to/backup.vbrbak
vibarr backup restore --file /path/to/backup.vbrbak --config-dir /path/to/data-folder
```
`verify` only reads the file and changes nothing; it also works while Vibarr runs. Stop Vibarr before a `restore`:
it puts the file's contents into the data folder and refuses to run while Vibarr is using that folder. `--passphrase-env NAME` reads the passphrase from another variable.

## Development & Tests
```bash
# Run full Go test suite with race detector (includes default-deny route audit & form-control guards)
go vet ./... && go test -race ./...

# Cross-compile Windows amd64 single binary
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -o bin/vibarr-windows-amd64.exe ./cmd/vibarr

# Bump version (0.0.x -> 0.x.0 -> 1.0.0)
python3 scripts/bump_version.py patch
```

## Reporting security issues
Please do not open a public issue. See [SECURITY.md](SECURITY.md) for how to report a problem privately.

## License
GPL-3.0 — see [LICENSE](LICENSE). Licences of the third-party code inside Vibarr are in [THIRD_PARTY_NOTICES.txt](THIRD_PARTY_NOTICES.txt).
