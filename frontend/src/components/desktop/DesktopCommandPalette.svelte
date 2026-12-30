<script>
  import { tick } from 'svelte';
  import { t } from '../../lib/i18n.svelte.js';
  import { apiUrl } from '../../lib/base.js';
  import { portal } from '../../lib/portal.js';
  import { trapFocus } from '../../lib/a11y.js';
  import { OWNER_ONLY_ROUTES, resolveHash } from '../../lib/stores/router.svelte.js';
  import { session } from '../../lib/stores/workspace.svelte.js';
  import {
    Search, Columns2, Lock, Palette, PanelLeft, ExternalLink, Sparkles, X,
    Home, Play, Compass, Inbox, Radio, Bookmark, Film, Tv,
    Download, Calendar, HardDrive, Cpu, Settings, ShieldCheck, Stethoscope,
    DatabaseBackup, Users, Bell, Scale, Terminal, History, KeyRound, Recycle,
    Monitor, Loader2,
  } from '@lucide/svelte';
  import { SNAP_PRESETS, safeExternalUrl } from './desktopConfig.js';

  let {
    open = false,
    isOwner = true,
    shellMode = undefined,
    apps = [],
    externalApps = [],
    pinnedApps = [],
    onClose = null,
    onNavigate = null,
    onQuickAction = null,
    onApplySnap = null,
    onOpenCustomizer = null,
    onLockScreen = null,
    onSwitchToClassic = null,
    onSwitchToDesktop = null,
  } = $props();

  // Preserve backward compatibility with existing Desktop Mode callers that omit shellMode.
  const effectiveShellMode = $derived(
    shellMode ?? (onApplySnap || onOpenCustomizer || onLockScreen || onSwitchToClassic ? 'desktop' : 'classic')
  );
  const isDesktopMode = $derived(Boolean(isOwner && effectiveShellMode === 'desktop'));

  const NON_OWNER_COMMANDS = [
    { id: 'nav-watch', label: 'Watch', route: 'media-player', icon: Play, keywords: 'player stream video movies shows' },
    { id: 'nav-home', label: 'Home', route: 'home', icon: Home, keywords: 'start overview dashboard' },
    { id: 'nav-discover', label: 'Discover', route: 'requests-discover', icon: Compass, keywords: 'browse trending request search' },
    { id: 'nav-my-requests', label: 'My Requests', route: 'requests-queue', icon: Inbox, keywords: 'requests queue pending status' },
    { id: 'act-shuffle-tv', label: 'Shuffle TV', route: 'media-player?tab=shuffle-tv', quickAction: 'shuffle-tv', icon: Radio, keywords: 'channels guide surf live' },
    { id: 'act-pick-tonight', label: 'Pick Tonight', route: 'media-player?tab=library&pick_tonight=1', quickAction: 'pick-tonight', icon: Sparkles, keywords: 'random tonight recommend movie night' },
    { id: 'act-watchlist', label: 'Watchlist', route: 'requests-discover?tab=watchlist', quickAction: 'watchlist', icon: Bookmark, keywords: 'saved bookmarks later' },
    { id: 'nav-account-2fa', label: 'Account & 2FA', route: 'system-security', icon: Lock, keywords: 'account security password passkey totp pin privacy' },
  ];

  const OWNER_DEFAULT_COMMANDS = [
    { id: 'own-home', label: 'Home', route: 'home', icon: Home, keywords: 'dashboard overview desktop' },
    { id: 'own-watch', label: 'Watch', route: 'media-player', icon: Play, keywords: 'player stream movies shows' },
    { id: 'own-discover', label: 'Discover', route: 'requests-discover', icon: Compass, keywords: 'browse trending search request' },
    { id: 'own-library', label: 'Library', route: 'media-collection', icon: Film, keywords: 'movies collection slots' },
    { id: 'own-tv', label: 'TV Shows', route: 'media-tv', icon: Tv, keywords: 'series seasons episodes' },
    { id: 'own-iptv', label: 'Live TV (IPTV)', route: 'media-iptv', icon: Radio, keywords: 'iptv channels epg guide' },
    { id: 'own-downloads', label: 'Download Queue', route: 'media-queue', icon: Download, keywords: 'downloads usenet torrent active' },
    { id: 'own-requests', label: 'Requests', route: 'requests-queue', icon: Inbox, keywords: 'household requests pending approval' },
    { id: 'own-calendar', label: 'Release Calendar', route: 'media-calendar', icon: Calendar, keywords: 'upcoming episodes premieres' },
    { id: 'act-shuffle-tv', label: 'Shuffle TV', route: 'media-player?tab=shuffle-tv', quickAction: 'shuffle-tv', icon: Radio, keywords: 'channels surf guide' },
    { id: 'act-pick-tonight', label: 'Pick Tonight', route: 'media-player?tab=library&pick_tonight=1', quickAction: 'pick-tonight', icon: Sparkles, keywords: 'tonight recommend random' },
    { id: 'act-watchlist', label: 'Watchlist', route: 'requests-discover?tab=watchlist', quickAction: 'watchlist', icon: Bookmark, keywords: 'saved bookmarks later' },
    { id: 'own-folders', label: 'Root Folders & Paths', route: 'config-folders', icon: HardDrive, keywords: 'drives storage mounts paths' },
    { id: 'own-indexers', label: 'Indexers', route: 'config-indexers', icon: Search, keywords: 'newznab torznab search feeds' },
    { id: 'own-profiles', label: 'Quality Profiles', route: 'config-profiles', icon: Scale, keywords: '4k 1080p remux formats scoring' },
    { id: 'own-convert', label: 'Media Convert', route: 'convert-queue', icon: Cpu, keywords: 'gpu transcode ffmpeg hevc av1' },
    { id: 'own-guard', label: 'Queue Guard', route: 'guard-stalled', icon: ShieldCheck, keywords: 'stalled malware seeding swap' },
    { id: 'own-cleanup', label: 'Storage Cleanup', route: 'guard-storage', icon: Recycle, keywords: 'disk space trash duplicates prune' },
    { id: 'own-doctor', label: 'System Doctor', route: 'system-doctor', icon: Stethoscope, keywords: 'health diagnostics readiness sqlite wal' },
    { id: 'own-backups', label: 'Backup / Restore', route: 'system-backups', icon: DatabaseBackup, keywords: 'backups archive mirror snapshot restore' },
    { id: 'own-users', label: 'Household Users', route: 'requests-users', icon: Users, keywords: 'members kids invites quotas' },
    { id: 'own-notifications', label: 'Notifications & Webhooks', route: 'requests-notifications', icon: Bell, keywords: 'alerts discord email webhook' },
    { id: 'own-security', label: '2FA & Privacy', route: 'system-security', icon: Lock, keywords: 'auth passkey totp login security' },
    { id: 'own-mcp', label: 'AI / MCP & Keys', route: 'system-mcp', icon: KeyRound, keywords: 'api keys tokens mcp' },
    { id: 'own-logs', label: 'Live Logs Console', route: 'system-logs', icon: Terminal, keywords: 'logs console debug errors' },
    { id: 'own-history', label: 'Activity History', route: 'media-history', icon: History, keywords: 'audit imports grabs history' },
    { id: 'own-general', label: 'General Settings', route: 'system-general', icon: Settings, keywords: 'settings workspace hosting proxy' },
  ];

  function baseRouteOf(rawRoute) {
    return String(rawRoute || '').split('?')[0].trim();
  }

  function routeAllowedForCurrentWorkspace(rawRoute, ownerFlag) {
    const base = baseRouteOf(rawRoute);
    if (!base) return false;
    if (!ownerFlag && OWNER_ONLY_ROUTES.has(base)) return false;
    if (!session.profileLoaded) return true;
    const role = ownerFlag ? 'owner' : (session.user?.role || 'member');
    const resolved = resolveHash('#' + rawRoute, {
      role,
      hiddenRoutes: session.hiddenRoutes,
      profileLoaded: true,
      torrentsEnabled: session.profile.torrents_enabled !== false,
    });
    if (!('route' in resolved)) return false;
    return base === 'home' || resolved.route !== 'home';
  }

  let query = $state('');
  let inputEl = $state(null);
  let bodyEl = $state(null);
  let activeIndex = $state(0);

  let catalogItems = $state([]);
  let catalogLoading = $state(false);
  let searchSeq = 0;

  $effect(() => {
    if (open) {
      query = '';
      activeIndex = 0;
      catalogItems = [];
      catalogLoading = false;
      setTimeout(() => inputEl?.focus(), 10);
    }
  });

  const qTrim = $derived(query.trim());
  const qLower = $derived(qTrim.toLowerCase());

  function safePosterUrl(raw) {
    if (typeof raw !== 'string') return '';
    const u = raw.trim();
    if (!u) return '';
    if (u.startsWith('/') && !u.startsWith('//')) return u;
    return safeExternalUrl(u) ? u : '';
  }

  function normalizeCatalogPayload(data) {
    if (!data || typeof data !== 'object') return [];
    const seen = new Set();
    const out = [];

    const pushEntry = (entry) => {
      if (!entry || entry.is_sample) return;
      const mediaType = entry.media_type === 'tv' ? 'tv' : 'movie';
      const titleId = Number(entry.title_id || entry.id) || 0;
      const rawTitle = String(entry.title || entry.name || '').trim();
      if (!rawTitle) return;
      const relPath = String(entry.rel_path || '').trim();
      const rootId = String(entry.root_id || '').trim();
      const dedupeKey = titleId > 0 ? `${mediaType}#${titleId}` : `file#${rootId}:${relPath || rawTitle.toLowerCase()}`;
      if (seen.has(dedupeKey)) return;
      seen.add(dedupeKey);

      let route = 'media-player';
      if (titleId > 0) {
        route = `media-player?title_id=${encodeURIComponent(String(titleId))}&media_type=${encodeURIComponent(mediaType)}`;
      } else if (relPath) {
        const params = new URLSearchParams({ path: relPath });
        if (rootId) params.set('root_id', rootId);
        route = `media-player?${params.toString()}`;
      }

      out.push({
        key: dedupeKey,
        title: rawTitle,
        year: Number(entry.year) > 0 ? Number(entry.year) : 0,
        mediaType,
        posterUrl: safePosterUrl(entry.poster_url || ''),
        route,
      });
    };

    const directList = Array.isArray(data.items)
      ? data.items
      : Array.isArray(data.titles)
        ? data.titles
        : Array.isArray(data.catalog)
          ? data.catalog
          : null;

    if (directList) {
      for (const it of directList) pushEntry(it);
    }
    if (Array.isArray(data.files)) {
      for (const f of data.files) pushEntry(f);
    }
    if (Array.isArray(data.ondemand_catalog)) {
      for (const o of data.ondemand_catalog) pushEntry(o);
    }

    return out.slice(0, 8);
  }

  // Live debounced catalog / library title quick-jump search for 2+ characters.
  $effect(() => {
    if (!open || qTrim.length < 2) {
      searchSeq += 1;
      catalogItems = [];
      catalogLoading = false;
      return;
    }
    const currentQuery = qTrim;
    const mySeq = ++searchSeq;
    const controller = new AbortController();
    catalogLoading = true;

    const timer = setTimeout(async () => {
      try {
        const qs = `limit=12&q=${encodeURIComponent(currentQuery)}`;
        let res = await fetch(apiUrl(`/api/v1/player/library?${qs}`), {
          signal: controller.signal,
          cache: 'no-store',
        });
        if (res.status === 404 && !controller.signal.aborted) {
          res = await fetch(apiUrl(`/api/v1/player/catalog?${qs}`), {
            signal: controller.signal,
            cache: 'no-store',
          });
        }
        if (mySeq !== searchSeq || controller.signal.aborted) return;
        if (res.ok) {
          const d = await res.json().catch(() => null);
          if (mySeq !== searchSeq) return;
          catalogItems = normalizeCatalogPayload(d);
        } else {
          catalogItems = [];
        }
      } catch {
        if (mySeq === searchSeq && !controller.signal.aborted) {
          catalogItems = [];
        }
      } finally {
        if (mySeq === searchSeq) {
          catalogLoading = false;
        }
      }
    }, 180);

    return () => {
      clearTimeout(timer);
      controller.abort();
    };
  });

  const availableCommands = $derived.by(() => {
    if (!isOwner) {
      return NON_OWNER_COMMANDS.filter(
        (cmd) => !OWNER_ONLY_ROUTES.has(baseRouteOf(cmd.route)) && routeAllowedForCurrentWorkspace(cmd.route, false)
      );
    }

    const merged = [];
    const seenRoutes = new Set();

    for (const a of apps || []) {
      if (!a?.route) continue;
      if (!routeAllowedForCurrentWorkspace(a.route, true)) continue;
      seenRoutes.add(a.route);
      merged.push({
        id: `app-${a.route}`,
        label: a.label,
        route: a.route,
        icon: a.icon,
        keywords: a.keywords || '',
      });
    }

    for (const def of OWNER_DEFAULT_COMMANDS) {
      if (seenRoutes.has(def.route)) continue;
      if (!routeAllowedForCurrentWorkspace(def.route, true)) continue;
      seenRoutes.add(def.route);
      merged.push(def);
    }

    return merged;
  });

  const filteredCommands = $derived(
    availableCommands.filter((cmd) => {
      if (!qLower) return true;
      const hay = `${t(cmd.label)} ${cmd.label} ${cmd.route} ${cmd.keywords || ''}`.toLowerCase();
      return hay.includes(qLower);
    })
  );

  const visibleCommands = $derived(
    qLower ? filteredCommands.slice(0, 14) : filteredCommands.slice(0, 10)
  );

  const filteredSnaps = $derived(
    isDesktopMode && onApplySnap
      ? SNAP_PRESETS.filter(
          (s) =>
            !OWNER_ONLY_ROUTES.has(baseRouteOf(s.left)) || isOwner
        ).filter((s) => !qLower || `${t(s.label)} ${t(s.desc)}`.toLowerCase().includes(qLower))
      : []
  );

  const filteredExt = $derived(
    isDesktopMode
      ? [...pinnedApps, ...externalApps]
          .filter((x) => x && safeExternalUrl(x.url) && (!qLower || `${x.label || ''} ${x.url}`.toLowerCase().includes(qLower)))
          .slice(0, 6)
      : []
  );

  const desktopActions = $derived.by(() => {
    const out = [];
    if (isDesktopMode) {
      if (onOpenCustomizer) {
        out.push({ id: 'dt-wallpaper', label: 'Customize Wallpaper & Widgets', icon: Palette, run: () => onOpenCustomizer('wallpaper') });
      }
      if (onLockScreen) {
        out.push({ id: 'dt-lock', label: 'Lock Desktop Screen', icon: Lock, run: () => onLockScreen() });
      }
      if (onSwitchToClassic) {
        out.push({ id: 'dt-classic', label: 'Switch to Classic Interface Mode', icon: PanelLeft, run: () => onSwitchToClassic() });
      }
    } else if (isOwner && onSwitchToDesktop) {
      out.push({ id: 'cl-desktop', label: 'Switch to Desktop Mode', icon: Monitor, run: () => onSwitchToDesktop() });
    }
    if (!qLower) return out;
    return out.filter((a) => `${t(a.label)} ${a.label}`.toLowerCase().includes(qLower));
  });

  function triggerCommand(cmd) {
    if (!cmd) return;
    if (!isOwner && OWNER_ONLY_ROUTES.has(baseRouteOf(cmd.route))) return;
    if (cmd.quickAction && typeof onQuickAction === 'function') {
      onQuickAction(cmd.quickAction, cmd.route);
    } else {
      onNavigate?.(cmd.route);
    }
    onClose?.();
  }

  function triggerCatalogItem(item) {
    if (!item) return;
    onNavigate?.(item.route);
    onClose?.();
  }

  // Unified flat list for ArrowUp / ArrowDown / Enter keyboard navigation.
  const navigableEntries = $derived.by(() => {
    const list = [];
    for (const item of catalogItems) {
      list.push({ key: `cat:${item.key}`, activate: () => triggerCatalogItem(item) });
    }
    for (const cmd of visibleCommands) {
      list.push({ key: `cmd:${cmd.id}`, activate: () => triggerCommand(cmd) });
    }
    for (const sp of filteredSnaps) {
      list.push({ key: `snap:${sp.id}`, activate: () => { onApplySnap?.(sp); onClose?.(); } });
    }
    for (const ext of filteredExt) {
      list.push({
        key: `ext:${ext.id || ext.url}`,
        activate: () => {
          if (safeExternalUrl(ext.url)) window.open(ext.url, '_blank', 'noopener,noreferrer');
          onClose?.();
        },
      });
    }
    for (const act of desktopActions) {
      list.push({ key: `act:${act.id}`, activate: () => { onClose?.(); act.run(); } });
    }
    return list;
  });

  $effect(() => {
    const count = navigableEntries.length;
    if (activeIndex >= count) {
      activeIndex = count > 0 ? 0 : -1;
    } else if (activeIndex < 0 && count > 0) {
      activeIndex = 0;
    }
  });

  function entryIndexOf(key) {
    return navigableEntries.findIndex((e) => e.key === key);
  }

  async function revealActive() {
    await tick();
    bodyEl?.querySelector('.is-active')?.scrollIntoView({ block: 'nearest' });
  }

  function onKey(e) {
    if (!open) return;
    if (e.key === 'Escape') {
      e.preventDefault();
      onClose?.();
    } else if (e.key === 'ArrowDown' && navigableEntries.length > 0) {
      e.preventDefault();
      activeIndex = (activeIndex + 1) % navigableEntries.length;
      revealActive();
    } else if (e.key === 'ArrowUp' && navigableEntries.length > 0) {
      e.preventDefault();
      activeIndex = (activeIndex - 1 + navigableEntries.length) % navigableEntries.length;
      revealActive();
    } else if (e.key === 'Enter' && navigableEntries.length > 0 && document.activeElement === inputEl) {
      e.preventDefault();
      const target = navigableEntries[activeIndex >= 0 ? activeIndex : 0];
      target?.activate();
    }
  }
</script>

<svelte:window onkeydown={onKey} />

{#if open}
  <div class="dcp-portal-root" use:portal>
    <div
      class="dcp-overlay"
      role="dialog"
      aria-modal="true"
      aria-label={t('Quick Launcher')}
      use:trapFocus
    >
      <button type="button" class="dcp-bg" tabindex="-1" aria-label={t('Close')} onclick={() => onClose?.()}></button>
      <div class="dcp-box">
        <div class="dcp-search">
          <Search size={16} />
          <input
            bind:this={inputEl}
            id="vibarr-command-palette-input"
            name="vibarr_command_palette_input"
            type="search"
            bind:value={query}
            oninput={() => { activeIndex = 0; }}
            placeholder={isDesktopMode
              ? t('Search movies, TV shows, apps, split presets, or desktop actions…')
              : t('Search movies, TV shows, or jump to any screen…')}
            aria-label={t('Search titles and commands')}
            autocomplete="off"
          />
          {#if catalogLoading}
            <span class="dcp-spin" aria-label={t('Searching library…')}><Loader2 size={14} /></span>
          {/if}
          <kbd class="dcp-kbd">ESC</kbd>
          <button type="button" class="dcp-x" onclick={() => onClose?.()} aria-label={t('Close')}><X size={14} /></button>
        </div>

        <div class="dcp-body" bind:this={bodyEl}>
          {#if catalogItems.length > 0}
            <p class="dcp-kicker">{t('MOVIES & TV SHOWS')}</p>
            <div class="dcp-list">
              {#each catalogItems as item (item.key)}
                {@const idx = entryIndexOf(`cat:${item.key}`)}
                <button
                  type="button"
                  class="dcp-item dcp-media-item"
                  class:is-active={idx === activeIndex}
                  onmouseenter={() => { if (idx >= 0) activeIndex = idx; }}
                  onclick={() => triggerCatalogItem(item)}
                >
                  {#if item.posterUrl}
                    <img class="dcp-poster" src={item.posterUrl} alt="" loading="lazy" />
                  {:else}
                    <span class="dcp-poster-fallback">
                      {#if item.mediaType === 'tv'}<Tv size={14} />{:else}<Film size={14} />{/if}
                    </span>
                  {/if}
                  <span class="dcp-media-copy">
                    <strong class="dcp-media-title">{item.title}</strong>
                    <span class="dcp-media-meta">
                      {item.mediaType === 'tv' ? t('TV Show') : t('Movie')}{#if item.year > 0} · {item.year}{/if}
                    </span>
                  </span>
                </button>
              {/each}
            </div>
          {/if}

          {#if visibleCommands.length > 0}
            <p class="dcp-kicker">{isDesktopMode ? t('VIBARR APPS & SCREENS') : t('NAVIGATION & QUICK ACTIONS')}</p>
            <div class="dcp-list">
              {#each visibleCommands as cmd (cmd.id)}
                {@const Ic = cmd.icon}
                {@const idx = entryIndexOf(`cmd:${cmd.id}`)}
                <button
                  type="button"
                  class="dcp-item"
                  class:is-active={idx === activeIndex}
                  onmouseenter={() => { if (idx >= 0) activeIndex = idx; }}
                  onclick={() => triggerCommand(cmd)}
                >
                  {#if Ic}<Ic size={15} />{:else}<Sparkles size={15} />{/if}
                  <span class="dcp-item-label">{t(cmd.label)}</span>
                </button>
              {/each}
            </div>
          {/if}

          {#if filteredSnaps.length > 0}
            <p class="dcp-kicker">{t('SPLIT WORKSPACE PRESETS')}</p>
            <div class="dcp-list">
              {#each filteredSnaps as sp (sp.id)}
                {@const idx = entryIndexOf(`snap:${sp.id}`)}
                <button
                  type="button"
                  class="dcp-item"
                  class:is-active={idx === activeIndex}
                  onmouseenter={() => { if (idx >= 0) activeIndex = idx; }}
                  onclick={() => { onApplySnap?.(sp); onClose?.(); }}
                >
                  <Columns2 size={15} />
                  <span><strong>{t(sp.label)}</strong> · {t(sp.desc)}</span>
                </button>
              {/each}
            </div>
          {/if}

          {#if filteredExt.length > 0}
            <p class="dcp-kicker">{t('CONNECTED & PINNED APPS')}</p>
            <div class="dcp-list">
              {#each filteredExt as ext (ext.id || ext.url)}
                {@const idx = entryIndexOf(`ext:${ext.id || ext.url}`)}
                <a
                  class="dcp-item"
                  class:is-active={idx === activeIndex}
                  href={ext.url}
                  target="_blank"
                  rel="noopener noreferrer"
                  onmouseenter={() => { if (idx >= 0) activeIndex = idx; }}
                  onclick={() => onClose?.()}
                >
                  <ExternalLink size={14} />
                  <span>{ext.label}</span>
                </a>
              {/each}
            </div>
          {/if}

          {#if desktopActions.length > 0}
            <p class="dcp-kicker">{isDesktopMode ? t('DESKTOP ACTIONS') : t('INTERFACE')}</p>
            <div class="dcp-list">
              {#each desktopActions as act (act.id)}
                {@const ActIcon = act.icon}
                {@const idx = entryIndexOf(`act:${act.id}`)}
                <button
                  type="button"
                  class="dcp-item"
                  class:is-active={idx === activeIndex}
                  onmouseenter={() => { if (idx >= 0) activeIndex = idx; }}
                  onclick={() => { onClose?.(); act.run(); }}
                >
                  <ActIcon size={15} />
                  <span>{t(act.label)}</span>
                </button>
              {/each}
            </div>
          {/if}

          {#if navigableEntries.length === 0 && !catalogLoading}
            <p class="dcp-empty">{t('No matching titles or screens found.')}</p>
          {/if}
        </div>
      </div>
    </div>
  </div>
{/if}

<style>
  .dcp-overlay {
    position: fixed;
    inset: 0;
    z-index: 220;
    display: flex;
    align-items: flex-start;
    justify-content: center;
    padding-top: 10vh;
  }
  .dcp-bg {
    position: fixed;
    inset: 0;
    border: none;
    background: rgba(3, 7, 18, 0.72);
    backdrop-filter: blur(10px);
    cursor: default;
  }
  .dcp-box {
    position: relative;
    z-index: 2;
    width: min(580px, calc(100vw - 28px));
    max-height: 76vh;
    overflow: hidden;
    display: flex;
    flex-direction: column;
    border-radius: 16px;
    background: rgba(11, 18, 34, 0.97);
    border: 1px solid rgba(129, 140, 248, 0.38);
    box-shadow: 0 28px 80px rgba(0, 0, 0, 0.74);
  }
  .dcp-search {
    display: flex;
    align-items: center;
    gap: 10px;
    padding: 12px 14px;
    border-bottom: 1px solid rgba(148, 163, 184, 0.16);
    color: #94a3b8;
  }
  .dcp-search input {
    flex: 1;
    border: none;
    background: transparent;
    color: #f8fafc;
    font-size: 0.94rem;
    outline: none;
    min-width: 0;
  }
  .dcp-spin {
    display: inline-grid;
    place-items: center;
    color: #818cf8;
    animation: dcp-rot 0.85s linear infinite;
  }
  @keyframes dcp-rot {
    to { transform: rotate(360deg); }
  }
  .dcp-kbd {
    font-family: inherit;
    font-size: 0.65rem;
    font-weight: 700;
    letter-spacing: 0.04em;
    padding: 2px 6px;
    border-radius: 5px;
    background: rgba(148, 163, 184, 0.14);
    border: 1px solid rgba(148, 163, 184, 0.24);
    color: #94a3b8;
  }
  .dcp-x {
    border: none;
    background: transparent;
    color: #94a3b8;
    cursor: pointer;
    display: inline-grid;
    place-items: center;
  }
  .dcp-body {
    padding: 10px 12px 14px;
    overflow-y: auto;
    display: flex;
    flex-direction: column;
    gap: 8px;
  }
  .dcp-kicker {
    margin: 4px 6px 0;
    font-size: 0.66rem;
    font-weight: 800;
    letter-spacing: 0.08em;
    color: #818cf8;
  }
  .dcp-list {
    display: flex;
    flex-direction: column;
    gap: 3px;
  }
  .dcp-item {
    display: flex;
    align-items: center;
    gap: 10px;
    width: 100%;
    padding: 8px 10px;
    border-radius: 9px;
    border: 1px solid transparent;
    background: transparent;
    color: #e2e8f0;
    text-decoration: none;
    font-size: 0.84rem;
    text-align: left;
    cursor: pointer;
  }
  .dcp-item:hover,
  .dcp-item.is-active {
    background: rgba(99, 102, 241, 0.2);
    border-color: rgba(129, 140, 248, 0.36);
    color: #fff;
  }
  .dcp-item-label {
    flex: 1;
    min-width: 0;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .dcp-media-item {
    padding: 6px 10px;
  }
  .dcp-poster {
    width: 28px;
    height: 40px;
    border-radius: 5px;
    object-fit: cover;
    flex-shrink: 0;
    background: rgba(15, 23, 42, 0.8);
  }
  .dcp-poster-fallback {
    width: 28px;
    height: 40px;
    border-radius: 5px;
    display: grid;
    place-items: center;
    flex-shrink: 0;
    background: rgba(99, 102, 241, 0.16);
    border: 1px solid rgba(129, 140, 248, 0.28);
    color: #c7d2fe;
  }
  .dcp-media-copy {
    display: flex;
    flex-direction: column;
    min-width: 0;
    gap: 1px;
  }
  .dcp-media-title {
    font-size: 0.85rem;
    font-weight: 600;
    color: #f8fafc;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .dcp-media-meta {
    font-size: 0.73rem;
    color: #94a3b8;
  }
  .dcp-empty {
    margin: 12px 6px;
    font-size: 0.83rem;
    color: #94a3b8;
    text-align: center;
  }
  @media (pointer: coarse) {
    .dcp-item { min-height: 40px; }
    .dcp-x { min-width: 40px; min-height: 40px; }
  }
</style>
