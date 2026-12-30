<script>
  import { onDestroy } from 'svelte';
  import { portal } from '../lib/portal.js';
  import { t, tf, getLang, fmtNum } from '../lib/i18n.svelte.js';
  import {
    X, Star, Play, Inbox, Check, Film, Search, RefreshCw, ArrowLeft, Layers
  } from '@lucide/svelte';
  import { router } from '../lib/stores/router.svelte.js';
  import { session } from '../lib/stores/workspace.svelte.js';

  let {
    open = false,
    collectionId = 0,
    onClose,
    onCloseAll,
    onSelectItem,
    onRequest,
    onNotice,
  } = $props();

  let collections = $state([]);
  let activeCollectionId = $state(0);
  let details = $state(null);
  let loading = $state(false);
  let loadError = $state('');
  let filterTab = $state('all'); // 'all' | 'owned' | 'missing'
  let searchQuery = $state('');
  let busyTMDB = $state(0);
  let localRequested = $state({});
  let fetchAbort = null;
  let fetchSeq = 0;

  const playerEnabled = $derived(session.profile.module_web_player !== false);

  async function loadCollectionsList() {
    if (fetchAbort) fetchAbort.abort();
    const ctrl = new AbortController();
    fetchAbort = ctrl;
    const seq = ++fetchSeq;
    loading = true;
    loadError = '';
    try {
      const res = await fetch('/api/v1/collections', { signal: ctrl.signal });
      if (seq !== fetchSeq) return;
      if (!res.ok) {
        const body = await res.json().catch(() => ({}));
        loadError = body.detail || t('Unable to load franchise collections.');
        return;
      }
      const data = await res.json();
      if (seq === fetchSeq) {
        collections = Array.isArray(data?.collections) ? data.collections : [];
      }
    } catch (err) {
      if (err?.name !== 'AbortError' && seq === fetchSeq) {
        loadError = t('Network error loading franchise collections.');
      }
    } finally {
      if (seq === fetchSeq) loading = false;
    }
  }

  async function loadCollectionDetail(cid) {
    if (!cid) return;
    if (fetchAbort) fetchAbort.abort();
    const ctrl = new AbortController();
    fetchAbort = ctrl;
    const seq = ++fetchSeq;
    loading = true;
    loadError = '';
    try {
      const res = await fetch(`/api/v1/collections/${encodeURIComponent(cid)}?lang=${encodeURIComponent(getLang())}`, {
        signal: ctrl.signal,
      });
      if (seq !== fetchSeq) return;
      if (!res.ok) {
        const body = await res.json().catch(() => ({}));
        loadError = body.detail || t('Unable to load collection details.');
        return;
      }
      const data = await res.json();
      if (seq === fetchSeq) {
        details = data;
      }
    } catch (err) {
      if (err?.name !== 'AbortError' && seq === fetchSeq) {
        loadError = t('Network error loading collection details.');
      }
    } finally {
      if (seq === fetchSeq) loading = false;
    }
  }

  $effect(() => {
    const isOpen = open || collectionId > 0;
    const initialID = Number(collectionId) || 0;
    filterTab = 'all';
    searchQuery = '';
    details = null;
    loadError = '';
    if (!isOpen) {
      activeCollectionId = 0;
      if (fetchAbort) fetchAbort.abort();
      loading = false;
      return;
    }
    activeCollectionId = initialID;
    if (initialID > 0) {
      loadCollectionDetail(initialID);
    } else {
      loadCollectionsList();
    }
  });

  onDestroy(() => {
    if (fetchAbort) fetchAbort.abort();
  });

  function openCollection(cid) {
    activeCollectionId = cid;
    filterTab = 'all';
    searchQuery = '';
    details = null;
    loadCollectionDetail(cid);
  }

  function backToCollections() {
    activeCollectionId = 0;
    details = null;
    filterTab = 'all';
    searchQuery = '';
    loadCollectionsList();
  }

  function partKey(part, index) {
    return part?.tmdb_id > 0 ? `tmdb-${part.tmdb_id}` : `row-${index}`;
  }

  function isPartRequested(part) {
    if (!part) return false;
    if (part.in_library) return true;
    if (part.request_status === 'pending' || part.request_status === 'approved') return true;
    return Boolean(localRequested[part.tmdb_id]);
  }

  async function requestMissingPart(part) {
    if (!part?.tmdb_id || busyTMDB) return;
    busyTMDB = part.tmdb_id;
    try {
      if (onRequest) {
        await onRequest(part);
        localRequested = { ...localRequested, [part.tmdb_id]: true };
        return;
      }
      const res = await fetch('/api/v1/requests', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          media_type: 'movie',
          tmdb_id: part.tmdb_id,
          title: part.title,
          year: part.year || 0,
          overview: part.overview || '',
          poster_url: part.poster_url || '',
        }),
      });
      if (!res.ok) {
        const body = await res.json().catch(() => ({}));
        onNotice?.(body.detail || t('Could not submit request.'));
        return;
      }
      localRequested = { ...localRequested, [part.tmdb_id]: true };
      onNotice?.(tf('Requested {title}.', { title: part.title }));
    } catch {
      onNotice?.(t('Network error submitting request.'));
    } finally {
      busyTMDB = 0;
    }
  }

  function watchPart(part) {
    if (!part?.title_id) return;
    if (onCloseAll) onCloseAll();
    else onClose?.();
    router.navigate('media-player', { title_id: String(part.title_id), media_type: 'movie' });
  }

  const allParts = $derived(Array.isArray(details?.parts) ? details.parts : []);
  const ownedParts = $derived(allParts.filter((p) => p.in_library));
  const missingParts = $derived(allParts.filter((p) => !p.in_library));

  const visibleParts = $derived.by(() => {
    let base = allParts;
    if (filterTab === 'owned') base = ownedParts;
    else if (filterTab === 'missing') base = missingParts;
    const q = searchQuery.trim().toLowerCase();
    if (!q) return base;
    return base.filter((p) => {
      return (
        String(p.title || '').toLowerCase().includes(q) ||
        (p.year ? String(p.year).includes(q) : false)
      );
    });
  });

  const visibleCollections = $derived.by(() => {
    const q = searchQuery.trim().toLowerCase();
    if (!q) return collections;
    return collections.filter((c) => String(c.collection_name || '').toLowerCase().includes(q));
  });

  function onKeydown(e) {
    if (e.key === 'Escape' && (open || collectionId > 0)) {
      e.stopPropagation();
      onClose?.();
    }
  }
</script>

<svelte:window onkeydown={onKeydown} />

{#if open || collectionId > 0}
  {@const heading = activeCollectionId > 0 ? (details?.name || t('Franchise Collection')) : t('Franchise Collections')}
  <div
    class="col-backdrop"
    use:portal
    role="presentation"
    onclick={(e) => { if (e.target === e.currentTarget) onClose?.(); }}
  >
    <div class="col-modal" role="dialog" aria-modal="true" aria-label={heading}>
      <div class="col-head">
        <div class="col-head-main">
          <div class="col-pills">
            {#if activeCollectionId > 0 && !(collectionId > 0)}
              <button type="button" class="back-btn" onclick={backToCollections}>
                <ArrowLeft size={13} /> {t('All Collections')}
              </button>
            {/if}
            <span class="v-pill gold"><Layers size={12} /> {t('Franchise')}</span>
            {#if activeCollectionId > 0 && details}
              <span class="v-pill emerald tnum">
                {tf('{owned} / {total} in library', {
                  owned: details.in_library_count || 0,
                  total: details.total_parts || allParts.length,
                })}
              </span>
            {/if}
          </div>
          <h2>{heading}</h2>
          {#if activeCollectionId > 0 && details?.overview}
            <p class="col-desc">{details.overview}</p>
          {:else if activeCollectionId === 0}
            <p class="col-desc">{t('Browse movie franchises in your library and request missing chapters in one click.')}</p>
          {/if}
        </div>

        <button type="button" class="col-close" onclick={() => onClose?.()} aria-label={t('Close')}>
          <X size={18} />
        </button>
      </div>

      <div class="col-toolbar">
        {#if activeCollectionId > 0}
          <div class="col-tabs" role="group" aria-label={t('Filter collection entries')}>
            <button
              type="button"
              class="col-tab"
              class:active={filterTab === 'all'}
              aria-pressed={filterTab === 'all'}
              onclick={() => (filterTab = 'all')}
            >
              {t('All Chapters')} <span class="tnum">({allParts.length})</span>
            </button>
            <button
              type="button"
              class="col-tab"
              class:active={filterTab === 'owned'}
              aria-pressed={filterTab === 'owned'}
              onclick={() => (filterTab = 'owned')}
            >
              {t('In Library')} <span class="tnum">({ownedParts.length})</span>
            </button>
            <button
              type="button"
              class="col-tab"
              class:active={filterTab === 'missing'}
              aria-pressed={filterTab === 'missing'}
              onclick={() => (filterTab = 'missing')}
            >
              {t('Missing')} <span class="tnum">({missingParts.length})</span>
            </button>
          </div>
        {:else}
          <span class="col-count tnum">{tf('{n} franchise(s) in library', { n: collections.length })}</span>
        {/if}

        <div class="col-search">
          <Search size={14} class="col-s-ic" />
          <input
            id="collections-modal-search"
            name="collections_modal_search"
            type="search"
            class="col-s-in"
            placeholder={t('Filter franchise titles…')}
            aria-label={t('Filter franchise titles')}
            bind:value={searchQuery}
          />
          {#if searchQuery}
            <button type="button" class="col-s-clr" aria-label={t('Clear search')} onclick={() => (searchQuery = '')}>
              <X size={13} />
            </button>
          {/if}
        </div>
      </div>

      <div class="col-body">
        {#if loadError}
          <div class="col-err" role="alert">
            <span>{loadError}</span>
            <button
              type="button"
              class="v-btn-ghost xs-b"
              onclick={() => (activeCollectionId > 0 ? loadCollectionDetail(activeCollectionId) : loadCollectionsList())}
            >
              <RefreshCw size={13} /> {t('Retry')}
            </button>
          </div>
        {:else if loading && ((activeCollectionId > 0 && allParts.length === 0) || (activeCollectionId === 0 && collections.length === 0))}
          <p class="col-empty" role="status">{t('Loading franchise collection…')}</p>
        {:else if activeCollectionId === 0}
          {#if visibleCollections.length === 0}
            <p class="col-empty">
              {searchQuery.trim()
                ? t('No franchises match your filter.')
                : t('No franchise collections synced yet. Sync movie metadata to group sequels automatically.')}
            </p>
          {:else}
            <div class="col-list-grid">
              {#each visibleCollections as col (col.collection_id)}
                <button
                  type="button"
                  class="franchise-tile"
                  onclick={() => openCollection(col.collection_id)}
                >
                  <div class="ft-poster">
                    {#if col.poster_url}
                      <img src={col.poster_url} alt={col.collection_name} loading="lazy" />
                    {:else}
                      <Film size={22} />
                    {/if}
                  </div>
                  <div class="ft-meta">
                    <strong>{col.collection_name}</strong>
                    <span class="tnum">{tf('{n} owned in library', { n: col.owned_count || 0 })}</span>
                  </div>
                </button>
              {/each}
            </div>
          {/if}
        {:else if visibleParts.length === 0}
          <p class="col-empty">
            {filterTab === 'missing' && allParts.length > 0
              ? t('Your library already has every movie in this franchise!')
              : t('No collection chapters match your filter.')}
          </p>
        {:else}
          <div class="col-grid">
            {#each visibleParts as part, i (partKey(part, i))}
              {@const requested = isPartRequested(part)}
              {@const playable = playerEnabled && part.playable && part.title_id > 0}
              <div class="col-card" class:is-owned={part.in_library}>
                <button
                  type="button"
                  class="col-poster-btn"
                  aria-label={`${t('Details')}: ${part.title}`}
                  onclick={() => onSelectItem?.(part)}
                >
                  {#if part.poster_url}
                    <img src={part.poster_url} alt={part.title} loading="lazy" decoding="async" />
                  {:else}
                    <div class="col-poster-ph">
                      <Film size={22} />
                      <span>{part.title}</span>
                    </div>
                  {/if}
                  {#if playable}
                    <span class="col-badge ready">{t('Ready')}</span>
                  {:else if part.in_library}
                    <span class="col-badge owned">{t('In Library')}</span>
                  {:else if requested}
                    <span class="col-badge req">{t('Requested')}</span>
                  {:else}
                    <span class="col-badge miss">{t('Missing')}</span>
                  {/if}
                </button>

                <div class="col-meta">
                  <strong title={part.title}>{part.title}</strong>
                  <span class="col-sub tnum">
                    {part.year || '—'}
                    {#if part.rating > 0}
                      <span class="col-star"><Star size={10} fill="currentColor" /> {fmtNum(part.rating, 1)}</span>
                    {/if}
                  </span>

                  <div class="col-acts">
                    {#if playable}
                      <button type="button" class="col-act watch" onclick={() => watchPart(part)}>
                        <Play size={12} fill="currentColor" /> {t('Watch Now')}
                      </button>
                    {:else if part.in_library}
                      <button type="button" class="col-act ghost" onclick={() => onSelectItem?.(part)}>
                        <Check size={12} /> {t('In Library')}
                      </button>
                    {:else if requested}
                      <button type="button" class="col-act ghost" disabled>
                        <Check size={12} /> {t('Requested')}
                      </button>
                    {:else if part.tmdb_id > 0}
                      <button
                        type="button"
                        class="col-act amber"
                        disabled={busyTMDB === part.tmdb_id}
                        onclick={() => requestMissingPart(part)}
                      >
                        <Inbox size={12} /> {busyTMDB === part.tmdb_id ? t('Requesting…') : t('Request')}
                      </button>
                    {/if}
                  </div>
                </div>
              </div>
            {/each}
          </div>
        {/if}
      </div>
    </div>
  </div>
{/if}

<style>
  .col-backdrop {
    position: fixed; inset: 0; z-index: 230;
    background: rgba(6, 10, 19, 0.84);
    backdrop-filter: blur(8px); -webkit-backdrop-filter: blur(8px);
    display: grid; place-items: center; padding: 20px;
  }
  .col-modal {
    width: 100%; max-width: 860px; max-height: calc(100dvh - 40px);
    display: flex; flex-direction: column;
    border-radius: 18px;
    background: #111827; border: 1px solid rgba(99, 102, 241, 0.3);
    box-shadow: 0 26px 70px rgba(0, 0, 0, 0.72);
    overflow: hidden;
  }
  .col-head {
    display: flex; align-items: flex-start; justify-content: space-between; gap: 16px;
    padding: 20px 22px 16px;
    background: linear-gradient(180deg, rgba(30, 41, 59, 0.75) 0%, rgba(17, 24, 39, 0.95) 100%);
    border-bottom: 1px solid rgba(148, 163, 184, 0.14);
  }
  .col-head-main { flex: 1; min-width: 0; }
  .col-pills { display: flex; align-items: center; gap: 7px; flex-wrap: wrap; margin-bottom: 7px; }
  .back-btn {
    height: 24px; padding: 0 9px; border-radius: 999px;
    border: 1px solid rgba(148, 163, 184, 0.3);
    background: rgba(15, 23, 42, 0.8); color: #e2e8f0;
    font-size: 0.72rem; font-weight: 700; cursor: pointer;
    display: inline-flex; align-items: center; gap: 4px;
  }
  .col-head-main h2 { margin: 0; font-size: 1.3rem; font-weight: 800; color: #f8fafc; }
  .col-desc {
    margin: 6px 0 0; font-size: 0.82rem; line-height: 1.48; color: #cbd5e1;
    display: -webkit-box; -webkit-line-clamp: 3; line-clamp: 3; -webkit-box-orient: vertical; overflow: hidden;
  }
  .col-close {
    width: 34px; height: 34px; border-radius: 9px; flex-shrink: 0;
    border: 1px solid rgba(255, 255, 255, 0.14);
    background: rgba(15, 23, 42, 0.78); color: #e2e8f0;
    display: grid; place-items: center; cursor: pointer;
  }

  .col-toolbar {
    display: flex; align-items: center; justify-content: space-between; gap: 10px; flex-wrap: wrap;
    padding: 11px 22px;
    background: rgba(15, 23, 42, 0.72);
    border-bottom: 1px solid rgba(148, 163, 184, 0.14);
  }
  .col-count { font-size: 0.8rem; color: #94a3b8; font-weight: 600; }
  .col-tabs { display: flex; align-items: center; gap: 7px; flex-wrap: wrap; }
  .col-tab {
    display: inline-flex; align-items: center; gap: 6px;
    height: 31px; padding: 0 12px; border-radius: 8px;
    border: 1px solid rgba(148, 163, 184, 0.22);
    background: rgba(15, 23, 42, 0.85); color: #cbd5e1;
    font-size: 0.78rem; font-weight: 700; cursor: pointer;
  }
  .col-tab.active {
    background: rgba(99, 102, 241, 0.24);
    border-color: rgba(129, 140, 248, 0.65);
    color: #fff;
  }

  .col-search { position: relative; width: 210px; }
  :global(.col-s-ic) {
    position: absolute; left: 10px; top: 50%; transform: translateY(-50%);
    color: #64748b; pointer-events: none;
  }
  .col-s-in {
    width: 100%; height: 31px; padding: 0 28px 0 30px; border-radius: 8px;
    border: 1px solid rgba(148, 163, 184, 0.22);
    background: rgba(15, 23, 42, 0.85); color: #f8fafc; font-size: 0.79rem;
  }
  .col-s-in:focus { outline: none; border-color: #6366f1; }
  .col-s-clr {
    position: absolute; right: 4px; top: 50%; transform: translateY(-50%);
    width: 24px; height: 24px; border: none; background: transparent;
    color: #94a3b8; display: grid; place-items: center; cursor: pointer;
  }

  .col-body { padding: 18px 22px 22px; overflow-y: auto; flex: 1; min-height: 180px; }
  .col-err {
    display: flex; align-items: center; justify-content: space-between; gap: 10px; flex-wrap: wrap;
    padding: 10px 14px; border-radius: 10px;
    background: rgba(244, 63, 94, 0.12); border: 1px solid rgba(244, 63, 94, 0.35);
    color: #fda4af; font-size: 0.83rem;
  }
  .col-empty { margin: 4px 0; font-size: 0.85rem; color: #94a3b8; }

  .col-list-grid {
    display: grid; grid-template-columns: repeat(auto-fill, minmax(230px, 1fr)); gap: 12px;
  }
  .franchise-tile {
    display: flex; align-items: center; gap: 12px; text-align: left;
    padding: 10px 12px; border-radius: 11px; cursor: pointer;
    background: rgba(15, 23, 42, 0.88); border: 1px solid rgba(148, 163, 184, 0.16);
    color: #f8fafc;
  }
  .franchise-tile:hover { border-color: rgba(129, 140, 248, 0.55); }
  .ft-poster {
    width: 48px; height: 70px; border-radius: 7px; overflow: hidden; flex-shrink: 0;
    background: #1e293b; display: grid; place-items: center; color: #94a3b8;
  }
  .ft-poster img { width: 100%; height: 100%; object-fit: cover; display: block; }
  .ft-meta { display: flex; flex-direction: column; gap: 4px; min-width: 0; }
  .ft-meta strong { font-size: 0.86rem; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
  .ft-meta span { font-size: 0.75rem; color: #94a3b8; }

  .col-grid {
    display: grid; grid-template-columns: repeat(auto-fill, minmax(148px, 1fr)); gap: 14px;
  }
  .col-card {
    display: flex; flex-direction: column;
    border-radius: 11px; overflow: hidden;
    background: rgba(15, 23, 42, 0.88);
    border: 1px solid rgba(148, 163, 184, 0.14);
  }
  .col-card.is-owned { border-color: rgba(16, 185, 129, 0.38); }
  .col-poster-btn {
    position: relative; width: 100%; aspect-ratio: 2 / 3;
    padding: 0; border: none; background: #1e293b; cursor: pointer; overflow: hidden; display: block;
  }
  .col-poster-btn img { width: 100%; height: 100%; object-fit: cover; display: block; }
  .col-poster-ph {
    width: 100%; height: 100%; display: flex; flex-direction: column;
    align-items: center; justify-content: center; gap: 6px; padding: 10px;
    color: #94a3b8; font-size: 0.75rem; font-weight: 600; text-align: center;
  }
  .col-badge {
    position: absolute; top: 7px; right: 7px;
    padding: 2px 7px; border-radius: 5px;
    font-size: 0.6rem; font-weight: 800; text-transform: uppercase;
  }
  .col-badge.ready { background: rgba(16, 185, 129, 0.92); color: #052e16; }
  .col-badge.owned { background: rgba(16, 185, 129, 0.25); border: 1px solid rgba(52, 211, 153, 0.5); color: #6ee7b7; }
  .col-badge.req { background: rgba(245, 158, 11, 0.25); border: 1px solid rgba(251, 191, 36, 0.5); color: #fde68a; }
  .col-badge.miss { background: rgba(15, 23, 42, 0.84); color: #cbd5e1; }

  .col-meta { padding: 9px 10px 10px; display: flex; flex-direction: column; gap: 3px; flex: 1; }
  .col-meta strong {
    font-size: 0.8rem; color: #f8fafc;
    white-space: nowrap; overflow: hidden; text-overflow: ellipsis;
  }
  .col-sub { display: flex; align-items: center; justify-content: space-between; font-size: 0.72rem; color: #94a3b8; }
  .col-star { display: inline-flex; align-items: center; gap: 3px; color: #fbbf24; font-weight: 700; }
  .col-acts { display: flex; gap: 5px; margin-top: auto; padding-top: 7px; }
  .col-act {
    flex: 1; min-height: 27px; padding: 3px 7px; border-radius: 7px; line-height: 1.2;
    display: inline-flex; align-items: center; justify-content: center; gap: 4px;
    font-size: 0.71rem; font-weight: 700; cursor: pointer; border: 1px solid transparent;
  }
  .col-act:disabled { opacity: 0.6; cursor: not-allowed; }
  .col-act.watch { background: linear-gradient(135deg, #10b981, #34d399); color: #052e16; }
  .col-act.amber { background: var(--amber-gradient); color: #0f172a; }
  .col-act.ghost {
    background: rgba(30, 41, 59, 0.75); border-color: rgba(148, 163, 184, 0.22); color: #cbd5e1;
  }

  @media (max-width: 640px) {
    .col-backdrop { padding: 10px; }
    .col-modal { max-height: calc(100dvh - 20px); }
    .col-head { padding: 14px 14px 12px; gap: 10px; }
    .col-head-main h2 { font-size: 1.12rem; overflow-wrap: anywhere; }
    .col-toolbar { padding: 10px 14px; }
    .col-body { padding: 14px; }
    .col-close { width: 40px; height: 40px; }
    .back-btn { min-height: 40px; padding: 0 12px; }
    .col-tab { min-height: 40px; height: auto; }
    .col-search { width: 100%; }
    .col-s-in { height: 40px; font-size: 16px; padding-right: 44px; }
    .col-s-clr { width: 40px; height: 40px; right: 0; }
    .col-act { min-height: 40px; }
    .col-grid { grid-template-columns: repeat(auto-fill, minmax(132px, 1fr)); gap: 10px; }
  }
</style>
