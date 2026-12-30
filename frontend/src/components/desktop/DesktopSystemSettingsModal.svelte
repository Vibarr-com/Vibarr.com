<script>
  import { onDestroy, untrack } from 'svelte';
  import { t } from '../../lib/i18n.svelte.js';
  import { resolveHash } from '../../lib/stores/router.svelte.js';
  import { session } from '../../lib/stores/workspace.svelte.js';
  import {
    X, Search, Palette, LayoutGrid, Globe, HardDrive, Cpu, Shield, Sliders,
    Upload, Trash2, Plus, Lock, PanelLeft, Check, Sparkles, ExternalLink,
    AlertTriangle, CheckCircle2, Cloud, Server, Users, Bell, Database, KeyRound,
  } from '@lucide/svelte';
  import {
    WALLPAPER_GRADIENTS,
    SOLID_SWATCHES,
    PINNED_APP_PRESETS,
    saveCustomWallpaperFile,
    clearCustomWallpaper,
    isSafeHttpUrl,
  } from './desktopConfig.js';
  import LiveTranscodeSettings from '../watch/LiveTranscodeSettings.svelte';

  let {
    open = false,
    initialTab = 'appearance',
    prefs = {},
    pinnedApps = [],
    customWallpaper = '',
    featureLocks = {},
    drivesOverview = null,
    lockAvailable = true,
    authMode = 'login',
    onClose,
    onSavePrefs,
    onSavePinnedApps,
    onCustomWallpaperChange,
    onLockNow,
    onSwitchToClassic,
    onNavigate,
    onOpenBrowser,
    onNotice = () => {},
  } = $props();

  let activeCat = $state('appearance');
  let searchQ = $state('');
  let paneEl = $state(null);

  // Wallpaper & Desktop state
  let draft = $state({});
  let uploadError = $state('');
  let savingPrefs = $state(false);

  // Pinned apps state
  let pinLabel = $state('');
  let pinUrl = $state('');
  let pinIcon = $state('globe');
  let pinError = $state('');

  // Browser engine state
  let browserLoading = $state(false);
  let browserClearing = $state(false);
  let browserRuntime = $state({ state: 'idle', percent: 0, detail: '', source: 'none', supported: true });
  const browserInstalling = $derived(['downloading', 'extracting'].includes(browserRuntime.state));
  let browserBuiltinReady = $state(false);
  let browserDataDir = $state('/config/browser');
  let browserProfileBytes = $state(0);
  let browserInstalled = $state(false);
  let browserNotice = $state('');
  let browserErr = $state('');

  // Switch-to-classic browser cleanup confirmation
  let confirmSwitchClassic = $state(false);
  let removeBrowserOnSwitch = $state(false);

  const CATEGORIES = [
    { id: 'appearance', label: 'Appearance & Wallpaper', icon: Palette, tone: 'indigo', keywords: 'wallpaper theme color blur dim gradient custom image' },
    { id: 'desktop', label: 'Desktop & Dock', icon: LayoutGrid, tone: 'sky', keywords: 'widgets dock auto hide zen mode floating window' },
    { id: 'browser', label: 'Browser & Pinned Apps', icon: Globe, tone: 'blue', keywords: 'firefox chromium browser history cache pinned apps shortcuts' },
    { id: 'drives', label: 'Drives & Cloud Storage', icon: HardDrive, tone: 'emerald', keywords: 'drives storage forecast fuse cloud s3 r2 folders' },
    { id: 'transcode', label: 'Live Transcoding & GPUs', icon: Cpu, tone: 'amber', keywords: 'gpu nvenc qsv vaapi transcode safari iphone load balance cpu' },
    { id: 'security', label: 'Lock Screen & Security', icon: Shield, tone: 'rose', keywords: 'lock timeout password classic mode disable env docker' },
    { id: 'system', label: 'All Vibarr Settings', icon: Sliders, tone: 'slate', keywords: 'general accounts indexers downloaders notifications backups security' },
  ];

  const ALL_SETTINGS_LINKS = [
    { route: 'system-general', label: 'General & Automation', desc: 'Workspace mode, hosting mode, timezone, storage brakes', icon: Sparkles },
    { route: 'config-folders', label: 'Root Folders & Paths', desc: 'Media library paths and multi-root storage setup', icon: HardDrive },
    { route: 'config-indexers', label: 'Indexers & Search', desc: 'Usenet & torrent indexers, test health, priorities', icon: Search },
    { route: 'config-clients', label: 'Downloaders', desc: 'Built-in Usenet downloader, external clients, VPN routing', icon: Server },
    { route: 'requests-users', label: 'Users, Invites & Quotas', desc: 'Household members, Child-Safe accounts, guest expiry', icon: Users },
    { route: 'requests-notifications', label: 'Notifications & Alerts', desc: 'Discord, email, Telegram, webhooks', icon: Bell },
    { route: 'system-security', label: 'Security, 2FA & MCP', desc: 'Authentication mode, API keys, MCP server permissions', icon: KeyRound },
    { route: 'system-backups', label: 'Backups & Restore', desc: 'Scheduled database backups and 1-click restore', icon: Database },
  ];
  // Pages switched off for this workspace open the home page instead, so their cards are left out.
  const settingsLinks = $derived.by(() => {
    const ctx = { role: session.user?.role, hiddenRoutes: session.hiddenRoutes, profileLoaded: session.profileLoaded };
    return ALL_SETTINGS_LINKS.filter((item) => resolveHash('#' + item.route, ctx).route !== 'home');
  });

  const WIDGET_LIST = [
    { key: 'clock', label: 'Clock & System Pulse', desc: 'Live clock, RAM usage, speed, VPN & active transcodes' },
    { key: 'watchers', label: 'Who is Watching Now', desc: 'Live household & family playback sessions' },
    { key: 'downloads', label: 'Live Downloads', desc: 'Active grabs, progress bars, and quick jump' },
    { key: 'drives', label: 'Drives & 30-Day Runway', desc: 'Mounted storage bars and days-to-full forecast' },
    { key: 'notes', label: 'Owner Sticky Notes', desc: 'Compact private desktop scratchpad' },
    { key: 'icons', label: 'Desktop App Icons', desc: 'Classic left-side shortcut icons on the wallpaper' },
  ];

  const filteredCats = $derived.by(() => {
    const q = searchQ.trim().toLowerCase();
    if (!q) return CATEGORIES;
    return CATEGORIES.filter((c) =>
      c.label.toLowerCase().includes(q) ||
      t(c.label).toLowerCase().includes(q) ||
      c.keywords.includes(q)
    );
  });

  function mapInitialTab(tab) {
    if (tab === 'wallpaper' || tab === 'appearance') return 'appearance';
    if (tab === 'widgets' || tab === 'desktop') return 'desktop';
    if (tab === 'pinned' || tab === 'browser') return 'browser';
    if (tab === 'drives') return 'drives';
    if (tab === 'transcode') return 'transcode';
    if (tab === 'security') return 'security';
    if (tab === 'system') return 'system';
    return 'appearance';
  }

  let wasOpen = false;
  $effect(() => {
    const isOpen = open;
    if (isOpen && !wasOpen) {
      wasOpen = true;
      untrack(() => {
        activeCat = mapInitialTab(initialTab);
        searchQ = '';
        uploadError = '';
        pinError = '';
        confirmSwitchClassic = false;
        removeBrowserOnSwitch = false;
        const cloned = JSON.parse(JSON.stringify(prefs || {}));
        if (!cloned.widgets) cloned.widgets = {};
        draft = cloned;
        savedDraft = cloned;
        loadBrowserConfig();
      });
    } else if (!isOpen && wasOpen) {
      wasOpen = false;
      untrack(saveDragged);
    }
  });

  // Always scroll right settings pane to top when switching categories.
  $effect(() => {
    const _c = activeCat;
    if (paneEl) paneEl.scrollTop = 0;
  });

  let savingPins = $state(false);
  let savedDraft = {};
  let queuedDraft = null;
  let dragTimer = null;

  // One save at a time, newest last, so an older position can never overwrite a newer one.
  async function persistDraft(next) {
    clearTimeout(dragTimer);
    dragTimer = null;
    draft = next;
    queuedDraft = next;
    if (savingPrefs) return;
    savingPrefs = true;
    while (queuedDraft) {
      const sending = queuedDraft;
      queuedDraft = null;
      let ok = false;
      try {
        ok = (await onSavePrefs?.(sending)) !== false;
      } catch {}
      if (ok) savedDraft = sending;
      else if (!queuedDraft && !dragTimer) draft = savedDraft;
    }
    savingPrefs = false;
  }

  // Sliders and the colour picker fire on every step of a drag: show each one, save when it settles.
  function dragDraft(next) {
    draft = next;
    clearTimeout(dragTimer);
    dragTimer = setTimeout(saveDragged, 250);
  }

  function saveDragged() {
    if (dragTimer) persistDraft(draft);
  }
  onDestroy(saveDragged);

  function updateField(key, val) {
    const next = { ...draft, [key]: val };
    persistDraft(next);
  }

  function toggleWidget(key, val) {
    const next = { ...draft, widgets: { ...(draft.widgets || {}), [key]: val } };
    persistDraft(next);
  }

  async function handleWallpaperFile(e) {
    uploadError = '';
    const file = e.currentTarget.files?.[0];
    if (!file) return;
    const res = await saveCustomWallpaperFile(file);
    if (!res.ok) {
      uploadError = t(res.error);
      return;
    }
    onCustomWallpaperChange?.(res.dataUrl);
    updateField('wallpaper_mode', 'custom');
  }

  function removeCustomWallpaper() {
    clearCustomWallpaper();
    onCustomWallpaperChange?.('');
    if (draft.wallpaper_mode === 'custom') updateField('wallpaper_mode', 'gradient');
  }

  async function addPinnedApp(e) {
    e.preventDefault();
    if (savingPins) return;
    pinError = '';
    const label = pinLabel.trim();
    const url = pinUrl.trim();
    if (!label) { pinError = t('Enter a short app name.'); return; }
    if (!isSafeHttpUrl(url)) { pinError = t('Enter a valid http:// or https:// URL without embedded credentials.'); return; }
    if ((pinnedApps || []).length >= 16) { pinError = t('Maximum 16 pinned web apps reached.'); return; }
    savingPins = true;
    try {
      const next = [...(pinnedApps || []), { id: 'pin-' + Date.now().toString(36), label: label.slice(0, 40), url, icon: pinIcon }];
      const ok = await onSavePinnedApps?.(next);
      if (ok !== false) {
        pinLabel = '';
        pinUrl = '';
      } else {
        pinError = t('Could not save pinned app.');
      }
    } catch {
      pinError = t('Network error saving pinned app.');
    } finally {
      savingPins = false;
    }
  }

  async function addPresetPin(p) {
    if (savingPins) return;
    if ((pinnedApps || []).some((x) => x.url === p.url)) return;
    savingPins = true;
    try {
      const next = [...(pinnedApps || []), { id: 'pin-' + Date.now().toString(36) + Math.random().toString(36).slice(2, 5), ...p }];
      await onSavePinnedApps?.(next);
    } finally {
      savingPins = false;
    }
  }

  async function removePinnedApp(id) {
    if (savingPins) return;
    savingPins = true;
    try {
      const next = (pinnedApps || []).filter((x) => x.id !== id);
      await onSavePinnedApps?.(next);
    } finally {
      savingPins = false;
    }
  }

  async function loadBrowserConfig(quiet = false) {
    if (!quiet) {
      browserLoading = true;
      browserErr = '';
    }
    try {
      const res = await fetch('/api/v1/desktop/browser');
      if (!res.ok) {
        if (quiet) return;
        const d = await res.json().catch(() => ({}));
        browserErr = d.detail || t('Could not load built-in browser status.');
        return;
      }
      const d = await res.json();
      browserRuntime = d.runtime || { state: 'idle', percent: 0, detail: '', source: 'none', supported: true };
      browserBuiltinReady = Boolean(d.builtin_ready);
      browserDataDir = d.data_dir || '/config/browser';
      browserProfileBytes = Number(d.profile_bytes || 0);
      browserInstalled = Boolean(d.installed);
    } catch {
      if (!quiet) browserErr = t('Network error loading built-in browser status.');
    } finally {
      if (!quiet) browserLoading = false;
    }
  }

  let installPollBusy = false;

  async function pollInstall() {
    if (installPollBusy) return;
    installPollBusy = true;
    try {
      await loadBrowserConfig(true);
    } finally {
      installPollBusy = false;
    }
    if (browserInstalling) return;
    browserNotice = browserBuiltinReady ? t('Built-in Chromium installed and ready.') : '';
    if (browserRuntime.state === 'error') {
      browserErr = browserRuntime.detail || t('Could not start built-in browser installation.');
    }
  }

  $effect(() => {
    if (!open || !browserInstalling) return;
    const timer = setInterval(pollInstall, 1000);
    return () => clearInterval(timer);
  });

  async function installBrowserFromSettings() {
    browserErr = '';
    browserNotice = '';
    try {
      const res = await fetch('/api/v1/desktop/browser/install', { method: 'POST' });
      const d = await res.json().catch(() => ({}));
      if (!res.ok) {
        browserErr = d.detail || t('Could not start built-in browser installation.');
        return;
      }
      browserRuntime = d.runtime || browserRuntime;
      browserBuiltinReady = Boolean(d.builtin_ready);
      browserInstalled = Boolean(d.installed);
      browserNotice = browserBuiltinReady ? t('Built-in Chromium installed and ready.') : t('Installing Built-In Chromium…');
      onNotice?.(browserNotice);
    } catch {
      browserErr = t('Network error starting built-in browser installation.');
    }
  }

  async function uninstallBrowserFromSettings() {
    browserErr = '';
    browserNotice = '';
    try {
      const res = await fetch('/api/v1/desktop/browser/uninstall', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ remove_profile: false }),
      });
      if (res.ok) {
        await loadBrowserConfig();
        browserNotice = t('Built-in browser runtime removed.');
        onNotice?.(browserNotice);
      } else {
        const d = await res.json().catch(() => ({}));
        browserErr = d.detail || t('Could not uninstall built-in browser runtime.');
      }
    } catch {
      browserErr = t('Network error uninstalling built-in browser runtime.');
    }
  }

  async function clearBrowserData(mode = 'history') {
    if (browserClearing) return false;
    browserClearing = true;
    browserErr = '';
    browserNotice = '';
    try {
      const res = await fetch('/api/v1/desktop/browser/clear-history', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ mode }),
      });
      const d = await res.json().catch(() => ({}));
      if (res.ok) {
        browserProfileBytes = Number(d.profile_bytes || 0);
        browserInstalled = Boolean(d.installed);
        if (mode === 'all') {
          browserBuiltinReady = false;
        }
        browserNotice = mode === 'all'
          ? t('Browser profile folder and configuration removed.')
          : t('Browsing history & cache cleared (setup preserved).');
        onNotice?.(browserNotice);
        window.dispatchEvent(new CustomEvent('vibarr:browser-cleared'));
        return true;
      }
      browserErr = d.detail || t('Could not clear browser data.');
      return false;
    } catch {
      browserErr = t('Network error clearing browser data.');
      return false;
    } finally {
      browserClearing = false;
    }
  }

  // Browser data is removed only once Classic is saved: the switch can still be cancelled or fail.
  let clearAfterSwitch = false;

  function executeSwitchClassic() {
    browserErr = '';
    const wantsClear = browserInstalled && removeBrowserOnSwitch;
    if (wantsClear && browserInstalling) {
      browserErr = t('Wait for the built-in browser install to finish before clearing browser data.');
      return;
    }
    clearAfterSwitch = wantsClear;
    confirmSwitchClassic = false;
    onClose?.();
    onSwitchToClassic?.();
  }

  // Doing anything outside the pinned-apps question means the switch was dropped.
  function forgetClearAfterSwitch(e) {
    if (!clearAfterSwitch || e.key === 'Tab' || e.key === 'Shift') return;
    if (!e.target?.closest?.('.dt-switch-card')) clearAfterSwitch = false;
  }

  // A saved switch to Classic takes this window off the page.
  async function finishSwitchClear() {
    // While a component is being removed, state still reads as it was before the change.
    await Promise.resolve();
    if (!clearAfterSwitch || session.profile.ui_shell_mode !== 'classic') return;
    clearAfterSwitch = false;
    const notify = onNotice;
    if (!(await clearBrowserData('all'))) notify?.(browserErr);
  }
  onDestroy(finishSwitchClear);

  function formatBytes(b) {
    if (!b || b <= 0) return '0 KB';
    if (b >= 1024 * 1024) return `${(b / (1024 * 1024)).toFixed(1)} MB`;
    return `${Math.max(1, Math.round(b / 1024))} KB`;
  }
</script>

<svelte:window
  onclickcapture={forgetClearAfterSwitch}
  onkeydowncapture={forgetClearAfterSwitch}
  onkeydown={(e) => {
    if (!open || e.key !== 'Escape' || e.defaultPrevented) return;
    e.preventDefault();
    onClose?.();
  }}
/>

{#if open}
  <!-- svelte-ignore a11y_no_static_element_interactions -->
  <div class="dss-backdrop" role="presentation" onclick={(e) => { if (e.target === e.currentTarget) onClose?.(); }}>
    <div class="dss-window" role="dialog" aria-modal="true" aria-label={t('System Settings')}>
      <!-- Window Titlebar matching Vibarr OS Window style -->
      <header class="dss-titlebar">
        <div class="dss-dots">
          <button type="button" class="dss-dot close" aria-label={t('Close')} onclick={() => onClose?.()}><X size={8} strokeWidth={3} /></button>
          <span class="dss-dot sky" aria-hidden="true"></span>
          <span class="dss-dot emerald" aria-hidden="true"></span>
        </div>
        <span class="dss-win-title">{t('Vibarr System Settings')}</span>
        <span class="dss-save-ind">{savingPrefs ? t('Saving…') : t('Live Preview')}</span>
      </header>

      <div class="dss-shell">
        <!-- Left macOS-Style Category Sidebar -->
        <aside class="dss-sidebar">
          <div class="dss-search-box">
            <Search size={13} />
            <input
              id="dss-sidebar-search"
              name="dss_sidebar_search"
              type="search"
              bind:value={searchQ}
              placeholder={t('Search settings…')}
              autocomplete="off"
            />
          </div>

          <nav class="dss-nav" aria-label={t('Settings categories')}>
            {#each filteredCats as cat (cat.id)}
              <button
                type="button"
                class="dss-cat"
                class:active={activeCat === cat.id}
                onclick={() => (activeCat = cat.id)}
              >
                <span class="dss-cat-ic tone-{cat.tone}"><cat.icon size={14} /></span>
                <span>{t(cat.label)}</span>
              </button>
            {/each}
          </nav>
        </aside>

        <!-- Right Preference Content Pane -->
        <div class="dss-pane" bind:this={paneEl}>
          {#if activeCat === 'appearance'}
            <h2 class="dss-pane-title">{t('Appearance & Wallpaper')}</h2>
            <p class="dss-pane-sub">{t('Personalize your Desktop Mode wallpaper, glass blur, and dim level with live preview behind this window.')}</p>

            <div class="dss-group">
              <div class="dss-row">
                <div>
                  <strong>{t('Wallpaper Source')}</strong>
                  <p>{t('Choose a Vibarr obsidian gradient, dynamic library fanart, a solid color, or your own image.')}</p>
                </div>
                <div class="dss-seg">
                  {#each [
                    { id: 'gradient', label: 'Gradient' },
                    { id: 'fanart', label: 'Fanart' },
                    { id: 'solid', label: 'Solid' },
                    { id: 'custom', label: 'Custom' },
                  ] as m (m.id)}
                    <button
                      type="button"
                      class:active={draft.wallpaper_mode === m.id}
                      onclick={() => updateField('wallpaper_mode', m.id)}
                    >{t(m.label)}</button>
                  {/each}
                </div>
              </div>
            </div>

            {#if draft.wallpaper_mode === 'gradient' || !draft.wallpaper_mode}
              <div class="dss-group">
                <span class="dss-grp-lbl">{t('Vibarr Gradient Presets')}</span>
                <div class="dss-wall-grid">
                  {#each WALLPAPER_GRADIENTS as g (g.id)}
                    <button
                      type="button"
                      class="dss-wall-tile"
                      class:active={draft.wallpaper_preset === g.id}
                      style="background: {g.css};"
                      onclick={() => persistDraft({ ...draft, wallpaper_mode: 'gradient', wallpaper_preset: g.id })}
                    >
                      <span>{t(g.label)}</span>
                      {#if draft.wallpaper_preset === g.id}<em><Check size={12} /></em>{/if}
                    </button>
                  {/each}
                </div>
              </div>
            {:else if draft.wallpaper_mode === 'solid'}
              <div class="dss-group">
                <span class="dss-grp-lbl">{t('Solid Colors')}</span>
                <div class="dss-swatch-row">
                  {#each SOLID_SWATCHES as sw (sw.color)}
                    <button
                      type="button"
                      class="dss-swatch"
                      class:active={draft.wallpaper_color === sw.color}
                      style="background: {sw.color};"
                      title={sw.label}
                      onclick={() => persistDraft({ ...draft, wallpaper_mode: 'solid', wallpaper_color: sw.color })}
                    >
                      {#if draft.wallpaper_color === sw.color}<Check size={13} />{/if}
                    </button>
                  {/each}
                  <label class="dss-color-pick" for="dss-custom-color">
                    <span>{t('Custom Hex')}</span>
                    <input
                      id="dss-custom-color"
                      name="dss_custom_color"
                      type="color"
                      value={draft.wallpaper_color || '#0b1220'}
                      oninput={(e) => dragDraft({ ...draft, wallpaper_mode: 'solid', wallpaper_color: e.currentTarget.value })}
                    />
                  </label>
                </div>
              </div>
            {:else if draft.wallpaper_mode === 'custom'}
              <div class="dss-group">
                <div class="dss-row">
                  <div>
                    <strong>{t('Upload Custom Wallpaper')}</strong>
                    <p>{t('PNG, JPEG, or WebP up to 2.5 MB (SVG blocked for security). Stored locally in this browser.')}</p>
                  </div>
                  <div class="dss-btn-row">
                    <label class="v-btn sm-p dss-upload-btn" for="dss-wall-upload">
                      <Upload size={13} /> {t('Choose Image')}
                      <input id="dss-wall-upload" name="dss_wall_upload" type="file" accept="image/png,image/jpeg,image/webp" onchange={handleWallpaperFile} hidden />
                    </label>
                    {#if customWallpaper}
                      <button type="button" class="v-btn-ghost sm-p" onclick={removeCustomWallpaper}><Trash2 size={13} /> {t('Remove')}</button>
                    {/if}
                  </div>
                </div>
                {#if uploadError}<p class="dss-err">{uploadError}</p>{/if}
              </div>
            {/if}

            <div class="dss-group">
              <label class="dss-slider-row" for="dss-blur">
                <div><strong>{t('Wallpaper Blur')}</strong><span class="tnum">{draft.wallpaper_blur ?? 10}px</span></div>
                <input
                  id="dss-blur"
                  name="dss_blur"
                  type="range"
                  min="0"
                  max="24"
                  value={draft.wallpaper_blur ?? 10}
                  oninput={(e) => dragDraft({ ...draft, wallpaper_blur: Number(e.currentTarget.value) })}
                />
              </label>
              <div class="dss-sep"></div>
              <label class="dss-slider-row" for="dss-dim">
                <div><strong>{t('Wallpaper Dim Overlay')}</strong><span class="tnum">{draft.wallpaper_dim ?? 58}%</span></div>
                <input
                  id="dss-dim"
                  name="dss_dim"
                  type="range"
                  min="20"
                  max="90"
                  value={draft.wallpaper_dim ?? 58}
                  oninput={(e) => dragDraft({ ...draft, wallpaper_dim: Number(e.currentTarget.value) })}
                />
              </label>
            </div>

          {:else if activeCat === 'desktop'}
            <h2 class="dss-pane-title">{t('Desktop & Dock')}</h2>
            <p class="dss-pane-sub">{t('Control floating windows, Dock behavior, and which compact glass widgets appear on your non-scrolling desktop.')}</p>

            <div class="dss-group">
              <div class="dss-row">
                <div>
                  <strong>{t('Open Apps in Floating Draggable Windows')}</strong>
                  <p>{t('Launch Vibarr apps inside movable, resizable OS windows over your wallpaper (you can always maximize any window with one click).')}</p>
                </div>
                <label class="v-switch">
                  <input
                    id="dss-floating-default"
                    name="dss_floating_default"
                    type="checkbox"
                    checked={draft.floating_windows === true}
                    onchange={(e) => updateField('floating_windows', e.currentTarget.checked)}
                  />
                  <span class="v-switch-track"></span>
                </label>
              </div>
              <div class="dss-sep"></div>
              <div class="dss-row">
                <div>
                  <strong>{t('Auto-Hide Floating Dock')}</strong>
                  <p>{t('Tucks the bottom Dock away until you hover near the bottom edge of the screen.')}</p>
                </div>
                <label class="v-switch">
                  <input
                    id="dss-autohide-dock"
                    name="dss_autohide_dock"
                    type="checkbox"
                    checked={draft.auto_hide_dock === true}
                    onchange={(e) => updateField('auto_hide_dock', e.currentTarget.checked)}
                  />
                  <span class="v-switch-track"></span>
                </label>
              </div>
              <div class="dss-sep"></div>
              <div class="dss-row">
                <div>
                  <strong>{t('Zen Mode (Hide All Desktop Widgets)')}</strong>
                  <p>{t('Show only your clean wallpaper, Top Bar, and Dock on Desktop Home.')}</p>
                </div>
                <label class="v-switch">
                  <input
                    id="dss-zen-mode"
                    name="dss_zen_mode"
                    type="checkbox"
                    checked={draft.zen_mode === true}
                    onchange={(e) => updateField('zen_mode', e.currentTarget.checked)}
                  />
                  <span class="v-switch-track"></span>
                </label>
              </div>
            </div>

            <div class="dss-group">
              <span class="dss-grp-lbl">{t('Compact Desktop Widgets')}</span>
              {#each WIDGET_LIST as w, idx (w.key)}
                {#if idx > 0}<div class="dss-sep"></div>{/if}
                <div class="dss-row">
                  <div>
                    <strong>{t(w.label)}</strong>
                    <p>{t(w.desc)}</p>
                  </div>
                  <label class="v-switch">
                    <input
                      id={`dss-widget-${w.key}`}
                      name={`dss_widget_${w.key}`}
                      type="checkbox"
                      checked={draft.widgets?.[w.key] !== false}
                      onchange={(e) => toggleWidget(w.key, e.currentTarget.checked)}
                    />
                    <span class="v-switch-track"></span>
                  </label>
                </div>
              {/each}
            </div>

          {:else if activeCat === 'browser'}
            <h2 class="dss-pane-title">{t('Browser & Pinned Apps')}</h2>
            <p class="dss-pane-sub">{t('Manage Vibarr’s 1-click built-in Chromium desktop browser, clear browsing history without losing setup, and pin quick shortcuts to your Dock.')}</p>

            <div class="dss-group">
              <div class="dss-row">
                <div>
                  <strong>{t('Built-In Vibarr Desktop Browser')}</strong>
                  <p>
                    {browserBuiltinReady
                      ? `${browserRuntime.detail || t('Built-in Chromium ready')} · ${t('Dedicated isolated profile stored in')} ${browserDataDir} (${formatBytes(browserProfileBytes)})`
                      : browserInstalling
                        ? `${browserRuntime.detail || t('Installing Built-In Chromium…')} ${browserRuntime.percent || 0}%`
                        : t('Not installed yet — 0 MB disk and 0 MB RAM used until installed.')}
                  </p>
                </div>
                {#if !browserBuiltinReady}
                  <button type="button" class="v-btn sm-p" disabled={browserLoading || browserInstalling} onclick={installBrowserFromSettings}>
                    {t('Install Built-In Chromium Browser')}
                  </button>
                {:else if browserRuntime.source === 'managed'}
                  <button type="button" class="v-btn-ghost sm-p" onclick={uninstallBrowserFromSettings}>
                    <Trash2 size={13} /> {t('Uninstall Built-In Browser')}
                  </button>
                {/if}
              </div>
              {#if browserErr}<p class="dss-err"><AlertTriangle size={13} /> {browserErr}</p>{/if}
              {#if browserNotice}<p class="dss-ok"><CheckCircle2 size={13} /> {browserNotice}</p>{/if}
              <div class="dss-btn-row">
                <button type="button" class="v-btn-ghost sm-p" onclick={() => { onClose?.(); onOpenBrowser?.(); }}>
                  <Globe size={13} /> {t('Open Floating Browser')}
                </button>
                <button type="button" class="v-btn-ghost sm-p" disabled={browserClearing} onclick={() => clearBrowserData('history')}>
                  <Trash2 size={13} /> {t('Clear History & Cache (Keep Setup)')}
                </button>
              </div>
            </div>

            {#if !featureLocks?.disable_pinned_apps}
              <div class="dss-group">
                <span class="dss-grp-lbl">{t('Pinned Web Apps (Dock & App Launcher)')}</span>
                <div class="dss-presets">
                  {#each PINNED_APP_PRESETS as p (p.url)}
                    <button type="button" class="dss-preset-chip" onclick={() => addPresetPin(p)}>
                      <Plus size={11} /> {t(p.label)}
                    </button>
                  {/each}
                </div>
                <form class="dss-pin-form" onsubmit={addPinnedApp}>
                  <input id="dss-pin-label" name="dss_pin_label" class="v-input" type="text" maxlength="40" bind:value={pinLabel} placeholder={t('App name (e.g. Unraid)')} />
                  <input id="dss-pin-url" name="dss_pin_url" class="v-input" type="url" maxlength="512" bind:value={pinUrl} placeholder="https://…" />
                  <select id="dss-pin-icon" name="dss_pin_icon" class="v-input dss-ic-sel" bind:value={pinIcon}>
                    <option value="globe">{t('Globe')}</option>
                    <option value="server">{t('Server')}</option>
                    <option value="home">{t('Home')}</option>
                    <option value="chat">{t('Chat')}</option>
                    <option value="cloud">{t('Cloud storage')}</option>
                    <option value="shield">{t('Security shield')}</option>
                    <option value="harddrive">{t('Hard drive')}</option>
                  </select>
                  <button type="submit" class="v-btn sm-p"><Plus size={13} /> {t('Pin')}</button>
                </form>
                {#if pinError}<p class="dss-err">{pinError}</p>{/if}
                {#if (pinnedApps || []).length > 0}
                  <div class="dss-pin-list">
                    {#each pinnedApps as p (p.id)}
                      <div class="dss-pin-row">
                        <a href={p.url} target="_blank" rel="noopener noreferrer">
                          <strong>{p.label}</strong>
                          <span>{p.url}</span>
                          <ExternalLink size={11} />
                        </a>
                        <button type="button" class="v-btn-ghost sm-p" aria-label={t('Remove')} onclick={() => removePinnedApp(p.id)}>
                          <Trash2 size={12} />
                        </button>
                      </div>
                    {/each}
                  </div>
                {/if}
              </div>
            {/if}

          {:else if activeCat === 'drives'}
            <h2 class="dss-pane-title">{t('Drives & Cloud Storage')}</h2>
            <p class="dss-pane-sub">{t('Mounted media drives, 30-day capacity forecast, and automatic Cloud Drives capability detection.')}</p>

            <div class="dss-group">
              {#each (drivesOverview?.volumes || []) as vol (vol.id)}
                <div class="dss-vol-row">
                  <div class="dss-vol-top">
                    <strong>{vol.label}</strong>
                    <span class="tnum">{vol.mounted && vol.total_gb > 0 ? `${vol.free_gb} GB ${t('free')} / ${vol.total_gb} GB` : (vol.mounted ? t('Mounted') : t('Offline'))}</span>
                  </div>
                  {#if vol.mounted && vol.total_gb > 0}
                    <div class="dss-bar"><span class:warn={vol.used_pct >= 88} style="width: {Math.min(100, vol.used_pct)}%"></span></div>
                  {/if}
                  <div class="dss-vol-sub">
                    <code>{vol.path}</code>
                    {#if vol.est_days_to_full >= 0}<span class="tnum">~{vol.est_days_to_full}d {t('left')}</span>{/if}
                  </div>
                </div>
              {:else}
                <p class="dss-muted">{t('No mounted volumes reported yet.')}</p>
              {/each}
            </div>

            {#if drivesOverview?.capabilities}
              <div class="dss-group">
                <div class="dss-row">
                  <div>
                    <strong><Cloud size={14} /> {t('Cloud Drives Capability Detector')}</strong>
                    <p>
                      {drivesOverview.capabilities.fuse_mount_ready
                        ? t('Cloud Drives ready: Native HTTPS (S3, R2, B2, WebDAV) and host FUSE mounts available.')
                        : (drivesOverview.capabilities.warnings?.[0] || t('Native HTTPS cloud storage is ready; FUSE cloud mounts require /dev/fuse.'))}
                    </p>
                  </div>
                  <button type="button" class="v-btn sm-p" onclick={() => { onClose?.(); onNavigate?.('config-folders'); }}>
                    {t('Manage Drives')}
                  </button>
                </div>
              </div>
            {/if}

          {:else if activeCat === 'transcode'}
            <LiveTranscodeSettings {onNotice} />

          {:else if activeCat === 'security'}
            <h2 class="dss-pane-title">{t('Lock Screen & Security')}</h2>
            <p class="dss-pane-sub">{t('Desktop Mode is strictly Owner-only on desktop screens and automatically locks with your owner password after inactivity.')}</p>

            {#if !lockAvailable}
              <div class="dss-group" style="border-color: rgba(245, 158, 11, 0.42); background: rgba(245, 158, 11, 0.08);">
                <div class="dss-row">
                  <div>
                    <strong style="color: #fde68a;">{t('Password Lock Unavailable')}</strong>
                    <p style="color: #fef3c7;">
                      {authMode === 'no_auth'
                        ? t('Desktop password lock and auto-lock are disabled while Login is turned off (No Auth mode). Re-enable Login Mode in System → General to restore password locking.')
                        : t('Desktop password lock and auto-lock are disabled while Local Network Bypass is active because any browser reload skips login. Switch back to Login Mode in System → General to restore password locking.')}
                    </p>
                  </div>
                </div>
              </div>
            {/if}

            <div class="dss-group" style:opacity={lockAvailable ? 1 : 0.5}>
              <div class="dss-row">
                <div>
                  <strong>{t('Inactivity Auto-Lock Timer')}</strong>
                  <p>{t('Locks Desktop Mode automatically after idle time and requires your owner password to resume.')}</p>
                </div>
                <select
                  id="dss-lock-timeout"
                  name="dss_lock_timeout"
                  class="v-input dss-sel"
                  disabled={!lockAvailable}
                  value={draft.inactivity_lock_min ?? 5}
                  onchange={(e) => updateField('inactivity_lock_min', Number(e.currentTarget.value))}
                >
                  <option value={1}>1 {t('minute')}</option>
                  <option value={5}>5 {t('minutes')} ({t('Default')})</option>
                  <option value={10}>10 {t('minutes')}</option>
                  <option value={15}>15 {t('minutes')}</option>
                  <option value={30}>30 {t('minutes')}</option>
                  <option value={60}>60 {t('minutes')}</option>
                  <option value={0}>{t('Off (Manual Lock Only)')}</option>
                </select>
              </div>
              <div class="dss-sep"></div>
              <div class="dss-row">
                <div>
                  <strong>{t('Lock Desktop Immediately')}</strong>
                  <p>{t('Blurs the workspace and requires your password to unlock.')}</p>
                </div>
                <button type="button" class="v-btn sm-p" disabled={!lockAvailable} onclick={() => { if (!lockAvailable) return; onClose?.(); onLockNow?.(); }}>
                  <Lock size={13} /> {t('Lock Now')}
                </button>
              </div>
            </div>

            <div class="dss-group">
              <div class="dss-row">
                <div>
                  <strong>{t('Switch Back to Classic Interface Mode')}</strong>
                  <p>{t('Returns to the classic sidebar layout without losing any media, downloads, or settings.')}</p>
                </div>
                {#if !confirmSwitchClassic}
                  <button type="button" class="v-btn-ghost sm-p" onclick={() => (confirmSwitchClassic = true)}>
                    <PanelLeft size={13} /> {t('Switch to Classic')}
                  </button>
                {/if}
              </div>
              {#if confirmSwitchClassic}
                <div class="dss-confirm-box">
                  {#if browserInstalled}
                    <label class="dss-check-row" for="dss-rm-browser-switch">
                      <input id="dss-rm-browser-switch" name="dss_rm_browser_switch" type="checkbox" bind:checked={removeBrowserOnSwitch} />
                      <span>{t('Also remove Desktop Browser configuration and profile data')} (<code>{browserDataDir}</code>)</span>
                    </label>
                  {/if}
                  {#if browserErr}<p class="dss-err" role="alert"><AlertTriangle size={13} /> {browserErr}</p>{/if}
                  <div class="dss-btn-row">
                    <button type="button" class="v-btn sm-p" onclick={executeSwitchClassic}>{t('Confirm Switch to Classic')}</button>
                    <button type="button" class="v-btn-ghost sm-p" onclick={() => (confirmSwitchClassic = false)}>{t('Cancel')}</button>
                  </div>
                </div>
              {/if}
            </div>

          {:else if activeCat === 'system'}
            <h2 class="dss-pane-title">{t('All Vibarr Settings')}</h2>
            <p class="dss-pane-sub">{t('Jump straight to any server configuration section inside a Vibarr Desktop window.')}</p>
            <div class="dss-sys-grid">
              {#each settingsLinks as item (item.route)}
                <button
                  type="button"
                  class="dss-sys-card"
                  onclick={() => { onClose?.(); onNavigate?.(item.route); }}
                >
                  <span class="dss-sys-ic"><item.icon size={16} /></span>
                  <div>
                    <strong>{t(item.label)}</strong>
                    <span>{t(item.desc)}</span>
                  </div>
                </button>
              {/each}
            </div>
          {/if}
        </div>
      </div>
    </div>
  </div>
{/if}

<style>
  .dss-backdrop {
    position: fixed;
    inset: 0;
    z-index: 95;
    background: rgba(4, 7, 16, 0.52);
    backdrop-filter: blur(8px);
    display: grid;
    place-items: center;
    padding: 46px 24px 86px;
  }
  .dss-window {
    width: min(1020px, calc(100vw - 44px));
    height: min(670px, calc(100vh - 132px));
    border-radius: 18px;
    border: 1px solid rgba(129, 140, 248, 0.42);
    background: rgba(10, 16, 30, 0.95);
    backdrop-filter: blur(26px);
    box-shadow: 0 36px 100px rgba(0, 0, 0, 0.8), inset 0 1px 0 rgba(255, 255, 255, 0.08);
    display: flex;
    flex-direction: column;
    overflow: hidden;
  }
  .dss-titlebar {
    flex-shrink: 0;
    height: 40px;
    padding: 0 14px;
    display: grid;
    grid-template-columns: 1fr auto 1fr;
    align-items: center;
    background: rgba(8, 13, 26, 0.96);
    border-bottom: 1px solid rgba(129, 140, 248, 0.22);
  }
  .dss-dots { display: flex; align-items: center; gap: 7px; }
  .dss-dot {
    width: 12px;
    height: 12px;
    border-radius: 50%;
    border: none;
    padding: 0;
    display: inline-grid;
    place-items: center;
  }
  .dss-dot.close { background: #f43f5e; color: transparent; cursor: pointer; }
  .dss-dots:hover .dss-dot.close { color: #090d16; }
  .dss-dot.sky { background: #38bdf8; }
  .dss-dot.emerald { background: #34d399; }
  .dss-win-title { font-size: 0.8rem; font-weight: 700; color: #e2e8f0; text-align: center; }
  .dss-save-ind { text-align: right; font-size: 0.7rem; font-weight: 600; color: #818cf8; }

  .dss-shell {
    flex: 1;
    min-height: 0;
    display: grid;
    grid-template-columns: 236px minmax(0, 1fr);
  }
  .dss-sidebar {
    padding: 14px 12px;
    background: rgba(7, 12, 24, 0.78);
    border-right: 1px solid rgba(148, 163, 184, 0.14);
    display: flex;
    flex-direction: column;
    gap: 10px;
    overflow-y: auto;
  }
  .dss-search-box {
    display: flex;
    align-items: center;
    gap: 8px;
    height: 32px;
    padding: 0 10px;
    border-radius: 9px;
    background: rgba(15, 23, 42, 0.85);
    border: 1px solid rgba(148, 163, 184, 0.18);
    color: #94a3b8;
  }
  .dss-search-box input {
    flex: 1;
    min-width: 0;
    background: transparent;
    border: none;
    outline: none;
    color: #f8fafc;
    font-size: 0.78rem;
  }
  .dss-nav { display: flex; flex-direction: column; gap: 3px; }
  .dss-cat {
    display: flex;
    align-items: center;
    gap: 9px;
    width: 100%;
    padding: 7px 9px;
    border-radius: 10px;
    border: 1px solid transparent;
    background: transparent;
    color: #cbd5e1;
    font-size: 0.8rem;
    font-weight: 600;
    text-align: left;
    cursor: pointer;
    transition: background 0.14s ease, color 0.14s ease;
  }
  .dss-cat:hover { background: rgba(30, 41, 59, 0.65); color: #fff; }
  .dss-cat.active {
    background: rgba(99, 102, 241, 0.24);
    border-color: rgba(129, 140, 248, 0.45);
    color: #fff;
  }
  .dss-cat-ic {
    width: 24px;
    height: 24px;
    border-radius: 7px;
    display: inline-grid;
    place-items: center;
    color: #fff;
    flex-shrink: 0;
  }
  .dss-cat-ic.tone-indigo { background: linear-gradient(145deg, #6366f1, #4338ca); }
  .dss-cat-ic.tone-sky { background: linear-gradient(145deg, #0ea5e9, #0369a1); }
  .dss-cat-ic.tone-blue { background: linear-gradient(145deg, #3b82f6, #1d4ed8); }
  .dss-cat-ic.tone-emerald { background: linear-gradient(145deg, #10b981, #047857); }
  .dss-cat-ic.tone-amber { background: linear-gradient(145deg, #f59e0b, #b45309); }
  .dss-cat-ic.tone-rose { background: linear-gradient(145deg, #f43f5e, #be123c); }
  .dss-cat-ic.tone-slate { background: linear-gradient(145deg, #475569, #1e293b); }

  .dss-pane {
    padding: 20px 24px 28px;
    overflow-y: auto;
    display: flex;
    flex-direction: column;
    gap: 14px;
  }
  .dss-pane-title { margin: 0; font-size: 1.15rem; font-weight: 700; color: #f8fafc; }
  .dss-pane-sub { margin: -8px 0 2px; font-size: 0.81rem; color: #94a3b8; line-height: 1.45; }
  .dss-group {
    padding: 13px 15px;
    border-radius: 13px;
    background: rgba(15, 23, 42, 0.72);
    border: 1px solid rgba(148, 163, 184, 0.16);
    display: flex;
    flex-direction: column;
    gap: 11px;
  }
  .dss-grp-lbl { font-size: 0.72rem; font-weight: 700; letter-spacing: 0.06em; text-transform: uppercase; color: #94a3b8; }
  .dss-row { display: flex; align-items: center; justify-content: space-between; gap: 14px; }
  .dss-row strong { display: inline-flex; align-items: center; gap: 6px; font-size: 0.86rem; color: #f1f5f9; }
  .dss-row p { margin: 2px 0 0; font-size: 0.77rem; color: #94a3b8; line-height: 1.4; }
  .dss-sep { height: 1px; background: rgba(148, 163, 184, 0.12); }

  .dss-seg {
    display: inline-flex;
    padding: 3px;
    border-radius: 9px;
    background: rgba(7, 11, 22, 0.8);
    border: 1px solid rgba(148, 163, 184, 0.18);
    gap: 2px;
    flex-shrink: 0;
  }
  .dss-seg button {
    padding: 5px 10px;
    border-radius: 7px;
    border: none;
    background: transparent;
    color: #94a3b8;
    font-size: 0.75rem;
    font-weight: 600;
    cursor: pointer;
  }
  .dss-seg button.active { background: rgba(99, 102, 241, 0.32); color: #fff; }

  .dss-wall-grid { display: grid; grid-template-columns: repeat(3, minmax(0, 1fr)); gap: 9px; }
  .dss-wall-tile {
    position: relative;
    height: 70px;
    padding: 8px;
    border-radius: 10px;
    border: 2px solid rgba(148, 163, 184, 0.22);
    color: #fff;
    font-size: 0.74rem;
    font-weight: 700;
    display: flex;
    align-items: flex-end;
    cursor: pointer;
    text-align: left;
  }
  .dss-wall-tile.active { border-color: #818cf8; box-shadow: 0 0 0 2px rgba(129, 140, 248, 0.25); }
  .dss-wall-tile em {
    position: absolute;
    top: 6px;
    right: 6px;
    width: 20px;
    height: 20px;
    border-radius: 50%;
    background: #6366f1;
    display: inline-grid;
    place-items: center;
  }
  .dss-swatch-row { display: flex; align-items: center; gap: 9px; flex-wrap: wrap; }
  .dss-swatch {
    width: 34px;
    height: 34px;
    border-radius: 9px;
    border: 2px solid rgba(148, 163, 184, 0.28);
    color: #fff;
    display: inline-grid;
    place-items: center;
    cursor: pointer;
  }
  .dss-swatch.active { border-color: #818cf8; }
  .dss-color-pick { display: inline-flex; align-items: center; gap: 7px; font-size: 0.76rem; color: #cbd5e1; margin-left: auto; }
  .dss-slider-row { display: flex; flex-direction: column; gap: 6px; }
  .dss-slider-row > div { display: flex; justify-content: space-between; font-size: 0.82rem; color: #f1f5f9; }
  .dss-upload-btn { cursor: pointer; }
  .dss-btn-row { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
  .dss-err { margin: 0; display: inline-flex; align-items: center; gap: 6px; font-size: 0.78rem; color: #fca5a5; }
  .dss-ok { margin: 0; display: inline-flex; align-items: center; gap: 6px; font-size: 0.78rem; color: #6ee7b7; }
  .dss-muted { margin: 0; font-size: 0.8rem; color: #94a3b8; }

  .dss-presets { display: flex; flex-wrap: wrap; gap: 6px; }
  .dss-preset-chip {
    display: inline-flex;
    align-items: center;
    gap: 4px;
    padding: 4px 9px;
    border-radius: 999px;
    border: 1px solid rgba(129, 140, 248, 0.28);
    background: rgba(99, 102, 241, 0.14);
    color: #c7d2fe;
    font-size: 0.72rem;
    font-weight: 600;
    cursor: pointer;
  }
  .dss-pin-form { display: grid; grid-template-columns: 140px minmax(0, 1fr) 105px auto; gap: 7px; }
  .dss-pin-list { display: flex; flex-direction: column; gap: 6px; }
  .dss-pin-row {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 8px;
    padding: 7px 10px;
    border-radius: 9px;
    background: rgba(9, 14, 26, 0.75);
    border: 1px solid rgba(148, 163, 184, 0.14);
  }
  .dss-pin-row a { display: flex; align-items: center; gap: 8px; color: #e2e8f0; text-decoration: none; min-width: 0; font-size: 0.78rem; }
  .dss-pin-row a span { color: #94a3b8; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }

  .dss-vol-row { display: flex; flex-direction: column; gap: 5px; }
  .dss-vol-top, .dss-vol-sub { display: flex; justify-content: space-between; font-size: 0.78rem; color: #cbd5e1; }
  .dss-vol-sub { font-size: 0.72rem; color: #94a3b8; }
  .dss-bar { height: 5px; border-radius: 999px; background: rgba(148, 163, 184, 0.16); overflow: hidden; }
  .dss-bar span { display: block; height: 100%; background: linear-gradient(90deg, #6366f1, #38bdf8); }
  .dss-bar span.warn { background: linear-gradient(90deg, #f59e0b, #ef4444); }

  .dss-sel { width: 190px; }
  .dss-confirm-box {
    padding: 11px 12px;
    border-radius: 10px;
    background: rgba(244, 63, 94, 0.1);
    border: 1px solid rgba(244, 63, 94, 0.28);
    display: flex;
    flex-direction: column;
    gap: 9px;
  }
  .dss-check-row { display: flex; align-items: center; gap: 8px; font-size: 0.78rem; color: #e2e8f0; cursor: pointer; }

  .dss-sys-grid { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 10px; }
  .dss-sys-card {
    display: flex;
    align-items: flex-start;
    gap: 11px;
    padding: 12px 13px;
    border-radius: 12px;
    background: rgba(15, 23, 42, 0.75);
    border: 1px solid rgba(148, 163, 184, 0.16);
    text-align: left;
    color: #e2e8f0;
    cursor: pointer;
    transition: border-color 0.14s ease, background 0.14s ease;
  }
  .dss-sys-card:hover { border-color: rgba(129, 140, 248, 0.55); background: rgba(99, 102, 241, 0.14); }
  .dss-sys-ic {
    width: 32px;
    height: 32px;
    border-radius: 9px;
    background: rgba(99, 102, 241, 0.2);
    color: #a5b4fc;
    display: inline-grid;
    place-items: center;
    flex-shrink: 0;
  }
  .dss-sys-card strong { display: block; font-size: 0.84rem; color: #f8fafc; margin-bottom: 2px; }
  .dss-sys-card span { font-size: 0.74rem; color: #94a3b8; line-height: 1.35; }
</style>
