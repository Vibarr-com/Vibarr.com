<script>
  import { t, fmtNum } from '../../lib/i18n.svelte.js';
  import { confirmAction } from '../../lib/stores/confirm.svelte.js';
  import { Sprout, Trash2 } from '@lucide/svelte';
  import { itemKey } from './format.js';

  let {
    filteredSeeding = [],
    pageItems = [],
    dlSearch = '',
    rowBusy = {},
    isOwner = false,
    controlItem,
    pager,
    noMatches,
  } = $props();
</script>

<section class="st-wrap">
  {#if filteredSeeding.length === 0}
    {#if dlSearch.trim()}
      {@render noMatches()}
    {:else}
      <div class="st-empty">
        <Sprout size={20} />
        <span>{t('No seeding torrents reported by connected torrent clients.')}</span>
      </div>
    {/if}
  {:else}
    <div class="st-head">
      <div class="st-cell st-col-st">{t('Status')}</div>
      <div class="st-cell st-col-name">{t('Name')}</div>
      <div class="st-cell st-col-client">{t('Client')}</div>
      <div class="st-cell num st-col-ratio">Ratio</div>
      <div class="st-cell num st-col-time">Time</div>
      <div class="st-cell num st-col-act">{t('Actions')}</div>
    </div>

    <div class="st-body">
      {#each pageItems as s (itemKey(s))}
        {@const busy = !!rowBusy[itemKey(s)]}
        {@const seedHours = typeof s.seeding_hours === 'number' ? s.seeding_hours : (Number(s.seed_seconds || 0) / 3600)}
        {@const isStopped = Boolean(s.stopped || s.paused)}
        <div class="st-row">
          <div class="st-cell st-col-st">
            <span class="st-status" class:stopped={isStopped}>
              <span class="st-dot"></span>
              <span>{isStopped ? t('Stopped') : t('Seeding')}</span>
            </span>
          </div>
          <div class="st-cell st-col-name">
            <strong class="st-title" title={s.title}>{s.title}</strong>
          </div>
          <div class="st-cell st-col-client">
            <span class="st-proto">TOR</span>
            <span class="st-client">{s.client_name}{#if s.category} · {s.category}{/if}</span>
          </div>
          <div class="st-cell num st-col-ratio tnum">{fmtNum(Number(s.ratio ?? 0), 2)}</div>
          <div class="st-cell num st-col-time tnum">{fmtNum(seedHours, 1)}h</div>
          <div class="st-cell num st-col-act">
            {#if isOwner}
              <button
                type="button"
                class="st-btn"
                disabled={busy}
                onclick={async () => {
                  const ok = await confirmAction({
                    title: t('Remove'),
                    message: s.title || t('Remove'),
                    confirmLabel: t('Remove'),
                    tone: 'danger',
                  });
                  if (!ok) return;
                  controlItem(s, 'remove', { delete_files: false });
                }}
              >
                <Trash2 size={14} /> {t('Remove')}
              </button>
              <button
                type="button"
                class="st-btn danger"
                disabled={busy}
                onclick={() => {
                  if (!confirm(`${t('Remove this seeding torrent and delete its files from disk?')}\n\n${s.title || ''}`)) return;
                  controlItem(s, 'remove', { delete_files: true });
                }}
              >
                <Trash2 size={14} /> {t('Delete Files')}
              </button>
            {/if}
          </div>
        </div>
      {/each}
    </div>

    <div class="st-foot">
      {@render pager()}
    </div>
  {/if}
</section>

<style>
  .st-wrap { width: 100%; background: rgba(9, 14, 28, 0.6); }
  .st-head,
  .st-row {
    display: grid;
    grid-template-columns: 118px minmax(240px, 1fr) 190px 84px 86px 240px;
    align-items: center;
    padding: 0 10px;
  }
  .st-cell { padding: 0 10px; min-width: 0; display: flex; align-items: center; }
  .st-cell.num { justify-content: flex-end; gap: 7px; text-align: right; }
  .st-head {
    height: 40px;
    background: rgba(15, 23, 42, 0.96);
    border-bottom: 1px solid rgba(148, 163, 184, 0.2);
    font-size: 0.78rem;
    font-weight: 700;
    text-transform: uppercase;
    letter-spacing: 0.04em;
    color: #94a3b8;
  }
  .st-row {
    min-height: 48px;
    padding-top: 6px;
    padding-bottom: 6px;
    border-bottom: 1px solid rgba(148, 163, 184, 0.11);
    font-size: 0.9rem;
    color: #e2e8f0;
  }
  .st-row:nth-child(even) { background: rgba(15, 23, 42, 0.34); }
  .st-row:hover { background: rgba(99, 102, 241, 0.08); }
  .st-row .st-cell + .st-cell { border-left: 1px solid rgba(148, 163, 184, 0.07); }

  .st-status {
    display: inline-flex; align-items: center; gap: 6px; height: 26px; padding: 0 9px;
    border-radius: 7px; background: rgba(16, 185, 129, 0.2); color: #6ee7b7; font-size: 0.8rem; font-weight: 700;
  }
  .st-status.stopped { background: rgba(245, 158, 11, 0.2); color: #fde68a; }
  .st-dot { width: 7px; height: 7px; border-radius: 50%; background: currentColor; }
  .st-title { font-size: 0.93rem; font-weight: 600; color: #f8fafc; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
  .st-col-client { gap: 7px; }
  .st-proto { padding: 2px 6px; border-radius: 5px; background: rgba(16, 185, 129, 0.2); color: #6ee7b7; font-size: 0.72rem; font-weight: 800; }
  .st-client { font-size: 0.86rem; color: #cbd5e1; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
  .st-col-ratio, .st-col-time { font-size: 0.86rem; color: #cbd5e1; font-weight: 600; }
  .st-btn {
    display: inline-flex; align-items: center; gap: 5px; height: 32px; padding: 0 10px; border-radius: 7px;
    border: 1px solid rgba(148, 163, 184, 0.24); background: rgba(15, 23, 42, 0.85); color: #e2e8f0;
    font-size: 0.84rem; font-weight: 600; cursor: pointer; white-space: nowrap;
  }
  .st-btn:hover:not(:disabled) { border-color: #818cf8; color: #fff; }
  .st-btn.danger { border-color: rgba(244, 63, 94, 0.48); color: #fda4af; }
  .st-btn.danger:hover:not(:disabled) { background: rgba(244, 63, 94, 0.22); color: #fff; }
  .st-foot { padding: 8px 20px 18px; }
  .st-empty { display: flex; align-items: center; gap: 10px; padding: 32px 20px; color: #94a3b8; font-size: 0.92rem; }

  @media (max-width: 768px) {
    .st-head { display: none; }
    .st-row { grid-template-columns: 1fr; gap: 8px; padding: 12px; }
    .st-row .st-cell + .st-cell { border-left: none; }
    .st-cell { padding: 0; }
    .st-cell.num { justify-content: flex-start; flex-wrap: wrap; }
    .st-title { white-space: normal; overflow-wrap: anywhere; }
  }
</style>
