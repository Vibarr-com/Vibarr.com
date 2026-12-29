<script>
  import { onMount } from 'svelte';
  import { t } from '../../lib/i18n.svelte.js';
  import { RefreshCw, HardDrive, MemoryStick, Wrench, ArrowRight, AlertTriangle } from '@lucide/svelte';

  let { doctor = null, isOwner = false, onNavigate = null, onReloadDoctor, onNotice } = $props();

  let checkpointingWAL = $state(false);
  let drivesOverview = $state(null);
  let drivesLoading = $state(false);
  let drivesSeq = 0;

  const ACTION_ROUTES = {
    open_roots: { route: 'config-folders', label: 'Fix Folders' },
    open_indexers: { route: 'config-indexers', label: 'Open Indexers' },
    open_clients: { route: 'config-clients', label: 'Open Downloaders' },
    open_vpn: { route: 'config-vpn', label: 'Open VPN' },
    open_backups: { route: 'system-backups', label: 'Open Backups' },
    open_queue: { route: 'media-queue', label: 'Open Queue' },
    open_convert: { route: 'convert-queue', label: 'Open Convert' },
    open_cleanup: { route: 'guard-storage', label: 'Storage Cleanup' },
    open_storage: { route: 'guard-storage', label: 'Storage Cleanup' },
    open_general: { route: 'system-general', label: 'Open Settings' },
    open_settings: { route: 'system-general', label: 'Open Settings' },
  };

  async function loadDrivesOverview() {
    if (!isOwner) return;
    const seq = ++drivesSeq;
    drivesLoading = true;
    try {
      const res = await fetch('/api/v1/drives/overview');
      if (res.ok && seq === drivesSeq) {
        const data = await res.json();
        if (seq === drivesSeq) drivesOverview = data;
      }
    } catch {
      // Keep previous reading if a background refresh fails.
    } finally {
      if (seq === drivesSeq) drivesLoading = false;
    }
  }

  onMount(() => {
    if (isOwner) loadDrivesOverview();
  });

  async function handleReloadAll() {
    await Promise.all([
      Promise.resolve(onReloadDoctor?.()),
      loadDrivesOverview(),
    ]);
  }

  async function runWALCheckpoint() {
    checkpointingWAL = true;
    try {
      const res = await fetch('/api/v1/system/doctor/checkpoint', { method: 'POST' });
      if (res.ok) {
        onNotice?.(t('SQLite WAL journals checkpointed cleanly.'));
        await handleReloadAll();
      } else {
        onNotice?.(t('Could not run WAL checkpoint.'));
      }
    } catch {
      onNotice?.(t('Network error running WAL checkpoint.'));
    } finally {
      checkpointingWAL = false;
    }
  }

  function actionSpecFor(check) {
    if (!isOwner || !check?.action || check.status === 'ok') return null;
    if (check.action === 'checkpoint_wal') {
      return { kind: 'checkpoint', label: checkpointingWAL ? t('Compacting…') : t('Checkpoint WAL') };
    }
    const mapped = ACTION_ROUTES[check.action];
    if (mapped && onNavigate) {
      return { kind: 'nav', route: mapped.route, label: mapped.label };
    }
    return null;
  }

  function runCheckAction(spec) {
    if (!spec) return;
    if (spec.kind === 'checkpoint') {
      runWALCheckpoint();
    } else if (spec.kind === 'nav' && spec.route) {
      onNavigate?.(spec.route);
    }
  }

  function volumeRoleLabel(vol) {
    if (vol?.role === 'main' || vol?.is_main) return t('Primary');
    if (vol?.role === 'staging') return t('Staging');
    return t('Library');
  }

  let sortedDoctorChecks = $derived.by(() => {
    const rank = { error: 0, warn: 1, ok: 2 };
    return [...(doctor?.checks || [])].sort((a, b) => (rank[a.status] ?? 3) - (rank[b.status] ?? 3));
  });
</script>

{#if isOwner && (drivesOverview?.volumes?.length > 0 || drivesLoading)}
  <div class="v-card runway-card">
    <div class="card-head">
      <div>
        <h3 class="sec-title">{t('Storage Volumes & 30-Day Runway')}</h3>
        {#if drivesOverview?.forecast}
          {@const fc = drivesOverview.forecast}
          <p class="sec-sub tnum">
            {t('Daily burn rate')}: <strong>{Number(fc.avg_gb_per_day || 0).toFixed(1)} GB/{t('day')}</strong>
            {#if fc.imported_count > 0}
              · {fc.imported_count} {t('imports')} ({fc.window_days || 30}d)
            {/if}
          </p>
        {/if}
      </div>
      <div class="head-acts">
        {#if drivesOverview?.forecast?.est_days_to_full >= 0}
          {@const fcDays = drivesOverview.forecast.est_days_to_full}
          <span class="v-pill tnum" class:coral={fcDays < 14} class:gold={fcDays >= 14 && fcDays < 30} class:emerald={fcDays >= 30}>
            {#if fcDays < 14}<AlertTriangle size={12} />{/if}
            ~{fcDays} {t('days until full')}
          </span>
        {/if}
        {#if onNavigate}
          <button type="button" class="v-btn-ghost xs-act" onclick={() => onNavigate('config-folders')}>
            {t('Manage Folders')} <ArrowRight size={13} />
          </button>
        {/if}
      </div>
    </div>

    {#if drivesOverview?.volumes?.length > 0}
      <div class="vol-grid">
        {#each drivesOverview.volumes as vol (vol.id)}
          {@const usedPct = vol.total_gb > 0 ? Math.min(100, Math.max(0, Number(vol.used_pct ?? ((vol.used_gb / vol.total_gb) * 100)))) : 0}
          <div class="vol-item" class:unmounted={!vol.mounted}>
            <div class="vol-top">
              <div class="vol-title-row">
                <HardDrive size={15} class="vol-ic" />
                <strong>{vol.label || vol.id}</strong>
                <span class="vol-role">{volumeRoleLabel(vol)}</span>
              </div>
              <div class="vol-badges">
                {#if vol.mounted && typeof vol.est_days_to_full === 'number' && vol.est_days_to_full >= 0}
                  <span class="v-pill tnum" class:coral={vol.est_days_to_full < 14} class:gold={vol.est_days_to_full >= 14 && vol.est_days_to_full < 30}>
                    {#if vol.est_days_to_full < 14}<AlertTriangle size={11} />{/if}
                    ~{vol.est_days_to_full} {t('days until full')}
                  </span>
                {/if}
                <span class="v-pill" class:emerald={vol.mounted} class:coral={!vol.mounted}>
                  {vol.mounted ? t('Mounted') : t('Unmounted')}
                </span>
              </div>
            </div>

            {#if vol.path}
              <code class="vol-path">{vol.path}</code>
            {/if}

            {#if vol.mounted && vol.total_gb > 0}
              <div class="vol-bar" role="progressbar" aria-label={`${vol.label || vol.id}: ${usedPct.toFixed(0)}%`} aria-valuemin="0" aria-valuemax="100" aria-valuenow={Math.round(usedPct)}>
                <span
                  class="vol-bar-fill"
                  class:coral={usedPct >= 92 || vol.low_space_alert || (vol.est_days_to_full >= 0 && vol.est_days_to_full < 14)}
                  class:gold={usedPct >= 80 && usedPct < 92 && !vol.low_space_alert}
                  style="width: {usedPct.toFixed(1)}%"
                ></span>
              </div>
              <div class="vol-stats tnum">
                <span>{Number(vol.used_gb || 0).toFixed(1)} / {Number(vol.total_gb || 0).toFixed(1)} GB ({usedPct.toFixed(0)}%)</span>
                <strong>{Number(vol.free_gb || 0).toFixed(1)} GB {t('free')}</strong>
              </div>
            {:else if !vol.mounted}
              <p class="vol-offline">{t('Volume path is currently unavailable or not mounted.')}</p>
            {/if}
          </div>
        {/each}
      </div>
    {:else if drivesLoading}
      <p class="sec-sub">{t('Checking mounted storage volumes…')}</p>
    {/if}
  </div>
{/if}

<div class="v-card">
  <div class="card-head">
    <div>
      <h3 class="sec-title">{t('Storage & Database Health')}</h3>
    </div>
    <div style="display:flex; gap:8px; flex-wrap:wrap;">
      {#if isOwner}
        <button type="button" class="v-btn-ghost" disabled={checkpointingWAL} onclick={runWALCheckpoint}>
          <HardDrive size={14} /> {checkpointingWAL ? t('Compacting…') : t('Checkpoint WAL')}
        </button>
      {/if}
      <button type="button" class="v-btn-ghost" onclick={handleReloadAll}><RefreshCw size={14} /> {t('Re-run')}</button>
    </div>
  </div>
  {#if doctor}
    <p class="sec-sub tnum" style="margin-bottom: 14px;">
      {t('Platform:')} <strong>{doctor.os}/{doctor.arch}</strong> · {t('Config:')} <code>{doctor.config_dir}</code> · {t('Free Disk:')} <strong>{doctor.free_disk_gb?.toFixed(1)} GB</strong>
    </p>
    {#if typeof doctor.mem_sys_mb === 'number'}
      <div class="mem-strip tnum">
        <span class="mem-ic"><MemoryStick size={16} /></span>
        <strong class="mem-title">{t('Memory & Runtime')}</strong>
        <span class="mem-stat">{t('Heap in use')} <b>{doctor.mem_alloc_mb.toFixed(1)} MB</b></span>
        <span class="mem-stat">{t('Reserved from OS')} <b>{doctor.mem_sys_mb.toFixed(1)} MB</b></span>
        <span class="mem-stat">{t('Goroutines')} <b>{doctor.num_goroutines}</b></span>
        {#if doctor.mem_limit_mb > 0}
          <span class="mem-stat">{t('Soft limit')} <b>{doctor.mem_limit_mb.toFixed(0)} MB</b></span>
        {/if}
      </div>
    {/if}
    <ul class="reason-list">
      {#each sortedDoctorChecks as c}
        {@const spec = actionSpecFor(c)}
        <li class:is-warn={c.status === 'warn'} class:is-err={c.status === 'error'}>
          <span class="chk-copy"><strong>{c.name}</strong> — {c.detail}</span>
          <div class="chk-right">
            {#if spec}
              <button
                type="button"
                class={c.status === 'error' ? 'v-btn xs-act' : 'v-btn-ghost xs-act'}
                disabled={spec.kind === 'checkpoint' && checkpointingWAL}
                onclick={() => runCheckAction(spec)}
              >
                <Wrench size={12} /> {t(spec.label)}
              </button>
            {/if}
            <span class="v-pill" class:emerald={c.status === 'ok'} class:gold={c.status === 'warn'} class:coral={c.status === 'error'}>{c.status}</span>
          </div>
        </li>
      {/each}
    </ul>
  {/if}
</div>

<style>
  .runway-card { margin-bottom: 14px; display: flex; flex-direction: column; gap: 12px; }
  .sec-title { margin: 0; font-size: 1.02rem; font-weight: 700; color: #f8fafc; }
  .sec-sub { margin: 4px 0 0; color: var(--muted); font-size: 0.84rem; line-height: 1.45; }
  .card-head { display: flex; justify-content: space-between; align-items: center; gap: 10px; flex-wrap: wrap; }
  .head-acts { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
  .xs-act { height: 28px; padding: 0 10px; font-size: 0.75rem; display: inline-flex; align-items: center; gap: 5px; white-space: nowrap; }
  .vol-grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(260px, 1fr)); gap: 10px; }
  .vol-item {
    display: flex; flex-direction: column; gap: 8px; padding: 11px 13px; border-radius: 10px;
    background: var(--canvas); border: 1px solid var(--stroke);
  }
  .vol-item.unmounted { border-color: rgba(244, 63, 94, 0.35); background: rgba(244, 63, 94, 0.05); }
  .vol-top { display: flex; justify-content: space-between; align-items: center; gap: 8px; flex-wrap: wrap; }
  .vol-title-row { display: inline-flex; align-items: center; gap: 7px; min-width: 0; font-size: 0.86rem; color: #f8fafc; }
  :global(.vol-ic) { color: #818cf8; flex-shrink: 0; }
  .vol-role {
    font-size: 0.67rem; font-weight: 700; text-transform: uppercase; letter-spacing: 0.05em;
    padding: 2px 6px; border-radius: 999px; background: rgba(148, 163, 184, 0.14); color: #cbd5e1;
  }
  .vol-badges { display: inline-flex; align-items: center; gap: 6px; flex-wrap: wrap; }
  .vol-path {
    font-size: 0.73rem; color: #94a3b8; background: rgba(15, 23, 42, 0.6);
    padding: 2px 6px; border-radius: 5px; overflow: hidden; text-overflow: ellipsis; white-space: nowrap;
  }
  .vol-bar { height: 7px; border-radius: 999px; background: rgba(51, 65, 85, 0.72); overflow: hidden; }
  .vol-bar-fill {
    display: block; height: 100%; border-radius: 999px;
    background: linear-gradient(90deg, #6366f1, #34d399); transition: width 0.25s ease;
  }
  .vol-bar-fill.gold { background: linear-gradient(90deg, #f59e0b, #fbbf24); }
  .vol-bar-fill.coral { background: linear-gradient(90deg, #ef4444, #fb7185); }
  .vol-stats { display: flex; justify-content: space-between; align-items: center; gap: 8px; font-size: 0.76rem; color: #94a3b8; }
  .vol-stats strong { color: #e2e8f0; }
  .vol-offline { margin: 0; font-size: 0.76rem; color: #fda4af; }
  .mem-strip {
    display: flex; align-items: center; gap: 10px; flex-wrap: wrap; margin-bottom: 14px;
    padding: 11px 14px; border-radius: 11px;
    background: rgba(16, 185, 129, 0.07); border: 1px solid rgba(16, 185, 129, 0.24);
  }
  .mem-ic {
    display: grid; place-items: center; width: 30px; height: 30px; border-radius: 9px;
    background: rgba(16, 185, 129, 0.16); color: #6ee7b7;
  }
  .mem-title { font-size: 0.86rem; color: #f8fafc; margin-right: 4px; }
  .mem-stat { font-size: 0.78rem; color: #94a3b8; }
  .mem-stat b { color: #e2e8f0; font-weight: 700; }
  .reason-list { list-style: none; padding: 0; margin: 0; display: flex; flex-direction: column; gap: 7px; }
  .reason-list li {
    display: flex; justify-content: space-between; align-items: center; gap: 10px;
    padding: 8px 11px; border-radius: 9px; background: var(--canvas); border: 1px solid var(--stroke); font-size: 0.83rem;
  }
  .reason-list li.is-warn { border-color: rgba(245, 158, 11, 0.32); }
  .reason-list li.is-err { border-color: rgba(244, 63, 94, 0.38); }
  .chk-copy { flex: 1; min-width: 0; }
  .chk-right { display: inline-flex; align-items: center; gap: 8px; flex-shrink: 0; flex-wrap: wrap; justify-content: flex-end; }
</style>
