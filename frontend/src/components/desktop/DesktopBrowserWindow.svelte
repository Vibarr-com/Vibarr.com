<script>
  import { onDestroy, untrack } from 'svelte';
  import { t } from '../../lib/i18n.svelte.js';
  import { apiUrl } from '../../lib/base.js';
  import { session } from '../../lib/stores/workspace.svelte.js';
  import {
    Globe, ArrowLeft, ArrowRight, RefreshCw, Home, Trash2, Settings,
    Download, CheckCircle2, AlertTriangle, Loader2, Server, ExternalLink, Power,
    Maximize2, Minimize2,
  } from '@lucide/svelte';
  import DesktopWindow from './DesktopWindow.svelte';
  import { isSafeHttpUrl } from './desktopConfig.js';

  let {
    open = false,
    paused = false,
    zIndex = 45,
    externalApps = [],
    pinnedApps = [],
    onClose,
    onMinimize,
    onFocus,
    onOpenBrowserSettings,
    onNotice = () => {},
  } = $props();

  let floating = $state(true);
  let loading = $state(true);
  let installing = $state(false);
  let clearing = $state(false);
  let uninstalling = $state(false);
  let statusMsg = $state('');
  let errMsg = $state('');
  let homeUrl = $state('https://duckduckgo.com');
  const requiresPasswordSession = $derived(Boolean(session.user && session.user.auth_method && session.user.auth_method !== 'session'));

  // Built-in browser runtime state
  let builtinReady = $state(false);
  let runtime = $state({ state: 'idle', percent: 0, detail: '', version: '', source: 'none', supported: true });
  let dataDir = $state('/config/browser');
  let pollTimer = null;

  // Live interactive CDP WebSocket session state
  let ws = null;
  let wsConnected = $state(false);
  let wsConnecting = $state(false);
  let pageUrl = $state('https://duckduckgo.com');
  let addressInput = $state('https://duckduckgo.com');
  let addressFocused = $state(false);
  let pageTitle = $state('Vibarr Browser');
  let canBack = $state(false);
  let canForward = $state(false);
  let hasFirstFrame = $state(false);

  let rootEl = $state(null);
  let stageEl = $state(null);
  let canvasEl = $state(null);
  let isFullscreen = $state(false);
  let vpWidth = $state(960);
  let vpHeight = $state(560);
  let resizeObs = null;
  let resizeTimer = null;
  let lastMoveAt = 0;
  let lastClick = { button: -1, x: 0, y: 0, at: 0, count: 0 };
  let alive = true;
  let closingWS = false;

  function stopPolling() {
    if (pollTimer) {
      clearInterval(pollTimer);
      pollTimer = null;
    }
  }

  function disconnectWS() {
    if (ws) {
      closingWS = true;
      const prev = ws;
      ws = null;
      try { prev.close(); } catch {}
      closingWS = false;
    }
    wsConnected = false;
    wsConnecting = false;
  }

  async function loadBrowserStatus() {
    try {
      const res = await fetch('/api/v1/desktop/browser');
      if (!alive || !open) return;
      if (!res.ok) {
        const d = await res.json().catch(() => ({}));
        if (alive && open) errMsg = d.detail || t('Could not reach built-in browser service.');
        return;
      }
      const d = await res.json();
      if (!alive || !open) return;
      builtinReady = Boolean(d.builtin_ready);
      runtime = d.runtime || { state: 'idle', percent: 0, detail: '', supported: true };
      dataDir = d.data_dir || '/config/browser';
      const nextHome = String(d.config?.home_url || '').trim();
      homeUrl = isSafeHttpUrl(nextHome) ? nextHome : 'https://duckduckgo.com';

      if (runtime.state === 'downloading' || runtime.state === 'extracting') {
        startInstallPolling();
      } else {
        stopPolling();
      }
      if (builtinReady && open && !ws && !wsConnecting) {
        connectWS();
      }
    } catch {
      if (alive) errMsg = t('Could not reach built-in browser service.');
    } finally {
      loading = false;
    }
  }

  let installPollBusy = false;

  function startInstallPolling() {
    if (!alive || !open || pollTimer) return;
    pollTimer = setInterval(async () => {
      if (!alive || !open) {
        stopPolling();
        return;
      }
      if (installPollBusy) return;
      installPollBusy = true;
      try {
        await loadBrowserStatus();
      } finally {
        installPollBusy = false;
      }
      if (!alive || !open || builtinReady || runtime.state === 'error' || runtime.state === 'idle') {
        stopPolling();
      }
    }, 1000);
  }

  async function installBuiltinBrowser() {
    if (installing) return;
    installing = true;
    errMsg = '';
    statusMsg = '';
    try {
      const res = await fetch('/api/v1/desktop/browser/install', { method: 'POST' });
      const d = await res.json().catch(() => ({}));
      if (!res.ok) {
        errMsg = d.detail || t('Could not start built-in browser installation.');
        return;
      }
      builtinReady = Boolean(d.builtin_ready);
      runtime = d.runtime || runtime;
      if (builtinReady) {
        connectWS();
      } else {
        startInstallPolling();
      }
    } catch {
      errMsg = t('Network error starting browser installation.');
    } finally {
      installing = false;
    }
  }

  async function uninstallBuiltinBrowser() {
    if (uninstalling) return;
    if (!confirm(t('Uninstall the built-in browser runtime (~155 MB)? You can reinstall it later from Browser Settings.'))) return;
    uninstalling = true;
    hasFirstFrame = false;
    errMsg = '';
    disconnectWS();
    try {
      const res = await fetch('/api/v1/desktop/browser/uninstall', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ remove_profile: false }),
      });
      if (res.ok) {
        await loadBrowserStatus();
        statusMsg = t('Built-in browser runtime removed.');
        onNotice?.(statusMsg);
      } else {
        const d = await res.json().catch(() => ({}));
        errMsg = d.detail || t('Could not uninstall built-in browser runtime.');
      }
    } catch {
      errMsg = t('Network error uninstalling built-in browser runtime.');
    } finally {
      uninstalling = false;
    }
  }

  function connectWS() {
    if (typeof window === 'undefined' || !open || !builtinReady || ws || wsConnecting) return;
    if (requiresPasswordSession) {
      errMsg = t('Sign in with your owner password session to use the Built-In Browser (disabled in Local Bypass / No Login mode for security).');
      return;
    }
    wsConnecting = true;
    errMsg = '';
    const proto = window.location.protocol === 'https:' ? 'wss:' : 'ws:';
    const socket = new WebSocket(`${proto}//${window.location.host}${apiUrl('/api/v1/desktop/browser/session/ws')}`);
    ws = socket;

    socket.onopen = () => {
      if (ws !== socket) return;
      wsConnecting = false;
      wsConnected = true;
      sendResizeNow();
    };

    socket.onmessage = (ev) => {
      if (ws !== socket) return;
      let msg;
      try { msg = JSON.parse(ev.data); } catch { return; }
      if (msg.type === 'frame' && msg.data && canvasEl) {
        const img = new Image();
        img.onload = () => {
          if (!canvasEl) return;
          const ctx = canvasEl.getContext('2d');
          if (!ctx) return;
          if (canvasEl.width !== img.naturalWidth || canvasEl.height !== img.naturalHeight) {
            canvasEl.width = img.naturalWidth;
            canvasEl.height = img.naturalHeight;
          }
          ctx.drawImage(img, 0, 0);
          hasFirstFrame = true;
        };
        img.src = 'data:image/jpeg;base64,' + msg.data;
      } else if (msg.type === 'meta') {
        if (msg.url) {
          pageUrl = msg.url;
          if (!addressFocused) addressInput = msg.url;
        }
        if (msg.title) pageTitle = msg.title;
        canBack = Boolean(msg.canBack);
        canForward = Boolean(msg.canForward);
      } else if (msg.type === 'error' || msg.type === 'notice') {
        errMsg = msg.detail || '';
      }
    };

    socket.onerror = () => {
      if (ws !== socket) return;
      wsConnecting = false;
    };

    socket.onclose = () => {
      if (ws !== socket) return;
      ws = null;
      wsConnected = false;
      wsConnecting = false;
      hasFirstFrame = false;
      if (alive && open && !closingWS && !errMsg) {
        errMsg = t('Browser session disconnected. Click Reconnect to resume.');
      }
    };
  }

  function sendWS(obj) {
    if (ws && ws.readyState === WebSocket.OPEN) {
      ws.send(JSON.stringify(obj));
    }
  }

  function sendResizeNow() {
    if (!stageEl) return;
    const rect = stageEl.getBoundingClientRect();
    let w = Math.round(rect.width);
    let h = Math.round(rect.height);
    if (w <= 0 || h <= 0) return;
    // Scale natively to the full container/monitor up to 4K (3840x2160), preserving aspect ratio on ultrawides.
    const scale = Math.min(1, 3840 / w, 2160 / h);
    w = Math.max(480, Math.round(w * scale));
    h = Math.max(320, Math.round(h * scale));
    vpWidth = w;
    vpHeight = h;
    sendWS({ type: 'resize', width: w, height: h });
  }

  async function toggleRealFullscreen() {
    if (typeof document === 'undefined' || !rootEl) {
      floating = !floating;
      setTimeout(sendResizeNow, 180);
      return;
    }
    const doc = /** @type {any} */ (document);
    const el = /** @type {any} */ (rootEl);
    const activeFS = document.fullscreenElement || doc.webkitFullscreenElement;
    try {
      if (activeFS) {
        if (document.exitFullscreen) await document.exitFullscreen();
        else if (doc.webkitExitFullscreen) doc.webkitExitFullscreen();
      } else {
        if (el.requestFullscreen) await el.requestFullscreen();
        else if (el.webkitRequestFullscreen) el.webkitRequestFullscreen();
        else floating = !floating;
      }
    } catch {
      // Fallback to maximizing inside Desktop if the browser blocks Fullscreen API.
      floating = !floating;
    }
    setTimeout(sendResizeNow, 180);
  }

  function navigateTo(rawUrl) {
    const u = String(rawUrl || '').trim();
    if (!u) return;
    errMsg = '';
    sendWS({ type: 'navigate', url: u });
    canvasEl?.focus();
  }

  function submitAddress(e) {
    e.preventDefault();
    navigateTo(addressInput);
  }

  function coordsForEvent(e) {
    if (!canvasEl) return { x: 0, y: 0 };
    const rect = canvasEl.getBoundingClientRect();
    if (rect.width <= 0 || rect.height <= 0) return { x: 0, y: 0 };
    const scaleX = (canvasEl.width || vpWidth) / rect.width;
    const scaleY = (canvasEl.height || vpHeight) / rect.height;
    return {
      x: Math.max(0, Math.round((e.clientX - rect.left) * scaleX)),
      y: Math.max(0, Math.round((e.clientY - rect.top) * scaleY)),
    };
  }

  function modifiersForEvent(e) {
    return (e.altKey ? 1 : 0) | (e.ctrlKey ? 2 : 0) | (e.metaKey ? 4 : 0) | (e.shiftKey ? 8 : 0);
  }

  function buttonName(btn) {
    if (btn === 1) return 'middle';
    if (btn === 2) return 'right';
    return 'left';
  }

  // Pointer events carry no click count, so double and triple clicks are counted here.
  function countClick(e) {
    const again = e.button === lastClick.button && e.timeStamp - lastClick.at < 500
      && Math.abs(e.clientX - lastClick.x) <= 4 && Math.abs(e.clientY - lastClick.y) <= 4;
    const count = again ? (lastClick.count % 3) + 1 : 1;
    lastClick = { button: e.button, x: e.clientX, y: e.clientY, at: e.timeStamp, count };
    return count;
  }

  function onCanvasPointerDown(e) {
    onFocus?.();
    canvasEl?.focus();
    // Keeps the release coming here even when the pointer has left the page area.
    canvasEl?.setPointerCapture(e.pointerId);
    const { x, y } = coordsForEvent(e);
    sendWS({
      type: 'mouse',
      action: 'down',
      x,
      y,
      button: buttonName(e.button),
      clickCount: countClick(e),
      modifiers: modifiersForEvent(e),
    });
  }

  function onCanvasPointerUp(e) {
    const { x, y } = coordsForEvent(e);
    sendWS({
      type: 'mouse',
      action: 'up',
      x,
      y,
      button: buttonName(e.button),
      clickCount: Math.max(1, lastClick.count),
      modifiers: modifiersForEvent(e),
    });
  }

  function onCanvasPointerMove(e) {
    const now = performance.now();
    if (now - lastMoveAt < 32) return;
    lastMoveAt = now;
    const { x, y } = coordsForEvent(e);
    const held = (e.buttons & 1 && 'left') || (e.buttons & 2 && 'right') || (e.buttons & 4 && 'middle') || 'none';
    sendWS({ type: 'mouse', action: 'move', x, y, button: held, buttons: e.buttons, modifiers: modifiersForEvent(e) });
  }

  function onCanvasWheel(e) {
    e.preventDefault();
    const { x, y } = coordsForEvent(e);
    sendWS({
      type: 'mouse',
      action: 'wheel',
      x,
      y,
      deltaX: Math.round(e.deltaX),
      deltaY: Math.round(e.deltaY),
      modifiers: modifiersForEvent(e),
    });
  }

  // Option on a Mac and AltGr elsewhere type characters such as @, so those presses are text, not shortcuts.
  function typedText(e) {
    if (e.key === 'Enter') return '\r';
    if (e.key.length !== 1 || e.metaKey) return '';
    if (e.getModifierState('AltGraph')) return e.key;
    const isMac = /mac|iphone|ipad/i.test(navigator.platform || '');
    return e.ctrlKey || (e.altKey && !isMac) ? '' : e.key;
  }

  function onCanvasKeyDown(e) {
    if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === 'v') {
      return; // allow native paste handler
    }
    e.preventDefault();
    const text = typedText(e);
    const isCharacter = text !== '' && e.key.length === 1;
    sendWS({
      type: 'key',
      action: 'down',
      key: e.key,
      code: e.code,
      text,
      keyCode: e.keyCode || 0,
      // The character already includes Alt and Ctrl; sending them too would make it a shortcut again.
      modifiers: isCharacter ? modifiersForEvent(e) & ~3 : modifiersForEvent(e),
    });
  }

  function onCanvasKeyUp(e) {
    e.preventDefault();
    sendWS({
      type: 'key',
      action: 'up',
      key: e.key,
      code: e.code,
      keyCode: e.keyCode || 0,
      modifiers: modifiersForEvent(e),
    });
  }

  function onCanvasPaste(e) {
    const txt = e.clipboardData?.getData('text/plain');
    if (txt) {
      e.preventDefault();
      sendWS({ type: 'paste', text: txt });
    }
  }

  async function clearHistory() {
    if (clearing) return;
    if (!confirm(t('Clear browsing history, cache and cookies? This will sign you out of websites. Your browser setup is kept.'))) return;
    clearing = true;
    errMsg = '';
    // The server stops the running browser to clear it, so drop the session here and start a new one after.
    disconnectWS();
    hasFirstFrame = false;
    let failure = '';
    try {
      const res = await fetch('/api/v1/desktop/browser/clear-history', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ mode: 'history' }),
      });
      if (res.ok) {
        statusMsg = t('Browsing history & cache cleared while keeping your browser setup intact.');
        onNotice?.(statusMsg);
        setTimeout(() => { statusMsg = ''; }, 3000);
      } else {
        failure = t('Could not clear browsing history.');
      }
    } catch {
      failure = t('Network error clearing browsing history.');
    } finally {
      clearing = false;
    }
    if (alive) connectWS();
    errMsg = failure;
  }

  // System Settings can clear the browser too, which ends the session this window is showing.
  async function reloadAfterClear() {
    if (!open || clearing) return;
    disconnectWS();
    hasFirstFrame = false;
    errMsg = '';
    await loadBrowserStatus();
  }

  function handleWindowClose() {
    if (typeof document !== 'undefined') {
      const doc = /** @type {any} */ (document);
      if (document.fullscreenElement || doc.webkitFullscreenElement) {
        if (document.exitFullscreen) document.exitFullscreen().catch(() => {});
        else if (doc.webkitExitFullscreen) doc.webkitExitFullscreen();
      }
    }
    disconnectWS();
    stopPolling();
    hasFirstFrame = false;
    fetch('/api/v1/desktop/browser/stop', { method: 'POST', keepalive: true }).catch(() => {});
    onClose?.();
  }

  const quickExternalLinks = $derived.by(() => {
    const out = [];
    for (const a of [...(pinnedApps || []), ...(externalApps || [])]) {
      if (a && isSafeHttpUrl(a.url)) out.push(a);
    }
    return out.slice(0, 6);
  });

  let wasOpen = false;
  $effect(() => {
    const isOpen = open;
    if (isOpen && !wasOpen) {
      wasOpen = true;
      untrack(() => loadBrowserStatus());
    } else if (!isOpen && wasOpen) {
      wasOpen = false;
      untrack(() => {
        disconnectWS();
        stopPolling();
        hasFirstFrame = false;
      });
    }
  });

  $effect(() => {
    if (!open || typeof document === 'undefined') {
      isFullscreen = false;
      return;
    }
    const syncFS = () => {
      const doc = /** @type {any} */ (document);
      const fsEl = document.fullscreenElement || doc.webkitFullscreenElement;
      isFullscreen = Boolean(fsEl && rootEl && (fsEl === rootEl || rootEl.contains(fsEl)));
      setTimeout(sendResizeNow, 120);
    };
    syncFS();
    document.addEventListener('fullscreenchange', syncFS);
    document.addEventListener('webkitfullscreenchange', syncFS);
    return () => {
      document.removeEventListener('fullscreenchange', syncFS);
      document.removeEventListener('webkitfullscreenchange', syncFS);
    };
  });

  $effect(() => {
    if (!open || typeof window === 'undefined') return;
    window.addEventListener('vibarr:browser-cleared', reloadAfterClear);
    return () => window.removeEventListener('vibarr:browser-cleared', reloadAfterClear);
  });

  $effect(() => {
    if (!open || !wsConnected || typeof document === 'undefined') return;
    const syncPause = () => {
      sendWS({ type: (paused || document.hidden) ? 'pause' : 'resume' });
    };
    syncPause();
    document.addEventListener('visibilitychange', syncPause);
    return () => {
      document.removeEventListener('visibilitychange', syncPause);
    };
  });

  $effect(() => {
    if (!stageEl || !open) return;
    resizeObs = new ResizeObserver(() => {
      if (resizeTimer) clearTimeout(resizeTimer);
      resizeTimer = setTimeout(sendResizeNow, 150);
    });
    resizeObs.observe(stageEl);
    return () => {
      resizeObs?.disconnect();
      resizeObs = null;
    };
  });

  onDestroy(() => {
    alive = false;
    if (resizeTimer) {
      clearTimeout(resizeTimer);
      resizeTimer = null;
    }
    disconnectWS();
    stopPolling();
    resizeObs?.disconnect();
  });
</script>

{#if open}
  <DesktopWindow
    title={builtinReady && pageTitle ? `${pageTitle} — Vibarr Browser` : 'Vibarr Desktop Browser'}
    icon={Globe}
    {floating}
    overlay={true}
    {zIndex}
    initialX={140}
    initialY={16}
    initialW={1020}
    initialH={640}
    showSplitAction={false}
    onClose={handleWindowClose}
    onMinimize={() => onMinimize?.()}
    onToggleFloat={toggleRealFullscreen}
    {onFocus}
  >
    {#snippet headerActions()}
      {#if builtinReady}
        <button type="button" class="dbw-head-btn" disabled={clearing} onclick={clearHistory} title={t('Clear Browsing History & Cache (Keep Setup)')}>
          <Trash2 size={12} /> <span>{t('Clear History')}</span>
        </button>
        {#if runtime.source === 'managed'}
          <button type="button" class="dbw-head-btn danger" disabled={uninstalling} onclick={uninstallBuiltinBrowser} aria-label={t('Uninstall Built-In Browser')} title={t('Uninstall Built-In Browser')}>
            <Power size={12} />
          </button>
        {/if}
      {/if}
      <button type="button" class="dbw-head-btn" onclick={() => onOpenBrowserSettings?.()} title={t('Browser Settings')}>
        <Settings size={12} />
      </button>
    {/snippet}

    <div class="dbw-root" class:is-fullscreen={isFullscreen} bind:this={rootEl}>
      {#if builtinReady}
        <!-- Real Built-In Browser Toolbar -->
        <div class="dbw-toolbar">
          <div class="dbw-nav-btns">
            <button type="button" class="dbw-nav-ic" disabled={!canBack} aria-label={t('Back')} onclick={() => sendWS({ type: 'back' })}>
              <ArrowLeft size={14} />
            </button>
            <button type="button" class="dbw-nav-ic" disabled={!canForward} aria-label={t('Forward')} onclick={() => sendWS({ type: 'forward' })}>
              <ArrowRight size={14} />
            </button>
            <button type="button" class="dbw-nav-ic" aria-label={t('Reload')} onclick={() => sendWS({ type: 'reload' })}>
              <RefreshCw size={13} />
            </button>
            <button type="button" class="dbw-nav-ic" aria-label={t('Home')} onclick={() => navigateTo(homeUrl)}>
              <Home size={13} />
            </button>
          </div>

          <form class="dbw-addr-form" onsubmit={submitAddress}>
            <input
              id="dbw-address-bar"
              name="dbw_address_bar"
              type="text"
              class="dbw-addr-input"
              aria-label={t('Browser address bar')}
              bind:value={addressInput}
              onfocus={() => { addressFocused = true; }}
              onblur={() => { addressFocused = false; }}
              placeholder={t('Enter URL or search DuckDuckGo…')}
              autocomplete="off"
            />
          </form>

          <button
            type="button"
            class="dbw-nav-ic"
            class:active={isFullscreen}
            onclick={toggleRealFullscreen}
            aria-label={isFullscreen ? t('Exit Fullscreen') : t('Fullscreen')}
            title={isFullscreen ? `${t('Exit Fullscreen')} (Esc)` : t('Fullscreen')}
          >
            {#if isFullscreen}<Minimize2 size={13} />{:else}<Maximize2 size={13} />{/if}
          </button>

          <a class="dbw-nav-ic" href={isSafeHttpUrl(pageUrl) ? pageUrl : 'https://duckduckgo.com'} target="_blank" rel="noopener noreferrer" title={t('Open in Full Tab')}>
            <ExternalLink size={13} />
          </a>
        </div>

        {#if errMsg}
          <div class="dbw-strip err" role="alert"><AlertTriangle size={13} /> {errMsg}</div>
        {:else if statusMsg}
          <div class="dbw-strip ok" role="status"><CheckCircle2 size={13} /> {statusMsg}</div>
        {/if}

        <!-- Live Interactive Chromium Canvas -->
        <div class="dbw-stage" bind:this={stageEl}>
          {#if !hasFirstFrame}
            <div class="dbw-launching">
              {#if requiresPasswordSession}
                <AlertTriangle size={28} />
                <strong>{t('Owner password sign-in required')}</strong>
              {:else}
                <Loader2 size={28} class="dbw-spin" />
                <strong>{wsConnected ? t('Loading page…') : t('Launching Built-In Chromium…')}</strong>
                {#if !wsConnected && !wsConnecting}
                  <button type="button" class="v-btn sm-p" onclick={connectWS}>{t('Reconnect Browser')}</button>
                {/if}
              {/if}
            </div>
          {/if}
          <!-- svelte-ignore a11y_no_noninteractive_tabindex -->
          <canvas
            bind:this={canvasEl}
            class="dbw-canvas"
            class:ready={hasFirstFrame}
            tabindex="0"
            width={vpWidth}
            height={vpHeight}
            onpointerdown={onCanvasPointerDown}
            onpointerup={onCanvasPointerUp}
            onpointermove={onCanvasPointerMove}
            onwheel={onCanvasWheel}
            onkeydown={onCanvasKeyDown}
            onkeyup={onCanvasKeyUp}
            onpaste={onCanvasPaste}
            oncontextmenu={(e) => e.preventDefault()}
          ></canvas>
        </div>
      {:else}
        <!-- 1-Click In-App Built-In Browser Installer (Zero extra containers / ports!) -->
        <div class="dbw-install-wrap">
          <div class="dbw-install-card">
            <span class="dbw-hero-ic"><Globe size={28} /></span>
            <h3>{t('Built-In Vibarr Desktop Browser')}</h3>
            <p class="dbw-desc">
              {t('Install Chromium directly inside Vibarr with one click — no extra Docker containers or ports required. Your browser stays isolated in')}
              <code>{dataDir}</code>,
              {t('uses 0 MB RAM when closed, and works on any website right inside this draggable window.')}
            </p>

            {#if errMsg}
              <div class="dbw-alert err" role="alert"><AlertTriangle size={14} /> {errMsg}</div>
            {/if}

            {#if runtime.state === 'downloading' || runtime.state === 'extracting'}
              <div class="dbw-progress-box">
                <div class="dbw-prog-head">
                  <span><Loader2 size={14} class="dbw-spin" /> {runtime.detail || t('Installing Built-In Chromium…')}</span>
                  <strong class="tnum">{runtime.percent || 0}%</strong>
                </div>
                <div class="dbw-prog-bar"><span style="width: {Math.min(100, Math.max(4, runtime.percent || 0))}%"></span></div>
              </div>
            {:else}
              {#if runtime.state === 'error' && runtime.detail}
                <div class="dbw-alert err" role="alert"><AlertTriangle size={14} /> {runtime.detail}</div>
              {/if}
              <div class="dbw-install-acts">
                <button
                  type="button"
                  class="v-btn"
                  disabled={loading || installing || !runtime.supported}
                  onclick={installBuiltinBrowser}
                >
                  <Download size={15} /> {t('Install Built-In Chromium Browser')}
                </button>
              </div>
              <small class="dbw-hint">
                {runtime.supported
                  ? t('Downloads official portable Chromium (~155 MB) once into your Vibarr config folder. Removable anytime.')
                  : t('Auto-install supports Linux amd64, macOS, and Windows.')}
              </small>
            {/if}

            {#if quickExternalLinks.length > 0}
              <div class="dbw-quick">
                <span class="dbw-q-lbl">{t('QUICK LAUNCH PINNED & CONNECTED APPS')}</span>
                <div class="dbw-q-pills">
                  {#each quickExternalLinks as item (item.id || item.url)}
                    <a class="dbw-q-pill" href={item.url} target="_blank" rel="noopener noreferrer">
                      <Server size={12} />
                      <span>{item.label}</span>
                      <ExternalLink size={11} />
                    </a>
                  {/each}
                </div>
              </div>
            {/if}
          </div>
        </div>
      {/if}
    </div>
  </DesktopWindow>
{/if}

<style>
  .dbw-head-btn {
    display: inline-flex;
    align-items: center;
    gap: 5px;
    height: 24px;
    padding: 0 8px;
    border-radius: 7px;
    border: 1px solid rgba(148, 163, 184, 0.22);
    background: rgba(15, 23, 42, 0.78);
    color: #cbd5e1;
    font-size: 0.71rem;
    font-weight: 600;
    cursor: pointer;
  }
  .dbw-head-btn:hover { border-color: rgba(129, 140, 248, 0.65); color: #fff; }
  .dbw-head-btn.danger:hover { border-color: rgba(244, 63, 94, 0.6); color: #fda4af; }

  .dbw-root {
    height: calc(100% + 28px);
    margin: 0 -22px -28px;
    display: flex;
    flex-direction: column;
    overflow: hidden;
  }
  .dbw-root:fullscreen,
  .dbw-root:-webkit-full-screen,
  .dbw-root.is-fullscreen {
    width: 100vw;
    height: 100vh;
    margin: 0 !important;
    border-radius: 0;
    background: #060a14;
  }
  .dbw-nav-ic.active {
    border-color: rgba(129, 140, 248, 0.65);
    background: rgba(99, 102, 241, 0.25);
    color: #fff;
  }
  .dbw-toolbar {
    flex-shrink: 0;
    display: flex;
    align-items: center;
    gap: 8px;
    padding: 8px 10px;
    background: rgba(8, 13, 26, 0.94);
    border-bottom: 1px solid rgba(148, 163, 184, 0.16);
  }
  .dbw-nav-btns { display: flex; align-items: center; gap: 4px; }
  .dbw-nav-ic {
    width: 28px;
    height: 28px;
    border-radius: 8px;
    border: 1px solid rgba(148, 163, 184, 0.16);
    background: rgba(15, 23, 42, 0.78);
    color: #cbd5e1;
    display: inline-grid;
    place-items: center;
    cursor: pointer;
    text-decoration: none;
  }
  .dbw-nav-ic:hover:not(:disabled) { border-color: rgba(129, 140, 248, 0.55); color: #fff; }
  .dbw-nav-ic:disabled { opacity: 0.35; cursor: default; }

  .dbw-addr-form { flex: 1; min-width: 0; }
  .dbw-addr-input {
    width: 100%;
    height: 30px;
    padding: 0 12px;
    border-radius: 999px;
    border: 1px solid rgba(129, 140, 248, 0.28);
    background: rgba(15, 23, 42, 0.92);
    color: #f8fafc;
    font-size: 0.8rem;
    outline: none;
  }
  .dbw-addr-input:focus { border-color: #818cf8; box-shadow: 0 0 0 2px rgba(99, 102, 241, 0.2); }

  .dbw-strip {
    flex-shrink: 0;
    display: flex;
    align-items: center;
    gap: 7px;
    padding: 6px 12px;
    font-size: 0.76rem;
    font-weight: 600;
  }
  .dbw-strip.err { background: rgba(239, 68, 68, 0.16); color: #fca5a5; }
  .dbw-strip.ok { background: rgba(16, 185, 129, 0.16); color: #6ee7b7; }

  .dbw-stage {
    flex: 1;
    min-height: 0;
    position: relative;
    background: #060a14;
    overflow: hidden;
  }
  .dbw-launching {
    position: absolute;
    inset: 0;
    z-index: 2;
    display: flex;
    flex-direction: column;
    align-items: center;
    justify-content: center;
    gap: 10px;
    color: #cbd5e1;
    font-size: 0.86rem;
    background: rgba(6, 10, 20, 0.9);
  }
  .dbw-canvas {
    width: 100%;
    height: 100%;
    display: block;
    outline: none;
    cursor: default;
    opacity: 0;
    transition: opacity 0.15s ease;
  }
  .dbw-canvas.ready { opacity: 1; }

  .dbw-install-wrap {
    flex: 1;
    display: grid;
    place-items: center;
    padding: 28px;
    overflow-y: auto;
  }
  .dbw-install-card {
    max-width: 540px;
    width: 100%;
    padding: 28px 26px;
    border-radius: 16px;
    background: rgba(15, 23, 42, 0.78);
    border: 1px solid rgba(129, 140, 248, 0.28);
    display: flex;
    flex-direction: column;
    align-items: center;
    text-align: center;
    gap: 14px;
  }
  .dbw-hero-ic {
    width: 56px;
    height: 56px;
    border-radius: 16px;
    background: linear-gradient(145deg, #3b82f6, #4338ca);
    color: #fff;
    display: inline-grid;
    place-items: center;
    box-shadow: 0 12px 28px rgba(59, 130, 246, 0.35);
  }
  .dbw-install-card h3 { margin: 0; font-size: 1.15rem; color: #f8fafc; }
  .dbw-desc { margin: 0; font-size: 0.83rem; color: #94a3b8; line-height: 1.5; }
  .dbw-desc code { color: #cbd5e1; background: rgba(30, 41, 59, 0.85); padding: 1px 6px; border-radius: 5px; }
  .dbw-hint { font-size: 0.74rem; color: #64748b; }
  .dbw-install-acts { display: flex; gap: 10px; flex-wrap: wrap; justify-content: center; }

  .dbw-progress-box {
    width: 100%;
    padding: 12px 14px;
    border-radius: 11px;
    background: rgba(8, 13, 26, 0.85);
    border: 1px solid rgba(129, 140, 248, 0.32);
    display: flex;
    flex-direction: column;
    gap: 8px;
  }
  .dbw-prog-head {
    display: flex;
    align-items: center;
    justify-content: space-between;
    font-size: 0.8rem;
    color: #e2e8f0;
  }
  .dbw-prog-head span { display: inline-flex; align-items: center; gap: 7px; }
  .dbw-prog-bar {
    height: 7px;
    border-radius: 999px;
    background: rgba(148, 163, 184, 0.16);
    overflow: hidden;
  }
  .dbw-prog-bar span {
    display: block;
    height: 100%;
    background: linear-gradient(90deg, #6366f1, #38bdf8);
    transition: width 0.25s ease;
  }
  .dbw-alert {
    width: 100%;
    display: flex;
    align-items: center;
    justify-content: center;
    gap: 7px;
    padding: 9px 12px;
    border-radius: 10px;
    font-size: 0.79rem;
    font-weight: 600;
  }
  .dbw-alert.err { background: rgba(239, 68, 68, 0.16); border: 1px solid rgba(248, 113, 113, 0.34); color: #fca5a5; }
  .dbw-quick { width: 100%; display: flex; flex-direction: column; gap: 8px; padding-top: 6px; border-top: 1px solid rgba(148, 163, 184, 0.14); }
  .dbw-q-lbl { font-size: 0.69rem; font-weight: 700; letter-spacing: 0.08em; color: #94a3b8; }
  .dbw-q-pills { display: flex; flex-wrap: wrap; justify-content: center; gap: 6px; }
  .dbw-q-pill {
    display: inline-flex;
    align-items: center;
    gap: 5px;
    padding: 5px 10px;
    border-radius: 999px;
    background: rgba(15, 23, 42, 0.8);
    border: 1px solid rgba(148, 163, 184, 0.2);
    color: #e2e8f0;
    font-size: 0.74rem;
    font-weight: 600;
    text-decoration: none;
  }
  .dbw-q-pill:hover { border-color: rgba(129, 140, 248, 0.55); color: #fff; }
  :global(.dbw-spin) { animation: dbwSpin 0.9s linear infinite; }
  @keyframes dbwSpin { to { transform: rotate(360deg); } }
</style>
