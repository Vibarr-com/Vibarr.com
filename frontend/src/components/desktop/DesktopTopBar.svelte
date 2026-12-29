<script>
  import { onMount } from 'svelte';
  import { t, uiLocale, LANGUAGES, getLang, setLang } from '../../lib/i18n.svelte.js';
  import {
    Sparkles, Columns2, HardDrive, Shield, ShieldCheck, ShieldAlert,
    Download, Bell, Palette, Lock, PanelLeft, LogOut, KeyRound, Plus,
    ArrowLeftRight, X, Search, Cloud, AlertTriangle, CheckCircle2,
    Activity, Eye, SlidersHorizontal, EyeOff, AppWindow, Settings, LifeBuoy,
  } from '@lucide/svelte';
  import { SNAP_PRESETS, vpnPillState } from './desktopConfig.js';

  let {
    activeTitle = 'Desktop',
    route = 'home',
    splitRoute = '',
    activeDownloadCount = 0,
    downloadQueue = [],
    pendingRequests = 0,
    liveEvents = [],
    drivesOverview = null,
    systemPulse = null,
    vpnStatus = null,
    doctor = null,
    user = null,
    prefs = {},
    lockAvailable = true,
    splitCandidates = [],
    updateStatus = null,
    onOpenUpdate,
    onOpenSupportBundle = null,
    onOpenLauncher,
    onNavigate,
    onSetSplit,
    onSwapSplit,
    onApplySnap,
    onOpenCustomizer,
    onUpdatePrefs,
    onLockScreen,
    onSwitchToClassic,
    onOpenAccountSecurity,
    onSignOut,
    onRefreshDrives,
    onRefreshPulse,
  } = $props();

  let now = $state(new Date());
  let openMenu = $state(''); // '' | 'split' | 'notif' | 'downloads' | 'vpn' | 'drives' | 'user'

  onMount(() => {
    const id = setInterval(() => { now = new Date(); }, 15000);
    return () => clearInterval(id);
  });

  const isMacOS = typeof navigator !== 'undefined' && /mac|iphone|ipad|ipod/i.test(`${navigator.platform || ''} ${navigator.userAgent || ''}`);
  const launcherShortcut = isMacOS ? '⌘K' : 'Ctrl K';

  const timeStr = $derived(now.toLocaleTimeString(uiLocale(), { hour: 'numeric', minute: '2-digit' }));
  const dateStr = $derived(now.toLocaleDateString(uiLocale(), { weekday: 'short', month: 'short', day: 'numeric' }));

  const primaryFreeGB = $derived.by(() => {
    const vols = drivesOverview?.volumes || [];
    const main = vols.find((v) => v.is_main) || vols[0];
    if (main && Number.isFinite(main.free_gb) && main.total_gb > 0) return main.free_gb;
    if (Number.isFinite(doctor?.free_disk_gb)) return doctor.free_disk_gb;
    return null;
  });

  const vpnState = $derived(vpnPillState(vpnStatus));
  const vpnConnected = $derived(vpnState === 'on');

  function toggleMenu(name) {
    openMenu = openMenu === name ? '' : name;
    if (openMenu === 'drives') onRefreshDrives?.();
    if (openMenu === 'pulse') onRefreshPulse?.();
  }

  function formatSpeed(bps) {
    const n = Number(bps) || 0;
    if (n <= 0) return '0 MB/s';
    if (n >= 1024 * 1024) return `${(n / (1024 * 1024)).toFixed(1)} MB/s`;
    return `${Math.round(n / 1024)} KB/s`;
  }

  function formatUptime(sec) {
    const s = Math.max(0, Math.floor(Number(sec) || 0));
    const d = Math.floor(s / 86400);
    const h = Math.floor((s % 86400) / 3600);
    const m = Math.floor((s % 3600) / 60);
    if (d > 0) return `${d}d ${h}h`;
    if (h > 0) return `${h}h ${m}m`;
    return `${m}m`;
  }
  function closeMenus() {
    openMenu = '';
  }
</script>

<svelte:window onkeydown={(e) => { if (e.key === 'Escape' && openMenu) openMenu = ''; }} />

{#if openMenu}
  <button type="button" class="dt-backdrop" aria-label={t('Close menu')} onclick={closeMenus}></button>
{/if}

<header class="dt-topbar" aria-label={t('Desktop top bar')}>
  <!-- Left: Launcher + Active Workspace + 2-Pane Split / Snap Presets -->
  <div class="dt-left">
    <button
      type="button"
      class="dt-pill dt-brand-pill"
      onclick={() => { closeMenus(); onOpenLauncher?.(); }}
      title={`${t('Quick Launcher')} (${launcherShortcut})`}
    >
      <img src="./logo/128.png" alt="" class="dt-logo" />
      <span>Vibarr</span>
      <kbd>{launcherShortcut}</kbd>
    </button>

    <button
      type="button"
      class="dt-pill dt-active-pill"
      class:on={route !== 'home'}
      onclick={() => { closeMenus(); onNavigate?.('home'); }}
      title={t('Return to Desktop Home')}
    >
      <Sparkles size={12} />
      <span>{t(activeTitle)}</span>
    </button>

    <div class="dt-menu-wrap">
      <button
        type="button"
        class="dt-pill"
        class:accent={Boolean(splitRoute)}
        aria-expanded={openMenu === 'split'}
        onclick={() => toggleMenu('split')}
        title={t('Split Screen & Workspace Snap Presets')}
      >
        <Columns2 size={13} />
        <span>{splitRoute ? t('Split On') : t('Split')}</span>
      </button>

      {#if openMenu === 'split'}
        <div class="dt-pop dt-pop-left" role="dialog" aria-label={t('Split Screen & Presets')}>
          <div class="dt-pop-head">
            <strong>{t('2-Pane Split Tiling')}</strong>
            {#if splitRoute}
              <div class="dt-pop-hacts">
                <button type="button" class="dt-mini-btn" onclick={() => { onSwapSplit?.(); closeMenus(); }} title={t('Swap left and right panes')}>
                  <ArrowLeftRight size={12} /> {t('Swap')}
                </button>
                <button type="button" class="dt-mini-btn danger" onclick={() => { onSetSplit?.(''); closeMenus(); }}>
                  <X size={12} /> {t('Close Split')}
                </button>
              </div>
            {/if}
          </div>
          <p class="dt-pop-kicker">{t('1-CLICK SNAP PRESETS')}</p>
          <div class="dt-snap-list">
            {#each SNAP_PRESETS as sp (sp.id)}
              <button type="button" class="dt-snap-btn" onclick={() => { onApplySnap?.(sp); closeMenus(); }}>
                <strong>{t(sp.label)}</strong>
                <span>{t(sp.desc)}</span>
              </button>
            {/each}
          </div>
          <p class="dt-pop-kicker">{t('PIN TO RIGHT PANE')}</p>
          <div class="dt-split-grid">
            {#each splitCandidates as c (c.route)}
              <button
                type="button"
                class="dt-split-item"
                class:active={splitRoute === c.route}
                aria-pressed={splitRoute === c.route}
                onclick={() => { onSetSplit?.(splitRoute === c.route ? '' : c.route); closeMenus(); }}
              >
                <c.icon size={13} />
                <span>{t(c.label)}</span>
              </button>
            {/each}
          </div>
        </div>
      {/if}
    </div>
  </div>

  <!-- Center: Live Clock / Notification Shade + Live Downloads Pill -->
  <div class="dt-center">
    <div class="dt-menu-wrap">
      <button
        type="button"
        class="dt-pill dt-clock-pill"
        aria-expanded={openMenu === 'notif'}
        onclick={() => toggleMenu('notif')}
        title={t('Notifications & Activity')}
      >
        <Bell size={12} />
        <span class="tnum">{dateStr} · {timeStr}</span>
        {#if pendingRequests > 0}
          <span class="dt-dot-badge tnum">{pendingRequests}</span>
        {/if}
      </button>

      {#if openMenu === 'notif'}
        <div class="dt-pop dt-pop-center" role="dialog" aria-label={t('Notifications')}>
          <div class="dt-pop-head">
            <strong>{t('Notifications & Activity')}</strong>
            {#if pendingRequests > 0}
              <button type="button" class="dt-mini-btn accent" onclick={() => { closeMenus(); onNavigate?.('requests-queue'); }}>
                {pendingRequests} {t('Pending Requests')}
              </button>
            {/if}
          </div>
          {#if liveEvents.length === 0}
            <p class="dt-pop-empty">{t('All quiet — recent downloads, imports, and alerts will appear here.')}</p>
          {:else}
            <div class="dt-ev-list">
              {#each liveEvents.slice(0, 8) as ev (ev.id || ev.created_at + ev.type)}
                <div class="dt-ev-row">
                  <span class="dt-ev-type">{ev.type || 'event'}</span>
                  <span class="dt-ev-msg">{ev.message || ev.summary || ev.entity_id || ''}</span>
                </div>
              {/each}
            </div>
          {/if}
        </div>
      {/if}
    </div>

    <div class="dt-menu-wrap">
      <button
        type="button"
        class="dt-pill"
        class:emerald={activeDownloadCount > 0}
        aria-expanded={openMenu === 'downloads'}
        onclick={() => toggleMenu('downloads')}
        title={t('Downloads Queue')}
      >
        <Download size={12} />
        <span class="tnum">{activeDownloadCount > 0 ? `${activeDownloadCount} ${t('Active')}` : t('Idle')}</span>
      </button>

      {#if openMenu === 'downloads'}
        <div class="dt-pop dt-pop-center" role="dialog" aria-label={t('Active Downloads')}>
          <div class="dt-pop-head">
            <strong>{t('Download Queue')}</strong>
            <button type="button" class="dt-mini-btn accent" onclick={() => { closeMenus(); onNavigate?.('media-queue'); }}>
              {t('Open Downloads')}
            </button>
          </div>
          {#if downloadQueue.length === 0}
            <p class="dt-pop-empty">{t('No active downloads in queue.')}</p>
          {:else}
            <div class="dt-dl-list">
              {#each downloadQueue.slice(0, 5) as d (d.id)}
                <div class="dt-dl-row">
                  <div class="dt-dl-top">
                    <span class="dt-dl-name">{d.release_title || d.title || 'Download'}</span>
                    <span class="tnum dt-dl-pct">{Math.round(d.progress_pct || 0)}%</span>
                  </div>
                  <div class="dt-bar"><span style="width: {Math.min(100, Math.max(0, d.progress_pct || 0))}%"></span></div>
                </div>
              {/each}
            </div>
          {/if}
        </div>
      {/if}
    </div>
  </div>

  <!-- Right System Tray: System Pulse / Active Watchers + Conditional VPN + Drives/Forecast + Appearance + Lock + Classic Switch + User -->
  <div class="dt-right">
    <div class="dt-menu-wrap">
      <button
        type="button"
        class="dt-pill tnum"
        class:emerald={(systemPulse?.live_watchers || 0) > 0}
        aria-expanded={openMenu === 'pulse'}
        onclick={() => toggleMenu('pulse')}
        title={t('System Pulse & Active Watchers')}
      >
        {#if (systemPulse?.live_watchers || 0) > 0}
          <Eye size={12} />
          <span>{systemPulse.live_watchers} {t('Watching')}</span>
        {:else}
          <Activity size={12} />
          <span>{systemPulse ? `${Math.round(systemPulse.mem_alloc_mb || 0)} MB` : t('Pulse')}</span>
        {/if}
      </button>

      {#if openMenu === 'pulse'}
        <div class="dt-pop dt-pop-right dt-drives-pop" role="dialog" aria-label={t('System Pulse & Active Watchers')}>
          <div class="dt-pop-head">
            <strong><Activity size={13} /> {t('System Pulse')}</strong>
            <span class="dt-state-chip ok tnum">
              {systemPulse ? `${t('Up')} ${formatUptime(systemPulse.uptime_s)}` : t('Live')}
            </span>
          </div>
          {#if systemPulse}
            <div class="dt-pulse-grid tnum">
              <div class="dt-pulse-stat">
                <span>{t('Memory')}</span>
                <strong>{Math.round(systemPulse.mem_alloc_mb || 0)} MB</strong>
              </div>
              <div class="dt-pulse-stat">
                <span>{t('Tasks')}</span>
                <strong>{systemPulse.goroutines || 0}</strong>
              </div>
              <div class="dt-pulse-stat">
                <span>{t('Speed')}</span>
                <strong>{formatSpeed(systemPulse.download_bps)}</strong>
              </div>
            </div>
          {/if}
          <p class="dt-pop-kicker">{t('NOW WATCHING')}</p>
          {#if (systemPulse?.active_watchers || []).length === 0}
            <p class="dt-pop-empty">{t('No active playback sessions right now.')}</p>
          {:else}
            <div class="dt-vol-list">
              {#each systemPulse.active_watchers.slice(0, 6) as w (w.user_id + '-' + w.updated_at)}
                <div class="dt-vol-row">
                  <div class="dt-vol-top">
                    <span class="dt-vol-dot" class:on={w.live_now}></span>
                    <strong>{w.username}</strong>
                    <span class="tnum dt-vol-free">{Math.round(w.progress_pct || 0)}%</span>
                  </div>
                  <div class="dt-bar"><span style="width: {Math.min(100, Math.max(0, w.progress_pct || 0))}%"></span></div>
                  <div class="dt-vol-meta">
                    <span class="dt-dl-name">{w.title}{w.season > 0 ? ` · S${String(w.season).padStart(2, '0')}E${String(w.episode).padStart(2, '0')}` : ''}</span>
                    <span>{w.live_now ? t('Live') : t('Recent')}</span>
                  </div>
                </div>
              {/each}
            </div>
          {/if}
        </div>
      {/if}
    </div>

    {#if vpnState}
      <div class="dt-menu-wrap">
        <button
          type="button"
          class="dt-pill"
          class:emerald={vpnConnected}
          class:rose={vpnState === 'off'}
          aria-expanded={openMenu === 'vpn'}
          onclick={() => toggleMenu('vpn')}
          title={t('VPN Connection Status')}
        >
          {#if vpnConnected}
            <ShieldCheck size={13} />
            <span>{t('VPN On')}</span>
          {:else if vpnState === 'unchecked'}
            <Shield size={13} />
            <span>VPN: {t('Not Checked')}</span>
          {:else}
            <ShieldAlert size={13} />
            <span>{t('VPN Off')}</span>
          {/if}
        </button>

        {#if openMenu === 'vpn'}
          <div class="dt-pop dt-pop-right" role="dialog" aria-label={t('VPN Status')}>
            <div class="dt-pop-head">
              <strong><Shield size={13} /> {t('VPN Guard')}</strong>
              <span class="dt-state-chip" class:ok={vpnConnected}>{vpnConnected ? t('Connected') : vpnState === 'off' ? t('Disconnected') : t('Not Checked')}</span>
            </div>
            <p class="dt-pop-sub">
              {vpnStatus?.provider ? `${t('Provider')}: ${vpnStatus.provider}` : t('Protects configured traffic across Vibarr.')}
              {#if vpnStatus?.country} · {vpnStatus.country}{/if}
            </p>
            <button type="button" class="dt-mini-btn accent full" onclick={() => { closeMenus(); onNavigate?.('config-vpn'); }}>
              {t('Open VPN Settings')}
            </button>
          </div>
        {/if}
      </div>
    {/if}

    <div class="dt-menu-wrap">
      <button
        type="button"
        class="dt-pill tnum"
        aria-expanded={openMenu === 'drives'}
        onclick={() => toggleMenu('drives')}
        title={t('Drives & Storage Overview')}
      >
        <HardDrive size={12} />
        <span>{primaryFreeGB !== null ? `${primaryFreeGB.toFixed(0)} GB` : t('Drives')}</span>
      </button>

      {#if openMenu === 'drives'}
        <div class="dt-pop dt-pop-right dt-drives-pop" role="dialog" aria-label={t('Drives & Storage')}>
          <div class="dt-pop-head">
            <strong>{t('Drives & Storage')}</strong>
            <button type="button" class="dt-mini-btn accent" onclick={() => { closeMenus(); onNavigate?.('config-folders'); }}>
              <Plus size={12} /> {t('Add Drive')}
            </button>
          </div>
          <div class="dt-vol-list">
            {#each drivesOverview?.volumes || [] as vol (vol.id)}
              <div class="dt-vol-row">
                <div class="dt-vol-top">
                  <span class="dt-vol-dot" class:on={vol.mounted}></span>
                  <strong>{vol.label}</strong>
                  <span class="tnum dt-vol-free">{vol.mounted && vol.total_gb > 0 ? `${vol.free_gb} GB ${t('Free')}` : (vol.mounted ? t('Mounted') : t('Offline'))}</span>
                </div>
                {#if vol.mounted && vol.total_gb > 0}
                  <div class="dt-bar"><span class:warn={vol.used_pct >= 88} style="width: {Math.min(100, vol.used_pct)}%"></span></div>
                {/if}
                <div class="dt-vol-meta">
                  <code>{vol.path}</code>
                  {#if vol.est_days_to_full >= 0}
                    <span class="tnum">~{vol.est_days_to_full}d</span>
                  {/if}
                </div>
              </div>
            {:else}
              <p class="dt-pop-empty">{t('Loading mounted drives…')}</p>
            {/each}
          </div>
          {#if drivesOverview?.capabilities}
            <div class="dt-cloud-note" class:warn={!drivesOverview.capabilities.fuse_mount_ready}>
              {#if drivesOverview.capabilities.fuse_mount_ready}
                <CheckCircle2 size={13} />
                <span>{t('Native HTTPS + FUSE cloud mounts ready.')}</span>
              {:else if drivesOverview.capabilities.native_cloud_ready}
                <Cloud size={13} />
                <span>{t('Native S3 / R2 / WebDAV ready; FUSE mounts need host /dev/fuse.')}</span>
              {:else}
                <AlertTriangle size={13} />
                <span>{t('Cloud Drives disabled by environment flag.')}</span>
              {/if}
            </div>
          {/if}
        </div>
      {/if}
    </div>

    <div class="dt-menu-wrap">
      <button
        type="button"
        class="dt-ic-btn"
        class:active={openMenu === 'control'}
        aria-expanded={openMenu === 'control'}
        onclick={() => toggleMenu('control')}
        title={t('Control Center')}
        aria-label={t('Control Center')}
      >
        <SlidersHorizontal size={13} />
      </button>

      {#if openMenu === 'control'}
        <div class="dt-pop dt-pop-right dt-cc-pop" role="dialog" aria-label={t('Control Center')}>
          <div class="dt-pop-head">
            <strong>{t('Control Center')}</strong>
            <button type="button" class="dt-mini-btn accent" onclick={() => { closeMenus(); onOpenCustomizer?.('appearance'); }}>
              <Settings size={11} /> {t('Settings')}
            </button>
          </div>
          <div class="dt-cc-tiles">
            <button
              type="button"
              class="dt-cc-tile"
              class:on={prefs?.zen_mode === true}
              aria-pressed={prefs?.zen_mode === true}
              onclick={() => onUpdatePrefs?.({ ...prefs, zen_mode: !prefs?.zen_mode })}
            >
              <EyeOff size={15} />
              <span>{t('Zen Mode')}</span>
            </button>
            <button
              type="button"
              class="dt-cc-tile"
              class:on={prefs?.auto_hide_dock === true}
              aria-pressed={prefs?.auto_hide_dock === true}
              onclick={() => onUpdatePrefs?.({ ...prefs, auto_hide_dock: !prefs?.auto_hide_dock })}
            >
              <PanelLeft size={15} />
              <span>{t('Auto-Hide Dock')}</span>
            </button>
            <button
              type="button"
              class="dt-cc-tile"
              class:on={prefs?.floating_windows === true}
              aria-pressed={prefs?.floating_windows === true}
              onclick={() => onUpdatePrefs?.({ ...prefs, floating_windows: !prefs?.floating_windows })}
            >
              <AppWindow size={15} />
              <span>{t('Floating Windows')}</span>
            </button>
            <button
              type="button"
              class="dt-cc-tile"
              class:on={vpnConnected}
              onclick={() => { closeMenus(); onNavigate?.('config-vpn'); }}
            >
              <ShieldCheck size={15} />
              <span>{vpnConnected ? t('VPN Active') : t('VPN Status')}</span>
            </button>
          </div>
          <label class="dt-cc-slider" for="dt-cc-dim">
            <div><span>{t('Wallpaper Dim')}</span><strong class="tnum">{prefs?.wallpaper_dim ?? 58}%</strong></div>
            <input
              id="dt-cc-dim"
              name="dt_cc_dim"
              type="range"
              min="20"
              max="90"
              value={prefs?.wallpaper_dim ?? 58}
              onchange={(e) => onUpdatePrefs?.({ ...prefs, wallpaper_dim: Number(e.currentTarget.value) })}
            />
          </label>
          <div class="dt-cc-foot">
            <button
              type="button"
              class="dt-mini-btn"
              disabled={!lockAvailable}
              title={lockAvailable ? t('Lock Desktop') : t('Password lock disabled in Local Bypass / No Login mode')}
              onclick={() => { if (!lockAvailable) return; closeMenus(); onLockScreen?.(); }}
            >
              <Lock size={12} /> {t('Lock Desktop')}
            </button>
            <button type="button" class="dt-mini-btn" onclick={() => { closeMenus(); onOpenCustomizer?.('transcode'); }}>
              <Activity size={12} /> {t('GPU Transcoder')}
            </button>
          </div>
        </div>
      {/if}
    </div>

    <select
      id="desktop-topbar-lang"
      name="desktop_topbar_lang"
      class="dt-pill dt-lang-select"
      aria-label={t('Interface Language')}
      title={t('Interface Language')}
      value={getLang()}
      onchange={(e) => { closeMenus(); setLang(e.currentTarget.value); }}
      data-no-i18n
    >
      {#each LANGUAGES as l (l.code)}
        <option value={l.code}>{l.flag} {l.name}</option>
      {/each}
    </select>

    {#if updateStatus?.update_available}
      <button type="button" class="dt-ic-btn dt-update-btn" class:urgent={updateStatus.security_urgent} onclick={() => { closeMenus(); onOpenUpdate?.(); }} title={updateStatus.security_urgent ? t('Security Update Available') : t('Update Available')} aria-label={updateStatus.security_urgent ? t('Security Update Available') : t('Update Available')}>
        <Sparkles size={13} />
      </button>
    {/if}

    <button type="button" class="dt-ic-btn" onclick={() => { closeMenus(); onOpenCustomizer?.('appearance'); }} title={t('System Settings')} aria-label={t('System Settings')}>
      <Palette size={13} />
    </button>

    <button
      type="button"
      class="dt-ic-btn"
      disabled={!lockAvailable}
      onclick={() => { if (!lockAvailable) return; closeMenus(); onLockScreen?.(); }}
      title={lockAvailable ? t('Lock Desktop Screen') : t('Password lock disabled in Local Bypass / No Login mode')}
      aria-label={lockAvailable ? t('Lock Desktop Screen') : t('Password lock disabled')}
    >
      <Lock size={13} />
    </button>

    <button type="button" class="dt-pill dt-mode-pill" onclick={() => { closeMenus(); onSwitchToClassic?.(); }} title={t('Switch to Classic Interface Mode')}>
      <PanelLeft size={12} />
      <span>{t('Interface')}</span>
    </button>

    <div class="dt-menu-wrap">
      <button type="button" class="dt-user-btn" aria-expanded={openMenu === 'user'} onclick={() => toggleMenu('user')} title={user?.username || 'Owner'}>
        {(user?.username || 'V').slice(0, 1).toUpperCase()}
      </button>
      {#if openMenu === 'user'}
        <div class="dt-pop dt-pop-right dt-user-pop" role="dialog" aria-label={t('Account')}>
          <div class="dt-user-meta">
            <strong>{user?.username || 'admin'}</strong>
            <span>{t('Owner · Desktop Mode')}</span>
          </div>
          <button type="button" class="dt-menu-row" onclick={() => { closeMenus(); onOpenLauncher?.(); }}><Search size={13} /> {t('Quick Launcher')} ({launcherShortcut})</button>
          <button type="button" class="dt-menu-row" onclick={() => { closeMenus(); onOpenCustomizer?.('security'); }}><Lock size={13} /> {t('Auto-Lock & Security')}</button>
          <button type="button" class="dt-menu-row" onclick={() => { closeMenus(); onOpenAccountSecurity?.(); }}><KeyRound size={13} /> {t('Password & sign-in')}</button>
          {#if onOpenSupportBundle}
            <button type="button" class="dt-menu-row" onclick={() => { closeMenus(); onOpenSupportBundle(); }}><LifeBuoy size={13} /> {t('Download Support Bundle')}</button>
          {/if}
          <button type="button" class="dt-menu-row danger" onclick={() => { closeMenus(); onSignOut?.(); }}><LogOut size={13} /> {t('Sign out')}</button>
        </div>
      {/if}
    </div>
  </div>
</header>

<style>
  .dt-backdrop {
    position: fixed;
    inset: 0;
    z-index: 55;
    border: none;
    background: transparent;
    cursor: default;
  }
  .dt-topbar {
    position: fixed;
    top: 0;
    left: 0;
    right: 0;
    height: 38px;
    z-index: 60;
    display: grid;
    grid-template-columns: 1fr auto 1fr;
    align-items: center;
    gap: 10px;
    padding: 0 12px;
    background: rgba(8, 13, 26, 0.86);
    backdrop-filter: blur(20px) saturate(1.25);
    -webkit-backdrop-filter: blur(20px) saturate(1.25);
    border-bottom: 1px solid rgba(129, 140, 248, 0.22);
    box-shadow: 0 4px 20px rgba(0, 0, 0, 0.36);
  }
  .dt-left { display: flex; align-items: center; gap: 6px; min-width: 0; }
  .dt-center { display: flex; align-items: center; justify-content: center; gap: 6px; min-width: 0; }
  .dt-right { display: flex; align-items: center; justify-content: flex-end; gap: 6px; min-width: 0; }
  .dt-active-pill span { max-width: 150px; overflow: hidden; text-overflow: ellipsis; }
  @media (max-width: 1260px) {
    .dt-topbar { gap: 6px; padding: 0 8px; }
    .dt-pill { padding: 0 7px; gap: 5px; font-size: 0.72rem; }
    .dt-lang-select { max-width: 78px; }
    .dt-brand-pill kbd,
    .dt-mode-pill span { display: none; }
    .dt-active-pill span { max-width: 110px; }
  }
  @media (max-width: 1100px) {
    .dt-left, .dt-center, .dt-right { gap: 4px; }
    .dt-lang-select { max-width: 56px; }
    .dt-right .dt-pill span,
    .dt-brand-pill span { display: none; }
    .dt-active-pill span { max-width: 86px; }
  }
  .dt-menu-wrap { position: relative; }
  .dt-lang-select {
    max-width: 116px;
    padding: 0 6px;
    text-overflow: ellipsis;
  }
  .dt-lang-select:focus-visible {
    border-color: rgba(129, 140, 248, 0.65);
    outline: none;
  }

  .dt-pill {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    height: 26px;
    padding: 0 9px;
    border-radius: 7px;
    border: 1px solid rgba(148, 163, 184, 0.16);
    background: rgba(15, 23, 42, 0.72);
    color: #cbd5e1;
    font-size: 0.75rem;
    font-weight: 600;
    cursor: pointer;
    white-space: nowrap;
    transition: all 0.14s ease;
  }
  .dt-pill:hover {
    border-color: rgba(129, 140, 248, 0.5);
    color: #f8fafc;
    background: rgba(99, 102, 241, 0.16);
  }
  .dt-pill.accent {
    border-color: rgba(129, 140, 248, 0.55);
    background: rgba(99, 102, 241, 0.24);
    color: #e0e7ff;
  }
  .dt-pill.emerald {
    border-color: rgba(52, 211, 153, 0.45);
    background: rgba(16, 185, 129, 0.16);
    color: #6ee7b7;
  }
  .dt-pill.rose {
    border-color: rgba(244, 63, 94, 0.45);
    background: rgba(244, 63, 94, 0.16);
    color: #fda4af;
  }
  .dt-brand-pill {
    background: linear-gradient(135deg, rgba(99, 102, 241, 0.28), rgba(56, 189, 248, 0.18));
    border-color: rgba(129, 140, 248, 0.4);
    color: #f8fafc;
  }
  .dt-brand-pill kbd {
    font-family: inherit;
    font-size: 0.65rem;
    padding: 1px 4px;
    border-radius: 4px;
    background: rgba(15, 23, 42, 0.65);
    color: #a5b4fc;
    border: 1px solid rgba(129, 140, 248, 0.28);
  }
  .dt-logo { width: 15px; height: 15px; border-radius: 4px; }
  .dt-active-pill.on { border-color: rgba(56, 189, 248, 0.38); color: #e0f2fe; }
  .dt-clock-pill { color: #f1f5f9; }
  .dt-dot-badge {
    min-width: 16px;
    height: 16px;
    padding: 0 4px;
    border-radius: 999px;
    background: #6366f1;
    color: #fff;
    font-size: 0.65rem;
    display: inline-grid;
    place-items: center;
  }
  .dt-ic-btn {
    width: 26px;
    height: 26px;
    border-radius: 7px;
    border: 1px solid rgba(148, 163, 184, 0.16);
    background: rgba(15, 23, 42, 0.72);
    color: #cbd5e1;
    display: inline-grid;
    place-items: center;
    cursor: pointer;
    transition: all 0.14s ease;
  }
  .dt-ic-btn:hover {
    border-color: rgba(129, 140, 248, 0.5);
    color: #f8fafc;
    background: rgba(99, 102, 241, 0.16);
  }
  .dt-update-btn { color: #a5b4fc; border-color: rgba(129, 140, 248, 0.5); }
  .dt-update-btn.urgent { color: #fda4af; border-color: rgba(244, 63, 94, 0.55); }
  .dt-user-btn {
    width: 26px;
    height: 26px;
    border-radius: 50%;
    border: 1px solid rgba(129, 140, 248, 0.5);
    background: linear-gradient(135deg, #6366f1, #38bdf8);
    color: #fff;
    font-size: 0.74rem;
    font-weight: 800;
    cursor: pointer;
  }

  .dt-pop {
    position: absolute;
    top: calc(100% + 8px);
    width: 310px;
    padding: 12px;
    border-radius: 14px;
    background: rgba(11, 18, 34, 0.96);
    backdrop-filter: blur(22px);
    -webkit-backdrop-filter: blur(22px);
    border: 1px solid rgba(129, 140, 248, 0.32);
    box-shadow: 0 18px 48px rgba(0, 0, 0, 0.62);
    z-index: 70;
    display: flex;
    flex-direction: column;
    gap: 10px;
  }
  .dt-pop-left { left: 0; }
  .dt-pop-center { left: 50%; transform: translateX(-50%); }
  .dt-pop-right { right: 0; }
  .dt-drives-pop { width: 350px; }
  .dt-pulse-grid {
    display: grid;
    grid-template-columns: repeat(3, 1fr);
    gap: 6px;
  }
  .dt-pulse-stat {
    padding: 7px 8px;
    border-radius: 9px;
    background: rgba(15, 23, 42, 0.72);
    border: 1px solid rgba(148, 163, 184, 0.14);
    display: flex;
    flex-direction: column;
    gap: 2px;
  }
  .dt-pulse-stat span { font-size: 0.66rem; color: #94a3b8; text-transform: uppercase; letter-spacing: 0.05em; }
  .dt-pulse-stat strong { font-size: 0.8rem; color: #e2e8f0; }
  .dt-user-pop { width: 220px; padding: 8px; gap: 4px; }
  .dt-pop-head {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 8px;
  }
  .dt-pop-head strong {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    font-size: 0.84rem;
    color: #f8fafc;
  }
  .dt-pop-hacts { display: flex; gap: 5px; }
  .dt-pop-kicker {
    margin: 2px 0 0;
    font-size: 0.66rem;
    font-weight: 800;
    letter-spacing: 0.08em;
    color: #818cf8;
  }
  .dt-pop-sub, .dt-pop-empty {
    margin: 0;
    font-size: 0.78rem;
    color: #94a3b8;
    line-height: 1.4;
  }
  .dt-mini-btn {
    display: inline-flex;
    align-items: center;
    justify-content: center;
    gap: 5px;
    height: 26px;
    padding: 0 9px;
    border-radius: 7px;
    border: 1px solid rgba(148, 163, 184, 0.22);
    background: rgba(30, 41, 59, 0.75);
    color: #e2e8f0;
    font-size: 0.74rem;
    font-weight: 600;
    cursor: pointer;
  }
  .dt-mini-btn.accent {
    background: rgba(99, 102, 241, 0.24);
    border-color: rgba(129, 140, 248, 0.45);
    color: #e0e7ff;
  }
  .dt-mini-btn.danger {
    background: rgba(244, 63, 94, 0.16);
    border-color: rgba(244, 63, 94, 0.4);
    color: #fda4af;
  }
  .dt-mini-btn.full { width: 100%; height: 30px; }

  .dt-snap-list { display: flex; flex-direction: column; gap: 5px; }
  .dt-snap-btn {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 8px;
    padding: 8px 10px;
    border-radius: 9px;
    border: 1px solid rgba(148, 163, 184, 0.14);
    background: rgba(15, 23, 42, 0.7);
    color: #f1f5f9;
    cursor: pointer;
    text-align: left;
  }
  .dt-snap-btn:hover { border-color: rgba(129, 140, 248, 0.5); background: rgba(99, 102, 241, 0.16); }
  .dt-snap-btn strong { font-size: 0.8rem; }
  .dt-snap-btn span { font-size: 0.72rem; color: #94a3b8; }

  .dt-split-grid { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 5px; }
  .dt-split-item {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    padding: 7px 9px;
    border-radius: 8px;
    border: 1px solid rgba(148, 163, 184, 0.14);
    background: rgba(15, 23, 42, 0.65);
    color: #cbd5e1;
    font-size: 0.75rem;
    font-weight: 600;
    cursor: pointer;
  }
  .dt-split-item:hover { border-color: rgba(129, 140, 248, 0.45); color: #fff; }
  .dt-split-item.active { border-color: #6366f1; background: rgba(99, 102, 241, 0.24); color: #e0e7ff; }

  .dt-ev-list, .dt-dl-list, .dt-vol-list { display: flex; flex-direction: column; gap: 7px; max-height: 260px; overflow-y: auto; }
  .dt-ev-row { display: flex; flex-direction: column; gap: 2px; padding: 7px 9px; border-radius: 8px; background: rgba(15, 23, 42, 0.7); border: 1px solid rgba(148, 163, 184, 0.1); }
  .dt-ev-type { font-size: 0.68rem; font-weight: 700; color: #818cf8; }
  .dt-ev-msg { font-size: 0.75rem; color: #cbd5e1; overflow-wrap: anywhere; }

  .dt-dl-row, .dt-vol-row { display: flex; flex-direction: column; gap: 5px; padding: 8px 10px; border-radius: 9px; background: rgba(15, 23, 42, 0.7); border: 1px solid rgba(148, 163, 184, 0.12); }
  .dt-dl-top, .dt-vol-top { display: flex; align-items: center; gap: 7px; font-size: 0.78rem; }
  .dt-dl-name { flex: 1; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; color: #f1f5f9; font-weight: 600; }
  .dt-dl-pct, .dt-vol-free { margin-left: auto; font-size: 0.72rem; color: #94a3b8; font-weight: 600; }
  .dt-vol-dot { width: 7px; height: 7px; border-radius: 50%; background: #f43f5e; flex-shrink: 0; }
  .dt-vol-dot.on { background: #34d399; box-shadow: 0 0 6px rgba(52, 211, 153, 0.7); }
  .dt-vol-meta { display: flex; justify-content: space-between; align-items: center; gap: 8px; font-size: 0.7rem; color: #64748b; }
  .dt-vol-meta code { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; color: #94a3b8; }
  .dt-bar { height: 5px; border-radius: 999px; background: rgba(51, 65, 85, 0.75); overflow: hidden; }
  .dt-bar span { display: block; height: 100%; background: linear-gradient(90deg, #6366f1, #38bdf8); border-radius: 999px; }
  .dt-bar span.warn { background: linear-gradient(90deg, #f59e0b, #f43f5e); }
  .dt-cloud-note {
    display: flex; align-items: center; gap: 7px; padding: 7px 9px; border-radius: 8px;
    background: rgba(16, 185, 129, 0.12); border: 1px solid rgba(52, 211, 153, 0.3); color: #6ee7b7; font-size: 0.73rem;
  }
  .dt-cloud-note.warn { background: rgba(245, 158, 11, 0.12); border-color: rgba(251, 191, 36, 0.32); color: #fde68a; }
  .dt-state-chip { font-size: 0.7rem; font-weight: 700; padding: 2px 7px; border-radius: 999px; background: rgba(244, 63, 94, 0.18); color: #fda4af; }
  .dt-state-chip.ok { background: rgba(16, 185, 129, 0.18); color: #6ee7b7; }
  .dt-user-meta { padding: 6px 8px; border-bottom: 1px solid rgba(148, 163, 184, 0.12); margin-bottom: 2px; display: flex; flex-direction: column; }
  .dt-user-meta strong { font-size: 0.84rem; color: #f8fafc; }
  .dt-user-meta span { font-size: 0.7rem; color: #818cf8; }
  .dt-menu-row {
    display: flex; align-items: center; gap: 8px; width: 100%; padding: 7px 9px; border-radius: 8px;
    border: none; background: transparent; color: #cbd5e1; font-size: 0.78rem; font-weight: 600; cursor: pointer; text-align: left;
  }
  .dt-menu-row:hover { background: rgba(99, 102, 241, 0.16); color: #fff; }
  .dt-menu-row.danger:hover { background: rgba(244, 63, 94, 0.16); color: #fda4af; }
  .dt-ic-btn.active { background: rgba(99, 102, 241, 0.32); border-color: rgba(129, 140, 248, 0.65); color: #fff; }
  .dt-cc-pop { width: 286px; }
  .dt-cc-tiles { display: grid; grid-template-columns: 1fr 1fr; gap: 7px; }
  .dt-cc-tile {
    display: flex;
    align-items: center;
    gap: 8px;
    padding: 9px 10px;
    border-radius: 10px;
    border: 1px solid rgba(148, 163, 184, 0.16);
    background: rgba(15, 23, 42, 0.78);
    color: #cbd5e1;
    font-size: 0.74rem;
    font-weight: 600;
    cursor: pointer;
    text-align: left;
  }
  .dt-cc-tile:hover { border-color: rgba(129, 140, 248, 0.45); color: #fff; }
  .dt-cc-tile.on {
    background: rgba(99, 102, 241, 0.28);
    border-color: rgba(129, 140, 248, 0.65);
    color: #fff;
  }
  .dt-cc-slider {
    display: flex;
    flex-direction: column;
    gap: 4px;
    padding: 8px 10px;
    border-radius: 10px;
    background: rgba(15, 23, 42, 0.65);
    border: 1px solid rgba(148, 163, 184, 0.14);
  }
  .dt-cc-slider > div { display: flex; justify-content: space-between; font-size: 0.72rem; color: #cbd5e1; }
  .dt-cc-foot { display: flex; gap: 7px; justify-content: space-between; }
  .dt-cc-foot .dt-mini-btn { flex: 1; justify-content: center; }
</style>
