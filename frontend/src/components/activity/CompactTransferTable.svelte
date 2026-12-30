<script module>
  /** True when the download client can move this row in its queue. @param {any} it */
  export function canReorder(it) {
    return !!it?.caps?.reorder;
  }

  /** True when the download client has priority levels for this row. @param {any} it */
  export function canPrioritize(it) {
    return (it?.caps?.priorities?.length || 0) > 0;
  }

  export const REMOVE_DISARM_MS = 5000;

  /**
   * Milliseconds an armed remove icon stays armed; 0 when its row is no longer on the page or it was armed too long ago.
   *
   * @param {string} armedKey
   * @param {number} armedAt
   * @param {string[]} pageKeys
   * @param {number} now
   */
  export function removeDisarmDelay(armedKey, armedAt, pageKeys, now) {
    if (!pageKeys.includes(armedKey)) return 0;
    return Math.max(0, Math.min(REMOVE_DISARM_MS, armedAt + REMOVE_DISARM_MS - now));
  }
</script>

<script>
  import { t, fmtNum } from '../../lib/i18n.svelte.js';
  import { confirmAction } from '../../lib/stores/confirm.svelte.js';
  import {
    AlertTriangle, ArrowDown, ArrowUp, ArrowUpDown, Ban, ChevronDown, ChevronRight,
    ChevronsDown, ChevronsUp, Download, FolderInput, GripVertical, LayoutList,
    Pause, Play, Rows3, Search, Trash2, Wrench, X
  } from '@lucide/svelte';
  import LiveTransfers from './LiveTransfers.svelte';
  import { itemKey, formatSpeed, fmtSizeMB, fmtETA, fill, statusWord } from './format.js';

  let {
    liveItems = [],
    liveLoaded = true,
    liveLoadFailed = false,
    onRetryLive = null,
    filteredLiveItems = [],
    pageItems = [],
    selectedItems = [],
    liveStats,
    liveStrikes = [],
    maxStrikes = 3,
    liveTorrentsEnabled = false,
    hasDownloader = true,
    onOpenSettings = null,
    isOwner = false,
    canDragReorder = false,
    pageAllSelected = false,
    dlSearch = $bindable(),
    dlFilter = $bindable(),
    dlSortBy = $bindable(),
    dlSortDir = $bindable(),
    dlPageSize = 25,
    onPageSizeChange,
    density = $bindable('compact'),
    speedInBits = false,
    rowBusy = {},
    bulkBusy = false,
    sweepingImport = false,
    selectedKeys = $bindable(),
    bulkRemovePrompt = $bindable(),
    removePromptKey = $bindable(),
    controlItem,
    runSelected,
    clearSelection,
    moveToPosition,
    runImportSweep,
    pager,
    noMatches,
  } = $props();

  let expandedKey = $state('');
  let searchInputEl = $state(null);
  let dragKey = $state('');
  let dropKey = $state('');
  let dropAfter = $state(false);

  const fmtSpeed = (kbps) => formatSpeed(kbps, speedInBits);

  function setDensity(mode) {
    density = mode;
    try {
      window.localStorage?.setItem('vibarr_dl_density', mode);
    } catch {}
  }

  function sortByColumn(col) {
    if (dlSortBy === col) {
      dlSortDir = dlSortDir === 'asc' ? 'desc' : 'asc';
    } else {
      dlSortBy = col;
      dlSortDir = (col === 'name' || col === 'status' || col === 'eta' || col === 'queue') ? 'asc' : 'desc';
    }
  }

  function sortArrow(col) {
    if (dlSortBy !== col) return '';
    return dlSortDir === 'asc' ? ' ▲' : ' ▼';
  }

  function onGlobalKeydown(e) {
    if (e.key === '/' && !e.metaKey && !e.ctrlKey && !e.altKey) {
      const tag = (document.activeElement?.tagName || '').toLowerCase();
      if (tag !== 'input' && tag !== 'textarea' && tag !== 'select') {
        e.preventDefault();
        searchInputEl?.focus();
      }
    } else if (e.key === 'Escape' && document.activeElement === searchInputEl && dlSearch) {
      dlSearch = '';
    }
  }

  function statusTone(it) {
    if (it.stalled || it.state === 'error') return 'rose';
    if (it.state === 'unpacking' || it.state === 'checking') return 'cyan';
    if (it.paused) return 'amber';
    if (it.state === 'downloading') return 'indigo';
    return 'slate';
  }

  function priorityTone(p) {
    const low = String(p || 'normal').toLowerCase();
    if (low === 'force') return 'rose';
    if (low === 'high') return 'indigo';
    if (low === 'low') return 'slate';
    return 'muted';
  }

  function priorityLabel(p) {
    const low = String(p || 'normal').toLowerCase();
    if (low === 'force') return t('Force');
    if (low === 'high') return t('High');
    if (low === 'low') return t('Low');
    return t('Normal');
  }

  // The client's own words when they say more than the state, e.g. why a download is paused.
  const BARE_STATES = new Set(['downloading', 'queued', 'paused', 'unpacking', 'checking', 'completed', 'seeding', 'stalled', 'error', 'waiting']);
  function statusNote(it) {
    const s = String(it?.status || '').trim().replace(/^downloading\s+-\s+/i, '');
    if (!s || BARE_STATES.has(s.toLowerCase())) return '';
    return s;
  }

  const REMOVE_CONFIRM_DELAY_MS = 700;
  let removeArmedAt = 0;

  // The armed icon deletes files on the next click, so it must not stay armed.
  $effect(() => {
    const armed = removePromptKey;
    if (density !== 'compact' || !armed) return undefined;
    const delay = removeDisarmDelay(armed, removeArmedAt, pageItems.map(itemKey), Date.now());
    const timer = setTimeout(() => {
      if (removePromptKey === armed) removePromptKey = '';
    }, delay);
    return () => clearTimeout(timer);
  });

  function strikesFor(item) {
    const found = liveStrikes.find((s) => s.client_id === item.client_id && s.external_id === item.external_id);
    return found ? found.strikes : 0;
  }

  function toggleSelected(it) {
    const key = itemKey(it);
    const next = { ...selectedKeys };
    if (next[key]) delete next[key];
    else next[key] = true;
    selectedKeys = next;
  }

  function togglePageSelected() {
    const next = { ...selectedKeys };
    if (pageAllSelected) {
      for (const it of pageItems) delete next[itemKey(it)];
    } else {
      for (const it of pageItems) next[itemKey(it)] = true;
    }
    selectedKeys = next;
  }

  function toggleExpand(key) {
    removePromptKey = '';
    expandedKey = expandedKey === key ? '' : key;
  }

  function onGripDown(e, it) {
    if (e.button !== 0 || rowBusy[itemKey(it)]) return;
    e.preventDefault();
    e.currentTarget.setPointerCapture(e.pointerId);
    dragKey = itemKey(it);
    dropKey = '';
  }

  function onGripMove(e) {
    if (!dragKey) return;
    const row = document.elementFromPoint(e.clientX, e.clientY)?.closest('[data-dl-key]');
    const overKey = row?.getAttribute('data-dl-key') || '';
    const src = liveItems.find((x) => itemKey(x) === dragKey);
    const over = liveItems.find((x) => itemKey(x) === overKey);
    if (!src || !over || over === src || over.client_id !== src.client_id) {
      dropKey = '';
      return;
    }
    const box = row.getBoundingClientRect();
    dropKey = overKey;
    dropAfter = e.clientY > box.top + box.height / 2;
  }

  function endDrag() {
    dragKey = '';
    dropKey = '';
  }

  async function onGripUp() {
    const src = liveItems.find((x) => itemKey(x) === dragKey);
    const target = liveItems.find((x) => itemKey(x) === dropKey);
    const after = dropAfter;
    endDrag();
    if (!src || !target) return;
    const from = src.queue_position ?? 0;
    let to = (target.queue_position ?? 0) + (after ? 1 : 0);
    if (to > from) to -= 1;
    await moveToPosition(src, to);
  }

  async function onGripKey(e, it) {
    const action = { ArrowUp: 'up', ArrowDown: 'down', Home: 'top', End: 'bottom' }[e.key];
    if (!action) return;
    e.preventDefault();
    const key = itemKey(it);
    await controlItem(it, action);
    document.querySelector(`[data-dl-key="${CSS.escape(key)}"] .ct-grip`)?.focus();
  }
</script>

<svelte:window onkeydown={onGlobalKeydown} />

<div class="ct-surface">
<!-- Clean Single-Row Filter, Search & View Strip -->
<div class="ct-toolbar">
  <div class="ct-filters" role="tablist" aria-label={t('Download queue view filter')}>
    <button type="button" role="tab" aria-selected={dlFilter === 'active'} class="ct-pill" class:active={dlFilter === 'active'} onclick={() => (dlFilter = 'active')}>
      {t('All')} <span class="ct-pill-n tnum">{liveStats.active_count}</span>
    </button>
    <button type="button" role="tab" aria-selected={dlFilter === 'unpacking'} class="ct-pill" class:active={dlFilter === 'unpacking'} onclick={() => (dlFilter = 'unpacking')}>
      <Wrench size={13} /> {t('Unpacking')} <span class="ct-pill-n tnum">{liveStats.unpacking_count}</span>
    </button>
    <button type="button" role="tab" aria-selected={dlFilter === 'paused'} class="ct-pill" class:active={dlFilter === 'paused'} onclick={() => (dlFilter = 'paused')}>
      {t('Paused')} <span class="ct-pill-n tnum">{liveStats.paused_count}</span>
    </button>
    <button type="button" role="tab" aria-selected={dlFilter === 'stalled'} class="ct-pill" class:active={dlFilter === 'stalled'} class:err={liveStats.stalled_count > 0} onclick={() => (dlFilter = 'stalled')}>
      {t('Stalled')} <span class="ct-pill-n tnum">{liveStats.stalled_count}</span>
    </button>
    {#if liveTorrentsEnabled}
      <button type="button" role="tab" aria-selected={dlFilter === 'usenet'} class="ct-pill" class:active={dlFilter === 'usenet'} onclick={() => (dlFilter = 'usenet')}>NZB</button>
      <button type="button" role="tab" aria-selected={dlFilter === 'torrent'} class="ct-pill" class:active={dlFilter === 'torrent'} onclick={() => (dlFilter = 'torrent')}>Torrents</button>
    {/if}
  </div>

  <div class="ct-tools">
    <div class="ct-search-wrap">
      <Search size={15} class="ct-search-ic" />
      <input
        bind:this={searchInputEl}
        id="dl-compact-search"
        name="dl_compact_search"
        type="search"
        class="ct-search"
        placeholder={t('Search queue (/)…')}
        aria-label={t('Search downloads')}
        bind:value={dlSearch}
      />
      {#if dlSearch}
        <button type="button" class="ct-search-clr" aria-label={t('Clear search')} onclick={() => (dlSearch = '')}>
          <X size={14} />
        </button>
      {/if}
    </div>

    <div class="ct-density" role="group" aria-label={t('Row density')}>
      <button
        type="button"
        class="ct-dens-btn"
        class:active={density === 'compact'} aria-pressed={density === 'compact'}
        title={t('Compact table')}
        onclick={() => setDensity('compact')}
      >
        <Rows3 size={15} />
        <span class="hide-xs">{t('Compact')}</span>
      </button>
      <button
        type="button"
        class="ct-dens-btn"
        class:active={density === 'normal'} aria-pressed={density === 'normal'}
        title={t('Detailed cards')}
        onclick={() => setDensity('normal')}
      >
        <LayoutList size={15} />
        <span class="hide-xs">{t('Normal')}</span>
      </button>
    </div>

    <select id="dl-compact-sort" name="dl_compact_sort" aria-label={t('Sort downloads by')} class="ct-sel ct-sort-mob-only" bind:value={dlSortBy}>
      <option value="queue">{t('Queue')}</option>
      <option value="status">{t('Status')}</option>
      <option value="priority">{t('Priority')}</option>
      <option value="progress">{t('Progress')}</option>
      <option value="speed">{t('Speed')}</option>
      <option value="eta">{t('ETA')}</option>
      <option value="size">{t('Size')}</option>
      <option value="name">{t('Name')}</option>
      <option value="client">{t('Client')}</option>
    </select>

    <button
      type="button"
      class="ct-icon-btn ct-sort-mob-only"
      title={t('Toggle sort order')}
      aria-label={t('Toggle sort order')}
      onclick={() => (dlSortDir = dlSortDir === 'asc' ? 'desc' : 'asc')}
    >
      <ArrowUpDown size={15} />
    </button>

    <select id="dl-compact-pagesize" name="dl_compact_pagesize" aria-label={t('Downloads per page')} class="ct-sel hide-sm" value={String(dlPageSize)} onchange={onPageSizeChange}>
      <option value="25">25</option>
      <option value="50">50</option>
      <option value="100">100</option>
      <option value="0">{t('All')}</option>
    </select>

    {#if isOwner}
      <button type="button" class="ct-import-btn" onclick={() => runImportSweep?.()} disabled={sweepingImport}>
        <FolderInput size={15} />
        <span>{sweepingImport ? t('Importing…') : t('Import Ready')}</span>
      </button>
    {/if}
  </div>
</div>

<!-- Contextual Bulk Action Strip (appears only when items are selected) -->
{#if isOwner && selectedItems.length > 0 && density === 'compact'}
  <div class="ct-bulk" role="region" aria-label={t('Selected downloads actions')}>
    <span class="ct-bulk-count tnum">{fill(t('{n} selected'), { n: selectedItems.length })}</span>
    <div class="ct-bulk-acts">
      <button type="button" class="ct-b-btn" disabled={bulkBusy} onclick={() => runSelected('pause')}><Pause size={13} /> {t('Pause')}</button>
      <button type="button" class="ct-b-btn" disabled={bulkBusy} onclick={() => runSelected('resume')}><Play size={13} /> {t('Resume')}</button>
      {#if selectedItems.some(canReorder)}
      <button type="button" class="ct-b-btn" disabled={bulkBusy} onclick={() => runSelected('top')}><ChevronsUp size={13} /> {t('Top')}</button>
      <button type="button" class="ct-b-btn" disabled={bulkBusy} aria-label={t('Move up')} title={t('Move up')} onclick={() => runSelected('up')}><ArrowUp size={13} /></button>
      <button type="button" class="ct-b-btn" disabled={bulkBusy} aria-label={t('Move down')} title={t('Move down')} onclick={() => runSelected('down')}><ArrowDown size={13} /></button>
      <button type="button" class="ct-b-btn" disabled={bulkBusy} onclick={() => runSelected('bottom')}><ChevronsDown size={13} /> {t('Bottom')}</button>
      {/if}
      {#if selectedItems.some(canPrioritize)}
      <select
        id="dl-compact-bulk-prio"
        name="dl_compact_bulk_prio"
        aria-label={t('Set priority for selected downloads')}
        class="ct-b-sel"
        disabled={bulkBusy}
        value=""
        onchange={(e) => {
          const v = e.currentTarget.value;
          e.currentTarget.value = '';
          if (v) runSelected('priority', { priority: v });
        }}
      >
        <option value="">{t('Priority…')}</option>
        <option value="force">{t('Force')}</option>
        <option value="high">{t('High')}</option>
        <option value="normal">{t('Normal')}</option>
        <option value="low">{t('Low')}</option>
      </select>
      {/if}
      {#if bulkRemovePrompt}
        <button type="button" class="ct-b-btn danger" disabled={bulkBusy} onclick={() => runSelected('remove', { delete_files: false })}>{t('Remove')}</button>
        <button type="button" class="ct-b-btn danger" disabled={bulkBusy} onclick={() => runSelected('remove', { delete_files: true })}>{t('Delete Files')}</button>
        <button type="button" class="ct-b-btn danger" disabled={bulkBusy} onclick={() => runSelected('remove', { delete_files: true, blocklist: true })}><Ban size={13} /> {t('Delete & Block')}</button>
        <button type="button" class="ct-b-btn" onclick={() => (bulkRemovePrompt = false)}>{t('Cancel')}</button>
      {:else}
        <button type="button" class="ct-b-btn danger" disabled={bulkBusy} onclick={() => (bulkRemovePrompt = true)}><Trash2 size={13} /> {t('Remove')}</button>
      {/if}
      <button type="button" class="ct-b-btn" onclick={clearSelection}>{t('Clear')}</button>
    </div>
  </div>
{/if}

{#if liveItems.length === 0 && !liveLoaded}
  <section class="ct-table-wrap">
    {#if liveLoadFailed}
      <div class="ct-empty" role="alert">
        <div class="ct-empty-ic"><Download size={26} /></div>
        <h4>{t('Could not load the download queue')}</h4>
        <p>{t('Vibarr did not answer. Nothing was changed; try again in a moment.')}</p>
        {#if onRetryLive}<button type="button" class="v-btn" onclick={() => onRetryLive()}>{t('Retry')}</button>{/if}
      </div>
    {:else}
      <div class="ct-empty" aria-busy="true"><p>{t('Loading the download queue…')}</p></div>
    {/if}
  </section>
{:else if density === 'normal'}
  <div class="ct-normal-pad">
    <LiveTransfers
      {liveItems}
      {filteredLiveItems}
      {pageItems}
      {selectedItems}
      {liveStrikes}
      {maxStrikes}
      {isOwner}
      {canDragReorder}
      {pageAllSelected}
      {dlSearch}
      {dlSortBy}
      {speedInBits}
      {rowBusy}
      {bulkBusy}
      bind:selectedKeys
      bind:bulkRemovePrompt
      bind:removePromptKey
      {controlItem}
      {runSelected}
      {clearSelection}
      {moveToPosition}
      {pager}
      {noMatches}
    />
  </div>
{:else}
  <!-- Crisp Desktop-Grade Tabular Queue (Aligned Columns, Normal Typography, Usenet + Torrents) -->
  <section class="ct-table-wrap">
    {#if filteredLiveItems.length === 0}
      {#if liveItems.length === 0}
        <div class="ct-empty">
          <div class="ct-empty-ic"><Download size={26} /></div>
          {#if isOwner && !hasDownloader}
            <h4>{t('No downloader configured yet')}</h4>
            <p>{t('Add a Usenet provider or enable the built-in torrent engine to start downloading movies and shows.')}</p>
            {#if onOpenSettings}
              <button type="button" class="v-btn" onclick={() => onOpenSettings()}>{t('Configure Downloader')}</button>
            {/if}
          {:else}
            <h4>{t('Download queue is empty')}</h4>
            <p>{t('Active Usenet and torrent downloads appear here with live progress, speed, and instant controls.')}</p>
          {/if}
        </div>
      {:else}
        {@render noMatches()}
      {/if}
    {:else}
      <div class="ct-head">
        <div class="ct-cell ct-col-chk">
          {#if isOwner}
            <input
              id="dl-compact-select-all"
              name="dl_compact_select_all"
              type="checkbox"
              checked={pageAllSelected}
              aria-label={t('Select all downloads on this page')}
              onchange={togglePageSelected}
            />
          {/if}
        </div>
        <button type="button" class="ct-cell ct-th-btn ct-col-st" onclick={() => sortByColumn('status')}>
          {t('Status')}{sortArrow('status')}
        </button>
        <button type="button" class="ct-cell ct-th-btn ct-col-name" onclick={() => sortByColumn('name')}>
          {t('Name')}{sortArrow('name')}
        </button>
        <button type="button" class="ct-cell ct-th-btn ct-col-prio" onclick={() => sortByColumn('priority')}>
          {t('Priority')}{sortArrow('priority')}
        </button>
        <div class="ct-cell ct-col-cat">{t('Type')}</div>
        <button type="button" class="ct-cell ct-th-btn ct-col-prog" onclick={() => sortByColumn('progress')}>
          {t('Progress')}{sortArrow('progress')}
        </button>
        <button type="button" class="ct-cell ct-th-btn num ct-col-size" onclick={() => sortByColumn('size')}>
          {t('Left / Size')}{sortArrow('size')}
        </button>
        <button type="button" class="ct-cell ct-th-btn num ct-col-spd" onclick={() => sortByColumn('speed')}>
          {t('Speed')}{sortArrow('speed')}
        </button>
        <button type="button" class="ct-cell ct-th-btn num ct-col-eta" onclick={() => sortByColumn('eta')}>
          {t('ETA')}{sortArrow('eta')}
        </button>
        <div class="ct-cell num ct-col-act">{t('Actions')}</div>
      </div>

      <div class="ct-body">
        {#each pageItems as it (itemKey(it))}
          {@const key = itemKey(it)}
          {@const busy = !!rowBusy[key]}
          {@const checked = !!selectedKeys[key]}
          {@const expanded = expandedKey === key}
          {@const tone = statusTone(it)}
          {@const strikes = strikesFor(it)}
          {@const pct = Math.max(0, Math.min(100, Number(it.progress_pct) || 0))}
          <div
            class="ct-row-shell"
            class:selected={checked}
            class:expanded
            class:dragging={dragKey === key}
            class:drop-before={dropKey === key && !dropAfter}
            class:drop-after={dropKey === key && dropAfter}
            data-dl-key={key}
          >
            <div class="ct-row">
              <div class="ct-cell ct-col-chk">
                {#if isOwner}
                  {#if canDragReorder && canReorder(it)}
                    <button
                      type="button"
                      class="ct-grip"
                      aria-label={t('Drag or press arrow keys to reorder')}
                      onpointerdown={(e) => onGripDown(e, it)}
                      onpointermove={onGripMove}
                      onpointerup={onGripUp}
                      onpointercancel={endDrag}
                      onkeydown={(e) => onGripKey(e, it)}
                    >
                      <GripVertical size={15} />
                    </button>
                  {/if}
                  <input
                    id={`dl-row-chk-${it.client_id}-${it.external_id}`}
                    name={`dl_row_chk_${it.client_id}_${it.external_id}`}
                    type="checkbox"
                    {checked}
                    aria-label={it.title}
                    onchange={() => toggleSelected(it)}
                  />
                {/if}
              </div>

              <div class="ct-cell ct-col-st">
                <span class={`ct-status ${tone}`}>
                  <span class="ct-dot" class:pulse={it.state === 'downloading'}></span>
                  <span>{statusWord(it)}</span>
                </span>
              </div>

              <button
                type="button"
                class="ct-cell ct-col-name ct-name-btn"
                title={it.title}
                onclick={() => toggleExpand(key)}
                aria-expanded={expanded}
              >
                <span class="ct-chev">
                  {#if expanded}<ChevronDown size={15} />{:else}<ChevronRight size={15} />{/if}
                </span>
                <span class="ct-name-stack">
                  <span class="ct-title">{it.title}</span>
                  {#if statusNote(it)}
                    <span class={`ct-note ${tone}`} title={statusNote(it)}>{statusNote(it)}</span>
                  {/if}
                </span>
                {#if strikes > 0}
                  <span class="ct-strike" title={t('Stall strikes')}>
                    <AlertTriangle size={12} /> {strikes}/{maxStrikes}
                  </span>
                {/if}
              </button>

              <div class="ct-cell ct-col-prio">
                <span class={`ct-prio ${priorityTone(it.priority)}`}>{priorityLabel(it.priority)}</span>
              </div>

              <div class="ct-cell ct-col-cat">
                <span class="ct-proto" class:tor={it.protocol === 'torrent'}>
                  {it.protocol === 'torrent' ? t('Torrent') : 'NZB'}
                </span>
                {#if it.category && !['vibarr', 'default', 'usenet', 'torrent', 'nzb'].includes(String(it.category).toLowerCase())}
                  <span class="ct-cat" title={it.category}>{it.category}</span>
                {/if}
              </div>

              <div class="ct-cell ct-col-prog">
                <div class="ct-prog-top">
                  <div class="ct-bar" aria-hidden="true">
                    <div class={`ct-bar-fill ${tone}`} style={`width:${pct.toFixed(1)}%`}></div>
                  </div>
                  <span class="ct-pct tnum">{fmtNum(pct, 0)}%</span>
                </div>
                <div class="ct-mob-sub tnum">
                  <span class={`ct-mob-st ${tone}`}>{statusWord(it)}</span>
                  <span>·</span>
                  <span>{it.protocol === 'torrent' ? t('Torrent') : 'NZB'}</span>
                  {#if (it.speed_kbps || 0) > 0}<span>· {fmtSpeed(it.speed_kbps)}</span>{/if}
                  {#if (it.remaining_mb || 0) > 0}<span>· {fmtSizeMB(it.remaining_mb)}</span>{/if}
                  {#if (it.eta_seconds || 0) > 0}<span>· {fmtETA(it.eta_seconds)}</span>{/if}
                </div>
              </div>

              <div class="ct-cell num ct-col-size tnum">
                {#if (it.remaining_mb || 0) > 0 && (it.size_mb || 0) > 0}
                  <span class="ct-left">{fmtSizeMB(it.remaining_mb)}</span>
                  <span class="ct-of">/ {fmtSizeMB(it.size_mb)}</span>
                {:else}
                  <span>{fmtSizeMB(it.size_mb || 0)}</span>
                {/if}
              </div>

              <div class="ct-cell num ct-col-spd tnum" class:live={(it.speed_kbps || 0) > 0}>
                {(it.speed_kbps || 0) > 0 ? fmtSpeed(it.speed_kbps) : '—'}
              </div>

              <div class="ct-cell num ct-col-eta tnum">
                {(it.eta_seconds || 0) > 0 ? fmtETA(it.eta_seconds) : '—'}
              </div>

              <div class="ct-cell num ct-col-act">
                {#if isOwner}
                  <button
                    type="button"
                    class="ct-act-ic"
                    class:resume={it.paused}
                    class:pause={!it.paused}
                    disabled={busy}
                    title={it.paused ? t('Resume') : t('Pause')}
                    aria-label={it.paused ? t('Resume') : t('Pause')}
                    onclick={() => controlItem(it, it.paused ? 'resume' : 'pause')}
                  >
                    {#if it.paused}<Play size={14} />{:else}<Pause size={14} />{/if}
                  </button>
                  <button
                    type="button"
                    class="ct-act-ic danger"
                    class:confirm={removePromptKey === key}
                    disabled={busy}
                    title={removePromptKey === key ? t('Click again to confirm delete') : t('Remove and delete files')}
                    aria-label={t('Remove and delete files')}
                    onclick={() => {
                      if (removePromptKey === key) {
                        // A double-click must not delete files: the confirming click has to come a moment later.
                        if (Date.now() - removeArmedAt < REMOVE_CONFIRM_DELAY_MS) return;
                        removePromptKey = '';
                        controlItem(it, 'remove', { delete_files: true });
                      } else {
                        removePromptKey = key;
                        removeArmedAt = Date.now();
                        expandedKey = key;
                      }
                    }}
                  >
                    <Trash2 size={14} />
                  </button>
                {/if}
              </div>
            </div>

            {#if expanded}
              <div class="ct-detail">
                <div class="ct-detail-meta">
                  <span><strong>{t('Client')}:</strong> {it.client_name || 'Vibarr'}</span>
                  {#if it.status}<span><strong>{t('Status')}:</strong> {it.status}</span>{/if}
                  {#if it.category}<span><strong>{t('Category')}:</strong> {it.category}</span>{/if}
                  {#if it.protocol === 'torrent'}
                    {#if it.seeders != null || it.leechers != null}
                      <span class="tnum"><strong>{t('Peers')}:</strong> {it.seeders ?? 0}S / {it.leechers ?? 0}L</span>
                    {/if}
                    {#if (it.upload_kbps || 0) > 0}
                      <span class="tnum"><strong>{t('Upload')}:</strong> {fmtSpeed(it.upload_kbps)}</span>
                    {/if}
                  {/if}
                </div>

                {#if isOwner}
                  <div class="ct-detail-acts">
                    {#if canReorder(it)}
                    <div class="ct-move-grp">
                      <button type="button" class="ct-b-btn" disabled={busy} title={t('Move to top')} onclick={() => controlItem(it, 'top')}><ChevronsUp size={13} /></button>
                      <button type="button" class="ct-b-btn" disabled={busy} title={t('Move up')} onclick={() => controlItem(it, 'up')}><ArrowUp size={13} /></button>
                      <button type="button" class="ct-b-btn" disabled={busy} title={t('Move down')} onclick={() => controlItem(it, 'down')}><ArrowDown size={13} /></button>
                      <button type="button" class="ct-b-btn" disabled={busy} title={t('Move to bottom')} onclick={() => controlItem(it, 'bottom')}><ChevronsDown size={13} /></button>
                    </div>
                    {/if}
                    {#if canPrioritize(it)}
                    <select
                      id={`dl-row-prio-${it.client_id}-${it.external_id}`}
                      name={`dl_row_prio_${it.client_id}_${it.external_id}`}
                      aria-label={t('Priority')}
                      class="ct-b-sel"
                      disabled={busy}
                      value={(it.priority || 'normal').toLowerCase()}
                      onchange={(e) => controlItem(it, 'priority', { priority: e.currentTarget.value })}
                    >
                      <option value="force">{t('Force')}</option>
                      <option value="high">{t('High')}</option>
                      <option value="normal">{t('Normal')}</option>
                      <option value="low">{t('Low')}</option>
                    </select>
                    {/if}
                    <button
                      type="button"
                      class="ct-b-btn danger"
                      disabled={busy}
                      onclick={async () => {
                        const ok = await confirmAction({
                          title: t('Remove Only'),
                          message: it.title || t('Remove'),
                          confirmLabel: t('Remove'),
                          tone: 'danger',
                        });
                        if (!ok) return;
                        removePromptKey = '';
                        controlItem(it, 'remove', { delete_files: false });
                      }}
                    >
                      {t('Remove Only')}
                    </button>
                    <button
                      type="button"
                      class="ct-b-btn danger"
                      disabled={busy}
                      onclick={() => {
                        if (!confirm(`${t('Remove this download and delete its files from disk?')}\n\n${it.title || ''}`)) return;
                        removePromptKey = '';
                        controlItem(it, 'remove', { delete_files: true });
                      }}
                    >
                      {t('Delete Files')}
                    </button>
                    <button
                      type="button"
                      class="ct-b-btn danger"
                      disabled={busy}
                      onclick={() => {
                        if (!confirm(`${t('Delete files and blocklist this release so it is not grabbed again?')}\n\n${it.title || ''}`)) return;
                        removePromptKey = '';
                        controlItem(it, 'remove', { delete_files: true, blocklist: true });
                      }}
                    >
                      <Ban size={13} /> {t('Delete & Blocklist')}
                    </button>
                  </div>
                {/if}
              </div>
            {/if}
          </div>
        {/each}
      </div>

      <div class="ct-foot">
        {@render pager()}
      </div>
    {/if}
  </section>
{/if}
</div>

<style>
  .ct-surface {
    margin: 14px 18px 24px;
    border-radius: 14px;
    background: rgba(11, 17, 32, 0.8);
    border: 1px solid rgba(148, 163, 184, 0.14);
    box-shadow: 0 14px 36px rgba(2, 6, 23, 0.45), inset 0 1px 0 rgba(255, 255, 255, 0.04);
    overflow: hidden;
  }
  .ct-toolbar {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 10px;
    flex-wrap: wrap;
    padding: 11px 16px;
    background: linear-gradient(180deg, rgba(16, 24, 44, 0.92), rgba(11, 18, 34, 0.88));
    border-bottom: 1px solid rgba(148, 163, 184, 0.13);
  }
  .ct-filters {
    display: inline-flex;
    align-items: center;
    gap: 2px;
    flex-wrap: wrap;
    padding: 3px;
    border-radius: 10px;
    background: rgba(6, 10, 22, 0.72);
    border: 1px solid rgba(148, 163, 184, 0.14);
  }
  .ct-pill {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    height: 28px;
    padding: 0 11px;
    border-radius: 7px;
    border: 1px solid transparent;
    background: transparent;
    color: #94a3b8;
    font-size: 0.79rem;
    font-weight: 600;
    cursor: pointer;
    transition: background 0.14s ease, color 0.14s ease, border-color 0.14s ease;
  }
  .ct-pill:hover { color: #e2e8f0; background: rgba(148, 163, 184, 0.08); }
  .ct-pill.active {
    background: linear-gradient(135deg, rgba(99, 102, 241, 0.28), rgba(56, 189, 248, 0.18));
    border-color: rgba(129, 140, 248, 0.48);
    color: #f8fafc;
    box-shadow: inset 0 1px 0 rgba(255, 255, 255, 0.08);
  }
  .ct-pill.err { color: #fda4af; }
  .ct-pill.err.active { background: rgba(244, 63, 94, 0.22); border-color: rgba(244, 63, 94, 0.5); color: #fff; }
  .ct-pill-n {
    font-size: 0.72rem;
    color: #94a3b8;
    font-weight: 700;
  }
  .ct-pill.active .ct-pill-n { color: #c7d2fe; }

  .ct-tools {
    display: flex;
    align-items: center;
    gap: 7px;
    flex-wrap: wrap;
  }
  .ct-search-wrap {
    position: relative;
    width: 224px;
  }
  :global(.ct-search-ic) {
    position: absolute;
    left: 10px;
    top: 50%;
    transform: translateY(-50%);
    color: #64748b;
    pointer-events: none;
  }
  .ct-search {
    width: 100%;
    height: 32px;
    padding: 0 28px 0 31px;
    border-radius: 8px;
    border: 1px solid rgba(148, 163, 184, 0.18);
    background: rgba(6, 10, 22, 0.72);
    color: #f8fafc;
    font-size: 0.8rem;
    transition: border-color 0.14s ease, box-shadow 0.14s ease;
  }
  .ct-search::placeholder { color: #64748b; }
  .ct-search:focus {
    outline: none;
    border-color: rgba(129, 140, 248, 0.65);
    box-shadow: 0 0 0 3px rgba(99, 102, 241, 0.16);
  }
  .ct-search-clr {
    position: absolute;
    right: 4px;
    top: 50%;
    transform: translateY(-50%);
    width: 24px;
    height: 24px;
    border: none;
    border-radius: 6px;
    background: transparent;
    color: #94a3b8;
    display: grid;
    place-items: center;
    cursor: pointer;
  }
  .ct-search-clr:hover { color: #fff; background: rgba(148, 163, 184, 0.14); }

  .ct-density {
    display: inline-flex;
    padding: 2px;
    height: 32px;
    border-radius: 8px;
    background: rgba(6, 10, 22, 0.72);
    border: 1px solid rgba(148, 163, 184, 0.16);
  }
  .ct-dens-btn {
    display: inline-flex;
    align-items: center;
    gap: 5px;
    height: 26px;
    padding: 0 9px;
    border: none;
    border-radius: 6px;
    background: transparent;
    color: #94a3b8;
    font-size: 0.77rem;
    font-weight: 600;
    cursor: pointer;
    transition: background 0.14s ease, color 0.14s ease;
  }
  .ct-dens-btn:hover { color: #e2e8f0; }
  .ct-dens-btn.active {
    background: rgba(99, 102, 241, 0.28);
    color: #f8fafc;
  }
  .ct-sel {
    appearance: none;
    -webkit-appearance: none;
    height: 32px;
    padding: 0 28px 0 11px;
    border-radius: 8px;
    border: 1px solid rgba(148, 163, 184, 0.18);
    background-color: rgba(15, 23, 42, 0.85);
    background-image: url("data:image/svg+xml,%3Csvg xmlns='http://www.w3.org/2000/svg' width='12' height='12' viewBox='0 0 24 24' fill='none' stroke='%2394a3b8' stroke-width='2.4' stroke-linecap='round' stroke-linejoin='round'%3E%3Cpath d='m6 9 6 6 6-6'/%3E%3C/svg%3E");
    background-repeat: no-repeat;
    background-position: right 9px center;
    color: #e2e8f0;
    font-size: 0.79rem;
    font-weight: 600;
    cursor: pointer;
    transition: border-color 0.14s ease, color 0.14s ease;
  }
  .ct-sel:hover { border-color: rgba(129, 140, 248, 0.5); color: #fff; }
  .ct-sel:focus { outline: none; border-color: rgba(129, 140, 248, 0.65); }

  .ct-icon-btn {
    width: 32px;
    height: 32px;
    border-radius: 8px;
    border: 1px solid rgba(148, 163, 184, 0.18);
    background: rgba(15, 23, 42, 0.85);
    color: #cbd5e1;
    display: grid;
    place-items: center;
    cursor: pointer;
    transition: border-color 0.14s ease, color 0.14s ease, background 0.14s ease;
  }
  .ct-icon-btn:hover { border-color: rgba(129, 140, 248, 0.55); background: rgba(99, 102, 241, 0.14); color: #fff; }

  .ct-import-btn {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    height: 32px;
    padding: 0 12px;
    border-radius: 8px;
    border: 1px solid rgba(129, 140, 248, 0.48);
    background: linear-gradient(135deg, rgba(99, 102, 241, 0.28), rgba(56, 189, 248, 0.18));
    color: #eef2ff;
    font-size: 0.79rem;
    font-weight: 600;
    cursor: pointer;
    box-shadow: inset 0 1px 0 rgba(255, 255, 255, 0.08);
    transition: all 0.14s ease;
  }
  .ct-import-btn:hover:not(:disabled) {
    border-color: rgba(129, 140, 248, 0.75);
    background: linear-gradient(135deg, rgba(99, 102, 241, 0.4), rgba(56, 189, 248, 0.26));
    color: #fff;
  }

  .ct-bulk {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 10px;
    flex-wrap: wrap;
    padding: 8px 16px;
    background: linear-gradient(90deg, rgba(99, 102, 241, 0.16), rgba(56, 189, 248, 0.08));
    border-bottom: 1px solid rgba(129, 140, 248, 0.3);
  }
  .ct-bulk-count { font-size: 0.8rem; font-weight: 700; color: #e0e7ff; }
  .ct-bulk-acts { display: flex; align-items: center; gap: 6px; flex-wrap: wrap; }
  .ct-b-btn {
    display: inline-flex;
    align-items: center;
    gap: 5px;
    height: 29px;
    padding: 0 9px;
    border-radius: 7px;
    border: 1px solid rgba(148, 163, 184, 0.22);
    background: rgba(15, 23, 42, 0.86);
    color: #e2e8f0;
    font-size: 0.77rem;
    font-weight: 600;
    cursor: pointer;
    transition: all 0.14s ease;
  }
  .ct-b-btn:hover:not(:disabled) { border-color: rgba(129, 140, 248, 0.6); color: #fff; background: rgba(30, 41, 59, 0.9); }
  .ct-b-btn.danger { border-color: rgba(244, 63, 94, 0.42); color: #fda4af; }
  .ct-b-btn.danger:hover:not(:disabled) { background: rgba(244, 63, 94, 0.22); border-color: rgba(244, 63, 94, 0.7); color: #fff; }
  .ct-b-sel {
    appearance: none;
    -webkit-appearance: none;
    height: 29px;
    padding: 0 26px 0 9px;
    border-radius: 7px;
    border: 1px solid rgba(148, 163, 184, 0.22);
    background-color: rgba(15, 23, 42, 0.9);
    background-image: url("data:image/svg+xml,%3Csvg xmlns='http://www.w3.org/2000/svg' width='11' height='11' viewBox='0 0 24 24' fill='none' stroke='%2394a3b8' stroke-width='2.4' stroke-linecap='round' stroke-linejoin='round'%3E%3Cpath d='m6 9 6 6 6-6'/%3E%3C/svg%3E");
    background-repeat: no-repeat;
    background-position: right 8px center;
    color: #f1f5f9;
    font-size: 0.77rem;
    font-weight: 600;
    cursor: pointer;
  }
  .ct-b-sel:hover { border-color: rgba(129, 140, 248, 0.55); }

  .ct-normal-pad { padding: 16px; }

  .ct-table-wrap {
    width: 100%;
    background: transparent;
  }
  .ct-head,
  .ct-row {
    display: grid;
    grid-template-columns: 52px 128px minmax(220px, 1fr) 86px 96px 184px 136px 98px 82px 84px;
    align-items: center;
    padding: 0 12px;
  }
  .ct-cell {
    padding: 0 10px;
    min-width: 0;
    display: flex;
    align-items: center;
  }
  .ct-cell.num {
    justify-content: flex-end;
    text-align: right;
  }
  .ct-head {
    height: 36px;
    background: rgba(8, 13, 26, 0.72);
    border-bottom: 1px solid rgba(148, 163, 184, 0.14);
    font-size: 0.7rem;
    font-weight: 700;
    text-transform: uppercase;
    letter-spacing: 0.06em;
    color: #64748b;
  }
  .ct-th-btn {
    height: 100%;
    border: none;
    background: transparent;
    color: inherit;
    font: inherit;
    text-transform: inherit;
    letter-spacing: inherit;
    cursor: pointer;
    white-space: nowrap;
    transition: color 0.14s ease;
  }
  .ct-th-btn:hover { color: #e2e8f0; }

  .ct-row-shell {
    position: relative;
    border-bottom: 1px solid rgba(148, 163, 184, 0.08);
    transition: background 0.14s ease;
  }
  .ct-row-shell:last-child { border-bottom: none; }
  .ct-row-shell:nth-child(even) { background: rgba(15, 23, 42, 0.26); }
  .ct-row-shell:hover { background: rgba(99, 102, 241, 0.08); }
  .ct-row-shell.selected {
    background: rgba(99, 102, 241, 0.14);
    box-shadow: inset 3px 0 0 #818cf8;
  }
  .ct-row-shell.drop-before { box-shadow: inset 0 2px 0 #818cf8; }
  .ct-row-shell.drop-after { box-shadow: inset 0 -2px 0 #818cf8; }

  .ct-row {
    min-height: 46px;
    padding-top: 6px;
    padding-bottom: 6px;
    font-size: 0.85rem;
    color: #e2e8f0;
  }
  .ct-col-chk { justify-content: center; gap: 5px; padding: 0 4px; }
  .ct-col-chk input {
    appearance: none;
    -webkit-appearance: none;
    width: 16px;
    height: 16px;
    margin: 0;
    border-radius: 5px;
    border: 1px solid rgba(148, 163, 184, 0.34);
    background: rgba(15, 23, 42, 0.88);
    cursor: pointer;
    display: grid;
    place-items: center;
    flex-shrink: 0;
    transition: all 0.14s ease;
  }
  .ct-col-chk input:hover {
    border-color: rgba(129, 140, 248, 0.72);
    background: rgba(30, 41, 59, 0.92);
  }
  .ct-col-chk input:checked {
    border-color: #818cf8;
    background-color: #6366f1;
    background-image: url("data:image/svg+xml,%3Csvg xmlns='http://www.w3.org/2000/svg' width='11' height='11' viewBox='0 0 24 24' fill='none' stroke='%23ffffff' stroke-width='3.2' stroke-linecap='round' stroke-linejoin='round'%3E%3Cpath d='M20 6 9 17l-5-5'/%3E%3C/svg%3E");
    background-repeat: no-repeat;
    background-position: center;
    box-shadow: 0 0 0 2px rgba(99, 102, 241, 0.22);
  }
  .ct-grip {
    border: none;
    background: transparent;
    color: #475569;
    padding: 2px;
    cursor: grab;
    display: inline-flex;
    transition: color 0.14s ease;
  }
  .ct-grip:hover { color: #a5b4fc; }

  .ct-status {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    height: 25px;
    padding: 0 9px;
    border-radius: 999px;
    font-size: 0.75rem;
    font-weight: 700;
    white-space: nowrap;
    border: 1px solid transparent;
  }
  .ct-dot { width: 6px; height: 6px; border-radius: 50%; background: currentColor; }
  .ct-dot.pulse { box-shadow: 0 0 8px currentColor; }
  .ct-status.indigo { background: rgba(99, 102, 241, 0.18); border-color: rgba(129, 140, 248, 0.36); color: #c7d2fe; }
  .ct-status.cyan { background: rgba(6, 182, 212, 0.16); border-color: rgba(34, 211, 238, 0.34); color: #67e8f9; }
  .ct-status.amber { background: rgba(245, 158, 11, 0.15); border-color: rgba(251, 191, 36, 0.3); color: #fde68a; }
  .ct-status.rose { background: rgba(244, 63, 94, 0.18); border-color: rgba(251, 113, 133, 0.35); color: #fda4af; }
  .ct-status.slate { background: rgba(148, 163, 184, 0.14); border-color: rgba(148, 163, 184, 0.24); color: #cbd5e1; }

  .ct-name-btn {
    gap: 7px;
    border: none;
    background: transparent;
    color: #f8fafc;
    font-size: 0.87rem;
    font-weight: 600;
    text-align: left;
    cursor: pointer;
    width: 100%;
  }
  .ct-name-btn:hover .ct-title { color: #ffffff; }
  .ct-chev { color: #475569; flex-shrink: 0; display: inline-flex; transition: color 0.14s ease; }
  .ct-name-btn:hover .ct-chev { color: #a5b4fc; }
  .ct-title { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; min-width: 0; }
  .ct-name-stack { display: flex; flex-direction: column; min-width: 0; text-align: left; }
  .ct-note { font-size: 0.76rem; font-weight: 500; color: #94a3b8; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
  .ct-note.amber { color: #fcd34d; }
  .ct-note.rose { color: #fda4af; }
  .ct-strike {
    display: inline-flex;
    align-items: center;
    gap: 4px;
    padding: 2px 7px;
    border-radius: 6px;
    background: rgba(245, 158, 11, 0.2);
    color: #fde68a;
    font-size: 0.72rem;
    font-weight: 700;
    flex-shrink: 0;
  }

  .ct-prio {
    font-size: 0.78rem;
    font-weight: 600;
    white-space: nowrap;
  }
  .ct-prio.rose { color: #fda4af; }
  .ct-prio.indigo { color: #a5b4fc; }
  .ct-prio.muted { color: #94a3b8; }
  .ct-prio.slate { color: #64748b; }

  .ct-col-cat { gap: 6px; }
  .ct-proto {
    padding: 2px 6px;
    border-radius: 5px;
    background: rgba(99, 102, 241, 0.18);
    border: 1px solid rgba(129, 140, 248, 0.28);
    color: #c7d2fe;
    font-size: 0.67rem;
    font-weight: 800;
    letter-spacing: 0.04em;
    flex-shrink: 0;
  }
  .ct-proto.tor { background: rgba(16, 185, 129, 0.16); border-color: rgba(52, 211, 153, 0.3); color: #6ee7b7; }
  .ct-cat { font-size: 0.8rem; color: #cbd5e1; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }

  .ct-row .ct-col-prog { flex-direction: column; align-items: stretch; gap: 4px; }
  .ct-prog-top { display: flex; align-items: center; gap: 9px; width: 100%; }
  .ct-mob-sub { display: none; }
  .ct-bar {
    flex: 1;
    height: 6px;
    border-radius: 999px;
    background: rgba(148, 163, 184, 0.14);
    overflow: hidden;
  }
  .ct-bar-fill { height: 100%; border-radius: 999px; transition: width 0.25s ease; }
  .ct-bar-fill.indigo { background: linear-gradient(90deg, #6366f1, #38bdf8); box-shadow: 0 0 10px rgba(99, 102, 241, 0.55); }
  .ct-bar-fill.cyan { background: linear-gradient(90deg, #06b6d4, #67e8f9); box-shadow: 0 0 8px rgba(6, 182, 212, 0.45); }
  .ct-bar-fill.amber { background: #f59e0b; }
  .ct-bar-fill.rose { background: #f43f5e; }
  .ct-bar-fill.slate { background: #64748b; }
  .ct-pct { font-size: 0.8rem; font-weight: 700; color: #e2e8f0; width: 36px; text-align: right; }

  .ct-col-size { gap: 4px; font-size: 0.82rem; color: #e2e8f0; white-space: nowrap; }
  .ct-of { color: #64748b; font-size: 0.76rem; }
  .ct-col-spd { font-size: 0.82rem; color: #64748b; font-weight: 600; white-space: nowrap; }
  .ct-col-spd.live { color: #38bdf8; font-weight: 700; }
  .ct-col-eta { font-size: 0.82rem; color: #94a3b8; white-space: nowrap; }

  .ct-col-act { gap: 5px; }
  .ct-act-ic {
    width: 30px;
    height: 30px;
    border-radius: 8px;
    border: 1px solid rgba(148, 163, 184, 0.16);
    background: rgba(15, 23, 42, 0.74);
    color: #94a3b8;
    display: grid;
    place-items: center;
    cursor: pointer;
    transition: all 0.14s ease;
  }
  .ct-act-ic:hover:not(:disabled) { border-color: rgba(129, 140, 248, 0.55); background: rgba(99, 102, 241, 0.16); color: #fff; }
  .ct-act-ic.resume:hover:not(:disabled) { border-color: rgba(52, 211, 153, 0.6); background: rgba(16, 185, 129, 0.18); color: #6ee7b7; }
  .ct-act-ic.pause:hover:not(:disabled) { border-color: rgba(251, 191, 36, 0.55); background: rgba(245, 158, 11, 0.16); color: #fde68a; }
  .ct-act-ic.danger:hover:not(:disabled),
  .ct-act-ic.danger.confirm { border-color: rgba(244, 63, 94, 0.65); background: rgba(244, 63, 94, 0.2); color: #fda4af; }

  .ct-detail {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 14px;
    flex-wrap: wrap;
    padding: 11px 18px 13px 68px;
    background: rgba(6, 10, 22, 0.58);
    border-top: 1px dashed rgba(148, 163, 184, 0.14);
  }
  .ct-detail-meta {
    display: flex;
    align-items: center;
    gap: 16px;
    flex-wrap: wrap;
    font-size: 0.8rem;
    color: #cbd5e1;
  }
  .ct-detail-meta strong { color: #f8fafc; font-weight: 600; }
  .ct-detail-acts { display: flex; align-items: center; gap: 6px; flex-wrap: wrap; }
  .ct-move-grp { display: inline-flex; gap: 4px; }

  .ct-foot {
    padding: 9px 16px;
    background: rgba(8, 13, 25, 0.58);
    border-top: 1px solid rgba(148, 163, 184, 0.11);
  }
  .ct-empty {
    display: flex;
    flex-direction: column;
    align-items: center;
    justify-content: center;
    gap: 10px;
    padding: 54px 20px;
    text-align: center;
    color: #94a3b8;
  }
  .ct-empty-ic {
    width: 48px;
    height: 48px;
    border-radius: 13px;
    display: grid;
    place-items: center;
    background: linear-gradient(135deg, rgba(99, 102, 241, 0.2), rgba(56, 189, 248, 0.14));
    border: 1px solid rgba(129, 140, 248, 0.34);
    color: #a5b4fc;
  }
  .ct-empty h4 { margin: 0; font-size: 1rem; color: #f8fafc; }
  .ct-empty p { margin: 0; font-size: 0.84rem; max-width: 460px; }

  @media (max-width: 1180px) {
    .ct-head,
    .ct-row {
      grid-template-columns: 48px 118px minmax(190px, 1fr) 110px 164px 128px 92px 78px 80px;
    }
    .ct-col-prio { display: none; }
  }
  @media (max-width: 960px) {
    .ct-surface { margin: 12px 12px 20px; }
    .ct-head,
    .ct-row {
      grid-template-columns: 44px 110px minmax(165px, 1fr) 146px 88px 74px 78px;
    }
    .ct-col-cat,
    .ct-col-size { display: none; }
  }

  @media (max-width: 768px) {
    .ct-surface { margin: 10px 10px 16px; border-radius: 12px; }
    .ct-toolbar { padding: 10px 12px; }
    .ct-search-wrap { width: 100%; flex: 1 1 100%; }
    .ct-tools { width: 100%; }
    .hide-sm { display: none; }
    .ct-head { display: none; }
    .ct-row {
      display: grid;
      grid-template-columns: auto 1fr auto;
      grid-template-areas:
        "chk name act"
        "prog prog prog";
      gap: 8px 8px;
      padding: 12px 12px;
    }
    .ct-cell { padding: 0 2px; }
    .ct-col-chk { grid-area: chk; }
    .ct-col-name { grid-area: name; }
    .ct-col-act { grid-area: act; }
    .ct-col-prog { grid-area: prog; }
    .ct-mob-sub {
      display: flex;
      align-items: center;
      gap: 6px;
      flex-wrap: wrap;
      font-size: 0.78rem;
      color: #cbd5e1;
    }
    .ct-mob-st { font-weight: 700; }
    .ct-mob-st.indigo { color: #a5b4fc; }
    .ct-mob-st.cyan { color: #67e8f9; }
    .ct-mob-st.amber { color: #fde68a; }
    .ct-mob-st.rose { color: #fda4af; }
    .ct-col-st,
    .ct-col-prio,
    .ct-col-cat,
    .ct-col-size,
    .ct-col-spd,
    .ct-col-eta { display: none; }
    .ct-act-ic { width: 38px; height: 38px; }
    .ct-detail { padding: 12px; }
    .ct-title, .ct-note {
      white-space: normal;
      overflow-wrap: anywhere;
      display: -webkit-box;
      -webkit-line-clamp: 2;
      line-clamp: 2;
      -webkit-box-orient: vertical;
    }
  }
  @media (max-width: 480px) {
    .hide-xs { display: none; }
  }
  .ct-sort-mob-only { display: none; }
  @media (max-width: 720px) {
    .ct-sort-mob-only { display: inline-flex; }
  }
</style>
