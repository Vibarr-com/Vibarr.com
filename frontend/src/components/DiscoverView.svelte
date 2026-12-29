<script>
  import { onMount, onDestroy, untrack } from 'svelte';
  import { Search, X, Plus, Inbox, Star, ArrowLeft, Compass, RefreshCw, Wrench, Check, Shuffle, SlidersHorizontal, ChevronDown, Ban, Film, Tv, Play, Bookmark, Sparkles } from '@lucide/svelte';
  import PosterCarousel from './PosterCarousel.svelte';
  import { getLang, t, tf, fmtNum } from '../lib/i18n.svelte.js';
  import { discovery } from '../lib/stores/discovery.svelte.js';
  import { router } from '../lib/stores/router.svelte.js';
  import { session } from '../lib/stores/workspace.svelte.js';

  let {
    mode = 'discover', // 'discover' | 'smart' | 'movies' | 'tv'
    mediaScope = 'both', // 'both' | 'movies' | 'tv' | 'none'
    canAdd = true,
    requestedKeys = {},
    setupAction = null,
    onSetup,
    smartHunt = [],
    smartSummary = '',
    trending = [],
    popularMovies = [],
    popularTV = [],
    loading = false,
    discoveryError = false,
    onRetry,
    onBack,
    onQuickAdd,
    onQuickRequest,
    onQuickBlacklist = null,
    onInspect,
    onConfigureSmartHunt = null
  } = $props();

  // Child profiles see only the titles picked for them, so filters and shuffles would do nothing.
  const isKid = $derived(session.user?.role === 'kid');

  const PREFS_KEY = 'vibarr_discover_prefs';
  function readSavedPrefs() {
    try {
      const raw = localStorage.getItem(PREFS_KEY);
      if (raw) return JSON.parse(raw) || {};
    } catch {}
    return {};
  }
  const initPrefs = readSavedPrefs();

  let query = $state('');
  let results = $state([]);
  let searching = $state(false);
  let searchError = $state('');
  let searchedQuery = $state('');
  let searchSeq = 0;
  let timer;
  let searchAbort = null;

  // User discovery preferences & variability controls
  let sortBy = $state(initPrefs.sort || 'popular');
  let genre = $state(initPrefs.genre || '');
  let minRating = $state(initPrefs.minRating || '');
  let era = $state(initPrefs.era || '');
  let hideOwned = $state(Boolean(initPrefs.hideOwned));

  // Smart Hunt variability (rotating Fresh Picks + optional Hide Owned)
  let smartVariant = $state(0);
  let smartOverride = $state(null);
  let smartShuffling = $state(false);
  let smartSeq = 0;
  let smartAbort = null;

  // Infinite-scroll paginated wall state (Movies, TV Shows, and Discover Trending feed)
  let pageItems = $state([]);
  let pageNum = $state(1);
  let hasMore = $state(true);
  let loadingPage = $state(false);
  let loadMoreError = $state('');
  let wallSeq = 0;
  let wallAbort = null;
  let wallKey = '';
  let sentinelEl = $state(null);
  let locallyHidden = $state({});

  // Personal recommendations ("Because You Watched..."), New Episodes Dropped, & My Watchlist
  let viewTab = $state('browse'); // 'browse' | 'watchlist'
  let newEpisodes = $state([]);
  let recRails = $state([]);
  let watchlistItems = $state([]);
  let recAbort = null;
  let wlAbort = null;

  function pad2(n) {
    return String(Number(n) || 0).padStart(2, '0');
  }

  function resolvePosterUrl(it) {
    if (!it) return '';
    if (it.poster_url) return it.poster_url;
    const p = String(it.poster_path || '').trim();
    if (!p) return '';
    if (p.startsWith('http://') || p.startsWith('https://') || p.startsWith('/api/')) return p;
    if (p.startsWith('/')) return `https://image.tmdb.org/t/p/w342${p}`;
    return p;
  }

  async function loadPersonalRecommendations() {
    if (mediaScope === 'none') return;
    if (recAbort) recAbort.abort();
    const ctrl = new AbortController();
    recAbort = ctrl;
    try {
      const res = await fetch(`/api/v1/discover/recommendations?lang=${encodeURIComponent(getLang())}`, { signal: ctrl.signal });
      if (!res.ok || ctrl.signal.aborted) return;
      const data = await res.json();
      if (ctrl.signal.aborted) return;
      newEpisodes = Array.isArray(data?.new_episodes) ? data.new_episodes : [];
      recRails = Array.isArray(data?.rails)
        ? data.rails.filter((r) => Array.isArray(r?.items) && r.items.length > 0)
        : [];
    } catch {
      // Non-blocking personalized rails degrade gracefully when unavailable.
    }
  }

  async function loadWatchlist() {
    if (mediaScope === 'none') return;
    if (wlAbort) wlAbort.abort();
    const ctrl = new AbortController();
    wlAbort = ctrl;
    try {
      const res = await fetch('/api/v1/watchlist', { signal: ctrl.signal });
      if (!res.ok || ctrl.signal.aborted) return;
      const data = await res.json();
      if (ctrl.signal.aborted) return;
      const list = Array.isArray(data) ? data : (Array.isArray(data?.items) ? data.items : []);
      watchlistItems = list;
    } catch {
      // Non-blocking watchlist fetch degrades gracefully when unavailable.
    }
  }

  async function removeWatchlistItem(it) {
    if (!it?.tmdb_id) return;
    const mt = it.media_type === 'tv' ? 'tv' : 'movie';
    const prev = watchlistItems;
    watchlistItems = prev.filter((w) => !(Number(w.tmdb_id) === Number(it.tmdb_id) && (w.media_type === 'tv' ? 'tv' : 'movie') === mt));
    try {
      const res = await fetch(`/api/v1/watchlist/${mt}/${it.tmdb_id}`, { method: 'DELETE' });
      if (!res.ok && res.status !== 404) {
        watchlistItems = prev;
        return;
      }
      if (typeof window !== 'undefined') {
        window.dispatchEvent(new CustomEvent('vibarr:watchlist-changed'));
      }
    } catch {
      watchlistItems = prev;
    }
  }

  function watchDroppedEpisode(ep) {
    if (!ep?.title_id) return;
    const params = { title_id: String(ep.title_id), media_type: 'tv' };
    if (ep.episode_id > 0) params.episode_id = String(ep.episode_id);
    router.navigate('media-player', params);
  }

  onMount(() => {
    loadPersonalRecommendations();
    loadWatchlist();
    const onWlChanged = () => loadWatchlist();
    if (typeof window !== 'undefined') {
      window.addEventListener('vibarr:watchlist-changed', onWlChanged);
    }
    return () => {
      if (typeof window !== 'undefined') {
        window.removeEventListener('vibarr:watchlist-changed', onWlChanged);
      }
    };
  });

  function itemKey(it) {
    if (!it) return '';
    return `${it.media_type === 'tv' ? 'tv' : 'movie'}:${it.tmdb_id ?? it.id ?? it.title}`;
  }

  async function quickHide(item) {
    if (!item || !onQuickBlacklist) return;
    const k = itemKey(item);
    const prevRes = results;
    const prevSmart = smartOverride;
    // The wall leaves out locallyHidden titles by itself, so pages that load meanwhile are kept.
    locallyHidden = { ...locallyHidden, [k]: true };
    results = results.filter((x) => itemKey(x) !== k);
    if (smartOverride !== null) {
      smartOverride = smartOverride.filter((x) => itemKey(x) !== k);
    }
    const shownRes = results;
    const shownSmart = smartOverride;
    try {
      const ok = await onQuickBlacklist(item, 'personal');
      if (ok === false) throw new Error('hide failed');
    } catch {
      const restored = { ...locallyHidden };
      delete restored[k];
      locallyHidden = restored;
      if (results === shownRes) results = prevRes;
      if (smartOverride === shownSmart) smartOverride = prevSmart;
    }
  }

  const titles = {
    discover: 'Discover',
    smart: 'Smart Hunt',
    movies: 'Popular Movies',
    tv: 'Popular TV Shows',
  };

  const sortOptions = [
    { value: 'popular', label: 'Popular' },
    { value: 'top_rated', label: 'Top Rated' },
    { value: 'newest', label: 'Newest Releases' },
    { value: 'hidden_gems', label: 'Hidden Gems' },
  ];

  const genreOptions = [
    { value: '', label: 'All Genres' },
    { value: 'action', label: 'Action' },
    { value: 'comedy', label: 'Comedy' },
    { value: 'drama', label: 'Drama' },
    { value: 'scifi', label: 'Sci-Fi' },
    { value: 'thriller', label: 'Thriller' },
    { value: 'horror', label: 'Horror' },
    { value: 'animation', label: 'Animation' },
    { value: 'documentary', label: 'Documentary' },
    { value: 'crime', label: 'Crime' },
    { value: 'fantasy', label: 'Fantasy' },
    { value: 'mystery', label: 'Mystery' },
    { value: 'family', label: 'Family' },
    { value: 'romance', label: 'Romance' },
  ];

  const ratingOptions = [
    { value: '', label: 'Any Rating' },
    { value: '6.5', label: '6.5+ ★' },
    { value: '7.5', label: '7.5+ ★' },
    { value: '8.0', label: '8.0+ ★' },
  ];

  const eraOptions = [
    { value: '', label: 'Any Era' },
    { value: '2020s', label: '2020s' },
    { value: '2010s', label: '2010s' },
    { value: '2000s', label: '2000s' },
    { value: '1990s', label: '1990s' },
    { value: 'classics', label: 'Classics (<1990)' },
  ];

  let hasActiveFilters = $derived(
    sortBy !== 'popular' || genre !== '' || minRating !== '' || era !== '' || hideOwned
  );

  let effectiveSmartHunt = $derived(smartOverride !== null ? smartOverride : smartHunt);

  function savePrefs() {
    try {
      localStorage.setItem(PREFS_KEY, JSON.stringify({
        sort: sortBy,
        genre,
        minRating,
        era,
        hideOwned,
      }));
    } catch {}
  }

  function dedupeMerge(existing, incoming) {
    const seen = new Set(existing.map((it) => `${it.media_type}:${it.tmdb_id}`));
    const out = [...existing];
    for (const it of incoming || []) {
      const k = `${it.media_type}:${it.tmdb_id}`;
      if (!seen.has(k)) {
        seen.add(k);
        out.push(it);
      }
    }
    return out;
  }

  function wallEndpoint(targetMode, nextPage) {
    const params = new URLSearchParams();
    params.set('page', String(nextPage));
    params.set('lang', getLang());
    // Filters saved on this browser by someone else must not thin out a child's picked list.
    if (hideOwned && !isKid) params.set('hide_owned', '1');
    const effMode = targetMode === 'movies' || targetMode === 'tv'
      ? targetMode
      : (mediaScope === 'movies' ? 'movies' : mediaScope === 'tv' ? 'tv' : targetMode);
    if (effMode === 'movies' || effMode === 'tv') {
      if (isKid) return `/api/v1/discover/${effMode}?${params.toString()}`;
      if (sortBy && sortBy !== 'popular') params.set('sort', sortBy);
      if (genre) params.set('genre', genre);
      if (minRating) params.set('min_rating', minRating);
      if (era) params.set('era', era);
      return `/api/v1/discover/${effMode}?${params.toString()}`;
    }
    return `/api/v1/discover/trending?${params.toString()}`;
  }

  async function fetchWallPage(targetMode, nextPage, replace = false) {
    if (wallAbort) wallAbort.abort();
    const ctrl = new AbortController();
    wallAbort = ctrl;
    const mySeq = ++wallSeq;
    loadingPage = true;
    loadMoreError = '';
    const hung = setTimeout(() => ctrl.abort(new DOMException('No answer in time.', 'TimeoutError')), 30000);
    try {
      const res = await fetch(wallEndpoint(targetMode, nextPage), { signal: ctrl.signal });
      if (mySeq !== wallSeq) return;
      if (!res.ok) {
        loadMoreError = `${t('Could not load more titles.')} (HTTP ${res.status})`;
        return;
      }
      const data = await res.json();
      const incoming = data.items || [];
      pageItems = replace ? incoming : dedupeMerge(pageItems, incoming);
      pageNum = data.page || nextPage;
      hasMore = Boolean(data.has_more) && pageNum < 50;
    } catch (err) {
      if (err?.name !== 'AbortError' && mySeq === wallSeq) {
        loadMoreError = t('Could not load more titles.');
      }
    } finally {
      clearTimeout(hung);
      if (mySeq === wallSeq) loadingPage = false;
    }
  }

  function loadNextPage() {
    if (loadingPage || !hasMore || query.trim().length >= 2) return;
    fetchWallPage(mode, pageNum + 1, false);
  }

  async function shuffleSmartHunt(nextVariant = null) {
    if (smartAbort) smartAbort.abort();
    smartAbort = new AbortController();
    const mySeq = ++smartSeq;
    smartShuffling = true;
    const v = nextVariant !== null ? nextVariant : (smartVariant + 1) % 8;
    smartVariant = v;
    try {
      const params = new URLSearchParams();
      params.set('lang', getLang());
      params.set('variant', String(v));
      params.set('shuffle', '1');
      if (hideOwned && !isKid) params.set('hide_owned', '1');
      const res = await fetch(`/api/v1/discover/smart-hunt?${params.toString()}`, { signal: smartAbort.signal });
      if (mySeq !== smartSeq) return;
      if (res.ok) {
        const data = await res.json();
        if (mySeq === smartSeq) smartOverride = data.items || [];
      }
    } catch {} finally {
      if (mySeq === smartSeq) smartShuffling = false;
    }
  }

  onDestroy(() => {
    clearTimeout(timer);
    if (searchAbort) searchAbort.abort();
    if (wallAbort) wallAbort.abort();
    if (smartAbort) smartAbort.abort();
    if (recAbort) recAbort.abort();
    if (wlAbort) wlAbort.abort();
  });

  function resetFilters() {
    sortBy = 'popular';
    genre = '';
    minRating = '';
    era = '';
    hideOwned = false;
    savePrefs();
  }

  // Reset local override whenever store smartHunt updates (e.g. after saving Smart Hunt config).
  $effect(() => {
    void smartHunt;
    smartOverride = null;
  });

  // Re-initialize the paginated grid whenever mode or filter preferences change.
  $effect(() => {
    const m = mode;
    const kid = isKid;
    const s = kid ? 'popular' : sortBy;
    const g = kid ? '' : genre;
    const mr = kid ? '' : minRating;
    const er = kid ? '' : era;
    const ho = kid ? false : hideOwned;
    const baseMovies = popularMovies;
    const baseTV = popularTV;
    const baseTrending = trending;
    savePrefs();

    const isWall = m === 'movies' || m === 'tv';
    const seed = m === 'movies' ? baseMovies : m === 'tv' ? baseTV : baseTrending;
    const seeded = isWall ? s === 'popular' && g === '' && mr === '' && er === '' && !ho : !ho;
    const key = JSON.stringify([m, s, g, mr, er, ho, mediaScope, getLang()]);
    // Fresh feeds alone (after hiding a title) must not throw away the pages already scrolled through.
    const keepWall = key === wallKey && seed.length > 0
      && untrack(() => pageNum > 1 || (!seeded && (pageItems.length > 0 || loadingPage)));
    wallKey = key;

    if (isWall) {
      if (keepWall) return;
      if (seeded && seed.length > 0) {
        if (wallAbort) wallAbort.abort();
        wallSeq++;
        pageItems = seed;
        pageNum = 1;
        hasMore = !untrack(() => isKid);
        loadingPage = false;
        loadMoreError = '';
      } else {
        pageItems = [];
        pageNum = 0;
        hasMore = true;
        fetchWallPage(m, 1, true);
      }
    } else {
      // Discover / Smart Hunt: seed the Explore More wall from Trending page 1 unless Hide Owned is active.
      if (keepWall) {
        // The wall stays; only the Smart Hunt row below follows the fresh feeds.
      } else if (seeded && seed.length > 0) {
        if (wallAbort) wallAbort.abort();
        wallSeq++;
        pageItems = seed;
        pageNum = 1;
        hasMore = !untrack(() => isKid);
        loadingPage = false;
        loadMoreError = '';
      } else {
        pageItems = [];
        pageNum = 0;
        hasMore = true;
        fetchWallPage('discover', 1, true);
      }
      const currentSmartVariant = untrack(() => smartVariant);
      if (ho) {
        shuffleSmartHunt(currentSmartVariant);
      } else if (currentSmartVariant === 0) {
        smartOverride = null;
      }
    }
  });

  // A title hidden here or in its detail window leaves the wall without reloading it.
  const hiddenBefore = discovery.lastHidden;
  $effect(() => {
    const hidden = discovery.lastHidden;
    if (!hidden || hidden === hiddenBefore) return;
    pageItems = untrack(() => pageItems).filter((x) => itemKey(x) !== itemKey(hidden));
  });

  // Infinite scroll observer on bottom sentinel element.
  $effect(() => {
    const el = sentinelEl;
    if (!el || typeof IntersectionObserver === 'undefined') return;
    const obs = new IntersectionObserver(
      (entries) => {
        if (entries.some((e) => e.isIntersecting)) {
          loadNextPage();
        }
      },
      { rootMargin: '420px 0px' }
    );
    obs.observe(el);
    return () => obs.disconnect();
  });

  let showLoadError = $derived(discoveryError && !loading && pageItems.length === 0);
  const playerEnabled = $derived(session.profile.module_web_player !== false);

  function canWatchItem(item) {
    return Boolean(playerEnabled && item?.playable && item?.title_id > 0);
  }

  function watchItem(item) {
    if (!item?.title_id) return;
    router.navigate('media-player', {
      title_id: String(item.title_id),
      media_type: item.media_type === 'tv' ? 'tv' : 'movie',
    });
  }

  function isRequested(item) {
    if (!item) return false;
    if (item.playable || item.title_id > 0 || item.request_status === 'pending' || item.request_status === 'approved' || item.request_status === 'in_library') return true;
    if (!(item.tmdb_id > 0)) return false;
    return Boolean(requestedKeys[`${item.media_type === 'tv' ? 'tv' : 'movie'}:${item.tmdb_id}`]);
  }

  function inLibrary(item) {
    if (!item) return false;
    if (item.playable || item.title_id > 0 || item.request_status === 'in_library') return true;
    return item.tmdb_id > 0 && requestedKeys[`${item.media_type === 'tv' ? 'tv' : 'movie'}:${item.tmdb_id}`] === 'in_library';
  }

  $effect(() => {
    return () => {
      clearTimeout(timer);
      if (searchAbort) searchAbort.abort();
      if (wallAbort) wallAbort.abort();
    };
  });

  function clearSearch() {
    clearTimeout(timer);
    if (searchAbort) searchAbort.abort();
    searchSeq++;
    query = '';
    results = [];
    searching = false;
    searchError = '';
    searchedQuery = '';
  }

  async function runSearch(q, mySeq) {
    searchAbort = new AbortController();
    try {
      const res = await fetch(`/api/v1/discover/search?q=${encodeURIComponent(q)}&lang=${encodeURIComponent(getLang())}`, { signal: searchAbort.signal });
      if (mySeq !== searchSeq) return;
      if (res.ok) {
        results = (await res.json()).items || [];
        searchError = '';
        searchedQuery = q;
      } else {
        const body = await res.json().catch(() => ({}));
        results = [];
        searchError = body.detail || `${t('Search failed')} (HTTP ${res.status}).`;
      }
    } catch (err) {
      if (err?.name !== 'AbortError' && mySeq === searchSeq) {
        results = [];
        searchError = err?.message || t('Network error searching TMDB.');
      }
    } finally {
      if (mySeq === searchSeq) searching = false;
    }
  }

  function retrySearch() {
    const q = query.trim();
    if (q.length < 2) return;
    clearTimeout(timer);
    if (searchAbort) searchAbort.abort();
    searching = true;
    searchError = '';
    runSearch(q, ++searchSeq);
  }

  function onInput() {
    clearTimeout(timer);
    if (searchAbort) searchAbort.abort();
    const q = query.trim();
    if (q.length < 2) {
      searchSeq++;
      results = [];
      searching = false;
      searchError = '';
      searchedQuery = '';
      return;
    }
    searching = true;
    searchError = '';
    const mySeq = ++searchSeq;
    timer = setTimeout(() => runSearch(q, mySeq), 320);
  }
</script>

<div class="crumb-bar">
  <div class="crumb-left">
    <button type="button" class="crumb-back" onclick={onBack}><ArrowLeft size={14} /> {t('Back')}</button>
    <span class="crumb-path"><Compass size={14} class="c-ic" /> {t('Requests')} <span class="c-sep">›</span> <strong>{t(titles[mode] || 'Discover')}</strong></span>
  </div>
  {#if pageItems.length > 0 && query.trim().length < 2}
    <span class="disc-count tnum">{pageItems.length} {t('titles loaded')}</span>
  {/if}
</div>

<div class="disc-search">
  <Search size={17} class="ds-ic" />
  <input id="discoverview-input-1" name="discoverview_input_1" class="ds-in" type="search" aria-label={t(mediaScope === 'movies' ? 'Search Movies…' : mediaScope === 'tv' ? 'Search TV Shows…' : 'Search Movies & TV Shows…')} placeholder={t(mediaScope === 'movies' ? 'Search Movies…' : mediaScope === 'tv' ? 'Search TV Shows…' : 'Search Movies & TV Shows…')} bind:value={query} oninput={onInput} />
  {#if query}<button type="button" class="ds-x" aria-label={t('Clear search')} onclick={clearSearch}><X size={15} /></button>{/if}
</div>

{#if query.trim().length < 2 && !isKid}
  <div class="pref-bar">
    <div class="pref-tabs" role="group" aria-label={t('Discovery view')}>
      <button
        type="button"
        class="pref-tab"
        class:active={viewTab === 'browse'}
        aria-pressed={viewTab === 'browse'}
        onclick={() => (viewTab = 'browse')}
      >
        <Compass size={13} /> {t(titles[mode] || 'Discover')}
      </button>
      <button
        type="button"
        class="pref-tab"
        class:active={viewTab === 'watchlist'}
        aria-pressed={viewTab === 'watchlist'}
        onclick={() => (viewTab = 'watchlist')}
      >
        <Bookmark size={13} fill={viewTab === 'watchlist' ? 'currentColor' : 'none'} />
        {t('Watchlist')}
        {#if watchlistItems.length > 0}<span class="tnum">({watchlistItems.length})</span>{/if}
      </button>
    </div>

    {#if viewTab === 'browse'}
      {#if mode === 'movies' || mode === 'tv'}
        <span class="pref-ic"><SlidersHorizontal size={14} /></span>
        <select id="disc-sort" name="disc_sort" aria-label={t('Sort by')} class="pref-sel" bind:value={sortBy}>
          {#each sortOptions as opt}<option value={opt.value}>{t(opt.label)}</option>{/each}
        </select>
        <select id="disc-genre" name="disc_genre" aria-label={t('Genre')} class="pref-sel" bind:value={genre}>
          {#each genreOptions as opt}<option value={opt.value}>{t(opt.label)}</option>{/each}
        </select>
        <select id="disc-rating" name="disc_rating" aria-label={t('Minimum rating')} class="pref-sel" bind:value={minRating}>
          {#each ratingOptions as opt}<option value={opt.value}>{t(opt.label)}</option>{/each}
        </select>
        <select id="disc-era" name="disc_era" aria-label={t('Release era')} class="pref-sel" bind:value={era}>
          {#each eraOptions as opt}<option value={opt.value}>{t(opt.label)}</option>{/each}
        </select>
      {:else}
        <button type="button" class="pref-btn" disabled={smartShuffling} onclick={() => shuffleSmartHunt()}>
          <Shuffle size={13} class={smartShuffling ? 'spin' : ''} /> {t('Fresh Picks')}
        </button>
      {/if}
      <label class="pref-toggle" class:on={hideOwned}>
        <input id="disc-hide-owned" name="disc_hide_owned" type="checkbox" bind:checked={hideOwned} />
        <span>{t('Hide already in library')}</span>
      </label>
      {#if (mode === 'movies' || mode === 'tv') && hasActiveFilters}
        <button type="button" class="pref-reset" onclick={resetFilters}>{t('Reset')}</button>
      {/if}
    {/if}
  </div>
{/if}

{#if query.trim().length >= 2}
  <section class="v-card" style="margin-bottom: 24px;">
    <p class="v-kicker">{t('SEARCH RESULTS')}</p>
    <h3 style="margin: 0 0 14px;">{searching ? t('Searching…') : `${t('Matches for')} “${query.trim()}”`}</h3>
    {#if searchError}
      <div class="disc-err" role="alert">
        <span>{searchError}</span>
        <button type="button" class="v-btn-ghost sm" onclick={retrySearch}><RefreshCw size={13} /> {t('Retry')}</button>
      </div>
    {:else if !searching && results.length === 0 && searchedQuery === query.trim()}
      <p class="disc-empty">{t('No matching movies or TV series found.')}</p>
    {:else if searching && results.length === 0}
      <div class="res-grid" role="status" aria-busy="true" aria-label={t('Searching…')}>
        {#each Array(6) as _, i (i)}
          <div class="res-card res-skel-card" aria-hidden="true">
            <div class="res-ph skel"></div>
            <div class="res-meta">
              <span class="skel skel-line"></span>
              <span class="skel skel-line short"></span>
            </div>
          </div>
        {/each}
      </div>
    {:else}
      <div class="res-grid">
        {#each results as item (`${item.media_type}:${item.tmdb_id}`)}
          <div class="res-card">
            <button type="button" class="v-card-open" aria-label={item.year ? `${item.title} (${item.year})` : item.title} onclick={() => onInspect?.(item)}></button>
            {#if item.poster_url}
              <img src={item.poster_url} alt={item.title} loading="lazy" decoding="async" />
            {:else}
              <div class="res-ph res-ph-empty" aria-hidden="true">{#if item.media_type === 'tv'}<Tv size={22} />{:else}<Film size={22} />{/if}</div>
            {/if}
            <div class="res-meta">
              <strong>{item.title}</strong>
              <span class="tnum">{(item.media_type || 'media').toUpperCase()} · {item.year || '—'} {#if item.rating > 0}· ★ {fmtNum(item.rating, 1)}{/if}</span>
              <div class="res-acts">
                {#if setupAction}
                  <button type="button" class="v-btn sm" title={t(setupAction.hint)} onclick={(e) => { e.stopPropagation(); onSetup?.(setupAction.route); }}>
                    <Wrench size={13} /> {t(setupAction.label)}
                  </button>
                {:else}
                  {#if canWatchItem(item)}
                    <button type="button" class="v-btn sm" aria-label={`${t('Watch Now')}: ${item.title}`} onclick={(e) => { e.stopPropagation(); watchItem(item); }}>
                      <Play size={13} fill="currentColor" /> {t('Watch Now')}
                    </button>
                  {:else}
                    {#if canAdd && !inLibrary(item)}
                      <button type="button" class="v-btn sm" aria-label={`${t('Add to Library')}: ${item.title}`} onclick={(e) => { e.stopPropagation(); onQuickAdd?.(item); }}><Plus size={13} /> {t('Add')}</button>
                    {/if}
                    {#if isRequested(item)}
                      <button type="button" class="v-btn-ghost sm req-done-btn" disabled onclick={(e) => e.stopPropagation()}><Check size={13} /> {inLibrary(item) ? t('In Library') : t('Requested')}</button>
                    {:else if !canAdd}
                      <button type="button" class="v-btn-ghost sm" aria-label={`${t('Request')} ${item.title}`} onclick={(e) => { e.stopPropagation(); onQuickRequest?.(item); }}><Inbox size={13} /> {t('Request')}</button>
                    {/if}
                  {/if}
                  {#if onQuickBlacklist}
                    <button
                      type="button"
                      class="v-btn-ghost sm res-hide-btn"
                      title={t('Hide from your discovery feeds')}
                      aria-label={`${t('Hide')} ${item.title}`}
                      onclick={(e) => { e.stopPropagation(); quickHide(item); }}
                    >
                      <Ban size={13} />
                    </button>
                  {/if}
                {/if}
              </div>
            </div>
          </div>
        {/each}
      </div>
    {/if}
  </section>
{/if}

{#if showLoadError}
  <div class="disc-err disc-load-err" role="alert">
    <span>{t('Could not load discovery titles.')} {canAdd ? t('No discovery titles available right now. Check your network connection or TMDB settings.') : ''}</span>
    <button type="button" class="v-btn-ghost sm" onclick={() => onRetry?.()}><RefreshCw size={13} /> {t('Retry')}</button>
  </div>
{/if}

{#if query.trim().length < 2}
  {#if viewTab === 'watchlist' && !isKid}
    <section class="wl-section">
      <div class="explore-hdr" style="margin-top: 4px;">
        <h3>{t('My Watchlist')}</h3>
        <span class="explore-sub">{t('Saved movies and shows — highlighted as soon as they are ready to watch')}</span>
      </div>
      {#if watchlistItems.length === 0}
        <div class="v-card disc-empty-box" style="padding: 22px;">
          <p class="disc-empty" style="margin:0;">{t('Your Watchlist is empty. Open any movie or TV show and tap Watchlist to save it here.')}</p>
          <button type="button" class="v-btn-ghost sm" onclick={() => (viewTab = 'browse')}>{t('Browse Titles')}</button>
        </div>
      {:else}
        <div class="poster-wall">
          {#each watchlistItems as wl (`wl:${wl.media_type}:${wl.tmdb_id}`)}
            {@const readyNow = canWatchItem(wl)}
            {@const poster = resolvePosterUrl(wl)}
            <div class="wall-card" class:wl-ready-card={readyNow}>
              <button type="button" class="v-card-open" aria-label={wl.year ? `${wl.title} (${wl.year})` : wl.title} onclick={() => onInspect?.({ ...wl, poster_url: poster })}></button>
              <div class="wall-frame">
                {#if poster}
                  <img src={poster} alt={wl.title} loading="lazy" decoding="async" />
                {:else}
                  <div class="wall-ph"><span>{wl.title}</span></div>
                {/if}
                <span class="wall-type" class:movie={wl.media_type === 'movie'} class:tv={wl.media_type === 'tv'}>
                  {wl.media_type === 'tv' ? t('TV') : t('MOVIE')}
                </span>
                {#if readyNow}
                  <span class="wall-req-ribbon">{t('Ready to Watch')}</span>
                {:else if isRequested(wl)}
                  <span class="wall-req-ribbon">{inLibrary(wl) ? t('In Library') : t('Requested')}</span>
                {/if}
                <div class="wall-quick-acts wl-always" role="group" aria-label={`${t('Watchlist actions for')} ${wl.title}`}>
                  {#if readyNow}
                    <button
                      type="button"
                      class="wqa-btn watch"
                      title={t('Watch Now')}
                      aria-label={`${t('Watch Now')}: ${wl.title}`}
                      onclick={(e) => { e.stopPropagation(); watchItem(wl); }}
                    >
                      <Play size={14} fill="currentColor" />
                    </button>
                  {/if}
                  <button
                    type="button"
                    class="wqa-btn hide"
                    title={t('Remove from Watchlist')}
                    aria-label={`${t('Remove from Watchlist')}: ${wl.title}`}
                    onclick={(e) => { e.stopPropagation(); removeWatchlistItem(wl); }}
                  >
                    <X size={14} />
                  </button>
                </div>
              </div>
              <div class="wall-meta">
                <strong title={wl.title}>{wl.title}</strong>
                <div class="wall-sub tnum">
                  <span>{wl.year || '—'}</span>
                  {#if readyNow}
                    <span class="wl-ready-txt">{t('Ready to Watch')}</span>
                  {:else if wl.auto_request}
                    <span class="wl-auto-txt">{t('Auto-Request')}</span>
                  {/if}
                </div>
              </div>
            </div>
          {/each}
        </div>
      {/if}
    </section>
  {:else}
    {#if isKid}
      <div class="explore-hdr">
        <h3>{t('Picked for you')}</h3>
        <span class="explore-sub">{t('Movies and shows a grown-up chose for you.')}</span>
      </div>
    {:else if mode !== 'movies' && mode !== 'tv'}
      {#if newEpisodes.length > 0 && playerEnabled}
        <section class="pers-rail" aria-label={t('New Episodes for Shows You Watch')}>
          <div class="pers-head">
            <span class="pers-emblem emerald"><Tv size={16} /></span>
            <h3>{t('New Episodes for Shows You Watch')}</h3>
            <span class="v-pill emerald tnum">{newEpisodes.length}</span>
          </div>
          <div class="pers-ep-strip">
            {#each newEpisodes as ep (`ep:${ep.title_id}:${ep.episode_id || ep.episode_number || 0}`)}
              {@const sNum = ep.season_number ?? ep.season ?? 0}
              {@const eNum = ep.episode_number ?? ep.episode ?? 0}
              {@const badge = ep.episode_code || `S${pad2(sNum)}E${pad2(eNum)}`}
              {@const unwatched = Number(ep.unwatched_count ?? ep.new_count ?? 1) || 1}
              {@const showName = ep.series_title || ep.show_title || ep.title || t('TV Series')}
              {@const epName = ep.episode_title || (ep.series_title ? ep.title : ep.name) || ''}
              <div class="pers-ep-card">
                <div class="pers-ep-top">
                  <span class="pers-ep-code tnum">{badge}</span>
                  <span class="pers-ep-unwatched tnum">{tf('{n} unwatched', { n: unwatched })}</span>
                </div>
                <strong class="pers-ep-show" title={showName}>{showName}</strong>
                {#if epName}
                  <span class="pers-ep-name" title={epName}>{epName}</span>
                {/if}
                <button
                  type="button"
                  class="v-btn sm pers-watch-btn"
                  onclick={() => watchDroppedEpisode(ep)}
                >
                  <Play size={13} fill="currentColor" /> {t('Watch Now')}
                </button>
              </div>
            {/each}
          </div>
        </section>
      {/if}

      {#if watchlistItems.length > 0}
        <section class="pers-rail" aria-label={t('My Watchlist')}>
          <div class="pers-head">
            <span class="pers-emblem amber"><Bookmark size={16} fill="currentColor" /></span>
            <h3>{t('My Watchlist')}</h3>
            <span class="v-pill gold tnum">{watchlistItems.length}</span>
          </div>
          <div class="pers-wl-strip">
            {#each watchlistItems as wl (`rail-wl:${wl.media_type}:${wl.tmdb_id}`)}
              {@const readyNow = canWatchItem(wl)}
              {@const poster = resolvePosterUrl(wl)}
              <div class="pers-wl-card" class:ready={readyNow}>
                <button
                  type="button"
                  class="pers-wl-poster"
                  aria-label={wl.title}
                  onclick={() => onInspect?.({ ...wl, poster_url: poster })}
                >
                  {#if poster}
                    <img src={poster} alt={wl.title} loading="lazy" decoding="async" />
                  {:else}
                    <div class="pers-wl-ph"><span>{wl.title}</span></div>
                  {/if}
                  {#if readyNow}
                    <span class="pers-wl-badge">{t('Ready to Watch')}</span>
                  {/if}
                </button>
                <button
                  type="button"
                  class="pers-wl-rm"
                  title={t('Remove from Watchlist')}
                  aria-label={`${t('Remove from Watchlist')}: ${wl.title}`}
                  onclick={() => removeWatchlistItem(wl)}
                >
                  <X size={12} />
                </button>
                <div class="pers-wl-meta">
                  <strong title={wl.title}>{wl.title}</strong>
                  <span class="tnum">{wl.year || '—'}</span>
                  {#if readyNow}
                    <button type="button" class="pers-wl-watch" onclick={() => watchItem(wl)}>
                      <Play size={11} fill="currentColor" /> {t('Watch Now')}
                    </button>
                  {:else}
                    <button type="button" class="pers-wl-det" onclick={() => onInspect?.({ ...wl, poster_url: poster })}>
                      {t('Details')}
                    </button>
                  {/if}
                </div>
              </div>
            {/each}
          </div>
        </section>
      {/if}

      <PosterCarousel
        title={t('Smart Hunt')}
        icon="flame"
        items={effectiveSmartHunt}
        loading={loading || smartShuffling}
        {canAdd}
        {requestedKeys}
        hideRequested={true}
        subtitle={smartSummary}
        shuffling={smartShuffling}
        onShuffle={() => shuffleSmartHunt()}
        onConfigure={onConfigureSmartHunt}
        {setupAction}
        {onSetup}
        onAdd={onQuickAdd}
        onRequest={onQuickRequest}
        onBlacklist={quickHide}
        {onInspect}
      />

      {#each recRails as rail, ri (`rec:${rail.seed_tmdb_id || rail.seed_title || ri}`)}
        <PosterCarousel
          title={rail.seed_title ? tf('Because You Watched {title}', { title: rail.seed_title }) : (rail.title || t('Recommended For You'))}
          icon="trending"
          items={rail.items}
          loading={false}
          {canAdd}
          {requestedKeys}
          {setupAction}
          {onSetup}
          onAdd={onQuickAdd}
          onRequest={onQuickRequest}
          onBlacklist={quickHide}
          {onInspect}
        />
      {/each}

      <PosterCarousel title={t('Trending This Week')} icon="trending" items={trending} {loading} {canAdd} {requestedKeys} {setupAction} {onSetup} onAdd={onQuickAdd} onRequest={onQuickRequest} onBlacklist={quickHide} {onInspect} />

      <div class="explore-hdr">
        <h3>{t('Explore More')}</h3>
        <span class="explore-sub">{t(mediaScope === 'movies' ? 'Scroll down to keep browsing fresh movies' : mediaScope === 'tv' ? 'Scroll down to keep browsing fresh TV shows' : 'Scroll down to keep browsing fresh movies and shows')}</span>
      </div>
    {/if}

    {#if (loading || loadingPage) && pageItems.length === 0}
      <div class="poster-wall" role="status" aria-busy="true" aria-label={t('Loading titles…')}>
        {#each Array(12) as _, i (i)}
          <div class="wall-card wall-skel-card" aria-hidden="true">
            <div class="wall-frame skel"></div>
            <div class="wall-meta">
              <span class="skel skel-line"></span>
              <span class="skel skel-line short"></span>
            </div>
          </div>
        {/each}
      </div>
    {:else if !showLoadError && pageItems.length === 0 && !loadingPage}
      <div class="disc-empty-box">
        <p class="disc-empty">
          {isKid
            ? t('A grown-up picks the movies and shows for this profile. Ask them to add some.')
            : hasActiveFilters
            ? t('No titles match your current filters. Try widening the genre, era, or rating.')
            : canAdd
              ? t('No discovery titles available right now. Check your network connection or TMDB settings.')
              : t('Nothing to show here yet. Check back soon.')}
        </p>
        {#if !isKid && hasActiveFilters}
          <button type="button" class="v-btn-ghost sm" onclick={resetFilters}>{t('Reset Filters')}</button>
        {:else if !isKid && onRetry}
          <button type="button" class="v-btn-ghost sm" onclick={() => onRetry?.()}><RefreshCw size={13} /> {t('Retry')}</button>
        {/if}
      </div>
    {/if}

    <div class="poster-wall">
      {#each pageItems.filter((it) => !locallyHidden[itemKey(it)]) as item (`${item.media_type}:${item.tmdb_id}`)}
        <div class="wall-card">
          <button type="button" class="v-card-open" aria-label={item.year ? `${item.title} (${item.year})` : item.title} onclick={() => onInspect?.(item)}></button>
          <div class="wall-frame">
            {#if item.poster_url}
              <img src={item.poster_url} alt={item.title} loading="lazy" decoding="async" />
            {:else}
              <div class="wall-ph"><span>{item.title}</span></div>
            {/if}
            <span class="wall-type" class:movie={item.media_type === 'movie'} class:tv={item.media_type === 'tv'}>{item.media_type === 'tv' ? t('TV') : t('MOVIE')}</span>
            {#if isRequested(item)}
              <span class="wall-req-ribbon" aria-label={inLibrary(item) ? t('In Library') : t('Requested')}>{inLibrary(item) ? t('In Library') : t('Requested')}</span>
            {/if}
            {#if !setupAction}
              <div class="wall-quick-acts" role="group" aria-label={`${t('Quick actions for')} ${item.title}`}>
                {#if canWatchItem(item)}
                  <button
                    type="button"
                    class="wqa-btn watch"
                    title={t('Watch Now')}
                    aria-label={`${t('Watch Now')}: ${item.title}`}
                    onclick={(e) => { e.stopPropagation(); watchItem(item); }}
                  >
                    <Play size={14} fill="currentColor" />
                  </button>
                {:else if isRequested(item)}
                  <span class="wqa-btn requested" title={inLibrary(item) ? t('In Library') : t('Requested')} aria-label={inLibrary(item) ? t('In Library') : t('Requested')}>
                    <Check size={14} />
                  </span>
                {:else if !canAdd}
                  <button
                    type="button"
                    class="wqa-btn amber"
                    title={t('Request Title')}
                    aria-label={`${t('Request')} ${item.title}`}
                    onclick={(e) => { e.stopPropagation(); onQuickRequest?.(item); }}
                  >
                    <Inbox size={14} />
                  </button>
                {/if}
                {#if canAdd && !inLibrary(item)}
                  <button
                    type="button"
                    class="wqa-btn indigo"
                    title={t('Add to Library')}
                    aria-label={`${t('Add to Library')}: ${item.title}`}
                    onclick={(e) => { e.stopPropagation(); onQuickAdd?.(item); }}
                  >
                    <Plus size={15} />
                  </button>
                {/if}
                {#if onQuickBlacklist}
                  <button
                    type="button"
                    class="wqa-btn hide"
                    title={t('Hide from your discovery feeds')}
                    aria-label={`${t('Hide')} ${item.title}`}
                    onclick={(e) => { e.stopPropagation(); quickHide(item); }}
                  >
                    <Ban size={13} />
                  </button>
                {/if}
              </div>
            {/if}
          </div>
          <div class="wall-meta">
            <strong title={item.title}>{item.title}</strong>
            <div class="wall-sub tnum">
              <span>{item.year || '—'}</span>
              {#if item.rating > 0}<span class="w-star"><Star size={11} fill="currentColor" /> {fmtNum(item.rating, 1)}</span>{/if}
            </div>
          </div>
        </div>
      {/each}
    </div>

    <div class="wall-foot" bind:this={sentinelEl}>
      {#if loadMoreError}
        <div class="disc-err" role="alert">
          <span>{loadMoreError}</span>
          <button type="button" class="v-btn-ghost sm" onclick={loadNextPage}><RefreshCw size={13} /> {t('Retry')}</button>
        </div>
      {:else if loadingPage && pageItems.length > 0}
        <span class="load-more-status"><RefreshCw size={14} class="spin" /> {t('Loading more titles…')}</span>
      {:else if hasMore && pageItems.length > 0}
        <button type="button" class="v-btn-ghost load-more-btn" onclick={loadNextPage}>
          <ChevronDown size={15} /> {t('Load More')}
        </button>
      {:else if pageItems.length > 0}
        <span class="load-more-end">{t('End of list')}</span>
      {/if}
    </div>
  {/if}
{/if}

<style>
  .crumb-bar { margin-bottom: 18px; }
  .disc-count { font-size: 0.76rem; color: var(--muted); }

  .disc-search { position: relative; display: flex; align-items: center; margin-bottom: 14px; }
  :global(.ds-ic) { position: absolute; left: 15px; color: var(--muted); pointer-events: none; }
  .ds-in {
    width: 100%; height: 44px; padding: 0 40px 0 42px; border-radius: 10px;
    border: 1px solid rgba(71, 85, 105, 0.4); background: rgba(15, 23, 42, 0.65); color: var(--text); font-size: 0.9rem;
  }
  .ds-in:focus { outline: none; border-color: rgba(99, 102, 241, 0.55); box-shadow: 0 0 0 2px rgba(99, 102, 241, 0.12); }
  .ds-in::-webkit-search-cancel-button { -webkit-appearance: none; appearance: none; display: none; }
  .ds-x { position: absolute; right: 12px; border: none; background: transparent; color: var(--muted); cursor: pointer; }

  .pref-bar {
    display: flex; align-items: center; gap: 8px; flex-wrap: wrap;
    margin-bottom: 20px; padding: 8px 10px; border-radius: 10px;
    background: rgba(15, 23, 42, 0.48); border: 1px solid rgba(148, 163, 184, 0.12);
  }
  .pref-ic { display: inline-flex; color: #818cf8; padding: 0 2px; }
  .pref-sel {
    height: 32px; padding: 0 10px; border-radius: 8px;
    border: 1px solid rgba(148, 163, 184, 0.2); background: rgba(15, 23, 42, 0.8);
    color: var(--text); font-size: 0.8rem; cursor: pointer;
  }
  .pref-sel:focus { outline: none; border-color: #6366f1; }
  .pref-btn {
    display: inline-flex; align-items: center; gap: 6px; height: 32px; padding: 0 12px;
    border-radius: 8px; border: 1px solid rgba(99, 102, 241, 0.35);
    background: rgba(99, 102, 241, 0.16); color: #c7d2fe; font-size: 0.8rem; font-weight: 600; cursor: pointer;
  }
  .pref-btn:hover:not(:disabled) { background: rgba(99, 102, 241, 0.28); color: #fff; }
  .pref-btn:disabled { opacity: 0.6; cursor: wait; }
  .pref-toggle {
    display: inline-flex; align-items: center; gap: 6px; height: 32px; padding: 0 10px;
    border-radius: 8px; border: 1px solid rgba(148, 163, 184, 0.2);
    background: rgba(15, 23, 42, 0.65); color: var(--text-secondary); font-size: 0.78rem;
    cursor: pointer; user-select: none;
  }
  .pref-toggle.on { border-color: rgba(16, 185, 129, 0.45); background: rgba(16, 185, 129, 0.14); color: #6ee7b7; }
  .pref-toggle input { accent-color: #10b981; margin: 0; }
  .pref-reset {
    height: 32px; padding: 0 10px; border-radius: 8px; border: 1px solid transparent;
    background: transparent; color: var(--muted); font-size: 0.78rem; cursor: pointer;
  }
  .pref-reset:hover { color: #f8fafc; border-color: rgba(148, 163, 184, 0.2); }
  .pref-tabs { display: inline-flex; align-items: center; gap: 6px; }
  .pref-tab {
    display: inline-flex; align-items: center; gap: 6px; height: 32px; padding: 0 12px;
    border-radius: 8px; border: 1px solid rgba(148, 163, 184, 0.2);
    background: rgba(15, 23, 42, 0.72); color: #cbd5e1; font-size: 0.79rem; font-weight: 700; cursor: pointer;
  }
  .pref-tab:hover { border-color: rgba(129, 140, 248, 0.45); color: #fff; }
  .pref-tab.active {
    background: rgba(99, 102, 241, 0.24); border-color: rgba(129, 140, 248, 0.65); color: #fff;
  }

  .wl-section { margin-bottom: 20px; }
  .wl-ready-card { border-color: rgba(16, 185, 129, 0.48); }
  .wall-quick-acts.wl-always { opacity: 1; transform: none; }
  .wl-ready-txt { color: #6ee7b7; font-weight: 700; }
  .wl-auto-txt { color: #fde68a; font-weight: 600; }

  .pers-rail { margin-bottom: 22px; }
  .pers-head { display: flex; align-items: center; gap: 10px; margin-bottom: 11px; }
  .pers-head h3 { margin: 0; font-size: 1.15rem; font-weight: 700; color: #f8fafc; }
  .pers-emblem {
    width: 30px; height: 30px; border-radius: 9px; display: grid; place-items: center;
  }
  .pers-emblem.emerald { background: rgba(16, 185, 129, 0.14); color: #34d399; border: 1px solid rgba(16, 185, 129, 0.32); }
  .pers-emblem.amber { background: rgba(245, 158, 11, 0.14); color: #fbbf24; border: 1px solid rgba(245, 158, 11, 0.32); }

  .pers-ep-strip, .pers-wl-strip {
    display: flex; gap: 14px; overflow-x: auto; padding: 4px 2px 12px;
    scroll-snap-type: x proximity; scrollbar-width: thin;
  }
  .pers-ep-card {
    flex: 0 0 228px; width: 228px; scroll-snap-align: start;
    display: flex; flex-direction: column; gap: 6px;
    padding: 12px 14px; border-radius: 12px;
    background: linear-gradient(145deg, rgba(16, 185, 129, 0.09), rgba(15, 23, 42, 0.85));
    border: 1px solid rgba(16, 185, 129, 0.3);
  }
  .pers-ep-top { display: flex; align-items: center; justify-content: space-between; gap: 6px; }
  .pers-ep-code {
    padding: 2px 7px; border-radius: 6px; font-size: 0.71rem; font-weight: 800;
    background: rgba(99, 102, 241, 0.22); border: 1px solid rgba(129, 140, 248, 0.42); color: #c7d2fe;
  }
  .pers-ep-unwatched {
    padding: 2px 7px; border-radius: 999px; font-size: 0.69rem; font-weight: 700;
    background: rgba(16, 185, 129, 0.18); color: #6ee7b7;
  }
  .pers-ep-show { font-size: 0.88rem; color: #f8fafc; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
  .pers-ep-name { font-size: 0.76rem; color: #94a3b8; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
  .pers-watch-btn { margin-top: auto; width: 100%; justify-content: center; }

  .pers-wl-card {
    position: relative; flex: 0 0 144px; width: 144px; scroll-snap-align: start;
    display: flex; flex-direction: column;
    border-radius: 12px; overflow: hidden;
    background: rgba(20, 30, 48, 0.62); border: 1px solid rgba(148, 163, 184, 0.14);
  }
  .pers-wl-card.ready { border-color: rgba(16, 185, 129, 0.48); box-shadow: 0 0 20px -8px rgba(16, 185, 129, 0.4); }
  .pers-wl-poster {
    position: relative; width: 144px; height: 210px; padding: 0; border: none;
    background: #1e293b; cursor: pointer; overflow: hidden; display: block;
  }
  .pers-wl-poster img { width: 100%; height: 100%; object-fit: cover; display: block; }
  .pers-wl-ph {
    width: 100%; height: 100%; display: grid; place-items: center; padding: 10px;
    font-size: 0.76rem; font-weight: 600; color: var(--muted); text-align: center;
  }
  .pers-wl-badge {
    position: absolute; left: 7px; bottom: 7px;
    padding: 2px 7px; border-radius: 6px;
    background: rgba(16, 185, 129, 0.94); color: #052e16;
    font-size: 0.62rem; font-weight: 800; text-transform: uppercase;
  }
  .pers-wl-rm {
    position: absolute; top: 7px; right: 7px; z-index: 3;
    width: 25px; height: 25px; border-radius: 999px;
    border: 1px solid rgba(255, 255, 255, 0.2);
    background: rgba(15, 23, 42, 0.85); color: #fda4af;
    display: grid; place-items: center; cursor: pointer;
  }
  .pers-wl-rm:hover { background: rgba(225, 29, 72, 0.92); color: #fff; }
  .pers-wl-meta { padding: 8px 9px 9px; display: flex; flex-direction: column; gap: 3px; flex: 1; }
  .pers-wl-meta strong { font-size: 0.79rem; color: #f8fafc; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
  .pers-wl-meta span { font-size: 0.71rem; color: var(--muted); }
  .pers-wl-watch, .pers-wl-det {
    margin-top: 4px; height: 27px; border-radius: 7px; border: none;
    display: inline-flex; align-items: center; justify-content: center; gap: 4px;
    font-size: 0.72rem; font-weight: 700; cursor: pointer;
  }
  .pers-wl-watch { background: linear-gradient(135deg, #10b981, #34d399); color: #052e16; }
  .pers-wl-det { background: rgba(30, 41, 59, 0.8); border: 1px solid rgba(148, 163, 184, 0.22); color: #cbd5e1; }

  .explore-hdr {
    display: flex; align-items: baseline; justify-content: space-between; gap: 12px; flex-wrap: wrap;
    margin: 26px 0 14px;
  }
  .explore-hdr h3 { margin: 0; font-size: 1.05rem; }
  .explore-sub { font-size: 0.78rem; color: var(--muted); }

  .disc-err {
    display: flex; align-items: center; justify-content: space-between; gap: 10px; flex-wrap: wrap;
    padding: 10px 14px; border-radius: 10px;
    background: rgba(244, 63, 94, 0.12); border: 1px solid rgba(244, 63, 94, 0.32);
    color: #fda4af; font-size: 0.84rem;
  }
  .disc-empty { margin: 4px 0 0; font-size: 0.86rem; color: var(--muted); }
  .disc-empty-box { display: flex; flex-direction: column; align-items: flex-start; gap: 10px; margin-top: 4px; }
  .disc-load-err { margin-bottom: 18px; }

  .skel, .res-ph.skel, .wall-frame.skel {
    background: linear-gradient(110deg, rgba(17, 24, 39, 0.7) 25%, rgba(30, 41, 59, 0.85) 50%, rgba(17, 24, 39, 0.7) 75%);
    background-size: 200% 100%;
    animation: disc-shimmer 1.4s infinite linear;
  }
  .skel-line { display: block; height: 10px; width: 80%; border-radius: 5px; margin-top: 4px; }
  .skel-line.short { width: 45%; }
  .res-skel-card, .wall-skel-card { cursor: default; pointer-events: none; }
  @keyframes disc-shimmer { from { background-position: 200% 0; } to { background-position: -200% 0; } }
  @keyframes disc-spin { to { transform: rotate(360deg); } }
  :global(.spin) { animation: disc-spin 0.9s linear infinite; }
  @media (prefers-reduced-motion: reduce) { .skel, :global(.spin) { animation: none; } }

  .res-grid { display: grid; grid-template-columns: repeat(auto-fill, minmax(min(240px, 100%), 1fr)); gap: 12px; }
  .res-card { position: relative; display: flex; gap: 12px; padding: 10px; border-radius: 12px; background: rgba(15, 23, 42, 0.65); border: 1px solid var(--stroke); cursor: pointer; }
  .res-card:hover { border-color: rgba(99, 102, 241, 0.45); }
  .res-card img, .res-ph { width: 62px; height: 92px; border-radius: 8px; object-fit: cover; flex-shrink: 0; background: #1e293b; }
  .res-ph-empty { display: flex; align-items: center; justify-content: center; color: var(--muted); }
  .res-meta { display: flex; flex-direction: column; gap: 4px; min-width: 0; flex: 1; }
  .res-meta strong { font-size: 0.88rem; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
  .res-meta span { font-size: 0.76rem; color: var(--muted); }
  .res-acts { position: relative; z-index: 2; display: flex; flex-wrap: wrap; gap: 6px; margin-top: auto; }
  .sm { height: 30px; padding: 0 10px; font-size: 0.75rem; }
  .req-done-btn {
    background: rgba(16, 185, 129, 0.16);
    border-color: rgba(16, 185, 129, 0.4);
    color: #6ee7b7;
    cursor: default;
    opacity: 0.95;
  }

  .poster-wall { display: grid; grid-template-columns: repeat(auto-fill, minmax(154px, 1fr)); gap: 18px; }
  .wall-card {
    position: relative;
    border-radius: 12px; overflow: hidden; background: rgba(20, 30, 48, 0.55);
    border: 1px solid rgba(148, 163, 184, 0.08); cursor: pointer;
    transition: transform 0.2s ease, border-color 0.2s ease, box-shadow 0.2s ease;
  }
  .wall-card:hover { transform: translateY(-5px); border-color: rgba(245, 158, 11, 0.35); box-shadow: 0 14px 32px rgba(0, 0, 0, 0.42); }
  .wall-frame { position: relative; aspect-ratio: 2 / 3; background: #1e293b; overflow: hidden; }
  .wall-req-ribbon {
    position: absolute;
    top: 16px;
    right: -30px;
    width: 114px;
    padding: 3px 0;
    text-align: center;
    transform: rotate(45deg);
    font-size: 0.56rem;
    font-weight: 800;
    letter-spacing: 0.08em;
    text-transform: uppercase;
    color: #052e16;
    background: linear-gradient(135deg, #34d399 0%, #10b981 100%);
    box-shadow: 0 2px 8px rgba(0, 0, 0, 0.45);
    border-top: 1px solid rgba(255, 255, 255, 0.35);
    border-bottom: 1px solid rgba(0, 0, 0, 0.25);
    z-index: 3;
    pointer-events: none;
  }
  .wall-frame img { width: 100%; height: 100%; object-fit: cover; display: block; }
  .wall-ph {
    width: 100%; height: 100%; display: grid; place-items: center; padding: 14px;
    text-align: center; font-size: 0.82rem; font-weight: 600; color: var(--muted);
    background: linear-gradient(160deg, rgba(30, 41, 59, 0.9), rgba(15, 23, 42, 0.95));
  }
  .wall-type { position: absolute; top: 8px; left: 8px; padding: 2px 7px; border-radius: 6px; font-size: 0.62rem; font-weight: 800; background: rgba(15, 23, 42, 0.82); color: #fbbf24; }
  .wall-type.tv { color: #a5b4fc; }
  .wall-quick-acts {
    position: absolute;
    left: 8px;
    right: 8px;
    bottom: 8px;
    z-index: 4;
    display: flex;
    align-items: center;
    justify-content: flex-end;
    gap: 6px;
    opacity: 0;
    transform: translateY(4px);
    transition: opacity 0.16s ease, transform 0.16s ease;
    pointer-events: none;
  }
  .wall-quick-acts > * { pointer-events: auto; }
  .wall-card:hover .wall-quick-acts,
  .wall-card:focus-within .wall-quick-acts {
    opacity: 1;
    transform: translateY(0);
  }
  .wqa-btn {
    width: 30px;
    height: 30px;
    border-radius: 999px;
    display: inline-grid;
    place-items: center;
    border: 1px solid rgba(255, 255, 255, 0.18);
    background: rgba(10, 15, 28, 0.86);
    backdrop-filter: blur(8px);
    -webkit-backdrop-filter: blur(8px);
    color: #f8fafc;
    cursor: pointer;
    box-shadow: 0 4px 12px rgba(0, 0, 0, 0.48);
    transition: transform 0.14s ease, filter 0.14s ease, border-color 0.14s ease, background 0.14s ease;
  }
  .wqa-btn:hover { transform: scale(1.08); }
  .wqa-btn.amber {
    background: linear-gradient(135deg, rgba(245, 158, 11, 0.94), rgba(217, 119, 6, 0.94));
    border-color: rgba(251, 191, 36, 0.7);
    color: #0f172a;
  }
  .wqa-btn.indigo {
    background: rgba(79, 70, 229, 0.92);
    border-color: rgba(165, 180, 252, 0.65);
    color: #eef2ff;
  }
  .wqa-btn.hide {
    background: rgba(15, 23, 42, 0.88);
    border-color: rgba(244, 63, 94, 0.45);
    color: #fda4af;
  }
  .wqa-btn.hide:hover {
    background: rgba(225, 29, 72, 0.92);
    border-color: rgba(253, 164, 175, 0.75);
    color: #fff;
  }
  .wqa-btn.requested {
    background: rgba(16, 185, 129, 0.9);
    border-color: rgba(110, 231, 183, 0.7);
    color: #052e16;
    cursor: default;
  }
  .wqa-btn.watch {
    background: linear-gradient(135deg, #10b981, #34d399);
    border-color: rgba(167, 243, 208, 0.8);
    color: #052e16;
  }
  .res-hide-btn { padding: 0 8px; color: #fda4af; border-color: rgba(244, 63, 94, 0.3); }
  .res-hide-btn:hover { background: rgba(244, 63, 94, 0.18); border-color: rgba(244, 63, 94, 0.55); color: #fff; }
  @media (hover: none) {
    .wall-quick-acts { opacity: 0.95; transform: none; }
  }
  @media (pointer: coarse) {
    .wall-quick-acts { gap: 8px; }
    .wqa-btn { width: 40px; height: 40px; }
    .wqa-btn.hide { display: none; }
  }
  @media (prefers-reduced-motion: reduce) {
    .wall-quick-acts, .wqa-btn { transition: none; }
  }
  .wall-meta { padding: 10px; }
  .wall-meta strong { display: block; font-size: 0.83rem; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
  .wall-sub { display: flex; justify-content: space-between; margin-top: 4px; font-size: 0.75rem; color: var(--muted); }
  .w-star { display: inline-flex; align-items: center; gap: 3px; color: #fbbf24; font-weight: 700; }

  .wall-foot {
    display: flex; justify-content: center; align-items: center;
    padding: 26px 0 12px; min-height: 60px;
  }
  .load-more-btn { display: inline-flex; align-items: center; gap: 6px; height: 38px; padding: 0 20px; font-size: 0.84rem; }
  .load-more-status { display: inline-flex; align-items: center; gap: 8px; font-size: 0.84rem; color: var(--muted); }
  .load-more-end { font-size: 0.78rem; color: var(--muted); opacity: 0.7; }

  @media (max-width: 480px) {
    .poster-wall { grid-template-columns: repeat(auto-fill, minmax(130px, 1fr)); gap: 12px; }
  }
</style>
