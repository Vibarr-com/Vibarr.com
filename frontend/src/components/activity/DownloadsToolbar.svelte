<script>
  import { t, fmtNum } from '../../lib/i18n.svelte.js';
  import { Activity, Ellipsis, Gauge, HardDrive, Pause, Play, RefreshCw } from '@lucide/svelte';
  import { formatSpeed, fmtSizeMB, fmtETA, allDownloadsPaused } from './format.js';

  let {
    liveStats,
    liveTorrentsEnabled = false,
    liveFreeDiskGB = -1,
    diskSpaceWarning = false,
    isOwner = false,
    polling = false,
    speedInBits = $bindable(),
    autoRefresh = $bindable(),
    speedPreset = $bindable(),
    customSpeedMB = $bindable(),
    speedBusy = false,
    bulkBusy = false,
    confirmBulkAction = '',
    onRefreshLive,
    applySpeedLimit,
    runBulkControl,
  } = $props();

  const fmtSpeed = (kbps) => formatSpeed(kbps, speedInBits);

  const isAllPaused = $derived(allDownloadsPaused(liveStats));
  const isDownloading = $derived((liveStats?.downloading_count || 0) > 0 || (liveStats?.total_download_kbps || 0) > 0);

  function onSpeedPresetChange(e) {
    const v = e.currentTarget.value;
    speedPreset = v;
    if (v !== 'custom') {
      applySpeedLimit(Number(v));
    }
  }

  // Narrow screens fold the speed limit, auto-refresh and free space into a small "More" panel.
  let moreOpen = $state(false);
  let barEl = $state(null);
  function onWindowPointer(e) {
    if (moreOpen && barEl && !barEl.contains(e.target)) moreOpen = false;
  }
  function onWindowKey(e) {
    if (moreOpen && e.key === 'Escape') {
      moreOpen = false;
      barEl?.querySelector('.dl-more-btn')?.focus();
    }
  }

  function onToggleGlobalPause() {
    runBulkControl(isAllPaused ? 'resume_all' : 'pause_all');
  }
</script>

<svelte:window onpointerdown={onWindowPointer} onkeydown={onWindowKey} />

<div class="dl-bar-right" bind:this={barEl}>
    <!-- Live Status & Speed Capsule -->
    <div class="dl-capsule">
      {#if isOwner}
        <button
          type="button"
          class="dl-ring-btn"
          class:live={isDownloading}
          class:paused={isAllPaused}
          class:confirm={confirmBulkAction === 'pause_all' || confirmBulkAction === 'resume_all'}
          disabled={bulkBusy}
          onclick={onToggleGlobalPause}
          title={confirmBulkAction === 'pause_all'
            ? t('Click again to pause all downloads')
            : confirmBulkAction === 'resume_all'
              ? t('Click again to resume all downloads')
              : isAllPaused
                ? t('Resume all downloads')
                : t('Pause all downloads')}
          aria-label={isAllPaused ? t('Resume all downloads') : t('Pause all downloads')}
        >
          {#if isAllPaused}
            <Play size={13} />
          {:else}
            <Pause size={13} />
          {/if}
        </button>
      {/if}

      <button
        type="button"
        class="dl-speed-btn tnum"
        title={t('Click to toggle MB/s vs Mbps')}
        onclick={() => (speedInBits = !speedInBits)}
      >
        <span class="dl-spd-down" class:active={isDownloading}>
          {isDownloading ? fmtSpeed(liveStats.total_download_kbps) : (liveStats?.unpacking_count || 0) > 0 ? t('Unpacking') : t('Idle')}
        </span>
        {#if liveTorrentsEnabled && (liveStats.total_upload_kbps || 0) > 0}
          <span class="dl-spd-up">↑ {fmtSpeed(liveStats.total_upload_kbps)}</span>
        {/if}
      </button>

      {#if (liveStats.total_remaining_mb || 0) > 0}
        <span class="dl-cap-sep" aria-hidden="true"></span>
        <span class="dl-cap-meta tnum" title={t('Remaining queue size and ETA')}>
          {fmtSizeMB(liveStats.total_remaining_mb)} · {fmtETA(liveStats.overall_eta_s)}
        </span>
      {/if}

      {#if liveFreeDiskGB >= 0}
        <span class="dl-cap-sep dl-disk-sep hide-sm" aria-hidden="true"></span>
        <span class="dl-cap-disk hide-sm tnum" class:warn={diskSpaceWarning} title={t('Free staging disk space')}>
          <HardDrive size={12} /> {fmtNum(liveFreeDiskGB, 1)} GB
        </span>
      {/if}
    </div>

    <div class="dl-more" class:open={moreOpen} id="dl-more-panel">
    {#if liveFreeDiskGB >= 0}
      <span class="dl-more-disk tnum" class:warn={diskSpaceWarning}>
        <HardDrive size={13} /> {t('Free space')}: {fmtNum(liveFreeDiskGB, 1)} GB
      </span>
    {/if}
    {#if isOwner}
      <div class="dl-limit-wrap">
        <Gauge size={13} class="dl-limit-ic" />
        <select
          id="dl-app-speed-limit"
          name="dl_app_speed_limit"
          aria-label={t('Global download speed limit')}
          class="dl-limit-sel"
          value={speedPreset}
          disabled={speedBusy}
          onchange={onSpeedPresetChange}
        >
          <option value="0">{t('Limit: Unlimited')}</option>
          <option value="5120">{t('Limit: 5 MB/s')}</option>
          <option value="10240">{t('Limit: 10 MB/s')}</option>
          <option value="25600">{t('Limit: 25 MB/s')}</option>
          <option value="51200">{t('Limit: 50 MB/s')}</option>
          <option value="102400">{t('Limit: 100 MB/s')}</option>
          <option value="custom">{t('Limit: Custom…')}</option>
        </select>
        {#if speedPreset === 'custom'}
          <input
            id="dl-app-speed-custom"
            name="dl_app_speed_custom"
            type="number"
            min="1"
            max="10000"
            class="dl-limit-custom"
            aria-label={t('Custom speed limit in MB/s')}
            bind:value={customSpeedMB}
          />
          <button
            type="button"
            class="dl-mini-btn"
            disabled={speedBusy}
            onclick={() => applySpeedLimit(Math.max(1, Number(customSpeedMB) || 1) * 1024)}
          >
            {t('Set')}
          </button>
        {/if}
      </div>
    {/if}

    <label class="dl-live-chip" title={t('Auto-refresh live queue every 3 seconds')}>
      <input id="dl-app-autorefresh" name="dl_app_autorefresh" type="checkbox" bind:checked={autoRefresh} />
      <Activity size={12} class={autoRefresh ? 'dl-live-dot on' : 'dl-live-dot'} />
      <span class="dl-3s">3s</span>
      <span class="dl-more-lbl">{t('Auto-refresh live queue every 3 seconds')}</span>
    </label>
    </div>

    <button
      type="button"
      class="dl-more-btn"
      aria-label={t('More controls')}
      title={t('More controls')}
      aria-expanded={moreOpen}
      aria-controls="dl-more-panel"
      onclick={() => (moreOpen = !moreOpen)}
    >
      <Ellipsis size={16} />
    </button>

    <button
      type="button"
      class="dl-icon-btn"
      disabled={polling}
      onclick={() => onRefreshLive?.()}
      title={t('Refresh live queue')}
      aria-label={t('Refresh live queue')}
    >
      <RefreshCw size={14} class={polling ? 'spin' : ''} />
    </button>
  </div>

<style>
  .dl-bar-right {
    position: relative;
    display: flex;
    align-items: center;
    gap: 8px;
    flex-shrink: 0;
  }
  .dl-capsule {
    display: inline-flex;
    align-items: center;
    gap: 9px;
    height: 34px;
    padding: 0 12px 0 4px;
    border-radius: 999px;
    background: rgba(15, 23, 42, 0.86);
    border: 1px solid rgba(148, 163, 184, 0.18);
    box-shadow: inset 0 1px 0 rgba(255, 255, 255, 0.04);
  }
  .dl-ring-btn {
    width: 26px;
    height: 26px;
    border-radius: 50%;
    border: 1px solid rgba(148, 163, 184, 0.28);
    background: rgba(30, 41, 59, 0.9);
    color: #cbd5e1;
    display: grid;
    place-items: center;
    cursor: pointer;
    transition: all 0.15s ease;
  }
  .dl-ring-btn.live {
    border-color: rgba(52, 211, 153, 0.7);
    background: rgba(16, 185, 129, 0.2);
    color: #6ee7b7;
  }
  .dl-ring-btn.paused {
    border-color: rgba(245, 158, 11, 0.7);
    background: rgba(245, 158, 11, 0.2);
    color: #fcd34d;
  }
  .dl-ring-btn.confirm {
    border-color: #f59e0b;
    background: rgba(245, 158, 11, 0.35);
    color: #fff;
  }
  .dl-ring-btn:hover:not(:disabled) {
    filter: brightness(1.15);
  }
  .dl-speed-btn {
    display: inline-flex;
    align-items: center;
    gap: 8px;
    border: none;
    background: transparent;
    padding: 0;
    cursor: pointer;
    font-size: 0.88rem;
    font-weight: 700;
  }
  .dl-spd-down { color: #94a3b8; }
  .dl-spd-down.active { color: #a5b4fc; }
  .dl-spd-up { color: #6ee7b7; font-size: 0.82rem; }
  .dl-cap-sep {
    width: 1px;
    height: 16px;
    background: rgba(148, 163, 184, 0.24);
  }
  .dl-cap-meta {
    font-size: 0.84rem;
    color: #e2e8f0;
    font-weight: 600;
  }
  .dl-cap-disk {
    display: inline-flex;
    align-items: center;
    gap: 5px;
    font-size: 0.84rem;
    color: #cbd5e1;
    font-weight: 600;
  }
  .dl-cap-disk.warn { color: #fcd34d; }

  .dl-limit-wrap {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    height: 36px;
    padding: 0 9px;
    border-radius: 9px;
    background: rgba(15, 23, 42, 0.8);
    border: 1px solid rgba(148, 163, 184, 0.2);
  }
  :global(.dl-limit-ic) { color: #818cf8; flex-shrink: 0; }
  .dl-limit-sel {
    height: 30px;
    border: none;
    background: transparent;
    color: #f1f5f9;
    font-size: 0.84rem;
    font-weight: 600;
    cursor: pointer;
    outline: none;
  }
  .dl-limit-sel option { background: #0f172a; color: #f8fafc; }
  .dl-limit-custom {
    width: 64px;
    height: 28px;
    padding: 0 7px;
    border-radius: 6px;
    border: 1px solid rgba(148, 163, 184, 0.28);
    background: rgba(2, 6, 23, 0.78);
    color: #f8fafc;
    font-size: 0.82rem;
  }
  .dl-mini-btn {
    height: 28px;
    padding: 0 9px;
    border-radius: 6px;
    border: 1px solid rgba(129, 140, 248, 0.5);
    background: rgba(99, 102, 241, 0.22);
    color: #e0e7ff;
    font-size: 0.8rem;
    font-weight: 600;
    cursor: pointer;
  }
  .dl-live-chip {
    display: inline-flex;
    align-items: center;
    gap: 5px;
    height: 36px;
    padding: 0 10px;
    border-radius: 9px;
    background: rgba(15, 23, 42, 0.8);
    border: 1px solid rgba(148, 163, 184, 0.2);
    color: #cbd5e1;
    font-size: 0.82rem;
    font-weight: 700;
    cursor: pointer;
  }
  .dl-live-chip input { position: absolute; opacity: 0; width: 1px; height: 1px; pointer-events: none; }
  :global(.dl-live-dot) { color: #64748b; }
  :global(.dl-live-dot.on) { color: #34d399; }
  .dl-icon-btn {
    width: 36px;
    height: 36px;
    border-radius: 9px;
    border: 1px solid rgba(148, 163, 184, 0.22);
    background: rgba(15, 23, 42, 0.8);
    color: #e2e8f0;
    display: grid;
    place-items: center;
    cursor: pointer;
  }
  .dl-icon-btn:hover:not(:disabled) {
    border-color: #818cf8;
    color: #fff;
  }
  :global(.spin) { animation: dlspin 0.9s linear infinite; }
  @keyframes dlspin { to { transform: rotate(360deg); } }

  .dl-more { display: contents; }
  .dl-more-disk, .dl-more-lbl, .dl-more-btn { display: none; }
  .dl-more-btn {
    width: 36px;
    height: 36px;
    border-radius: 9px;
    border: 1px solid rgba(148, 163, 184, 0.22);
    background: rgba(15, 23, 42, 0.8);
    color: #e2e8f0;
    place-items: center;
    cursor: pointer;
  }
  .dl-more-btn[aria-expanded='true'] { border-color: #818cf8; color: #fff; }

  @media (max-width: 1120px) {
    .dl-more-btn { display: grid; }
    .dl-more { display: none; }
    .dl-more.open {
      position: absolute;
      top: calc(100% + 8px);
      right: 0;
      z-index: 40;
      display: flex;
      flex-direction: column;
      align-items: stretch;
      gap: 8px;
      width: max-content;
      max-width: calc(100vw - 24px);
      padding: 10px;
      border-radius: 12px;
      background: rgba(11, 18, 32, 0.98);
      border: 1px solid rgba(129, 140, 248, 0.35);
      box-shadow: 0 16px 40px rgba(0, 0, 0, 0.6);
    }
    .dl-more.open .dl-more-disk {
      display: inline-flex; align-items: center; gap: 6px;
      padding: 0 4px; color: #cbd5e1; font-size: 0.84rem; font-weight: 600;
    }
    .dl-more.open .dl-more-disk.warn { color: #fcd34d; }
    .dl-more.open .dl-more-lbl { display: inline; font-weight: 600; }
    .dl-more.open .dl-3s { display: none; }
  }
  @media (max-width: 768px) {
    .hide-sm { display: none; }
  }
  /* Touch screens: every control in the bar is at least 40 px. */
  @media (pointer: coarse) {
    .dl-capsule { height: 44px; padding: 0 12px 0 2px; }
    .dl-ring-btn { width: 40px; height: 40px; }
    .dl-speed-btn { min-height: 40px; min-width: 40px; justify-content: center; }
    .dl-icon-btn, .dl-more-btn { width: 40px; height: 40px; }
    .dl-limit-wrap, .dl-live-chip { height: 40px; }
    .dl-limit-sel, .dl-limit-custom, .dl-mini-btn { height: 40px; }
  }
</style>
