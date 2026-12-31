<script>
  import { t } from '../../lib/i18n.svelte.js';
  import { ChevronDown, ChevronRight, FolderInput, Play, Search, ShieldAlert } from '@lucide/svelte';
  import { fill, isPlainExplanation, failureHeadline, statusWord } from './format.js';
  import { isDownloadRootUnresolved } from '../../lib/playerSelection.js';

  let {
    filteredHistory = [],
    superseded = new Map(),
    liveByKey = {},
    pageItems = [],
    dlSearch = '',
    isOwner = false,
    autoRetry = $bindable(),
    onPlayPath,
    openImportModal,
    onRefresh,
    onNotice,
    pager,
    noMatches,
  } = $props();

  let searchAgainBusy = $state(0);
  let autoRetrySaving = $state(false);
  let expandedId = $state(0);

  const importableStates = new Set(['grabbed', 'downloading', 'completed', 'stable', 'unpacked']);
  const canSearchAgain = (d) => (d.state === 'failed' || d.state === 'blocked') && !!d.title_id && !!(d.slot_id || d.episode_id);

  // The download client's own view of a row that is still being fetched, or that it gave up on.
  function liveFor(d) {
    if (d.client_id == null || !d.external_id) return null;
    if (d.state === 'imported' || d.state === 'failed' || d.state === 'blocked') return null;
    return liveByKey[`${d.client_id}:${d.external_id}`] || null;
  }

  function liveLabel(live) {
    if (live.failed) return t('Failed');
    const word = t(statusWord(live));
    const pct = Math.max(0, Math.min(100, Number(live.progress_pct) || 0));
    return pct > 0 ? `${word} ${pct.toFixed(0)}%` : word;
  }

  function liveTone(live) {
    if (live.failed || live.stalled || live.state === 'error') return 'rose';
    if (live.paused) return 'slate';
    if (live.state === 'downloading' || live.state === 'unpacking' || live.state === 'checking') return 'indigo';
    return 'slate';
  }

  function shortExtId(id) {
    if (!id) return '';
    return id.length > 14 ? id.slice(0, 10) + '…' : id;
  }

  function stateTone(state) {
    if (state === 'imported') return 'emerald';
    if (state === 'failed' || state === 'blocked') return 'rose';
    if (state === 'downloading' || state === 'unpacking') return 'indigo';
    if (state === 'completed' || state === 'stable' || state === 'unpacked') return 'cyan';
    return 'slate';
  }

  async function searchAgain(d) {
    if (searchAgainBusy) return;
    searchAgainBusy = d.id;
    try {
      const res = await fetch(`/api/v1/downloads/${d.id}/search-again`, { method: 'POST' });
      const out = await res.json().catch(() => ({}));
      if (!res.ok) {
        onNotice?.(t(out.detail || 'Could not search for another release.'));
      } else if (out.outcome === 'grabbed') {
        onNotice?.(fill(t('Found another release and sent it to your download client: {release}'), { release: out.release }));
        await onRefresh?.();
      } else if (out.outcome === 'no_release') {
        onNotice?.(t('No other release that passes your quality rules was found. Try again later.'));
      } else {
        onNotice?.(fill(t('The search for another release did not finish: {detail}'), { detail: out.detail || '' }));
      }
    } catch {
      onNotice?.(t('Could not search for another release.'));
    } finally {
      searchAgainBusy = 0;
    }
  }

  async function saveAutoRetry(e) {
    const input = e.currentTarget;
    const on = input.checked;
    autoRetrySaving = true;
    try {
      const res = await fetch('/api/v1/settings', {
        method: 'PATCH',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ failed_download_auto_retry: on }),
      });
      if (res.ok) {
        autoRetry = on;
      } else {
        input.checked = autoRetry;
        onNotice?.(t('Could not save the setting.'));
      }
    } catch {
      input.checked = autoRetry;
      onNotice?.(t('Could not save the setting.'));
    } finally {
      autoRetrySaving = false;
    }
  }
</script>

<section class="ht-wrap">
  {#if isOwner}
    <div class="ht-optbar">
      <label class="ht-retry" for="act-auto-retry">
        <input id="act-auto-retry" name="failed_download_auto_retry" type="checkbox" checked={autoRetry} disabled={autoRetrySaving} onchange={saveAutoRetry} />
        <span>
          <strong>{t('Look for another release when a download fails')}</strong>
          <small>{t('Off by default. Monitored titles only, at most 3 downloads every 5 minutes and 3 searches per title a day; releases that failed or are blocklisted are never picked again.')}</small>
        </span>
      </label>
    </div>
  {/if}

  {#if filteredHistory.length === 0}
    {#if dlSearch.trim()}
      {@render noMatches()}
    {:else}
      <div class="ht-empty">
        <ShieldAlert size={20} />
        <span>{t('No staged import items match your filter.')}</span>
      </div>
    {/if}
  {:else}
    <div class="ht-head">
      <div class="ht-cell ht-col-st">{t('Status')}</div>
      <div class="ht-cell ht-col-name">{t('Name')}</div>
      <div class="ht-cell ht-col-proto">{t('Client')}</div>
      <div class="ht-cell num ht-col-act">{t('Actions')}</div>
    </div>

    <div class="ht-body">
      {#each pageItems as d (d.id)}
        {@const live = liveFor(d)}
        {@const tone = live ? liveTone(live) : stateTone(d.state)}
        {@const expanded = expandedId === d.id}
        {@const hasDetails = Boolean(d.final_path || d.last_error || d.external_id)}
        <div class="ht-row-shell" class:expanded>
          <div class="ht-row">
            <div class="ht-cell ht-col-st">
              <span class={`ht-status ${tone}`}>
                <span class="ht-dot"></span>
                <span>{live ? liveLabel(live) : d.state}</span>
              </span>
            </div>

            <button
              type="button"
              class="ht-cell ht-col-name ht-name-btn"
              title={d.release_title}
              aria-expanded={expanded}
              onclick={() => (expandedId = expanded ? 0 : d.id)}
            >
              {#if hasDetails}
                <span class="ht-chev">
                  {#if expanded}<ChevronDown size={15} />{:else}<ChevronRight size={15} />{/if}
                </span>
              {/if}
              <span class="ht-name-stack">
                <span class="ht-title">{d.release_title}</span>
                {#if live?.failed}
                  <span class="ht-sub err" title={!isPlainExplanation(live.fail_reason) ? live.fail_reason : ''}>{failureHeadline(live.fail_reason)}</span>
                {:else if live && live.status && live.status !== statusWord(live) && live.status.length > 12}
                  <span class="ht-sub note" title={live.status}>{live.status}</span>
                {:else if superseded.get(d.id) === 'replaced'}
                  <span class="ht-sub note">{t('Replaced by a newer download')}</span>
                {:else if d.last_error && (d.state === 'failed' || d.state === 'blocked')}
                  <span class="ht-sub err" title={!isPlainExplanation(d.last_error) ? d.last_error : ''}>{failureHeadline(d.last_error)}</span>
                {:else if d.state === 'imported' && d.final_path}
                  <span class="ht-sub ok" title={d.final_path}>{d.final_path}</span>
                {/if}
              </span>
            </button>

            <div class="ht-cell ht-col-proto">
              <span class="ht-proto" class:tor={d.protocol === 'torrent'}>
                {d.protocol === 'torrent' ? 'TOR' : 'NZB'}
              </span>
              <span class="ht-client" title={d.external_id ? `${d.client_name} · ${d.external_id}` : d.client_name}>
                {d.dispatched ? (d.client_name || 'Client') : (d.state === 'grabbed' ? t('Local only') : (d.client_name || '—'))}
              </span>
            </div>

            <div class="ht-cell num ht-col-act">
              {#if superseded.has(d.id)}
                <span class="ht-inqueue">{superseded.get(d.id) === 'fixed' ? t('A later download worked') : t('Replaced')}</span>
              {:else if d.state === 'imported' && d.final_path && isDownloadRootUnresolved(d)}
                <span
                  class="ht-unresolved"
                  title={t('Original library root could not be verified across multiple folders. Open Watch to choose the exact copy.')}
                >
                  <ShieldAlert size={13} /> {t('Root unresolved')}
                </span>
              {:else if d.state === 'imported' && d.final_path && onPlayPath}
                <button type="button" class="ht-btn primary" onclick={() => onPlayPath(d.final_path, d.root_id || '')}>
                  <Play size={14} /> {t('Play')}
                </button>
              {:else if live}
                <span class="ht-inqueue">{live.failed ? t('See Client Failures') : t('In the queue')}</span>
              {:else if isOwner && importableStates.has(d.state)}
                <button type="button" class="ht-btn" onclick={() => openImportModal(d)}>
                  <FolderInput size={14} /> {t('Import Now')}
                </button>
              {:else if isOwner && (d.state === 'failed' || canSearchAgain(d))}
                {#if canSearchAgain(d)}
                  <button type="button" class="ht-btn" disabled={!!searchAgainBusy} onclick={() => searchAgain(d)}>
                    <Search size={14} /> {searchAgainBusy === d.id ? t('Searching…') : t('Find another release')}
                  </button>
                {/if}
                {#if d.state === 'failed'}
                  <button type="button" class="ht-btn" onclick={() => openImportModal(d)}>
                    <FolderInput size={14} /> {t('Import Now')}
                  </button>
                {/if}
              {/if}
            </div>
          </div>

          {#if expanded && hasDetails}
            <div class="ht-detail">
              {#if d.external_id}<span><strong>ID:</strong> <code>{shortExtId(d.external_id)}</code></span>{/if}
              {#if d.final_path}<span><strong>Path:</strong> <code class="ht-path">{d.final_path}</code></span>{/if}
              {#if isDownloadRootUnresolved(d)}<span class="ht-warn-note">{t('Original library root could not be verified across multiple folders. Open Watch to choose the exact copy.')}</span>{/if}
              {#if d.last_error}<span><strong>Detail:</strong> {d.last_error}</span>{/if}
            </div>
          {/if}
        </div>
      {/each}
    </div>

    <div class="ht-foot">
      {@render pager()}
    </div>
  {/if}
</section>

<style>
  .ht-wrap {
    width: 100%;
    background: rgba(9, 14, 28, 0.6);
  }
  .ht-optbar {
    padding: 10px 20px;
    background: rgba(15, 23, 42, 0.55);
    border-bottom: 1px solid rgba(148, 163, 184, 0.14);
  }
  .ht-retry {
    display: flex;
    align-items: flex-start;
    gap: 10px;
    cursor: pointer;
  }
  .ht-retry input { width: 17px; height: 17px; margin-top: 2px; accent-color: #6366f1; flex-shrink: 0; }
  .ht-retry span { display: flex; flex-direction: column; gap: 2px; }
  .ht-retry strong { font-size: 0.9rem; color: #f8fafc; }
  .ht-retry small { font-size: 0.82rem; color: #94a3b8; line-height: 1.4; }

  .ht-head,
  .ht-row {
    display: grid;
    grid-template-columns: 132px minmax(240px, 1fr) 200px 292px;
    align-items: center;
    padding: 0 10px;
  }
  .ht-cell {
    padding: 0 10px;
    min-width: 0;
    display: flex;
    align-items: center;
  }
  .ht-cell.num { justify-content: flex-end; text-align: right; }
  .ht-col-act { gap: 8px; flex-wrap: wrap; }
  .ht-head {
    height: 40px;
    background: rgba(15, 23, 42, 0.96);
    border-bottom: 1px solid rgba(148, 163, 184, 0.2);
    font-size: 0.78rem;
    font-weight: 700;
    text-transform: uppercase;
    letter-spacing: 0.04em;
    color: #94a3b8;
  }
  .ht-row-shell { border-bottom: 1px solid rgba(148, 163, 184, 0.11); }
  .ht-row-shell:nth-child(even) { background: rgba(15, 23, 42, 0.34); }
  .ht-row-shell:hover { background: rgba(99, 102, 241, 0.08); }
  .ht-row {
    min-height: 52px;
    padding-top: 8px;
    padding-bottom: 8px;
    font-size: 0.9rem;
    color: #e2e8f0;
  }
  .ht-row .ht-cell + .ht-cell { border-left: 1px solid rgba(148, 163, 184, 0.07); }

  .ht-status {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    height: 26px;
    padding: 0 9px;
    border-radius: 7px;
    font-size: 0.8rem;
    font-weight: 700;
    text-transform: capitalize;
  }
  .ht-dot { width: 7px; height: 7px; border-radius: 50%; background: currentColor; }
  .ht-status.emerald { background: rgba(16, 185, 129, 0.2); color: #6ee7b7; }
  .ht-status.indigo { background: rgba(99, 102, 241, 0.22); color: #c7d2fe; }
  .ht-status.cyan { background: rgba(6, 182, 212, 0.2); color: #67e8f9; }
  .ht-status.rose { background: rgba(244, 63, 94, 0.22); color: #fda4af; }
  .ht-status.slate { background: rgba(148, 163, 184, 0.16); color: #cbd5e1; }

  .ht-name-btn {
    gap: 7px;
    border: none;
    background: transparent;
    color: #f8fafc;
    text-align: left;
    cursor: pointer;
    width: 100%;
  }
  .ht-chev { color: #64748b; flex-shrink: 0; display: inline-flex; }
  .ht-name-stack { display: flex; flex-direction: column; gap: 2px; min-width: 0; }
  .ht-title { font-size: 0.93rem; font-weight: 600; color: #f8fafc; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
  .ht-sub { font-size: 0.82rem; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
  .ht-sub.ok { color: #6ee7b7; font-family: ui-monospace, SFMono-Regular, monospace; font-size: 0.8rem; }
  .ht-sub.err { color: #fda4af; }
  .ht-sub.note { color: #94a3b8; }
  .ht-inqueue { font-size: 0.8rem; color: #94a3b8; white-space: nowrap; }

  .ht-col-proto { gap: 7px; }
  .ht-proto {
    padding: 2px 6px;
    border-radius: 5px;
    background: rgba(99, 102, 241, 0.2);
    color: #c7d2fe;
    font-size: 0.72rem;
    font-weight: 800;
    flex-shrink: 0;
  }
  .ht-proto.tor { background: rgba(16, 185, 129, 0.2); color: #6ee7b7; }
  .ht-client { font-size: 0.86rem; color: #cbd5e1; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }

  .ht-btn {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    height: 32px;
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
  .ht-btn:hover:not(:disabled) { border-color: #818cf8; color: #fff; }
  .ht-btn.primary { border-color: rgba(129, 140, 248, 0.55); background: rgba(99, 102, 241, 0.24); color: #eef2ff; }
  .ht-unresolved {
    display: inline-flex;
    align-items: center;
    gap: 5px;
    height: 30px;
    padding: 0 10px;
    border-radius: 7px;
    border: 1px solid rgba(251, 191, 36, 0.45);
    background: rgba(245, 158, 11, 0.16);
    color: #fde68a;
    font-size: 0.8rem;
    font-weight: 700;
    white-space: nowrap;
  }
  .ht-warn-note { color: #fde68a; }

  .ht-detail {
    display: flex;
    flex-direction: column;
    gap: 6px;
    padding: 10px 20px 12px 150px;
    background: rgba(2, 6, 23, 0.5);
    border-top: 1px dashed rgba(148, 163, 184, 0.16);
    font-size: 0.84rem;
    color: #cbd5e1;
    overflow-wrap: anywhere;
  }
  .ht-detail strong { color: #f8fafc; }
  .ht-path { color: #6ee7b7; }
  .ht-foot { padding: 8px 18px 16px; }
  .ht-empty {
    display: flex;
    align-items: center;
    gap: 10px;
    padding: 28px 20px;
    color: #94a3b8;
    font-size: 0.92rem;
  }

  @media (max-width: 768px) {
    .ht-head { display: none; }
    .ht-sub:not(.ok) {
      white-space: normal;
      display: -webkit-box;
      -webkit-line-clamp: 3;
      line-clamp: 3;
      -webkit-box-orient: vertical;
    }
    .ht-row {
      grid-template-columns: 1fr auto;
      gap: 8px;
      padding: 12px;
    }
    .ht-row .ht-cell + .ht-cell { border-left: none; }
    .ht-cell { padding: 0; }
    .ht-col-st { grid-column: 1 / -1; }
    .ht-col-name { grid-column: 1 / -1; }
    .ht-title { white-space: normal; overflow-wrap: anywhere; }
    .ht-col-proto { grid-column: 1; }
    .ht-col-act { grid-column: 2; }
    .ht-detail { padding: 10px 12px; }
  }
</style>
