<script>
  import { untrack } from 'svelte';
  import { t } from '../../lib/i18n.svelte.js';
  import {
    X, Minus, Maximize2, Minimize2, Columns2, Monitor,
  } from '@lucide/svelte';

  let {
    title = 'Vibarr',
    icon = null,
    scrollKey = '',
    floating = false,
    overlay = false,
    zIndex = 20,
    initialX = 96,
    initialY = 20,
    initialW = 1040,
    initialH = 640,
    showSplitAction = true,
    hideHomeBack = true,
    onClose,
    onMinimize,
    onToggleFloat,
    onToggleSplit,
    onFocus,
    headerActions = null,
    children,
  } = $props();

  let bodyEl = $state(null);
  let posX = $state(96);
  let posY = $state(20);
  let winW = $state(1040);
  let winH = $state(640);
  let initialized = $state(false);
  let dragging = $state(false);
  let resizing = $state(''); // '' | 'se' | 'e' | 's' | 'w' | 'sw'
  let dragStart = { px: 0, py: 0, x: 0, y: 0 };
  let resizeStart = { px: 0, py: 0, x: 0, y: 0, w: 0, h: 0 };

  const TOP_BAR_SAFE = 44;
  const DOCK_SAFE = 132;

  function clampPosition(x, y, w, h) {
    if (typeof window === 'undefined') return { x, y };
    const vw = window.innerWidth;
    const vh = window.innerHeight;
    const minX = Math.max(12 - w + 180, -Math.round(w * 0.4));
    const maxX = Math.max(20, vw - 180);
    const minY = TOP_BAR_SAFE;
    const dockClearY = Math.max(TOP_BAR_SAFE, vh - h - 84);
    const maxY = Math.max(TOP_BAR_SAFE, Math.min(vh - DOCK_SAFE, dockClearY));
    return {
      x: Math.max(minX, Math.min(maxX, x)),
      y: Math.max(minY, Math.min(maxY, y)),
    };
  }

  $effect(() => {
    if (!initialized && typeof window !== 'undefined') {
      untrack(() => {
        const vw = window.innerWidth;
        const vh = window.innerHeight;
        const w = Math.min(initialW, Math.max(560, vw - 80));
        const h = Math.min(initialH, Math.max(380, vh - TOP_BAR_SAFE - 102));
        const centeredX = Math.max(20, Math.round((vw - w) / 2));
        const centeredY = Math.max(TOP_BAR_SAFE + 8, Math.round((vh - 86 - h) / 2));
        const clamped = clampPosition(Math.min(initialX, centeredX), Math.max(TOP_BAR_SAFE + 6, Math.min(initialY + TOP_BAR_SAFE, centeredY)), w, h);
        posX = clamped.x;
        posY = clamped.y;
        winW = w;
        winH = h;
        initialized = true;
      });
    }
  });

  function handleViewportResize() {
    if (!floating || typeof window === 'undefined') return;
    const vw = window.innerWidth;
    const vh = window.innerHeight;
    winW = Math.min(winW, Math.max(420, vw - 24));
    winH = Math.min(winH, Math.max(300, vh - TOP_BAR_SAFE - 92));
    const clamped = clampPosition(posX, posY, winW, winH);
    posX = clamped.x;
    posY = clamped.y;
  }

  // Always scroll window body back to the top when moving to a new menu/route/tab.
  $effect(() => {
    const _k = scrollKey;
    if (bodyEl) bodyEl.scrollTop = 0;
  });

  function beginDrag(e) {
    if (!floating || e.button !== 0) return;
    if (e.target.closest('button, input, select, a')) return;
    onFocus?.();
    dragging = true;
    dragStart = { px: e.clientX, py: e.clientY, x: posX, y: posY };
    e.currentTarget.setPointerCapture?.(e.pointerId);
  }

  function onDragMove(e) {
    if (!dragging) return;
    const clamped = clampPosition(
      dragStart.x + (e.clientX - dragStart.px),
      dragStart.y + (e.clientY - dragStart.py),
      winW,
      winH
    );
    posX = clamped.x;
    posY = clamped.y;
  }

  function endDrag() {
    dragging = false;
  }

  function beginResize(e, dir = 'se') {
    if (!floating || e.button !== 0) return;
    e.stopPropagation();
    onFocus?.();
    resizing = dir;
    resizeStart = { px: e.clientX, py: e.clientY, x: posX, y: posY, w: winW, h: winH };
    e.currentTarget.setPointerCapture?.(e.pointerId);
  }

  function onResizeMove(e) {
    if (!resizing) return;
    const vw = typeof window !== 'undefined' ? window.innerWidth : 1440;
    const vh = typeof window !== 'undefined' ? window.innerHeight : 900;
    const dx = e.clientX - resizeStart.px;
    const dy = e.clientY - resizeStart.py;
    if (resizing.includes('e')) {
      winW = Math.max(480, Math.min(vw - posX - 12, resizeStart.w + dx));
    }
    if (resizing.includes('s')) {
      winH = Math.max(340, Math.min(vh - posY - 84, resizeStart.h + dy));
    }
    if (resizing.includes('w')) {
      const nextW = Math.max(480, Math.min(resizeStart.x + resizeStart.w - 12, resizeStart.w - dx));
      posX = resizeStart.x + (resizeStart.w - nextW);
      winW = nextW;
    }
  }

  function endResize() {
    resizing = '';
  }

  const windowStyle = $derived(
    floating
      ? `left: ${posX}px; top: ${posY}px; width: ${winW}px; height: ${winH}px; z-index: ${zIndex};`
      : `z-index: ${zIndex};`
  );
  const IconComp = $derived(icon);
</script>

<svelte:window onresize={handleViewportResize} />

<!-- svelte-ignore a11y_no_static_element_interactions -->
<section
  class="osw-frame"
  class:floating
  class:overlay-max={overlay && !floating}
  class:dragging={dragging || Boolean(resizing)}
  style={windowStyle}
  aria-label={t(title)}
  onpointerdown={() => onFocus?.()}
>
  <header
    class="osw-bar"
    class:draggable={floating}
    onpointerdown={beginDrag}
    onpointermove={onDragMove}
    onpointerup={endDrag}
    onpointercancel={endDrag}
    ondblclick={(e) => { if (!e.target?.closest?.('button, input, select, a')) onToggleFloat?.(); }}
  >
    <div class="osw-dots">
      <button type="button" class="osw-dot close" aria-label={t('Close window')} title={t('Close')} onclick={() => onClose?.()}>
        <X size={8} strokeWidth={3} />
      </button>
      <button type="button" class="osw-dot min" aria-label={t('Minimize to Desktop')} title={t('Minimize to Desktop')} onclick={() => onMinimize?.()}>
        <Minus size={8} strokeWidth={3} />
      </button>
      <button
        type="button"
        class="osw-dot max"
        aria-label={floating ? t('Maximize window') : t('Float window')}
        title={floating ? t('Maximize window') : t('Switch to Floating Window')}
        onclick={() => onToggleFloat?.()}
      >
        {#if floating}<Maximize2 size={7} strokeWidth={3} />{:else}<Minimize2 size={7} strokeWidth={3} />{/if}
      </button>
    </div>

    <div class="osw-title">
      {#if IconComp}
        <IconComp size={13} />
      {:else}
        <Monitor size={13} />
      {/if}
      <span>{t(title)}</span>
    </div>

    <div class="osw-right">
      {#if headerActions}
        {@render headerActions()}
      {/if}
      {#if showSplitAction && onToggleSplit}
        <button type="button" class="osw-act-btn" onclick={() => onToggleSplit?.()} title={t('2-Pane Split Tiling')}>
          <Columns2 size={12} /> <span>{t('Split')}</span>
        </button>
      {/if}
      <button
        type="button"
        class="osw-act-btn"
        onclick={() => onToggleFloat?.()}
        aria-label={floating ? t('Maximize window') : t('Float window')}
        title={floating ? t('Maximize window') : t('Float & Drag Window')}
      >
        {#if floating}<Maximize2 size={12} />{:else}<Minimize2 size={12} />{/if}
      </button>
    </div>
  </header>

  <div class="osw-body" data-home-back={hideHomeBack ? '1' : undefined} bind:this={bodyEl}>
    {@render children?.()}
  </div>

  {#if floating}
    <div class="osw-resize-e" onpointerdown={(e) => beginResize(e, 'e')} onpointermove={onResizeMove} onpointerup={endResize} onpointercancel={endResize}></div>
    <div class="osw-resize-w" onpointerdown={(e) => beginResize(e, 'w')} onpointermove={onResizeMove} onpointerup={endResize} onpointercancel={endResize}></div>
    <div class="osw-resize-s" onpointerdown={(e) => beginResize(e, 's')} onpointermove={onResizeMove} onpointerup={endResize} onpointercancel={endResize}></div>
    <div class="osw-resize-sw" onpointerdown={(e) => beginResize(e, 'sw')} onpointermove={onResizeMove} onpointerup={endResize} onpointercancel={endResize}></div>
    <div
      class="osw-resize-se"
      title={t('Drag to resize window')}
      onpointerdown={(e) => beginResize(e, 'se')}
      onpointermove={onResizeMove}
      onpointerup={endResize}
      onpointercancel={endResize}
    ></div>
  {/if}
</section>

<style>
  .osw-frame {
    position: relative;
    width: min(1420px, calc(100vw - 36px));
    height: calc(100vh - 38px - 96px);
    margin: 12px auto 0;
    display: flex;
    flex-direction: column;
    border-radius: 16px;
    border: 1px solid rgba(129, 140, 248, 0.36);
    background: rgba(10, 16, 30, 0.94);
    backdrop-filter: blur(22px);
    box-shadow: 0 32px 90px rgba(0, 0, 0, 0.72), inset 0 1px 0 rgba(255, 255, 255, 0.06);
    overflow: hidden;
    transition: box-shadow 0.2s ease, border-color 0.2s ease;
  }
  .osw-frame.floating {
    position: fixed;
    top: 50px;
    margin: 0;
    max-width: none;
    max-height: none;
    border-color: rgba(129, 140, 248, 0.48);
    box-shadow: 0 36px 100px rgba(0, 0, 0, 0.8), 0 0 0 1px rgba(99, 102, 241, 0.16);
  }
  .osw-frame.overlay-max {
    position: fixed;
    top: 44px;
    left: 16px;
    right: 16px;
    bottom: 88px;
    width: auto;
    height: auto;
    margin: 0;
    border-color: rgba(129, 140, 248, 0.46);
    box-shadow: 0 36px 100px rgba(0, 0, 0, 0.84);
  }
  .osw-frame.dragging {
    user-select: none;
    transition: none;
  }
  .osw-bar {
    flex-shrink: 0;
    height: 40px;
    padding: 0 14px;
    display: grid;
    grid-template-columns: 1fr auto 1fr;
    align-items: center;
    gap: 10px;
    background: linear-gradient(180deg, rgba(15, 23, 42, 0.96), rgba(9, 14, 26, 0.96));
    border-bottom: 1px solid rgba(129, 140, 248, 0.22);
    user-select: none;
  }
  .osw-bar.draggable {
    cursor: grab;
  }
  .osw-frame.dragging .osw-bar.draggable {
    cursor: grabbing;
  }
  .osw-dots {
    display: flex;
    align-items: center;
    gap: 7px;
  }
  .osw-dot {
    width: 13px;
    height: 13px;
    border-radius: 50%;
    border: none;
    padding: 0;
    display: inline-grid;
    place-items: center;
    cursor: pointer;
    color: transparent;
    transition: transform 0.12s ease, color 0.12s ease, filter 0.12s ease;
  }
  .osw-dot.close { background: #f43f5e; box-shadow: 0 0 10px rgba(244, 63, 94, 0.45); }
  .osw-dot.min { background: #38bdf8; box-shadow: 0 0 10px rgba(56, 189, 248, 0.45); }
  .osw-dot.max { background: #34d399; box-shadow: 0 0 10px rgba(52, 211, 153, 0.45); }
  .osw-dots:hover .osw-dot { color: rgba(6, 10, 20, 0.85); }
  .osw-dot:hover { transform: scale(1.12); filter: brightness(1.1); }

  .osw-title {
    display: inline-flex;
    align-items: center;
    justify-content: center;
    gap: 7px;
    font-size: 0.78rem;
    font-weight: 700;
    color: #e2e8f0;
    letter-spacing: 0.01em;
    min-width: 0;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .osw-right {
    display: flex;
    align-items: center;
    justify-content: flex-end;
    gap: 6px;
  }
  .osw-act-btn {
    display: inline-flex;
    align-items: center;
    gap: 5px;
    height: 24px;
    padding: 0 8px;
    border-radius: 7px;
    border: 1px solid rgba(148, 163, 184, 0.22);
    background: rgba(15, 23, 42, 0.75);
    color: #cbd5e1;
    font-size: 0.71rem;
    font-weight: 600;
    cursor: pointer;
    transition: border-color 0.15s ease, color 0.15s ease, background 0.15s ease;
  }
  .osw-act-btn:hover {
    border-color: rgba(129, 140, 248, 0.6);
    background: rgba(99, 102, 241, 0.2);
    color: #fff;
  }
  .osw-body {
    flex: 1;
    min-height: 0;
    overflow-y: auto;
    overflow-x: hidden;
    padding: 0 22px 28px;
    position: relative;
    container-type: inline-size;
    container-name: desktop-win;
  }
  /* Non-appbar views (Library, Home, etc.) get comfortable top spacing; app-bar views sit flush at y=0. */
  .osw-body > :global(:first-child:not(.as-shell):not(.crumb-bar):not(.settings-subtabs):not(.settings-single):not(.dbw-root):not(:has(.crumb-bar))) {
    margin-top: 18px;
  }
  /* Dock sub-app shells and sticky headers flush to the top/sides of Desktop Mode windows
     so they never float with a gap above or let scrolled content bleed around the edges. */
  /* App side menus fill the window height; the window's own close button replaces the back link. */
  .osw-body :global(.as-shell) {
    margin: 0 -22px -28px;
    width: calc(100% + 44px);
    min-height: calc(100% + 28px);
  }
  .osw-body :global(.as-menu) { height: auto; position: sticky; top: 0; }
  .osw-body :global(.as-head) { display: none; }
  @container desktop-win (max-width: 760px) {
    .osw-body :global(.as-shell) { --as-w: 172px; }
    .osw-body :global(.as-badge) { display: none; }
  }
  /* Inside a Desktop Mode window, the window chrome already shows the app title & close button.
     Hiding redundant in-app back/brand chrome prevents double-titles and gives tabs plenty of room. */
  .osw-body[data-home-back="1"] :global(.crumb-back) {
    display: none !important;
  }
  /* Keep embedded EPG guide, cinema player, and Settings save bar inside the window viewport. */
  .osw-body :global(.guide-scroll) {
    max-height: min(68vh, calc(100vh - 250px));
  }
  .osw-body :global(.cp-shell) {
    max-height: min(76vh, calc(100vh - 210px));
  }
  .osw-body :global(.save-bar) {
    position: sticky;
    left: auto;
    bottom: 12px;
    transform: none;
    margin: 16px auto 0;
    width: fit-content;
    max-width: 100%;
    z-index: 30;
  }
  /* Disk free is already shown in the Desktop OS top bar; hide the duplicate inside the queue header. */
  .osw-body :global(.dl-cap-disk),
  .osw-body :global(.dl-disk-sep) {
    display: none !important;
  }
  .osw-body :global(.settings-subtabs) {
    margin: 0 -22px 0 !important;
    padding: 10px 20px !important;
    border-radius: 0 !important;
    border-bottom: 1px solid rgba(148, 163, 184, 0.14);
    background: rgba(11, 18, 32, 0.94);
  }
  .osw-body :global(.crumb-bar) {
    position: sticky !important;
    top: 0 !important;
    margin: 0 -22px 18px !important;
    padding: 8px 18px !important;
    border-radius: 0 !important;
    border-top: none !important;
    border-left: none !important;
    border-right: none !important;
    background: rgba(11, 18, 32, 0.98) !important;
    box-shadow: 0 4px 16px rgba(2, 6, 23, 0.55);
  }
  .osw-body :global(.rq-body .crumb-bar) {
    position: static !important;
    margin: 0 0 14px !important;
    padding: 10px 14px !important;
    border-radius: 12px !important;
    border: 1px solid rgba(148, 163, 184, 0.14) !important;
    background: rgba(15, 23, 42, 0.72) !important;
    box-shadow: none !important;
  }
  /* Container-query layout adaptation for resized & split-screen Desktop windows */
  @container desktop-win (max-width: 960px) {
    .osw-body :global(.dl-limit-wrap),
    .osw-body :global(.dl-live-chip) {
      display: none !important;
    }
    .osw-body :global(.dls-grid),
    .osw-body :global(.iptv-set-grid),
    .osw-body :global(.cvo-grid) {
      grid-template-columns: 1fr;
    }
    .osw-body :global(.cvo-kpi-strip) {
      grid-template-columns: repeat(2, minmax(0, 1fr));
    }
  }
  @container desktop-win (max-width: 720px) {
    .osw-body :global(.dl-cap-meta),
    .osw-body :global(.dl-cap-sep),
    .osw-body :global(.wa-act-lbl) {
      display: none !important;
    }
    .osw-body :global(.dl-tab),
    .osw-body :global(.tv-tab),
    .osw-body :global(.wa-tab),
    .osw-body :global(.rq-tab),
    .osw-body :global(.cv-tab) {
      padding: 0 9px;
    }
    .osw-body :global(.form-grid-2),
    .osw-body :global(.form-grid-4) {
      grid-template-columns: 1fr;
    }
  }
  .osw-resize-e {
    position: absolute;
    top: 40px;
    right: 0;
    bottom: 18px;
    width: 7px;
    cursor: ew-resize;
  }
  .osw-resize-w {
    position: absolute;
    top: 40px;
    left: 0;
    bottom: 18px;
    width: 7px;
    cursor: ew-resize;
  }
  .osw-resize-s {
    position: absolute;
    left: 18px;
    right: 18px;
    bottom: 0;
    height: 7px;
    cursor: ns-resize;
  }
  .osw-resize-sw {
    position: absolute;
    left: 0;
    bottom: 0;
    width: 18px;
    height: 18px;
    cursor: nesw-resize;
  }
  .osw-resize-se {
    position: absolute;
    right: 0;
    bottom: 0;
    width: 22px;
    height: 22px;
    cursor: nwse-resize;
    background: linear-gradient(135deg, transparent 52%, rgba(129, 140, 248, 0.7) 52%, rgba(129, 140, 248, 0.7) 66%, transparent 66%, transparent 76%, rgba(129, 140, 248, 0.7) 76%);
    border-bottom-right-radius: 16px;
  }
</style>
