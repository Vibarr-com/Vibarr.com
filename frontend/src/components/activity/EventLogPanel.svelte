<script>
  import { t } from '../../lib/i18n.svelte.js';
  import { Radio, Search, X } from '@lucide/svelte';
  import { fill, fmtWhen } from './format.js';

  let { liveEvents = [], queuedJobs = 0 } = $props();

  let levelFilter = $state('all'); // all | info | warn | error
  let query = $state('');

  function eventMessage(ev) {
    const d = ev?.data;
    if (!d) return '';
    if (d.note) return String(d.note);
    if (d.error) return String(d.error);
    if (d.reason) return String(d.reason);
    if (d.summary) return d.task ? `${d.task}: ${d.summary}` : String(d.summary);
    if (d.detail) return String(d.detail);
    return '';
  }

  function eventSubject(ev) {
    const d = ev?.data;
    if (!d) return '';
    return String(d.release_title || d.release || d.title || d.name || d.final_path || '');
  }


  const filteredEvents = $derived.by(() => {
    const q = query.trim().toLowerCase();
    return liveEvents.filter((ev) => {
      const lvl = ev.level === 'error' ? 'error' : ev.level === 'warn' ? 'warn' : 'info';
      if (levelFilter !== 'all' && lvl !== levelFilter) return false;
      if (!q) return true;
      const text = `${ev.type || ''} ${eventSubject(ev)} ${eventMessage(ev)} ${ev.ts || ''}`.toLowerCase();
      return text.includes(q);
    });
  });

  function levelMeta(ev) {
    if (ev.level === 'error') return { tone: 'rose', label: t('Error') };
    if (ev.level === 'warn') return { tone: 'amber', label: t('Warn') };
    return { tone: 'indigo', label: t('Info') };
  }
</script>

<section class="el-wrap">
  <div class="el-bar">
    <div class="el-filters">
      <button type="button" class="el-pill" class:active={levelFilter === 'all'} aria-pressed={levelFilter === 'all'} onclick={() => (levelFilter = 'all')}>
        {t('All')} <span class="tnum">{liveEvents.length}</span>
      </button>
      <button type="button" class="el-pill" class:active={levelFilter === 'info'} aria-pressed={levelFilter === 'info'} onclick={() => (levelFilter = 'info')}>{t('Info')}</button>
      <button type="button" class="el-pill" class:active={levelFilter === 'warn'} aria-pressed={levelFilter === 'warn'} onclick={() => (levelFilter = 'warn')}>{t('Warn')}</button>
      <button type="button" class="el-pill" class:active={levelFilter === 'error'} aria-pressed={levelFilter === 'error'} onclick={() => (levelFilter = 'error')}>{t('Error')}</button>
      {#if queuedJobs > 0}
        <span class="el-jobs tnum">{fill(t('{n} queued jobs'), { n: queuedJobs })}</span>
      {/if}
    </div>
    <div class="el-search-wrap">
      <Search size={15} class="el-search-ic" />
      <input
        id="dl-events-search"
        name="dl_events_search"
        type="search"
        class="el-search"
        placeholder={t('Filter messages…')}
        aria-label={t('Filter messages')}
        bind:value={query}
      />
      {#if query}
        <button type="button" class="el-search-clr" aria-label={t('Clear search')} onclick={() => (query = '')}><X size={14} /></button>
      {/if}
    </div>
  </div>

  {#if filteredEvents.length === 0}
    <div class="el-empty">
      <Radio size={20} />
      <span>{liveEvents.length === 0 ? t('No events yet. Searches, grabs and imports show up here as they happen.') : t('No messages match your filter.')}</span>
    </div>
  {:else}
    <div class="el-table" role="table" aria-label={t('Activity History')}>
      <div class="el-head" role="row">
        <div class="el-cell el-col-kind" role="columnheader">{t('Level')}</div>
        <div class="el-cell el-col-time" role="columnheader">{t('Time')}</div>
        <div class="el-cell el-col-msg" role="columnheader">{t('Event')}</div>
      </div>

      <div class="el-body" role="rowgroup">
        {#each filteredEvents.slice(0, 100) as ev (ev.id)}
          {@const lm = levelMeta(ev)}
          {@const msg = eventMessage(ev)}
          {@const subject = eventSubject(ev)}
          <div class="el-row" role="row">
            <div class="el-cell el-col-kind" role="cell">
              <span class={`el-badge ${lm.tone}`}>
                <span class="el-dot"></span>
                <span>{lm.label}</span>
              </span>
            </div>
            <div class="el-cell el-col-time tnum" role="cell" title={ev.ts}>{fmtWhen(ev.ts)}</div>
            <div class="el-cell el-col-msg" role="cell">
              <div class="el-msg-stack">
                <span class="el-type">{ev.type}</span>
                {#if subject}
                  <span class="el-subject" title={subject}>{subject}</span>
                {/if}
                {#if msg}
                  <span class="el-note">{msg}</span>
                {/if}
              </div>
            </div>
          </div>
        {/each}
      </div>
    </div>
  {/if}
</section>

<style>
  .el-wrap { width: 100%; background: rgba(9, 14, 28, 0.6); }
  .el-bar {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 10px;
    flex-wrap: wrap;
    padding: 10px 20px;
    background: rgba(15, 23, 42, 0.55);
    border-bottom: 1px solid rgba(148, 163, 184, 0.16);
  }
  .el-filters { display: flex; align-items: center; gap: 6px; flex-wrap: wrap; }
  .el-pill {
    display: inline-flex; align-items: center; gap: 5px; height: 32px; padding: 0 11px; border-radius: 7px;
    border: 1px solid rgba(148, 163, 184, 0.2); background: rgba(15, 23, 42, 0.78); color: #cbd5e1;
    font-size: 0.84rem; font-weight: 600; cursor: pointer;
  }
  .el-pill.active { background: rgba(99, 102, 241, 0.24); border-color: rgba(129, 140, 248, 0.6); color: #fff; }
  .el-jobs {
    margin-left: 6px; padding: 4px 10px; border-radius: 999px;
    background: rgba(245, 158, 11, 0.16); border: 1px solid rgba(245, 158, 11, 0.32);
    color: #fde68a; font-size: 0.8rem; font-weight: 700;
  }
  .el-search-wrap { position: relative; width: 240px; }
  :global(.el-search-ic) { position: absolute; left: 10px; top: 50%; transform: translateY(-50%); color: #64748b; pointer-events: none; }
  .el-search {
    width: 100%; height: 34px; padding: 0 28px 0 32px; border-radius: 8px;
    border: 1px solid rgba(148, 163, 184, 0.22); background: rgba(2, 6, 23, 0.72); color: #f8fafc; font-size: 0.86rem;
  }
  .el-search-clr {
    position: absolute; right: 4px; top: 50%; transform: translateY(-50%); width: 24px; height: 24px;
    border: none; background: transparent; color: #94a3b8; display: grid; place-items: center; cursor: pointer;
  }

  .el-head,
  .el-row {
    display: grid;
    grid-template-columns: 104px 150px minmax(260px, 1fr);
    align-items: center;
    padding: 0 10px;
  }
  .el-cell { padding: 0 10px; min-width: 0; display: flex; align-items: center; }
  .el-head {
    height: 40px;
    background: rgba(15, 23, 42, 0.96);
    border-bottom: 1px solid rgba(148, 163, 184, 0.2);
    font-size: 0.78rem;
    font-weight: 700;
    text-transform: uppercase;
    letter-spacing: 0.04em;
    color: #94a3b8;
  }
  .el-row {
    min-height: 46px;
    padding-top: 7px;
    padding-bottom: 7px;
    border-bottom: 1px solid rgba(148, 163, 184, 0.11);
    font-size: 0.9rem;
    color: #e2e8f0;
  }
  .el-row:nth-child(even) { background: rgba(15, 23, 42, 0.34); }
  .el-row:hover { background: rgba(99, 102, 241, 0.08); }
  .el-row .el-cell + .el-cell { border-left: 1px solid rgba(148, 163, 184, 0.07); }

  .el-badge {
    display: inline-flex; align-items: center; gap: 6px; height: 26px; padding: 0 9px;
    border-radius: 7px; font-size: 0.8rem; font-weight: 700;
  }
  .el-dot { width: 7px; height: 7px; border-radius: 50%; background: currentColor; }
  .el-badge.indigo { background: rgba(99, 102, 241, 0.2); color: #c7d2fe; }
  .el-badge.amber { background: rgba(245, 158, 11, 0.2); color: #fde68a; }
  .el-badge.rose { background: rgba(244, 63, 94, 0.22); color: #fda4af; }

  .el-col-time { font-size: 0.84rem; color: #94a3b8; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
  .el-msg-stack { display: flex; align-items: baseline; gap: 10px; flex-wrap: wrap; min-width: 0; }
  .el-type { font-family: ui-monospace, SFMono-Regular, monospace; font-size: 0.88rem; font-weight: 600; color: #c7d2fe; }
  .el-subject { font-size: 0.88rem; font-weight: 600; color: #f8fafc; overflow-wrap: anywhere; min-width: 0; }
  .el-note { font-size: 0.88rem; color: #e2e8f0; overflow-wrap: anywhere; }
  .el-empty { display: flex; align-items: center; gap: 10px; padding: 32px 20px; color: #94a3b8; font-size: 0.92rem; }

  @media (max-width: 768px) {
    .el-bar { padding: 10px 12px; }
    .el-search-wrap { width: 100%; }
    .el-head { display: none; }
    .el-row { grid-template-columns: auto 1fr; gap: 6px 10px; padding: 12px; }
    .el-row .el-cell + .el-cell { border-left: none; }
    .el-cell { padding: 0; }
    .el-col-msg { grid-column: 1 / -1; }
  }
</style>
