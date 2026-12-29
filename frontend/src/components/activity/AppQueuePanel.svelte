<script>
  import { t, fmtNum, tf } from '../../lib/i18n.svelte.js';
  import { AlertTriangle } from '@lucide/svelte';
  import { formatSpeed, fmtSizeMB } from './format.js';

  let { appQueueItems = [], appQueueSummary, appQueueErrors = [], speedInBits = false } = $props();

  const fmtSpeed = (kbps) => formatSpeed(kbps, speedInBits);
</script>

<div class="v-card">
  <div class="card-head">
    <div>
      <p class="v-kicker">{t('CONNECTED APPS QUEUE')}</p>
      <h3 class="sec-title">{t('Sonarr & Radarr Live Queue')}</h3>
      <p class="sec-sub">{t('Side-by-side status of what Sonarr/Radarr see vs. your download client.')}</p>
    </div>
    <div class="live-pills">
      <span class="v-pill tnum">{appQueueSummary.app_queue_count} {t('tracked')}</span>
      {#if appQueueSummary.matched_count > 0}
        <span class="v-pill emerald tnum">{appQueueSummary.matched_count} {t('synced with downloader')}</span>
      {/if}
      {#if appQueueSummary.warning_count > 0}
        <span class="v-pill coral tnum">{appQueueSummary.warning_count} {t('warnings')}</span>
      {/if}
    </div>
  </div>
  {#if appQueueErrors.length > 0}
    <div class="warn-box" style="margin-top: 10px;"><AlertTriangle size={14} /> <span>{appQueueErrors.join(' · ')}</span></div>
  {/if}
  {#if appQueueItems.length > 0}
    <div class="live-list">
      {#each appQueueItems as ai (ai.app_id + ':' + ai.queue_id)}
        <div class="live-row" class:stalled-row={ai.tracked_status === 'warning' || ai.tracked_status === 'error'}>
          <div class="live-top">
            <div class="live-title-wrap">
              <div class="dl-title-line">
                <span class="cat-chip">{ai.app_name}</span>
                <strong class="dl-title">
                  {#if ai.media_title}{ai.media_title}{#if ai.season > 0} S{String(ai.season).padStart(2, '0')}E{String(ai.episode).padStart(2, '0')}{/if} — {/if}{ai.title}
                </strong>
              </div>
              <span class="item-meta tnum dl-meta-row">
                <span>{ai.download_client || ai.protocol.toUpperCase()}</span>
                <span>{tf('{left} left of {size}', { left: fmtSizeMB(ai.remaining_mb), size: fmtSizeMB(ai.size_mb) })}</span>
                {#if ai.downloader_speed_kbps > 0}<span class="spd-chip">{fmtSpeed(ai.downloader_speed_kbps)}</span>{/if}
                {#if ai.time_left}<span>{tf('ETA {time}', { time: ai.time_left })}</span>{/if}
              </span>
            </div>
            <div class="live-pills">
              {#if ai.downloader_matched}
                <span class="v-pill emerald">{t('Synced')} · {ai.downloader_client} ({ai.downloader_state})</span>
              {:else}
                <span class="v-pill amber">{t('App only')}</span>
              {/if}
              <span
                class="v-pill"
                class:coral={ai.tracked_status === 'warning' || ai.tracked_status === 'error'}
                class:amber={ai.status === 'paused'}
                class:emerald={ai.tracked_status === 'ok' && ai.status !== 'paused'}
              >
                {ai.tracked_state || ai.status}
              </span>
              <span class="v-pill tnum">{fmtNum(ai.progress_pct, 1)}%</span>
            </div>
          </div>
          <div class="prog-track">
            <div
              class="prog-fill"
              class:stalled={ai.tracked_status === 'warning' || ai.tracked_status === 'error'}
              class:paused={ai.status === 'paused'}
              style:width={`${Math.min(100, Math.max(0, ai.progress_pct))}%`}
            ></div>
          </div>
          {#if ai.status_messages?.length > 0}
            <div class="stall-note"><AlertTriangle size={12} /> {ai.status_messages.join(' · ')}</div>
          {/if}
        </div>
      {/each}
    </div>
  {/if}
</div>

<style>
  .sec-title { margin: 0; font-size: 1.06rem; font-weight: 700; }
  .sec-sub { margin: 4px 0 0; color: var(--muted); font-size: 0.85rem; }
  .card-head { display: flex; justify-content: space-between; align-items: flex-start; gap: 10px; }
  .item-meta { display: block; font-size: 0.78rem; color: var(--muted); margin-top: 3px; }
  .warn-box { display: flex; align-items: center; gap: 8px; padding: 11px 14px; border-radius: 10px; background: rgba(245, 158, 11, 0.12); border: 1px solid rgba(245, 158, 11, 0.35); color: #fde68a; font-size: 0.84rem; }

  .live-list { display: flex; flex-direction: column; gap: 12px; margin-top: 14px; }
  .live-row { padding: 13px 15px; border-radius: 10px; background: rgba(15, 23, 42, 0.68); border: 1px solid var(--stroke); display: flex; flex-direction: column; gap: 9px; }
  .live-row.stalled-row { border-color: rgba(244, 63, 94, 0.35); }
  .live-top { display: flex; justify-content: space-between; align-items: flex-start; gap: 12px; flex-wrap: wrap; }
  .live-title-wrap { min-width: 0; flex: 1; }
  .dl-title-line { display: flex; align-items: baseline; gap: 7px; }
  .dl-title { overflow-wrap: anywhere; word-break: break-word; font-size: 0.9rem; }
  .dl-meta-row { display: inline-flex; align-items: center; gap: 7px; flex-wrap: wrap; }
  .cat-chip { padding: 1px 6px; border-radius: 5px; background: rgba(99, 102, 241, 0.16); color: #c7d2fe; font-size: 0.7rem; font-weight: 600; }
  .spd-chip { color: #a5b4fc; font-weight: 700; }
  .stall-note { display: inline-flex; align-items: center; gap: 6px; font-size: 0.76rem; color: #fda4af; }
  .live-pills { display: flex; gap: 6px; flex-wrap: wrap; align-items: center; }
  .prog-track { height: 7px; border-radius: 999px; background: rgba(51, 65, 85, 0.7); overflow: hidden; }
  .prog-fill { height: 100%; border-radius: 999px; background: linear-gradient(90deg, #6366f1, #818cf8); transition: width 0.3s ease; }
  .prog-fill.paused { background: linear-gradient(90deg, #d97706, #fbbf24); }
  .prog-fill.stalled { background: linear-gradient(90deg, #ef4444, #f59e0b); }
  @media (max-width: 640px) {
    .live-title-wrap { flex: 1 1 0; }
    .live-pills { flex-basis: 100%; }
  }
</style>
