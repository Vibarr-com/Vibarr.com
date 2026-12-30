<script>
  import { ChevronLeft, ChevronRight, Star, Plus, Inbox, Flame, TrendingUp, Wrench, Check, SlidersHorizontal, Shuffle, Ban, Play } from '@lucide/svelte';
  import { t, fmtNum } from '../lib/i18n.svelte.js';
  import { scrollMotion } from '../lib/a11y.js';
  import { router } from '../lib/stores/router.svelte.js';
  import { session } from '../lib/stores/workspace.svelte.js';

  let {
    title = 'Smart Hunt',
    icon = 'flame',
    items = [],
    loading = false,
    canAdd = true,
    requestedKeys = {},
    hideRequested = false,
    setupAction = null,
    subtitle = '',
    shuffling = false,
    onShuffle = null,
    onConfigure = null,
    onSetup,
    onAdd,
    onRequest,
    onBlacklist = null,
    onInspect
  } = $props();

  const visibleItems = $derived(
    hideRequested ? (items || []).filter((it) => !isRequested(it)) : (items || [])
  );

  let railEl = $state(null);
  let canScrollLeft = $state(false);
  let canScrollRight = $state(false);

  function updateArrows() {
    if (!railEl) return;
    canScrollLeft = railEl.scrollLeft > 12;
    canScrollRight = railEl.scrollLeft + railEl.clientWidth < railEl.scrollWidth - 12;
  }

  $effect(() => {
    void visibleItems.length;
    if (!railEl) return;
    updateArrows();
    if (typeof ResizeObserver === 'undefined') return;
    const ro = new ResizeObserver(updateArrows);
    ro.observe(railEl);
    return () => ro.disconnect();
  });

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

  function scrollByDir(dir) {
    if (!railEl) return;
    const dist = Math.max(240, Math.round(railEl.clientWidth * 0.85));
    railEl.scrollBy({ left: dir * dist, behavior: scrollMotion() });
  }
</script>

<section class="pc-section">
  <div class="pc-head">
    <div class="pc-title-wrap">
      {#if icon === 'flame'}
        <span class="pc-emblem amber"><Flame size={17} /></span>
      {:else}
        <span class="pc-emblem indigo"><TrendingUp size={17} /></span>
      {/if}
      <h2>{title}</h2>
      {#if subtitle}
        <span class="pc-sub-chip">{subtitle}</span>
      {/if}
    </div>
    {#if onShuffle || onConfigure}
      <div class="pc-head-acts">
        {#if onShuffle}
          <button
            type="button"
            class="pc-ic-btn"
            aria-label={t('Shuffle Smart Hunt picks')}
            title={t('Shuffle fresh picks')}
            disabled={shuffling || loading}
            onclick={() => onShuffle?.()}
          >
            <Shuffle size={14} class={shuffling ? 'pc-spin' : ''} />
          </button>
        {/if}
        {#if onConfigure}
          <button
            type="button"
            class="pc-ic-btn"
            aria-label={t('Configure Smart Hunt')}
            title={t('Configure Smart Hunt categories, genres & randomness')}
            onclick={() => onConfigure?.()}
          >
            <SlidersHorizontal size={14} />
          </button>
        {/if}
      </div>
    {/if}
  </div>

  <!-- Indigo-to-blue gradient divider bar -->
  <div class="glow-rule"></div>

  {#if loading}
    <div class="pc-stage">
      <div class="pc-rail">
        {#each Array(7) as _}
          <div class="poster-skel"></div>
        {/each}
      </div>
    </div>
  {:else if visibleItems.length === 0}
    <div class="pc-empty">{canAdd ? t('No discovery titles available right now. Check your network connection or TMDB settings.') : t('Nothing to show here yet. Check back soon.')}</div>
  {:else}
    <div class="pc-stage">
      {#if canScrollLeft}
        <button type="button" class="pc-float-arrow left" aria-label="Scroll left" onclick={() => scrollByDir(-1)}>
          <ChevronLeft size={18} />
        </button>
      {/if}

      <div class="pc-rail" bind:this={railEl} onscroll={updateArrows}>
        {#each visibleItems as item (`${item.media_type || 'm'}:${item.tmdb_id ?? item.id ?? item.title}`)}
          <div class="poster-card">
            <button type="button" class="v-card-open" aria-label={item.year ? `${item.title} (${item.year})` : item.title} onclick={() => onInspect?.(item)}></button>
            <div class="poster-frame">
              {#if item.poster_url}
                <img src={item.poster_url} alt={item.title} loading="lazy" />
              {:else}
                <div class="poster-fallback"><span>{item.title}</span></div>
              {/if}
              <span class="type-pill" class:movie={item.media_type === 'movie'} class:tv={item.media_type === 'tv'}>
                {item.media_type === 'tv' ? 'TV' : 'MOVIE'}
              </span>
              {#if isRequested(item)}
                <span class="req-ribbon" aria-label={inLibrary(item) ? t('In Library') : t('Requested')}>{inLibrary(item) ? t('In Library') : t('Requested')}</span>
              {/if}
              <div class="poster-hover">
                <div class="ph-copy">
                  <strong class="ph-title">{item.title}</strong>
                  <span class="ph-yr tnum">{item.year || '—'}{#if item.rating > 0} · ★ {fmtNum(item.rating, 1)}{/if}</span>
                  {#if item.reason}
                    <span class="ph-reason">{item.reason}</span>
                  {/if}
                  {#if item.overview}
                    <p class="ph-desc">{item.overview}</p>
                  {/if}
                </div>
                <div class="ph-actions">
                  {#if setupAction}
                    <button
                      type="button"
                      class="ph-btn indigo"
                      title={t(setupAction.hint)}
                      onclick={(e) => { e.stopPropagation(); onSetup?.(setupAction.route); }}
                    >
                      <Wrench size={13} /> {t(setupAction.label)}
                    </button>
                  {:else}
                    {#if canWatchItem(item)}
                      <button
                        type="button"
                        class="ph-btn watch"
                        aria-label={`${t('Watch Now')}: ${item.title}`}
                        onclick={(e) => { e.stopPropagation(); watchItem(item); }}
                      >
                        <Play size={13} fill="currentColor" /> {t('Watch Now')}
                      </button>
                    {:else if isRequested(item)}
                      <button type="button" class="ph-btn requested" disabled onclick={(e) => e.stopPropagation()}>
                        <Check size={13} /> {inLibrary(item) ? t('In Library') : t('Requested')}
                      </button>
                    {:else if !canAdd}
                      <button type="button" class="ph-btn amber" aria-label={`${t('Request')} ${item.title}`} onclick={(e) => { e.stopPropagation(); onRequest?.(item); }}>
                        <Inbox size={13} /> {t('Request')}
                      </button>
                    {/if}
                    {#if canAdd && !inLibrary(item)}
                      <button type="button" class="ph-btn indigo" aria-label={`${t('Add to Library')}: ${item.title}`} onclick={(e) => { e.stopPropagation(); onAdd?.(item); }}>
                        <Plus size={14} /> {t('Library')}
                      </button>
                    {/if}
                    {#if onBlacklist}
                      <button
                        type="button"
                        class="ph-btn hide"
                        title={t('Hide from your discovery feeds')}
                        aria-label={`${t('Hide')} ${item.title}`}
                        onclick={(e) => { e.stopPropagation(); onBlacklist?.(item, 'personal'); }}
                      >
                        <Ban size={13} /> {t('Hide')}
                      </button>
                    {/if}
                  {/if}
                </div>
              </div>
            </div>
            <div class="poster-meta">
              <h3 title={item.title}>{item.title}</h3>
              <div class="poster-sub tnum">
                <span>{item.year || '—'}</span>
                {#if item.rating > 0}
                  <span class="rating"><Star size={12} fill="currentColor" class="star-ic" /> {fmtNum(item.rating, 1)}</span>
                {/if}
              </div>
            </div>
          </div>
        {/each}
      </div>

      {#if canScrollRight}
        <button type="button" class="pc-float-arrow right" aria-label="Scroll right" onclick={() => scrollByDir(1)}>
          <ChevronRight size={18} />
        </button>
      {/if}
    </div>
  {/if}
</section>

<style>
  .pc-section { margin-bottom: 22px; min-width: 0; }
  .pc-head { display: flex; justify-content: space-between; align-items: center; gap: 12px; margin-bottom: 10px; }
  .pc-title-wrap { display: flex; align-items: center; gap: 10px; flex-wrap: wrap; }
  .pc-title-wrap h2 { margin: 0; font-size: 1.24rem; font-weight: 700; letter-spacing: -0.015em; color: #f8fafc; }
  .pc-sub-chip {
    font-size: 0.72rem; font-weight: 600; padding: 3px 9px; border-radius: 999px;
    background: rgba(148, 163, 184, 0.1); border: 1px solid rgba(148, 163, 184, 0.16);
    color: rgba(203, 213, 225, 0.82);
  }
  .pc-head-acts { display: flex; align-items: center; gap: 6px; }
  .pc-ic-btn {
    width: 30px; height: 30px; border-radius: 9px; display: grid; place-items: center;
    background: rgba(15, 23, 42, 0.65); border: 1px solid rgba(148, 163, 184, 0.16);
    color: rgba(203, 213, 225, 0.82); cursor: pointer; transition: all 0.15s ease;
  }
  .pc-ic-btn:hover:not(:disabled) {
    background: rgba(99, 102, 241, 0.18); border-color: rgba(129, 140, 248, 0.45); color: #c7d2fe;
  }
  .pc-ic-btn:disabled { opacity: 0.45; cursor: default; }
  :global(.pc-spin) { animation: pcSpin 0.8s linear infinite; }
  @keyframes pcSpin { from { transform: rotate(0deg); } to { transform: rotate(360deg); } }
  .pc-emblem { width: 30px; height: 30px; border-radius: 9px; display: grid; place-items: center; }
  .pc-emblem.amber { background: rgba(245, 158, 11, 0.14); color: #f59e0b; border: 1px solid rgba(245, 158, 11, 0.3); }
  .pc-emblem.indigo { background: rgba(99, 102, 241, 0.14); color: #818cf8; border: 1px solid rgba(99, 102, 241, 0.3); }

  /* 3px indigo-to-blue gradient divider bar */
  .glow-rule {
    height: 3px;
    width: 100%;
    border-radius: 999px;
    background: linear-gradient(90deg, rgba(99, 102, 241, 0.8) 0%, rgba(96, 165, 250, 0.6) 25%, rgba(99, 102, 241, 0.4) 50%, transparent 100%);
    box-shadow: 0 0 10px rgba(99, 102, 241, 0.25);
  }

  .pc-stage {
    position: relative;
    padding: 0 2px;
  }

  /* Floating 36px rounded-square overlay arrows */
  .pc-float-arrow {
    position: absolute;
    top: 44%;
    transform: translateY(-50%);
    z-index: 6;
    width: 36px;
    height: 36px;
    border-radius: 10px;
    background: rgba(15, 23, 42, 0.78);
    backdrop-filter: blur(8px);
    -webkit-backdrop-filter: blur(8px);
    border: 1px solid rgba(148, 163, 184, 0.14);
    color: rgba(148, 163, 184, 0.85);
    display: grid;
    place-items: center;
    cursor: pointer;
    box-shadow: 0 6px 20px rgba(0, 0, 0, 0.4);
    transition: all 0.18s ease;
  }
  .pc-float-arrow.left { left: 6px; }
  .pc-float-arrow.right { right: 6px; }
  .pc-float-arrow:hover {
    background: rgba(99, 102, 241, 0.22);
    border-color: rgba(99, 102, 241, 0.45);
    color: #a5b4fc;
    transform: translateY(-50%) scale(1.08);
  }

  .pc-rail {
    display: flex;
    gap: 20px;
    overflow-x: auto;
    padding: 18px 2px 24px;
    scroll-snap-type: x proximity;
    scrollbar-width: none;
  }
  .pc-rail::-webkit-scrollbar { display: none; }

  /* 150x225 poster card with hover lift & glow */
  .poster-card {
    position: relative;
    flex: 0 0 150px;
    width: 150px;
    scroll-snap-align: start;
    border-radius: 12px;
    background: rgba(20, 30, 48, 0.52);
    border: 1px solid rgba(148, 163, 184, 0.07);
    overflow: hidden;
    transition: transform 0.22s ease, border-color 0.22s ease, box-shadow 0.22s ease;
  }
  .poster-card:hover {
    transform: translateY(-6px);
    border-color: rgba(245, 158, 11, 0.35);
    box-shadow: 0 16px 40px rgba(0, 0, 0, 0.45), 0 0 28px -8px rgba(245, 158, 11, 0.32);
  }

  .poster-frame {
    position: relative;
    width: 150px;
    height: 225px;
    background: #1e293b;
    overflow: hidden;
  }
  .poster-frame img {
    width: 100%;
    height: 100%;
    object-fit: cover;
    display: block;
    transition: transform 0.5s ease;
  }
  .poster-fallback {
    width: 100%; height: 100%; display: grid; place-items: center; padding: 12px;
    text-align: center; font-size: 0.78rem; font-weight: 600; color: var(--muted);
    background: linear-gradient(160deg, rgba(30, 41, 59, 0.9), rgba(15, 23, 42, 0.95));
  }
  .poster-card:hover .poster-frame img { transform: scale(1.05); }

  .type-pill {
    position: absolute;
    top: 8px;
    left: 8px;
    padding: 3px 7px;
    border-radius: 6px;
    font-size: 0.62rem;
    font-weight: 800;
    letter-spacing: 0.08em;
    text-transform: uppercase;
    background: rgba(15, 23, 42, 0.8);
    backdrop-filter: blur(8px);
    color: #e2e8f0;
    border: 1px solid rgba(148, 163, 184, 0.2);
  }
  .type-pill.movie { color: #fbbf24; border-color: rgba(245, 158, 11, 0.35); }
  .type-pill.tv { color: #a5b4fc; border-color: rgba(99, 102, 241, 0.38); }

  .req-ribbon {
    position: absolute;
    top: 16px;
    right: -30px;
    width: 112px;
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

  /* Rich black-gradient hover overlay with 4-line synopsis + amber Request CTA */
  .poster-hover {
    position: absolute;
    inset: 0;
    z-index: 4;
    display: flex;
    flex-direction: column;
    justify-content: space-between;
    padding: 10px;
    background: linear-gradient(180deg, rgba(0, 0, 0, 0.62) 0%, rgba(0, 0, 0, 0.93) 100%);
    opacity: 0;
    pointer-events: none;
    transition: opacity 0.2s ease;
  }
  .poster-card:hover .poster-hover,
  .poster-card:focus-within .poster-hover { opacity: 1; }
  .poster-card:hover .ph-actions,
  .poster-card:focus-within .ph-actions { pointer-events: auto; }
  @media (hover: none) {
    .poster-hover, .pc-float-arrow { display: none; }
  }
  @media (prefers-reduced-motion: reduce) {
    .poster-card, .poster-frame img, .pc-float-arrow, .poster-hover { transition: none; }
    .poster-card:hover { transform: none; }
    .poster-card:hover .poster-frame img { transform: none; }
  }

  .ph-copy { display: flex; flex-direction: column; gap: 3px; min-height: 0; }
  .ph-title { font-size: 0.78rem; font-weight: 700; color: #f8fafc; line-height: 1.2; display: -webkit-box; -webkit-line-clamp: 2; line-clamp: 2; -webkit-box-orient: vertical; overflow: hidden; }
  .ph-yr { font-size: 0.7rem; color: #fbbf24; font-weight: 600; }
  .ph-reason {
    display: inline-block; margin-top: 2px; padding: 2px 6px; border-radius: 5px;
    background: rgba(99, 102, 241, 0.28); border: 1px solid rgba(129, 140, 248, 0.45);
    color: #e0e7ff; font-size: 0.64rem; font-weight: 600; line-height: 1.25;
  }
  .ph-desc {
    margin: 3px 0 0;
    font-size: 0.68rem;
    line-height: 1.35;
    color: #cbd5e1;
    display: -webkit-box;
    -webkit-line-clamp: 4;
    line-clamp: 4;
    -webkit-box-orient: vertical;
    overflow: hidden;
  }

  .ph-actions { display: flex; flex-direction: column; gap: 6px; margin-top: 6px; }
  .ph-btn {
    width: 100%;
    height: 29px;
    border-radius: 7px;
    font-size: 0.74rem;
    font-weight: 700;
    display: inline-flex;
    align-items: center;
    justify-content: center;
    gap: 5px;
    cursor: pointer;
    border: none;
    transition: filter 0.15s ease, transform 0.15s ease;
  }
  .ph-btn:hover { filter: brightness(1.08); transform: translateY(-1px); }
  .ph-btn.amber { background: var(--amber-gradient); color: #0f172a; box-shadow: 0 2px 10px rgba(245, 158, 11, 0.3); }
  .ph-btn.watch {
    background: linear-gradient(135deg, #10b981 0%, #34d399 100%);
    color: #052e16;
    box-shadow: 0 2px 10px rgba(16, 185, 129, 0.32);
  }
  .ph-btn.requested {
    background: rgba(16, 185, 129, 0.2);
    color: #6ee7b7;
    border: 1px solid rgba(16, 185, 129, 0.42);
    cursor: default;
  }
  .ph-btn.requested:hover { filter: none; transform: none; }
  .ph-btn.indigo { background: rgba(99, 102, 241, 0.28); color: #e0e7ff; border: 1px solid rgba(129, 140, 248, 0.45); }
  .ph-btn.hide { background: rgba(244, 63, 94, 0.16); color: #fda4af; border: 1px solid rgba(244, 63, 94, 0.35); }
  .ph-btn.hide:hover { background: rgba(244, 63, 94, 0.28); color: #fff; }

  .poster-meta { padding: 10px 10px 11px; }
  .poster-meta h3 {
    margin: 0;
    font-size: 0.83rem;
    font-weight: 600;
    color: #f1f5f9;
    white-space: nowrap;
    overflow: hidden;
    text-overflow: ellipsis;
  }
  .poster-sub {
    display: flex;
    justify-content: space-between;
    align-items: center;
    margin-top: 5px;
    font-size: 0.75rem;
    color: #94a3b8;
  }
  .rating { display: inline-flex; align-items: center; gap: 3px; color: #fbbf24; font-weight: 700; }
  :global(.star-ic) { color: #f59e0b; }

  .poster-skel {
    flex: 0 0 150px;
    height: 286px;
    border-radius: 12px;
    background: linear-gradient(110deg, rgba(17, 24, 39, 0.7) 25%, rgba(30, 41, 59, 0.85) 50%, rgba(17, 24, 39, 0.7) 75%);
    background-size: 200% 100%;
    animation: shimmer 1.4s infinite linear;
  }
  @keyframes shimmer { from { background-position: 200% 0; } to { background-position: -200% 0; } }

  .pc-empty {
    margin-top: 16px;
    padding: 20px;
    border-radius: 12px;
    background: var(--surface);
    border: 1px dashed var(--stroke);
    color: var(--muted);
    font-size: 0.86rem;
  }
</style>
