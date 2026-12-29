<script>
  import { onMount } from 'svelte';
  import {
    Sparkles, Dices, Play, Film, Tv, Clock, Star, X, Check, Zap, EyeOff, RefreshCw,
  } from '@lucide/svelte';
  import { apiUrl } from '../../lib/base.js';
  import { portal } from '../../lib/portal.js';
  import { trapFocus } from '../../lib/a11y.js';
  import { fmtNum, t } from '../../lib/i18n.svelte.js';

  let {
    hideSpoilers = false,
    onPlayPick = null,
    onClose = null,
  } = $props();

  const TIME_BUDGETS = [
    { id: 'any', label: 'Any', maxMin: 0 },
    { id: 'quick', label: 'Quick <35m', maxMin: 35 },
    { id: 'movie90', label: '~90m Movie', maxMin: 105 },
    { id: 'epic', label: 'Movie up to 4h', maxMin: 240 },
  ];

  const MOODS = [
    { id: 'any', label: 'Any' },
    { id: 'comedy', label: 'Comedy' },
    { id: 'action', label: 'Action/Edge-of-Seat' },
    { id: 'scifi', label: 'Sci-Fi' },
    { id: 'drama', label: 'Drama' },
    { id: 'family', label: 'Family' },
  ];

  const MEDIA_TYPES = [
    { id: 'any', label: 'Movies & TV' },
    { id: 'movie', label: 'Movies Only' },
    { id: 'tv', label: 'TV Episodes' },
  ];

  let budgetId = $state('any');
  let mood = $state('any');
  let mediaType = $state('any');
  let unwatched = $state(true);
  let spinNonce = $state(0);

  let picks = $state([]);
  let loading = $state(true);
  let errorMsg = $state('');
  let dialogEl = $state(null);
  let reqSeq = 0;

  function pad2(n) {
    return String(Math.max(0, Math.floor(Number(n) || 0))).padStart(2, '0');
  }

  function formatMins(min) {
    const m = Math.max(0, Math.round(Number(min) || 0));
    if (m <= 0) return '';
    if (m < 60) return `${m}m`;
    const h = Math.floor(m / 60);
    const r = m % 60;
    return r > 0 ? `${h}h ${r}m` : `${h}h`;
  }

  function normalizePick(raw, idx) {
    if (!raw || typeof raw !== 'object') return null;
    const durSec = Number(raw.duration_s ?? raw.duration_sec ?? 0) || 0;
    const runtimeMin = Number(raw.runtime_min ?? raw.runtime ?? (durSec > 0 ? Math.round(durSec / 60) : 0)) || 0;
    const season = Number(raw.season_number ?? raw.season) || 0;
    const episode = Number(raw.episode_number ?? raw.episode) || 0;
    const mt = String(raw.media_type || (season > 0 || episode > 0 ? 'tv' : 'movie')).toLowerCase();
    const moods = Array.isArray(raw.moods) ? raw.moods.map((m) => String(m).charAt(0).toUpperCase() + String(m).slice(1)) : [];
    const genres = Array.isArray(raw.genres) && raw.genres.length > 0 ? raw.genres : moods;
    return {
      key: String(raw.id || raw.key || `${raw.rel_path || raw.title_id || idx}:${season}:${episode}`),
      rel_path: String(raw.rel_path || raw.path || ''),
      root_id: String(raw.root_id || ''),
      media_type: mt === 'tv' ? 'tv' : 'movie',
      title_id: Number(raw.title_id) || 0,
      episode_id: Number(raw.episode_id) || 0,
      title: String(raw.title || raw.show_title || raw.name || t('Untitled')),
      episode_name: String(raw.episode_title || raw.episode_name || ''),
      season,
      episode,
      year: Number(raw.year) || 0,
      poster_url: String(raw.poster_url || raw.still_url || raw.backdrop_url || ''),
      overview: String(raw.overview || raw.synopsis || ''),
      runtime_min: runtimeMin,
      duration_s: durSec || (runtimeMin > 0 ? runtimeMin * 60 : 0),
      rating: Number(raw.rating ?? raw.vote_average ?? 0) || 0,
      genres,
      reason: String(raw.reason || raw.why || raw.match_label || ''),
      completed: Boolean(raw.completed || raw.watched),
      ext: String(raw.ext || (raw.rel_path ? String(raw.rel_path).split('.').pop() : '') || ''),
      size_bytes: Number(raw.size_bytes) || 0,
      can_stream: Boolean(raw.can_stream || (!raw.rel_path && Number(raw.title_id) > 0)),
      subtitles: Array.isArray(raw.subtitles) ? raw.subtitles : [],
    };
  }

  async function fetchPicks() {
    const seq = ++reqSeq;
    loading = true;
    errorMsg = '';
    const budget = TIME_BUDGETS.find((b) => b.id === budgetId) || TIME_BUDGETS[0];
    const effectiveType = (budgetId === 'movie90' || budgetId === 'epic') && mediaType === 'any' ? 'movie' : mediaType;
    const qs = new URLSearchParams({
      mood: mood || 'any',
      max_minutes: String(budget.maxMin),
      media_type: effectiveType || 'any',
      unwatched: unwatched ? '1' : '0',
    });
    if (spinNonce > 0) qs.set('seed', String(Date.now() + spinNonce));

    try {
      const res = await fetch(`/api/v1/player/pick-tonight?${qs.toString()}`);
      if (seq !== reqSeq) return;
      if (!res.ok) {
        const d = await res.json().catch(() => ({}));
        if (seq !== reqSeq) return;
        errorMsg = d.detail || `${t('Could not deal picks right now')} (HTTP ${res.status}).`;
        picks = [];
        return;
      }
      const d = await res.json();
      if (seq !== reqSeq) return;
      const rawList = Array.isArray(d?.picks)
        ? d.picks
        : Array.isArray(d?.items)
          ? d.items
          : Array.isArray(d?.results)
            ? d.results
            : Array.isArray(d)
              ? d
              : [];
      picks = rawList.map(normalizePick).filter(Boolean).slice(0, 3);
    } catch {
      if (seq === reqSeq) {
        errorMsg = t('Network error loading tonight’s picks.');
        picks = [];
      }
    } finally {
      if (seq === reqSeq) loading = false;
    }
  }

  let lastQueryKey = '';
  $effect(() => {
    const qk = `${budgetId}:${mood}:${mediaType}:${unwatched ? 1 : 0}:${spinNonce}`;
    if (qk === lastQueryKey) return;
    lastQueryKey = qk;
    void fetchPicks();
  });

  $effect(() => {
    const el = dialogEl;
    if (!el) return;
    const prev = document.activeElement;
    el.focus();
    const onKey = (e) => {
      if (e.key === 'Escape' && !e.defaultPrevented) {
        e.preventDefault();
        onClose?.();
      }
    };
    window.addEventListener('keydown', onKey);
    return () => {
      window.removeEventListener('keydown', onKey);
      if (prev && typeof prev.focus === 'function' && prev.isConnected) prev.focus();
    };
  });

  onMount(() => {
    if (!lastQueryKey) void fetchPicks();
  });
</script>

<div
  class="ptm-backdrop"
  use:portal
  role="presentation"
  onclick={(e) => { if (e.target === e.currentTarget) onClose?.(); }}
>
  <div
    bind:this={dialogEl}
    class="ptm-dialog"
    role="dialog"
    aria-modal="true"
    aria-labelledby="pick-tonight-title"
    tabindex="-1"
    use:trapFocus
  >
    <header class="ptm-head">
      <div class="ptm-head-l">
        <span class="ptm-icon"><Sparkles size={18} /></span>
        <div>
          <p class="v-kicker">{t('15-SECOND DECIDER')}</p>
          <h3 id="pick-tonight-title">{t('Pick For Us Tonight')}</h3>
        </div>
      </div>

      <div class="ptm-head-r">
        <button
          type="button"
          class="v-btn-ghost sm-b"
          disabled={loading}
          onclick={() => { spinNonce += 1; }}
        >
          <Dices size={15} class={loading ? 'ptm-spin' : ''} />
          <span>{t('Spin Again')}</span>
        </button>
        <button type="button" class="ptm-close" aria-label={t('Close')} onclick={() => onClose?.()}>
          <X size={16} />
        </button>
      </div>
    </header>

    <!-- Filter Pill Rows -->
    <div class="ptm-filters">
      <div class="ptm-filter-row">
        <span class="ptm-flbl">{t('Time Budget')}</span>
        <div class="ptm-pills" role="group" aria-label={t('Time Budget')}>
          {#each TIME_BUDGETS as b (b.id)}
            <button
              type="button"
              class="ptm-pill"
              class:active={budgetId === b.id}
              aria-pressed={budgetId === b.id}
              onclick={() => { budgetId = b.id; }}
            >
              {t(b.label)}
            </button>
          {/each}
        </div>
      </div>

      <div class="ptm-filter-row">
        <span class="ptm-flbl">{t('Mood')}</span>
        <div class="ptm-pills" role="group" aria-label={t('Mood')}>
          {#each MOODS as m (m.id || 'any')}
            <button
              type="button"
              class="ptm-pill"
              class:active={mood === m.id}
              aria-pressed={mood === m.id}
              onclick={() => { mood = m.id; }}
            >
              {t(m.label)}
            </button>
          {/each}
        </div>
      </div>

      <div class="ptm-filter-row">
        <span class="ptm-flbl">{t('Options')}</span>
        <div class="ptm-pills" role="group" aria-label={t('Playback options')}>
          {#each MEDIA_TYPES as mt (mt.id || 'both')}
            <button
              type="button"
              class="ptm-pill"
              class:active={mediaType === mt.id}
              aria-pressed={mediaType === mt.id}
              onclick={() => { mediaType = mt.id; }}
            >
              {t(mt.label)}
            </button>
          {/each}
          <button
            type="button"
            class="ptm-pill unwatched"
            class:active={unwatched}
            aria-pressed={unwatched}
            onclick={() => { unwatched = !unwatched; }}
          >
            {#if unwatched}<Check size={12} />{/if}
            <span>{t('Unwatched Only')}</span>
          </button>
        </div>
      </div>
    </div>

    <!-- 3 Dealt Winners -->
    {#if loading}
      <div class="ptm-status" role="status">
        <RefreshCw size={24} class="ptm-spin" />
        <span>{t('Dealing 3 playable winners from your library…')}</span>
      </div>
    {:else if errorMsg}
      <div class="ptm-status err" role="alert">
        <span>{errorMsg}</span>
        <button type="button" class="v-btn-ghost sm-b" onclick={() => { spinNonce += 1; }}>
          {t('Try Again')}
        </button>
      </div>
    {:else if picks.length === 0}
      <div class="ptm-status">
        <strong>{t('No exact matches for those filters')}</strong>
        <span>{t('Try broadening your Time Budget, switching Mood to Any, or turning off Unwatched Only.')}</span>
        <button
          type="button"
          class="v-btn-ghost sm-b"
          onclick={() => { budgetId = 'any'; mood = 'any'; mediaType = 'any'; unwatched = true; }}
        >
          {t('Reset Filters')}
        </button>
      </div>
    {:else}
      <div class="ptm-cards">
        {#each picks as pick, idx (pick.key)}
          {@const masked = hideSpoilers && pick.media_type === 'tv' && !pick.completed}
          <article class="ptm-card">
            <div class="ptm-poster-wrap">
              {#if pick.poster_url}
                <img src={apiUrl(pick.poster_url)} alt={pick.title} class:blurred={masked} loading="lazy" />
              {:else}
                <div class="ptm-poster-ph">
                  {#if pick.media_type === 'tv'}<Tv size={30} />{:else}<Film size={30} />{/if}
                </div>
              {/if}
              <span class="ptm-pick-num tnum">#{idx + 1}</span>
              <span class="ptm-type-badge" class:tv={pick.media_type === 'tv'}>
                {pick.media_type === 'tv' ? t('TV') : t('MOVIE')}
              </span>
            </div>

            <div class="ptm-card-body">
              <strong class="ptm-card-title" title={pick.title}>{pick.title}</strong>

              {#if pick.media_type === 'tv' && pick.season > 0 && pick.episode > 0}
                <span class="ptm-ep-line tnum">
                  S{pad2(pick.season)}E{pad2(pick.episode)}{#if pick.episode_name && !masked} · {pick.episode_name}{/if}
                </span>
              {/if}

              <div class="ptm-meta tnum">
                {#if pick.year > 0}<span>{pick.year}</span>{/if}
                {#if pick.runtime_min > 0}<span><Clock size={11} /> {formatMins(pick.runtime_min)}</span>{/if}
                {#if pick.rating > 0}<span class="gold"><Star size={11} fill="currentColor" /> {fmtNum(pick.rating, 1)}</span>{/if}
              </div>

              {#if pick.reason}
                <span class="ptm-reason">{pick.reason}</span>
              {:else if pick.genres.length > 0}
                <span class="ptm-reason">{pick.genres.slice(0, 3).join(' · ')}</span>
              {/if}

              {#if pick.overview}
                <p class="ptm-desc">
                  {#if masked}
                    <EyeOff size={11} /> {t('Episode synopsis hidden to avoid spoilers.')}
                  {:else}
                    {pick.overview}
                  {/if}
                </p>
              {/if}

              <button
                type="button"
                class="ptm-watch-btn"
                onclick={() => { onPlayPick?.(pick); onClose?.(); }}
              >
                {#if pick.can_stream && !pick.rel_path}
                  <Zap size={15} />
                {:else}
                  <Play size={15} fill="currentColor" />
                {/if}
                <span>{t('Watch Now')}</span>
              </button>
            </div>
          </article>
        {/each}
      </div>
    {/if}
  </div>
</div>

<style>
  .ptm-backdrop {
    position: fixed; inset: 0; z-index: 230;
    background: rgba(4, 7, 16, 0.82); backdrop-filter: blur(10px);
    display: flex; align-items: center; justify-content: center; padding: 16px;
  }
  .ptm-dialog {
    width: min(980px, 100%); max-height: 92dvh; overflow-y: auto;
    border-radius: 18px; padding: 20px 22px;
    background: linear-gradient(160deg, rgba(15, 23, 42, 0.98), rgba(9, 14, 28, 0.99));
    border: 1px solid rgba(129, 140, 248, 0.28);
    box-shadow: 0 26px 68px rgba(0, 0, 0, 0.65);
    display: flex; flex-direction: column; gap: 16px;
  }
  .ptm-head { display: flex; justify-content: space-between; align-items: center; gap: 12px; flex-wrap: wrap; }
  .ptm-head-l { display: flex; align-items: center; gap: 12px; }
  .ptm-head-l h3 { margin: 2px 0 0; font-size: 1.2rem; color: #f8fafc; }
  .ptm-icon {
    width: 38px; height: 38px; border-radius: 11px; display: grid; place-items: center;
    background: linear-gradient(135deg, rgba(99, 102, 241, 0.28), rgba(236, 72, 153, 0.22));
    border: 1px solid rgba(165, 180, 252, 0.35); color: #e0e7ff;
  }
  .ptm-head-r { display: flex; align-items: center; gap: 8px; }
  .ptm-close {
    width: 34px; height: 34px; border-radius: 9px; border: 1px solid rgba(148, 163, 184, 0.24);
    background: rgba(15, 23, 42, 0.75); color: #e2e8f0; display: grid; place-items: center; cursor: pointer;
  }

  :global(.ptm-spin) { animation: ptmRot 0.8s linear infinite; }
  @keyframes ptmRot { to { transform: rotate(360deg); } }

  .ptm-filters {
    display: flex; flex-direction: column; gap: 10px; padding: 12px 14px;
    border-radius: 13px; background: rgba(15, 23, 42, 0.62); border: 1px solid rgba(148, 163, 184, 0.14);
  }
  .ptm-filter-row { display: flex; align-items: center; gap: 10px; flex-wrap: wrap; }
  .ptm-flbl {
    min-width: 88px; font-size: 0.73rem; font-weight: 700; text-transform: uppercase;
    letter-spacing: 0.05em; color: #94a3b8;
  }
  .ptm-pills { display: flex; align-items: center; gap: 6px; flex-wrap: wrap; flex: 1; }
  .ptm-pill {
    display: inline-flex; align-items: center; gap: 5px; height: 31px; padding: 0 12px;
    border-radius: 999px; border: 1px solid rgba(148, 163, 184, 0.22);
    background: rgba(30, 41, 59, 0.65); color: #cbd5e1;
    font-size: 0.79rem; font-weight: 600; cursor: pointer; transition: all 0.14s ease;
  }
  .ptm-pill:hover { border-color: rgba(129, 140, 248, 0.55); color: #fff; }
  .ptm-pill.active {
    background: linear-gradient(135deg, rgba(99, 102, 241, 0.42), rgba(59, 130, 246, 0.36));
    border-color: rgba(165, 180, 252, 0.75); color: #fff;
  }
  .ptm-pill.unwatched.active {
    background: rgba(16, 185, 129, 0.24); border-color: rgba(52, 211, 153, 0.65); color: #a7f3d0;
  }

  .ptm-status {
    min-height: 210px; display: flex; flex-direction: column; align-items: center; justify-content: center;
    gap: 10px; text-align: center; padding: 26px; border-radius: 13px;
    background: rgba(15, 23, 42, 0.5); border: 1px dashed rgba(148, 163, 184, 0.2); color: #94a3b8; font-size: 0.86rem;
  }
  .ptm-status strong { color: #f8fafc; font-size: 0.98rem; }
  .ptm-status.err { color: #fca5a5; border-color: rgba(239, 68, 68, 0.35); }

  .ptm-cards {
    display: grid; grid-template-columns: repeat(3, minmax(0, 1fr)); gap: 14px;
  }
  .ptm-card {
    display: flex; flex-direction: column; border-radius: 14px; overflow: hidden;
    background: rgba(20, 29, 49, 0.78); border: 1px solid rgba(148, 163, 184, 0.18);
    box-shadow: 0 12px 30px rgba(0, 0, 0, 0.35);
  }
  .ptm-poster-wrap {
    position: relative; width: 100%; aspect-ratio: 16 / 10; background: #1e293b; overflow: hidden;
  }
  .ptm-poster-wrap img { width: 100%; height: 100%; object-fit: cover; display: block; }
  .ptm-poster-wrap img.blurred { filter: blur(15px) brightness(0.7); transform: scale(1.1); }
  .ptm-poster-ph { width: 100%; height: 100%; display: grid; place-items: center; color: #64748b; }
  .ptm-pick-num {
    position: absolute; left: 9px; top: 9px; padding: 2px 8px; border-radius: 999px;
    background: rgba(99, 102, 241, 0.88); color: #fff; font-size: 0.7rem; font-weight: 800;
  }
  .ptm-type-badge {
    position: absolute; right: 9px; top: 9px; padding: 2px 8px; border-radius: 6px;
    background: rgba(15, 23, 42, 0.86); color: #fbbf24; font-size: 0.63rem; font-weight: 800;
  }
  .ptm-type-badge.tv { color: #a5b4fc; }

  .ptm-card-body {
    padding: 13px 14px 15px; display: flex; flex-direction: column; gap: 7px; flex: 1;
  }
  .ptm-card-title {
    font-size: 0.98rem; font-weight: 750; color: #f8fafc;
    overflow: hidden; text-overflow: ellipsis; white-space: nowrap;
  }
  .ptm-ep-line { font-size: 0.78rem; color: #a5b4fc; font-weight: 650; }
  .ptm-meta {
    display: flex; align-items: center; gap: 10px; flex-wrap: wrap;
    font-size: 0.76rem; color: #94a3b8; font-weight: 600;
  }
  .ptm-meta span { display: inline-flex; align-items: center; gap: 4px; }
  .ptm-meta .gold { color: #fbbf24; }
  .ptm-reason {
    font-size: 0.73rem; color: #67e8f9; font-weight: 650;
    overflow: hidden; text-overflow: ellipsis; white-space: nowrap;
  }
  .ptm-desc {
    margin: 0; font-size: 0.79rem; color: #cbd5e1; line-height: 1.45;
    display: -webkit-box; -webkit-line-clamp: 3; line-clamp: 3; -webkit-box-orient: vertical; overflow: hidden;
    flex: 1;
  }
  .ptm-watch-btn {
    margin-top: auto; width: 100%; height: 38px; border-radius: 10px; border: none;
    background: linear-gradient(135deg, #6366f1, #3b82f6); color: #fff;
    font-size: 0.85rem; font-weight: 750; cursor: pointer;
    display: inline-flex; align-items: center; justify-content: center; gap: 7px;
    box-shadow: 0 8px 20px rgba(99, 102, 241, 0.35);
  }
  .ptm-watch-btn:hover { filter: brightness(1.09); }

  @media (max-width: 860px) {
    .ptm-cards { grid-template-columns: 1fr; }
    .ptm-flbl { min-width: 100%; }
  }
</style>
