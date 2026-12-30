<script>
  import { onMount, onDestroy } from 'svelte';
  import {
    ChevronLeft, ChevronRight, ChevronUp, ChevronDown, Maximize, Minimize, Radio, RefreshCw, Volume2, VolumeX, X, Zap,
  } from '@lucide/svelte';
  import { t } from '../../lib/i18n.svelte.js';
  import { trapFocus } from '../../lib/a11y.js';
  import { playLiveStream } from '../../lib/liveStream.js';
  import { apiUrl } from '../../lib/base.js';

  let {
    channel,
    streamURL,
    onNow = null,
    upNext = null,
    progress = 0,
    fmtTime = (s) => s,
    position = '',
    remux = false,
    playError = '',
    reconnecting = false,
    reconnects = 0,
    maxReconnects = 3,
    autoFellBack = false,
    muted = $bindable(false),
    volume = $bindable(1),
    videoEl = $bindable(null),
    onClose,
    onPrev,
    onNext,
    onSetRemux,
    onRetry,
    onVideoError,
    onVideoEnded,
    onVideoPlaying,
  } = $props();

  let closeBtn = $state(null);
  let stageEl = $state(null);
  let isFullscreen = $state(false);
  let exitShown = $state(false);
  let exitTimer;
  let started = $state(false);
  let restoreFocus = null;

  $effect(() => {
    void streamURL;
    started = false;
  });

  function initials(name) {
    const parts = String(name || '').trim().split(/\s+/).filter(Boolean);
    return ((parts[0]?.[0] || '') + (parts[1]?.[0] || '')).toUpperCase() || 'TV';
  }

  let logoBroken = $state(false);
  $effect(() => {
    void channel?.id;
    logoBroken = false;
  });

  function toggleMute() {
    muted = !muted;
  }

  // The stage goes full screen, not the <video>: a new stream replaces the video, which would end full screen.
  function fullscreen() {
    if (document.fullscreenElement) {
      document.exitFullscreen?.().catch(() => {});
      return;
    }
    if (stageEl?.requestFullscreen) stageEl.requestFullscreen().catch(() => {});
    else if (videoEl?.webkitEnterFullscreen) videoEl.webkitEnterFullscreen();
  }

  function showExit() {
    exitShown = true;
    clearTimeout(exitTimer);
    exitTimer = setTimeout(() => (exitShown = false), 3000);
  }

  function syncFullscreen() {
    isFullscreen = !!stageEl && document.fullscreenElement === stageEl;
    if (isFullscreen) showExit();
  }

  function typingIn(el) {
    if (!el || !(el instanceof Element)) return false;
    return el.isContentEditable || ['INPUT', 'TEXTAREA', 'SELECT'].includes(el.tagName);
  }

  // A held key acts once: every channel change opens a new stream at the provider.
  function onKey(e) {
    if (e.defaultPrevented || e.altKey || e.ctrlKey || e.metaKey || typingIn(e.target)) return;
    switch (e.key) {
      case 'Enter':
        if (e.repeat) e.preventDefault();
        break;
      case 'Escape':
        if (document.fullscreenElement) return;
        e.preventDefault();
        if (!e.repeat) onClose?.();
        break;
      case 'ArrowUp':
      case 'PageUp':
        e.preventDefault();
        if (!e.repeat) onPrev?.();
        break;
      case 'ArrowDown':
      case 'PageDown':
        e.preventDefault();
        if (!e.repeat) onNext?.();
        break;
      case 'm':
      case 'M':
        e.preventDefault();
        if (!e.repeat) toggleMute();
        break;
      case 'f':
      case 'F':
        e.preventDefault();
        if (!e.repeat) fullscreen();
        break;
    }
  }

  // The list underneath keeps its scroll position: wheel and touch scrolling stop at the player.
  function holdScroll(node) {
    const stop = (e) => e.preventDefault();
    node.addEventListener('wheel', stop, { passive: false });
    node.addEventListener('touchmove', stop, { passive: false });
    return {
      destroy() {
        node.removeEventListener('wheel', stop);
        node.removeEventListener('touchmove', stop);
      },
    };
  }

  onMount(() => {
    restoreFocus = document.activeElement instanceof HTMLElement ? document.activeElement : null;
    closeBtn?.focus({ preventScroll: true });
    window.addEventListener('keydown', onKey);
  });

  onDestroy(() => {
    window.removeEventListener('keydown', onKey);
    clearTimeout(exitTimer);
    if (document.fullscreenElement) document.exitFullscreen?.().catch(() => {});
    try { restoreFocus?.focus({ preventScroll: true }); } catch {}
  });
</script>

<div class="tvp" role="dialog" aria-modal="true" aria-label={channel?.name || t('Live')} use:holdScroll use:trapFocus>
  <header class="tvp-top">
    <button type="button" class="tvp-icon" bind:this={closeBtn} onclick={() => onClose?.()} aria-label={t('Close player')} title={t('Close player')}>
      <ChevronLeft size={20} />
    </button>
    <div class="tvp-logo">
      {#if channel?.logo_url && !logoBroken}
        <img src={apiUrl(channel.logo_url)} alt="" referrerpolicy="no-referrer" onerror={() => (logoBroken = true)} />
      {:else}
        <span>{initials(channel?.name)}</span>
      {/if}
    </div>
    <div class="tvp-title">
      <span class="tvp-kicker"><Radio size={12} /> {t('Live')}{#if channel?.number} · <span class="tnum">{channel.number}</span>{/if}{#if position}<span class="tvp-pos tnum"> · {position}</span>{/if}</span>
      <h2>{channel?.name}</h2>
    </div>
    {#if channel?.group_title}<span class="v-pill indigo tvp-group">{channel.group_title}</span>{/if}
    <button type="button" class="tvp-mode" class:on={remux} aria-pressed={remux} onclick={() => onSetRemux?.(!remux)} title={t('Compatibility Remux')}>
      <Zap size={14} /> <span class="tvp-mode-label">{t('Compatibility Remux')}</span>
    </button>
    <button type="button" class="tvp-icon" onclick={() => onClose?.()} aria-label={t('Close player')} title={t('Close player')}>
      <X size={20} />
    </button>
  </header>

  <div class="tvp-stage" role="presentation" bind:this={stageEl} onfullscreenchange={syncFullscreen} onpointermove={showExit} onpointerdown={showExit}>
    {#key streamURL}
      <!-- svelte-ignore a11y_media_has_caption -->
      <video
        bind:this={videoEl}
        use:playLiveStream={{ url: streamURL, onError: () => onVideoError?.() }}
        bind:muted
        bind:volume
        class="video-el"
        src={streamURL}
        controls
        controlslist="nofullscreen"
        autoplay
        playsinline
        onended={onVideoEnded}
        onplaying={() => { started = true; onVideoPlaying?.(); }}
      ></video>
    {/key}

    {#if playError}
      <div class="tvp-msg" role="alert">
        <p>{playError}</p>
        <div class="tvp-msg-actions">
          <button type="button" class="v-btn sm-p" onclick={() => onRetry?.()}><RefreshCw size={14} /> {t('Retry')}</button>
          <button type="button" class="v-btn-ghost sm-p" onclick={() => onNext?.()}>{t('Next channel')} <ChevronRight size={14} /></button>
        </div>
      </div>
    {:else if reconnecting}
      <div class="tvp-msg soft" role="status"><RefreshCw size={16} class="spin" /> {t('Reconnecting…')} ({reconnects}/{maxReconnects})</div>
    {:else if !started}
      <div class="tvp-msg soft" role="status"><RefreshCw size={16} class="spin" /> {t('Loading…')}</div>
    {/if}

    {#if isFullscreen}
      <button type="button" class="tvp-icon tvp-exit" class:shown={exitShown} onclick={fullscreen} aria-label={t('Exit Fullscreen')} title={t('Exit Fullscreen')}><Minimize size={20} /></button>
    {/if}
  </div>

  <footer class="tvp-bottom">
    <div class="tvp-epg">
      <div class="tvp-now">
        <span class="lbl">{t('On Now')}</span>
        {#if onNow}
          <strong>{onNow.title}</strong>
          <div class="bar"><div class="fill" style="width:{progress}%"></div></div>
          <span class="tnum range">{fmtTime(onNow.start)} – {fmtTime(onNow.end)}</span>
        {:else}
          <span class="muted">{t('No guide data')}</span>
        {/if}
      </div>
      <div class="tvp-next">
        <span class="lbl">{t('Up Next')}</span>
        {#if upNext}
          <strong>{upNext.title}</strong>
          <span class="tnum range">{fmtTime(upNext.start)}</span>
        {:else}
          <span class="muted">—</span>
        {/if}
      </div>
    </div>
    <div class="tvp-ctrls">
      <button type="button" class="tvp-btn" onclick={() => onPrev?.()} aria-label={t('Previous channel')} title={t('Previous channel')}><ChevronUp size={18} /><span>{t('Prev')}</span></button>
      <button type="button" class="tvp-btn" onclick={() => onNext?.()} aria-label={t('Next channel')} title={t('Next channel')}><ChevronDown size={18} /><span>{t('Next')}</span></button>
      <button type="button" class="tvp-btn" onclick={toggleMute} aria-label={muted ? t('Unmute') : t('Mute')} title={muted ? t('Unmute') : t('Mute')}>
        {#if muted}<VolumeX size={18} />{:else}<Volume2 size={18} />{/if}
      </button>
      <button type="button" class="tvp-btn" onclick={fullscreen} aria-label={t('Fullscreen')} title={t('Fullscreen')}><Maximize size={18} /></button>
    </div>
    {#if autoFellBack && !playError}
      <p class="tvp-hint">{t('Direct playback failed. Switched to Compatibility Remux.')}</p>
    {/if}
    <p class="tvp-keys">{t('Esc closes the player · ↑ ↓ change channel · M mutes · F full screen')}</p>
  </footer>
</div>

<style>
  .tvp {
    position: fixed; inset: 0; z-index: 250;
    display: flex; flex-direction: column;
    background: #000; color: #e2e8f0;
    padding: env(safe-area-inset-top) env(safe-area-inset-right) env(safe-area-inset-bottom) env(safe-area-inset-left);
    overscroll-behavior: contain;
  }
  .tvp-top {
    display: flex; align-items: center; gap: 12px; padding: 10px 14px;
    background: linear-gradient(180deg, rgba(15, 23, 42, 0.98), rgba(15, 23, 42, 0.9));
    border-bottom: 1px solid rgba(148, 163, 184, 0.14);
  }
  .tvp-icon {
    display: inline-grid; place-items: center; width: 38px; height: 38px; flex-shrink: 0;
    border-radius: 10px; border: 1px solid rgba(148, 163, 184, 0.18); background: rgba(15, 23, 42, 0.72); color: #cbd5e1; cursor: pointer;
  }
  .tvp-icon:hover, .tvp-btn:hover, .tvp-mode:hover { color: #f8fafc; border-color: rgba(129, 140, 248, 0.5); }
  .tvp-logo {
    width: 44px; height: 44px; flex-shrink: 0; border-radius: 10px; overflow: hidden;
    display: grid; place-items: center; background: rgba(30, 41, 59, 0.8); border: 1px solid var(--stroke);
  }
  .tvp-logo img { width: 100%; height: 100%; object-fit: contain; padding: 4px; }
  .tvp-logo span { font-weight: 800; font-size: 0.85rem; color: #a5b4fc; }
  .tvp-title { display: flex; flex-direction: column; min-width: 0; flex: 1 1 auto; }
  .tvp-title h2 { margin: 0; font-size: 1.08rem; color: #f8fafc; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
  .tvp-kicker { display: inline-flex; align-items: center; gap: 5px; font-size: 0.7rem; font-weight: 800; letter-spacing: 0.08em; text-transform: uppercase; color: #f87171; }
  .tvp-pos { color: var(--muted); font-weight: 600; letter-spacing: 0; }
  .tvp-group { flex-shrink: 0; }
  .tvp-mode {
    display: inline-flex; align-items: center; gap: 6px; height: 36px; padding: 0 12px; flex-shrink: 0;
    border-radius: 10px; border: 1px solid rgba(148, 163, 184, 0.18); background: rgba(15, 23, 42, 0.72);
    color: #94a3b8; font-size: 0.8rem; font-weight: 600; cursor: pointer;
  }
  .tvp-mode.on { color: #fbbf24; border-color: rgba(251, 191, 36, 0.45); background: rgba(251, 191, 36, 0.1); }

  .tvp-stage { position: relative; flex: 1 1 auto; min-height: 0; overflow: hidden; background: #000; }
  .tvp-stage .video-el { position: absolute; inset: 0; width: 100%; height: 100%; object-fit: contain; background: #000; display: block; }
  .tvp-exit { position: absolute; top: 16px; right: 16px; opacity: 0; pointer-events: none; transition: opacity 0.2s ease; }
  .tvp-exit.shown, .tvp-exit:focus-visible { opacity: 1; pointer-events: auto; }
  .tvp-msg {
    position: absolute; left: 50%; top: 50%; transform: translate(-50%, -50%);
    max-width: min(520px, calc(100% - 32px)); padding: 16px 18px; border-radius: 12px; text-align: center;
    background: rgba(15, 23, 42, 0.92); border: 1px solid rgba(248, 113, 113, 0.45); color: #fecaca;
  }
  .tvp-msg p { margin: 0 0 12px; line-height: 1.45; }
  .tvp-msg.soft {
    display: inline-flex; align-items: center; gap: 8px; border-color: rgba(129, 140, 248, 0.35); color: #c7d2fe;
    pointer-events: none; font-size: 0.88rem;
  }
  .tvp-msg-actions { display: flex; gap: 8px; justify-content: center; flex-wrap: wrap; }

  .tvp-bottom {
    display: grid; grid-template-columns: 1fr auto; gap: 8px 18px; align-items: center; padding: 12px 16px;
    background: linear-gradient(0deg, rgba(15, 23, 42, 0.98), rgba(15, 23, 42, 0.9));
    border-top: 1px solid rgba(148, 163, 184, 0.14);
  }
  .tvp-epg { display: grid; grid-template-columns: 2fr 1fr; gap: 16px; min-width: 0; }
  .tvp-now, .tvp-next { display: flex; flex-direction: column; gap: 5px; min-width: 0; }
  .tvp-now strong, .tvp-next strong { font-size: 0.92rem; color: #f8fafc; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
  .lbl { font-size: 0.68rem; letter-spacing: 0.08em; text-transform: uppercase; color: #818cf8; font-weight: 700; }
  .bar { height: 5px; border-radius: 99px; background: rgba(51, 65, 85, 0.7); overflow: hidden; }
  .fill { height: 100%; background: var(--accent-gradient); border-radius: 99px; transition: width 0.4s ease; }
  .range { font-size: 0.74rem; color: var(--muted); }
  .muted { color: var(--muted); font-size: 0.85rem; }
  .tvp-ctrls { display: flex; gap: 8px; }
  .tvp-btn {
    display: inline-flex; align-items: center; gap: 6px; height: 40px; min-width: 40px; padding: 0 12px; justify-content: center;
    border-radius: 10px; border: 1px solid rgba(148, 163, 184, 0.18); background: rgba(15, 23, 42, 0.72);
    color: #cbd5e1; font-size: 0.82rem; font-weight: 600; cursor: pointer;
  }
  .tvp-hint { grid-column: 1 / -1; margin: 0; font-size: 0.78rem; color: var(--gold-text); }
  .tvp-keys { grid-column: 1 / -1; margin: 0; font-size: 0.72rem; color: #64748b; }

  @media (max-width: 720px) {
    .tvp-top { gap: 8px; padding: 8px 10px; }
    .tvp-group, .tvp-mode-label, .tvp-top .tvp-icon:last-child, .tvp-keys, .tvp-pos { display: none; }
    .tvp-mode { width: 38px; padding: 0; justify-content: center; }
    .tvp-bottom { grid-template-columns: 1fr; padding: 10px 12px; }
    .tvp-epg { grid-template-columns: 1fr; gap: 10px; }
    .tvp-ctrls { justify-content: space-between; }
    .tvp-btn { flex: 1 1 0; }
  }
  @media (max-height: 500px) {
    .tvp-top { padding: 6px 10px; }
    .tvp-logo { width: 34px; height: 34px; }
    .tvp-bottom { grid-template-columns: 1fr auto; padding: 6px 12px; }
    .tvp-epg { grid-template-columns: 1fr; }
    .tvp-next, .tvp-keys, .tvp-now .bar { display: none; }
    .tvp-btn span { display: none; }
    .tvp-btn { flex: 0 0 auto; height: 36px; }
  }
  @media (hover: none) {
    .tvp-keys { display: none; }
  }
</style>
