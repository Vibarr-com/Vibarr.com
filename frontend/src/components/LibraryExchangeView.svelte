<script>
  import { onMount, onDestroy } from 'svelte';
  import QRCode from 'qrcode';
  import {
    Share2, Link2, Copy, Check, RefreshCw, ShieldCheck, Pause, Play,
    Trash2, Server, Film, Tv, Wifi, WifiOff, ArrowRightLeft, QrCode, X, Download
  } from '@lucide/svelte';
  import { t, tf } from '../lib/i18n.svelte.js';
  import { confirmAction } from '../lib/stores/confirm.svelte.js';
  import { copyText } from './settings/clipboard.js';

  let { onWatchPeer, onPeersChanged } = $props();

  let loading = $state(true);
  let error = $state('');
  let notice = $state('');

  let identity = $state({ server_id: '', server_name: 'My Vibarr Server', public_url: '' });
  let passes = $state([]);
  let peers = $state([]);

  // Create Exchange Pass state
  let serverName = $state('My Vibarr Server');
  let serverUrl = $state('');
  let passLabel = $state('');
  let passShareMovies = $state(true);
  let passShareTV = $state(true);
  let passAllowDownloads = $state(false);
  let passMaxStreams = $state(2);
  let passExpiresHours = $state(24);
  let creatingPass = $state(false);
  let createdPass = $state(null);
  let createdQRDataURL = $state('');
  let copiedPass = $state(false);

  // Connect to Friend's Server state
  let incomingPass = $state('');
  let offerMutual = $state(true);
  let allowPrivateNet = $state(false);
  let connectShareMovies = $state(true);
  let connectShareTV = $state(true);
  let connectMaxStreams = $state(2);
  let connecting = $state(false);

  // Mutual approval per-peer toggle state
  let mutualPrivateMap = $state({});
  let busyPeer = $state({});
  let revokingPassId = $state(0);
  let hydratedIdentity = false;
  let loadSeq = 0;
  let flashTimer = null;
  let copyTimer = null;

  function peerStatusLabel(peer) {
    if (peer.last_status === 'paused' || peer.share_paused) return t('Paused');
    return peer.last_status === 'online' ? t('Online') : t('Offline');
  }

  function isLikelyPrivateURL(raw) {
    const s = (raw || '').trim().toLowerCase();
    if (!s) return false;
    if (s.startsWith('http://')) return true;
    return /:\/\/(10\.|192\.168\.|172\.(1[6-9]|2\d|3[01])\.|100\.(6[4-9]|[7-9]\d|1[01]\d|12[0-7])\.)/.test(s);
  }

  // Decode vbrx1.<base64url> client-side for instant preview before connecting.
  const passPreview = $derived.by(() => {
    const cleaned = (incomingPass || '').replace(/\s+/g, '');
    if (!cleaned.startsWith('vbrx1.')) return null;
    try {
      const b64 = cleaned.slice(6).replace(/-/g, '+').replace(/_/g, '/');
      const pad = b64.length % 4 ? '='.repeat(4 - (b64.length % 4)) : '';
      const json = atob(b64 + pad);
      const obj = JSON.parse(json);
      if (obj && obj.v === 1 && obj.url && obj.tok && obj.sid) {
        return obj;
      }
    } catch {}
    return null;
  });

  // Never auto-enable private network peering from untrusted pasted URLs — owner must opt in explicitly.

  function flash(msg) {
    notice = msg;
    if (flashTimer) clearTimeout(flashTimer);
    flashTimer = setTimeout(() => {
      if (notice === msg) notice = '';
      flashTimer = null;
    }, 5000);
  }

  async function loadStatus(clearError = true) {
    const seq = ++loadSeq;
    loading = true;
    if (clearError) error = '';
    try {
      const res = await fetch('/api/v1/exchange/status');
      const data = await res.json().catch(() => ({}));
      if (seq !== loadSeq) return;
      if (!res.ok) {
        error = data.detail || t('Could not load Library Exchange settings.');
        return;
      }
      identity = data.identity || identity;
      if (!hydratedIdentity) {
        serverName = identity.server_name || 'My Vibarr Server';
        serverUrl = identity.public_url || data.suggested_url || '';
        hydratedIdentity = true;
      }
      passes = data.passes || [];
      peers = data.peers || [];
      const priv = {};
      for (const p of peers) {
        if (p.mutual_status === 'offered') {
          priv[p.id] = Object.prototype.hasOwnProperty.call(mutualPrivateMap, p.id)
            ? !!mutualPrivateMap[p.id]
            : false;
        }
      }
      mutualPrivateMap = priv;
    } catch {
      if (seq === loadSeq) error = t('Network error loading Library Exchange.');
    } finally {
      if (seq === loadSeq) loading = false;
    }
  }

  async function createPass(e) {
    e.preventDefault();
    error = '';
    creatingPass = true;
    try {
      const res = await fetch('/api/v1/exchange/passes', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          label: passLabel,
          server_name: serverName,
          server_url: serverUrl,
          share_movies: passShareMovies,
          share_tv: passShareTV,
          allow_downloads: passAllowDownloads,
          max_streams: Number(passMaxStreams) || 2,
          expires_hours: Number(passExpiresHours) || 24,
        }),
      });
      const data = await res.json().catch(() => ({}));
      if (!res.ok) {
        error = data.detail || t('Could not generate Exchange Pass.');
        return;
      }
      createdPass = data;
      createdQRDataURL = '';
      try {
        createdQRDataURL = await QRCode.toDataURL(data.pass_code, { width: 172, margin: 1 });
      } catch {}
      passLabel = '';
      passAllowDownloads = false;
      flash(t('Exchange Pass created — share it directly with another Vibarr owner.'));
      await loadStatus();
    } catch {
      error = t('Network error creating Exchange Pass.');
    } finally {
      creatingPass = false;
    }
  }

  async function copyCreatedPass() {
    if (!createdPass?.pass_code) return;
    const ok = await copyText(createdPass.pass_code, flash);
    if (ok) {
      copiedPass = true;
      if (copyTimer) clearTimeout(copyTimer);
      copyTimer = setTimeout(() => {
        copiedPass = false;
        copyTimer = null;
      }, 2500);
    }
  }

  async function revokePass(p) {
    if (revokingPassId) return;
    const ok = await confirmAction({
      title: t('Revoke Exchange Pass'),
      message: tf('Revoke Exchange Pass "{name}"?', { name: p.label || p.verification_code }),
      confirmLabel: t('Revoke'),
      tone: 'danger',
    });
    if (!ok) return;
    error = '';
    revokingPassId = p.id;
    try {
      const res = await fetch(`/api/v1/exchange/passes/${p.id}`, { method: 'DELETE' });
      const data = await res.json().catch(() => ({}));
      if (!res.ok) {
        error = data.detail || t('Could not revoke Exchange Pass.');
        return;
      }
      if (createdPass?.pass?.id === p.id) {
        createdPass = null;
        createdQRDataURL = '';
        copiedPass = false;
      }
      flash(t('Exchange Pass revoked.'));
      await loadStatus();
    } catch {
      error = t('Network error revoking Exchange Pass.');
    } finally {
      revokingPassId = 0;
    }
  }

  async function connectWithPass(e) {
    e.preventDefault();
    error = '';
    connecting = true;
    try {
      const res = await fetch('/api/v1/exchange/connect', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          pass_code: incomingPass,
          allow_private_net: allowPrivateNet,
          offer_mutual: offerMutual,
          my_server_name: serverName,
          my_server_url: serverUrl,
          share_movies: connectShareMovies,
          share_tv: connectShareTV,
          max_streams: Number(connectMaxStreams) || 2,
        }),
      });
      const data = await res.json().catch(() => ({}));
      if (!res.ok) {
        error = data.detail || t('Could not connect to peer server.');
        return;
      }
      incomingPass = '';
      flash(`${t('Connected to')} ${data.name}! ${t('Their shared library is now ready in Watch.')}`);
      await loadStatus();
      onPeersChanged?.();
    } catch {
      error = t('Network error connecting to peer server.');
    } finally {
      connecting = false;
    }
  }

  async function patchPeer(peer, patch, revertControl = null) {
    error = '';
    busyPeer = { ...busyPeer, [peer.id]: true };
    try {
      const res = await fetch(`/api/v1/exchange/peers/${peer.id}`, {
        method: 'PATCH',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(patch),
      });
      const data = await res.json().catch(() => ({}));
      if (res.ok) {
        await loadStatus();
        onPeersChanged?.();
      } else {
        revertControl?.();
        error = data.detail || t('Could not update peer settings.');
        await loadStatus(false);
      }
    } catch {
      revertControl?.();
      error = t('Network error updating peer settings.');
      await loadStatus(false);
    } finally {
      busyPeer = { ...busyPeer, [peer.id]: false };
    }
  }

  async function approveMutual(peer) {
    error = '';
    busyPeer = { ...busyPeer, [peer.id]: true };
    try {
      const res = await fetch(`/api/v1/exchange/peers/${peer.id}/approve-mutual`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ allow_private_net: !!mutualPrivateMap[peer.id] }),
      });
      const data = await res.json().catch(() => ({}));
      if (!res.ok) {
        error = data.detail || t('Could not verify and connect to mutual server.');
        return;
      }
      flash(`${t('Mutual exchange active with')} ${data.name}!`);
      await loadStatus();
      onPeersChanged?.();
    } catch {
      error = t('Network error approving mutual peer.');
    } finally {
      busyPeer = { ...busyPeer, [peer.id]: false };
    }
  }

  async function pingPeer(peer) {
    error = '';
    busyPeer = { ...busyPeer, [peer.id]: true };
    try {
      const res = await fetch(`/api/v1/exchange/peers/${peer.id}/ping`, { method: 'POST' });
      const data = await res.json().catch(() => ({}));
      if (res.ok) {
        if (data.online) flash(`${peer.name}: ${t('Online')} (${data.latency_ms} ms)`);
        else if (data.paused) flash(`${peer.name}: ${t('Sharing paused by remote owner')}`);
        else error = `${peer.name}: ${data.error || t('Offline')}`;
      } else {
        error = data.detail || t('Could not ping peer server.');
      }
      await loadStatus(!error);
    } catch {
      error = t('Network error pinging peer server.');
    } finally {
      busyPeer = { ...busyPeer, [peer.id]: false };
    }
  }

  async function removePeer(peer) {
    const ok = await confirmAction({
      title: t('Disconnect Peer Server'),
      message: tf('Disconnect and revoke Library Exchange access for "{name}"?', { name: peer.name }),
      confirmLabel: t('Disconnect'),
      tone: 'danger',
    });
    if (!ok) return;
    error = '';
    busyPeer = { ...busyPeer, [peer.id]: true };
    try {
      const res = await fetch(`/api/v1/exchange/peers/${peer.id}`, { method: 'DELETE' });
      const data = await res.json().catch(() => ({}));
      if (res.ok) {
        flash(`${t('Disconnected and revoked access for')} ${peer.name}.`);
        await loadStatus();
        onPeersChanged?.();
      } else {
        error = data.detail || t('Could not disconnect peer server.');
      }
    } catch {
      error = t('Network error disconnecting peer server.');
    } finally {
      busyPeer = { ...busyPeer, [peer.id]: false };
    }
  }

  const activePasses = $derived(passes.filter((p) => p.active));

  onMount(loadStatus);
  onDestroy(() => {
    if (flashTimer) clearTimeout(flashTimer);
    if (copyTimer) clearTimeout(copyTimer);
  });
</script>

<div class="ex-wrap">
  <section class="v-card ex-hero">
    <div class="ex-hero-head">
      <div>
        <span class="v-kicker">{t('OWNER-TO-OWNER LIBRARY EXCHANGE')}</span>
        <h2>{t('Share & Watch Libraries Directly Between Vibarr Servers')}</h2>
        <p class="ex-sub">
          {t('Pair directly with other Vibarr server owners using one-time Exchange Passes. No central cloud account, no shared passwords, and strictly isolated to owners only.')}
        </p>
      </div>
      <div class="ex-badge-pill">
        <ShieldCheck size={15} />
        <span>{t('Owner-Only · Encrypted Tokens')}</span>
      </div>
    </div>

    <div class="ex-id-row">
      <label class="v-field" for="ex-server-name">
        <span class="v-field-label">{t('Your Server Name')}</span>
        <input id="ex-server-name" name="ex_server_name" class="v-input" type="text" maxlength="64" bind:value={serverName} placeholder="e.g. Home Cinema" />
      </label>
      <label class="v-field" for="ex-server-url">
        <span class="v-field-label">{t('Your Reachable Server URL (HTTPS, Cloudflare Tunnel, or Tailscale)')}</span>
        <input id="ex-server-url" name="ex_server_url" class="v-input" type="url" maxlength="512" bind:value={serverUrl} placeholder="https://vibarr.yourdomain.com" />
      </label>
    </div>
  </section>

  {#if notice}
    <div class="ex-banner ok" role="status">
      <span><Check size={14} /> {notice}</span>
      <button type="button" class="ex-x" aria-label={t('Dismiss')} onclick={() => (notice = '')}><X size={13} /></button>
    </div>
  {/if}
  {#if error}
    <div class="ex-banner err" role="alert">
      <span>{error}</span>
      <button type="button" class="ex-x" aria-label={t('Dismiss')} onclick={() => (error = '')}><X size={13} /></button>
    </div>
  {/if}

  <div class="ex-two-col">
    <!-- Left Card: Create Exchange Pass -->
    <form class="v-card ex-panel" onsubmit={createPass}>
      <div class="ex-panel-head">
        <span class="ex-ic"><Share2 size={17} /></span>
        <div>
          <h3>{t('1. Invite Another Owner')}</h3>
          <p class="ex-mini">{t('Generate a single-use Exchange Pass to share your library.')}</p>
        </div>
      </div>

      <label class="v-field" for="ex-pass-label">
        <span class="v-field-label">{t('Label (Optional)')}</span>
        <input id="ex-pass-label" name="ex_pass_label" class="v-input" type="text" maxlength="80" bind:value={passLabel} placeholder={t('e.g. Dave’s Unraid Server')} />
      </label>

      <div class="ex-checks">
        <label class="ex-chk" for="ex-pass-movies">
          <input id="ex-pass-movies" name="ex_pass_movies" type="checkbox" bind:checked={passShareMovies} />
          <Film size={14} /> <span>{t('Share Movies')}</span>
        </label>
        <label class="ex-chk" for="ex-pass-tv">
          <input id="ex-pass-tv" name="ex_pass_tv" type="checkbox" bind:checked={passShareTV} />
          <Tv size={14} /> <span>{t('Share TV Shows')}</span>
        </label>
        <label class="ex-chk" for="ex-pass-downloads">
          <input id="ex-pass-downloads" name="ex_pass_downloads" type="checkbox" bind:checked={passAllowDownloads} />
          <Download size={14} /> <span>{t('Allow Downloads')}</span>
        </label>
      </div>

      <div class="ex-inline-2">
        <label class="v-field" for="ex-pass-streams">
          <span class="v-field-label">{t('Max Concurrent Streams')}</span>
          <select id="ex-pass-streams" name="ex_pass_streams" class="v-input" bind:value={passMaxStreams}>
            <option value={1}>1 {t('stream')}</option>
            <option value={2}>2 {t('streams')}</option>
            <option value={3}>3 {t('streams')}</option>
            <option value={4}>4 {t('streams')}</option>
          </select>
        </label>
        <label class="v-field" for="ex-pass-exp">
          <span class="v-field-label">{t('Pass Expires In')}</span>
          <select id="ex-pass-exp" name="ex_pass_exp" class="v-input" bind:value={passExpiresHours}>
            <option value={6}>6 {t('hours')}</option>
            <option value={24}>24 {t('hours')}</option>
            <option value={72}>3 {t('days')}</option>
            <option value={168}>7 {t('days')}</option>
          </select>
        </label>
      </div>

      <button type="submit" class="v-btn" disabled={creatingPass || (!passShareMovies && !passShareTV) || !serverUrl.trim()}>
        <QrCode size={15} /> {creatingPass ? t('Generating…') : t('Generate Exchange Pass')}
      </button>
      {#if !serverUrl.trim()}
        <p class="ex-hint">{t('Enter your reachable server URL above before generating a pass.')}</p>
      {:else if !passShareMovies && !passShareTV}
        <p class="ex-hint">{t('Select at least Movies or TV Shows to share.')}</p>
      {/if}

      {#if createdPass}
        <div class="ex-created-box" aria-live="polite">
          <div class="ex-created-top">
            <div>
              <span class="v-kicker">{t('VERIFICATION CODE')}</span>
              <div class="ex-ver-code mono">{createdPass.pass.verification_code}</div>
              <p class="ex-mini">{t('Confirm this code with the other owner to verify identity.')}</p>
            </div>
            {#if createdQRDataURL}
              <img class="ex-qr" src={createdQRDataURL} alt={t('Exchange Pass QR Code')} />
            {/if}
          </div>
          <code class="ex-pass-str mono">{createdPass.pass_code}</code>
          <button type="button" class="v-btn sm-p" onclick={copyCreatedPass}>
            {#if copiedPass}<Check size={14} /> {t('Copied Exchange Pass')}{:else}<Copy size={14} /> {t('Copy Exchange Pass')}{/if}
          </button>
        </div>
      {/if}
    </form>

    <!-- Right Card: Connect with Friend's Pass -->
    <form class="v-card ex-panel" onsubmit={connectWithPass}>
      <div class="ex-panel-head">
        <span class="ex-ic alt"><Link2 size={17} /></span>
        <div>
          <h3>{t('2. Connect to a Friend’s Server')}</h3>
          <p class="ex-mini">{t('Paste an Exchange Pass you received from another Vibarr owner.')}</p>
        </div>
      </div>

      <label class="v-field" for="ex-incoming-pass">
        <span class="v-field-label">{t('Exchange Pass')}</span>
        <textarea
          id="ex-incoming-pass"
          name="ex_incoming_pass"
          class="v-input ex-ta mono"
          rows="3"
          spellcheck="false"
          autocomplete="off"
          autocapitalize="off"
          bind:value={incomingPass}
          placeholder="vbrx1.eyJ2IjoxLC..."
          required
        ></textarea>
      </label>

      {#if passPreview}
        <div class="ex-preview">
          <div class="ex-prev-row">
            <strong data-no-i18n>{passPreview.name}</strong>
            <span class="v-pill emerald mono">{passPreview.code}</span>
          </div>
          <span class="ex-mini mono">{passPreview.url}</span>
          <div class="ex-prev-pills">
            {#if passPreview.mov}<span class="v-pill">{t('Movies')}</span>{/if}
            {#if passPreview.tv}<span class="v-pill">{t('TV Shows')}</span>{/if}
          </div>
        </div>
      {/if}

      <label class="ex-chk" for="ex-offer-mutual">
        <input id="ex-offer-mutual" name="ex_offer_mutual" type="checkbox" bind:checked={offerMutual} />
        <ArrowRightLeft size={14} />
        <span><strong>{t('Mutual Exchange')}</strong> — {t('offer my library back so we can watch each other’s shows')}</span>
      </label>

      {#if offerMutual}
        <div class="ex-checks indented">
          <label class="ex-chk" for="ex-conn-movies">
            <input id="ex-conn-movies" name="ex_conn_movies" type="checkbox" bind:checked={connectShareMovies} />
            <span>{t('Share my Movies')}</span>
          </label>
          <label class="ex-chk" for="ex-conn-tv">
            <input id="ex-conn-tv" name="ex_conn_tv" type="checkbox" bind:checked={connectShareTV} />
            <span>{t('Share my TV Shows')}</span>
          </label>
          <label class="v-field" for="ex-conn-streams" style="margin-top:4px;">
            <span class="v-field-label">{t('Max Streams For This Friend')}</span>
            <select id="ex-conn-streams" name="ex_conn_streams" class="v-input" bind:value={connectMaxStreams}>
              <option value={1}>1 {t('stream')}</option>
              <option value={2}>2 {t('streams')}</option>
              <option value={3}>3 {t('streams')}</option>
              <option value={4}>4 {t('streams')}</option>
            </select>
          </label>
        </div>
      {/if}

      <label class="ex-chk" for="ex-allow-private">
        <input id="ex-allow-private" name="ex_allow_private" type="checkbox" bind:checked={allowPrivateNet} />
        <span>{t('Allow Tailscale / WireGuard / private LAN address')}</span>
      </label>

      <button type="submit" class="v-btn" disabled={connecting || !passPreview}>
        <Server size={15} /> {connecting ? t('Connecting…') : t('Connect Server')}
      </button>
      {#if incomingPass.trim() && !passPreview}
        <p class="ex-hint warn" role="status">{t('Invalid Exchange Pass format — it should start with vbrx1.')}</p>
      {/if}
    </form>
  </div>

  <!-- Connected Peer Servers -->
  <section class="v-card ex-peers-sec">
    <div class="ex-sec-head">
      <div>
        <span class="v-kicker">{t('CONNECTED VIBARR SERVERS')} ({peers.length})</span>
        <h3>{t('Active Library Exchanges')}</h3>
      </div>
      <button type="button" class="v-btn-ghost sm-p" onclick={() => loadStatus()} disabled={loading}>
        <RefreshCw size={14} /> {t('Refresh')}
      </button>
    </div>

    {#if loading && peers.length === 0}
      <p class="ex-mini">{t('Loading connected servers…')}</p>
    {:else if peers.length === 0}
      <div class="ex-empty">
        <Server size={28} />
        <p>{t('No servers connected yet. Create an Exchange Pass above or paste one from a friend to start watching each other’s libraries.')}</p>
      </div>
    {:else}
      <div class="ex-peer-grid">
        {#each peers as peer (peer.id)}
          <article class="ex-peer-card">
            <div class="ex-peer-top">
              <div class="ex-peer-id">
                <div class="ex-peer-title">
                  <span class="ex-dot" class:on={peer.last_status === 'online'} class:paused={peer.last_status === 'paused' || peer.share_paused} role="img" aria-label={peerStatusLabel(peer)} title={peerStatusLabel(peer)}></span>
                  <h4 data-no-i18n>{peer.name}</h4>
                  {#if peer.verification_code}
                    <span class="v-pill mono">{peer.verification_code}</span>
                  {/if}
                </div>
                <div class="ex-peer-meta">
                  {#if peer.last_status === 'online'}
                    <span class="v-pill emerald"><Wifi size={11} /> {t('Online')}{peer.last_ping_ms > 0 ? ` · ${peer.last_ping_ms}ms` : ''}</span>
                  {:else if peer.last_status === 'paused'}
                    <span class="v-pill amber">{t('Remote Paused')}</span>
                  {:else if peer.last_status === 'revoked'}
                    <span class="v-pill red">{t('Revoked')}</span>
                  {:else}
                    <span class="v-pill"><WifiOff size={11} /> {t('Offline')}</span>
                  {/if}
                  {#if peer.can_watch_remote}
                    <span class="v-pill indigo">{peer.remote_movies_count} {t('Movies')} · {peer.remote_tv_count} {t('TV')}</span>
                  {/if}
                  {#if peer.remote_allow_downloads}
                    <span class="v-pill emerald"><Download size={11} /> {t('Downloads enabled')}</span>
                  {/if}
                  {#if peer.share_paused}
                    <span class="v-pill amber">{t('Outgoing Paused')}</span>
                  {/if}
                </div>
              </div>
              {#if peer.can_watch_remote && onWatchPeer}
                <button type="button" class="v-btn sm-p" onclick={() => onWatchPeer(peer)}>
                  <Play size={13} /> {t('Watch Library')}
                </button>
              {/if}
            </div>

            {#if peer.mutual_status === 'offered' && peer.pending_mutual_url}
              <div class="ex-mutual-offer">
                <div>
                  <strong>{t('Mutual Exchange Offered')}</strong>
                  <p class="ex-mini">{peer.name} {t('also offered to share their library from')} <code class="mono">{peer.pending_mutual_url}</code></p>
                  <label class="ex-chk compact" for={'ex-mut-priv-' + peer.id}>
                    <input
                      id={'ex-mut-priv-' + peer.id}
                      name={'ex_mut_priv_' + peer.id}
                      type="checkbox"
                      checked={!!mutualPrivateMap[peer.id]}
                      onchange={(e) => (mutualPrivateMap = { ...mutualPrivateMap, [peer.id]: e.currentTarget.checked })}
                    />
                    <span>{t('Allow LAN / Tailscale URL')}</span>
                  </label>
                </div>
                <button type="button" class="v-btn sm-p" disabled={busyPeer[peer.id]} onclick={() => approveMutual(peer)}>
                  <ArrowRightLeft size={13} /> {t('Approve & Connect Back')}
                </button>
              </div>
            {/if}

            <div class="ex-peer-controls">
              <label class="ex-chk compact" for={'ex-pmov-' + peer.id}>
                <input
                  id={'ex-pmov-' + peer.id}
                  name={'ex_pmov_' + peer.id}
                  type="checkbox"
                  checked={peer.share_movies}
                  disabled={busyPeer[peer.id]}
                  onchange={(e) => {
                    const el = e.currentTarget;
                    const prev = peer.share_movies;
                    patchPeer(peer, { share_movies: el.checked }, () => { el.checked = prev; });
                  }}
                />
                <span>{t('Share Movies')}</span>
              </label>
              <label class="ex-chk compact" for={'ex-ptv-' + peer.id}>
                <input
                  id={'ex-ptv-' + peer.id}
                  name={'ex_ptv_' + peer.id}
                  type="checkbox"
                  checked={peer.share_tv}
                  disabled={busyPeer[peer.id]}
                  onchange={(e) => {
                    const el = e.currentTarget;
                    const prev = peer.share_tv;
                    patchPeer(peer, { share_tv: el.checked }, () => { el.checked = prev; });
                  }}
                />
                <span>{t('Share TV')}</span>
              </label>
              <label class="ex-chk compact" for={'ex-pdl-' + peer.id}>
                <input
                  id={'ex-pdl-' + peer.id}
                  name={'ex_pdl_' + peer.id}
                  type="checkbox"
                  checked={Boolean(peer.allow_downloads)}
                  disabled={busyPeer[peer.id]}
                  onchange={(e) => {
                    const el = e.currentTarget;
                    const prev = Boolean(peer.allow_downloads);
                    patchPeer(peer, { allow_downloads: el.checked }, () => { el.checked = prev; });
                  }}
                />
                <span>{t('Allow Downloads')}</span>
              </label>
              <label class="ex-stream-sel" for={'ex-pstr-' + peer.id}>
                <span>{t('Streams')}</span>
                <select
                  id={'ex-pstr-' + peer.id}
                  name={'ex_pstr_' + peer.id}
                  class="v-input"
                  value={peer.max_streams}
                  disabled={busyPeer[peer.id]}
                  onchange={(e) => {
                    const el = e.currentTarget;
                    const prev = peer.max_streams;
                    patchPeer(peer, { max_streams: Number(el.value) }, () => { el.value = String(prev); });
                  }}
                >
                  <option value={1}>1</option>
                  <option value={2}>2</option>
                  <option value={3}>3</option>
                  <option value={4}>4</option>
                </select>
              </label>
            </div>

            <div class="ex-peer-acts">
              {#if peer.can_watch_remote}
                <button type="button" class="v-btn-ghost sm-p" disabled={busyPeer[peer.id]} onclick={() => pingPeer(peer)}>
                  <RefreshCw size={13} /> {t('Ping')}
                </button>
              {/if}
              <button
                type="button"
                class="v-btn-ghost sm-p"
                disabled={busyPeer[peer.id]}
                onclick={() => patchPeer(peer, { share_paused: !peer.share_paused })}
              >
                {#if peer.share_paused}<Play size={13} /> {t('Resume Sharing')}{:else}<Pause size={13} /> {t('Pause Sharing')}{/if}
              </button>
              <button type="button" class="v-btn-danger sm-p" disabled={busyPeer[peer.id]} onclick={() => removePeer(peer)}>
                <Trash2 size={13} /> {t('Revoke & Disconnect')}
              </button>
            </div>
          </article>
        {/each}
      </div>
    {/if}
  </section>

  {#if activePasses.length > 0}
    <section class="v-card ex-passes-sec">
      <span class="v-kicker">{t('UNUSED EXCHANGE PASSES')} ({activePasses.length})</span>
      <div class="ex-pass-list">
        {#each activePasses as p (p.id)}
          <div class="ex-pass-row">
            <div>
              <strong data-no-i18n>{p.label || t('Exchange Pass')}</strong>
              <span class="ex-mini mono"> · {p.verification_code} · {t('Expires')} {p.expires_at ? p.expires_at.slice(0, 16).replace('T', ' ') : '—'} UTC</span>
            </div>
            <button type="button" class="v-btn-danger sm-p" disabled={revokingPassId === p.id} onclick={() => revokePass(p)}>
              <Trash2 size={13} /> {revokingPassId === p.id ? t('Revoking…') : t('Revoke')}
            </button>
          </div>
        {/each}
      </div>
    </section>
  {/if}
</div>

<style>
  .ex-wrap { display: flex; flex-direction: column; gap: 16px; }
  .ex-hero { padding: 20px; display: flex; flex-direction: column; gap: 16px; }
  .ex-hero-head { display: flex; justify-content: space-between; align-items: flex-start; gap: 14px; flex-wrap: wrap; }
  .ex-hero h2 { margin: 4px 0 6px; font-size: 1.25rem; }
  .ex-sub { margin: 0; color: var(--text-muted, #94a3b8); font-size: 0.88rem; max-width: 720px; }
  .ex-badge-pill {
    display: inline-flex; align-items: center; gap: 6px; padding: 6px 12px; border-radius: 999px;
    background: rgba(34, 197, 94, 0.14); color: #4ade80; border: 1px solid rgba(34, 197, 94, 0.35);
    font-size: 0.78rem; font-weight: 600;
  }
  .ex-id-row { display: grid; grid-template-columns: minmax(200px, 1fr) minmax(260px, 2fr); gap: 12px; }
  .ex-two-col { display: grid; grid-template-columns: repeat(auto-fit, minmax(min(330px, 100%), 1fr)); gap: 16px; }
  .ex-panel { padding: 18px; display: flex; flex-direction: column; gap: 13px; }
  .ex-panel-head { display: flex; align-items: center; gap: 12px; }
  .ex-panel-head h3 { margin: 0; font-size: 1.02rem; }
  .ex-ic {
    width: 36px; height: 36px; border-radius: 10px; display: grid; place-items: center; flex-shrink: 0;
    background: rgba(99, 102, 241, 0.18); color: #a5b4fc; border: 1px solid rgba(99, 102, 241, 0.35);
  }
  .ex-ic.alt { background: rgba(16, 185, 129, 0.16); color: #34d399; border-color: rgba(16, 185, 129, 0.35); }
  .ex-mini { margin: 2px 0 0; font-size: 0.8rem; color: var(--text-muted, #94a3b8); }
  .ex-checks { display: flex; flex-wrap: wrap; gap: 14px; }
  .ex-checks.indented { padding-left: 22px; }
  .ex-chk { display: inline-flex; align-items: center; gap: 7px; font-size: 0.84rem; cursor: pointer; }
  .ex-chk.compact { font-size: 0.8rem; }
  .ex-inline-2 { display: grid; grid-template-columns: 1fr 1fr; gap: 10px; }
  .ex-ta { resize: vertical; font-size: 0.78rem; line-height: 1.35; }
  .ex-created-box {
    margin-top: 4px; padding: 14px; border-radius: 12px; display: flex; flex-direction: column; gap: 10px;
    background: rgba(15, 23, 42, 0.65); border: 1px solid rgba(99, 102, 241, 0.38);
  }
  .ex-created-top { display: flex; justify-content: space-between; align-items: center; gap: 12px; }
  .ex-ver-code { font-size: 1.35rem; font-weight: 800; letter-spacing: 0.08em; color: #a5b4fc; margin: 4px 0; }
  .ex-qr { width: 124px; height: 124px; border-radius: 8px; background: #fff; padding: 4px; }
  .ex-pass-str {
    display: block; padding: 8px 10px; border-radius: 8px; background: rgba(2, 6, 23, 0.7);
    font-size: 0.72rem; word-break: break-all; max-height: 78px; overflow: auto;
  }
  .ex-preview {
    padding: 11px 13px; border-radius: 10px; display: flex; flex-direction: column; gap: 6px;
    background: rgba(16, 185, 129, 0.1); border: 1px solid rgba(16, 185, 129, 0.32);
  }
  .ex-prev-row { display: flex; justify-content: space-between; align-items: center; gap: 8px; }
  .ex-prev-pills { display: flex; gap: 6px; }
  .ex-banner {
    display: flex; justify-content: space-between; align-items: center; gap: 10px;
    padding: 10px 14px; border-radius: 10px; font-size: 0.85rem;
  }
  .ex-banner.ok { background: rgba(34, 197, 94, 0.14); border: 1px solid rgba(34, 197, 94, 0.35); color: #86efac; }
  .ex-banner.err { background: rgba(239, 68, 68, 0.14); border: 1px solid rgba(239, 68, 68, 0.35); color: #fca5a5; }
  .ex-x { background: transparent; border: 0; color: inherit; cursor: pointer; padding: 2px; }
  .ex-peers-sec, .ex-passes-sec { padding: 18px; display: flex; flex-direction: column; gap: 14px; }
  .ex-sec-head { display: flex; justify-content: space-between; align-items: center; gap: 10px; }
  .ex-sec-head h3 { margin: 2px 0 0; font-size: 1.04rem; }
  .ex-empty { text-align: center; padding: 24px 12px; color: var(--text-muted, #94a3b8); display: flex; flex-direction: column; align-items: center; gap: 8px; }
  .ex-peer-grid { display: grid; grid-template-columns: repeat(auto-fill, minmax(min(340px, 100%), 1fr)); gap: 14px; }
  .ex-peer-card {
    padding: 15px; border-radius: 12px; display: flex; flex-direction: column; gap: 12px;
    background: rgba(15, 23, 42, 0.52); border: 1px solid rgba(148, 163, 184, 0.16);
  }
  .ex-peer-top { display: flex; justify-content: space-between; align-items: flex-start; gap: 10px; }
  .ex-peer-title { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
  .ex-peer-title h4 { margin: 0; font-size: 1rem; }
  .ex-dot { width: 9px; height: 9px; border-radius: 50%; background: #64748b; flex-shrink: 0; }
  .ex-dot.on { background: #22c55e; box-shadow: 0 0 8px rgba(34, 197, 94, 0.65); }
  .ex-dot.paused { background: #f59e0b; }
  .ex-peer-meta { display: flex; flex-wrap: wrap; gap: 6px; margin-top: 6px; }
  .ex-mutual-offer {
    padding: 11px 12px; border-radius: 10px; display: flex; justify-content: space-between; align-items: center; gap: 12px; flex-wrap: wrap;
    background: rgba(99, 102, 241, 0.14); border: 1px solid rgba(99, 102, 241, 0.35);
  }
  .ex-peer-controls { display: flex; align-items: center; gap: 14px; flex-wrap: wrap; padding-top: 4px; border-top: 1px solid rgba(148, 163, 184, 0.12); }
  .ex-stream-sel { display: inline-flex; align-items: center; gap: 6px; font-size: 0.8rem; }
  .ex-stream-sel select { width: 64px; padding: 4px 8px; }
  .ex-peer-acts { display: flex; gap: 8px; flex-wrap: wrap; }
  .ex-pass-list { display: flex; flex-direction: column; gap: 8px; }
  .ex-pass-row {
    display: flex; justify-content: space-between; align-items: center; gap: 10px; padding: 9px 12px;
    border-radius: 9px; background: rgba(15, 23, 42, 0.48); border: 1px solid rgba(148, 163, 184, 0.14);
  }
  .mono { font-family: ui-monospace, SFMono-Regular, Menlo, monospace; }
  .ex-hint { margin: -4px 0 0; font-size: 0.78rem; color: var(--text-muted, #94a3b8); }
  .ex-hint.warn { color: #fbbf24; }
  @media (pointer: coarse) {
    .ex-x { min-width: 40px; min-height: 40px; display: inline-grid; place-items: center; }
    .sm-p { min-height: 40px; padding-left: 14px; padding-right: 14px; }
  }
  @media (max-width: 720px) {
    .ex-id-row { grid-template-columns: 1fr; }
    .ex-inline-2 { grid-template-columns: 1fr; }
    .ex-created-top { flex-wrap: wrap; }
    .ex-pass-row { flex-wrap: wrap; }
  }
</style>
