<script>
  import { onMount, onDestroy } from 'svelte';
  import { apiUrl } from '../lib/base.js';
  import { downloadTextFile } from '../lib/format.js';
  import { subscribeEvents } from '../lib/events.js';
  import {
    ArrowLeft, History, Search, Download, RefreshCw, Copy, Check,
    X, Filter, Trash2, Radio
  } from '@lucide/svelte';
  import NumericSelect from './NumericSelect.svelte';
  import { copyText } from './settings/clipboard.js';
  import { t, tf, timeAgo } from '../lib/i18n.svelte.js';

  const pruneDaysOptions = [
    { value: 7, label: '7 days' },
    { value: 30, label: '30 days' },
    { value: 60, label: '60 days' },
    { value: 90, label: '90 days (Recommended)' },
    { value: 180, label: '180 days' },
    { value: 365, label: '365 days' },
  ];

  let { onBack, onNotice } = $props();

  let items = $state([]);
  let nextBeforeId = $state(0);
  let types = $state([]);
  let loading = $state(false);
  let loadingMore = $state(false);

  // Filters
  let level = $state('');
  let selectedType = $state('');
  let entityKind = $state('');
  let entityId = $state('');
  let searchQ = $state('');
  let fromDate = $state('');
  let toDate = $state('');

  // Inspector & Prune
  let inspected = $state(null);
  let copiedJSON = $state(false);
  let showPrune = $state(false);
  let pruneDays = $state(90);
  let pruning = $state(false);
  let exportingFormat = $state('');

  // Live SSE tail
  let liveTail = $state(true);
  let pendingNew = $state([]);
  let pendingDropped = $state(false);
  let unsubSSE = null;
  let searchTimer = null;
  let copiedTimer = null;
  let loadSeq = 0;
  let listAbort = null;
  let moreAbort = null;
  let destroyed = false;

  // The picked day is the viewer's own day, while events are stamped in UTC.
  function dayBound(day, end) {
    const d = new Date(`${day}T${end ? '23:59:59.999' : '00:00:00.000'}`);
    return Number.isNaN(d.getTime()) ? day : d.toISOString();
  }

  function buildParams(extra = {}) {
    const p = new URLSearchParams();
    if (level) p.set('level', level);
    if (selectedType) p.set('type', selectedType);
    if (entityKind) p.set('entity_kind', entityKind);
    if (entityId) p.set('entity_id', entityId);
    if (searchQ.trim()) p.set('q', searchQ.trim());
    if (fromDate) p.set('from', dayBound(fromDate, false));
    if (toDate) p.set('to', dayBound(toDate, true));
    for (const [k, v] of Object.entries(extra)) {
      if (v !== undefined && v !== null && v !== '') p.set(k, String(v));
    }
    return p.toString();
  }

  async function exportHistory(format) {
    if (exportingFormat) return;
    exportingFormat = format;
    try {
      const res = await fetch(apiUrl(`/api/v1/activity/history/export?${buildParams({ format })}`));
      if (!res.ok) {
        const d = await res.json().catch(() => ({}));
        onNotice?.(d.detail || t('Export failed.'));
        return;
      }
      const cd = res.headers.get('Content-Disposition') || '';
      const m = cd.match(/filename="([^"]+)"/);
      const filename = m ? m[1] : `vibarr_history.${format}`;
      const blob = await res.blob();
      downloadTextFile(filename, blob);
      if (res.headers.get('X-Export-Truncated') === 'true') {
        const limit = res.headers.get('X-Export-Limit') || '10000';
        onNotice?.(t('Export reached the {n}-row limit; narrow your filters to export older events.').replace('{n}', limit));
      }
    } catch {
      onNotice?.(t('Export failed.'));
    } finally {
      exportingFormat = '';
    }
  }

  function relTime(ts) {
    if (!ts) return '—';
    const ms = Date.now() - Date.parse(ts);
    if (!Number.isFinite(ms)) return ts;
    const s = Math.max(0, Math.floor(ms / 1000));
    return timeAgo(s);
  }

  function summarizeData(d) {
    if (!d || typeof d !== 'object') return '';
    const entries = Object.entries(d).slice(0, 4);
    return entries.map(([k, v]) => `${k}=${typeof v === 'object' ? JSON.stringify(v) : v}`).join(' · ');
  }

  function matchesActiveFilters(ev) {
    if (level && (ev.level || 'info') !== level) return false;
    if (selectedType && ev.type !== selectedType) return false;
    if (entityKind && ev.entity?.kind !== entityKind) return false;
    if (entityId && ev.entity?.id !== entityId) return false;
    if (fromDate || toDate) {
      const at = Date.parse(ev.ts);
      if (fromDate && !(at >= Date.parse(dayBound(fromDate, false)))) return false;
      if (toDate && !(at <= Date.parse(dayBound(toDate, true)))) return false;
    }
    if (searchQ.trim()) {
      const q = searchQ.trim().toLowerCase();
      const hay = `${ev.type} ${ev.entity?.id || ''} ${JSON.stringify(ev.data || {})}`.toLowerCase();
      if (!hay.includes(q)) return false;
    }
    return true;
  }

  async function loadTypes() {
    try {
      const res = await fetch('/api/v1/activity/history/types');
      if (res.ok && !destroyed) types = (await res.json()).types || [];
    } catch {}
  }

  async function loadFirstPage() {
    if (listAbort) listAbort.abort();
    if (moreAbort) {
      moreAbort.abort();
      moreAbort = null;
    }
    listAbort = new AbortController();
    const mySeq = ++loadSeq;
    loading = true;
    loadingMore = false;
    pendingNew = [];
    pendingDropped = false;
    try {
      const res = await fetch(`/api/v1/activity/history?${buildParams({ limit: 50 })}`, { signal: listAbort.signal });
      if (mySeq !== loadSeq) return;
      if (res.ok) {
        const data = await res.json();
        if (mySeq !== loadSeq) return;
        items = data.items || [];
        nextBeforeId = data.next_before_id || 0;
      } else {
        const err = await res.json().catch(() => ({}));
        onNotice?.(t(err.detail || 'Failed to load activity history.'));
      }
    } catch (err) {
      if (err?.name !== 'AbortError' && mySeq === loadSeq) {
        onNotice?.(t('Network error loading activity history.'));
      }
    } finally {
      if (mySeq === loadSeq) loading = false;
    }
  }

  async function loadOlder() {
    if (!nextBeforeId || loadingMore) return;
    if (moreAbort) moreAbort.abort();
    moreAbort = new AbortController();
    const mySeq = loadSeq;
    loadingMore = true;
    try {
      const res = await fetch(`/api/v1/activity/history?${buildParams({ limit: 50, before_id: nextBeforeId })}`, { signal: moreAbort.signal });
      if (mySeq !== loadSeq) return;
      if (res.ok) {
        const data = await res.json();
        if (mySeq !== loadSeq) return;
        const seen = new Set(items.map((x) => x.id));
        const incoming = (data.items || []).filter((x) => !seen.has(x.id));
        items = [...items, ...incoming];
        nextBeforeId = data.next_before_id || 0;
      } else {
        const err = await res.json().catch(() => ({}));
        onNotice?.(t(err.detail || 'Failed to load older activity events.'));
      }
    } catch (err) {
      if (err?.name !== 'AbortError' && mySeq === loadSeq) onNotice?.(t('Network error loading older activity events.'));
    } finally {
      if (mySeq === loadSeq) loadingMore = false;
    }
  }

  function onSearchInput() {
    clearTimeout(searchTimer);
    searchTimer = setTimeout(loadFirstPage, 260);
  }

  function resetFilters() {
    level = '';
    selectedType = '';
    entityKind = '';
    entityId = '';
    searchQ = '';
    fromDate = '';
    toDate = '';
    loadFirstPage();
  }

  function filterByEntity(ev) {
    if (!ev?.entity?.kind) return;
    entityKind = ev.entity.kind;
    entityId = ev.entity.id || '';
    inspected = null;
    loadFirstPage();
  }

  function flushPending() {
    if (pendingNew.length === 0) return;
    // Only the newest 100 wait here. If more arrived, adding these on top would leave a gap below them.
    if (pendingDropped) {
      loadFirstPage();
      return;
    }
    const seen = new Set(items.map((x) => x.id));
    const fresh = pendingNew.filter((x) => !seen.has(x.id));
    items = [...fresh, ...items];
    pendingNew = [];
  }

  async function copyPayload() {
    if (!inspected) return;
    const ok = await copyText(JSON.stringify(inspected, null, 2), onNotice);
    if (ok) {
      copiedJSON = true;
      clearTimeout(copiedTimer);
      copiedTimer = setTimeout(() => { copiedJSON = false; }, 1500);
    }
  }

  async function executePrune(e) {
    e.preventDefault();
    if (pruning) return;
    const days = parseInt(pruneDays, 10);
    if (!Number.isFinite(days) || days < 1) return;
    pruning = true;
    try {
      const cutoff = new Date(Date.now() - days * 86400 * 1000).toISOString();
      const res = await fetch(`/api/v1/activity/history?before=${encodeURIComponent(cutoff)}`, { method: 'DELETE' });
      const data = await res.json().catch(() => ({}));
      if (res.ok) {
        onNotice?.(tf('Deleted {n} activity events older than {days} days.', { n: data.deleted || 0, days }));
        showPrune = false;
        await Promise.all([loadFirstPage(), loadTypes()]);
      } else {
        onNotice?.(t(data.detail || 'Prune failed.'));
      }
    } catch {
      onNotice?.(t('Network error pruning activity history.'));
    } finally {
      pruning = false;
    }
  }

  function connectSSE() {
    if (destroyed) return;
    if (unsubSSE) unsubSSE();
    const onEv = (e) => {
      if (!liveTail) return;
      try {
        const ev = JSON.parse(e.data);
        if (!ev || !ev.id || !matchesActiveFilters(ev)) return;
        if (window.scrollY > 180) {
          if (pendingNew.length >= 100) pendingDropped = true;
          pendingNew = [ev, ...pendingNew].slice(0, 100);
        } else {
          if (!items.some((x) => x.id === ev.id)) {
            const next = [ev, ...items];
            if (next.length > 300) {
              items = next.slice(0, 300);
              const tailId = items[items.length - 1]?.id || 0;
              if (tailId > 0) nextBeforeId = tailId;
            } else {
              items = next;
            }
          }
        }
      } catch {}
    };
    unsubSSE = subscribeEvents([
      'message',
      'movie.added', 'tv.added', 'event.grabbed', 'download.grabbed', 'download.imported',
      'download.partially_imported', 'download.import_failed',
      'request.created', 'request.approved', 'request.denied', 'system.backup_created',
      'system.backup_exported', 'system.backup_restored', 'system.low_disk_brake',
      'vpn.kill_switch_blocked', 'vpn.config_updated', 'scheduler.run', 'cleanup.applied',
      'mcp.tool_called', 'activity.pruned', 'settings.updated', 'swaparr.swapped'
    ], onEv);
  }

  onMount(async () => {
    await Promise.all([loadTypes(), loadFirstPage()]);
    if (!destroyed) connectSSE();
  });

  onDestroy(() => {
    destroyed = true;
    clearTimeout(searchTimer);
    clearTimeout(copiedTimer);
    if (moreAbort) moreAbort.abort();
    if (listAbort) listAbort.abort();
    if (unsubSSE) {
      unsubSSE();
      unsubSSE = null;
    }
  });
</script>

<div class="hv-wrap">
  <div class="crumb-bar">
    <div class="crumb-left">
      <button type="button" class="crumb-back" onclick={onBack}><ArrowLeft size={14} /> {t('Back')}</button>
      <span class="crumb-path"><History size={14} class="c-ic" /> {t('Maintenance')} <span class="c-sep">›</span> <strong>{t('Activity History')}</strong></span>
    </div>
    <div class="hv-top-actions">
      <button type="button" class="v-btn-ghost sm-b" class:live-on={liveTail} onclick={() => (liveTail = !liveTail)}>
        <Radio size={13} /> {liveTail ? t('Live Tail On') : t('Live Paused')}
      </button>
      <button type="button" class="v-btn-ghost sm-b" disabled={exportingFormat !== ''} onclick={() => exportHistory('csv')}><Download size={13} /> {exportingFormat === 'csv' ? t('Exporting…') : 'CSV'}</button>
      <button type="button" class="v-btn-ghost sm-b" disabled={exportingFormat !== ''} onclick={() => exportHistory('json')}><Download size={13} /> {exportingFormat === 'json' ? t('Exporting…') : 'JSON'}</button>
      <button type="button" class="v-btn-ghost sm-b" onclick={() => (showPrune = !showPrune)}><Trash2 size={13} /> {t('Prune')}</button>
      <button type="button" class="v-btn-ghost sm-b" onclick={() => Promise.all([loadTypes(), loadFirstPage()])} aria-label={t('Refresh history')} title={t('Refresh history')}><RefreshCw size={13} /></button>
    </div>
  </div>

  {#if showPrune}
    <form class="v-card prune-bar" onsubmit={executePrune}>
      <div class="prune-left">
        <strong>{t('Prune Activity History')}</strong>
        <span>{t('Delete saved events older than the chosen number of days from')} <code>activity.db</code>.</span>
      </div>
      <div class="prune-right">
        <div class="v-field inline-f">
          <label class="v-field-label" for="history-prune-days">{t('Older than (days)')}</label>
          <div style="width: 195px;">
            <NumericSelect id="history-prune-days" name="prune_days" bind:value={pruneDays} options={pruneDaysOptions} min={1} max={3650} unit="days" />
          </div>
        </div>
        <button type="submit" class="v-btn-danger" disabled={pruning}>{pruning ? t('Pruning…') : t('Confirm Prune')}</button>
        <button type="button" class="v-btn-ghost sm-b" onclick={() => (showPrune = false)} aria-label={t('Close')}><X size={14} /></button>
      </div>
    </form>
  {/if}

  <!-- Filter Bar -->
  <section class="v-card filter-card">
    <div class="level-chips">
      {#each [['', 'All Levels'], ['info', 'Info'], ['warn', 'Warn'], ['error', 'Error']] as [val, lbl]}
        <button
          type="button"
          class="lvl-chip {val || 'all'}"
          class:active={level === val}
          aria-pressed={level === val}
          onclick={() => { level = val; loadFirstPage(); }}
        >{t(lbl)}</button>
      {/each}
      {#if entityKind || entityId}
        <span class="ent-tag">
          <Filter size={12} /> {entityKind}{entityId ? `:${entityId}` : ''}
          <button type="button" class="x-mini" onclick={() => { entityKind = ''; entityId = ''; loadFirstPage(); }} aria-label={t('Clear entity filter')}><X size={11} /></button>
        </span>
      {/if}
    </div>

    <div class="filter-grid">
      <label class="v-field">
        <span class="v-field-label">{t('Search payload / type / entity')}</span>
        <div class="search-box">
          <Search size={14} class="s-ic" />
          <input id="history-search" name="history_q" class="v-input s-in" type="search" placeholder={t('Search events…')} bind:value={searchQ} oninput={onSearchInput} />
        </div>
      </label>

      <label class="v-field">
        <span class="v-field-label">{t('Event Type')}</span>
        <select id="history-type" name="history_type" class="v-input" bind:value={selectedType} onchange={loadFirstPage}>
          <option value="">{t('All event types')} ({types.reduce((a, b) => a + b.count, 0)})</option>
          {#each types as et}
            <option value={et.type}>{et.type} ({et.count})</option>
          {/each}
        </select>
      </label>

      <label class="v-field">
        <span class="v-field-label">{t('From Date')}</span>
        <input id="history-from" name="history_from" class="v-input" type="date" bind:value={fromDate} onchange={loadFirstPage} />
      </label>

      <label class="v-field">
        <span class="v-field-label">{t('To Date')}</span>
        <input id="history-to" name="history_to" class="v-input" type="date" bind:value={toDate} onchange={loadFirstPage} />
      </label>

      <button type="button" class="v-btn-ghost reset-b" onclick={resetFilters}>{t('Reset')}</button>
    </div>
  </section>

  {#if pendingNew.length > 0}
    <button type="button" class="pending-pill" onclick={flushPending}>
      {pendingDropped ? '100+' : pendingNew.length} {pendingNew.length === 1 ? t('new event') : t('new events')} — {t('click to show')}
    </button>
  {/if}

  <div class="hv-split" class:with-drawer={Boolean(inspected)}>
    <section class="v-card table-card">
      {#if loading}
        <p class="empty-msg">{t('Loading activity history…')}</p>
      {:else if items.length === 0}
        <p class="empty-msg">{t('No matching activity events found.')}</p>
      {:else}
        <div class="tbl-wrap">
          <table class="hv-table">
            <thead>
              <tr>
                <th>{t('Time')}</th>
                <th>{t('Level')}</th>
                <th>{t('Event Type')}</th>
                <th>{t('Entity')}</th>
                <th>{t('Details')}</th>
              </tr>
            </thead>
            <tbody>
              {#each items as ev (ev.id)}
                <tr
                  class:selected={inspected?.id === ev.id}
                  tabindex="0"
                  role="button"
                  onclick={() => (inspected = ev)}
                  onkeydown={(e) => {
                    if (e.key === 'Enter' || e.key === ' ') { e.preventDefault(); inspected = ev; }
                    else if (e.key === 'Escape' && inspected) { inspected = null; }
                  }}
                >
                  <td class="tnum muted-t nowrap" title={ev.ts}>{relTime(ev.ts)}</td>
                  <td><span class="lvl-badge {ev.level || 'info'}">{(ev.level || 'info').toUpperCase()}</span></td>
                  <td class="mono type-col">{ev.type}</td>
                  <td class="mono muted-t nowrap entity-col">{ev.entity?.kind ? `${ev.entity.kind}:${ev.entity.id}` : '—'}</td>
                  <td class="summary-col">{summarizeData(ev.data) || '—'}</td>
                </tr>
              {/each}
            </tbody>
          </table>
        </div>

        {#if nextBeforeId > 0}
          <div class="load-more-row">
            <button type="button" class="v-btn-ghost" onclick={loadOlder} disabled={loadingMore}>
              {loadingMore ? t('Loading older…') : t('Load Older Events')}
            </button>
          </div>
        {/if}
      {/if}
    </section>

    {#if inspected}
      <aside class="v-card inspector">
        <div class="insp-head">
          <div>
            <span class="lvl-badge {inspected.level || 'info'}">{(inspected.level || 'info').toUpperCase()}</span>
            <strong class="mono">{inspected.type}</strong>
          </div>
          <button type="button" class="x-btn" onclick={() => (inspected = null)} aria-label={t('Close inspector')}><X size={15} /></button>
        </div>
        <div class="insp-meta tnum">
          <span>ID #{inspected.id}</span>
          <span>{inspected.ts}</span>
        </div>
        <div class="insp-actions">
          <button type="button" class="v-btn-ghost sm-b" onclick={copyPayload}>
            {#if copiedJSON}<Check size={13} /> {t('Copied')}{:else}<Copy size={13} /> {t('Copy JSON')}{/if}
          </button>
          {#if inspected.entity?.kind}
            <button type="button" class="v-btn-ghost sm-b" onclick={() => filterByEntity(inspected)}>
              <Filter size={13} /> {t('Filter')} {inspected.entity.kind}:{inspected.entity.id}
            </button>
          {/if}
        </div>
        <pre class="insp-pre">{JSON.stringify(inspected.data, null, 2)}</pre>
      </aside>
    {/if}
  </div>
</div>

<style>
  .hv-wrap { width: 100%; display: flex; flex-direction: column; gap: 14px; }
  .hv-top-actions { display: flex; align-items: center; gap: 7px; flex-wrap: wrap; }
  .live-on { border-color: rgba(34, 197, 94, 0.45); color: #4ade80; background: rgba(34, 197, 94, 0.1); }

  .prune-bar { display: flex; justify-content: space-between; align-items: center; gap: 14px; flex-wrap: wrap; border-color: rgba(239, 68, 68, 0.3); }
  .prune-left strong { display: block; font-size: 0.88rem; }
  .prune-left span { font-size: 0.78rem; color: var(--muted); }
  .prune-right { display: flex; align-items: flex-end; gap: 10px; flex-wrap: wrap; }
  .sm-in { width: 100px; }

  .filter-card { display: flex; flex-direction: column; gap: 12px; }
  .level-chips { display: flex; align-items: center; gap: 7px; flex-wrap: wrap; }
  .lvl-chip {
    height: 28px; padding: 0 11px; border-radius: 99px; border: 1px solid var(--stroke);
    background: rgba(15, 23, 42, 0.65); color: var(--muted); font-size: 0.75rem; font-weight: 600; cursor: pointer;
  }
  .lvl-chip.active { border-color: #6366f1; color: #e0e7ff; background: rgba(99, 102, 241, 0.22); }
  .lvl-chip.warn.active { border-color: #f59e0b; color: #fde68a; background: rgba(245, 158, 11, 0.2); }
  .lvl-chip.error.active { border-color: #ef4444; color: #fecaca; background: rgba(239, 68, 68, 0.2); }
  .ent-tag {
    display: inline-flex; align-items: center; gap: 5px; height: 28px; padding: 0 10px; border-radius: 99px;
    background: rgba(99, 102, 241, 0.16); border: 1px solid rgba(99, 102, 241, 0.35); color: #c7d2fe; font-size: 0.75rem;
  }
  .x-mini { background: none; border: none; color: inherit; cursor: pointer; display: grid; place-items: center; padding: 0; }

  .filter-grid { display: grid; grid-template-columns: 1.4fr 1.2fr 0.8fr 0.8fr auto; gap: 10px; align-items: end; }
  @media (max-width: 960px) { .filter-grid { grid-template-columns: 1fr 1fr; } }
  .search-box { position: relative; display: flex; align-items: center; }
  :global(.s-ic) { position: absolute; left: 10px; color: var(--muted); pointer-events: none; }
  .s-in { padding-left: 32px; width: 100%; }
  .reset-b { height: 38px; padding: 0 14px; }

  .pending-pill {
    align-self: center; height: 32px; padding: 0 16px; border-radius: 99px; border: 1px solid rgba(99, 102, 241, 0.5);
    background: rgba(99, 102, 241, 0.22); color: #e0e7ff; font-size: 0.8rem; font-weight: 600; cursor: pointer;
  }

  .hv-split { display: grid; grid-template-columns: minmax(0, 1fr); gap: 14px; align-items: start; }
  .hv-split.with-drawer { grid-template-columns: minmax(0, 1.55fr) minmax(300px, 0.9fr); }
  @media (max-width: 960px) { .hv-split.with-drawer { grid-template-columns: 1fr; } }

  .table-card { padding: 0; overflow: hidden; }
  .empty-msg { padding: 24px; margin: 0; color: var(--muted); font-size: 0.86rem; }
  .tbl-wrap { overflow-x: auto; }
  .hv-table { width: 100%; border-collapse: collapse; font-size: 0.8rem; }
  .hv-table th, .hv-table td { padding: 10px 12px; text-align: left; border-bottom: 1px solid var(--stroke); }
  .hv-table th { font-size: 0.7rem; text-transform: uppercase; letter-spacing: 0.08em; color: var(--muted); background: rgba(15, 23, 42, 0.75); }
  .hv-table tbody tr { cursor: pointer; transition: background 0.12s; }
  .hv-table tbody tr:hover { background: rgba(99, 102, 241, 0.09); }
  .hv-table tbody tr.selected { background: rgba(99, 102, 241, 0.18); }
  .nowrap { white-space: nowrap; }
  .muted-t { color: var(--muted); }
  .mono { font-family: ui-monospace, SFMono-Regular, monospace; }
  .type-col { color: #c7d2fe; font-weight: 600; white-space: nowrap; }
  .summary-col { color: var(--text-secondary); max-width: 360px; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }

  .lvl-badge { display: inline-block; padding: 2px 7px; border-radius: 6px; font-size: 0.68rem; font-weight: 800; letter-spacing: 0.05em; }
  .lvl-badge.info { background: rgba(99, 102, 241, 0.18); color: #a5b4fc; border: 1px solid rgba(99, 102, 241, 0.35); }
  .lvl-badge.warn { background: rgba(245, 158, 11, 0.18); color: #fcd34d; border: 1px solid rgba(245, 158, 11, 0.35); }
  .lvl-badge.error { background: rgba(239, 68, 68, 0.18); color: #fca5a5; border: 1px solid rgba(239, 68, 68, 0.4); }

  .load-more-row { padding: 14px; display: flex; justify-content: center; border-top: 1px solid var(--stroke); }

  .inspector { position: sticky; top: 16px; display: flex; flex-direction: column; gap: 10px; }
  .insp-head { display: flex; justify-content: space-between; align-items: center; gap: 8px; }
  .insp-head > div { display: flex; align-items: center; gap: 8px; min-width: 0; }
  .insp-head strong { font-size: 0.84rem; overflow: hidden; text-overflow: ellipsis; }
  .x-btn { background: transparent; border: 1px solid var(--stroke); border-radius: 7px; color: var(--muted); width: 28px; height: 28px; display: grid; place-items: center; cursor: pointer; }
  .insp-meta { display: flex; justify-content: space-between; font-size: 0.74rem; color: var(--muted); }
  .insp-actions { display: flex; gap: 8px; flex-wrap: wrap; }
  .insp-pre {
    margin: 0; padding: 12px; border-radius: 9px; overflow: auto; max-height: 460px;
    background: rgba(7, 13, 25, 0.82); border: 1px solid var(--stroke);
    font-family: ui-monospace, SFMono-Regular, monospace; font-size: 0.76rem; color: #cbd5e1; line-height: 1.45;
  }

  @media (max-width: 960px) {
    .inspector {
      position: fixed; top: auto; left: 10px; right: 10px; bottom: 12px; z-index: 70;
      max-height: min(70dvh, 560px); overflow-y: auto; padding: 16px;
      background: #0f172a; border-color: rgba(129, 140, 248, 0.45); box-shadow: 0 -12px 40px rgba(0, 0, 0, 0.6);
    }
    .insp-pre { max-height: none; }
    .x-btn { width: 40px; height: 40px; }
  }
  @media (max-width: 900px) {
    .inspector { bottom: calc(64px + env(safe-area-inset-bottom, 0px)); }
  }
  @media (max-width: 900px) {
    .hv-table thead { display: none; }
    .hv-table, .hv-table tbody { display: block; }
    .hv-table tbody tr {
      display: grid; grid-template-columns: auto auto minmax(0, 1fr); align-items: center; gap: 4px 10px;
      padding: 10px 12px; border-bottom: 1px solid var(--stroke);
    }
    .hv-table td { display: block; padding: 0; border: 0; }
    .hv-table td.type-col { overflow: hidden; text-overflow: ellipsis; }
    .hv-table td.entity-col { display: none; }
    .hv-table td.summary-col {
      grid-column: 1 / -1; max-width: none; white-space: normal; overflow-wrap: anywhere;
      display: -webkit-box; -webkit-line-clamp: 2; line-clamp: 2; -webkit-box-orient: vertical;
    }
    .insp-meta { flex-wrap: wrap; gap: 4px 10px; }
  }
</style>
