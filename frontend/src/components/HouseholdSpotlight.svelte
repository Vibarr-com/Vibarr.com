<script>
  import { t, fmtNum } from '../lib/i18n.svelte.js';
  import { Play, Inbox, Sparkles, Star, Info, Check, ChevronLeft, ChevronRight } from '@lucide/svelte';
  import { router } from '../lib/stores/router.svelte.js';

  let {
    continueWatching = [],
    smartHunt = [],
    playerEnabled = true,
    requestsEnabled = true,
    isRequested = () => false,
    onResumeWatching,
    onOpenWatch,
    onQuickRequest,
    onInspect,
  } = $props();

  let activeIdx = $state(0);

  const slides = $derived.by(() => {
    const out = [];
    const seen = new Set();
    for (const cw of (continueWatching || []).slice(0, 2)) {
      const key = `cw:${cw.root_id || ''}:${cw.rel_path || cw.id}`;
      if (seen.has(key)) continue;
      seen.add(key);
      out.push({
        kind: 'resume',
        key,
        title: cw.title || cw.name || t('Continue Watching'),
        year: cw.year || '',
        overview: cw.overview || t('Pick up right where you left off in your library.'),
        backdrop: cw.backdrop_url || cw.poster_url || '',
        poster: cw.poster_url || '',
        progressPct: Math.round(cw.percent ?? cw.progress_pct ?? 0),
        raw: cw,
      });
    }
    for (const sh of (smartHunt || []).slice(0, 5)) {
      if (out.length >= 5) break;
      const key = `${sh.media_type || 'movie'}:${sh.tmdb_id || sh.title}`;
      if (seen.has(key)) continue;
      seen.add(key);
      out.push({
        kind: 'discover',
        key,
        title: sh.title || '',
        year: sh.year || '',
        rating: Number(sh.rating || 0),
        mediaType: sh.media_type === 'tv' ? 'TV' : 'Movie',
        overview: sh.overview || t('Featured pick tailored for your household.'),
        backdrop: sh.backdrop_url || sh.poster_url || '',
        poster: sh.poster_url || '',
        raw: sh,
      });
    }
    return out;
  });

  function safeBgUrl(url) {
    if (typeof url !== 'string' || !url) return '';
    if (!/^(https?:\/\/|\/)/.test(url)) return '';
    if (/['"\\()\r\n]/.test(url)) return '';
    return url;
  }

  const current = $derived(slides[activeIdx] || slides[0] || null);
  const currentBackdrop = $derived(safeBgUrl(current?.backdrop || ''));

  $effect(() => {
    if (activeIdx >= slides.length && slides.length > 0) {
      activeIdx = 0;
    }
  });

  function stepSlide(delta) {
    if (slides.length <= 1) return;
    activeIdx = (activeIdx + delta + slides.length) % slides.length;
  }
</script>

{#if current}
  <section class="hs-hero" aria-label={t('Household Spotlight')}>
    {#if currentBackdrop}
      <div class="hs-bg" style:background-image={`url("${currentBackdrop}")`} aria-hidden="true"></div>
    {/if}
    <div class="hs-scrim" aria-hidden="true"></div>

    <div class="hs-content">
      {#if current.poster}
        <img class="hs-poster" src={current.poster} alt={current.title} loading="eager" />
      {/if}

      <div class="hs-copy">
        <div class="hs-kicker-row">
          <span class="hs-kicker">
            <Sparkles size={12} />
            {current.kind === 'resume' ? t('CONTINUE WATCHING') : t('FEATURED SPOTLIGHT')}
          </span>
          {#if current.year}<span class="hs-meta tnum">{current.year}</span>{/if}
          {#if current.rating > 0}
            <span class="hs-rate tnum"><Star size={11} fill="currentColor" /> {fmtNum(current.rating, 1)}</span>
          {/if}
        </div>

        <h2>{current.title}</h2>
        <p class="hs-overview">{current.overview}</p>

        {#if current.kind === 'resume' && current.progressPct > 0}
          <div class="hs-prog-wrap">
            <div class="hs-prog-bar"><span style="width: {Math.min(100, current.progressPct)}%"></span></div>
            <span class="tnum">{current.progressPct}%</span>
          </div>
        {/if}

        <div class="hs-actions">
          {#if current.kind === 'resume' && playerEnabled}
            <button type="button" class="v-btn hs-cta" onclick={() => onResumeWatching?.(current.raw)}>
              <Play size={15} fill="currentColor" /> {t('Resume Watching')}
            </button>
            <button type="button" class="v-btn-ghost hs-cta" onclick={() => onOpenWatch?.()}>
              {t('Browse Watch Library')}
            </button>
          {:else}
            {#if playerEnabled && current.raw?.playable && current.raw?.title_id > 0}
              <button
                type="button"
                class="v-btn hs-cta"
                onclick={() => router.navigate('media-player', {
                  title_id: String(current.raw.title_id),
                  media_type: current.raw.media_type === 'tv' ? 'tv' : 'movie',
                })}
              >
                <Play size={15} fill="currentColor" /> {t('Watch Now')}
              </button>
            {:else if requestsEnabled}
              {#if current.raw?.request_status === 'in_library' || current.raw?.title_id > 0}
                <button type="button" class="v-btn-ghost hs-cta" disabled>
                  <Check size={14} /> {t('In Library')}
                </button>
              {:else if isRequested(current.raw)}
                <button type="button" class="v-btn-ghost hs-cta" disabled>
                  <Check size={14} /> {t('Requested')}
                </button>
              {:else}
                <button type="button" class="v-btn hs-cta" onclick={() => onQuickRequest?.(current.raw)}>
                  <Inbox size={14} /> {t('Request Title')}
                </button>
              {/if}
            {/if}
            {#if playerEnabled}
              <button type="button" class="v-btn-ghost hs-cta" onclick={() => onOpenWatch?.()}>
                <Play size={15} fill="currentColor" /> {t('Watch Library')}
              </button>
            {/if}
            <button type="button" class="v-btn-ghost hs-cta" onclick={() => onInspect?.(current.raw)}>
              <Info size={14} /> {t('Details')}
            </button>
          {/if}
        </div>
      </div>
    </div>

    {#if slides.length > 1}
      <div class="hs-nav">
        <button type="button" class="hs-arrow" onclick={() => stepSlide(-1)} aria-label={t('Previous spotlight')}>
          <ChevronLeft size={15} />
        </button>
        <div class="hs-dots" role="group" aria-label={t('Spotlight slides')}>
          {#each slides as s, i (s.key)}
            <button
              type="button"
              class="hs-dot"
              class:active={i === activeIdx}
              aria-current={i === activeIdx ? 'true' : undefined}
              aria-label={`${t('Show slide')} ${i + 1}`}
              onclick={() => (activeIdx = i)}
            ></button>
          {/each}
        </div>
        <button type="button" class="hs-arrow" onclick={() => stepSlide(1)} aria-label={t('Next spotlight')}>
          <ChevronRight size={15} />
        </button>
      </div>
    {/if}
  </section>
{/if}

<style>
  .hs-hero {
    position: relative;
    overflow: hidden;
    border-radius: 18px;
    border: 1px solid rgba(129, 140, 248, 0.28);
    background: linear-gradient(135deg, #0b1222 0%, #131c36 55%, #091020 100%);
    min-height: 250px;
    padding: 24px 26px 20px;
    margin-bottom: 18px;
    box-shadow: 0 18px 46px rgba(0, 0, 0, 0.42);
    display: flex;
    flex-direction: column;
    justify-content: space-between;
    gap: 16px;
  }
  .hs-bg {
    position: absolute;
    inset: 0;
    background-size: cover;
    background-position: center 25%;
    filter: blur(2px) saturate(1.15);
    transform: scale(1.04);
    opacity: 0.42;
    pointer-events: none;
  }
  .hs-scrim {
    position: absolute;
    inset: 0;
    background: linear-gradient(95deg, rgba(7, 11, 22, 0.94) 0%, rgba(7, 11, 22, 0.78) 52%, rgba(7, 11, 22, 0.42) 100%);
    pointer-events: none;
  }
  .hs-content {
    position: relative;
    z-index: 2;
    display: flex;
    align-items: center;
    gap: 20px;
  }
  .hs-poster {
    width: 112px;
    height: 166px;
    object-fit: cover;
    border-radius: 12px;
    border: 1px solid rgba(148, 163, 184, 0.28);
    box-shadow: 0 12px 28px rgba(0, 0, 0, 0.52);
    flex-shrink: 0;
  }
  .hs-copy {
    min-width: 0;
    max-width: 640px;
    display: flex;
    flex-direction: column;
    gap: 9px;
  }
  .hs-kicker-row { display: flex; align-items: center; gap: 10px; flex-wrap: wrap; }
  .hs-kicker {
    display: inline-flex;
    align-items: center;
    gap: 5px;
    padding: 3px 9px;
    border-radius: 999px;
    background: rgba(99, 102, 241, 0.24);
    border: 1px solid rgba(129, 140, 248, 0.42);
    color: #c7d2fe;
    font-size: 0.68rem;
    font-weight: 800;
    letter-spacing: 0.08em;
  }
  .hs-meta { font-size: 0.78rem; color: #cbd5e1; font-weight: 600; }
  .hs-rate { display: inline-flex; align-items: center; gap: 4px; font-size: 0.78rem; color: #fbbf24; font-weight: 700; }
  .hs-copy h2 {
    margin: 0;
    font-size: clamp(1.3rem, 2.3vw, 1.85rem);
    font-weight: 800;
    color: #f8fafc;
    line-height: 1.2;
  }
  .hs-overview {
    margin: 0;
    font-size: 0.86rem;
    color: #cbd5e1;
    line-height: 1.5;
    display: -webkit-box;
    -webkit-line-clamp: 2;
    line-clamp: 2;
    -webkit-box-orient: vertical;
    overflow: hidden;
  }
  .hs-prog-wrap { display: flex; align-items: center; gap: 10px; max-width: 280px; font-size: 0.75rem; color: #a5b4fc; font-weight: 700; }
  .hs-prog-bar { flex: 1; height: 5px; border-radius: 999px; background: rgba(148, 163, 184, 0.24); overflow: hidden; }
  .hs-prog-bar span { display: block; height: 100%; border-radius: 999px; background: linear-gradient(90deg, #6366f1, #38bdf8); }
  .hs-actions { display: flex; align-items: center; gap: 9px; flex-wrap: wrap; margin-top: 2px; }
  .hs-cta { height: 38px; padding: 0 15px; font-size: 0.84rem; }

  .hs-nav {
    position: relative;
    z-index: 2;
    display: flex;
    align-items: center;
    justify-content: flex-end;
    gap: 8px;
  }
  .hs-arrow {
    width: 28px;
    height: 28px;
    border-radius: 8px;
    border: 1px solid rgba(148, 163, 184, 0.24);
    background: rgba(11, 18, 34, 0.7);
    color: #cbd5e1;
    display: inline-grid;
    place-items: center;
    cursor: pointer;
  }
  .hs-arrow:hover { border-color: #818cf8; color: #fff; }
  .hs-dots { display: flex; align-items: center; gap: 6px; }
  .hs-dot {
    width: 8px;
    height: 8px;
    border-radius: 999px;
    border: none;
    background: rgba(148, 163, 184, 0.35);
    cursor: pointer;
    padding: 0;
    transition: all 0.16s ease;
  }
  .hs-dot.active { width: 22px; background: linear-gradient(90deg, #6366f1, #38bdf8); }

  @media (max-width: 680px) {
    .hs-hero { padding: 18px 16px 16px; }
    .hs-poster { display: none; }
  }
</style>
