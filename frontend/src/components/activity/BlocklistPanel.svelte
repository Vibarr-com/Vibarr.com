<script module>
  export const BLOCKLIST_PAGE_SIZE = 50;

  /**
   * Load one page of blocked releases, stepping back when the page asked for no longer exists.
   *
   * @param {number} page
   * @param {string} search
   * @param {(url: string) => Promise<any>} get
   * @returns {Promise<{ items: any[], total: number, page: number } | null>}
   */
  export async function fetchBlocklistPage(page, search, get) {
    const params = new URLSearchParams({ limit: String(BLOCKLIST_PAGE_SIZE), offset: String((page - 1) * BLOCKLIST_PAGE_SIZE) });
    if (search.trim()) params.set('q', search.trim());
    const res = await get(`/api/v1/blocklist?${params}`).catch(() => null);
    const d = res?.ok ? await res.json().catch(() => null) : null;
    if (!Array.isArray(d?.items)) return null;
    const last = Math.max(1, Math.ceil(d.total / BLOCKLIST_PAGE_SIZE));
    if (page > last) return fetchBlocklistPage(last, search, get);
    return { items: d.items, total: d.total, page };
  }
</script>

<script>
  import EmptyState from '../EmptyState.svelte';
  import { t, tf } from '../../lib/i18n.svelte.js';
  import { untrack } from 'svelte';
  import { Ban, ChevronLeft, ChevronRight, Trash2 } from '@lucide/svelte';
  import { fmtWhen } from './format.js';

  let {
    blocklist = [],
    newBlockTitle = $bindable(),
    newBlockReason = $bindable(),
    loadBlocklist,
    onNotice,
  } = $props();

  const blockReasonPresets = ['Fake / Spam', 'Wrong Language', 'Bad Quality', 'Hardcoded Subs', 'Stalled / Dead'];

  let removingBlockId = $state(0);
  let addingBlock = $state(false);

  let search = $state('');
  let loaded = $state.raw(/** @type {{ items: any[], total: number, page: number } | null} */ (null));
  let loadSeq = 0;

  const rows = $derived(loaded?.items ?? blocklist);
  const total = $derived(loaded?.total ?? blocklist.length);
  const page = $derived(loaded?.page ?? 1);
  const pageCount = $derived(Math.max(1, Math.ceil(total / BLOCKLIST_PAGE_SIZE)));
  const pageFrom = $derived((page - 1) * BLOCKLIST_PAGE_SIZE + 1);

  async function showPage(n) {
    const seq = ++loadSeq;
    const next = await fetchBlocklistPage(n, search, fetch);
    if (seq !== loadSeq) return;
    if (next) loaded = next;
    else onNotice?.(t('Could not load the blocklist.'));
  }

  // The parent reloads its list when releases are blocked or unblocked elsewhere on the page.
  $effect(() => {
    void blocklist;
    untrack(() => showPage(page));
  });

  let searchTimer;
  function onSearch() {
    clearTimeout(searchTimer);
    searchTimer = setTimeout(() => showPage(1), 250);
  }
  $effect(() => () => clearTimeout(searchTimer));

  async function addBlocklist(e) {
    e.preventDefault();
    if (addingBlock) return;
    addingBlock = true;
    try {
      const res = await fetch('/api/v1/blocklist', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ release_title: newBlockTitle, reason: newBlockReason || 'Manual blocklist' }),
      });
      if (res.ok) {
        newBlockTitle = '';
        newBlockReason = '';
        onNotice?.(t('Release added to blocklist.'));
        await loadBlocklist();
      } else {
        const d = await res.json().catch(() => ({}));
        onNotice?.(d.detail || t('Could not add release to blocklist.'));
      }
    } catch {
      onNotice?.(t('Network error adding release to blocklist.'));
    } finally {
      addingBlock = false;
    }
  }

  async function deleteBlocklist(b) {
    if (removingBlockId) return;
    if (!confirm(`${t('Remove this release from the blocklist? It can be grabbed again.')}\n\n${b.release_title || ''}`)) return;
    removingBlockId = b.id;
    try {
      const res = await fetch(`/api/v1/blocklist/${b.id}`, { method: 'DELETE' }).catch(() => null);
      if (!res?.ok) {
        const d = await res?.json().catch(() => ({}));
        onNotice?.(d?.detail || t('Could not remove the release from the blocklist.'));
        return;
      }
      onNotice?.(t('Release removed from blocklist.'));
      await loadBlocklist();
    } finally {
      removingBlockId = 0;
    }
  }
</script>

<section class="bl-wrap">
  <form class="bl-addbar" onsubmit={addBlocklist}>
    <div class="bl-inputs">
      <input
        id="activityview-input-4"
        name="activityview_input_4"
        class="bl-in bl-in-title"
        type="text"
        aria-label={t('Release title')}
        placeholder="Block release title (e.g. Movie.2026.2160p.FAKE-GRP)"
        bind:value={newBlockTitle}
        required
      />
      <input
        id="activityview-input-5"
        name="activityview_input_5"
        class="bl-in bl-in-reason"
        type="text"
        aria-label={t('Reason (optional)')}
        placeholder="Reason (optional)"
        bind:value={newBlockReason}
      />
      <button type="submit" class="bl-submit" disabled={addingBlock}><Ban size={15} /> {addingBlock ? t('Blocking…') : t('Block Release')}</button>
    </div>
    <div class="bl-presets">
      <span class="bl-plbl">Quick Reason:</span>
      {#each blockReasonPresets as rp}
        <button type="button" class="bl-chip" class:active={newBlockReason === rp} aria-pressed={newBlockReason === rp} onclick={() => (newBlockReason = rp)}>{rp}</button>
      {/each}
    </div>
  </form>

  {#if total > 0 || search || blocklist.length > 0}
    <div class="bl-find">
      <input
        id="blocklist-search"
        name="blocklist_search"
        class="bl-in"
        type="search"
        placeholder={t('Search blocked releases')}
        aria-label={t('Search blocked releases')}
        bind:value={search}
        oninput={onSearch}
      />
    </div>
  {/if}

  {#if rows.length === 0 && (search || blocklist.length > 0)}
    <p class="bl-none">{t('No blocked releases match your search.')}</p>
  {:else if rows.length === 0}
    <EmptyState icon={Ban} title={t('No blocked releases')} text={t('Releases that failed, stalled or were marked bad land here, so Vibarr never grabs them again.')} />
  {:else}
    <div class="bl-head">
      <div class="bl-cell bl-col-st">{t('Status')}</div>
      <div class="bl-cell bl-col-name">{t('Release')}</div>
      <div class="bl-cell bl-col-reason">{t('Reason')}</div>
      <div class="bl-cell bl-col-time">{t('Added')}</div>
      <div class="bl-cell num bl-col-act">{t('Actions')}</div>
    </div>

    <div class="bl-body">
      {#each rows as b (b.id)}
        <div class="bl-row">
          <div class="bl-cell bl-col-st">
            <span class="bl-status"><span class="bl-dot"></span> {t('Blocked')}</span>
          </div>
          <div class="bl-cell bl-col-name">
            <span class="bl-title" title={b.release_title}>{b.release_title}</span>
          </div>
          <div class="bl-cell bl-col-reason">
            <span title={b.reason || ''}>{b.reason || t('Blocked')}{#if b.indexer_name} · {b.indexer_name}{/if}</span>
          </div>
          <div class="bl-cell bl-col-time tnum" title={b.created_at}>{fmtWhen(b.created_at)}</div>
          <div class="bl-cell num bl-col-act">
            <button
              type="button"
              class="bl-del"
              disabled={removingBlockId === b.id}
              title={t('Remove')}
              aria-label={t('Remove')}
              onclick={() => deleteBlocklist(b)}
            >
              <Trash2 size={15} />
            </button>
          </div>
        </div>
      {/each}
    </div>

    <div class="bl-pager">
      <span class="tnum">{tf('{a}–{b} of {n}', { a: pageFrom, b: pageFrom + rows.length - 1, n: total })}</span>
      {#if pageCount > 1}
        <div class="bl-pager-nav">
          <button type="button" class="bl-page-btn" aria-label={t('Previous page')} title={t('Previous page')} disabled={page === 1} onclick={() => showPage(page - 1)}><ChevronLeft size={13} /></button>
          <span class="tnum">{tf('Page {a} of {b}', { a: page, b: pageCount })}</span>
          <button type="button" class="bl-page-btn" aria-label={t('Next page')} title={t('Next page')} disabled={page === pageCount} onclick={() => showPage(page + 1)}><ChevronRight size={13} /></button>
        </div>
      {/if}
    </div>
  {/if}
</section>

<style>
  .bl-wrap { width: 100%; background: rgba(9, 14, 28, 0.6); }
  .bl-addbar {
    display: flex;
    flex-direction: column;
    gap: 9px;
    padding: 12px 20px;
    background: rgba(15, 23, 42, 0.55);
    border-bottom: 1px solid rgba(148, 163, 184, 0.16);
  }
  .bl-inputs { display: flex; gap: 8px; flex-wrap: wrap; align-items: center; }
  .bl-in {
    height: 36px;
    padding: 0 12px;
    border-radius: 8px;
    border: 1px solid rgba(148, 163, 184, 0.22);
    background: rgba(2, 6, 23, 0.72);
    color: #f8fafc;
    font-size: 0.88rem;
  }
  .bl-in:focus { outline: none; border-color: #818cf8; }
  .bl-in-title { flex: 2 1 280px; }
  .bl-in-reason { flex: 1 1 180px; }
  .bl-submit {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    height: 36px;
    padding: 0 14px;
    border-radius: 8px;
    border: 1px solid rgba(129, 140, 248, 0.55);
    background: rgba(99, 102, 241, 0.24);
    color: #eef2ff;
    font-size: 0.88rem;
    font-weight: 600;
    cursor: pointer;
  }
  .bl-submit:hover { background: rgba(99, 102, 241, 0.36); color: #fff; }
  .bl-find { padding: 10px 20px; border-bottom: 1px solid rgba(148, 163, 184, 0.16); }
  .bl-find .bl-in { width: min(360px, 100%); }
  .bl-none { margin: 0; padding: 24px 20px; text-align: center; color: var(--muted); }
  .bl-pager { display: flex; align-items: center; justify-content: space-between; gap: 10px; flex-wrap: wrap; padding: 10px 20px; font-size: 0.86rem; color: var(--muted); }
  .bl-pager-nav { display: inline-flex; align-items: center; gap: 8px; }
  .bl-page-btn {
    width: 28px; height: 28px; border-radius: 7px; border: 1px solid var(--stroke); background: rgba(15, 23, 42, 0.85); color: var(--text);
    display: grid; place-items: center; cursor: pointer;
  }
  .bl-page-btn:disabled { opacity: 0.35; cursor: not-allowed; }
  .bl-presets { display: flex; align-items: center; gap: 6px; flex-wrap: wrap; }
  .bl-plbl { font-size: 0.8rem; color: #94a3b8; font-weight: 600; }
  .bl-chip {
    padding: 4px 10px;
    border-radius: 999px;
    font-size: 0.8rem;
    font-weight: 600;
    cursor: pointer;
    background: rgba(15, 23, 42, 0.78);
    border: 1px solid rgba(148, 163, 184, 0.22);
    color: #cbd5e1;
  }
  .bl-chip:hover,
  .bl-chip.active { background: rgba(99, 102, 241, 0.24); border-color: rgba(129, 140, 248, 0.6); color: #fff; }

  .bl-head,
  .bl-row {
    display: grid;
    grid-template-columns: 112px minmax(260px, 1fr) 220px 185px 76px;
    align-items: center;
    padding: 0 10px;
  }
  .bl-cell { padding: 0 10px; min-width: 0; display: flex; align-items: center; }
  .bl-cell.num { justify-content: flex-end; text-align: right; }
  .bl-head {
    height: 40px;
    background: rgba(15, 23, 42, 0.96);
    border-bottom: 1px solid rgba(148, 163, 184, 0.2);
    font-size: 0.78rem;
    font-weight: 700;
    text-transform: uppercase;
    letter-spacing: 0.04em;
    color: #94a3b8;
  }
  .bl-row {
    min-height: 48px;
    padding-top: 6px;
    padding-bottom: 6px;
    border-bottom: 1px solid rgba(148, 163, 184, 0.11);
    font-size: 0.9rem;
    color: #e2e8f0;
  }
  .bl-row:nth-child(even) { background: rgba(15, 23, 42, 0.34); }
  .bl-row:hover { background: rgba(99, 102, 241, 0.08); }
  .bl-row .bl-cell + .bl-cell { border-left: 1px solid rgba(148, 163, 184, 0.07); }

  .bl-status {
    display: inline-flex; align-items: center; gap: 6px; height: 26px; padding: 0 9px;
    border-radius: 7px; background: rgba(244, 63, 94, 0.22); color: #fda4af; font-size: 0.8rem; font-weight: 700;
  }
  .bl-dot { width: 7px; height: 7px; border-radius: 50%; background: currentColor; }
  .bl-title { font-size: 0.92rem; font-weight: 600; color: #f8fafc; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
  .bl-col-reason { font-size: 0.86rem; color: #cbd5e1; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
  .bl-col-reason > span { min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
  .bl-col-time { font-size: 0.82rem; color: #94a3b8; white-space: nowrap; }
  .bl-del {
    width: 34px; height: 34px; border-radius: 7px;
    border: 1px solid rgba(244, 63, 94, 0.45); background: rgba(15, 23, 42, 0.85); color: #fda4af;
    display: grid; place-items: center; cursor: pointer;
  }
  .bl-del:hover:not(:disabled) { background: rgba(244, 63, 94, 0.24); color: #fff; }

  @media (max-width: 768px) {
    .bl-addbar, .bl-find, .bl-pager { padding: 10px 12px; }
    .bl-page-btn { width: 40px; height: 40px; }
    .bl-head { display: none; }
    .bl-row { grid-template-columns: 1fr auto; gap: 6px 10px; padding: 12px; }
    .bl-row .bl-cell + .bl-cell { border-left: none; }
    .bl-cell { padding: 0; }
    .bl-col-st { grid-column: 1; }
    .bl-col-act { grid-column: 2; grid-row: 1; }
    .bl-col-name, .bl-col-reason, .bl-col-time { grid-column: 1 / -1; }
    .bl-title, .bl-col-reason, .bl-col-reason > span { white-space: normal; overflow-wrap: anywhere; }
  }
</style>
