<script>
  import { t } from '../../lib/i18n.svelte.js';
  import {
    Search, Compass, Film, Play, Tv, Download, Cpu, HardDrive, Settings,
    Globe, Calendar, Activity, Shield, FolderOpen, Database, Server,
    MessageSquare, Cloud, Home, Code, Music, ExternalLink, Sparkles, X,
  } from '@lucide/svelte';
  import { isSafeHttpUrl } from './desktopConfig.js';

  let {
    open = false,
    workspaceProfile = {},
    externalApps = [],
    pinnedApps = [],
    pinnedDisabled = false,
    onClose,
    onNavigate,
    onOpenBrowser,
    onOpenSettings,
  } = $props();

  let query = $state('');
  let category = $state('all');
  let inputEl = $state(null);

  $effect(() => {
    if (open) {
      query = '';
      category = 'all';
      setTimeout(() => inputEl?.focus(), 20);
    }
  });

  const CATEGORIES = [
    { id: 'all', label: 'All Apps' },
    { id: 'media', label: 'Watch & Media' },
    { id: 'downloads', label: 'Downloads' },
    { id: 'tools', label: 'Automation & Storage' },
    { id: 'system', label: 'System' },
    { id: 'pinned', label: 'Pinned & External' },
  ];

  const ICON_MAP = {
    globe: Globe, server: Server, film: Film, tv: Tv, chat: MessageSquare,
    cloud: Cloud, shield: Shield, home: Home, harddrive: HardDrive,
    code: Code, music: Music, download: Download, folder: FolderOpen,
  };

  const builtinApps = $derived.by(() => {
    const hasAuto = (workspaceProfile?.media_scope || 'both') !== 'none';
    const list = [];
    if (workspaceProfile?.module_web_player !== false) {
      list.push({ id: 'watch', route: 'media-player', label: 'Watch', cat: 'media', tone: 'indigo', icon: Play, featured: true });
    }
    if (hasAuto && workspaceProfile?.stack_mode !== 'apps_only') {
      list.push({ id: 'library', route: 'media-collection', label: 'Library', cat: 'media', tone: 'violet', icon: Film, featured: true });
      list.push({ id: 'calendar', route: 'media-calendar', label: 'Calendar', cat: 'media', tone: 'cyan', icon: Calendar });
    }
    if (hasAuto && workspaceProfile?.module_requests !== false) {
      list.push({ id: 'discover', route: 'requests-discover', label: 'Requests', cat: 'media', tone: 'sky', icon: Compass, featured: true });
    }
    if (workspaceProfile?.module_iptv) {
      list.push({ id: 'iptv', route: 'media-iptv', label: 'Live TV', cat: 'media', tone: 'emerald', icon: Tv });
    }
    if (hasAuto) {
      list.push({ id: 'downloads', route: 'media-queue', label: 'Downloads', cat: 'downloads', tone: 'sky', icon: Download, featured: true });
    }
    if (workspaceProfile?.module_media_convert) {
      list.push({ id: 'convert', route: 'convert-queue', label: 'Media Convert', cat: 'tools', tone: 'amber', icon: Cpu, featured: true });
    }
    if (workspaceProfile?.stack_mode !== 'apps_only' || !hasAuto) {
      list.push({ id: 'drives', route: 'config-folders', label: 'Drives & Roots', cat: 'tools', tone: 'emerald', icon: HardDrive });
    }
    if (hasAuto && workspaceProfile?.stack_mode !== 'apps_only') {
      list.push({ id: 'import', route: 'media-import', label: 'Manual Import', cat: 'downloads', tone: 'teal', icon: FolderOpen });
    }
    list.push({ id: 'browser', action: 'browser', label: 'Browser', cat: 'tools', tone: 'blue', icon: Globe, featured: true });
    list.push({ id: 'sys-settings', action: 'settings', label: 'System Settings', cat: 'system', tone: 'slate', icon: Settings, featured: true });
    list.push({ id: 'general', route: 'system-general', label: 'General & Safety', cat: 'system', tone: 'indigo', icon: Sparkles });
    list.push({ id: 'security', route: 'system-security', label: 'Security & Auth', cat: 'system', tone: 'rose', icon: Shield });
    list.push({ id: 'logs', route: 'system-logs', label: 'Live Logs', cat: 'system', tone: 'cyan', icon: Activity });
    list.push({ id: 'backups', route: 'system-backups', label: 'Backups', cat: 'system', tone: 'violet', icon: Database });
    return list;
  });

  const externalItems = $derived.by(() => {
    const out = [];
    for (const ext of externalApps || []) {
      if (!isSafeHttpUrl(ext.url)) continue;
      out.push({
        id: `ext-${ext.id || ext.url}`,
        label: ext.label || t('External App'),
        url: ext.url,
        cat: 'pinned',
        tone: 'cyan',
        icon: ICON_MAP[ext.icon] || Server,
        external: true,
      });
    }
    if (!pinnedDisabled) {
      for (const p of pinnedApps || []) {
        if (!isSafeHttpUrl(p.url)) continue;
        out.push({
          id: `pin-${p.id || p.url}`,
          label: p.label || t('Web App'),
          url: p.url,
          cat: 'pinned',
          tone: 'violet',
          icon: ICON_MAP[p.icon] || Globe,
          external: true,
        });
      }
    }
    return out;
  });

  const allItems = $derived([...builtinApps, ...externalItems]);
  const featuredItems = $derived(builtinApps.filter((a) => a.featured).slice(0, 7));

  const filteredItems = $derived.by(() => {
    const q = query.trim().toLowerCase();
    return allItems.filter((it) => {
      if (category !== 'all' && it.cat !== category) return false;
      if (!q) return true;
      return (it.label || '').toLowerCase().includes(q) || t(it.label).toLowerCase().includes(q);
    });
  });

  function launch(item) {
    onClose?.();
    if (item.action === 'browser') {
      onOpenBrowser?.();
    } else if (item.action === 'settings') {
      onOpenSettings?.('appearance');
    } else if (item.route) {
      onNavigate?.(item.route);
    }
  }
</script>

<svelte:window onkeydown={(e) => {
  if (!open || e.key !== 'Escape' || e.defaultPrevented) return;
  e.preventDefault();
  onClose?.();
}} />

{#if open}
  <!-- svelte-ignore a11y_no_static_element_interactions -->
  <div
    class="dad-backdrop"
    role="presentation"
    onclick={(e) => { if (e.target === e.currentTarget) onClose?.(); }}
  >
    <div class="dad-stack" role="dialog" aria-modal="true" aria-label={t('App Launcher')}>
      <!-- Top Floating Pill Search Bar (macOS-inspired) -->
      <div class="dad-search-pill">
        <Search size={18} class="dad-search-ic" />
        <input
          bind:this={inputEl}
          id="desktop-app-drawer-search"
          name="desktop_app_drawer_search"
          type="search"
          bind:value={query}
          placeholder={t('Search apps, tools, or settings…')}
          autocomplete="off"
        />
        <button type="button" class="dad-close-btn" aria-label={t('Close')} onclick={() => onClose?.()}>
          <X size={15} />
        </button>
      </div>

      <!-- Main Rounded Glass Launcher Card -->
      <div class="dad-card">
        <div class="dad-cats" role="tablist" aria-label={t('App categories')}>
          {#each CATEGORIES as c (c.id)}
            <button
              type="button"
              role="tab"
              aria-selected={category === c.id}
              class="dad-cat-pill"
              class:active={category === c.id}
              onclick={() => (category = c.id)}
            >
              {t(c.label)}
            </button>
          {/each}
        </div>

        {#if !query.trim() && category === 'all' && featuredItems.length > 0}
          <div class="dad-grid dad-featured">
            {#each featuredItems as item (item.id)}
              <button type="button" class="dad-tile" onclick={() => launch(item)}>
                <span class="dad-squircle tone-{item.tone}"><item.icon size={25} /></span>
                <span class="dad-name">{t(item.label)}</span>
              </button>
            {/each}
          </div>
          <div class="dad-divider"></div>
        {/if}

        <div class="dad-grid dad-scroll-grid">
          {#each filteredItems as item (item.id)}
            {#if item.external}
              <a
                class="dad-tile"
                href={item.url}
                target="_blank"
                rel="noopener noreferrer"
                onclick={() => onClose?.()}
              >
                <span class="dad-squircle tone-{item.tone}">
                  <item.icon size={24} />
                  <em class="dad-ext-dot"><ExternalLink size={10} /></em>
                </span>
                <span class="dad-name">{item.label}</span>
              </a>
            {:else}
              <button type="button" class="dad-tile" onclick={() => launch(item)}>
                <span class="dad-squircle tone-{item.tone}"><item.icon size={25} /></span>
                <span class="dad-name">{t(item.label)}</span>
              </button>
            {/if}
          {:else}
            <p class="dad-empty">{t('No matching apps found.')}</p>
          {/each}
        </div>
      </div>
    </div>
  </div>
{/if}

<style>
  .dad-backdrop {
    position: fixed;
    inset: 0;
    z-index: 90;
    background: rgba(4, 7, 16, 0.56);
    backdrop-filter: blur(18px);
    display: flex;
    align-items: flex-start;
    justify-content: center;
    padding: 58px 24px 96px;
  }
  .dad-stack {
    width: min(820px, calc(100vw - 40px));
    display: flex;
    flex-direction: column;
    align-items: center;
    gap: 14px;
  }
  .dad-search-pill {
    width: min(520px, 100%);
    height: 48px;
    padding: 0 14px 0 18px;
    border-radius: 999px;
    background: rgba(11, 17, 32, 0.92);
    border: 1px solid rgba(129, 140, 248, 0.36);
    box-shadow: 0 18px 46px rgba(0, 0, 0, 0.65);
    display: flex;
    align-items: center;
    gap: 11px;
    color: #94a3b8;
  }
  .dad-search-pill input {
    flex: 1;
    background: transparent;
    border: none;
    outline: none;
    color: #f8fafc;
    font-size: 0.96rem;
    font-weight: 500;
  }
  .dad-search-pill input::placeholder { color: #64748b; }
  .dad-close-btn {
    width: 28px;
    height: 28px;
    border-radius: 50%;
    border: 1px solid rgba(148, 163, 184, 0.2);
    background: rgba(30, 41, 59, 0.7);
    color: #cbd5e1;
    display: inline-grid;
    place-items: center;
    cursor: pointer;
  }
  .dad-close-btn:hover { background: rgba(99, 102, 241, 0.3); color: #fff; }

  .dad-card {
    width: 100%;
    max-height: calc(100vh - 220px);
    padding: 16px 20px 20px;
    border-radius: 26px;
    background: rgba(10, 16, 30, 0.9);
    border: 1px solid rgba(129, 140, 248, 0.32);
    box-shadow: 0 32px 90px rgba(0, 0, 0, 0.78), inset 0 1px 0 rgba(255, 255, 255, 0.08);
    display: flex;
    flex-direction: column;
    gap: 14px;
    overflow: hidden;
  }
  .dad-cats {
    display: flex;
    align-items: center;
    gap: 7px;
    overflow-x: auto;
    padding-bottom: 2px;
  }
  .dad-cat-pill {
    flex-shrink: 0;
    padding: 6px 13px;
    border-radius: 999px;
    border: 1px solid rgba(148, 163, 184, 0.16);
    background: rgba(30, 41, 59, 0.58);
    color: #cbd5e1;
    font-size: 0.76rem;
    font-weight: 600;
    cursor: pointer;
    transition: background 0.15s ease, color 0.15s ease, border-color 0.15s ease;
  }
  .dad-cat-pill:hover { background: rgba(51, 65, 85, 0.75); color: #fff; }
  .dad-cat-pill.active {
    background: rgba(99, 102, 241, 0.32);
    border-color: rgba(129, 140, 248, 0.65);
    color: #fff;
  }
  .dad-grid {
    display: grid;
    grid-template-columns: repeat(7, minmax(0, 1fr));
    gap: 12px 8px;
  }
  .dad-scroll-grid {
    overflow-y: auto;
    padding: 4px 2px;
  }
  .dad-divider {
    height: 1px;
    background: rgba(148, 163, 184, 0.16);
  }
  .dad-tile {
    display: flex;
    flex-direction: column;
    align-items: center;
    gap: 7px;
    padding: 8px 4px;
    border-radius: 14px;
    border: 1px solid transparent;
    background: transparent;
    color: #e2e8f0;
    text-decoration: none;
    cursor: pointer;
    transition: transform 0.14s ease, background 0.14s ease, border-color 0.14s ease;
  }
  .dad-tile:hover {
    background: rgba(99, 102, 241, 0.14);
    border-color: rgba(129, 140, 248, 0.28);
    transform: translateY(-2px);
  }
  .dad-squircle {
    position: relative;
    width: 54px;
    height: 54px;
    border-radius: 15px;
    display: inline-grid;
    place-items: center;
    color: #fff;
    box-shadow: 0 10px 24px rgba(0, 0, 0, 0.42), inset 0 1px 0 rgba(255, 255, 255, 0.24);
  }
  .dad-squircle.tone-indigo { background: linear-gradient(145deg, #6366f1, #4338ca); }
  .dad-squircle.tone-violet { background: linear-gradient(145deg, #8b5cf6, #6d28d9); }
  .dad-squircle.tone-sky { background: linear-gradient(145deg, #0ea5e9, #0369a1); }
  .dad-squircle.tone-cyan { background: linear-gradient(145deg, #06b6d4, #0e7490); }
  .dad-squircle.tone-emerald { background: linear-gradient(145deg, #10b981, #047857); }
  .dad-squircle.tone-teal { background: linear-gradient(145deg, #14b8a6, #0f766e); }
  .dad-squircle.tone-amber { background: linear-gradient(145deg, #f59e0b, #b45309); }
  .dad-squircle.tone-blue { background: linear-gradient(145deg, #3b82f6, #1d4ed8); }
  .dad-squircle.tone-rose { background: linear-gradient(145deg, #f43f5e, #be123c); }
  .dad-squircle.tone-slate { background: linear-gradient(145deg, #475569, #1e293b); }
  .dad-ext-dot {
    position: absolute;
    right: -3px;
    bottom: -3px;
    width: 18px;
    height: 18px;
    border-radius: 50%;
    background: #0f172a;
    border: 1px solid rgba(148, 163, 184, 0.4);
    color: #7dd3fc;
    display: inline-grid;
    place-items: center;
  }
  .dad-name {
    font-size: 0.72rem;
    font-weight: 600;
    color: #e2e8f0;
    text-align: center;
    max-width: 96px;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .dad-empty {
    grid-column: 1 / -1;
    text-align: center;
    color: #94a3b8;
    font-size: 0.85rem;
    padding: 24px 0;
    margin: 0;
  }
  @media (max-width: 900px) {
    .dad-grid { grid-template-columns: repeat(5, minmax(0, 1fr)); }
  }
</style>
