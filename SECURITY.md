# Security Policy

## Reporting a Vulnerability

Please report security problems privately. Do not open a public issue.

Report here: https://github.com/Vibarr-com/Vibarr.com/security/advisories/new

You need a free GitHub account. The report is only visible to the maintainers.

Please include:
- What the problem is and which part of Vibarr it affects (page, API endpoint or component).
- The Vibarr version (shown under System) and how you run it (Docker, Unraid, Windows, macOS, Linux or FreeBSD).
- Short steps to reproduce it.
- What an attacker could do with it.
- A suggested fix, if you have one.

Please leave out real passwords, API keys and personal data. Use test values.

What to expect:
- Vibarr is a free, community-driven project maintained on a best-effort basis. We cannot guarantee a fixed response window (such as 7 days), but we review every report as soon as reasonably possible and are looking to add volunteer maintainers over time to help speed up triage and fixes.
- We will keep you updated as we investigate and work on a fix.
- We publish a fixed release and a security advisory, and we credit you there unless you ask us not to.
- Please give us a reasonable window to ship a fix before disclosing details publicly.

## Security Architecture

Vibarr is a self-hosted single-binary application. It sends no analytics, usage statistics or crash reports. The outbound calls it makes by default are listed in the README under "Privacy and outbound connections".

- **Default-Deny Authentication:** Every API endpoint requires a valid authenticated session or scoped API key unless explicitly allowlisted for setup, health, login, passkey sign-in, or invite redemption.
- **First-Run Setup Token:** Direct localhost and private LAN connections with a local `Host` header and no reverse-proxy headers can complete first-run setup without pasting a token. Any remote/public IP, reverse-proxied or tunneled request (`X-Forwarded-*`, `CF-Connecting-IP`, etc.), DNS-rebinding public `Host` header, or install with `VIBARR_SETUP_TOKEN` set requires the one-time setup token printed to the console.
- **Passkeys:** Optional passkey sign-in. Passkeys work only at an https address the owner listed under Trusted Origins, or at `http://localhost` on the computer Vibarr runs on; the list is never taken from a request. A passkey that looks copied is refused.
- **2FA & Single-Use Recovery:** Local TOTP 2FA (zero external QR services) with RFC 6238 single-use replay protection, constant-time code comparison, and atomic single-use recovery keys.
- **Rate Limiting & Brute-Force Protection:** Atomic locked rate limiters protect login, 2FA verification, and per-IP invite redemption.
- **Write-Only Secret Hygiene:** Indexer keys, Usenet provider logins, webhook tokens, SMTP passwords, TMDB keys, and IPTV stream URLs are never returned raw in API responses and are scrubbed from logs.
- **CSRF & Reverse-Proxy Safety:** Cross-site origin validation, peer-gated `X-Forwarded-*` trust (CIDR allowlist), subpath (`base_url`) normalization, and safe cookie flags.
- **SSRF & Filesystem Confinement:** Outbound webhook dial-time IP filtering, regular-file-only media/subtitle serving, confined upload roots, and atomic SQLite WAL writes.

## Supported Versions

Security fixes go into the latest release only. Please update to the newest release before you report a problem.
