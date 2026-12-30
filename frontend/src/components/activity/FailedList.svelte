<script>
  import { t } from '../../lib/i18n.svelte.js';
  import { Ban, Check, Trash2 } from '@lucide/svelte';
  import { itemKey, isPlainExplanation, failureHeadline } from './format.js';

  let {
    filteredFailed = [],
    pageItems = [],
    dlSearch = '',
    rowBusy = {},
    isOwner = false,
    controlItem,
    pager,
    noMatches,
  } = $props();
</script>

<section class="ft-wrap">
  {#if filteredFailed.length === 0}
    {#if dlSearch.trim()}
      {@render noMatches()}
    {:else}
      <div class="ft-empty">
        <Check size={20} />
        <span>{t('No failed or corrupted downloads reported by your clients.')}</span>
      </div>
    {/if}
  {:else}
    <div class="ft-head">
      <div class="ft-cell ft-col-st">{t('Status')}</div>
      <div class="ft-cell ft-col-name">{t('Name')}</div>
      <div class="ft-cell ft-col-client">{t('Client')}</div>
      <div class="ft-cell num ft-col-act">{t('Actions')}</div>
    </div>

    <div class="ft-body">
      {#each pageItems as f (itemKey(f))}
        {@const busy = !!rowBusy[itemKey(f)]}
        <div class="ft-row">
          <div class="ft-cell ft-col-st">
            <span class="ft-status">
              <span class="ft-dot"></span>
              <span>{t('Failed')}</span>
            </span>
          </div>

          <div class="ft-cell ft-col-name">
            <div class="ft-name-stack">
              <strong class="ft-title" title={f.name}>{f.name}</strong>
              <span class="ft-reason">{failureHeadline(f.fail_reason)}</span>
              {#if f.fail_reason && !isPlainExplanation(f.fail_reason)}
                <span class="ft-raw">{f.fail_reason}</span>
              {/if}
            </div>
          </div>

          <div class="ft-cell ft-col-client">
            <span class="ft-client">{f.client_name}</span>
            <span class="ft-kind">{f.kind === 'vibarr_torrent' ? t('Torrent') : 'Usenet'}</span>
          </div>

          <div class="ft-cell num ft-col-act">
            {#if isOwner}
              <button type="button" class="ft-btn" disabled={busy} onclick={() => {
                if (!confirm(`${t('Remove this failed download and delete its files from disk?')}\n\n${f.name || ''}`)) return;
                controlItem(f, 'remove', { delete_files: true, blocklist: false });
              }}>
                <Trash2 size={14} /> {t('Clean Up')}
              </button>
              {#if !f.local_fault}
                <button type="button" class="ft-btn danger" disabled={busy} onclick={() => {
                  if (!confirm(`${t('Delete files and blocklist this release so it is not grabbed again?')}\n\n${f.name || ''}`)) return;
                  controlItem(f, 'remove', { delete_files: true, blocklist: true });
                }}>
                  <Ban size={14} /> {t('Delete & Block')}
                </button>
              {/if}
            {/if}
          </div>
        </div>
      {/each}
    </div>

    <div class="ft-foot">
      {@render pager()}
    </div>
  {/if}
</section>

<style>
  .ft-wrap {
    width: 100%;
    background: rgba(9, 14, 28, 0.6);
  }
  .ft-head,
  .ft-row {
    display: grid;
    grid-template-columns: 112px minmax(260px, 1fr) 190px 260px;
    align-items: center;
    padding: 0 10px;
  }
  .ft-cell {
    padding: 0 10px;
    min-width: 0;
    display: flex;
    align-items: center;
  }
  .ft-cell.num { justify-content: flex-end; gap: 7px; }
  .ft-head {
    height: 40px;
    background: rgba(15, 23, 42, 0.96);
    border-bottom: 1px solid rgba(148, 163, 184, 0.2);
    font-size: 0.78rem;
    font-weight: 700;
    text-transform: uppercase;
    letter-spacing: 0.04em;
    color: #94a3b8;
  }
  .ft-row {
    min-height: 58px;
    padding-top: 10px;
    padding-bottom: 10px;
    border-bottom: 1px solid rgba(148, 163, 184, 0.11);
    font-size: 0.9rem;
  }
  .ft-row:nth-child(even) { background: rgba(15, 23, 42, 0.34); }
  .ft-row:hover { background: rgba(244, 63, 94, 0.06); }
  .ft-row .ft-cell + .ft-cell { border-left: 1px solid rgba(148, 163, 184, 0.07); }

  .ft-status {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    height: 26px;
    padding: 0 9px;
    border-radius: 7px;
    background: rgba(244, 63, 94, 0.22);
    color: #fda4af;
    font-size: 0.8rem;
    font-weight: 700;
  }
  .ft-dot { width: 7px; height: 7px; border-radius: 50%; background: currentColor; }
  .ft-name-stack { display: flex; flex-direction: column; gap: 3px; min-width: 0; }
  .ft-title { font-size: 0.93rem; font-weight: 600; color: #f8fafc; overflow-wrap: anywhere; }
  .ft-reason { font-size: 0.85rem; color: #e2e8f0; line-height: 1.4; }
  .ft-raw { font-size: 0.8rem; color: #fda4af; }

  .ft-col-client { gap: 6px; flex-wrap: wrap; }
  .ft-client { font-size: 0.86rem; color: #cbd5e1; font-weight: 600; }
  .ft-kind { font-size: 0.74rem; color: #94a3b8; }

  .ft-btn {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    height: 34px;
    padding: 0 11px;
    border-radius: 7px;
    border: 1px solid rgba(148, 163, 184, 0.24);
    background: rgba(15, 23, 42, 0.85);
    color: #e2e8f0;
    font-size: 0.84rem;
    font-weight: 600;
    cursor: pointer;
    white-space: nowrap;
  }
  .ft-btn:hover:not(:disabled) { border-color: #818cf8; color: #fff; }
  .ft-btn.danger { border-color: rgba(244, 63, 94, 0.5); color: #fda4af; }
  .ft-btn.danger:hover:not(:disabled) { background: rgba(244, 63, 94, 0.22); color: #fff; }

  .ft-foot { padding: 8px 18px 16px; }
  .ft-empty {
    display: flex;
    align-items: center;
    gap: 10px;
    padding: 28px 20px;
    color: #6ee7b7;
    font-size: 0.92rem;
  }

  @media (max-width: 768px) {
    .ft-head { display: none; }
    .ft-row {
      grid-template-columns: 1fr;
      gap: 8px;
      padding: 12px;
    }
    .ft-row .ft-cell + .ft-cell { border-left: none; }
    .ft-cell { padding: 0; }
    .ft-cell.num { justify-content: flex-start; flex-wrap: wrap; }
  }
</style>
