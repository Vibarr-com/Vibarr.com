<div align="center">

<a href="https://vibarr.com">
  <img src="docs/assets/banner.png" alt="Vibarr — All-in-One Self-Hosted Media Platform" width="100%" />
</a>

<br /><br />

[![Latest Release](https://img.shields.io/github/v/release/Vibarr-com/Vibarr.com?style=for-the-badge&color=6366f1&label=Release)](https://github.com/Vibarr-com/Vibarr.com/releases/latest)
[![CI](https://img.shields.io/github/actions/workflow/status/Vibarr-com/Vibarr.com/ci.yml?branch=main&style=for-the-badge&label=CI)](https://github.com/Vibarr-com/Vibarr.com/actions/workflows/ci.yml)
[![License: GPL-3.0](https://img.shields.io/github/license/Vibarr-com/Vibarr.com?style=for-the-badge&color=10b981)](LICENSE)
[![Docker GHCR](https://img.shields.io/badge/Docker-GHCR-38bdf8?style=for-the-badge&logo=docker&logoColor=white)](https://github.com/Vibarr-com/Vibarr.com/pkgs/container/vibarr.com)
[![Languages](https://img.shields.io/badge/Languages-18-f59e0b?style=for-the-badge)](#18-languages)
[![Website](https://img.shields.io/badge/Website-vibarr.com-8b5cf6?style=for-the-badge)](https://vibarr.com)

<p>
  <strong>One single Go binary. Zero external download clients required. Zero telemetry.</strong><br />
  Discover, download, organize, transcode, and stream your Movies, TV Shows, and Live TV from one fast, privacy-first home on port <code>9705</code>.
</p>

<p>
  <a href="https://vibarr.com"><strong>Website</strong></a> ·
  <a href="https://vibarr.com/download/#docker"><strong>Docker Builder</strong></a> ·
  <a href="#screenshots"><strong>Screenshots</strong></a> ·
  <a href="#why-vibarr"><strong>Features</strong></a> ·
  <a href="#quick-start"><strong>Quick Start</strong></a> ·
  <a href="https://vibarr.com/docs/#mcp"><strong>MCP Server</strong></a> ·
  <a href="https://vibarr.com/faq/"><strong>FAQ</strong></a> ·
  <a href="https://vibarr.com/sponsor/"><strong>Donate</strong></a>
</p>

</div>

---

## Screenshots

<div align="center">
  <img src="docs/assets/home.webp" alt="Vibarr Home Dashboard" width="100%" />
  <br />
  <sub><strong>Home Dashboard</strong> — Unified spotlight, Continue Watching, Smart Hunt, and 7-day release calendar</sub>
</div>

<br />

<table>
  <tr>
    <td width="50%" align="center">
      <img src="docs/assets/watch.webp" alt="Vibarr Direct-Play Cinema Player" width="100%" />
      <br />
      <sub><strong>Direct-Play Cinema Player</strong> — Multi-edition picker, Watch Party, Shuffle TV, subtitles &amp; GPU transcoding</sub>
    </td>
    <td width="50%" align="center">
      <img src="docs/assets/library.webp" alt="Vibarr Movies and TV Library" width="100%" />
      <br />
      <sub><strong>Movies &amp; TV Library</strong> — Multi-version slots, Pilot Seasons, Auto-Franchise Collections &amp; Duplicate Auditor</sub>
    </td>
  </tr>
  <tr>
    <td width="50%" align="center">
      <img src="docs/assets/downloads.webp" alt="Vibarr Built-in Downloaders and Queue Guard" width="100%" />
      <br />
      <sub><strong>Built-In Usenet &amp; BitTorrent</strong> — Native download queue, Cinema Priority auto-throttle &amp; Queue Guard auto-swap</sub>
    </td>
    <td width="50%" align="center">
      <img src="docs/assets/livetv.webp" alt="Vibarr Live TV and Multiview" width="100%" />
      <br />
      <sub><strong>Live TV (IPTV) &amp; DVR</strong> — XMLTV guide, 2-up/4-up Sports Multiview &amp; 1-click DVR recording</sub>
    </td>
  </tr>
  <tr>
    <td width="50%" align="center">
      <img src="docs/assets/stats.webp" alt="Vibarr Watch Stats and Activity" width="100%" />
      <br />
      <sub><strong>Watch Stats &amp; Activity</strong> — Live sessions, peak activity heatmap, storage runway &amp; indexer win-rate leaderboard</sub>
    </td>
    <td width="50%" align="center">
      <img src="docs/assets/desktop.webp" alt="Vibarr Desktop Mode" width="100%" />
      <br />
      <sub><strong>Desktop Mode (Alpha)</strong> — Windowed workspace with floating dock, split-screen tiling, widgets &amp; auto-lock</sub>
    </td>
  </tr>
</table>

<details>
<summary><strong>Mobile PWA &amp; Security Dashboard Previews</strong></summary>
<br />
<table>
  <tr>
    <td width="25%" align="center">
      <img src="docs/assets/phone-home.webp" alt="Vibarr Mobile Home" width="100%" />
      <br /><sub><strong>Mobile PWA Home</strong></sub>
    </td>
    <td width="25%" align="center">
      <img src="docs/assets/phone-watch.webp" alt="Vibarr Mobile Watch" width="100%" />
      <br /><sub><strong>Mobile Full-Screen Watch</strong></sub>
    </td>
    <td width="50%" align="center">
      <img src="docs/assets/security.webp" alt="Vibarr Security and Privacy" width="100%" />
      <br /><sub><strong>Security &amp; Transparent Network Ledger</strong></sub>
    </td>
  </tr>
</table>
</details>

---

## Why Vibarr?

| Area | What's Built In |
|---|---|
| **Single Static Binary** | Pure-Go (`CGO_ENABLED=0`) with embedded Svelte 5 UI (`go:embed`), WAL SQLite, serialized writer, and zero required runtime dependencies (FFmpeg &amp; `yt-dlp` optional). |
| **Built-In Downloaders** | Native Usenet &amp; BitTorrent engines, **Queue Guard** stalled-release auto-swap, malware guard, **Cinema Priority** playback auto-throttle, and atomic hardlink-first importing. |
| **Movies, TV &amp; Anime** | Multi-version slots (4K DV Remux + 1080p Direct-Play), plain-English Intent Profiles, **Pilot Seasons**, Auto-Franchise Collections, Anti-CAM Digital Release Gate, Watchlist/RSS Import Lists, and `.ics` Calendar feeds. |
| **Cinema Player &amp; Live TV** | Path-jailed HTTP Range direct play, hardware transcoding (`NVENC`/`QSV`/`VAAPI`/`VideoToolbox`) with 10s GPU benchmark, live SRT/VTT sync &amp; uploads, **Watch Party**, **Shuffle TV**, signed external-player links (`VLC`/`Infuse`/`IINA`/`MPV`), **Live TV 2-Up/4-Up Multiview**, and **1-Click DVR**. |
| **Household &amp; Sharing** | Owner / Member / Kid RBAC, invite links &amp; QR codes, weekly request quotas, fail-closed **Kid-Safe allowlists**, bedtime &amp; screen-time curfews, 1-click Panic Lockdown, supporter/expiration controls, and peer-to-peer **Library Exchange**. |
| **Built-In MCP Server** | Native JSON-RPC 2.0 Model Context Protocol endpoint (`POST /api/v1/mcp`) with scoped `vbr_` API keys (read-only or `mcp:write`) and enforced owner/kid boundaries — connect AI assistants with zero extra bridge containers ([MCP docs](https://vibarr.com/docs/#mcp)). |
| **Security &amp; Backups** | AES-256-GCM credential vault at rest, Argon2id, TOTP 2FA &amp; Passkeys, dial-time SSRF protection, Gluetun VPN kill-switch, `VACUUM INTO` verified backups, encrypted `.vbrbak` offsite mirror, and 100%-secret-scrubbed Support Bundles. |

> See the full feature tour and comparison at **[vibarr.com/#features](https://vibarr.com/#features)**.

### 18 Languages

Instant language switching across Setup, Login, Invites, Classic Mode, and Desktop Mode:

> English · Español · Français · Deutsch · Português · Italiano · Nederlands · 日本語 · 한국어 · 简体中文 · 繁體中文 · Русский · Українська · Polski · Čeština · Türkçe · Svenska · Magyar

---

## Quick Start

### Docker Compose (Recommended)

> **Custom setup?** Use the interactive **[Docker Command Builder](https://vibarr.com/download/#docker)** on [vibarr.com](https://vibarr.com/download/#docker) to generate tailored `docker-compose.yml` and `docker run` commands for NVIDIA/Intel/AMD GPUs, Unraid (`99:100`), reverse proxies, custom ports, or Gluetun VPN.

```yaml
services:
  vibarr:
    image: ghcr.io/vibarr-com/vibarr.com:latest
    container_name: vibarr
    init: true
    restart: unless-stopped
    ports:
      - "9705:9705"
    environment:
      - PUID=1000
      - PGID=1000
      - TZ=UTC
    volumes:
      - ./config:/config
      - /path/to/your/data:/data
    security_opt:
      - no-new-privileges:true
```

```bash
docker compose up -d
docker logs vibarr   # prints your one-time first-run setup link & token
```

### Linux One-Line Installer (SHA-256 Verified)

```bash
curl -fsSL https://raw.githubusercontent.com/Vibarr-com/Vibarr.com/main/scripts/install.sh | sh
```

### All Platforms &amp; Native Installers

Download `.msi` (Windows), `.dmg`/`.pkg` (macOS), `.deb`/`.rpm` (Linux), FreeBSD archives, or the [Unraid template](deploy/unraid-template.xml) from **[GitHub Releases](https://github.com/Vibarr-com/Vibarr.com/releases/latest)** — or follow the step-by-step guides at **[vibarr.com/download](https://vibarr.com/download/)**.

- **Full CLI flags, environment variables, data locations &amp; recovery switches:** [docs/CONFIGURATION.md](docs/CONFIGURATION.md)
- **Build from source &amp; developer checks:** [CONTRIBUTING.md](CONTRIBUTING.md)

---

## Privacy and outbound connections

**Vibarr sends zero analytics, zero telemetry, and zero crash reports.**

- Default outbound connections are strictly limited to TMDB metadata/images (`api.themoviedb.org`, `image.tmdb.org`), zero-telemetry `version.json` update checks (`vibarr.com` / `github.com`), and optional Apple iTunes 30-second theme previews (`itunes.apple.com`) — switch off update checks under **Settings → General → Check for Updates** and theme previews under **Settings → General → Online Theme Music Previews**.
- Inspect every outbound host Vibarr has contacted inside **Settings → Security &amp; Keys → Network Ledger**, or read our full security model at **[vibarr.com/security](https://vibarr.com/security/)**.
- **Report a vulnerability privately:** [GitHub Private Vulnerability Reporting](https://github.com/Vibarr-com/Vibarr.com/security/advisories/new)

---

<div align="center">
  <p>
    Built with care by <strong>Admin9705</strong> — <em>"Just Be a Bro"</em><br />
    <a href="https://vibarr.com">vibarr.com</a> ·
    <a href="https://github.com/Vibarr-com/Vibarr.com/releases">Releases</a> ·
    <a href="https://github.com/Vibarr-com/Vibarr.com/discussions">Discussions</a> ·
    <a href="https://vibarr.com/faq/">FAQ</a> ·
    <a href="https://vibarr.com/download/#docker">Docker Builder</a> ·
    <a href="https://vibarr.com/sponsor/">Donate</a> ·
    <a href="LICENSE">GPL-3.0 License</a>
  </p>
</div>
