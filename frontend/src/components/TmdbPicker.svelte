<script>
  import { onDestroy } from 'svelte';
  import { Search, Film, Tv, Hash, X } from '@lucide/svelte';
  import { getLang, tf, t } from '../lib/i18n.svelte.js';

  let {
    inputId,
    inputName,
    kind = 'movie', // 'movie' | 'tv'
    initialQuery = '',
    busy = false,
    onPick,
    onCancel,
  } = $props();

  let query = $state('');
  let results = $state([]);
  let searching = $state(false);
  let searchedOnce = $state(false);
  let searchError = $state('');
  let showManualID = $state(false);
  let manualId = $state('');
  let debounceTimer = null;
  let searchSeq = 0;
  let searchAbort = null;

  onDestroy(() => {
    clearTimeout(debounceTimer);
    if (searchAbort) searchAbort.abort();
  });

  $effect(() => {
    if (initialQuery && !query && !searchedOnce) {
      query = initialQuery;
      runSearch(initialQuery);
    }
  });

  async function runSearch(qStr) {
    const trimmed = String(qStr || '').trim();
    if (searchAbort) searchAbort.abort();
    const mySeq = ++searchSeq;
    if (trimmed.length < 2) {
      results = [];
      searchError = '';
      searching = false;
      return;
    }
    searchAbort = new AbortController();
    searching = true;
    searchedOnce = true;
    searchError = '';
    try {
      const lang = encodeURIComponent(getLang());
      const res = await fetch(`/api/v1/discover/search?q=${encodeURIComponent(trimmed)}&lang=${lang}`, { signal: searchAbort.signal });
      if (mySeq !== searchSeq) return;
      if (res.ok) {
        const data = await res.json();
        if (mySeq !== searchSeq) return;
        const all = data.items || [];
        const want = kind === 'tv' ? 'tv' : 'movie';
        results = all.filter((it) => (it.media_type || want) === want).slice(0, 6);
      } else {
        const data = await res.json().catch(() => ({}));
        if (mySeq !== searchSeq) return;
        results = [];
        searchError = data.detail || tf('TMDB search failed (HTTP {status}).', { status: res.status });
      }
    } catch (err) {
      if (err?.name !== 'AbortError' && mySeq === searchSeq) {
        results = [];
        searchError = t('Network error searching TMDB. Try again or enter an ID directly.');
      }
    } finally {
      if (mySeq === searchSeq) searching = false;
    }
  }

  function onQueryInput(e) {
    query = e.currentTarget.value;
    clearTimeout(debounceTimer);
    debounceTimer = setTimeout(() => runSearch(query), 320);
  }

  function submitManual() {
    const n = Number(String(manualId).trim());
    if (Number.isInteger(n) && n > 0) onPick?.(n);
  }
</script>

<div class="tp-wrap">
  <div class="tp-head">
    <span class="tp-lbl">{t(kind === 'tv' ? 'Match TV Series on TMDB' : 'Match Movie on TMDB')}</span>
    <div class="tp-head-acts">
      <button type="button" class="tp-link" onclick={() => (showManualID = !showManualID)}>
        <Hash size={11} /> {showManualID ? 'Search by Title' : 'Enter ID'}
      </button>
      {#if onCancel}
        <button type="button" class="tp-link" aria-label="Close TMDB matcher" onclick={onCancel}>
          <X size={12} />
        </button>
      {/if}
    </div>
  </div>

  {#if showManualID}
    <form class="tp-row" onsubmit={(e) => { e.preventDefault(); submitManual(); }}>
      <input
        id={`${inputId}-raw`}
        name={`${inputName}_raw`}
        class="v-input tp-in tnum"
        type="number"
        min="1"
        max="1000000000"
        step="1"
        aria-label={`TMDB ${kind === 'tv' ? 'series' : 'movie'} ID`}
        placeholder={kind === 'tv' ? 'e.g. 95396' : 'e.g. 693134'}
        bind:value={manualId}
      />
      <button type="submit" class="v-btn tp-btn" disabled={busy || !Number.isInteger(Number(String(manualId).trim())) || Number(String(manualId).trim()) <= 0}>
        Sync
      </button>
    </form>
  {:else}
    <form class="tp-row" onsubmit={(e) => { e.preventDefault(); clearTimeout(debounceTimer); runSearch(query); }}>
      <div class="tp-search-box">
        <Search size={13} class="tp-s-ic" />
        <input
          id={inputId}
          name={inputName}
          class="v-input tp-in tp-s-in"
          type="search"
          aria-label={t(kind === 'tv' ? 'Search series title on TMDB' : 'Search movie title on TMDB')}
          placeholder={`Search ${kind === 'tv' ? 'series' : 'movie'} title…`}
          value={query}
          oninput={onQueryInput}
        />
      </div>
      <button type="submit" class="v-btn-ghost tp-btn" disabled={searching || query.trim().length < 2}>
        {searching ? '…' : 'Find'}
      </button>
    </form>

    {#if searchError}
      <p class="tp-empty tp-err" role="alert">{searchError}</p>
    {:else if results.length > 0}
      <div class="tp-results">
        {#each results as r, i (`${i}:${r.tmdb_id || r.id || r.title}`)}
          {@const tid = r.tmdb_id || r.id}
          <button
            type="button"
            class="tp-item"
            disabled={busy}
            onclick={() => onPick?.(Number(tid))}
          >
            {#if r.poster_url}
              <img src={r.poster_url} alt="" class="tp-poster" loading="lazy" />
            {:else}
              <div class="tp-poster ph">
                {#if kind === 'tv'}<Tv size={14} />{:else}<Film size={14} />{/if}
              </div>
            {/if}
            <div class="tp-meta">
              <strong>{r.title}</strong>
              <span class="tnum">{r.year || '—'} · TMDB #{tid}</span>
            </div>
            <span class="tp-use">Match</span>
          </button>
        {/each}
      </div>
    {:else if searchedOnce && !searching}
      <p class="tp-empty">{tf('No TMDB matches found for “{query}”. Try another title or press Enter ID.', { query })}</p>
    {/if}
  {/if}
</div>

<style>
  .tp-wrap {
    display: flex;
    flex-direction: column;
    gap: 8px;
    padding: 10px;
    border-radius: 10px;
    background: rgba(10, 15, 30, 0.85);
    border: 1px solid rgba(99, 102, 241, 0.35);
    margin-bottom: 8px;
  }
  .tp-head {
    display: flex;
    justify-content: space-between;
    align-items: center;
    gap: 8px;
  }
  .tp-lbl {
    font-size: 0.72rem;
    font-weight: 700;
    letter-spacing: 0.05em;
    text-transform: uppercase;
    color: var(--indigo);
  }
  .tp-head-acts {
    display: flex;
    align-items: center;
    gap: 6px;
  }
  .tp-link {
    display: inline-flex;
    align-items: center;
    gap: 3px;
    background: transparent;
    border: none;
    color: var(--muted);
    font-size: 0.72rem;
    font-weight: 600;
    cursor: pointer;
    padding: 2px 5px;
    border-radius: 5px;
  }
  .tp-link:hover { color: var(--text); background: rgba(148, 163, 184, 0.12); }
  .tp-row {
    display: flex;
    gap: 6px;
    align-items: center;
  }
  .tp-search-box {
    position: relative;
    flex: 1;
    display: flex;
    align-items: center;
  }
  .tp-search-box :global(.tp-s-ic) {
    position: absolute;
    left: 9px;
    color: var(--muted);
    pointer-events: none;
  }
  .tp-in {
    padding: 6px 9px !important;
    font-size: 0.8rem !important;
  }
  .tp-s-in {
    padding-left: 28px !important;
    width: 100%;
  }
  .tp-btn {
    padding: 6px 10px !important;
    font-size: 0.76rem !important;
    white-space: nowrap;
  }
  .tp-results {
    display: flex;
    flex-direction: column;
    gap: 5px;
    max-height: 220px;
    overflow-y: auto;
  }
  .tp-item {
    display: flex;
    align-items: center;
    gap: 8px;
    width: 100%;
    text-align: left;
    padding: 5px 7px;
    border-radius: 8px;
    border: 1px solid rgba(148, 163, 184, 0.14);
    background: rgba(15, 23, 42, 0.75);
    color: var(--text);
    cursor: pointer;
    transition: border-color 0.12s, background 0.12s;
  }
  .tp-item:hover {
    border-color: rgba(99, 102, 241, 0.55);
    background: rgba(99, 102, 241, 0.12);
  }
  .tp-poster {
    width: 28px;
    height: 40px;
    border-radius: 4px;
    object-fit: cover;
    flex-shrink: 0;
  }
  .tp-poster.ph {
    display: flex;
    align-items: center;
    justify-content: center;
    background: rgba(30, 41, 59, 0.9);
    color: var(--muted);
  }
  .tp-meta {
    flex: 1;
    min-width: 0;
    display: flex;
    flex-direction: column;
    gap: 2px;
  }
  .tp-meta strong {
    font-size: 0.8rem;
    white-space: nowrap;
    overflow: hidden;
    text-overflow: ellipsis;
  }
  .tp-meta span {
    font-size: 0.7rem;
    color: var(--muted);
  }
  .tp-use {
    font-size: 0.7rem;
    font-weight: 700;
    color: #c7d2fe;
    background: rgba(99, 102, 241, 0.22);
    border: 1px solid rgba(99, 102, 241, 0.4);
    padding: 3px 8px;
    border-radius: 999px;
  }
  .tp-empty {
    margin: 2px 0 0;
    font-size: 0.74rem;
    color: var(--muted);
  }
  .tp-err {
    color: #fca5a5;
  }
</style>
