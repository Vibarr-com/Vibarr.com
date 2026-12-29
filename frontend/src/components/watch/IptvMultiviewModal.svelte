<script>
  import { onMount, onDestroy } from 'svelte';
  import {
    AlertTriangle, LayoutGrid, Maximize, Radio, RefreshCw, Volume2, VolumeX, X, Zap,
  } from '@lucide/svelte';
  import { t, uiLocale } from '../../lib/i18n.svelte.js';
  import { portal } from '../../lib/portal.js';
  import { trapFocus } from '../../lib/a11y.js';
  import { apiUrl } from '../../lib/base.js';
  import { playLiveStream } from '../../lib/liveStream.js';
  import { apiGet, apiPost, apiErrorMessage } from '../../lib/api/client.js';

  let {
    open = true,
    channels = [],
    initialChannels = [],
    initialLayout = '1x2',
    preferRemux = false,
    onClose,
    onNotice,
  } = $props();

  const uid = Math.random().toString(36).slice(2, 8);

  let layout = $state('1x2');
  let tileCount = $derived(layout === '2x2' ? 4 : 2);
  let focusedTile = $state(0);
  let muteAll = $state(false);
  let remux = $state(false);
  let propsInitialized = false;

  $effect(() => {
    if (!propsInitialized) {
      propsInitialized = true;
      layout = initialLayout === '2x2' ? '2x2' : '1x2';
      remux = Boolean(preferRemux);
    }
  });

  let availableChannels = $state([]);
  let loadingChannels = $state(false);
  let channelsError = $state('');
  let tileChannelIds = $state([0, 0, 0, 0]);
  let preparedGroupId = $state('');
  let preparedTiles = $state({});
  let preparing = $state(false);
  let prepareError = $state('');
  let tilePlaying = $state([false, false, false, false]);
  let tileErrors = $state(['', '', '', '']);
  let brokenLogos = $state({});
  let streamTry = $state(0);

  let recordings = $state([]);
  let dvrBusyByChannel = $state({});
  let dvrBusyById = $state({});
  let dvrError = $state('');
  let showDvrTray = $state(false);
  let dvrPollTimer = null;

  let stageEl = $state(null);
  let closeBtn = $state(null);
  let seeded = false;

  let channelMap = $derived.by(() => {
    const m = new Map();
    for (const c of availableChannels) {
      if (c?.id > 0) m.set(Number(c.id), c);
    }
    return m;
  });

  let activeRecByChannel = $derived.by(() => {
    const m = new Map();
    for (const rec of recordings) {
      if (rec?.status === 'recording' && rec?.channel_id > 0 && !m.has(Number(rec.channel_id))) {
        m.set(Number(rec.channel_id), rec);
      }
    }
    return m;
  });

  let activeRecordingsCount = $derived(
    recordings.filter((r) => r?.status === 'recording').length
  );

  function initials(name) {
    const parts = String(name || '').trim().split(/\s+/).filter(Boolean);
    return ((parts[0]?.[0] || '') + (parts[1]?.[0] || '')).toUpperCase() || 'TV';
  }

  function fmtTime(iso) {
    const ms = Date.parse(iso || '');
    if (!Number.isFinite(ms)) return '';
    return new Date(ms).toLocaleTimeString(uiLocale(), { hour: 'numeric', minute: '2-digit' });
  }

  function fmtBytes(bytes) {
    const n = Number(bytes) || 0;
    if (n <= 0) return '0 MB';
    if (n >= 1073741824) return `${(n / 1073741824).toFixed(2)} GB`;
    return `${(n / 1048576).toFixed(1)} MB`;
  }

  function seedInitialTiles(list) {
    if (seeded || !Array.isArray(list) || list.length === 0) return;
    seeded = true;
    const picked = [];
    const seen = new Set();
    const seeds = Array.isArray(initialChannels) ? initialChannels : [];
    for (const item of seeds) {
      const id = Number(typeof item === 'object' ? item?.id : item);
      if (id > 0 && !seen.has(id) && list.some((c) => Number(c.id) === id)) {
        seen.add(id);
        picked.push(id);
      }
    }
    for (const c of list) {
      if (picked.length >= 4) break;
      const id = Number(c?.id);
      if (id > 0 && !seen.has(id)) {
        seen.add(id);
        picked.push(id);
      }
    }
    tileChannelIds = [
      picked[0] || 0,
      picked[1] || 0,
      picked[2] || 0,
      picked[3] || 0,
    ];
    if (seeds.length > 2 && initialLayout !== '1x2') {
      layout = '2x2';
    }
  }

  $effect(() => {
    if (Array.isArray(channels) && channels.length > 0) {
      availableChannels = channels;
      seedInitialTiles(channels);
    }
  });

  async function ensureChannelsLoaded() {
    if (availableChannels.length > 0) {
      seedInitialTiles(availableChannels);
      return;
    }
    loadingChannels = true;
    channelsError = '';
    try {
      const list = await apiGet('/api/v1/player/iptv/channels?limit=300');
      if (Array.isArray(list)) {
        availableChannels = list;
        seedInitialTiles(list);
      }
    } catch (err) {
      channelsError = apiErrorMessage(err, t('Could not load Live TV channels.'));
    } finally {
      loadingChannels = false;
    }
  }

  async function retryLoad() {
    await ensureChannelsLoaded();
    await prepareCurrentGrid();
  }

  let prepareSeq = 0;

  async function prepareCurrentGrid() {
    const visibleIds = tileChannelIds
      .slice(0, tileCount)
      .map((id) => Number(id) || 0)
      .filter((id) => id > 0);
    const deduped = [];
    const seen = new Set();
    for (const id of visibleIds) {
      if (!seen.has(id)) {
        seen.add(id);
        deduped.push(id);
      }
    }
    if (deduped.length === 0) {
      preparedGroupId = '';
      preparedTiles = {};
      prepareError = '';
      return;
    }

    const seq = ++prepareSeq;
    preparing = true;
    prepareError = '';
    try {
      const res = await apiPost('/api/v1/player/iptv/multiview/prepare', {
        channel_ids: deduped,
      });
      if (seq !== prepareSeq) return;
      preparedGroupId = res?.multiview_group_id || '';
      const byId = {};
      for (const tile of Array.isArray(res?.tiles) ? res.tiles : []) {
        byId[Number(tile.channel_id)] = tile;
      }
      preparedTiles = byId;
    } catch (err) {
      if (seq !== prepareSeq) return;
      preparedGroupId = '';
      preparedTiles = {};
      prepareError = apiErrorMessage(err, t('Unable to start Multiview right now.'));
    } finally {
      if (seq === prepareSeq) preparing = false;
    }
  }

  function setLayout(nextLayout) {
    if (layout === nextLayout) return;
    layout = nextLayout;
    if (focusedTile >= (nextLayout === '2x2' ? 4 : 2)) {
      focusedTile = 0;
    }
    void prepareCurrentGrid();
  }

  function onTileChannelSelect(idx, rawValue) {
    const nextId = Number(rawValue) || 0;
    const prevId = Number(tileChannelIds[idx]) || 0;
    if (nextId === prevId) return;

    const updated = [...tileChannelIds];
    if (nextId > 0) {
      const existingIdx = updated.findIndex((id, i) => i < tileCount && i !== idx && Number(id) === nextId);
      if (existingIdx >= 0) {
        updated[existingIdx] = prevId;
      }
    }
    updated[idx] = nextId;
    tileChannelIds = updated;
    tilePlaying[idx] = false;
    tileErrors[idx] = '';
    void prepareCurrentGrid();
  }

  function focusTileAudio(idx) {
    if (idx < 0 || idx >= tileCount) return;
    focusedTile = idx;
    muteAll = false;
  }

  function toggleMuteAll() {
    muteAll = !muteAll;
  }

  function toggleRemux() {
    remux = !remux;
    streamTry += 1;
    tilePlaying = [false, false, false, false];
    tileErrors = ['', '', '', ''];
  }

  function retryTile(idx) {
    streamTry += 1;
    tilePlaying[idx] = false;
    tileErrors[idx] = '';
  }

  function toggleFullscreen() {
    const target = stageEl;
    if (!target || typeof document === 'undefined') return;
    if (document.fullscreenElement) {
      document.exitFullscreen?.().catch(() => {});
      return;
    }
    target.requestFullscreen?.().catch(() => {});
  }

  function tileStreamSrc(channelId) {
    if (!preparedGroupId || !channelId) return '';
    const tile = preparedTiles[Number(channelId)];
    const base = tile?.stream_path || `/api/v1/player/iptv/stream/${channelId}?mv=${encodeURIComponent(preparedGroupId)}`;
    const sep = base.includes('?') ? '&' : '?';
    return apiUrl(`${base}${sep}${remux ? 'remux=1&' : ''}try=${streamTry}`);
  }

  async function refreshRecordings() {
    try {
      const list = await apiGet('/api/v1/player/iptv/dvr');
      if (Array.isArray(list)) {
        recordings = list;
      }
    } catch {}
  }

  async function toggleTileRecording(channelId) {
    const cid = Number(channelId) || 0;
    if (cid <= 0 || dvrBusyByChannel[cid]) return;
    dvrError = '';
    const active = activeRecByChannel.get(cid);
    if (active) {
      await stopRecording(active.id, cid);
      return;
    }
    dvrBusyByChannel = { ...dvrBusyByChannel, [cid]: true };
    try {
      const rec = await apiPost('/api/v1/player/iptv/dvr/start', { channel_id: cid });
      await refreshRecordings();
      onNotice?.(`${t('Recording started')}: ${rec?.channel_name || ''}`);
    } catch (err) {
      dvrError = apiErrorMessage(err, t('Could not start DVR recording.'));
    } finally {
      dvrBusyByChannel = { ...dvrBusyByChannel, [cid]: false };
    }
  }

  async function stopRecording(recId, cid = 0) {
    if (!recId || dvrBusyById[recId]) return;
    dvrError = '';
    dvrBusyById = { ...dvrBusyById, [recId]: true };
    if (cid > 0) dvrBusyByChannel = { ...dvrBusyByChannel, [cid]: true };
    try {
      await apiPost(`/api/v1/player/iptv/dvr/${encodeURIComponent(recId)}/stop`, {});
      await refreshRecordings();
      onNotice?.(t('Recording stopped and saved.'));
    } catch (err) {
      dvrError = apiErrorMessage(err, t('Could not stop recording.'));
    } finally {
      dvrBusyById = { ...dvrBusyById, [recId]: false };
      if (cid > 0) dvrBusyByChannel = { ...dvrBusyByChannel, [cid]: false };
    }
  }

  function typingIn(el) {
    if (!el || !(el instanceof Element)) return false;
    return el.isContentEditable || ['INPUT', 'TEXTAREA', 'SELECT'].includes(el.tagName);
  }

  function onKeyDown(e) {
    if (!open || e.defaultPrevented || e.altKey || e.ctrlKey || e.metaKey) return;
    if (typingIn(e.target) && e.key !== 'Escape') return;
    switch (e.key) {
      case '1':
      case '2':
      case '3':
      case '4': {
        const idx = Number(e.key) - 1;
        if (idx < tileCount) {
          e.preventDefault();
          focusTileAudio(idx);
        }
        break;
      }
      case 'm':
      case 'M':
        e.preventDefault();
        toggleMuteAll();
        break;
      case 'f':
      case 'F':
        e.preventDefault();
        toggleFullscreen();
        break;
      case 'Escape':
        if (typeof document !== 'undefined' && document.fullscreenElement) return;
        e.preventDefault();
        onClose?.();
        break;
    }
  }

  $effect(() => {
    if (!open) return;
    void (async () => {
      await ensureChannelsLoaded();
      await prepareCurrentGrid();
      await refreshRecordings();
    })();
  });

  onMount(() => {
    closeBtn?.focus({ preventScroll: true });
    window.addEventListener('keydown', onKeyDown);
    dvrPollTimer = setInterval(() => {
      if (open) void refreshRecordings();
    }, 10000);
  });

  onDestroy(() => {
    window.removeEventListener('keydown', onKeyDown);
    if (dvrPollTimer) clearInterval(dvrPollTimer);
    if (typeof document !== 'undefined' && document.fullscreenElement) {
      document.exitFullscreen?.().catch(() => {});
    }
  });
</script>

{#if open}
  <div class="mv-backdrop" use:portal>
    <div
      class="mv-modal"
      bind:this={stageEl}
      role="dialog"
      aria-modal="true"
      aria-label={t('Live TV Multiview')}
      use:trapFocus
    >
      <header class="mv-header">
        <div class="mv-brand">
          <span class="mv-badge"><Radio size={13} /> {t('Live Multiview')}</span>
          <h2>{t('Sports & News Grid')}</h2>
        </div>

        <div class="mv-toolbar">
          <div class="mv-seg" role="group" aria-label={t('Grid layout')}>
            <button
              type="button"
              class="mv-seg-btn"
              class:active={layout === '1x2'}
              aria-pressed={layout === '1x2'}
              onclick={() => setLayout('1x2')}
            >
              <LayoutGrid size={14} /> <span>{t('2-Up')}</span>
            </button>
            <button
              type="button"
              class="mv-seg-btn"
              class:active={layout === '2x2'}
              aria-pressed={layout === '2x2'}
              onclick={() => setLayout('2x2')}
            >
              <LayoutGrid size={14} /> <span>{t('4-Up')}</span>
            </button>
          </div>

          <button
            type="button"
            class="mv-ctrl-btn"
            class:active={muteAll}
            aria-pressed={muteAll}
            onclick={toggleMuteAll}
            title={muteAll ? t('Unmute focused tile (M)') : t('Mute all tiles (M)')}
          >
            {#if muteAll}<VolumeX size={15} />{:else}<Volume2 size={15} />{/if}
            <span>{muteAll ? t('Muted') : t('Audio On')}</span>
          </button>

          <button
            type="button"
            class="mv-ctrl-btn"
            class:active={remux}
            aria-pressed={remux}
            onclick={toggleRemux}
            title={t('Compatibility Remux')}
          >
            <Zap size={15} />
            <span>{t('Remux')}</span>
          </button>

          <button
            type="button"
            class="mv-ctrl-btn"
            class:active={showDvrTray}
            aria-pressed={showDvrTray}
            onclick={() => (showDvrTray = !showDvrTray)}
            title={t('Live Recordings')}
          >
            <span class="rec-dot" class:pulsing={activeRecordingsCount > 0}></span>
            <span>{t('DVR')} ({activeRecordingsCount})</span>
          </button>

          <button
            type="button"
            class="mv-icon-btn"
            onclick={toggleFullscreen}
            aria-label={t('Fullscreen')}
            title={t('Fullscreen (F)')}
          >
            <Maximize size={17} />
          </button>

          <button
            type="button"
            class="mv-icon-btn"
            bind:this={closeBtn}
            onclick={() => onClose?.()}
            aria-label={t('Close Multiview')}
            title={t('Close Multiview (Esc)')}
          >
            <X size={18} />
          </button>
        </div>
      </header>

      {#if channelsError || prepareError || dvrError}
        <div class="mv-alert" role="alert">
          <AlertTriangle size={16} />
          <span>{channelsError || prepareError || dvrError}</span>
          {#if channelsError || prepareError}
            <button type="button" class="mv-mini-btn" onclick={() => retryLoad()}>
              <RefreshCw size={13} /> {t('Retry')}
            </button>
          {/if}
        </div>
      {/if}

      {#if showDvrTray}
        <section class="mv-dvr-tray" aria-label={t('Live Recordings')}>
          <div class="mv-dvr-head">
            <strong>{t('Live TV DVR Recordings')}</strong>
            <span>{t('Saved to Live Recordings in your library')}</span>
          </div>
          {#if recordings.length === 0}
            <p class="mv-dvr-empty">{t('No recordings yet. Click Record on any live tile to capture instantaneously.')}</p>
          {:else}
            <div class="mv-dvr-list">
              {#each recordings.slice(0, 8) as rec (rec.id)}
                <div class="mv-dvr-row">
                  <div class="mv-dvr-meta">
                    <span class="mv-dvr-status" class:live={rec.status === 'recording'}>
                      {rec.status === 'recording' ? t('Recording') : t(rec.status)}
                    </span>
                    <strong>{rec.channel_name}</strong>
                    <span class="mv-dvr-prog">{rec.program_title}</span>
                    <span class="mv-dvr-size">{fmtBytes(rec.bytes_written)} · {rec.duration_min}m</span>
                  </div>
                  {#if rec.status === 'recording' && rec.can_stop}
                    <button
                      type="button"
                      class="mv-rec-btn active"
                      aria-pressed={true}
                      disabled={Boolean(dvrBusyById[rec.id])}
                      onclick={() => stopRecording(rec.id, rec.channel_id)}
                    >
                      <span class="stop-sq"></span> {t('Stop')}
                    </button>
                  {/if}
                </div>
              {/each}
            </div>
          {/if}
        </section>
      {/if}

      <div class="mv-grid" class:grid-2={layout === '1x2'} class:grid-4={layout === '2x2'}>
        {#each Array.from({ length: tileCount }, (_, i) => i) as idx (idx)}
          {@const cid = Number(tileChannelIds[idx]) || 0}
          {@const ch = preparedTiles[cid] || channelMap.get(cid) || null}
          {@const src = tileStreamSrc(cid)}
          {@const isAudioFocused = idx === focusedTile && !muteAll}
          {@const activeRec = cid > 0 ? activeRecByChannel.get(cid) : null}
          {@const isRec = Boolean(activeRec)}

          <div
            class="mv-tile"
            class:focused={idx === focusedTile}
            class:audio-live={isAudioFocused}
          >
            <div class="mv-tile-bar">
              <span class="mv-tile-num">{idx + 1}</span>
              <div class="mv-tile-logo">
                {#if ch?.logo_url && !brokenLogos[cid]}
                  <img
                    src={apiUrl(ch.logo_url)}
                    alt=""
                    referrerpolicy="no-referrer"
                    onerror={() => (brokenLogos = { ...brokenLogos, [cid]: true })}
                  />
                {:else}
                  <span>{initials(ch?.name)}</span>
                {/if}
              </div>

              <select
                id={`mv-channel-${uid}-${idx}`}
                name={`mv_channel_${idx}`}
                class="mv-select"
                aria-label={`${t('Channel for tile')} ${idx + 1}`}
                value={cid}
                onchange={(e) => onTileChannelSelect(idx, e.currentTarget.value)}
              >
                <option value={0}>{t('Select channel…')}</option>
                {#each availableChannels as opt (opt.id)}
                  <option value={opt.id}>
                    {opt.number ? `${opt.number} · ` : ''}{opt.name}
                  </option>
                {/each}
              </select>

              <button
                type="button"
                class="mv-audio-pill"
                class:active={isAudioFocused}
                aria-pressed={isAudioFocused}
                onclick={() => {
                  if (idx === focusedTile) toggleMuteAll();
                  else focusTileAudio(idx);
                }}
                title={isAudioFocused ? t('Live audio active') : t('Click to listen to this tile')}
              >
                {#if isAudioFocused}
                  <Volume2 size={14} /> <span>{t('Live Audio')}</span>
                {:else}
                  <VolumeX size={14} />
                {/if}
              </button>

              {#if cid > 0}
                <button
                  type="button"
                  class="mv-rec-btn"
                  class:active={isRec}
                  aria-pressed={isRec}
                  disabled={Boolean(dvrBusyByChannel[cid])}
                  onclick={() => toggleTileRecording(cid)}
                  title={isRec ? t('Stop DVR recording') : t('1-Click Instant DVR Record')}
                >
                  {#if isRec}
                    <span class="stop-sq"></span> <span>{t('Stop')}</span>
                  {:else}
                    <span class="rec-dot"></span> <span>{t('Rec')}</span>
                  {/if}
                </button>
              {/if}
            </div>

            <div
              class="mv-video-wrap"
              role="button"
              tabindex="0"
              aria-label={`${t('Focus audio on tile')} ${idx + 1}`}
              onclick={() => focusTileAudio(idx)}
              onkeydown={(e) => {
                if (e.key === 'Enter' || e.key === ' ') {
                  e.preventDefault();
                  focusTileAudio(idx);
                }
              }}
            >
              {#if src}
                {#key src}
                  <!-- svelte-ignore a11y_media_has_caption -->
                  <video
                    use:playLiveStream={{ url: src, onError: () => { tileErrors[idx] = t('Stream playback failed.'); } }}
                    class="mv-video"
                    {src}
                    muted={muteAll || idx !== focusedTile}
                    autoplay
                    playsinline
                    onplaying={() => {
                      tilePlaying[idx] = true;
                      tileErrors[idx] = '';
                    }}
                  ></video>
                {/key}
              {/if}

              {#if loadingChannels || preparing}
                <div class="mv-overlay-state">
                  <RefreshCw size={16} class="spin" /> <span>{t('Preparing stream…')}</span>
                </div>
              {:else if cid === 0}
                <div class="mv-overlay-state">
                  <span>{t('Pick a channel above')}</span>
                </div>
              {:else if tileErrors[idx]}
                <div class="mv-overlay-state err">
                  <span>{tileErrors[idx]}</span>
                  <button
                    type="button"
                    class="mv-mini-btn"
                    onclick={(e) => {
                      e.stopPropagation();
                      retryTile(idx);
                    }}
                  >
                    <RefreshCw size={12} /> {t('Retry')}
                  </button>
                </div>
              {:else if src && !tilePlaying[idx]}
                <div class="mv-overlay-state">
                  <RefreshCw size={16} class="spin" /> <span>{t('Connecting…')}</span>
                </div>
              {/if}

              {#if ch?.on_now}
                <div class="mv-epg-strip">
                  <strong>{ch.on_now.title}</strong>
                  {#if ch.on_now.start && ch.on_now.end}
                    <span>{fmtTime(ch.on_now.start)} – {fmtTime(ch.on_now.end)}</span>
                  {/if}
                </div>
              {/if}
            </div>
          </div>
        {/each}
      </div>

      <footer class="mv-footer">
        <span>{t('Click any tile or press 1–4 to switch live audio · M mutes all · F toggles fullscreen · Esc closes')}</span>
      </footer>
    </div>
  </div>
{/if}

<style>
  .mv-backdrop {
    position: fixed;
    inset: 0;
    z-index: 260;
    background: rgba(2, 6, 23, 0.94);
    display: flex;
    flex-direction: column;
  }
  .mv-modal {
    flex: 1 1 auto;
    display: flex;
    flex-direction: column;
    min-height: 0;
    background: #020617;
    color: #e2e8f0;
  }
  .mv-header {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 12px;
    padding: 10px 16px;
    background: rgba(15, 23, 42, 0.96);
    border-bottom: 1px solid rgba(148, 163, 184, 0.16);
    flex-wrap: wrap;
  }
  .mv-brand {
    display: flex;
    align-items: center;
    gap: 10px;
    min-width: 0;
  }
  .mv-brand h2 {
    margin: 0;
    font-size: 1rem;
    color: #f8fafc;
    white-space: nowrap;
  }
  .mv-badge {
    display: inline-flex;
    align-items: center;
    gap: 5px;
    padding: 3px 9px;
    border-radius: 999px;
    background: rgba(239, 68, 68, 0.16);
    border: 1px solid rgba(248, 113, 113, 0.4);
    color: #fca5a5;
    font-size: 0.72rem;
    font-weight: 800;
    text-transform: uppercase;
    letter-spacing: 0.06em;
  }
  .mv-toolbar {
    display: flex;
    align-items: center;
    gap: 8px;
    flex-wrap: wrap;
  }
  .mv-seg {
    display: inline-flex;
    border-radius: 10px;
    border: 1px solid rgba(148, 163, 184, 0.22);
    overflow: hidden;
    background: rgba(15, 23, 42, 0.8);
  }
  .mv-seg-btn {
    display: inline-flex;
    align-items: center;
    gap: 5px;
    height: 34px;
    padding: 0 11px;
    border: 0;
    background: transparent;
    color: #94a3b8;
    font-size: 0.8rem;
    font-weight: 700;
    cursor: pointer;
  }
  .mv-seg-btn.active {
    background: rgba(99, 102, 241, 0.24);
    color: #e0e7ff;
  }
  .mv-ctrl-btn, .mv-icon-btn {
    display: inline-flex;
    align-items: center;
    justify-content: center;
    gap: 6px;
    height: 34px;
    padding: 0 11px;
    border-radius: 10px;
    border: 1px solid rgba(148, 163, 184, 0.2);
    background: rgba(15, 23, 42, 0.8);
    color: #cbd5e1;
    font-size: 0.79rem;
    font-weight: 600;
    cursor: pointer;
  }
  .mv-icon-btn {
    width: 34px;
    padding: 0;
  }
  .mv-ctrl-btn.active {
    border-color: rgba(129, 140, 248, 0.55);
    background: rgba(99, 102, 241, 0.2);
    color: #e0e7ff;
  }
  .mv-alert {
    display: flex;
    align-items: center;
    gap: 10px;
    padding: 8px 16px;
    background: rgba(127, 29, 29, 0.45);
    border-bottom: 1px solid rgba(248, 113, 113, 0.35);
    color: #fecaca;
    font-size: 0.84rem;
  }
  .mv-dvr-tray {
    padding: 10px 16px;
    background: rgba(15, 23, 42, 0.94);
    border-bottom: 1px solid rgba(148, 163, 184, 0.16);
    max-height: 210px;
    overflow-y: auto;
  }
  .mv-dvr-head {
    display: flex;
    justify-content: space-between;
    align-items: baseline;
    gap: 12px;
    margin-bottom: 8px;
    font-size: 0.8rem;
  }
  .mv-dvr-head span {
    color: #94a3b8;
    font-size: 0.75rem;
  }
  .mv-dvr-empty {
    margin: 0;
    font-size: 0.82rem;
    color: #94a3b8;
  }
  .mv-dvr-list {
    display: flex;
    flex-direction: column;
    gap: 6px;
  }
  .mv-dvr-row {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 10px;
    padding: 6px 10px;
    border-radius: 8px;
    background: rgba(30, 41, 59, 0.65);
    font-size: 0.8rem;
  }
  .mv-dvr-meta {
    display: flex;
    align-items: center;
    gap: 8px;
    min-width: 0;
    flex-wrap: wrap;
  }
  .mv-dvr-status {
    padding: 2px 7px;
    border-radius: 999px;
    font-size: 0.68rem;
    font-weight: 700;
    text-transform: uppercase;
    background: rgba(100, 116, 139, 0.25);
    color: #cbd5e1;
  }
  .mv-dvr-status.live {
    background: rgba(239, 68, 68, 0.22);
    color: #fca5a5;
  }
  .mv-dvr-prog, .mv-dvr-size {
    color: #94a3b8;
  }

  .mv-grid {
    flex: 1 1 auto;
    min-height: 0;
    display: grid;
    gap: 10px;
    padding: 10px;
    background: #020617;
  }
  .mv-grid.grid-2 {
    grid-template-columns: repeat(2, minmax(0, 1fr));
    grid-template-rows: minmax(0, 1fr);
  }
  .mv-grid.grid-4 {
    grid-template-columns: repeat(2, minmax(0, 1fr));
    grid-template-rows: repeat(2, minmax(0, 1fr));
  }

  .mv-tile {
    display: flex;
    flex-direction: column;
    min-height: 0;
    border-radius: 12px;
    overflow: hidden;
    background: #090d16;
    border: 2px solid rgba(51, 65, 85, 0.55);
    transition: border-color 0.18s ease, box-shadow 0.18s ease;
  }
  .mv-tile.focused {
    border-color: rgba(129, 140, 248, 0.75);
  }
  .mv-tile.audio-live {
    border-color: #38bdf8;
    box-shadow: 0 0 0 1px rgba(56, 189, 248, 0.45), 0 0 22px rgba(56, 189, 248, 0.25);
  }

  .mv-tile-bar {
    display: flex;
    align-items: center;
    gap: 7px;
    padding: 6px 8px;
    background: rgba(15, 23, 42, 0.92);
    border-bottom: 1px solid rgba(148, 163, 184, 0.14);
  }
  .mv-tile-num {
    display: inline-grid;
    place-items: center;
    width: 22px;
    height: 22px;
    border-radius: 6px;
    background: rgba(51, 65, 85, 0.7);
    color: #cbd5e1;
    font-size: 0.73rem;
    font-weight: 800;
    flex-shrink: 0;
  }
  .mv-tile.audio-live .mv-tile-num {
    background: #0284c7;
    color: #fff;
  }
  .mv-tile-logo {
    width: 26px;
    height: 26px;
    border-radius: 6px;
    overflow: hidden;
    display: grid;
    place-items: center;
    background: rgba(30, 41, 59, 0.85);
    flex-shrink: 0;
    font-size: 0.68rem;
    font-weight: 800;
    color: #a5b4fc;
  }
  .mv-tile-logo img {
    width: 100%;
    height: 100%;
    object-fit: contain;
  }
  .mv-select {
    flex: 1 1 auto;
    min-width: 0;
    height: 30px;
    padding: 0 8px;
    border-radius: 7px;
    border: 1px solid rgba(148, 163, 184, 0.22);
    background: rgba(2, 6, 23, 0.75);
    color: #f1f5f9;
    font-size: 0.79rem;
  }
  .mv-audio-pill {
    display: inline-flex;
    align-items: center;
    gap: 5px;
    height: 28px;
    padding: 0 8px;
    border-radius: 999px;
    border: 1px solid rgba(148, 163, 184, 0.22);
    background: rgba(30, 41, 59, 0.7);
    color: #94a3b8;
    font-size: 0.72rem;
    font-weight: 700;
    cursor: pointer;
    flex-shrink: 0;
  }
  .mv-audio-pill.active {
    border-color: rgba(56, 189, 248, 0.65);
    background: rgba(14, 165, 233, 0.22);
    color: #e0f2fe;
  }
  .mv-rec-btn {
    display: inline-flex;
    align-items: center;
    gap: 5px;
    height: 28px;
    padding: 0 9px;
    border-radius: 8px;
    border: 1px solid rgba(248, 113, 113, 0.35);
    background: rgba(127, 29, 29, 0.25);
    color: #fecaca;
    font-size: 0.73rem;
    font-weight: 700;
    cursor: pointer;
    flex-shrink: 0;
  }
  .mv-rec-btn.active {
    border-color: #ef4444;
    background: rgba(220, 38, 38, 0.35);
    color: #fff;
  }
  .rec-dot {
    width: 8px;
    height: 8px;
    border-radius: 50%;
    background: #ef4444;
    display: inline-block;
  }
  .rec-dot.pulsing {
    box-shadow: 0 0 8px #ef4444;
  }
  .stop-sq {
    width: 8px;
    height: 8px;
    border-radius: 2px;
    background: #fff;
    display: inline-block;
  }

  .mv-video-wrap {
    position: relative;
    flex: 1 1 auto;
    min-height: 0;
    background: #000;
    cursor: pointer;
  }
  .mv-video {
    position: absolute;
    inset: 0;
    width: 100%;
    height: 100%;
    object-fit: contain;
    background: #000;
    display: block;
  }
  .mv-overlay-state {
    position: absolute;
    left: 50%;
    top: 50%;
    transform: translate(-50%, -50%);
    display: inline-flex;
    align-items: center;
    gap: 8px;
    padding: 8px 14px;
    border-radius: 10px;
    background: rgba(15, 23, 42, 0.88);
    border: 1px solid rgba(148, 163, 184, 0.22);
    color: #cbd5e1;
    font-size: 0.8rem;
  }
  .mv-overlay-state.err {
    border-color: rgba(248, 113, 113, 0.45);
    color: #fecaca;
  }
  .mv-mini-btn {
    display: inline-flex;
    align-items: center;
    gap: 5px;
    height: 26px;
    padding: 0 9px;
    border-radius: 7px;
    border: 1px solid rgba(148, 163, 184, 0.3);
    background: rgba(30, 41, 59, 0.85);
    color: #f8fafc;
    font-size: 0.74rem;
    cursor: pointer;
  }
  .mv-epg-strip {
    position: absolute;
    left: 8px;
    right: 8px;
    bottom: 8px;
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 10px;
    padding: 5px 10px;
    border-radius: 8px;
    background: rgba(15, 23, 42, 0.82);
    font-size: 0.75rem;
    pointer-events: none;
  }
  .mv-epg-strip strong {
    white-space: nowrap;
    overflow: hidden;
    text-overflow: ellipsis;
    color: #f8fafc;
  }
  .mv-epg-strip span {
    color: #94a3b8;
    flex-shrink: 0;
  }
  .mv-footer {
    padding: 7px 16px;
    background: rgba(15, 23, 42, 0.96);
    border-top: 1px solid rgba(148, 163, 184, 0.14);
    color: #64748b;
    font-size: 0.74rem;
    text-align: center;
  }

  @media (max-width: 760px) {
    .mv-grid.grid-2 {
      grid-template-columns: 1fr;
      grid-template-rows: repeat(2, minmax(0, 1fr));
    }
    .mv-footer {
      display: none;
    }
    .mv-seg-btn,
    .mv-ctrl-btn,
    .mv-icon-btn,
    .mv-mini-btn,
    .mv-select,
    .mv-audio-pill,
    .mv-rec-btn {
      min-height: 40px;
    }
    .mv-icon-btn,
    .mv-audio-pill,
    .mv-rec-btn {
      min-width: 40px;
      justify-content: center;
    }
    .mv-grid.grid-4 .mv-tile-logo,
    .mv-grid.grid-4 .mv-audio-pill span,
    .mv-grid.grid-4 .mv-rec-btn span + span {
      display: none;
    }
  }
</style>
