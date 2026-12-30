<script module>
  /** True when another page opens the full player, false while the watch page that docked is still up. */
  export function entersFullPlayer(previousRoute, route) {
    return route === 'media-player' && previousRoute !== 'media-player';
  }

  /**
   * What the dock loads. The watch page ends its converted stream on the way out, so the dock starts
   * its own at the same spot; that stream counts from startSec. Any other stream is used as handed over.
   */
  export function dockSource({ streamUrl, relPath, rootId }, positionSec, nativeHLS) {
    const [, kind = '', query = ''] = /\/api\/v1\/player\/(hls\/|transcode\?)(.*)$/.exec(streamUrl) || [];
    if (!kind) return { url: streamUrl, startSec: 0, live: false, hls: false };
    const startSec = positionSec > 1 ? Math.floor(positionSec) : 0;
    if (nativeHLS) return { url: '', startSec, live: true, hls: true };
    const qs = new URLSearchParams(kind === 'transcode?' ? query : { path: relPath, quality: 'auto' });
    if (rootId) qs.set('root_id', rootId);
    qs.delete('start');
    if (startSec > 0) qs.set('start', String(startSec));
    return { url: `/api/v1/player/transcode?${qs}`, startSec, live: true, hls: false };
  }
</script>

<script>
  import { untrack } from 'svelte';
  import { Play, Pause, Volume2, VolumeX, FastForward, Maximize2, X, GripHorizontal } from '@lucide/svelte';
  import { t } from '../lib/i18n.svelte.js';
  import { apiUrl } from '../lib/base.js';
  import { miniPlayer } from '../lib/stores/miniPlayer.svelte.js';

  let { route = '', onNavigate } = $props();

  let videoEl = $state(null);
  let paused = $state(false);
  let muted = $state(false);
  let currentTime = $state(0);
  let duration = $state(0);
  let source = $state('');
  let live = false;
  let startSec = 0;
  let resumeAt = 0;
  let hlsSessionId = '';
  let openSeq = 0;
  let lastSavedAt = 0;

  // Custom drag offset from bottom-right anchor (clamped to viewport)
  let offsetX = $state(0);
  let offsetY = $state(0);
  let dragging = $state(false);
  let dragStart = { x: 0, y: 0, ox: 0, oy: 0 };

  const visible = $derived(miniPlayer.active && Boolean(miniPlayer.streamUrl) && route !== 'media-player');

  function stopAndReleaseVideo() {
    if (videoEl) {
      try {
        videoEl.pause();
        videoEl.removeAttribute('src');
        videoEl.load();
      } catch {}
    }
  }

  let previousRoute = '';

  // Hand back / close cleanly whenever the full media-player route is entered from another page.
  $effect(() => {
    const entered = entersFullPlayer(previousRoute, route);
    previousRoute = route;
    if (entered && untrack(() => miniPlayer.active)) untrack(closeMiniPlayer);
  });

  $effect(() => {
    if (!visible || !miniPlayer.streamUrl) return;
    untrack(() => {
      duration = 0;
      lastSavedAt = Date.now();
      void openStream(miniPlayer.positionSec);
    });
    return endStream;
  });

  $effect(() => () => miniPlayer.close());

  function playsHLSNatively() {
    const ua = navigator.userAgent.toLowerCase();
    if (/iphone|ipad|ipod/.test(ua) || (navigator.platform === 'MacIntel' && navigator.maxTouchPoints > 1)) return true;
    return /safari\//.test(ua) && !/chrome\/|chromium\/|edg\/|android/.test(ua);
  }

  function postPlayer(path, body) {
    return fetch(`/api/v1/player/${path}`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(body),
    });
  }

  async function openStream(positionSec) {
    endStream();
    const seq = openSeq;
    const next = dockSource(miniPlayer, positionSec, playsHLSNatively());
    live = next.live;
    startSec = next.startSec;
    resumeAt = live ? 0 : positionSec;
    currentTime = positionSec;
    miniPlayer.updatePosition(positionSec);
    if (!next.hls) source = apiUrl(next.url);
    if (!live) return;
    const file = { path: miniPlayer.relPath, root_id: miniPlayer.rootId, quality: 'auto' };
    try {
      const res = await postPlayer(next.hls ? 'hls/start' : 'play-info', next.hls ? { ...file, start_s: startSec } : file);
      const data = await res.json();
      if (seq !== openSeq) {
        endHLSSession(data?.session?.id);
        return;
      }
      duration = Number(data?.session?.duration_s || data?.media?.duration_s) || duration;
      if (!next.hls) return;
      if (!data?.session?.playlist_url) {
        paused = true;
        return;
      }
      hlsSessionId = data.session.id;
      const asked = startSec;
      startSec = Number(data.session.start_s ?? asked);
      resumeAt = asked - startSec > 1 ? asked - startSec : 0; // a copied stream begins at a keyframe
      source = apiUrl(data.session.playlist_url);
    } catch {
      if (seq === openSeq && next.hls) paused = true;
    }
  }

  function endHLSSession(id) {
    if (!id) return;
    fetch(`/api/v1/player/hls/${encodeURIComponent(id)}`, { method: 'DELETE', keepalive: true }).catch(() => {});
  }

  function endStream() {
    openSeq++;
    source = '';
    endHLSSession(hlsSessionId);
    hlsSessionId = '';
  }

  async function saveProgress() {
    if (!miniPlayer.relPath || currentTime < 5 || duration <= 0) return;
    lastSavedAt = Date.now();
    const peer = miniPlayer.streamUrl.includes('/exchange/peers/');
    try {
      const res = await fetch('/api/v1/player/progress', {
        method: 'PUT',
        headers: { 'Content-Type': 'application/json' },
        keepalive: true,
        body: JSON.stringify({
          path: miniPlayer.relPath,
          root_id: miniPlayer.rootId,
          position_s: currentTime,
          duration_s: duration,
          play_mode: peer ? 'peer' : (live ? 'transcode' : 'direct_play'),
          paused,
          live_channel: miniPlayer.liveChannel,
        }),
      });
      if (res.status !== 403) return;
      const data = await res.json();
      if (data?.code === 'stream_terminated') {
        stopAndReleaseVideo();
        miniPlayer.close();
      }
    } catch {}
  }

  function formatTime(sec) {
    const s = Math.max(0, Math.floor(Number(sec) || 0));
    const hrs = Math.floor(s / 3600);
    const mins = Math.floor((s % 3600) / 60);
    const rem = s % 60;
    if (hrs > 0) {
      return `${hrs}:${String(mins).padStart(2, '0')}:${String(rem).padStart(2, '0')}`;
    }
    return `${mins}:${String(rem).padStart(2, '0')}`;
  }

  function handleLoadedMetadata() {
    if (!videoEl) return;
    if (!live && Number.isFinite(videoEl.duration)) duration = videoEl.duration;
    if (resumeAt > 0) {
      try {
        videoEl.currentTime = resumeAt;
      } catch {}
      resumeAt = 0;
    }
    videoEl.play().catch(() => {
      paused = true;
    });
  }

  function handleTimeUpdate() {
    if (!videoEl || !source || resumeAt > 0) return;
    currentTime = startSec + (videoEl.currentTime || 0);
    miniPlayer.updatePosition(currentTime);
    if (Date.now() - lastSavedAt >= 15000) void saveProgress();
  }

  function handlePause() {
    paused = true;
    void saveProgress();
  }

  function togglePlay() {
    if (!videoEl) return;
    if (videoEl.paused) {
      videoEl.play().catch(() => {});
    } else {
      videoEl.pause();
    }
  }

  function toggleMute() {
    if (!videoEl) return;
    videoEl.muted = !videoEl.muted;
    muted = videoEl.muted;
  }

  function skipForward15() {
    if (!videoEl) return;
    const target = Math.min(duration > 0 ? duration : Infinity, currentTime + 15);
    // A converted stream cannot be seeked reliably, so it starts again at the new spot.
    if (live) {
      void openStream(target);
      return;
    }
    videoEl.currentTime = target;
    currentTime = target;
    miniPlayer.updatePosition(currentTime);
  }

  function expandToFullPlayer() {
    const resumeSec = Math.floor(currentTime);
    /** @type {Record<string, string>} */
    const query = { t: String(Math.max(0, resumeSec)) };
    if (miniPlayer.titleId > 0) query.title_id = String(miniPlayer.titleId);
    if (miniPlayer.episodeId > 0) query.episode_id = String(miniPlayer.episodeId);
    if (miniPlayer.mediaType) query.media_type = miniPlayer.mediaType;
    if (miniPlayer.relPath) query.path = miniPlayer.relPath;
    if (miniPlayer.rootId) query.root_id = miniPlayer.rootId;
    if (miniPlayer.liveChannel) query.live = '1';

    closeMiniPlayer();
    onNavigate?.('media-player', query);
  }

  function closeMiniPlayer() {
    void saveProgress();
    stopAndReleaseVideo();
    offsetX = 0;
    offsetY = 0;
    miniPlayer.close();
  }

  function onDragStart(e) {
    if (e.button !== undefined && e.button !== 0) return;
    const target = /** @type {HTMLElement | null} */ (e.target);
    if (target?.closest('button')) return;
    dragging = true;
    dragStart = { x: e.clientX, y: e.clientY, ox: offsetX, oy: offsetY };
    e.currentTarget.setPointerCapture?.(e.pointerId);
  }

  function onDragMove(e) {
    if (!dragging) return;
    const dx = e.clientX - dragStart.x;
    const dy = e.clientY - dragStart.y;
    const maxLeft = -(Math.max(0, window.innerWidth - 350));
    const maxUp = -(Math.max(0, window.innerHeight - 250));
    offsetX = Math.min(8, Math.max(maxLeft, dragStart.ox + dx));
    offsetY = Math.min(8, Math.max(maxUp, dragStart.oy + dy));
  }

  function onDragEnd() {
    dragging = false;
  }

  const progressPct = $derived(duration > 0 ? Math.min(100, Math.max(0, (currentTime / duration) * 100)) : 0);
</script>

<svelte:window onpagehide={() => { void saveProgress(); endHLSSession(hlsSessionId); }} />

{#if visible}
  <aside
    class="mp-dock"
    class:is-dragging={dragging}
    style="transform: translate3d({offsetX}px, {offsetY}px, 0);"
    aria-label={t('Floating Mini-Player')}
  >
    <!-- Top drag bar & title -->
    <div
      class="mp-bar"
      role="toolbar"
      tabindex="-1"
      aria-label={t('Mini-player header')}
      onpointerdown={onDragStart}
      onpointermove={onDragMove}
      onpointerup={onDragEnd}
      onpointercancel={onDragEnd}
    >
      <span class="mp-grip" aria-hidden="true"><GripHorizontal size={13} /></span>
      <div class="mp-meta">
        <strong class="mp-title">{miniPlayer.title}</strong>
        {#if miniPlayer.subtitle}
          <span class="mp-sub">{miniPlayer.subtitle}</span>
        {/if}
      </div>
      <button
        type="button"
        class="mp-ic-btn"
        title={t('Expand to full player')}
        aria-label={t('Expand to full player')}
        onclick={expandToFullPlayer}
      >
        <Maximize2 size={14} />
      </button>
      <button
        type="button"
        class="mp-ic-btn mp-close"
        title={t('Close mini-player')}
        aria-label={t('Close mini-player')}
        onclick={closeMiniPlayer}
      >
        <X size={15} />
      </button>
    </div>

    <!-- Video Viewport -->
    <div class="mp-stage">
      <!-- svelte-ignore a11y_media_has_caption -->
      <video
        bind:this={videoEl}
        class="mp-video"
        src={source || undefined}
        poster={miniPlayer.posterUrl || undefined}
        playsinline
        onloadedmetadata={handleLoadedMetadata}
        ontimeupdate={handleTimeUpdate}
        onplay={() => (paused = false)}
        onpause={handlePause}
        onvolumechange={() => { if (videoEl) muted = videoEl.muted; }}
        onclick={togglePlay}
      ></video>
      <div class="mp-progress" aria-hidden="true">
        <div class="mp-progress-fill" style="width: {progressPct}%;"></div>
      </div>
    </div>

    <!-- Transport Controls -->
    <div class="mp-controls">
      <div class="mp-ctrl-left">
        <button
          type="button"
          class="mp-ctrl-btn"
          aria-label={paused ? t('Play') : t('Pause')}
          title={paused ? t('Play') : t('Pause')}
          onclick={togglePlay}
        >
          {#if paused}<Play size={15} />{:else}<Pause size={15} />{/if}
        </button>
        <button
          type="button"
          class="mp-ctrl-btn"
          aria-label={t('Forward 15 seconds')}
          title="+15s"
          onclick={skipForward15}
        >
          <FastForward size={14} />
          <span class="mp-step-lbl">+15s</span>
        </button>
        <button
          type="button"
          class="mp-ctrl-btn"
          aria-pressed={muted}
          aria-label={muted ? t('Unmute') : t('Mute')}
          title={muted ? t('Unmute') : t('Mute')}
          onclick={toggleMute}
        >
          {#if muted}<VolumeX size={15} />{:else}<Volume2 size={15} />{/if}
        </button>
      </div>

      <div class="mp-ctrl-right">
        <span class="mp-time tnum">
          {formatTime(currentTime)}{#if duration > 0} / {formatTime(duration)}{/if}
        </span>
        <button
          type="button"
          class="mp-expand-pill"
          onclick={expandToFullPlayer}
        >
          <Maximize2 size={12} />
          <span>{t('Full Player')}</span>
        </button>
      </div>
    </div>
  </aside>
{/if}

<style>
  .mp-dock {
    position: fixed;
    right: 20px;
    bottom: 20px;
    z-index: 92;
    width: clamp(280px, 30vw, 336px);
    max-width: calc(100vw - 24px);
    border-radius: 14px;
    background: rgba(11, 17, 30, 0.94);
    backdrop-filter: blur(18px) saturate(1.15);
    -webkit-backdrop-filter: blur(18px) saturate(1.15);
    border: 1px solid rgba(129, 140, 248, 0.34);
    box-shadow: 0 18px 46px rgba(2, 6, 23, 0.72), 0 0 0 1px rgba(255, 255, 255, 0.04) inset;
    overflow: hidden;
    color: #e2e8f0;
    user-select: none;
  }
  .mp-dock.is-dragging {
    box-shadow: 0 24px 56px rgba(2, 6, 23, 0.85), 0 0 0 1px rgba(129, 140, 248, 0.6);
  }
  .mp-bar {
    display: flex;
    align-items: center;
    gap: 7px;
    padding: 7px 9px;
    background: rgba(15, 23, 42, 0.9);
    border-bottom: 1px solid rgba(148, 163, 184, 0.14);
    cursor: grab;
    touch-action: none;
  }
  .mp-dock.is-dragging .mp-bar {
    cursor: grabbing;
  }
  .mp-grip {
    color: #64748b;
    display: grid;
    place-items: center;
    flex-shrink: 0;
  }
  .mp-meta {
    flex: 1;
    min-width: 0;
    display: flex;
    flex-direction: column;
  }
  .mp-title {
    font-size: 0.77rem;
    font-weight: 700;
    color: #f8fafc;
    white-space: nowrap;
    overflow: hidden;
    text-overflow: ellipsis;
  }
  .mp-sub {
    font-size: 0.68rem;
    color: #94a3b8;
    white-space: nowrap;
    overflow: hidden;
    text-overflow: ellipsis;
  }
  .mp-ic-btn {
    width: 27px;
    height: 27px;
    border-radius: 7px;
    border: 1px solid transparent;
    background: transparent;
    color: #cbd5e1;
    display: grid;
    place-items: center;
    cursor: pointer;
    flex-shrink: 0;
    transition: background 0.14s ease, color 0.14s ease;
  }
  .mp-ic-btn:hover {
    background: rgba(99, 102, 241, 0.18);
    color: #ffffff;
  }
  .mp-close:hover {
    background: rgba(239, 68, 68, 0.2);
    color: #fca5a5;
  }
  .mp-stage {
    position: relative;
    width: 100%;
    aspect-ratio: 16 / 9;
    background: #020617;
    overflow: hidden;
  }
  .mp-video {
    width: 100%;
    height: 100%;
    display: block;
    object-fit: contain;
    cursor: pointer;
  }
  .mp-progress {
    position: absolute;
    left: 0;
    right: 0;
    bottom: 0;
    height: 3px;
    background: rgba(148, 163, 184, 0.25);
  }
  .mp-progress-fill {
    height: 100%;
    background: linear-gradient(90deg, #6366f1, #818cf8);
    transition: width 0.2s linear;
  }
  .mp-controls {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 8px;
    padding: 7px 10px;
    background: rgba(11, 17, 30, 0.96);
  }
  .mp-ctrl-left, .mp-ctrl-right {
    display: flex;
    align-items: center;
    gap: 5px;
  }
  .mp-ctrl-btn {
    height: 28px;
    min-width: 28px;
    padding: 0 7px;
    border-radius: 7px;
    border: 1px solid rgba(148, 163, 184, 0.18);
    background: rgba(30, 41, 59, 0.65);
    color: #e2e8f0;
    display: inline-flex;
    align-items: center;
    justify-content: center;
    gap: 3px;
    font-size: 0.7rem;
    font-weight: 700;
    cursor: pointer;
    transition: border-color 0.14s ease, background 0.14s ease;
  }
  .mp-ctrl-btn:hover {
    border-color: rgba(129, 140, 248, 0.55);
    background: rgba(99, 102, 241, 0.2);
    color: #ffffff;
  }
  .mp-step-lbl {
    font-size: 0.68rem;
  }
  .mp-time {
    font-size: 0.69rem;
    color: #94a3b8;
    font-weight: 600;
    margin-right: 3px;
  }
  .mp-expand-pill {
    height: 27px;
    padding: 0 9px;
    border-radius: 7px;
    border: 1px solid rgba(129, 140, 248, 0.45);
    background: rgba(99, 102, 241, 0.22);
    color: #e0e7ff;
    display: inline-flex;
    align-items: center;
    gap: 5px;
    font-size: 0.71rem;
    font-weight: 700;
    cursor: pointer;
    transition: background 0.14s ease, border-color 0.14s ease;
  }
  .mp-expand-pill:hover {
    background: rgba(99, 102, 241, 0.36);
    border-color: rgba(165, 180, 252, 0.75);
    color: #ffffff;
  }

  @media (max-width: 900px) {
    .mp-dock {
      right: max(12px, env(safe-area-inset-right, 0px));
      bottom: calc(var(--mobile-tabbar-h, 56px) + 14px + env(safe-area-inset-bottom, 0px));
      width: min(312px, calc(100vw - 24px));
    }
    .mp-ctrl-btn, .mp-ic-btn {
      min-height: 34px;
      min-width: 34px;
    }
    .mp-expand-pill {
      min-height: 34px;
    }
  }
</style>
