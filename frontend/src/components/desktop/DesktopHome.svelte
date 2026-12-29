<script>
  import { onMount } from 'svelte';
  import { t, uiLocale } from '../../lib/i18n.svelte.js';
  import {
    Play, Download, HardDrive, StickyNote, Eye, ExternalLink, Palette,
    Compass, Film, Tv, Cpu, Settings, Globe, Lock, EyeOff, LayoutGrid,
    ChevronDown, ChevronRight, Activity, Shield,
  } from '@lucide/svelte';
  import { safeExternalUrl, vpnPillState } from './desktopConfig.js';

  let {
    user = null,
    prefs = {},
    workspaceProfile = {},
    heroFanart = '',
    customWallpaper = '',
    wallpaperCss = '',
    continueWatching = [],
    downloadQueue = [],
    drivesOverview = null,
    systemPulse = null,
    vpnStatus = null,
    pinnedApps = [],
    externalApps = [],
    desktopNotes = '',
    pinnedDisabled = false,
    onNavigate,
    onResumeItem,
    onOpenAppDrawer,
    onOpenBrowser,
    onOpenCustomizer,
    onSaveNotes,
    onToggleZen,
    onLockScreen,
  } = $props();

  let now = $state(new Date());
  let notesDraft = $state('');
  let notesDirty = $state(false);
  let notesStatus = $state('');
  let notesSaving = $state(false);
  let notesSaveSeq = 0;
  let notesTimer = null;
  let collapsed = $state({ watchers: false, downloads: false, drives: false, notes: false });
  let ctxMenu = $state(null);

  onMount(() => {
    const id = setInterval(() => { now = new Date(); }, 15000);
    return () => {
      clearInterval(id);
      if (notesTimer) {
        clearTimeout(notesTimer);
        notesTimer = null;
      }
      if (notesDirty) {
        notesDirty = false;
        onSaveNotes?.(notesDraft);
      }
    };
  });

  $effect(() => {
    if (!notesDirty && !notesSaving) notesDraft = desktopNotes || '';
  });

  const widgets = $derived(prefs?.widgets || {});
  const isZen = $derived(Boolean(prefs?.zen_mode));
  const timeStr = $derived(now.toLocaleTimeString(uiLocale(), { hour: 'numeric', minute: '2-digit' }));
  const dateStr = $derived(now.toLocaleDateString(uiLocale(), { weekday: 'long', month: 'short', day: 'numeric' }));

  const desktopIcons = $derived.by(() => {
    const hasAuto = (workspaceProfile?.media_scope || 'both') !== 'none';
    const list = [];
    if (workspaceProfile?.module_web_player !== false) {
      list.push({ id: 'watch', route: 'media-player', label: 'Watch', icon: Play, tone: 'indigo' });
    }
    if (hasAuto && workspaceProfile?.stack_mode !== 'apps_only') {
      list.push({ id: 'library', route: 'media-collection', label: 'Library', icon: Film, tone: 'violet' });
    }
    if (hasAuto && workspaceProfile?.module_requests !== false) {
      list.push({ id: 'discover', route: 'requests-discover', label: 'Requests', icon: Compass, tone: 'sky' });
    }
    if (hasAuto) {
      list.push({ id: 'downloads', route: 'media-queue', label: 'Downloads', icon: Download, tone: 'cyan' });
    }
    if (workspaceProfile?.module_media_convert) {
      list.push({ id: 'convert', route: 'convert-queue', label: 'Convert', icon: Cpu, tone: 'amber' });
    }
    if (workspaceProfile?.module_iptv) {
      list.push({ id: 'iptv', route: 'media-iptv', label: 'Live TV', icon: Tv, tone: 'emerald' });
    }
    list.push({ id: 'browser', action: 'browser', label: 'Browser', icon: Globe, tone: 'blue' });
    if (workspaceProfile?.stack_mode !== 'apps_only' || !hasAuto) {
      list.push({ id: 'drives', route: 'config-folders', label: 'Drives', icon: HardDrive, tone: 'emerald' });
    }
    list.push({ id: 'settings', action: 'settings', label: 'Settings', icon: Settings, tone: 'slate' });
    return list;
  });

  const quickPinnedIcons = $derived.by(() => {
    if (pinnedDisabled) return [];
    const merged = [...(pinnedApps || []), ...(externalApps || [])];
    return merged.filter((x) => x && safeExternalUrl(x.url)).slice(0, 3);
  });

  const activeWatchers = $derived((systemPulse?.active_watchers || []).slice(0, 3));
  const activeTranscodeCount = $derived((systemPulse?.live_transcodes || []).length);
  const vpnConnected = $derived(vpnPillState(vpnStatus) === 'on');

  function formatSpeed(bps) {
    const n = Number(bps) || 0;
    if (n <= 0) return 'Idle';
    if (n >= 1024 * 1024) return `${(n / (1024 * 1024)).toFixed(1)} MB/s`;
    return `${Math.round(n / 1024)} KB/s`;
  }

  async function flushNotesSave() {
    if (notesSaving) return;
    notesSaving = true;
    try {
      while (true) {
        const sent = notesDraft;
        const seq = ++notesSaveSeq;
        const ok = await onSaveNotes?.(sent);
        if (notesDraft !== sent) {
          // User kept typing while the previous save was in flight; flush the newer draft next.
          continue;
        }
        if (seq === notesSaveSeq) {
          if (ok) {
            notesDirty = false;
            notesStatus = t('Saved');
            setTimeout(() => { if (!notesDirty && !notesSaving && notesDraft === sent) notesStatus = ''; }, 1800);
          } else {
            notesStatus = t('Error');
          }
        }
        break;
      }
    } finally {
      notesSaving = false;
    }
  }

  function handleNotesInput(e) {
    notesDraft = e.currentTarget.value;
    notesDirty = true;
    notesStatus = t('Saving…');
    if (notesTimer) clearTimeout(notesTimer);
    notesTimer = setTimeout(() => {
      notesTimer = null;
      void flushNotesSave();
    }, 650);
  }

  function openDesktopMenu(e) {
    if (e.target.closest('button, a, textarea, input')) return;
    e.preventDefault();
    const x = Math.min(window.innerWidth - 220, Math.max(12, e.clientX));
    const y = Math.min(window.innerHeight - 240, Math.max(46, e.clientY));
    ctxMenu = { x, y };
  }

  function launchDesktopIcon(ic) {
    if (ic.action === 'browser') onOpenBrowser?.();
    else if (ic.action === 'settings') onOpenCustomizer?.('appearance');
    else if (ic.route) onNavigate?.(ic.route);
  }
</script>

<svelte:window
  onclick={() => { if (ctxMenu) ctxMenu = null; }}
  onkeydown={(e) => {
    if (e.key !== 'Escape' || e.defaultPrevented) return;
    if (ctxMenu) {
      ctxMenu = null;
      return;
    }
    if (!isZen) return;
    const tgt = e.target instanceof Element ? e.target : null;
    if (tgt?.closest('.dbw-stage, [role="dialog"], input, textarea, select, [contenteditable=""], [contenteditable="true"]')) {
      return;
    }
    if (typeof document !== 'undefined' && document.querySelector('[role="dialog"]')) {
      return;
    }
    onToggleZen?.();
  }}
/>

<!-- True 100vh Non-Scrolling Desktop OS Canvas (wallpaper is rendered by the shell behind it) -->
<!-- svelte-ignore a11y_no_static_element_interactions -->
<section class="dsk-canvas" aria-label={t('Desktop Home')} oncontextmenu={openDesktopMenu}>
  {#if !isZen}
    <div class="dsk-stage">
      <!-- Left: Classic OS Desktop Icon Grid -->
      {#if widgets.icons !== false}
        <div class="dsk-icons-col" aria-label={t('Desktop shortcuts')}>
          {#each desktopIcons as ic (ic.id)}
            <button type="button" class="dsk-icon" onclick={() => launchDesktopIcon(ic)}>
              <span class="dsk-ic-sq tone-{ic.tone}"><ic.icon size={21} /></span>
              <span class="dsk-ic-lbl">{t(ic.label)}</span>
            </button>
          {/each}
          {#each quickPinnedIcons as pin (pin.id || pin.url)}
            <a class="dsk-icon" href={pin.url} target="_blank" rel="noopener noreferrer">
              <span class="dsk-ic-sq tone-violet">
                <Globe size={20} />
                <em class="dsk-ic-ext"><ExternalLink size={9} /></em>
              </span>
              <span class="dsk-ic-lbl">{pin.label}</span>
            </a>
          {/each}
        </div>
      {:else}
        <div></div>
      {/if}

      <!-- Center: Clean open wallpaper breathing room + compact Continue Watching pill at bottom -->
      <div class="dsk-center-air">
        {#if continueWatching.length > 0 && widgets.continue_watching !== false}
          <div class="dsk-cw-strip">
            <span class="dsk-cw-tag"><Play size={11} /> {t('Resume')}</span>
            {#each continueWatching.slice(0, 3) as item (`${item.root_id || ''}:${item.rel_path || item.id}`)}
              <button type="button" class="dsk-cw-chip" onclick={() => onResumeItem?.(item)}>
                <span class="dsk-cw-title">{item.title || item.name}</span>
                <em class="tnum">{Math.round(item.percent ?? item.progress_pct ?? 0)}%</em>
              </button>
            {/each}
          </div>
        {/if}
      </div>

      <!-- Right: Compact, Non-Scrolling Glass OS Widget Rail -->
      <aside class="dsk-widgets-rail" aria-label={t('Desktop widgets')}>
        <!-- Compact Clock & Live System Pulse Widget -->
        {#if widgets.clock !== false}
          <article class="dsk-w dsk-w-clock">
            <div class="dsk-clock-top">
              <div>
                <div class="dsk-time tnum">{timeStr}</div>
                <div class="dsk-date">{dateStr} · {user?.username || 'admin'}</div>
              </div>
              <button type="button" class="dsk-w-icbtn" title={t('System Settings')} onclick={() => onOpenCustomizer?.('appearance')}>
                <Palette size={13} />
              </button>
            </div>
            <div class="dsk-pulse-pills tnum">
              <span><Activity size={11} /> {systemPulse ? `${Math.round(systemPulse.mem_alloc_mb || 0)} MB` : '—'}</span>
              <span><Download size={11} /> {formatSpeed(systemPulse?.download_bps)}</span>
              {#if activeTranscodeCount > 0}
                <span class="accent"><Cpu size={11} /> {activeTranscodeCount} {t('live')}</span>
              {:else if vpnConnected}
                <span class="ok"><Shield size={11} /> VPN</span>
              {/if}
            </div>
          </article>
        {/if}

        <!-- Compact Who is Watching Widget -->
        {#if widgets.watchers !== false}
          <article class="dsk-w">
            <button type="button" class="dsk-w-head" onclick={() => (collapsed.watchers = !collapsed.watchers)}>
              <span><Eye size={12} /> {t('Who is Watching')}</span>
              <span class="dsk-w-right">
                <em class="dsk-w-cnt tnum">{activeWatchers.length}</em>
                {#if collapsed.watchers}<ChevronRight size={12} />{:else}<ChevronDown size={12} />{/if}
              </span>
            </button>
            {#if !collapsed.watchers}
              {#if activeWatchers.length === 0}
                <p class="dsk-w-empty">{t('Nobody is streaming right now.')}</p>
              {:else}
                <div class="dsk-w-list">
                  {#each activeWatchers as w (w.user_id + '-' + w.updated_at)}
                    <div class="dsk-w-row">
                      <span class="dsk-dot" class:on={w.live_now}></span>
                      <strong class="dsk-trunc">{w.username}</strong>
                      <span class="dsk-w-sub dsk-trunc">{w.title}</span>
                      <em class="tnum">{Math.round(w.progress_pct || 0)}%</em>
                    </div>
                  {/each}
                </div>
              {/if}
            {/if}
          </article>
        {/if}

        <!-- Compact Live Downloads Widget -->
        {#if widgets.downloads !== false}
          <article class="dsk-w">
            <button type="button" class="dsk-w-head" onclick={() => (collapsed.downloads = !collapsed.downloads)}>
              <span><Download size={12} /> {t('Live Downloads')}</span>
              <span class="dsk-w-right">
                <em class="dsk-w-cnt tnum">{downloadQueue.length}</em>
                {#if collapsed.downloads}<ChevronRight size={12} />{:else}<ChevronDown size={12} />{/if}
              </span>
            </button>
            {#if !collapsed.downloads}
              {#if downloadQueue.length === 0}
                <p class="dsk-w-empty">{t('Download queue is idle.')}</p>
              {:else}
                <div class="dsk-w-list">
                  {#each downloadQueue.slice(0, 2) as d (d.id)}
                    <div class="dsk-dl-item">
                      <div class="dsk-w-row">
                        <strong class="dsk-trunc">{d.release_title || d.title || 'Download'}</strong>
                        <em class="tnum">{Math.round(d.progress_pct || 0)}%</em>
                      </div>
                      <div class="dsk-mini-bar"><span style="width: {Math.min(100, Math.max(0, d.progress_pct || 0))}%"></span></div>
                    </div>
                  {/each}
                </div>
              {/if}
            {/if}
          </article>
        {/if}

        <!-- Compact Drives & Runway Widget -->
        {#if widgets.drives !== false}
          <article class="dsk-w">
            <button type="button" class="dsk-w-head" onclick={() => (collapsed.drives = !collapsed.drives)}>
              <span><HardDrive size={12} /> {t('Drives & Runway')}</span>
              <span class="dsk-w-right">
                {#if drivesOverview?.forecast?.est_days_to_full >= 0}
                  <em class="dsk-w-cnt tnum">~{drivesOverview.forecast.est_days_to_full}d</em>
                {/if}
                {#if collapsed.drives}<ChevronRight size={12} />{:else}<ChevronDown size={12} />{/if}
              </span>
            </button>
            {#if !collapsed.drives}
              <div class="dsk-w-list">
                {#each (drivesOverview?.volumes || []).slice(0, 2) as vol (vol.id)}
                  <div class="dsk-dl-item">
                    <div class="dsk-w-row">
                      <span class="dsk-dot" class:on={vol.mounted}></span>
                      <strong class="dsk-trunc">{vol.label}</strong>
                      <em class="tnum">{vol.mounted && vol.total_gb > 0 ? `${vol.free_gb} GB` : (vol.mounted ? t('OK') : t('Off'))}</em>
                    </div>
                    {#if vol.mounted && vol.total_gb > 0}
                      <div class="dsk-mini-bar"><span class:warn={vol.used_pct >= 88} style="width: {Math.min(100, vol.used_pct)}%"></span></div>
                    {/if}
                  </div>
                {:else}
                  <p class="dsk-w-empty">{t('Checking drives…')}</p>
                {/each}
              </div>
            {/if}
          </article>
        {/if}

        <!-- Compact Owner Sticky Note Widget -->
        {#if widgets.notes !== false}
          <article class="dsk-w dsk-w-note">
            <button type="button" class="dsk-w-head" onclick={() => (collapsed.notes = !collapsed.notes)}>
              <span><StickyNote size={12} /> {t('Sticky Note')}</span>
              <span class="dsk-w-right">
                {#if notesStatus}<em class="dsk-note-st">{notesStatus}</em>{/if}
                {#if collapsed.notes}<ChevronRight size={12} />{:else}<ChevronDown size={12} />{/if}
              </span>
            </button>
            {#if !collapsed.notes}
              <textarea
                id="desktop-owner-notes"
                name="desktop_owner_notes"
                class="dsk-note-input"
                rows="3"
                maxlength="4000"
                value={notesDraft}
                oninput={handleNotesInput}
                placeholder={t('Quick private reminders…')}
              ></textarea>
            {/if}
          </article>
        {/if}
      </aside>
    </div>
  {:else}
    <button type="button" class="dsk-zen-pill" onclick={() => onToggleZen?.()}>
      <Eye size={13} />
      <span>{t('Zen Mode — Press Esc or click here to exit')}</span>
    </button>
  {/if}

  <!-- Right-Click Desktop Wallpaper Context Menu -->
  {#if ctxMenu}
    <div class="dsk-ctx" style="left: {ctxMenu.x}px; top: {ctxMenu.y}px;" role="menu">
      <button type="button" role="menuitem" onclick={() => { ctxMenu = null; onOpenAppDrawer?.(); }}>
        <LayoutGrid size={13} /> {t('Open App Launcher')}
      </button>
      <button type="button" role="menuitem" onclick={() => { ctxMenu = null; onOpenBrowser?.(); }}>
        <Globe size={13} /> {t('Open Floating Browser')}
      </button>
      <button type="button" role="menuitem" onclick={() => { ctxMenu = null; onOpenCustomizer?.('appearance'); }}>
        <Palette size={13} /> {t('Change Wallpaper…')}
      </button>
      <button type="button" role="menuitem" onclick={() => { ctxMenu = null; onOpenCustomizer?.('desktop'); }}>
        <Settings size={13} /> {t('System Settings…')}
      </button>
      <div class="dsk-ctx-sep"></div>
      <button type="button" role="menuitem" onclick={() => { ctxMenu = null; onToggleZen?.(); }}>
        {#if isZen}<Eye size={13} /> {t('Show Widgets')}{:else}<EyeOff size={13} /> {t('Zen Mode')}{/if}
      </button>
      <button type="button" role="menuitem" onclick={() => { ctxMenu = null; onLockScreen?.(); }}>
        <Lock size={13} /> {t('Lock Desktop')}
      </button>
    </div>
  {/if}
</section>

<style>
  .dsk-canvas {
    position: relative;
    height: calc(100vh - 38px);
    width: 100%;
    overflow: hidden;
    user-select: none;
  }

  .dsk-stage {
    position: relative;
    z-index: 2;
    height: 100%;
    padding: 16px 20px 88px;
    display: grid;
    grid-template-columns: 196px minmax(0, 1fr) 308px;
    gap: 16px;
    align-items: start;
  }

  /* Left Desktop Icon Grid */
  .dsk-icons-col {
    display: grid;
    grid-template-columns: repeat(2, 86px);
    gap: 10px 8px;
    align-content: start;
  }
  .dsk-icon {
    display: flex;
    flex-direction: column;
    align-items: center;
    gap: 5px;
    padding: 8px 4px;
    border-radius: 12px;
    border: 1px solid transparent;
    background: transparent;
    color: #f1f5f9;
    text-decoration: none;
    cursor: pointer;
    transition: background 0.14s ease, border-color 0.14s ease, transform 0.14s ease;
  }
  .dsk-icon:hover {
    background: rgba(15, 23, 42, 0.56);
    border-color: rgba(129, 140, 248, 0.32);
    transform: translateY(-2px);
  }
  .dsk-ic-sq {
    position: relative;
    width: 46px;
    height: 46px;
    border-radius: 13px;
    display: inline-grid;
    place-items: center;
    color: #fff;
    box-shadow: 0 10px 24px rgba(0, 0, 0, 0.45), inset 0 1px 0 rgba(255, 255, 255, 0.24);
  }
  .dsk-ic-sq.tone-indigo { background: linear-gradient(145deg, #6366f1, #4338ca); }
  .dsk-ic-sq.tone-violet { background: linear-gradient(145deg, #8b5cf6, #6d28d9); }
  .dsk-ic-sq.tone-sky { background: linear-gradient(145deg, #0ea5e9, #0369a1); }
  .dsk-ic-sq.tone-cyan { background: linear-gradient(145deg, #06b6d4, #0e7490); }
  .dsk-ic-sq.tone-emerald { background: linear-gradient(145deg, #10b981, #047857); }
  .dsk-ic-sq.tone-amber { background: linear-gradient(145deg, #f59e0b, #b45309); }
  .dsk-ic-sq.tone-blue { background: linear-gradient(145deg, #3b82f6, #1d4ed8); }
  .dsk-ic-sq.tone-slate { background: linear-gradient(145deg, #475569, #1e293b); }
  .dsk-ic-ext {
    position: absolute;
    right: -3px;
    bottom: -3px;
    width: 16px;
    height: 16px;
    border-radius: 50%;
    background: #0f172a;
    border: 1px solid rgba(148, 163, 184, 0.35);
    color: #7dd3fc;
    display: inline-grid;
    place-items: center;
  }
  .dsk-ic-lbl {
    font-size: 0.71rem;
    font-weight: 600;
    color: #f8fafc;
    text-shadow: 0 1px 4px rgba(0, 0, 0, 0.85);
    max-width: 80px;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  /* Center Open Wallpaper Space + Bottom Resume Pill */
  .dsk-center-air {
    height: 100%;
    display: flex;
    align-items: flex-end;
    justify-content: center;
    padding-bottom: 6px;
  }
  .dsk-cw-strip {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    padding: 5px 8px;
    border-radius: 999px;
    background: rgba(9, 14, 28, 0.76);
    border: 1px solid rgba(129, 140, 248, 0.28);
    backdrop-filter: blur(16px);
    max-width: 100%;
    overflow: hidden;
  }
  .dsk-cw-tag {
    display: inline-flex;
    align-items: center;
    gap: 4px;
    font-size: 0.69rem;
    font-weight: 700;
    color: #a5b4fc;
    padding: 0 4px;
    flex-shrink: 0;
  }
  .dsk-cw-chip {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    padding: 3px 9px;
    border-radius: 999px;
    border: 1px solid rgba(148, 163, 184, 0.18);
    background: rgba(30, 41, 59, 0.65);
    color: #e2e8f0;
    font-size: 0.72rem;
    font-weight: 600;
    cursor: pointer;
    max-width: 180px;
  }
  .dsk-cw-chip:hover { border-color: rgba(129, 140, 248, 0.55); color: #fff; }
  .dsk-cw-title { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
  .dsk-cw-chip em { font-style: normal; font-size: 0.67rem; color: #7dd3fc; }

  /* Right Compact Glass Widgets Rail */
  .dsk-widgets-rail {
    display: flex;
    flex-direction: column;
    gap: 8px;
    max-height: 100%;
    overflow: hidden;
  }
  .dsk-w {
    padding: 9px 11px;
    border-radius: 13px;
    background: rgba(10, 16, 30, 0.76);
    border: 1px solid rgba(129, 140, 248, 0.24);
    backdrop-filter: blur(18px);
    box-shadow: 0 12px 30px rgba(0, 0, 0, 0.36);
    display: flex;
    flex-direction: column;
    gap: 6px;
  }
  .dsk-w-note {
    border-color: rgba(251, 191, 36, 0.28);
    background: rgba(20, 18, 22, 0.76);
  }
  .dsk-clock-top { display: flex; align-items: flex-start; justify-content: space-between; }
  .dsk-time { font-size: 1.55rem; font-weight: 700; line-height: 1.05; color: #f8fafc; letter-spacing: -0.02em; }
  .dsk-date { font-size: 0.71rem; color: #94a3b8; margin-top: 2px; }
  .dsk-w-icbtn {
    width: 26px;
    height: 26px;
    border-radius: 8px;
    border: 1px solid rgba(148, 163, 184, 0.2);
    background: rgba(30, 41, 59, 0.65);
    color: #cbd5e1;
    display: inline-grid;
    place-items: center;
    cursor: pointer;
  }
  .dsk-w-icbtn:hover { border-color: #818cf8; color: #fff; }
  .dsk-pulse-pills { display: flex; align-items: center; gap: 5px; flex-wrap: wrap; }
  .dsk-pulse-pills span {
    display: inline-flex;
    align-items: center;
    gap: 4px;
    padding: 2px 7px;
    border-radius: 999px;
    background: rgba(30, 41, 59, 0.75);
    border: 1px solid rgba(148, 163, 184, 0.16);
    font-size: 0.68rem;
    font-weight: 600;
    color: #cbd5e1;
  }
  .dsk-pulse-pills span.ok { color: #6ee7b7; border-color: rgba(52, 211, 153, 0.32); }
  .dsk-pulse-pills span.accent { color: #a5b4fc; border-color: rgba(129, 140, 248, 0.4); }

  .dsk-w-head {
    display: flex;
    align-items: center;
    justify-content: space-between;
    width: 100%;
    padding: 0;
    border: none;
    background: transparent;
    color: #e2e8f0;
    font-size: 0.73rem;
    font-weight: 700;
    cursor: pointer;
  }
  .dsk-w-head > span:first-child { display: inline-flex; align-items: center; gap: 6px; }
  .dsk-w-right { display: inline-flex; align-items: center; gap: 5px; color: #94a3b8; }
  .dsk-w-cnt { font-style: normal; font-size: 0.67rem; padding: 1px 6px; border-radius: 999px; background: rgba(99, 102, 241, 0.22); color: #c7d2fe; }
  .dsk-w-empty { margin: 0; font-size: 0.71rem; color: #64748b; }
  .dsk-w-list { display: flex; flex-direction: column; gap: 5px; }
  .dsk-w-row { display: flex; align-items: center; gap: 6px; font-size: 0.72rem; color: #e2e8f0; }
  .dsk-w-row em { margin-left: auto; font-style: normal; font-size: 0.68rem; color: #94a3b8; flex-shrink: 0; }
  .dsk-w-sub { color: #94a3b8; font-size: 0.7rem; }
  .dsk-trunc { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; min-width: 0; }
  .dsk-dot { width: 6px; height: 6px; border-radius: 50%; background: #475569; flex-shrink: 0; }
  .dsk-dot.on { background: #34d399; box-shadow: 0 0 8px rgba(52, 211, 153, 0.7); }
  .dsk-dl-item { display: flex; flex-direction: column; gap: 3px; }
  .dsk-mini-bar { height: 4px; border-radius: 999px; background: rgba(148, 163, 184, 0.16); overflow: hidden; }
  .dsk-mini-bar span { display: block; height: 100%; background: linear-gradient(90deg, #6366f1, #38bdf8); }
  .dsk-mini-bar span.warn { background: linear-gradient(90deg, #f59e0b, #ef4444); }
  .dsk-note-st { font-style: normal; font-size: 0.66rem; color: #fcd34d; }
  .dsk-note-input {
    width: 100%;
    resize: none;
    border-radius: 8px;
    border: 1px solid rgba(251, 191, 36, 0.18);
    background: rgba(10, 12, 20, 0.6);
    color: #fef3c7;
    font-size: 0.74rem;
    line-height: 1.4;
    padding: 6px 8px;
    outline: none;
    user-select: text;
  }
  .dsk-note-input::placeholder { color: #78716c; }

  /* Right-Click Wallpaper Context Menu */
  .dsk-ctx {
    position: fixed;
    z-index: 85;
    width: 204px;
    padding: 6px;
    border-radius: 12px;
    background: rgba(10, 16, 30, 0.94);
    border: 1px solid rgba(129, 140, 248, 0.34);
    backdrop-filter: blur(20px);
    box-shadow: 0 22px 54px rgba(0, 0, 0, 0.72);
    display: flex;
    flex-direction: column;
    gap: 2px;
  }
  .dsk-ctx button {
    display: flex;
    align-items: center;
    gap: 8px;
    width: 100%;
    padding: 7px 9px;
    border-radius: 8px;
    border: none;
    background: transparent;
    color: #e2e8f0;
    font-size: 0.76rem;
    font-weight: 600;
    text-align: left;
    cursor: pointer;
  }
  .dsk-ctx button:hover { background: rgba(99, 102, 241, 0.25); color: #fff; }
  .dsk-ctx-sep { height: 1px; background: rgba(148, 163, 184, 0.14); margin: 3px 4px; }

  .dsk-zen-pill {
    position: fixed;
    left: 50%;
    bottom: 92px;
    transform: translateX(-50%);
    z-index: 18;
    display: inline-flex;
    align-items: center;
    gap: 8px;
    padding: 7px 14px;
    border-radius: 999px;
    border: 1px solid rgba(148, 163, 184, 0.24);
    background: rgba(11, 17, 32, 0.72);
    backdrop-filter: blur(14px);
    -webkit-backdrop-filter: blur(14px);
    color: rgba(226, 232, 240, 0.88);
    font-size: 0.78rem;
    font-weight: 500;
    letter-spacing: 0.01em;
    cursor: pointer;
    opacity: 0.65;
    box-shadow: 0 10px 28px rgba(2, 6, 23, 0.45);
    transition: opacity 0.2s ease, border-color 0.2s ease, background 0.2s ease;
  }
  .dsk-zen-pill:hover,
  .dsk-zen-pill:focus-visible {
    opacity: 1;
    border-color: rgba(129, 140, 248, 0.55);
    background: rgba(15, 23, 42, 0.92);
    color: #f8fafc;
    outline: none;
  }
</style>
