<script>
  import { t, fmtNum, tf } from '../../lib/i18n.svelte.js';
  import {
    AlertTriangle, ArrowDown, ArrowUp, Ban, ChevronsDown, ChevronsUp, Download, GripVertical, Pause, Play, Trash2
  } from '@lucide/svelte';
  import { itemKey, formatSpeed, fmtSizeMB, fmtETA, fill, statusWord, downloadStage } from './format.js';

  let {
    liveItems = [],
    filteredLiveItems = [],
    pageItems = [],
    selectedItems = [],
    liveStrikes = [],
    maxStrikes = 3,
    isOwner = false,
    canDragReorder = false,
    pageAllSelected = false,
    dlSearch = '',
    dlSortBy = 'queue',
    speedInBits = false,
    rowBusy = {},
    bulkBusy = false,
    selectedKeys = $bindable(),
    bulkRemovePrompt = $bindable(),
    removePromptKey = $bindable(),
    controlItem,
    runSelected,
    clearSelection,
    moveToPosition,
    pager,
    noMatches,
  } = $props();

  let dragKey = $state('');
  let dropKey = $state('');
  let dropAfter = $state(false);

  const fmtSpeed = (kbps) => formatSpeed(kbps, speedInBits);

  // Optional live detail appended to status (e.g. unpack progress or connection cap notice).
  function statusDetail(it) {
    const raw = String(it?.status || '').trim();
    if (!raw) return '';
    const idx = raw.indexOf(' - ');
    if (idx > 0 && idx + 3 < raw.length) {
      return raw.slice(idx + 3).trim();
    }
    if (it?.paused && raw.toLowerCase() !== 'paused') {
      return raw;
    }
    return '';
  }

  const STAGES = ['Downloading', 'Verifying', 'Repairing', 'Unpacking', 'Importing', 'Done'];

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

  // Drag-to-reorder uses pointer events so the same handle works with a mouse, a pen and a finger.
  function onGripDown(e, it) {
    if (e.button !== 0 || rowBusy[itemKey(it)]) return;
    e.preventDefault();
    e.currentTarget.setPointerCapture(e.pointerId);
    dragKey = itemKey(it);
    dropKey = '';
  }

  function onGripMove(e) {
    if (!dragKey) return;
    const edge = 70;
    if (e.clientY < edge) window.scrollBy(0, -14);
    else if (e.clientY > window.innerHeight - edge) window.scrollBy(0, 14);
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

  // The same handle works from the keyboard: arrow keys move one place, Home and End jump to the ends.
  async function onGripKey(e, it) {
    const action = { ArrowUp: 'up', ArrowDown: 'down', Home: 'top', End: 'bottom' }[e.key];
    if (!action) return;
    e.preventDefault();
    const key = itemKey(it);
    await controlItem(it, action);
    // The row has moved in the list; keep the keyboard on its handle so the next key press still works.
    document.querySelector(`[data-dl-key="${CSS.escape(key)}"] .dm-grip`)?.focus();
  }
</script>

<!-- Unified Live Transfers List -->
<div class="v-card">
  <div class="card-head">
    <div>
      <h3 class="sec-title">Active Transfers</h3>
    </div>
    {#if isOwner && filteredLiveItems.length > 1 && !canDragReorder}
      <span class="item-meta">{t('To drag downloads into a new order, use Sort: Queue Order (Asc) on the Active view with the search box empty.')}</span>
    {/if}
  </div>
  {#if filteredLiveItems.length === 0}
    {#if liveItems.length === 0}
      <div class="dm-empty">
        <div class="empty-ring"><Download size={24} /></div>
        <h4>{t('Nothing is downloading yet')}</h4>
        <p>{t('When you add a movie or show, Vibarr searches for it and the download appears here with live progress.')}</p>
        {#if isOwner}
          <ol class="dm-empty-steps">
            <li><a href="#config-indexers">{t('Add an indexer')}</a> <span>{t('so Vibarr knows where to search.')}</span></li>
            <li><a href="#config-clients">{t('Add your downloader')}</a> <span>{t('so Vibarr has something to download with.')}</span></li>
            <li><a href="#media-collection">{t('Add a movie or show')}</a> <span>{t('and Vibarr takes it from there.')}</span></li>
          </ol>
        {/if}
      </div>
    {:else if dlSearch.trim()}
      {@render noMatches()}
    {:else}
      <div class="empty-inline">
        <Download size={18} />
        <span>{t('No downloads in this view right now.')}</span>
      </div>
    {/if}
  {:else}
    {#if isOwner}
      <div class="dm-select-bar" class:has-sel={selectedItems.length > 0}>
        <label class="dm-select-all">
          <input id="dl-mgr-select-page" name="dl_mgr_select_page" type="checkbox" checked={pageAllSelected} onchange={togglePageSelected} />
          <span>{selectedItems.length > 0 ? fill(t('{n} selected'), { n: selectedItems.length }) : t('Select all on this page')}</span>
        </label>
        {#if selectedItems.length > 0}
          <div class="dm-bulk-acts">
            {#if bulkRemovePrompt}
              <span class="dm-bulk-ask">{t('Remove the selected downloads?')}</span>
              <button type="button" class="v-btn-ghost xs-q" disabled={bulkBusy} onclick={() => runSelected('remove', { delete_files: false })}>{t('Remove from queue')}</button>
              <button type="button" class="v-btn-danger xs-q" disabled={bulkBusy} onclick={() => runSelected('remove', { delete_files: true })}>{t('Remove and delete files')}</button>
              <button type="button" class="v-btn-ghost xs-q" onclick={() => (bulkRemovePrompt = false)}>{t('Cancel')}</button>
            {:else}
              <button type="button" class="v-btn-ghost xs-q" disabled={bulkBusy} onclick={() => runSelected('pause')}><Pause size={12} /> {t('Pause')}</button>
              <button type="button" class="v-btn-ghost xs-q" disabled={bulkBusy} onclick={() => runSelected('resume')}><Play size={12} /> {t('Resume')}</button>
              <button type="button" class="v-btn-ghost xs-q" disabled={bulkBusy} onclick={() => runSelected('top')}><ChevronsUp size={12} /> {t('Move to top')}</button>
              <button type="button" class="v-btn-ghost xs-q" disabled={bulkBusy} onclick={() => (bulkRemovePrompt = true)}><Trash2 size={12} /> {t('Remove…')}</button>
              <button type="button" class="v-btn-ghost xs-q" onclick={clearSelection}>{t('Clear selection')}</button>
            {/if}
          </div>
        {/if}
      </div>
    {/if}
    <div class="live-list">
      {#each pageItems as item (itemKey(item))}
        {@const key = itemKey(item)}
        {@const st = strikesFor(item)}
        {@const busy = !!rowBusy[key]}
        {@const canMove = isOwner && item.caps?.reorder && dlSortBy === 'queue'}
        {@const stage = downloadStage(item)}
        {@const word = statusWord(item)}
        {@const detail = statusDetail(item)}
        <div
          class="live-row"
          class:paused-row={item.paused}
          class:stalled-row={item.stalled}
          class:selected-row={!!selectedKeys[key]}
          class:dragging-row={dragKey === key}
          class:drop-before={dropKey === key && !dropAfter}
          class:drop-after={dropKey === key && dropAfter}
          data-dl-key={key}
        >
          <div class="live-top">
            {#if isOwner}
              <div class="dm-row-lead">
                {#if canDragReorder && item.caps?.reorder}
                  <button
                    type="button"
                    class="dm-grip"
                    title={t('Drag to change the order, or use the arrow keys')}
                    aria-label={t('Drag to change the order, or use the arrow keys')}
                    onpointerdown={(e) => onGripDown(e, item)}
                    onpointermove={onGripMove}
                    onpointerup={onGripUp}
                    onpointercancel={endDrag}
                    onkeydown={(e) => onGripKey(e, item)}
                  ><GripVertical size={15} /></button>
                {/if}
                <input
                  id="dl-sel-{item.client_id}-{item.external_id}"
                  name="dl_sel_{item.client_id}_{item.external_id}"
                  type="checkbox"
                  class="dm-row-check"
                  aria-label={t('Select this download')}
                  checked={!!selectedKeys[key]}
                  onchange={() => toggleSelected(item)}
                />
              </div>
            {/if}
            <div class="live-title-wrap">
              <div class="dl-title-line">
                {#if item.queue_position >= 0}<span class="q-pos tnum">#{item.queue_position + 1}</span>{/if}
                <strong class="dl-title">{item.title}</strong>
              </div>
              <span class="item-meta tnum dl-meta-row">
                <span class="cat-chip">{item.protocol === 'torrent' || String(item.kind || '').toLowerCase() === 'torrent' ? t('Torrent') : 'NZB'}</span>
                {#if item.category && !['vibarr', 'default', 'usenet', 'torrent', 'nzb'].includes(String(item.category).toLowerCase())}<span class="cat-chip">{item.category}</span>{/if}
                <span>{fill(t('{a} of {b}'), { a: fmtSizeMB(Math.max(0, item.size_mb - item.remaining_mb)), b: fmtSizeMB(item.size_mb) })}</span>
                {#if item.speed_kbps > 0}<span class="spd-chip">{fmtSpeed(item.speed_kbps)}</span>{/if}
                {#if item.eta_seconds > 0}<span>{fill(t('{a} left'), { a: fmtETA(item.eta_seconds) })}</span>{/if}
                {#if detail}<span class="status-detail-chip">{detail}</span>{/if}
                {#if item.health_pct > 0 && item.health_pct < 100}
                  <span class="health-chip" class:low={item.health_pct < 95} class:crit={item.health_pct < 85}>{tf('Health {pct}%', { pct: fmtNum(item.health_pct, 1) })}</span>
                {/if}
                {#if item.seq_dl}<span class="cat-chip">Sequential</span>{/if}
              </span>
            </div>
            <div class="live-pills">
              {#if st > 0}<span class="v-pill amber tnum">{tf('Strike {n}/{max}', { n: st, max: maxStrikes })}</span>{/if}
              <span
                class="v-pill"
                class:coral={item.stalled || item.state === 'error'}
                class:cyan={item.state === 'unpacking' || item.state === 'checking'}
                class:amber={item.paused}
                class:emerald={item.state === 'downloading' && !item.stalled}
                class:gold={item.state === 'queued'}
              >
                {t(word)}
              </span>
              <span class="v-pill tnum dm-pct">{fmtNum(item.progress_pct, 1)}%</span>
            </div>
          </div>

          <div class="prog-track">
            <div
              class="prog-fill"
              class:stalled={item.stalled || item.state === 'error'}
              class:unpacking={item.state === 'unpacking' || item.state === 'checking'}
              class:paused={item.paused}
              style:width={`${Math.min(100, Math.max(0, item.progress_pct))}%`}
            ></div>
          </div>

          {#if item.stall_reason}
            <div class="stall-note"><AlertTriangle size={12} /> {item.stall_reason}</div>
          {/if}

          <div class="dm-row-foot">
            <ol class="dm-stages" aria-label={t('Download steps')}>
              {#each STAGES as label, i (label)}
                <li class:done={stage > i} class:now={stage === i} aria-current={stage === i ? 'step' : undefined}>{t(label)}</li>
              {/each}
            </ol>
            {#if isOwner}
              <div class="dl-row-actions">
                <div class="dl-act-left">
                  {#if item.caps?.pause}
                    <button
                      type="button"
                      class="v-btn-ghost xs-q"
                      disabled={busy}
                      onclick={() => controlItem(item, item.paused ? 'resume' : 'pause')}
                    >
                      {#if item.paused}<Play size={12} /> {t('Resume')}{:else}<Pause size={12} /> {t('Pause')}{/if}
                    </button>
                  {/if}

                  {#if item.caps?.reorder}
                    <div class="reorder-grp" role="group" aria-label={t('Queue order controls')}>
                      <button type="button" class="icon-btn" title={t(canMove ? 'Move to top of queue' : 'Switch to Sort: Queue Order to reorder')} aria-label={t('Move to top of queue')} disabled={busy || !canMove} onclick={() => controlItem(item, 'top')}><ChevronsUp size={13} /></button>
                      <button type="button" class="icon-btn" title={t(canMove ? 'Move up' : 'Switch to Sort: Queue Order to reorder')} aria-label={t('Move up')} disabled={busy || !canMove} onclick={() => controlItem(item, 'up')}><ArrowUp size={13} /></button>
                      <button type="button" class="icon-btn" title={t(canMove ? 'Move down' : 'Switch to Sort: Queue Order to reorder')} aria-label={t('Move down')} disabled={busy || !canMove} onclick={() => controlItem(item, 'down')}><ArrowDown size={13} /></button>
                      <button type="button" class="icon-btn" title={t(canMove ? 'Move to bottom of queue' : 'Switch to Sort: Queue Order to reorder')} aria-label={t('Move to bottom of queue')} disabled={busy || !canMove} onclick={() => controlItem(item, 'bottom')}><ChevronsDown size={13} /></button>
                    </div>
                  {/if}

                  {#if item.caps?.priorities?.length > 0}
                    <select
                      id="dl-prio-{item.client_id}-{item.external_id}"
                      name="dl_prio_{item.client_id}_{item.external_id}"
                      aria-label={t('Download priority')}
                      class="v-input prio-sel"
                      value={item.priority || 'normal'}
                      disabled={busy}
                      onchange={(e) => controlItem(item, 'priority', { priority: e.currentTarget.value })}
                    >
                      {#each item.caps.priorities as pr}
                        <option value={pr}>{t('Priority')}: {t(pr[0].toUpperCase() + pr.slice(1))}</option>
                      {/each}
                    </select>
                  {/if}

                  {#if item.caps?.sequential}
                    <button
                      type="button"
                      class="v-btn-ghost xs-q"
                      class:seq-on={item.seq_dl}
                      disabled={busy}
                      title={t('Download pieces in order + first/last pieces first for faster preview')}
                      onclick={() => controlItem(item, 'sequential')}
                    >
                      {t('Sequential')}: {t(item.seq_dl ? 'On' : 'Off')}
                    </button>
                  {/if}
                </div>

                <div class="dl-act-right">
                  {#if removePromptKey === key}
                    <button type="button" class="v-btn-ghost xs-q" disabled={busy} onclick={() => controlItem(item, 'remove', { delete_files: false })}>{t('Remove')}</button>
                    <button type="button" class="v-btn-danger xs-q" disabled={busy} onclick={() => controlItem(item, 'remove', { delete_files: true })}>{t('Delete Files')}</button>
                    <button type="button" class="v-btn-danger xs-q" disabled={busy} onclick={() => controlItem(item, 'remove', { delete_files: true, blocklist: true })}><Ban size={12} /> {t('Delete & Blocklist')}</button>
                    <button type="button" class="v-btn-ghost xs-q" onclick={() => (removePromptKey = '')}>{t('Cancel')}</button>
                  {:else}
                    <button type="button" class="v-btn-ghost xs-q" disabled={busy} onclick={() => (removePromptKey = key)}>
                      <Trash2 size={12} /> {t('Remove…')}
                    </button>
                  {/if}
                </div>
              </div>
            {/if}
          </div>
        </div>
      {/each}
    </div>
  {/if}
  {@render pager()}
</div>

<style>
  .sec-title { margin: 0; font-size: 1.06rem; font-weight: 700; }
  .card-head { display: flex; justify-content: space-between; align-items: flex-start; gap: 10px; }
  .item-meta { display: block; font-size: 0.78rem; color: var(--muted); margin-top: 3px; }
  .xs-q { padding: 4px 9px; font-size: 0.74rem; height: auto; }
  .empty-ring { width: 64px; height: 64px; border-radius: 50%; display: grid; place-items: center; background: var(--indigo-soft); color: #818cf8; border: 2px solid #6366f1; box-shadow: 0 0 0 7px rgba(99, 102, 241, 0.08), 0 0 24px rgba(99, 102, 241, 0.3); margin-bottom: 4px; }
  .empty-inline { margin-top: 14px; display: flex; align-items: center; gap: 10px; padding: 14px; border-radius: 10px; background: rgba(15, 23, 42, 0.6); border: 1px dashed var(--stroke); color: var(--muted); font-size: 0.85rem; }

  .live-list { display: flex; flex-direction: column; gap: 12px; margin-top: 14px; }
  .live-row { padding: 13px 15px; border-radius: 10px; background: rgba(15, 23, 42, 0.68); border: 1px solid var(--stroke); display: flex; flex-direction: column; gap: 9px; }
  .live-row.paused-row { opacity: 0.84; }
  .live-row.selected-row { border-color: rgba(129, 140, 248, 0.7); background: rgba(49, 46, 129, 0.28); }
  .live-row.dragging-row { opacity: 0.45; }
  .live-row.drop-before { box-shadow: 0 -3px 0 0 #818cf8; }
  .live-row.drop-after { box-shadow: 0 3px 0 0 #818cf8; }
  .dm-row-lead { display: flex; align-items: center; gap: 6px; flex-shrink: 0; padding-top: 1px; }
  .dm-grip { display: inline-flex; align-items: center; justify-content: center; width: 24px; height: 28px; padding: 0; border: none; border-radius: 6px; background: transparent; color: var(--muted); cursor: grab; touch-action: none; }
  .dm-grip:hover { color: #fff; background: rgba(148, 163, 184, 0.14); }
  .dm-grip:active { cursor: grabbing; }
  .dm-row-check { width: 16px; height: 16px; accent-color: #6366f1; cursor: pointer; }
  .dm-pct { min-width: 58px; text-align: center; }
  .dm-stages { list-style: none; margin: 0; padding: 0; display: flex; flex-wrap: wrap; gap: 4px 14px; font-size: 0.7rem; color: var(--muted); }
  .dm-stages li { display: inline-flex; align-items: center; gap: 5px; }
  .dm-row-foot { display: flex; align-items: center; justify-content: space-between; gap: 8px 16px; flex-wrap: wrap; }
  .dm-row-foot .dl-row-actions { flex: 1 1 auto; justify-content: flex-end; padding-top: 0; border-top: none; }
  .dm-stages li::before { content: ''; width: 6px; height: 6px; border-radius: 50%; background: rgba(148, 163, 184, 0.3); }
  .dm-stages li.done { color: #6ee7b7; }
  .dm-stages li.done::before { background: #34d399; }
  .dm-stages li.now { color: #e2e8f0; font-weight: 700; }
  .dm-stages li.now::before { background: #818cf8; box-shadow: 0 0 0 3px rgba(129, 140, 248, 0.25); }
  .dm-select-bar { display: flex; align-items: center; justify-content: space-between; gap: 10px; flex-wrap: wrap; margin-top: 12px; padding: 8px 12px; border-radius: 10px; border: 1px solid var(--stroke); background: rgba(15, 23, 42, 0.5); }
  .dm-select-bar.has-sel { position: sticky; top: var(--as-bar-h, 54px); z-index: 5; border-color: rgba(129, 140, 248, 0.6); background: #151d38; }
  .dm-select-all { display: inline-flex; align-items: center; gap: 8px; font-size: 0.8rem; color: var(--text); cursor: pointer; }
  .dm-select-all input { width: 16px; height: 16px; accent-color: #6366f1; }
  .dm-bulk-acts { display: flex; align-items: center; gap: 6px; flex-wrap: wrap; }
  .dm-bulk-ask { font-size: 0.8rem; font-weight: 600; color: #fde68a; }
  .dm-empty { margin-top: 14px; padding: 26px 18px; border-radius: 12px; border: 1px dashed var(--stroke); background: rgba(15, 23, 42, 0.5); display: flex; flex-direction: column; align-items: center; text-align: center; gap: 8px; }
  .dm-empty h4 { margin: 4px 0 0; font-size: 1rem; }
  .dm-empty p { margin: 0; max-width: 520px; font-size: 0.85rem; color: var(--muted); }
  .dm-empty-steps { margin: 8px 0 0; padding-left: 20px; text-align: left; font-size: 0.85rem; color: var(--muted); display: flex; flex-direction: column; gap: 6px; }
  .dm-empty-steps a { color: #a5b4fc; font-weight: 600; }
  .live-row.stalled-row { border-color: rgba(244, 63, 94, 0.35); }
  .live-top { display: flex; justify-content: space-between; align-items: flex-start; gap: 12px; flex-wrap: wrap; }
  .live-title-wrap { min-width: 0; flex: 1; }
  .dl-title-line { display: flex; align-items: baseline; gap: 7px; }
  .q-pos { font-size: 0.72rem; font-weight: 700; color: #818cf8; flex-shrink: 0; }
  .dl-title { overflow-wrap: anywhere; word-break: break-word; font-size: 0.9rem; }
  .dl-meta-row { display: inline-flex; align-items: center; gap: 7px; flex-wrap: wrap; }
  .cat-chip { padding: 1px 6px; border-radius: 5px; background: rgba(99, 102, 241, 0.16); color: #c7d2fe; font-size: 0.7rem; font-weight: 600; }
  .spd-chip { color: #a5b4fc; font-weight: 700; }
  .status-detail-chip { color: #67e8f9; font-weight: 600; }
  .health-chip { color: #6ee7b7; font-weight: 600; }
  .health-chip.low { color: #fcd34d; }
  .health-chip.crit { color: #fda4af; }
  .stall-note { display: inline-flex; align-items: center; gap: 6px; font-size: 0.76rem; color: #fda4af; }
  .live-pills { display: flex; gap: 6px; flex-wrap: wrap; align-items: center; }
  .prog-track { height: 7px; border-radius: 999px; background: rgba(51, 65, 85, 0.7); overflow: hidden; }
  .prog-fill { height: 100%; border-radius: 999px; background: linear-gradient(90deg, #6366f1, #818cf8); transition: width 0.3s ease; }
  .prog-fill.unpacking { background: linear-gradient(90deg, #06b6d4, #38bdf8); }
  .prog-fill.paused { background: linear-gradient(90deg, #d97706, #fbbf24); }
  .prog-fill.stalled { background: linear-gradient(90deg, #ef4444, #f59e0b); }

  .dl-row-actions { display: flex; justify-content: space-between; align-items: center; gap: 8px; flex-wrap: wrap; padding-top: 4px; border-top: 1px solid rgba(148, 163, 184, 0.08); }
  .dl-act-left, .dl-act-right { display: flex; align-items: center; gap: 6px; flex-wrap: wrap; }
  .reorder-grp { display: inline-flex; align-items: center; gap: 3px; }
  .icon-btn {
    width: 28px; height: 28px; border-radius: 7px; border: 1px solid var(--stroke);
    background: rgba(15, 23, 42, 0.7); color: #cbd5e1; display: grid; place-items: center; cursor: pointer;
  }
  .icon-btn:hover:not(:disabled) { border-color: #818cf8; color: #fff; }
  .icon-btn:disabled { opacity: 0.35; cursor: not-allowed; }
  .prio-sel { height: 28px; padding: 0 8px; font-size: 0.74rem; width: auto; min-width: 122px; }
  .seq-on { border-color: rgba(16, 185, 129, 0.5) !important; color: #6ee7b7 !important; }
  @media (max-width: 640px) {
    .live-title-wrap { flex: 1 1 0; }
    .live-pills { flex-basis: 100%; }
    .dl-row-actions .icon-btn { width: 40px; height: 40px; }
    .dl-row-actions .xs-q, .dm-bulk-acts .xs-q { min-height: 40px; padding: 8px 12px; }
    .dm-row-check, .dm-select-all input { width: 22px; height: 22px; }
    .dm-grip { display: none; }
    .dl-row-actions .prio-sel { height: 40px; }
    .dm-select-bar.has-sel { top: 44px; }
  }
</style>
