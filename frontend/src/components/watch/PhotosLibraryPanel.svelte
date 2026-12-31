<script>
  import { onMount, onDestroy, tick } from 'svelte';
  import {
    Image, FolderOpen, Sparkles, Search, Shuffle, Play, Pause,
    ChevronLeft, ChevronRight, X, Info, Download, Maximize2, Minimize2,
    ArrowLeft, RefreshCw, HardDrive, Film,
  } from '@lucide/svelte';
  import { t, fmtNum } from '../../lib/i18n.svelte.js';
  import { formatBytes } from '../../lib/format.js';
  import { portal } from '../../lib/portal.js';
  import {
    photoFileUrl,
    albumCoverUrl,
    buildPhotosLibraryQuery,
    buildPhotosRandomQuery,
    shuffleCopy,
  } from '../../lib/photosHelpers.js';

  let {
    isOwner = false,
    onOpenRoots = null,
    onNotice = null,
  } = $props();

  const PAGE_LIMIT = 120;
  const SLIDE_INTERVALS = [3, 5, 8, 15, 30];

  let viewTab = $state('all'); // 'all' | 'albums' | 'gifs'
  let sortMode = $state('newest'); // 'newest' | 'oldest' | 'name' | 'random'
  let searchQuery = $state('');
  let appliedQuery = $state('');
  let selectedRootId = $state('');
  let activeAlbum = $state(null); // { key, root_id, root_label, name, album_path, count, photo_count, gif_count } | null

  let items = $state([]);
  let albums = $state([]);
  let photoRoots = $state([]);
  let total = $state(0);
  let allCount = $state(0);
  let photoCount = $state(0);
  let gifCount = $state(0);
  let truncated = $state(false);
  let hasMore = $state(false);
  let offset = $state(0);
  let seed = $state(0);
  let canDownload = $state(false);

  let loading = $state(true);
  let loadingMore = $state(false);
  let shuffleBusy = $state(false);
  let loadError = $state('');
  let loadMoreError = $state('');

  // Lightbox & Slideshow state
  let lightboxOpen = $state(false);
  let deck = $state([]);
  let deckIndex = $state(0);
  let playing = $state(false);
  let intervalSec = $state(5);
  let kenBurns = $state(true);
  let showInfo = $state(false);
  let isFullscreen = $state(false);
  let shuffledMode = $state(false);
  let deckContext = $state({ rootId: '', album: '', kind: 'all' });
  let lightboxEl = $state(null);

  let slideTimer = null;
  let searchDebounce = null;
  let reqSeq = 0;
  let destroyed = false;
  let touchStartX = 0;
  let touchStartY = 0;

  const activeKind = $derived(viewTab === 'gifs' ? 'gif' : 'all');
  const totalAllCount = $derived(Math.max(allCount, photoCount + gifCount));
  const currentItem = $derived(deck[deckIndex] || null);
  const effectiveKenBurns = $derived(kenBurns && currentItem?.kind !== 'gif');

  const visibleAlbums = $derived.by(() => {
    const q = searchQuery.trim().toLowerCase();
    if (!q) return albums;
    return albums.filter((a) =>
      String(a.name || '').toLowerCase().includes(q) ||
      String(a.album_path || '').toLowerCase().includes(q) ||
      String(a.root_label || '').toLowerCase().includes(q)
    );
  });

  function freshSeed() {
    return Math.floor(Math.random() * 2147483646) + 1;
  }

  function formatModTime(item) {
    if (!item) return '';
    const raw = item.mod_time || (item.mod_unix ? item.mod_unix * 1000 : '');
    if (!raw) return '';
    const dt = new Date(raw);
    if (Number.isNaN(dt.getTime())) return String(item.mod_time || '');
    try {
      return new Intl.DateTimeFormat(undefined, {
        year: 'numeric',
        month: 'short',
        day: 'numeric',
        hour: 'numeric',
        minute: '2-digit',
      }).format(dt);
    } catch {
      return dt.toLocaleDateString();
    }
  }

  async function loadLibrary({ append = false, nextSeed = seed } = {}) {
    if (destroyed) return;
    const seq = ++reqSeq;
    const nextOffset = append ? offset + PAGE_LIMIT : 0;
    if (append) {
      loadingMore = true;
      loadMoreError = '';
    } else {
      loading = items.length === 0;
      loadError = '';
      loadMoreError = '';
    }

    const qs = buildPhotosLibraryQuery({
      rootId: activeAlbum?.root_id || selectedRootId,
      album: activeAlbum ? (activeAlbum.album_path || '.') : '',
      kind: activeKind,
      q: appliedQuery,
      sort: sortMode,
      seed: sortMode === 'random' ? (nextSeed || freshSeed()) : '',
      offset: nextOffset,
      limit: PAGE_LIMIT,
    });

    try {
      const res = await fetch(`/api/v1/photos/library?${qs}`);
      if (destroyed || seq !== reqSeq) return;
      if (!res.ok) {
        const d = await res.json().catch(() => ({}));
        if (seq !== reqSeq) return;
        if (append) {
          loadMoreError = d.detail || t('Could not load more photos.');
        } else {
          loadError = d.detail || t('Could not load photos library.');
        }
        return;
      }
      const d = await res.json();
      if (destroyed || seq !== reqSeq) return;
      const incoming = Array.isArray(d?.items) ? d.items : [];
      items = append ? [...items, ...incoming] : incoming;
      if (!append || Array.isArray(d?.albums)) {
        albums = Array.isArray(d?.albums) ? d.albums : albums;
      }
      if (Array.isArray(d?.photo_roots)) {
        photoRoots = d.photo_roots;
      }
      total = Number(d?.total) || 0;
      allCount = d?.all_count !== undefined && d?.all_count !== null ? (Number(d.all_count) || 0) : total;
      photoCount = Number(d?.photo_count) || 0;
      gifCount = Number(d?.gif_count) || 0;
      truncated = Boolean(d?.truncated);
      hasMore = Boolean(d?.has_more);
      offset = Number(d?.offset) || nextOffset;
      if (d?.seed !== undefined && d?.seed !== null) {
        seed = Number(d.seed) || 0;
      }
      if (d?.can_download !== undefined) {
        canDownload = Boolean(d.can_download);
      }
    } catch {
      if (!destroyed && seq === reqSeq) {
        if (append) {
          loadMoreError = t('Could not load more photos.');
        } else {
          loadError = t('Network error loading photos library.');
        }
      }
    } finally {
      if (!destroyed && seq === reqSeq) {
        loading = false;
        loadingMore = false;
      }
    }
  }

  function selectViewTab(next) {
    if (viewTab === next && !activeAlbum) return;
    const prevKind = activeKind;
    viewTab = next;
    if (next === 'albums') {
      activeAlbum = null;
      if (prevKind !== 'all') void loadLibrary();
      return;
    }
    if (prevKind !== (next === 'gifs' ? 'gif' : 'all')) {
      void loadLibrary();
    }
  }

  function openAlbum(album) {
    activeAlbum = album;
    viewTab = 'all';
    items = [];
    void loadLibrary();
  }

  function closeAlbum() {
    activeAlbum = null;
    void loadLibrary();
  }

  function handleSortChange(nextSort) {
    sortMode = nextSort;
    if (nextSort === 'random') {
      seed = freshSeed();
    }
    void loadLibrary({ nextSeed: seed });
  }

  function handleReshuffleGrid() {
    sortMode = 'random';
    seed = freshSeed();
    void loadLibrary({ nextSeed: seed });
    onNotice?.(t('Photos shuffled.'));
  }

  function handleRootChange(nextRoot) {
    selectedRootId = nextRoot;
    activeAlbum = null;
    void loadLibrary();
  }

  function handleSearchInput(val) {
    searchQuery = val;
    if (searchDebounce) clearTimeout(searchDebounce);
    searchDebounce = setTimeout(() => {
      appliedQuery = searchQuery.trim();
      void loadLibrary();
    }, 280);
  }

  function clearFilters() {
    searchQuery = '';
    appliedQuery = '';
    selectedRootId = '';
    activeAlbum = null;
    viewTab = 'all';
    sortMode = 'newest';
    void loadLibrary();
  }

  function openLightboxAt(index) {
    if (!items.length) return;
    deck = [...items];
    deckIndex = Math.max(0, Math.min(items.length - 1, index));
    playing = false;
    shuffledMode = sortMode === 'random';
    deckContext = {
      rootId: activeAlbum?.root_id || selectedRootId,
      album: activeAlbum ? (activeAlbum.album_path || '.') : '',
      kind: activeKind,
    };
    lightboxOpen = true;
    void tick().then(() => lightboxEl?.focus?.());
  }

  async function startShuffleSlideshow(override = null) {
    if (shuffleBusy) return;
    shuffleBusy = true;
    const ctx = {
      rootId: override?.rootId ?? (activeAlbum?.root_id || selectedRootId),
      album: override?.album ?? (activeAlbum ? (activeAlbum.album_path || '.') : ''),
      kind: override?.kind ?? activeKind,
    };
    const qs = buildPhotosRandomQuery({
      rootId: ctx.rootId,
      album: ctx.album,
      kind: ctx.kind,
      count: 60,
      seed: freshSeed(),
    });
    try {
      const res = await fetch(`/api/v1/photos/random?${qs}`);
      if (!res.ok) {
        const d = await res.json().catch(() => ({}));
        onNotice?.(d.detail || t('Could not start shuffle slideshow.'));
        return;
      }
      const d = await res.json();
      const list = Array.isArray(d?.items) ? d.items : [];
      if (list.length === 0) {
        onNotice?.(t('No photos or GIFs found to shuffle.'));
        return;
      }
      deck = list;
      deckIndex = 0;
      deckContext = ctx;
      shuffledMode = true;
      playing = true;
      lightboxOpen = true;
      void tick().then(() => lightboxEl?.focus?.());
    } catch {
      onNotice?.(t('Network error starting shuffle slideshow.'));
    } finally {
      shuffleBusy = false;
    }
  }

  async function reshuffleLightbox() {
    if (!lightboxOpen || shuffleBusy) return;
    shuffleBusy = true;
    const qs = buildPhotosRandomQuery({
      rootId: deckContext.rootId,
      album: deckContext.album,
      kind: deckContext.kind,
      count: 60,
      seed: freshSeed(),
    });
    try {
      const res = await fetch(`/api/v1/photos/random?${qs}`);
      if (res.ok) {
        const d = await res.json();
        const list = Array.isArray(d?.items) ? d.items : [];
        if (list.length > 0) {
          deck = list;
          deckIndex = 0;
          shuffledMode = true;
          restartSlideTimer();
          return;
        }
      }
    } catch {}
    finally {
      shuffleBusy = false;
    }
    if (deck.length > 1) {
      deck = shuffleCopy(deck);
      deckIndex = 0;
      shuffledMode = true;
      restartSlideTimer();
    }
  }

  function closeLightbox() {
    playing = false;
    clearSlideTimer();
    if (typeof document !== 'undefined' && document.fullscreenElement) {
      document.exitFullscreen().catch(() => {});
    }
    lightboxOpen = false;
  }

  function stepSlide(delta) {
    if (!deck.length) return;
    deckIndex = (deckIndex + delta + deck.length) % deck.length;
    restartSlideTimer();
  }

  function togglePlay() {
    if (!deck.length) return;
    playing = !playing;
  }

  async function toggleFullscreen() {
    if (typeof document === 'undefined' || !lightboxEl) return;
    try {
      if (document.fullscreenElement) {
        await document.exitFullscreen();
      } else if (typeof lightboxEl.requestFullscreen === 'function') {
        await lightboxEl.requestFullscreen();
      }
    } catch {}
  }

  function clearSlideTimer() {
    if (slideTimer) {
      clearInterval(slideTimer);
      slideTimer = null;
    }
  }

  function restartSlideTimer() {
    clearSlideTimer();
    if (!lightboxOpen || !playing || deck.length < 2) return;
    const ms = Math.max(1000, (Number(intervalSec) || 5) * 1000);
    slideTimer = setInterval(() => {
      if (deck.length > 0) {
        deckIndex = (deckIndex + 1) % deck.length;
      }
    }, ms);
  }

  $effect(() => {
    void lightboxOpen;
    void playing;
    void intervalSec;
    void deck.length;
    restartSlideTimer();
    return () => clearSlideTimer();
  });

  function autoLoadMorePhotos(el) {
    if (typeof IntersectionObserver === 'undefined') return;
    const obs = new IntersectionObserver((entries) => {
      if (!entries.some((e) => e.isIntersecting)) return;
      if (hasMore && !loading && !loadingMore && !loadMoreError) {
        void loadLibrary({ append: true });
      }
    }, { rootMargin: '420px 0px' });
    obs.observe(el);
    return {
      destroy() { obs.disconnect(); },
    };
  }

  function handleKeydown(e) {
    if (!lightboxOpen) return;
    const tag = e.target?.tagName;
    const inField = tag === 'INPUT' || tag === 'SELECT' || tag === 'TEXTAREA';
    if (e.key === 'Escape') {
      e.preventDefault();
      e.stopPropagation();
      if (showInfo) {
        showInfo = false;
        return;
      }
      closeLightbox();
      return;
    }
    if (inField || e.metaKey || e.ctrlKey || e.altKey) return;
    if (e.key === 'ArrowLeft') {
      e.preventDefault();
      stepSlide(-1);
    } else if (e.key === 'ArrowRight') {
      e.preventDefault();
      stepSlide(1);
    } else if (e.key === ' ' || e.code === 'Space') {
      e.preventDefault();
      togglePlay();
    } else if (e.key === 's' || e.key === 'S') {
      e.preventDefault();
      void reshuffleLightbox();
    } else if (e.key === 'f' || e.key === 'F') {
      e.preventDefault();
      void toggleFullscreen();
    } else if (e.key === 'i' || e.key === 'I') {
      e.preventDefault();
      showInfo = !showInfo;
    }
  }

  function handleTouchStart(e) {
    const touch = e.changedTouches?.[0];
    if (!touch) return;
    touchStartX = touch.clientX;
    touchStartY = touch.clientY;
  }

  function handleTouchEnd(e) {
    const touch = e.changedTouches?.[0];
    if (!touch) return;
    const dx = touch.clientX - touchStartX;
    const dy = touch.clientY - touchStartY;
    if (Math.abs(dx) >= 45 && Math.abs(dx) > Math.abs(dy) * 1.2) {
      stepSlide(dx < 0 ? 1 : -1);
    }
  }

  function handleFullscreenChange() {
    if (typeof document === 'undefined') return;
    isFullscreen = Boolean(document.fullscreenElement);
  }

  onMount(() => {
    void loadLibrary();
    if (typeof document !== 'undefined') {
      document.addEventListener('fullscreenchange', handleFullscreenChange);
    }
  });

  onDestroy(() => {
    destroyed = true;
    clearSlideTimer();
    if (searchDebounce) clearTimeout(searchDebounce);
    if (typeof document !== 'undefined') {
      document.removeEventListener('fullscreenchange', handleFullscreenChange);
    }
  });
</script>

<svelte:window onkeydown={handleKeydown} />

<section class="ph-wrap" aria-label={t('Photos & GIFs')}>
  <header class="v-card ph-bar">
    <div class="ph-bar-top">
      <div class="v-seg ph-tabs" role="tablist" aria-label={t('Photo library views')}>
        <button
          type="button"
          role="tab"
          aria-selected={viewTab === 'all'}
          class:active={viewTab === 'all'}
          onclick={() => selectViewTab('all')}
        >
          <Image size={14} />
          <span>{t('All')}</span>
          <span class="ph-cnt tnum">{fmtNum(totalAllCount)}</span>
        </button>
        <button
          type="button"
          role="tab"
          aria-selected={viewTab === 'albums'}
          class:active={viewTab === 'albums'}
          onclick={() => selectViewTab('albums')}
        >
          <FolderOpen size={14} />
          <span>{t('Albums')}</span>
          <span class="ph-cnt tnum">{fmtNum(albums.length)}</span>
        </button>
        <button
          type="button"
          role="tab"
          aria-selected={viewTab === 'gifs'}
          class:active={viewTab === 'gifs'}
          onclick={() => selectViewTab('gifs')}
        >
          <Film size={14} />
          <span>{t('GIFs')}</span>
          <span class="ph-cnt tnum">{fmtNum(gifCount)}</span>
        </button>
      </div>

      <div class="ph-cta">
        {#if sortMode === 'random' && viewTab !== 'albums'}
          <button
            type="button"
            class="v-btn-ghost ph-sm"
            disabled={loading}
            onclick={handleReshuffleGrid}
          >
            <RefreshCw size={14} />
            <span>{t('Re-Shuffle')}</span>
          </button>
        {/if}

        <button
          type="button"
          class="v-btn ph-shuffle-cta"
          disabled={shuffleBusy || totalAllCount === 0}
          onclick={() => startShuffleSlideshow()}
        >
          <Shuffle size={15} />
          <span>{shuffleBusy ? t('Shuffling…') : t('Shuffle Slideshow')}</span>
        </button>
      </div>
    </div>

    <div class="ph-bar-controls">
      <div class="ph-search">
        <Search size={14} class="ph-search-ic" />
        <input
          id="photos-search"
          name="photos_search"
          type="search"
          class="v-input"
          autocomplete="off"
          placeholder={t('Filter photos, GIFs, or albums…')}
          aria-label={t('Filter photos, GIFs, or albums')}
          value={searchQuery}
          oninput={(e) => handleSearchInput(e.currentTarget.value)}
        />
      </div>

      {#if photoRoots.length > 1}
        <select
          id="photos-root-filter"
          name="photos_root_filter"
          class="v-input ph-select"
          aria-label={t('Library folder')}
          value={selectedRootId}
          onchange={(e) => handleRootChange(e.currentTarget.value)}
        >
          <option value="">{t('All Folders')}</option>
          {#each photoRoots as r (r.id)}
            <option value={r.id}>{r.label}</option>
          {/each}
        </select>
      {/if}

      {#if viewTab !== 'albums'}
        <select
          id="photos-sort"
          name="photos_sort"
          class="v-input ph-select"
          aria-label={t('Sort order')}
          value={sortMode}
          onchange={(e) => handleSortChange(e.currentTarget.value)}
        >
          <option value="newest">{t('Newest')}</option>
          <option value="oldest">{t('Oldest')}</option>
          <option value="name">{t('Name (A–Z)')}</option>
          <option value="random">{t('Random')}</option>
        </select>
      {/if}
    </div>
  </header>

  {#if activeAlbum && viewTab !== 'albums'}
    <div class="v-card ph-crumb">
      <div class="ph-crumb-left">
        <button type="button" class="v-btn-ghost ph-sm" onclick={closeAlbum}>
          <ArrowLeft size={14} /> {t('All Photos')}
        </button>
        <div class="ph-crumb-meta">
          <strong data-no-i18n>{activeAlbum.name}</strong>
          <span class="ph-crumb-sub tnum">
            {fmtNum(total)} {t('items')}
            {#if activeAlbum.root_label} · {activeAlbum.root_label}{/if}
          </span>
        </div>
      </div>
      <button
        type="button"
        class="v-btn-ghost ph-sm"
        disabled={shuffleBusy || total === 0}
        onclick={() => startShuffleSlideshow({ album: activeAlbum.album_path || '.', rootId: activeAlbum.root_id })}
      >
        <Shuffle size={14} /> {t('Shuffle Album')}
      </button>
    </div>
  {/if}

  {#if truncated && !loading && !loadError}
    <p class="ph-trunc-note" role="status">
      {t('Showing the first batch of items in this large library. Use search or albums to narrow results.')}
    </p>
  {/if}

  {#if loading && items.length === 0 && (viewTab !== 'albums' || albums.length === 0)}
    <div class="v-card ph-empty">
      <RefreshCw size={22} class="ph-spin" />
      <p>{t('Loading your photos and GIFs…')}</p>
    </div>
  {:else if loadError && items.length === 0}
    <div class="v-card ph-empty">
      <p class="ph-err" role="alert">{loadError}</p>
      <button type="button" class="v-btn ph-sm" onclick={() => loadLibrary()}>
        {t('Retry')}
      </button>
    </div>
  {:else if viewTab === 'all' && totalAllCount === 0 && !appliedQuery && !activeAlbum && !selectedRootId}
    <div class="v-card ph-empty">
      <span class="ph-empty-ic"><Image size={30} /></span>
      <h3>{t('No Photos or GIFs Yet')}</h3>
      <p>
        {#if isOwner}
          {t('Add a dedicated Photos & GIFs folder in Root Folders, or drop photos and GIFs into a Photos/ or GIFs/ folder inside your main library.')}
        {:else}
          {t('No photos or GIFs have been added to this server yet.')}
        {/if}
      </p>
      {#if isOwner && onOpenRoots}
        <button type="button" class="v-btn ph-sm" onclick={() => onOpenRoots?.()}>
          <HardDrive size={14} /> {t('Open Root Folders')}
        </button>
      {/if}
    </div>
  {:else if viewTab === 'albums'}
    {#if visibleAlbums.length === 0}
      <div class="v-card ph-empty">
        <FolderOpen size={26} />
        <strong>{t('No matching albums')}</strong>
        <p>{t('Try a different search term or switch back to All.')}</p>
        {#if searchQuery.trim()}
          <button type="button" class="v-btn-ghost ph-sm" onclick={clearFilters}>{t('Clear filters')}</button>
        {/if}
      </div>
    {:else}
      <div class="ph-album-grid">
        {#each visibleAlbums as album (album.key || `${album.root_id}:${album.album_path}`)}
          {@const coverSrc = albumCoverUrl(album)}
          <article class="ph-album-card">
            <button
              type="button"
              class="ph-album-open"
              onclick={() => openAlbum(album)}
            >
              <div class="ph-album-cover">
                {#if coverSrc}
                  <img src={coverSrc} alt={album.name} loading="lazy" decoding="async" />
                {:else}
                  <div class="ph-album-ph"><FolderOpen size={26} /></div>
                {/if}
              </div>
              <div class="ph-album-meta">
                <strong title={album.name} data-no-i18n>{album.name}</strong>
                <div class="ph-album-counts tnum">
                  {#if album.photo_count > 0}
                    <span>{fmtNum(album.photo_count)} {t('photos')}</span>
                  {/if}
                  {#if album.gif_count > 0}
                    <span>{album.photo_count > 0 ? '· ' : ''}{fmtNum(album.gif_count)} {t('GIFs')}</span>
                  {/if}
                  {#if !album.photo_count && !album.gif_count}
                    <span>{fmtNum(album.count)} {t('items')}</span>
                  {/if}
                </div>
                {#if photoRoots.length > 1 && album.root_label}
                  <span class="ph-album-root" data-no-i18n>{album.root_label}</span>
                {/if}
              </div>
            </button>
            <button
              type="button"
              class="ph-album-shuffle"
              aria-label={`${t('Shuffle')} ${album.name}`}
              title={t('Shuffle Album')}
              disabled={shuffleBusy}
              onclick={() => startShuffleSlideshow({ album: album.album_path || '.', rootId: album.root_id, kind: 'all' })}
            >
              <Shuffle size={14} />
            </button>
          </article>
        {/each}
      </div>
    {/if}
  {:else if items.length === 0}
    <div class="v-card ph-empty">
      <Image size={26} />
      <strong>{viewTab === 'gifs' ? t('No GIFs found') : t('No matching photos or GIFs')}</strong>
      <p>{t('Try adjusting your search or filter settings.')}</p>
      <button type="button" class="v-btn-ghost ph-sm" onclick={clearFilters}>
        {t('Clear filters')}
      </button>
    </div>
  {:else}
    <div class="ph-grid">
      {#each items as item, idx (item.id || `${item.root_id}:${item.rel_path}`)}
        <button
          type="button"
          class="ph-tile"
          onclick={() => openLightboxAt(idx)}
          title={item.name}
        >
          <img
            src={photoFileUrl(item)}
            alt={item.name}
            loading="lazy"
            decoding="async"
          />
          {#if item.kind === 'gif'}
            <span class="ph-gif-pill">{t('GIF')}</span>
          {/if}
          <span class="ph-tile-cap" data-no-i18n>{item.name}</span>
        </button>
      {/each}
    </div>

    {#if hasMore}
      <div class="ph-more" use:autoLoadMorePhotos>
        {#if loadMoreError}
          <div class="ph-more-err" role="alert">
            <span class="ph-err">{loadMoreError}</span>
            <button
              type="button"
              class="v-btn-ghost ph-sm"
              disabled={loadingMore}
              onclick={() => loadLibrary({ append: true })}
            >
              <RefreshCw size={14} /> {t('Retry')}
            </button>
          </div>
        {:else}
          <button
            type="button"
            class="v-btn-ghost ph-more-btn"
            disabled={loadingMore}
            onclick={() => loadLibrary({ append: true })}
          >
            {#if loadingMore}
              <RefreshCw size={14} class="ph-spin" /> {t('Loading…')}
            {:else}
              {t('Load more')} ({fmtNum(items.length)} / {fmtNum(total)})
            {/if}
          </button>
        {/if}
      </div>
    {/if}
  {/if}
</section>

{#if lightboxOpen && currentItem}
  <div
    class="ph-lb"
    use:portal
    role="dialog"
    aria-modal="true"
    aria-label={t('Photo slideshow')}
    tabindex="-1"
    bind:this={lightboxEl}
    ontouchstart={handleTouchStart}
    ontouchend={handleTouchEnd}
  >
    <header class="ph-lb-head">
      <div class="ph-lb-title">
        <strong data-no-i18n>{currentItem.name}</strong>
        <div class="ph-lb-sub">
          {#if currentItem.album}
            <span data-no-i18n>{currentItem.album}</span>
            <span>·</span>
          {/if}
          <span class="tnum">{fmtNum(deckIndex + 1)} / {fmtNum(deck.length)}</span>
          {#if currentItem.kind === 'gif'}
            <span class="ph-lb-gif">{t('GIF')}</span>
          {/if}
        </div>
      </div>

      <button
        type="button"
        class="ph-lb-icon"
        aria-label={t('Close')}
        title={`${t('Close')} (Esc)`}
        onclick={closeLightbox}
      >
        <X size={18} />
      </button>
    </header>

    <div class="ph-lb-stage">
      {#if deck.length > 1}
        <button
          type="button"
          class="ph-lb-nav prev"
          aria-label={t('Previous')}
          onclick={() => stepSlide(-1)}
        >
          <ChevronLeft size={26} />
        </button>
      {/if}

      <div class="ph-lb-media">
        {#key currentItem.id || `${currentItem.root_id}:${currentItem.rel_path}:${deckIndex}`}
          <img
            src={photoFileUrl(currentItem)}
            alt={currentItem.name}
            class="ph-lb-img"
            class:ken-burns={effectiveKenBurns}
          />
        {/key}
      </div>

      {#if deck.length > 1}
        <button
          type="button"
          class="ph-lb-nav next"
          aria-label={t('Next')}
          onclick={() => stepSlide(1)}
        >
          <ChevronRight size={26} />
        </button>
      {/if}

      {#if showInfo}
        <aside class="ph-lb-info" aria-label={t('File details')}>
          <div class="ph-lb-info-head">
            <strong>{t('Details')}</strong>
            <button type="button" class="ph-lb-info-close" aria-label={t('Close details')} onclick={() => { showInfo = false; }}>
              <X size={14} />
            </button>
          </div>
          <dl class="ph-lb-dl">
            <dt>{t('File')}</dt>
            <dd data-no-i18n>{currentItem.name}</dd>
            {#if currentItem.album}
              <dt>{t('Album')}</dt>
              <dd data-no-i18n>{currentItem.album}</dd>
            {/if}
            {#if currentItem.root_label}
              <dt>{t('Folder')}</dt>
              <dd data-no-i18n>{currentItem.root_label}</dd>
            {/if}
            {#if currentItem.width > 0 && currentItem.height > 0}
              <dt>{t('Resolution')}</dt>
              <dd class="tnum">{currentItem.width} × {currentItem.height}</dd>
            {/if}
            {#if currentItem.size_bytes > 0}
              <dt>{t('Size')}</dt>
              <dd class="tnum">{formatBytes(currentItem.size_bytes, { minUnit: 'KB' })}</dd>
            {/if}
            {#if formatModTime(currentItem)}
              <dt>{t('Modified')}</dt>
              <dd class="tnum">{formatModTime(currentItem)}</dd>
            {/if}
          </dl>
          {#if isOwner || canDownload}
            <a
              class="v-btn ph-lb-dl-btn"
              href={photoFileUrl(currentItem, { download: true })}
              download={currentItem.name || ''}
            >
              <Download size={14} /> {t('Download')}
            </a>
          {/if}
        </aside>
      {/if}
    </div>

    <footer class="ph-lb-bar">
      <div class="ph-lb-controls">
        <button
          type="button"
          class="ph-lb-btn"
          class:active={playing}
          aria-pressed={playing}
          onclick={togglePlay}
          title={`${playing ? t('Pause') : t('Play')} (Space)`}
        >
          {#if playing}<Pause size={15} /><span>{t('Pause')}</span>{:else}<Play size={15} /><span>{t('Play')}</span>{/if}
        </button>

        <label class="ph-lb-int-wrap" for="photos-lb-interval">
          <span class="sr-only">{t('Slideshow interval')}</span>
          <select
            id="photos-lb-interval"
            name="photos_lb_interval"
            class="ph-lb-select"
            bind:value={intervalSec}
          >
            {#each SLIDE_INTERVALS as sec (sec)}
              <option value={sec}>{sec}s</option>
            {/each}
          </select>
        </label>

        <button
          type="button"
          class="ph-lb-btn"
          class:active={shuffledMode}
          aria-pressed={shuffledMode}
          disabled={shuffleBusy}
          onclick={reshuffleLightbox}
          title={`${t('Re-Shuffle')} (S)`}
        >
          <Shuffle size={15} />
          <span>{t('Re-Shuffle')}</span>
        </button>

        <button
          type="button"
          class="ph-lb-btn"
          class:active={effectiveKenBurns}
          aria-pressed={effectiveKenBurns}
          disabled={currentItem.kind === 'gif'}
          onclick={() => { kenBurns = !kenBurns; }}
          title={currentItem.kind === 'gif' ? t('Ken Burns zoom is disabled on GIFs') : t('Ken Burns gentle zoom')}
        >
          <Sparkles size={15} />
          <span class="ph-hide-sm">{t('Ken Burns')}</span>
        </button>

        <button
          type="button"
          class="ph-lb-btn"
          class:active={showInfo}
          aria-pressed={showInfo}
          onclick={() => { showInfo = !showInfo; }}
          title={`${t('Info')} (I)`}
        >
          <Info size={15} />
          <span class="ph-hide-sm">{t('Info')}</span>
        </button>

        <button
          type="button"
          class="ph-lb-btn"
          aria-label={isFullscreen ? t('Exit fullscreen') : t('Fullscreen')}
          title={`${isFullscreen ? t('Exit fullscreen') : t('Fullscreen')} (F)`}
          onclick={toggleFullscreen}
        >
          {#if isFullscreen}<Minimize2 size={15} />{:else}<Maximize2 size={15} />{/if}
        </button>
      </div>
    </footer>
  </div>
{/if}

<style>
  .ph-wrap { display: flex; flex-direction: column; gap: 16px; width: 100%; min-width: 0; }

  .ph-bar { display: flex; flex-direction: column; gap: 12px; }
  .ph-bar-top {
    display: flex; justify-content: space-between; align-items: center; gap: 12px; flex-wrap: wrap;
  }
  .ph-tabs { display: inline-flex; flex-wrap: wrap; }
  .ph-tabs button { display: inline-flex; align-items: center; gap: 6px; }
  .ph-cnt {
    font-size: 0.7rem; padding: 1px 6px; border-radius: 999px;
    background: rgba(148, 163, 184, 0.16); color: var(--muted);
  }
  .ph-tabs button.active .ph-cnt { background: rgba(99, 102, 241, 0.3); color: #e0e7ff; }

  .ph-cta { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
  .ph-shuffle-cta {
    height: 36px; padding: 0 14px; display: inline-flex; align-items: center; gap: 7px;
    font-weight: 700; font-size: 0.83rem;
  }
  .ph-sm { height: 34px; padding: 0 12px; font-size: 0.8rem; display: inline-flex; align-items: center; gap: 6px; }

  .ph-bar-controls { display: flex; align-items: center; gap: 10px; flex-wrap: wrap; }
  .ph-search { position: relative; flex: 1 1 240px; min-width: 180px; }
  .ph-search input { width: 100%; padding-left: 32px; height: 36px; font-size: 0.84rem; }
  :global(.ph-search-ic) {
    position: absolute; left: 10px; top: 50%; transform: translateY(-50%);
    color: var(--dim); pointer-events: none;
  }
  .ph-select { height: 36px; width: auto; min-width: 140px; font-size: 0.82rem; }

  .ph-crumb {
    display: flex; justify-content: space-between; align-items: center; gap: 12px; flex-wrap: wrap;
    padding: 10px 14px;
  }
  .ph-crumb-left { display: flex; align-items: center; gap: 12px; min-width: 0; flex-wrap: wrap; }
  .ph-crumb-meta { display: flex; flex-direction: column; min-width: 0; }
  .ph-crumb-meta strong { font-size: 0.94rem; color: #f8fafc; }
  .ph-crumb-sub { font-size: 0.76rem; color: var(--muted); }

  .ph-empty {
    padding: 44px 20px; text-align: center; display: flex; flex-direction: column;
    align-items: center; gap: 10px; color: var(--muted);
  }
  .ph-empty-ic {
    width: 56px; height: 56px; border-radius: 16px; display: grid; place-items: center;
    background: rgba(99, 102, 241, 0.14); border: 1px solid rgba(129, 140, 248, 0.35); color: #a5b4fc;
  }
  .ph-empty h3, .ph-empty strong { margin: 0; color: #f8fafc; font-size: 1.02rem; }
  .ph-empty p { margin: 0; max-width: 54ch; font-size: 0.84rem; line-height: 1.5; }
  .ph-trunc-note { margin: 0; font-size: 0.78rem; color: var(--muted); padding: 0 4px; }
  .ph-err { color: #fca5a5; font-weight: 600; }

  :global(.ph-spin) { animation: phSpin 0.85s linear infinite; }
  @keyframes phSpin { to { transform: rotate(360deg); } }

  .ph-album-grid {
    display: grid; grid-template-columns: repeat(auto-fill, minmax(220px, 1fr)); gap: 14px;
  }
  .ph-album-card {
    position: relative; border-radius: 14px; overflow: hidden;
    background: rgba(15, 23, 42, 0.72); border: 1px solid rgba(148, 163, 184, 0.16);
    transition: transform 0.16s ease, border-color 0.16s ease, box-shadow 0.16s ease;
  }
  .ph-album-card:hover {
    transform: translateY(-2px); border-color: rgba(129, 140, 248, 0.55);
    box-shadow: 0 12px 26px rgba(0, 0, 0, 0.36);
  }
  .ph-album-open {
    display: flex; flex-direction: column; width: 100%; padding: 0; border: none;
    background: transparent; color: inherit; text-align: left; cursor: pointer;
  }
  .ph-album-cover {
    width: 100%; aspect-ratio: 16 / 10; background: #0f172a; overflow: hidden;
  }
  .ph-album-cover img {
    width: 100%; height: 100%; object-fit: cover; display: block;
    transition: transform 0.25s ease;
  }
  .ph-album-card:hover .ph-album-cover img { transform: scale(1.04); }
  .ph-album-ph {
    width: 100%; height: 100%; display: grid; place-items: center; color: var(--dim);
  }
  .ph-album-meta { padding: 11px 12px 12px; display: flex; flex-direction: column; gap: 3px; min-width: 0; }
  .ph-album-meta strong {
    font-size: 0.9rem; color: #f8fafc; overflow: hidden; text-overflow: ellipsis; white-space: nowrap;
  }
  .ph-album-counts { font-size: 0.75rem; color: var(--muted); display: flex; gap: 4px; flex-wrap: wrap; }
  .ph-album-root { font-size: 0.69rem; color: var(--dim); }
  .ph-album-shuffle {
    position: absolute; top: 9px; right: 9px; width: 32px; height: 32px; border-radius: 999px;
    border: 1px solid rgba(255, 255, 255, 0.2); background: rgba(7, 11, 22, 0.78);
    color: #f8fafc; display: grid; place-items: center; cursor: pointer;
    opacity: 0.88; transition: all 0.15s ease;
  }
  .ph-album-shuffle:hover, .ph-album-shuffle:focus-visible {
    opacity: 1; background: #4f46e5; border-color: #818cf8; transform: scale(1.06);
  }

  .ph-grid {
    display: grid; grid-template-columns: repeat(auto-fill, minmax(180px, 1fr)); gap: 12px;
  }
  .ph-tile {
    position: relative; aspect-ratio: 1 / 1; padding: 0; border-radius: 12px; overflow: hidden;
    border: 1px solid rgba(148, 163, 184, 0.16); background: #0b1120; cursor: pointer;
    transition: transform 0.15s ease, border-color 0.15s ease, box-shadow 0.15s ease;
  }
  .ph-tile:hover, .ph-tile:focus-visible {
    transform: translateY(-2px); border-color: rgba(129, 140, 248, 0.65);
    box-shadow: 0 10px 24px rgba(0, 0, 0, 0.4);
  }
  .ph-tile img {
    width: 100%; height: 100%; object-fit: cover; display: block;
  }
  .ph-gif-pill {
    position: absolute; top: 8px; left: 8px; padding: 2px 7px; border-radius: 999px;
    background: rgba(15, 23, 42, 0.82); border: 1px solid rgba(56, 189, 248, 0.55);
    color: #7dd3fc; font-size: 0.64rem; font-weight: 800; letter-spacing: 0.06em;
  }
  .ph-tile-cap {
    position: absolute; inset: auto 0 0 0; padding: 18px 8px 7px;
    background: linear-gradient(180deg, transparent, rgba(5, 8, 16, 0.86));
    color: #e2e8f0; font-size: 0.72rem; text-align: left;
    overflow: hidden; text-overflow: ellipsis; white-space: nowrap;
    opacity: 0; transition: opacity 0.15s ease;
  }
  .ph-tile:hover .ph-tile-cap, .ph-tile:focus-visible .ph-tile-cap { opacity: 1; }

  .ph-more { display: flex; justify-content: center; padding: 6px 0; }
  .ph-more-err { display: flex; align-items: center; justify-content: center; gap: 10px; flex-wrap: wrap; font-size: 0.84rem; }
  .ph-more-btn { height: 38px; padding: 0 18px; display: inline-flex; align-items: center; gap: 7px; }

  /* Full-Screen Lightbox */
  .ph-lb {
    position: fixed; inset: 0; z-index: 260;
    background: rgba(4, 7, 15, 0.96); backdrop-filter: blur(10px); -webkit-backdrop-filter: blur(10px);
    display: flex; flex-direction: column; color: #f8fafc; outline: none;
  }
  .ph-lb-head {
    display: flex; justify-content: space-between; align-items: center; gap: 12px;
    padding: 12px 18px; background: linear-gradient(180deg, rgba(4, 7, 15, 0.9), transparent);
    z-index: 3;
  }
  .ph-lb-title { min-width: 0; display: flex; flex-direction: column; gap: 2px; }
  .ph-lb-title strong {
    font-size: 0.95rem; overflow: hidden; text-overflow: ellipsis; white-space: nowrap;
  }
  .ph-lb-sub { display: flex; align-items: center; gap: 7px; font-size: 0.77rem; color: #94a3b8; }
  .ph-lb-gif {
    padding: 1px 6px; border-radius: 999px; font-size: 0.64rem; font-weight: 800;
    background: rgba(56, 189, 248, 0.18); border: 1px solid rgba(56, 189, 248, 0.45); color: #7dd3fc;
  }
  .ph-lb-icon {
    width: 36px; height: 36px; border-radius: 10px; flex-shrink: 0;
    border: 1px solid rgba(148, 163, 184, 0.25); background: rgba(15, 23, 42, 0.75);
    color: #e2e8f0; display: grid; place-items: center; cursor: pointer;
  }
  .ph-lb-icon:hover { background: rgba(30, 41, 59, 0.92); color: #fff; }

  .ph-lb-stage {
    position: relative; flex: 1; min-height: 0;
    display: flex; align-items: center; justify-content: center; overflow: hidden;
  }
  .ph-lb-media {
    width: 100%; height: 100%; display: flex; align-items: center; justify-content: center;
    padding: 8px 64px; overflow: hidden;
  }
  .ph-lb-img {
    max-width: 100%; max-height: 100%; object-fit: contain; display: block;
    border-radius: 6px; box-shadow: 0 18px 50px rgba(0, 0, 0, 0.6);
    user-select: none; -webkit-user-drag: none;
  }
  .ph-lb-img.ken-burns { animation: phKenBurns 14s ease-in-out infinite alternate; }
  @keyframes phKenBurns {
    0% { transform: scale(1) translate3d(0, 0, 0); }
    100% { transform: scale(1.06) translate3d(-0.6%, -0.4%, 0); }
  }

  .ph-lb-nav {
    position: absolute; top: 50%; transform: translateY(-50%); z-index: 4;
    width: 46px; height: 46px; border-radius: 999px;
    border: 1px solid rgba(255, 255, 255, 0.18); background: rgba(15, 23, 42, 0.72);
    color: #f8fafc; display: grid; place-items: center; cursor: pointer;
    transition: background 0.15s ease, transform 0.15s ease;
  }
  .ph-lb-nav:hover { background: rgba(79, 70, 229, 0.85); }
  .ph-lb-nav.prev { left: 14px; }
  .ph-lb-nav.next { right: 14px; }

  .ph-lb-info {
    position: absolute; top: 12px; right: 14px; bottom: 12px; width: min(300px, 86vw); z-index: 5;
    border-radius: 14px; padding: 14px; overflow-y: auto;
    background: rgba(12, 19, 34, 0.94); border: 1px solid rgba(129, 140, 248, 0.34);
    box-shadow: 0 18px 42px rgba(0, 0, 0, 0.6);
    display: flex; flex-direction: column; gap: 12px;
  }
  .ph-lb-info-head { display: flex; justify-content: space-between; align-items: center; }
  .ph-lb-info-close {
    width: 28px; height: 28px; border-radius: 8px; border: 1px solid rgba(148, 163, 184, 0.22);
    background: transparent; color: #94a3b8; display: grid; place-items: center; cursor: pointer;
  }
  .ph-lb-dl { margin: 0; display: grid; grid-template-columns: auto 1fr; gap: 8px 12px; font-size: 0.79rem; }
  .ph-lb-dl dt { color: #94a3b8; }
  .ph-lb-dl dd { margin: 0; color: #f1f5f9; word-break: break-word; }
  .ph-lb-dl-btn {
    margin-top: auto; height: 36px; display: inline-flex; align-items: center; justify-content: center;
    gap: 6px; text-decoration: none; font-size: 0.82rem;
  }

  .ph-lb-bar {
    padding: 12px 16px 16px; display: flex; justify-content: center;
    background: linear-gradient(0deg, rgba(4, 7, 15, 0.92), transparent); z-index: 3;
  }
  .ph-lb-controls {
    display: flex; align-items: center; gap: 8px; flex-wrap: wrap; justify-content: center;
    padding: 6px 10px; border-radius: 14px;
    background: rgba(15, 23, 42, 0.84); border: 1px solid rgba(148, 163, 184, 0.22);
  }
  .ph-lb-btn {
    height: 34px; padding: 0 11px; border-radius: 9px;
    border: 1px solid rgba(148, 163, 184, 0.2); background: rgba(30, 41, 59, 0.55);
    color: #e2e8f0; font-size: 0.79rem; font-weight: 600;
    display: inline-flex; align-items: center; gap: 6px; cursor: pointer;
  }
  .ph-lb-btn:hover:not(:disabled) { border-color: rgba(129, 140, 248, 0.65); color: #fff; }
  .ph-lb-btn.active { background: rgba(99, 102, 241, 0.34); border-color: #818cf8; color: #eef2ff; }
  .ph-lb-btn:disabled { opacity: 0.45; cursor: not-allowed; }
  .ph-lb-int-wrap { display: inline-flex; align-items: center; }
  .ph-lb-select {
    height: 34px; padding: 0 8px; border-radius: 9px;
    border: 1px solid rgba(148, 163, 184, 0.25); background: rgba(15, 23, 42, 0.9);
    color: #f8fafc; font-size: 0.79rem; font-weight: 600;
  }
  .sr-only {
    position: absolute; width: 1px; height: 1px; padding: 0; margin: -1px;
    overflow: hidden; clip: rect(0, 0, 0, 0); white-space: nowrap; border: 0;
  }

  @media (max-width: 720px) {
    .ph-grid { grid-template-columns: repeat(auto-fill, minmax(136px, 1fr)); gap: 8px; }
    .ph-album-grid { grid-template-columns: repeat(auto-fill, minmax(160px, 1fr)); gap: 10px; }
    .ph-select { flex: 1 1 130px; }
    .ph-lb-media { padding: 8px 12px; }
    .ph-lb-nav { width: 38px; height: 38px; }
    .ph-lb-nav.prev { left: 8px; }
    .ph-lb-nav.next { right: 8px; }
    .ph-hide-sm { display: none; }
    .ph-tile-cap { opacity: 1; }
  }
</style>
