<script module>
  import { t, tf } from '../../lib/i18n.svelte.js';

  /** A confirming click this soon after arming is the second half of a double-click. */
  export const DELETE_CONFIRM_DELAY_MS = 700;

  /**
   * What a click on a row's Delete button does: arm it, ignore it, or delete.
   *
   * @param {{ armedID: string, armedAt: number, id: string, now: number }} click
   * @returns {'arm' | 'wait' | 'delete'}
   */
  export function deleteClickStep({ armedID, armedAt, id, now }) {
    if (armedID !== id) return 'arm';
    return now - armedAt < DELETE_CONFIRM_DELAY_MS ? 'wait' : 'delete';
  }

  /** The most items the server accepts in one cleanup request. */
  export const CLEANUP_CHUNK = 50;

  /**
   * Clean up any number of items, stopping at the first request the server refuses.
   *
   * @param {string[]} ids
   * @param {string} mode
   * @param {(url: string, init: any) => Promise<any>} post
   */
  export async function cleanupInChunks(ids, mode, post) {
    const total = { acted: 0, freed: 0, skipped: 0, error: '' };
    for (let i = 0; i < ids.length; i += CLEANUP_CHUNK) {
      let res;
      try {
        res = await post('/api/v1/downloads/staging-cleanup', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ ids: ids.slice(i, i + CLEANUP_CHUNK), dry_run: false, mode }),
        });
      } catch {
        total.error = t('Network error running staging cleanup.');
        break;
      }
      const d = await res.json().catch(() => ({}));
      if (!res.ok) {
        total.error = d.detail || tf('Cleanup refused (HTTP {status}).', { status: res.status });
        break;
      }
      total.acted += d.acted_count || 0;
      total.freed += d.freed_bytes || 0;
      total.skipped += d.skipped || 0;
    }
    return total;
  }
</script>

<script>
  import { AlertTriangle, Check, HardDrive, RefreshCw, Trash2 } from '@lucide/svelte';
  import { fmtBytesHuman } from './format.js';

  let { stagingReport = null, stagingLoading = false, loadStagingHealth, onNotice } = $props();

  let stagingBusyID = $state('');
  let confirmDeleteFindingID = $state('');
  let confirmDeleteArmedAt = 0;

  function findingKindLabel(kind) {
    const map = {
      stuck_unpack: t('Stuck Unpack'),
      failed_unpack: t('Failed Unpack'),
      encrypted_archive: t('Password-Protected Archive'),
      missing_volumes: t('Missing Archive Volumes'),
      unextracted_archive: t('Unextracted Archive'),
      corrupt_media: t('Corrupted Media'),
      tiny_media: t('Tiny Video'),
      stale_partial: t('Stale Partial File'),
    };
    return map[kind] || kind;
  }

  async function runStagingCleanup(ids, mode = 'trash') {
    if (!ids?.length || stagingBusyID) return;
    if (mode === 'delete' && ids.length === 1) {
      const step = deleteClickStep({ armedID: confirmDeleteFindingID, armedAt: confirmDeleteArmedAt, id: ids[0], now: Date.now() });
      if (step === 'wait') return;
      if (step === 'arm') {
        const armedAt = Date.now();
        confirmDeleteFindingID = ids[0];
        confirmDeleteArmedAt = armedAt;
        setTimeout(() => {
          if (confirmDeleteFindingID === ids[0] && confirmDeleteArmedAt === armedAt) confirmDeleteFindingID = '';
        }, 5000);
        return;
      }
    }
    confirmDeleteFindingID = '';
    stagingBusyID = ids.length === 1 ? ids[0] : '__bulk__';
    try {
      const done = await cleanupInChunks(ids, mode, fetch);
      const notes = [];
      if (done.acted || done.skipped || !done.error) {
        const counts = { n: done.acted, size: fmtBytesHuman(done.freed) };
        notes.push(mode === 'delete' ? tf('Permanently deleted: {n}. Freed: {size}.', counts) : tf('Moved to trash: {n}. Freed: {size}.', counts));
        if (done.skipped) notes.push(tf('Skipped: {n}.', { n: done.skipped }));
      }
      if (done.error) notes.push(done.error);
      onNotice?.(notes.join(' '));
      if (done.acted || !done.error) await loadStagingHealth(true);
    } finally {
      stagingBusyID = '';
    }
  }
</script>

<div class="v-card">
  <div class="staging-head">
    <div>
      <h3 class="sec-title">Archive Health &amp; Staging Cleanup</h3>
      <p class="sec-sub">Detects stuck <code>_UNPACK_</code> / <code>_FAILED_</code> folders, password-protected RAR/ZIP/7z archives, missing split volumes, and truncated or fake video files before they corrupt your library.</p>
    </div>
    <div class="staging-head-acts">
      <button type="button" class="v-btn-ghost xs-q" disabled={stagingLoading} onclick={() => loadStagingHealth()}>
        <RefreshCw size={13} class={stagingLoading ? 'spin' : ''} /> {stagingLoading ? 'Scanning…' : 'Scan Staging'}
      </button>
      {#if (stagingReport?.cleanable_count || 0) > 1 && !stagingReport?.cleanup_blocked}
        <button
          type="button"
          class="v-btn xs-q"
          disabled={!!stagingBusyID}
          onclick={() => runStagingCleanup(stagingReport.findings.filter(f => f.cleanable).map(f => f.id), 'trash')}
        >
          <Trash2 size={13} /> {tf('Move All Safe ({n}) to Trash', { n: stagingReport.cleanable_count })}
        </button>
      {/if}
    </div>
  </div>

  {#if stagingReport?.cleanup_blocked}
    <div class="warn-box" style="margin-top:12px;">
      <AlertTriangle size={15} />
      <span>{stagingReport.block_reason || 'Cleanup is paused until all download clients respond.'}</span>
    </div>
  {/if}

  {#if stagingReport && !stagingReport.configured}
    <div class="empty-inline">
      <HardDrive size={18} />
      <span>{t('Set a staging folder in Settings → Root Folders & Paths to turn on unpacking and archive health checks.')}</span>
    </div>
  {:else if !stagingReport || (stagingReport.findings || []).length === 0}
    <div class="empty-inline">
      <Check size={18} />
      <span>{t('Staging directory is clean — no stuck unpacks, encrypted archives, missing volumes, or corrupted video files found.')}{stagingReport?.trash_bytes > 0 ? ` ${tf('The .vibarr-trash folder holds {size}, emptied after 7 days.', { size: fmtBytesHuman(stagingReport.trash_bytes) })}` : ''}</span>
    </div>
  {:else}
    <div class="staging-summary tnum">
      <span><strong>{stagingReport.findings.length}</strong> issue(s)</span>
      <span>· <strong>{fmtBytesHuman(stagingReport.cleanable_bytes)}</strong> safely reclaimable</span>
      {#if stagingReport.trash_bytes > 0}
        <span>· <strong>{fmtBytesHuman(stagingReport.trash_bytes)}</strong> in undoable <code>.vibarr-trash</code></span>
      {/if}
      {#if stagingReport.truncated}
        <span class="v-pill amber">Scan limit reached (partial view)</span>
      {/if}
    </div>

    <div class="live-list">
      {#each stagingReport.findings as f (f.id)}
        {@const busy = stagingBusyID === f.id || stagingBusyID === '__bulk__'}
        <div class="live-row" class:failed-row={f.severity === 'error'}>
          <div class="live-top">
            <div class="live-title-wrap">
              <strong class="dl-title mono-sm">{f.rel_path}</strong>
              <span class="item-meta">
                {fmtBytesHuman(f.size_bytes)} · {f.age_hours > 0 ? tf('{n}h old', { n: f.age_hours }) : t('recent')} · <span class:err-reason={f.severity === 'error'}>{f.detail}</span>
              </span>
              {#if !f.cleanable && f.skip_reason}
                <span class="item-meta">{t('Protected')}: {f.skip_reason}</span>
              {/if}
            </div>
            <div class="live-pills">
              <span class="v-pill" class:coral={f.severity === 'error'} class:amber={f.severity !== 'error'}>{findingKindLabel(f.kind)}</span>
              {#if f.active}
                <span class="v-pill indigo">Active Transfer</span>
              {:else if f.cleanable && !stagingReport.cleanup_blocked}
                <button type="button" class="v-btn-ghost xs-q" disabled={busy} onclick={() => runStagingCleanup([f.id], 'trash')}>
                  <Trash2 size={12} /> Move to Trash
                </button>
                <button
                  type="button"
                  class="v-btn-danger xs-q"
                  disabled={busy}
                  onclick={() => runStagingCleanup([f.id], 'delete')}
                >
                  <Trash2 size={12} /> {confirmDeleteFindingID === f.id ? 'Confirm Permanent Delete' : 'Delete'}
                </button>
              {/if}
            </div>
          </div>
        </div>
      {/each}
    </div>
  {/if}
</div>

<style>
  .sec-title { margin: 0; font-size: 1.06rem; font-weight: 700; }
  .sec-sub { margin: 4px 0 0; color: var(--muted); font-size: 0.85rem; }
  .item-meta { display: block; font-size: 0.78rem; color: var(--muted); margin-top: 3px; }
  .xs-q { padding: 4px 9px; font-size: 0.74rem; height: auto; }
  .empty-inline { margin-top: 14px; display: flex; align-items: center; gap: 10px; padding: 14px; border-radius: 10px; background: rgba(15, 23, 42, 0.6); border: 1px dashed var(--stroke); color: var(--muted); font-size: 0.85rem; }
  .warn-box { display: flex; align-items: center; gap: 8px; padding: 11px 14px; border-radius: 10px; background: rgba(245, 158, 11, 0.12); border: 1px solid rgba(245, 158, 11, 0.35); color: #fde68a; font-size: 0.84rem; }
  .staging-head { display: flex; justify-content: space-between; align-items: flex-start; gap: 12px; flex-wrap: wrap; }
  .staging-head-acts { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
  .staging-summary { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; margin-top: 12px; font-size: 0.82rem; color: #cbd5e1; }

  .live-list { display: flex; flex-direction: column; gap: 12px; margin-top: 14px; }
  .live-row { padding: 13px 15px; border-radius: 10px; background: rgba(15, 23, 42, 0.68); border: 1px solid var(--stroke); display: flex; flex-direction: column; gap: 9px; }
  .live-row.failed-row { border-color: rgba(244, 63, 94, 0.35); }
  .live-top { display: flex; justify-content: space-between; align-items: flex-start; gap: 12px; flex-wrap: wrap; }
  .live-title-wrap { min-width: 0; flex: 1; }
  .dl-title { overflow-wrap: anywhere; word-break: break-word; font-size: 0.9rem; }
  .err-reason { color: #fda4af; font-weight: 600; }
  .live-pills { display: flex; gap: 6px; flex-wrap: wrap; align-items: center; }
  .mono-sm { font-family: ui-monospace, SFMono-Regular, monospace; font-size: 0.83rem; }
  @media (max-width: 640px) {
    .live-title-wrap { flex: 1 1 0; }
    .live-pills { flex-basis: 100%; }
  }
</style>
