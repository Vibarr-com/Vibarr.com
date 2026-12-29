<script>
  import { t, tf } from '../../lib/i18n.svelte.js';
  import {
    LayoutGrid, Compass, Film, Play, Tv, Download, Cpu, HardDrive, Settings,
    Globe, Server, MessageSquare, Cloud, Shield, Home, Code, Music, FolderOpen,
    Columns2, ExternalLink, Plus,
  } from '@lucide/svelte';
  import { isSafeHttpUrl } from './desktopConfig.js';

  let {
    route = 'home',
    splitRoute = '',
    workspaceProfile = {},
    activeDownloadCount = 0,
    pendingRequests = 0,
    autoHide = false,
    browserOpen = false,
    appDrawerOpen = false,
    externalApps = [],
    downloadClients = [],
    pinnedApps = [],
    pinnedAppsDisabled = false,
    shortcutRoutes = [],
    onNavigate,
    onOpenSplit,
    onOpenAppDrawer,
    onOpenBrowser,
    onOpenSettings,
    onOpenCustomizer,
  } = $props();

  let ctxMenu = $state(null); // { x, y, app }

  const ICON_MAP = {
    globe: Globe, server: Server, film: Film, tv: Tv, chat: MessageSquare,
    cloud: Cloud, shield: Shield, home: Home, harddrive: HardDrive,
    code: Code, music: Music, download: Download, folder: FolderOpen,
  };

  const dockApps = $derived.by(() => {
    const hasAuto = (workspaceProfile?.media_scope || 'both') !== 'none';
    const list = [
      { id: 'home', route: 'home', label: 'Desktop Home', icon: Home, tone: 'indigo', hint: 'Return to Desktop Wallpaper & Widgets' },
      { id: 'apps', action: 'drawer', label: 'Apps', icon: LayoutGrid, tone: 'violet', hint: 'Open Vibarr App Launcher Drawer' },
    ];
    if (hasAuto && workspaceProfile?.module_requests !== false) {
      list.push({
        id: 'discover', route: 'requests-discover', label: 'Requests', icon: Compass, tone: 'cyan',
        badge: workspaceProfile?.requests_for_members ? pendingRequests : 0,
        hint: 'Discover & Request Media',
      });
    }
    if (hasAuto && workspaceProfile?.stack_mode !== 'apps_only') {
      list.push({ id: 'library', route: 'media-collection', label: 'Library', icon: Film, tone: 'violet', hint: 'Movies & TV Collections' });
    }
    if (workspaceProfile?.module_web_player !== false) {
      list.push({ id: 'watch', route: 'media-player', label: 'Watch', icon: Play, tone: 'indigo', hint: 'Built-In Cinema Player' });
    }
    if (workspaceProfile?.module_iptv) {
      list.push({ id: 'iptv', route: 'media-iptv', label: 'Live TV', icon: Tv, tone: 'emerald', hint: 'Live TV & EPG Guide' });
    }
    if (hasAuto) {
      list.push({
        id: 'downloads', route: 'media-queue', label: 'Downloads', icon: Download, tone: 'sky',
        badge: activeDownloadCount,
        hint: activeDownloadCount > 0 ? tf('{n} active in queue', { n: activeDownloadCount }) : 'Download Manager',
      });
    }
    if (workspaceProfile?.module_media_convert) {
      list.push({ id: 'convert', route: 'convert-queue', label: 'Convert', icon: Cpu, tone: 'amber', hint: 'GPU Media Convert' });
    }
    if (workspaceProfile?.stack_mode !== 'apps_only' || !hasAuto) {
      list.push({ id: 'drives', route: 'config-folders', label: 'Drives', icon: HardDrive, tone: 'emerald', hint: 'Library Roots & Drives' });
    }
    list.push({ id: 'browser', action: 'browser', label: 'Browser', icon: Globe, tone: 'sky', hint: 'Floating Desktop Browser Window' });
    list.push({ id: 'settings', action: 'settings', route: 'system-general', label: 'Settings', icon: Settings, tone: 'slate', hint: 'Vibarr System Settings Center' });
    return list;
  });

  // Auto-surfaced configured 3rd-party apps & external downloaders (strictly http/https, zero secrets).
  const autoExternalShortcuts = $derived.by(() => {
    const out = [];
    const seen = new Set();
    for (const a of externalApps || []) {
      const u = (a.base_url || a.url || '').trim();
      if (!isSafeHttpUrl(u) || seen.has(u)) continue;
      seen.add(u);
      out.push({ id: `ext-app-${a.id || u}`, label: a.label || a.name || a.app_type || t('App'), url: u, icon: 'server' });
    }
    for (const c of downloadClients || []) {
      const kind = (c.kind || c.client_type || '').toLowerCase();
      if (kind === 'builtin_usenet' || kind === 'vibarr_usenet' || kind === 'vibarr_torrent') continue;
      const u = (c.base_url || c.url || '').trim();
      if (!isSafeHttpUrl(u) || seen.has(u)) continue;
      seen.add(u);
      out.push({ id: `ext-dl-${c.id || u}`, label: c.name || c.kind || c.client_type || t('Downloader'), url: u, icon: 'download' });
    }
    return out.slice(0, 6);
  });

  const safePinned = $derived(
    pinnedAppsDisabled ? [] : (pinnedApps || []).filter((p) => p && isSafeHttpUrl(p.url))
  );

  function isAppActive(app) {
    if (app.action === 'drawer') return appDrawerOpen;
    if (app.action === 'browser') return browserOpen;
    if (app.route && app.route === route) return true;
    if (app.id === 'discover' && route.startsWith('requests-')) return true;
    if (app.id === 'downloads' && (route === 'media-blocklist' || route === 'media-logs' || route === 'media-history')) return true;
    if (app.id === 'library' && (route === 'media-tv' || route === 'media-import')) return true;
    if (app.id === 'settings' && (route.startsWith('system-') || route.startsWith('config-') || route.startsWith('guard-')) && route !== 'config-folders') return true;
    return false;
  }

  function handleDockClick(e, app) {
    if (app.action === 'drawer') {
      onOpenAppDrawer?.();
      return;
    }
    if (app.action === 'browser') {
      onOpenBrowser?.();
      return;
    }
    if (app.action === 'settings') {
      onOpenSettings?.('appearance');
      return;
    }
    if (e.shiftKey && app.route && app.route !== 'home') {
      onOpenSplit?.(app.route);
    } else if (app.route) {
      onNavigate?.(app.route);
    }
  }

  function shortcutHintFor(app) {
    if (!app?.route || app.action) return '';
    const idx = shortcutRoutes.indexOf(app.route);
    return idx >= 0 && idx < 6 ? ` (Alt+${idx + 1})` : '';
  }

  function openContext(e, app) {
    e.preventDefault();
    const x = Math.min(window.innerWidth - 210, Math.max(12, e.clientX));
    const y = Math.max(54, e.clientY - 120);
    ctxMenu = { x, y, app };
  }
</script>

<svelte:window onclick={() => { if (ctxMenu) ctxMenu = null; }} onkeydown={(e) => { if (e.key === 'Escape' && ctxMenu) { e.preventDefault(); ctxMenu = null; } }} />

<div class="dk-zone" class:autohide={autoHide}>
  <nav class="dk-dock" aria-label={t('Desktop Dock')}>
    {#each dockApps as app (app.id)}
      {@const active = isAppActive(app)}
      {@const inSplit = splitRoute === app.route}
      {@const keyHint = shortcutHintFor(app)}
      <button
        type="button"
        class="dk-item tone-{app.tone}"
        class:active
        class:split={inSplit}
        title={`${t(app.label)} — ${t(app.hint)}${keyHint}`}
        aria-label={t(app.label)}
        onclick={(e) => handleDockClick(e, app)}
        oncontextmenu={(e) => { if (app.route) openContext(e, app); }}
      >
        <span class="dk-ic"><app.icon size={20} /></span>
        <span class="dk-tip">{t(app.label)}</span>
        {#if app.badge > 0}<em class="dk-badge tnum">{app.badge > 99 ? '99+' : app.badge}</em>{/if}
        {#if active || inSplit}<span class="dk-dot" class:split={inSplit && !active}></span>{/if}
      </button>
    {/each}

    {#if autoExternalShortcuts.length > 0 || safePinned.length > 0 || !pinnedAppsDisabled}
      <span class="dk-sep" aria-hidden="true"></span>
    {/if}

    {#each autoExternalShortcuts as ext (ext.id)}
      {@const Icon = ICON_MAP[ext.icon] || Server}
      <a
        href={ext.url}
        target="_blank"
        rel="noopener noreferrer"
        class="dk-item tone-cyan"
        title={`${ext.label} (${ext.url})`}
        aria-label={ext.label}
      >
        <span class="dk-ic"><Icon size={18} /></span>
        <span class="dk-tip">{ext.label} ↗</span>
      </a>
    {/each}

    {#each safePinned as pin (pin.id)}
      {@const Icon = ICON_MAP[pin.icon] || Globe}
      <a
        href={pin.url}
        target="_blank"
        rel="noopener noreferrer"
        class="dk-item tone-violet"
        title={`${pin.label} (${pin.url})`}
        aria-label={pin.label}
      >
        <span class="dk-ic"><Icon size={18} /></span>
        <span class="dk-tip">{pin.label} ↗</span>
      </a>
    {/each}

    {#if !pinnedAppsDisabled}
      <button
        type="button"
        class="dk-item dk-add tone-slate"
        title={t('Pin Web App to Dock')}
        aria-label={t('Pin Web App to Dock')}
        onclick={() => onOpenCustomizer?.('pinned')}
      >
        <span class="dk-ic"><Plus size={18} /></span>
        <span class="dk-tip">{t('Pin App')}</span>
      </button>
    {/if}
  </nav>
</div>

{#if ctxMenu}
  <div class="dk-ctx" style="left:{ctxMenu.x}px; top:{ctxMenu.y}px" role="menu">
    <div class="dk-ctx-head">{t(ctxMenu.app.label)}</div>
    <button type="button" class="dk-ctx-row" onclick={() => { onNavigate?.(ctxMenu.app.route); ctxMenu = null; }}>
      <ExternalLink size={13} /> {t('Open Full View')}
    </button>
    {#if ctxMenu.app.route !== 'home'}
      <button type="button" class="dk-ctx-row" onclick={() => { onOpenSplit?.(ctxMenu.app.route); ctxMenu = null; }}>
        <Columns2 size={13} /> {t('Open in Right Split Pane')}
      </button>
    {/if}
    {#if ctxMenu.app.id === 'downloads'}
      <button type="button" class="dk-ctx-row" onclick={() => { onNavigate?.('media-history'); ctxMenu = null; }}>
        <Download size={13} /> {t('Open Activity History')}
      </button>
    {:else if ctxMenu.app.id === 'drives'}
      <button type="button" class="dk-ctx-row" onclick={() => { onNavigate?.('config-folders'); ctxMenu = null; }}>
        <Plus size={13} /> {t('Manage Library Drives')}
      </button>
    {/if}
  </div>
{/if}

<style>
  .dk-zone {
    position: fixed;
    left: 0;
    right: 0;
    bottom: 0;
    z-index: 50;
    display: flex;
    justify-content: center;
    padding: 0 16px 10px;
    pointer-events: none;
  }
  .dk-zone.autohide {
    padding-top: 22px;
  }
  .dk-zone.autohide .dk-dock {
    transform: translateY(calc(100% + 14px));
    opacity: 0.15;
    transition: transform 0.22s ease, opacity 0.22s ease;
  }
  .dk-zone.autohide:hover .dk-dock,
  .dk-zone.autohide:focus-within .dk-dock {
    transform: translateY(0);
    opacity: 1;
  }
  .dk-zone.autohide {
    pointer-events: auto;
    height: 18px;
    align-items: flex-end;
  }
  .dk-dock {
    pointer-events: auto;
    display: inline-flex;
    align-items: center;
    gap: 8px;
    padding: 7px 12px;
    border-radius: 18px;
    background: rgba(10, 16, 32, 0.86);
    backdrop-filter: blur(22px) saturate(1.3);
    -webkit-backdrop-filter: blur(22px) saturate(1.3);
    border: 1px solid rgba(129, 140, 248, 0.28);
    box-shadow: 0 14px 40px rgba(0, 0, 0, 0.55), inset 0 1px 0 rgba(255, 255, 255, 0.08);
    max-width: calc(100vw - 24px);
    overflow: visible;
  }
  @media (max-width: 1180px) {
    .dk-dock { gap: 5px; padding: 6px 9px; }
    .dk-item { width: 38px; height: 38px; border-radius: 11px; }
  }
  @media (max-width: 1020px) {
    .dk-dock { gap: 4px; padding: 5px 8px; }
    .dk-item { width: 34px; height: 34px; border-radius: 10px; }
  }

  .dk-item {
    position: relative;
    width: 44px;
    height: 44px;
    border-radius: 13px;
    border: 1px solid rgba(148, 163, 184, 0.16);
    background: rgba(15, 23, 42, 0.85);
    color: #cbd5e1;
    display: inline-grid;
    place-items: center;
    cursor: pointer;
    text-decoration: none;
    flex-shrink: 0;
    transition: transform 0.16s cubic-bezier(0.2, 0.8, 0.2, 1), border-color 0.15s ease, box-shadow 0.15s ease, background 0.15s ease;
  }
  .dk-item:hover {
    transform: translateY(-5px) scale(1.07);
    border-color: rgba(129, 140, 248, 0.65);
    color: #fff;
    box-shadow: 0 10px 22px rgba(99, 102, 241, 0.34);
  }
  .dk-item.active {
    background: linear-gradient(135deg, rgba(99, 102, 241, 0.36), rgba(56, 189, 248, 0.24));
    border-color: rgba(129, 140, 248, 0.72);
    color: #fff;
    box-shadow: 0 6px 18px rgba(99, 102, 241, 0.35);
  }
  .dk-item.tone-emerald:hover, .dk-item.tone-emerald.active { border-color: rgba(52, 211, 153, 0.65); color: #d1fae5; }
  .dk-item.tone-cyan:hover, .dk-item.tone-cyan.active { border-color: rgba(56, 189, 248, 0.65); color: #e0f2fe; }
  .dk-item.tone-amber:hover, .dk-item.tone-amber.active { border-color: rgba(251, 191, 36, 0.65); color: #fef3c7; }
  .dk-add { border-style: dashed; background: rgba(15, 23, 42, 0.5); color: #94a3b8; }

  .dk-ic { display: inline-grid; place-items: center; }
  .dk-tip {
    position: absolute;
    bottom: calc(100% + 10px);
    left: 50%;
    transform: translateX(-50%) translateY(4px);
    padding: 4px 9px;
    border-radius: 7px;
    background: rgba(8, 13, 26, 0.96);
    border: 1px solid rgba(129, 140, 248, 0.35);
    color: #f8fafc;
    font-size: 0.72rem;
    font-weight: 600;
    white-space: nowrap;
    opacity: 0;
    pointer-events: none;
    transition: opacity 0.14s ease, transform 0.14s ease;
    box-shadow: 0 8px 20px rgba(0, 0, 0, 0.5);
  }
  .dk-item:hover .dk-tip { opacity: 1; transform: translateX(-50%) translateY(0); }
  .dk-badge {
    position: absolute;
    top: -4px;
    right: -4px;
    min-width: 18px;
    height: 18px;
    padding: 0 5px;
    border-radius: 999px;
    background: linear-gradient(135deg, #6366f1, #3b82f6);
    border: 1.5px solid #0b1220;
    color: #fff;
    font-size: 0.64rem;
    font-style: normal;
    font-weight: 800;
    display: grid;
    place-items: center;
  }
  .dk-dot {
    position: absolute;
    bottom: -5px;
    left: 50%;
    transform: translateX(-50%);
    width: 14px;
    height: 3px;
    border-radius: 999px;
    background: #818cf8;
    box-shadow: 0 0 8px rgba(129, 140, 248, 0.85);
  }
  .dk-dot.split { background: #38bdf8; }
  .dk-sep {
    width: 1px;
    height: 28px;
    background: rgba(148, 163, 184, 0.22);
    margin: 0 2px;
    flex-shrink: 0;
  }

  .dk-ctx {
    position: fixed;
    z-index: 80;
    width: 204px;
    padding: 6px;
    border-radius: 12px;
    background: rgba(11, 18, 34, 0.96);
    backdrop-filter: blur(20px);
    border: 1px solid rgba(129, 140, 248, 0.35);
    box-shadow: 0 14px 36px rgba(0, 0, 0, 0.62);
    display: flex;
    flex-direction: column;
    gap: 2px;
  }
  .dk-ctx-head {
    padding: 5px 8px 6px;
    font-size: 0.72rem;
    font-weight: 800;
    color: #a5b4fc;
    border-bottom: 1px solid rgba(148, 163, 184, 0.12);
    margin-bottom: 3px;
  }
  .dk-ctx-row {
    display: flex;
    align-items: center;
    gap: 8px;
    width: 100%;
    padding: 7px 9px;
    border: none;
    border-radius: 8px;
    background: transparent;
    color: #e2e8f0;
    font-size: 0.78rem;
    font-weight: 600;
    cursor: pointer;
    text-align: left;
  }
  .dk-ctx-row:hover { background: rgba(99, 102, 241, 0.2); color: #fff; }
</style>
