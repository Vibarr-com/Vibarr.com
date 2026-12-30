<script>
  import { onMount, onDestroy } from 'svelte';
  import QRCode from 'qrcode';
  import {
    Smartphone, Tv, QrCode, Check, Copy, Trash2, RefreshCw, ShieldCheck, X
  } from '@lucide/svelte';
  import { t } from '../lib/i18n.svelte.js';
  import { copyText } from './settings/clipboard.js';

  let loading = $state(true);
  let error = $state('');
  let notice = $state('');

  let serverName = $state('My Vibarr Server');
  let serverUrl = $state('');
  let hlsRemux = $state(false);
  let devices = $state([]);
  let requiresPasswordSession = $state(false);
  let pinSession = $state(false);

  // QR Pairing state (iPhone / iPad / Mac)
  let creatingQR = $state(false);
  let qrResult = $state(null);
  let qrImage = $state('');
  let copiedPayload = $state(false);
  let qrExpired = $state(false);
  let revokingId = $state(0);
  let flashTimer = null;
  let copyTimer = null;
  let qrExpireTimer = null;

  // Apple TV 6-char Quick Connect state
  let tvCode = $state('');
  let approvingTV = $state(false);

  function flash(msg) {
    notice = msg;
    if (flashTimer) clearTimeout(flashTimer);
    flashTimer = setTimeout(() => {
      if (notice === msg) notice = '';
      flashTimer = null;
    }, 5000);
  }

  let loadSeq = 0;

  async function loadDevices() {
    const seq = ++loadSeq;
    loading = true;
    error = '';
    try {
      const [res, authRes] = await Promise.all([
        fetch('/api/v1/connect/devices'),
        fetch('/api/v1/auth/status').catch(() => null),
      ]);
      if (seq !== loadSeq) return;
      if (authRes && authRes.ok) {
        const st = await authRes.json().catch(() => ({}));
        if (seq !== loadSeq) return;
        requiresPasswordSession = Boolean(st.bypass_active || st.no_auth_active);
        pinSession = st.user?.auth_method === 'pin_session';
      }
      const data = await res.json().catch(() => ({}));
      if (seq !== loadSeq) return;
      if (!res.ok) {
        error = data.detail || t('Could not load connected devices.');
        return;
      }
      serverName = data.server_name || serverName;
      if (!serverUrl) serverUrl = data.suggested_url || '';
      hlsRemux = !!data.hls_remux;
      devices = data.devices || [];
    } catch {
      if (seq === loadSeq) error = t('Network error loading connected devices.');
    } finally {
      if (seq === loadSeq) loading = false;
    }
  }

  async function generateQR(e) {
    e.preventDefault();
    error = '';
    creatingQR = true;
    try {
      const res = await fetch('/api/v1/connect/qr', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ server_url: serverUrl }),
      });
      const data = await res.json().catch(() => ({}));
      if (!res.ok) {
        error = data.detail || t('Could not generate device pairing QR code.');
        return;
      }
      qrResult = data;
      qrExpired = false;
      qrImage = '';
      if (qrExpireTimer) clearTimeout(qrExpireTimer);
      const ttlMs = Math.max(1000, ((Number(data.expires_in_seconds) || 600) * 1000));
      qrExpireTimer = setTimeout(() => {
        qrExpired = true;
        qrImage = '';
        qrExpireTimer = null;
      }, ttlMs);
      try {
        qrImage = await QRCode.toDataURL(data.payload, { width: 184, margin: 1 });
      } catch {}
      if (qrImage) {
        flash(t('Pairing QR ready — scan it in the Vibarr Apple app within 10 minutes.'));
      } else {
        flash(t('Pairing code created — copy the pairing payload below within 10 minutes.'));
      }
    } catch {
      error = t('Network error generating pairing QR.');
    } finally {
      creatingQR = false;
    }
  }

  async function copyQRPayload() {
    if (!qrResult?.payload) return;
    if (await copyText(qrResult.payload, flash)) {
      copiedPayload = true;
      if (copyTimer) clearTimeout(copyTimer);
      copyTimer = setTimeout(() => {
        copiedPayload = false;
        copyTimer = null;
      }, 2500);
    }
  }

  async function approveTVCode(e) {
    e.preventDefault();
    error = '';
    approvingTV = true;
    try {
      const res = await fetch('/api/v1/connect/quick-code/approve', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ code: tvCode }),
      });
      const data = await res.json().catch(() => ({}));
      if (!res.ok) {
        error = data.detail || t('Quick Connect code is invalid or expired.');
        return;
      }
      tvCode = '';
      flash(`${t('Approved')} ${data.device_name || 'Apple TV'}! ${t('Your TV will sign in automatically.')}`);
      await loadDevices();
    } catch {
      error = t('Network error approving TV code.');
    } finally {
      approvingTV = false;
    }
  }

  async function revokeDevice(dev) {
    if (revokingId) return;
    if (!confirm(`${t('Sign out')} "${dev.device_name || t('this device')}"? ${t('It will need to pair again to watch your library.')}`)) return;
    error = '';
    revokingId = dev.id;
    try {
      const res = await fetch(`/api/v1/connect/devices/${dev.id}`, { method: 'DELETE' });
      const data = await res.json().catch(() => ({}));
      if (!res.ok) {
        error = data.detail || t('Could not sign out device.');
        return;
      }
      flash(`${t('Signed out')} ${dev.device_name}.`);
      await loadDevices();
    } catch {
      error = t('Network error signing out device.');
    } finally {
      revokingId = 0;
    }
  }

  function platformLabel(p) {
    switch ((p || '').toLowerCase()) {
      case 'ios': return 'iPhone (iOS)';
      case 'ipados': return 'iPad (iPadOS)';
      case 'tvos': return 'Apple TV (tvOS)';
      case 'macos': return 'Mac (macOS)';
      case 'visionos': return 'Apple Vision';
      default: return 'Apple Device';
    }
  }

  onMount(loadDevices);
  onDestroy(() => {
    if (flashTimer) clearTimeout(flashTimer);
    if (copyTimer) clearTimeout(copyTimer);
    if (qrExpireTimer) clearTimeout(qrExpireTimer);
  });
</script>

<div class="cd-wrap">
  <section class="v-card cd-hero">
    <div class="cd-hero-row">
      <div>
        <h2>{t('Connect iPhone, iPad & Apple TV Without a Central Account')}</h2>
        <p class="cd-sub">
          {t('Pair Apple devices directly to your Vibarr server using a 1-tap QR scan or a 6-character Apple TV Quick Connect code. Paired devices receive strictly Watch-Only tokens.')}
        </p>
      </div>
      <div class="cd-pills">
        <span class="v-pill emerald"><ShieldCheck size={12} /> {t('Watch-Only Scope')}</span>
        <span class="v-pill indigo">{hlsRemux ? t('Direct Play + MKV Remux Ready') : t('Direct Play Ready')}</span>
      </div>
    </div>
  </section>

  {#if requiresPasswordSession}
    <div class="cd-banner warn" role="status">
      <span>{t('Sign in with your password session to generate pairing codes, approve Apple TVs, or sign out companion devices.')}</span>
    </div>
  {:else if pinSession}
    <div class="cd-banner warn" role="status">
      <span>{t('Sign in with your password to pair a device. A quick-switch PIN is not enough.')}</span>
    </div>
  {/if}
  {#if notice}
    <div class="cd-banner ok" role="status">
      <span><Check size={14} /> {notice}</span>
      <button type="button" class="cd-x" aria-label={t('Dismiss')} onclick={() => (notice = '')}><X size={13} /></button>
    </div>
  {/if}
  {#if error}
    <div class="cd-banner err" role="alert">
      <span>{error}</span>
      <button type="button" class="cd-x" aria-label={t('Dismiss')} onclick={() => (error = '')}><X size={13} /></button>
    </div>
  {/if}

  <div class="cd-two-col">
    <!-- Card 1: QR Pairing for iPhone / iPad / Mac -->
    <form class="v-card cd-card" onsubmit={generateQR}>
      <div class="cd-head">
        <span class="cd-ic"><Smartphone size={17} /></span>
        <div>
          <h3>{t('iPhone, iPad & Mac (QR Pair)')}</h3>
          <p class="cd-mini">{t('Scan once in the Vibarr Apple app — zero passwords typed on mobile.')}</p>
        </div>
      </div>

      <label class="v-field" for="cd-server-url">
        <span class="v-field-label">{t('Server URL for Mobile App')}</span>
        <input id="cd-server-url" name="cd_server_url" class="v-input" type="url" bind:value={serverUrl} placeholder="https://vibarr.yourdomain.com" required />
      </label>

      <button type="submit" class="v-btn" disabled={requiresPasswordSession || pinSession || creatingQR || !serverUrl.trim()}>
        <QrCode size={15} /> {creatingQR ? t('Generating…') : t('Generate Pairing QR')}
      </button>

      {#if qrResult}
        <div class="cd-qr-box" aria-live="polite">
          {#if qrExpired}
            <div class="cd-qr-info">
              <span class="v-kicker">{t('PAIRING CODE EXPIRED')}</span>
              <p class="cd-mini">{t('This single-use pairing code has expired. Generate a new QR code to pair a device.')}</p>
            </div>
          {:else}
            {#if qrImage}
              <img class="cd-qr-img" src={qrImage} alt={t('Device Pairing QR Code')} />
            {/if}
            <div class="cd-qr-info">
              <span class="v-kicker">{t('EXPIRES IN 10 MINUTES · SINGLE USE')}</span>
              <p class="cd-mini">{serverName} · <code class="mono">{qrResult.server_url}</code></p>
              {#if qrResult.payload}
                <code class="cd-payload mono">{qrResult.payload}</code>
              {/if}
              <button type="button" class="v-btn-ghost sm-p" onclick={copyQRPayload}>
                {#if copiedPayload}<Check size={13} /> {t('Copied Pairing Code')}{:else}<Copy size={13} /> {t('Copy Pairing Code')}{/if}
              </button>
            </div>
          {/if}
        </div>
      {/if}
    </form>

    <!-- Card 2: Apple TV 6-Char Quick Connect -->
    <form class="v-card cd-card" onsubmit={approveTVCode}>
      <div class="cd-head">
        <span class="cd-ic alt"><Tv size={17} /></span>
        <div>
          <h3>{t('Apple TV Quick Connect')}</h3>
          <p class="cd-mini">{t('Enter the 6-character code displayed on your TV screen to sign in instantly.')}</p>
        </div>
      </div>

      <label class="v-field" for="cd-tv-code">
        <span class="v-field-label">{t('6-Character TV Code')}</span>
        <input
          id="cd-tv-code"
          name="cd_tv_code"
          class="v-input cd-code-in mono"
          type="text"
          maxlength="9"
          autocomplete="off"
          placeholder="K7M-4P2"
          bind:value={tvCode}
          required
        />
      </label>

      <button type="submit" class="v-btn" disabled={requiresPasswordSession || pinSession || approvingTV || tvCode.replace(/[^A-Za-z0-9]/g, '').length !== 6}>
        <Check size={15} /> {approvingTV ? t('Approving…') : t('Approve Apple TV')}
      </button>

      <p class="cd-mini">
        {t('Works over local Wi-Fi, Tailscale, or HTTPS reverse proxy — never requires typing a password with your Apple TV remote.')}
      </p>
    </form>
  </div>

  <!-- Connected Devices List -->
  <section class="v-card cd-list-sec">
    <div class="cd-list-head">
      <div>
        <span class="v-kicker">{t('PAIRED WATCH DEVICES')} ({devices.length})</span>
        <h3>{t('Active Apple & Companion Devices')}</h3>
      </div>
      <button type="button" class="v-btn-ghost sm-p" onclick={loadDevices} disabled={loading}>
        <RefreshCw size={14} /> {t('Refresh')}
      </button>
    </div>

    {#if loading && devices.length === 0}
      <p class="cd-mini">{t('Loading paired devices…')}</p>
    {:else if error && devices.length === 0}
      <p class="cd-mini">{error}</p>
    {:else if devices.length === 0}
      <p class="cd-mini">{t('No watch devices paired yet. Generate a QR code or approve an Apple TV code above.')}</p>
    {:else}
      <div class="cd-dev-list">
        {#each devices as dev (dev.id)}
          <div class="cd-dev-row">
            <div class="cd-dev-info">
              <strong>{dev.device_name}</strong>
              <div class="cd-dev-meta">
                <span class="v-pill indigo">{platformLabel(dev.platform)}</span>
                {#if dev.username}<span class="v-pill">{dev.username}</span>{/if}
                <span class="v-pill emerald">{t('Watch-Only')}</span>
                {#if dev.last_seen_at}
                  <span class="cd-mini">{t('Last active')} {dev.last_seen_at.slice(0, 16).replace('T', ' ')} UTC</span>
                {/if}
              </div>
            </div>
            <button type="button" class="v-btn-danger sm-p" disabled={requiresPasswordSession || revokingId === dev.id} onclick={() => revokeDevice(dev)}>
              <Trash2 size={13} /> {revokingId === dev.id ? t('Signing Out…') : t('Sign Out')}
            </button>
          </div>
        {/each}
      </div>
    {/if}
  </section>
</div>

<style>
  .cd-wrap { display: flex; flex-direction: column; gap: 16px; }
  .cd-hero { padding: 20px; }
  .cd-hero-row { display: flex; justify-content: space-between; align-items: flex-start; gap: 14px; flex-wrap: wrap; }
  .cd-hero h2 { margin: 4px 0 6px; font-size: 1.2rem; }
  .cd-sub { margin: 0; color: var(--text-muted, #94a3b8); font-size: 0.88rem; max-width: 720px; }
  .cd-pills { display: flex; gap: 8px; flex-wrap: wrap; }
  .cd-two-col { display: grid; grid-template-columns: repeat(auto-fit, minmax(min(320px, 100%), 1fr)); gap: 16px; }
  .cd-card { padding: 18px; display: flex; flex-direction: column; gap: 13px; }
  .cd-head { display: flex; align-items: center; gap: 12px; }
  .cd-head h3 { margin: 0; font-size: 1.02rem; }
  .cd-ic {
    width: 36px; height: 36px; border-radius: 10px; display: grid; place-items: center; flex-shrink: 0;
    background: rgba(99, 102, 241, 0.18); color: #a5b4fc; border: 1px solid rgba(99, 102, 241, 0.35);
  }
  .cd-ic.alt { background: rgba(16, 185, 129, 0.16); color: #34d399; border-color: rgba(16, 185, 129, 0.35); }
  .cd-mini { margin: 2px 0 0; font-size: 0.8rem; color: var(--text-muted, #94a3b8); }
  .cd-qr-box {
    display: flex; align-items: center; gap: 14px; padding: 12px; border-radius: 12px;
    background: rgba(15, 23, 42, 0.6); border: 1px solid rgba(99, 102, 241, 0.35);
  }
  .cd-qr-img { width: 132px; height: 132px; border-radius: 8px; background: #fff; padding: 4px; flex-shrink: 0; }
  .cd-qr-info { display: flex; flex-direction: column; gap: 8px; min-width: 0; }
  .cd-payload {
    font-size: 0.72rem; padding: 6px 8px; border-radius: 7px; word-break: break-all;
    background: rgba(2, 6, 23, 0.7); border: 1px solid rgba(148, 163, 184, 0.22); color: #cbd5e1;
    max-height: 76px; overflow-y: auto; user-select: all;
  }
  .cd-code-in { font-size: 1.35rem; font-weight: 800; letter-spacing: 0.18em; text-transform: uppercase; text-align: center; }
  .cd-banner {
    display: flex; justify-content: space-between; align-items: center; gap: 10px;
    padding: 10px 14px; border-radius: 10px; font-size: 0.85rem;
  }
  .cd-banner.ok { background: rgba(34, 197, 94, 0.14); border: 1px solid rgba(34, 197, 94, 0.35); color: #86efac; }
  .cd-banner.warn { background: rgba(245, 158, 11, 0.14); border: 1px solid rgba(245, 158, 11, 0.35); color: #fcd34d; }
  .cd-banner.err { background: rgba(239, 68, 68, 0.14); border: 1px solid rgba(239, 68, 68, 0.35); color: #fca5a5; }
  .cd-x { background: transparent; border: 0; color: inherit; cursor: pointer; padding: 2px; }
  .cd-list-sec { padding: 18px; display: flex; flex-direction: column; gap: 12px; }
  .cd-list-head { display: flex; justify-content: space-between; align-items: center; gap: 10px; }
  .cd-list-head h3 { margin: 2px 0 0; font-size: 1.02rem; }
  .cd-dev-list { display: flex; flex-direction: column; gap: 8px; }
  .cd-dev-row {
    display: flex; justify-content: space-between; align-items: center; gap: 12px; flex-wrap: wrap;
    padding: 11px 13px; border-radius: 10px;
    background: rgba(15, 23, 42, 0.5); border: 1px solid rgba(148, 163, 184, 0.15);
  }
  .cd-dev-meta { display: flex; gap: 6px; align-items: center; flex-wrap: wrap; margin-top: 5px; }
  .mono { font-family: ui-monospace, SFMono-Regular, Menlo, monospace; }
</style>
