<script module>
  /**
   * Whether the theme song starts by itself once the title's details have loaded.
   *
   * @param {{ theme?: { available?: boolean, audio_url?: string } | null, auto: boolean, muted: boolean, playRequested: boolean }} s
   */
  export function themeAutoStarts({ theme, auto, muted, playRequested }) {
    return Boolean(theme?.available && theme.audio_url && auto && !muted && !playRequested);
  }

  /** Season tab a show opens on: the first numbered season, or Specials when there is nothing else. */
  export function openingSeason(seasons) {
    const list = seasons || [];
    return (list.find((s) => s.season > 0) || list[0])?.season ?? 1;
  }

  /**
   * Episode the big button plays: one in progress, else the first unwatched, else the first.
   * Specials only come up by themselves when the show has nothing else.
   */
  export function nextEpisode(episodes) {
    const all = episodes || [];
    const numbered = all.filter((e) => e.season > 0);
    const pool = numbered.length ? numbered : all;
    return all.find((e) => e.progress > 0 && !e.completed) || pool.find((e) => !e.completed) || pool[0] || null;
  }
</script>

<script>
  import { onMount, onDestroy } from 'svelte';
  import {
    ArrowLeft, Play, Zap, HardDrive, Star, Clock, Tv, Film,
    Volume2, VolumeX, CheckCircle2, Music, Calendar, Users, Download, Loader2,
    Eye, EyeOff,
  } from '@lucide/svelte';
  import { apiUrl } from '../../lib/base.js';
  import { t, fmtNum } from '../../lib/i18n.svelte.js';
  import { formatBytes, formatRuntime } from '../../lib/format.js';
  import { scrollMotion } from '../../lib/a11y.js';

  const THEME_AUTO_KEY = 'vibarr_watch_theme_auto';

  let {
    item, // movie or tv series object from PlayerView catalog
    selected = null, // currently playing local file (if any)
    canStreamOnDemand = false,
    canDownload = false,
    canPeerDownload = false,
    peerDownloads = {},
    fileKey = null,
    onBack,
    onPlayFile,
    onDownloadFile = null,
    onDownloadFromPeer = null,
    onStreamMovie,
    onStreamEpisode,
    hideSpoilers = false,
    onToggleHideSpoilers = null,
  } = $props();

  let revealedEpisodes = $state({});

  function revealEpisode(epKey, e) {
    e?.stopPropagation?.();
    revealedEpisodes = { ...revealedEpisodes, [epKey]: true };
  }

  function peerDlState(file) {
    if (!file || !fileKey) return '';
    return peerDownloads[fileKey(file)] || '';
  }

  let rootEl = $state(null);
  let showcase = $state(null);
  let loadingMeta = $state(false);
  let activeSeasonNum = $state(1);
  let seasonMetaMap = $state({}); // "S:E" -> { still_url, overview, air_date, runtime, name }
  let fetchedSeasons = new Set();

  // Theme audio state (local theme.mp3/.m4a or official 30s soundtrack preview)
  let themeAuto = $state((() => {
    try {
      const v = localStorage.getItem(THEME_AUTO_KEY);
      return v === null ? true : v === '1';
    } catch {
      return true;
    }
  })());
  let themePlaying = $state(false);
  let themeMuted = $state(false);
  let audioEl = null;
  let fadeTimer = null;
  let fetchSeq = 0;
  // Set once Play or Stream is pressed, so details that arrive later do not start the theme over the video.
  let playRequested = false;

  function pad2(n) {
    return String(n ?? 0).padStart(2, '0');
  }

  function scrollContainerToTop() {
    if (typeof window === 'undefined') return;
    let el = rootEl?.parentElement;
    while (el) {
      const style = getComputedStyle(el);
      if ((style.overflowY === 'auto' || style.overflowY === 'scroll') && el.scrollHeight > el.clientHeight) {
        el.scrollTo({ top: 0, behavior: scrollMotion() });
        return;
      }
      el = el.parentElement;
    }
    window.scrollTo({ top: 0, behavior: scrollMotion() });
  }

  function clearFade() {
    if (fadeTimer) {
      clearInterval(fadeTimer);
      fadeTimer = null;
    }
  }

  function stopThemeAudio(immediate = false) {
    clearFade();
    const a = audioEl;
    if (!a) {
      themePlaying = false;
      return;
    }
    if (immediate || a.paused || a.volume <= 0.02) {
      try {
        a.pause();
        a.currentTime = 0;
      } catch {}
      themePlaying = false;
      return;
    }
    // Gentle 220ms fade-out
    const startVol = a.volume;
    let step = 0;
    const steps = 8;
    fadeTimer = setInterval(() => {
      step++;
      const next = Math.max(0, startVol * (1 - step / steps));
      try { a.volume = next; } catch {}
      if (step >= steps) {
        clearFade();
        try {
          a.pause();
          a.currentTime = 0;
        } catch {}
        themePlaying = false;
      }
    }, 28);
  }

  function startThemeAudio(audioPath) {
    if (typeof Audio === 'undefined' || !audioPath) return;
    stopThemeAudio(true);
    const url = apiUrl(audioPath);
    const a = new Audio(url);
    a.loop = false;
    a.volume = 0;
    a.preload = 'auto';
    audioEl = a;
    a.addEventListener('ended', () => {
      themePlaying = false;
    });
    a.addEventListener('error', () => {
      themePlaying = false;
    });
    a.play()
      .then(() => {
        if (audioEl !== a) return;
        themePlaying = true;
        themeMuted = false;
        // Gentle 650ms fade-in to comfortable ambient volume (0.28)
        clearFade();
        let step = 0;
        const steps = 14;
        const targetVol = 0.28;
        fadeTimer = setInterval(() => {
          step++;
          if (audioEl !== a || a.paused) {
            clearFade();
            return;
          }
          try { a.volume = Math.min(targetVol, targetVol * (step / steps)); } catch {}
          if (step >= steps) clearFade();
        }, 45);
      })
      .catch(() => {
        // Browser autoplay policy blocked before interaction; user can click the Theme pill to play.
        themePlaying = false;
      });
  }

  function toggleThemePlayback() {
    const audioPath = showcase?.theme?.audio_url;
    if (!audioPath) return;
    if (themePlaying) {
      themeMuted = true;
      themeAuto = false;
      try { localStorage.setItem(THEME_AUTO_KEY, '0'); } catch {}
      stopThemeAudio(false);
    } else {
      themeMuted = false;
      themeAuto = true;
      try { localStorage.setItem(THEME_AUTO_KEY, '1'); } catch {}
      startThemeAudio(audioPath);
    }
  }

  async function loadSeasonStills(titleId, season) {
    if (!titleId || season < 0 || fetchedSeasons.has(season)) return;
    const seq = fetchSeq;
    try {
      const res = await fetch(`/api/v1/player/title-showcase?title_id=${encodeURIComponent(titleId)}&season=${encodeURIComponent(season)}&stills_only=1`);
      if (seq !== fetchSeq) return;
      if (res.ok) {
        const d = await res.json();
        if (seq !== fetchSeq) return;
        fetchedSeasons.add(season);
        if (d?.episode_meta && typeof d.episode_meta === 'object') {
          seasonMetaMap = { ...seasonMetaMap, ...d.episode_meta };
        }
      }
    } catch {}
  }

  async function loadShowcase(it) {
    const seq = ++fetchSeq;
    playRequested = false;
    stopThemeAudio(true);
    showcase = null;
    seasonMetaMap = {};
    fetchedSeasons = new Set();
    loadingMeta = false;
    if (!it) return;

    const firstSeason = it.media_type === 'tv' ? openingSeason(it.seasons) : 0;
    activeSeasonNum = firstSeason;

    if (!it.title_id || it.peer_id) {
      return;
    }

    // The details request always answers with a numbered season, so Specials are asked for on their own.
    if (it.media_type === 'tv' && firstSeason === 0) void loadSeasonStills(it.title_id, 0);

    loadingMeta = true;
    try {
      const qs = new URLSearchParams({ title_id: String(it.title_id) });
      if (it.media_type === 'tv' && firstSeason > 0) qs.set('season', String(firstSeason));
      const res = await fetch(`/api/v1/player/title-showcase?${qs}`);
      if (seq !== fetchSeq) return;
      if (res.ok) {
        const d = await res.json();
        if (seq !== fetchSeq) return;
        showcase = d;
        if (it.media_type === 'tv' && firstSeason > 0) {
          fetchedSeasons.add(firstSeason);
        }
        if (d?.episode_meta && typeof d.episode_meta === 'object') {
          seasonMetaMap = { ...seasonMetaMap, ...d.episode_meta };
        }
        if (themeAutoStarts({ theme: d?.theme, auto: themeAuto, muted: themeMuted, playRequested })) {
          startThemeAudio(d.theme.audio_url);
        }
      }
    } catch {
      // Non-fatal: basic library metadata is already visible.
    } finally {
      if (seq === fetchSeq) loadingMeta = false;
    }
  }

  let loadedItemKey = '';

  $effect(() => {
    const key = item?.key || '';
    if (!key) {
      loadedItemKey = '';
      return;
    }
    if (key === loadedItemKey) return;
    loadedItemKey = key;
    loadShowcase(item);
    requestAnimationFrame(scrollContainerToTop);
  });

  function selectSeason(seNum) {
    activeSeasonNum = seNum;
    if (item?.title_id && !item?.peer_id) {
      loadSeasonStills(item.title_id, seNum);
    }
  }

  const activeSeason = $derived.by(() => {
    if (item?.media_type !== 'tv') return null;
    return (item.seasons || []).find((s) => s.season === activeSeasonNum) || item.seasons?.[0] || null;
  });

  const heroEpisode = $derived(item?.media_type === 'tv' ? nextEpisode(item.episodes) : null);

  const backdropSrc = $derived(showcase?.backdrop_url || item?.poster_url || '');
  const posterSrc = $derived(showcase?.poster_url || item?.poster_url || '');
  const overviewText = $derived(showcase?.overview || item?.overview || '');
  const genres = $derived(Array.isArray(showcase?.genres) ? showcase.genres : []);
  const castList = $derived(Array.isArray(showcase?.cast) ? showcase.cast : []);
  const directors = $derived(Array.isArray(showcase?.directors) ? showcase.directors : []);

  function handlePlayFile(file) {
    playRequested = true;
    stopThemeAudio(false);
    onPlayFile?.(file);
  }

  function handleStreamMovie() {
    playRequested = true;
    stopThemeAudio(false);
    onStreamMovie?.(item);
  }

  function handleStreamEpisode(ep) {
    playRequested = true;
    stopThemeAudio(false);
    onStreamEpisode?.(item, ep);
  }

  function handleEpisodeClick(ep) {
    if (ep.hasLocal && ep.primary) {
      handlePlayFile(ep.primary);
    } else {
      handleStreamEpisode(ep);
    }
  }

  function handleBack() {
    fetchSeq++;
    stopThemeAudio(true);
    onBack?.();
  }

  function handleKeydown(e) {
    if (e.key !== 'Escape' || e.defaultPrevented) return;
    if (typeof document !== 'undefined' && document.querySelector('[role="dialog"], .cp-shell')) {
      return;
    }
    handleBack();
  }

  onMount(() => {
    scrollContainerToTop();
  });

  onDestroy(() => {
    fetchSeq++;
    stopThemeAudio(true);
    audioEl = null;
  });
</script>

<svelte:window onkeydown={handleKeydown} />

<div class="wt-show" bind:this={rootEl}>
  <!-- Full-bleed Cinematic Hero Banner -->
  <section class="wt-hero">
    {#if backdropSrc}
      <div class="wt-bg-wrap" aria-hidden="true">
        <img class="wt-bg-img" class:is-poster={!showcase?.backdrop_url} src={backdropSrc} alt="" />
        <div class="wt-bg-scrim"></div>
      </div>
    {/if}

    <div class="wt-top-bar">
      <button type="button" class="wt-back-btn" onclick={handleBack}>
        <ArrowLeft size={15} /> {t('Back to Library')}
      </button>

      {#if showcase?.theme?.available}
        <button
          type="button"
          class="wt-theme-pill"
          class:playing={themePlaying}
          onclick={toggleThemePlayback}
          title={themePlaying ? t('Mute theme music') : t('Play theme music')}
        >
          {#if themePlaying}
            <span class="eq-bars" aria-hidden="true"><span></span><span></span><span></span></span>
            <Volume2 size={14} />
          {:else}
            <Music size={14} />
          {/if}
          <span class="wt-theme-lbl">
            {#if showcase.theme.source === 'local'}
              {t('Theme Music')}
            {:else}
              {showcase.theme.track_name || t('Theme Preview')}{#if showcase.theme.artist_name} · {showcase.theme.artist_name}{/if}
            {/if}
          </span>
          {#if !themePlaying}
            <VolumeX size={13} class="wt-muted-ic" />
          {/if}
        </button>
      {/if}
    </div>

    <div class="wt-hero-content">
      <div class="wt-poster-col">
        {#if posterSrc}
          <img class="wt-poster" src={posterSrc} alt={item.title} />
        {:else}
          <div class="wt-poster-ph">
            {#if item.media_type === 'tv'}<Tv size={36} />{:else}<Film size={36} />{/if}
            <span>{item.title}</span>
          </div>
        {/if}
      </div>

      <div class="wt-info-col">
        <div class="wt-badges">
          <span class="v-pill" class:gold={item.media_type === 'movie'} class:indigo={item.media_type === 'tv'}>
            {item.media_type === 'tv' ? t('TV SERIES') : t('MOVIE')}
          </span>
          {#if item.active_stream}
            <span class="wt-deliv streaming"><Zap size={11} /> {t('Streaming Now')}</span>
          {:else if item.deliveryKind === 'downloaded'}
            <span class="wt-deliv downloaded"><HardDrive size={11} /> {t('Downloaded')}</span>
          {:else if item.deliveryKind === 'hybrid'}
            <span class="wt-deliv downloaded"><HardDrive size={11} /> {item.localEpisodeCount} {t('Downloaded')}</span>
            <span class="wt-deliv stream"><Zap size={11} /> {item.streamEpisodeCount} {t('Stream')}</span>
          {:else}
            <span class="wt-deliv stream"><Zap size={11} /> {t('Stream on Demand')}</span>
          {/if}
          {#if showcase?.status}
            <span class="v-pill slate">{showcase.status}</span>
          {/if}
        </div>

        <h2 class="wt-title">{item.title}</h2>

        {#if showcase?.tagline}
          <p class="wt-tagline">“{showcase.tagline}”</p>
        {/if}

        <div class="wt-meta-row tnum">
          {#if item.year || showcase?.year}
            <span>{item.year || showcase.year}</span>
          {/if}
          {#if showcase?.rating > 0}
            <span class="wt-rating"><Star size={13} fill="currentColor" /> {fmtNum(showcase.rating, 1)}</span>
          {/if}
          {#if showcase?.runtime_min > 0}
            <span><Clock size={12} /> {formatRuntime(showcase.runtime_min)}</span>
          {/if}
          {#if showcase?.network}
            <span>{showcase.network}</span>
          {/if}
          {#if item.media_type === 'tv'}
            <span>{item.seasons?.length || 0} {(item.seasons?.length || 0) === 1 ? t('Season') : t('Seasons')} · {item.episodeCount} {t('Episodes')}</span>
          {/if}
        </div>

        {#if genres.length > 0}
          <div class="wt-genres">
            {#each genres as g (g)}
              <span class="wt-genre-chip">{g}</span>
            {/each}
          </div>
        {/if}

        {#if overviewText}
          <p class="wt-overview">{overviewText}</p>
        {/if}

        {#if directors.length > 0}
          <p class="wt-creators">
            <span>{item.media_type === 'tv' ? t('Created by') : t('Directed by')}</span>
            <strong>{directors.slice(0, 3).map((d) => d.name).join(', ')}</strong>
          </p>
        {/if}

        <div class="wt-cta-row">
          {#if item.media_type === 'tv'}
            {#if heroEpisode}
              {@const heroPeerDl = peerDlState(heroEpisode.primary)}
              <button
                type="button"
                class="wt-cta-primary"
                class:stream={!heroEpisode.hasLocal}
                onclick={() => handleEpisodeClick(heroEpisode)}
              >
                {#if heroEpisode.hasLocal}
                  <Play size={16} fill="currentColor" />
                  <span>{heroEpisode.progress > 0 ? t('Resume') : t('Play')} S{pad2(heroEpisode.season)}E{pad2(heroEpisode.episode)}</span>
                {:else}
                  <Zap size={16} />
                  <span>{t('Stream')} S{pad2(heroEpisode.season)}E{pad2(heroEpisode.episode)}</span>
                {/if}
              </button>
              {#if canDownload && heroEpisode.hasLocal && heroEpisode.primary && !item.peer_id && onDownloadFile}
                <button type="button" class="v-btn-ghost wt-cta-sec" onclick={() => onDownloadFile?.(heroEpisode.primary)}>
                  <Download size={14} /> {t('Download')}
                </button>
              {:else if canPeerDownload && heroEpisode.hasLocal && heroEpisode.primary && item.peer_id && onDownloadFromPeer}
                <button
                  type="button"
                  class="v-btn-ghost wt-cta-sec"
                  class:done={heroPeerDl === 'done'}
                  disabled={heroPeerDl === 'downloading'}
                  title={t('Downloads to your primary TV folder')}
                  onclick={() => onDownloadFromPeer?.(item, heroEpisode.primary)}
                >
                  {#if heroPeerDl === 'downloading'}
                    <Loader2 size={14} class="wt-spin" /> {t('Downloading…')}
                  {:else if heroPeerDl === 'done'}
                    <CheckCircle2 size={14} /> {t('Downloaded to Server')}
                  {:else}
                    <Download size={14} /> {t('Download to Server')}
                  {/if}
                </button>
              {/if}
            {/if}
          {:else}
            {#if item.hasLocal && item.primary}
              {@const moviePeerDl = peerDlState(item.primary)}
              <button type="button" class="wt-cta-primary" onclick={() => handlePlayFile(item.primary)}>
                <Play size={16} fill="currentColor" />
                <span>{item.progress > 0 && !item.completed ? t('Resume Movie') : t('Play Movie')}</span>
              </button>
              {#if canDownload && !item.peer_id && onDownloadFile}
                <button type="button" class="v-btn-ghost wt-cta-sec" onclick={() => onDownloadFile?.(item.primary)}>
                  <Download size={14} /> {t('Download')}
                </button>
              {:else if canPeerDownload && item.peer_id && onDownloadFromPeer}
                <button
                  type="button"
                  class="v-btn-ghost wt-cta-sec"
                  class:done={moviePeerDl === 'done'}
                  disabled={moviePeerDl === 'downloading'}
                  title={t('Downloads to your primary Movies folder')}
                  onclick={() => onDownloadFromPeer?.(item, item.primary)}
                >
                  {#if moviePeerDl === 'downloading'}
                    <Loader2 size={14} class="wt-spin" /> {t('Downloading…')}
                  {:else if moviePeerDl === 'done'}
                    <CheckCircle2 size={14} /> {t('Downloaded to Server')}
                  {:else}
                    <Download size={14} /> {t('Download to Server')}
                  {/if}
                </button>
              {/if}
              {#if canStreamOnDemand && item.title_id && !item.peer_id}
                <button type="button" class="v-btn-ghost wt-cta-sec" onclick={handleStreamMovie}>
                  <Zap size={14} /> {t('Stream on Demand')}
                </button>
              {/if}
            {:else}
              <button type="button" class="wt-cta-primary stream" onclick={handleStreamMovie}>
                <Zap size={16} /> <span>{t('Stream Movie')}</span>
              </button>
            {/if}
          {/if}
        </div>

        {#if item.media_type === 'movie' && item.variants?.length > 1}
          <div class="wt-versions">
            <span class="wt-ver-lbl">{t('Available Files')}:</span>
            {#each item.variants as v (v.rel_path + ':' + (v.root_id || ''))}
              <button type="button" class="wt-ver-btn tnum" onclick={() => handlePlayFile(v)}>
                <HardDrive size={11} /> {v.variant || 'Original'} · {v.ext.toUpperCase()} · {formatBytes(v.size_bytes)}
              </button>
            {/each}
          </div>
        {/if}
      </div>
    </div>
  </section>

  <!-- TV Seasons & Rich Episode Grid -->
  {#if item.media_type === 'tv'}
    <section class="v-card wt-episodes-sec">
      <div class="wt-sec-head">
        <div class="wt-season-tabs" role="tablist" aria-label={t('Seasons')}>
          {#each item.seasons || [] as se (se.season)}
            <button
              type="button"
              role="tab"
              aria-selected={activeSeason?.season === se.season}
              class="wt-se-tab"
              class:active={activeSeason?.season === se.season}
              onclick={() => selectSeason(se.season)}
            >
              {se.season === 0 ? t('Specials') : `${t('Season')} ${se.season}`}
              <span class="wt-se-cnt tnum">{se.episodes.length}</span>
            </button>
          {/each}
        </div>
        <div class="wt-sec-right">
          {#if loadingMeta}
            <span class="wt-loading-hint">{t('Loading episode artwork…')}</span>
          {/if}
          {#if onToggleHideSpoilers}
            <button
              type="button"
              class="wt-spoiler-toggle"
              class:active={hideSpoilers}
              aria-pressed={hideSpoilers}
              onclick={() => onToggleHideSpoilers(!hideSpoilers)}
              title={t('Blur unwatched episode thumbnails and mask synopses until clicked')}
            >
              {#if hideSpoilers}<EyeOff size={13} />{:else}<Eye size={13} />{/if}
              <span>{t('Anti-Spoiler')}</span>
            </button>
          {/if}
        </div>
      </div>

      {#if activeSeason && activeSeason.episodes.length > 0}
        <div class="wt-ep-grid">
          {#each activeSeason.episodes as ep (ep.key)}
            {@const em = seasonMetaMap[`${ep.season}:${ep.episode}`]}
            {@const stillSrc = em?.still_url || showcase?.backdrop_url || ''}
            {@const epOverview = em?.overview || ''}
            {@const epRuntime = em?.runtime || 0}
            {@const epAir = em?.air_date || ''}
            {@const spoilerMasked = Boolean(hideSpoilers && !ep.completed && !revealedEpisodes[ep.key])}
            {@const showLocalDl = Boolean(canDownload && ep.hasLocal && ep.primary && !item.peer_id && onDownloadFile)}
            {@const showPeerDl = Boolean(canPeerDownload && ep.hasLocal && ep.primary && item.peer_id && onDownloadFromPeer)}
            {@const epPeerDl = peerDlState(ep.primary)}
            <div
              class="wt-ep-card"
              class:stream-card={!ep.hasLocal}
              class:playing={(ep.hasLocal && selected && ep.variants.some((v) => v.rel_path === selected.rel_path && (v.root_id || '') === (selected.root_id || ''))) || ep.active_stream}
            >
              <button
                type="button"
                class="wt-ep-main"
                onclick={() => handleEpisodeClick(ep)}
              >
                <div class="wt-ep-thumb" class:spoiler-masked={spoilerMasked}>
                  {#if stillSrc}
                    <img src={stillSrc} alt="" loading="lazy" class:is-fallback={!em?.still_url} />
                  {:else}
                    <div class="wt-ep-thumb-ph">
                      <Tv size={22} />
                      <span class="tnum">S{pad2(ep.season)}E{pad2(ep.episode)}</span>
                    </div>
                  {/if}
                  <span class="wt-ep-num tnum">E{ep.episode}</span>
                  {#if spoilerMasked}
                    <span class="wt-ep-spoiler-tag"><EyeOff size={10} /> {t('Spoiler Hidden')}</span>
                  {/if}
                  {#if ep.hasLocal}
                    <span class="wt-ep-badge downloaded"><HardDrive size={10} /> {t('Downloaded')}</span>
                  {:else}
                    <span class="wt-ep-badge stream"><Zap size={10} /> {ep.active_stream ? t('Streaming') : t('Stream')}</span>
                  {/if}
                  <div class="wt-ep-play-ov">
                    <span class="wt-ep-play-dot" class:stream={!ep.hasLocal}>
                      {#if ep.hasLocal}<Play size={18} fill="currentColor" />{:else}<Zap size={18} />{/if}
                    </span>
                  </div>
                  {#if ep.progress > 0 && !ep.completed}
                    <div class="wt-ep-prog"><span style="width: {ep.progress}%"></span></div>
                  {/if}
                </div>

                <div class="wt-ep-body">
                  <div class="wt-ep-head-row">
                    <strong title={ep.name}>{ep.name}</strong>
                    {#if ep.completed}
                      <CheckCircle2 size={14} class="wt-done-ic" />
                    {/if}
                  </div>

                  <div class="wt-ep-meta tnum">
                    {#if epAir}<span><Calendar size={10} /> {epAir}</span>{/if}
                    {#if epRuntime > 0}<span>{formatRuntime(epRuntime)}</span>{/if}
                    {#if ep.hasLocal && ep.primary}
                      <span>{ep.primary.ext.toUpperCase()} · {formatBytes(ep.primary.size_bytes)}</span>
                    {:else if ep.source_count > 0}
                      <span class="cyan-txt">{ep.source_count} {ep.source_count === 1 ? t('source') : t('sources')}</span>
                    {:else}
                      <span class="cyan-txt">{t('Click to stream')}</span>
                    {/if}
                  </div>

                  {#if epOverview}
                    <p class="wt-ep-desc" class:masked={spoilerMasked}>
                      {spoilerMasked ? t('Synopsis hidden to prevent spoilers.') : epOverview}
                    </p>
                  {/if}
                </div>
              </button>

              {#if spoilerMasked || showLocalDl || showPeerDl}
                <div class="wt-ep-actions">
                  {#if spoilerMasked}
                    <button
                      type="button"
                      class="wt-ep-dl-btn"
                      onclick={(e) => revealEpisode(ep.key, e)}
                    >
                      <Eye size={12} /> <span>{t('Reveal')}</span>
                    </button>
                  {/if}
                  {#if showLocalDl}
                    <button
                      type="button"
                      class="wt-ep-dl-btn"
                      aria-label="{t('Download')} S{pad2(ep.season)}E{pad2(ep.episode)}"
                      title={t('Download')}
                      onclick={() => onDownloadFile?.(ep.primary)}
                    >
                      <Download size={13} /> <span>{t('Download')}</span>
                    </button>
                  {:else if showPeerDl}
                    <button
                      type="button"
                      class="wt-ep-dl-btn"
                      class:done={epPeerDl === 'done'}
                      disabled={epPeerDl === 'downloading'}
                      aria-label="{t('Download to Server')} S{pad2(ep.season)}E{pad2(ep.episode)}"
                      title={t('Downloads to your primary TV folder')}
                      onclick={() => onDownloadFromPeer?.(item, ep.primary)}
                    >
                      {#if epPeerDl === 'downloading'}
                        <Loader2 size={13} class="wt-spin" /> <span>{t('Downloading…')}</span>
                      {:else if epPeerDl === 'done'}
                        <CheckCircle2 size={13} /> <span>{t('Downloaded')}</span>
                      {:else}
                        <Download size={13} /> <span>{t('Download to Server')}</span>
                      {/if}
                    </button>
                  {/if}
                </div>
              {/if}
            </div>
          {/each}
        </div>
      {:else}
        <p class="wt-empty-msg">{t('No episodes synced for this show yet. Open TV Shows → Sync TMDB to populate its episode list.')}</p>
      {/if}
    </section>
  {/if}

  <!-- Cast Strip (portrait rail) -->
  {#if castList.length > 0}
    <section class="v-card wt-cast-sec">
      <div class="wt-cast-head">
        <Users size={15} />
        <h3>{t('Cast')}</h3>
      </div>
      <div class="wt-cast-rail">
        {#each castList as person (person.id)}
          <div class="wt-cast-card">
            <div class="wt-cast-avatar">
              {#if person.profile_url}
                <img src={person.profile_url} alt={person.name} loading="lazy" />
              {:else}
                <span>{(person.name || '?').slice(0, 1)}</span>
              {/if}
            </div>
            <strong title={person.name}>{person.name}</strong>
            {#if person.role}
              <span title={person.role}>{person.role}</span>
            {/if}
          </div>
        {/each}
      </div>
    </section>
  {/if}
</div>

<style>
  .wt-show { display: flex; flex-direction: column; gap: 18px; width: 100%; }

  .wt-hero {
    position: relative; overflow: hidden; border-radius: 18px;
    border: 1px solid rgba(148, 163, 184, 0.18);
    background: linear-gradient(155deg, rgba(15, 23, 42, 0.96), rgba(8, 13, 25, 0.98));
    box-shadow: 0 22px 54px rgba(0, 0, 0, 0.5);
    padding: 18px 24px 26px;
    display: flex; flex-direction: column; gap: 20px;
  }
  .wt-bg-wrap { position: absolute; inset: 0; pointer-events: none; overflow: hidden; }
  .wt-bg-img {
    width: 100%; height: 100%; object-fit: cover; object-position: center 22%;
    opacity: 0.34; transform: scale(1.03);
  }
  .wt-bg-img.is-poster { filter: blur(22px) saturate(1.25); opacity: 0.28; transform: scale(1.15); }
  .wt-bg-scrim {
    position: absolute; inset: 0;
    background:
      linear-gradient(90deg, rgba(7, 11, 22, 0.94) 0%, rgba(7, 11, 22, 0.78) 52%, rgba(7, 11, 22, 0.58) 100%),
      linear-gradient(180deg, rgba(7, 11, 22, 0.45) 0%, rgba(7, 11, 22, 0.95) 100%);
  }

  .wt-top-bar {
    position: relative; z-index: 2;
    display: flex; justify-content: space-between; align-items: center; gap: 12px; flex-wrap: wrap;
  }
  .wt-back-btn {
    display: inline-flex; align-items: center; gap: 7px; height: 34px; padding: 0 13px;
    border-radius: 999px; border: 1px solid rgba(148, 163, 184, 0.28);
    background: rgba(15, 23, 42, 0.72); backdrop-filter: blur(10px);
    color: #f8fafc; font-size: 0.8rem; font-weight: 650; cursor: pointer;
    transition: border-color 0.15s ease, background 0.15s ease;
  }
  .wt-back-btn:hover { border-color: rgba(129, 140, 248, 0.65); background: rgba(30, 41, 59, 0.85); }

  .wt-theme-pill {
    display: inline-flex; align-items: center; gap: 7px; height: 34px; padding: 0 13px;
    border-radius: 999px; border: 1px solid rgba(148, 163, 184, 0.26);
    background: rgba(15, 23, 42, 0.76); backdrop-filter: blur(10px);
    color: #cbd5e1; font-size: 0.76rem; font-weight: 600; cursor: pointer;
    max-width: min(340px, 100%);
    transition: all 0.16s ease;
  }
  .wt-theme-pill:hover { border-color: rgba(129, 140, 248, 0.6); color: #fff; }
  .wt-theme-pill.playing {
    border-color: rgba(56, 189, 248, 0.65);
    background: rgba(14, 116, 144, 0.34);
    color: #e0f2fe;
    box-shadow: 0 0 18px rgba(34, 211, 238, 0.22);
  }
  .wt-theme-lbl { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
  :global(.wt-muted-ic) { opacity: 0.6; flex-shrink: 0; }

  .eq-bars { display: inline-flex; align-items: flex-end; gap: 2px; height: 12px; }
  .eq-bars span {
    width: 2.5px; border-radius: 2px; background: #38bdf8;
    animation: wt-eq 0.9s ease-in-out infinite;
  }
  .eq-bars span:nth-child(1) { height: 5px; animation-delay: 0s; }
  .eq-bars span:nth-child(2) { height: 11px; animation-delay: 0.2s; }
  .eq-bars span:nth-child(3) { height: 7px; animation-delay: 0.4s; }
  @keyframes wt-eq {
    0%, 100% { transform: scaleY(0.45); }
    50% { transform: scaleY(1); }
  }

  .wt-hero-content {
    position: relative; z-index: 2;
    display: grid; grid-template-columns: 188px minmax(0, 1fr); gap: 24px; align-items: start;
  }
  .wt-poster-col { width: 188px; }
  .wt-poster {
    width: 100%; aspect-ratio: 2 / 3; object-fit: cover; border-radius: 13px; display: block;
    border: 1px solid rgba(255, 255, 255, 0.14);
    box-shadow: 0 16px 38px rgba(0, 0, 0, 0.55);
  }
  .wt-poster-ph {
    width: 100%; aspect-ratio: 2 / 3; border-radius: 13px;
    background: linear-gradient(160deg, rgba(30, 41, 59, 0.92), rgba(15, 23, 42, 0.96));
    border: 1px solid rgba(148, 163, 184, 0.2);
    display: flex; flex-direction: column; align-items: center; justify-content: center;
    gap: 10px; padding: 14px; text-align: center; color: #94a3b8; font-weight: 650;
  }

  .wt-info-col { display: flex; flex-direction: column; gap: 11px; min-width: 0; }
  .wt-badges { display: flex; align-items: center; gap: 7px; flex-wrap: wrap; }
  .wt-deliv {
    display: inline-flex; align-items: center; gap: 5px; padding: 3px 9px; border-radius: 999px;
    font-size: 0.7rem; font-weight: 750; letter-spacing: 0.02em;
  }
  .wt-deliv.downloaded { background: rgba(16, 185, 129, 0.18); color: #6ee7b7; border: 1px solid rgba(16, 185, 129, 0.42); }
  .wt-deliv.stream { background: rgba(6, 182, 212, 0.18); color: #67e8f9; border: 1px solid rgba(34, 211, 238, 0.45); }
  .wt-deliv.streaming { background: rgba(8, 145, 178, 0.92); color: #fff; border: 1px solid rgba(103, 232, 249, 0.8); }

  .wt-title { margin: 0; font-size: clamp(1.45rem, 2.6vw, 2.2rem); font-weight: 850; color: #f8fafc; line-height: 1.15; letter-spacing: -0.02em; }
  .wt-tagline { margin: -4px 0 0; font-size: 0.92rem; font-style: italic; color: #94a3b8; }
  .wt-meta-row {
    display: flex; align-items: center; gap: 14px; flex-wrap: wrap;
    font-size: 0.84rem; color: #cbd5e1; font-weight: 600;
  }
  .wt-meta-row span { display: inline-flex; align-items: center; gap: 4px; }
  .wt-rating { color: #fbbf24; font-weight: 750; }
  .wt-genres { display: flex; align-items: center; gap: 6px; flex-wrap: wrap; }
  .wt-genre-chip {
    padding: 3px 9px; border-radius: 999px; font-size: 0.72rem; font-weight: 600;
    background: rgba(148, 163, 184, 0.14); color: #e2e8f0; border: 1px solid rgba(148, 163, 184, 0.2);
  }
  .wt-overview { margin: 2px 0 0; font-size: 0.9rem; color: #cbd5e1; line-height: 1.55; max-width: 78ch; }
  .wt-creators { margin: 0; font-size: 0.8rem; color: #94a3b8; display: flex; gap: 6px; flex-wrap: wrap; }
  .wt-creators strong { color: #e2e8f0; font-weight: 650; }

  .wt-cta-row { display: flex; align-items: center; gap: 10px; flex-wrap: wrap; margin-top: 6px; }
  .wt-cta-primary {
    display: inline-flex; align-items: center; gap: 9px; height: 42px; padding: 0 20px;
    border-radius: 11px; border: none; cursor: pointer;
    background: linear-gradient(135deg, #6366f1 0%, #3b82f6 100%);
    color: #fff; font-size: 0.9rem; font-weight: 750;
    box-shadow: 0 10px 26px rgba(99, 102, 241, 0.42);
    transition: transform 0.14s ease, filter 0.14s ease;
  }
  .wt-cta-primary.stream {
    background: linear-gradient(135deg, #06b6d4 0%, #6366f1 100%);
    box-shadow: 0 10px 26px rgba(6, 182, 212, 0.38);
  }
  .wt-cta-primary:hover { transform: translateY(-1px); filter: brightness(1.08); }
  .wt-cta-sec { height: 42px; padding: 0 16px; border-radius: 11px; font-size: 0.84rem; }
  .wt-cta-sec.done { border-color: rgba(52, 211, 153, 0.5); color: #6ee7b7; }
  :global(.wt-spin) { animation: wtSpin 0.9s linear infinite; }
  @keyframes wtSpin { from { transform: rotate(0deg); } to { transform: rotate(360deg); } }

  .wt-versions { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; margin-top: 4px; }
  .wt-ver-lbl { font-size: 0.76rem; color: #94a3b8; font-weight: 600; }
  .wt-ver-btn {
    display: inline-flex; align-items: center; gap: 5px; padding: 4px 10px; border-radius: 8px;
    background: rgba(15, 23, 42, 0.72); border: 1px solid rgba(148, 163, 184, 0.24);
    color: #cbd5e1; font-size: 0.74rem; font-weight: 600; cursor: pointer;
  }
  .wt-ver-btn:hover { border-color: rgba(129, 140, 248, 0.6); color: #fff; }

  /* Episodes Section */
  .wt-episodes-sec { display: flex; flex-direction: column; gap: 16px; }
  .wt-sec-head { display: flex; justify-content: space-between; align-items: center; gap: 12px; flex-wrap: wrap; }
  .wt-season-tabs { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
  .wt-se-tab {
    display: inline-flex; align-items: center; gap: 7px; height: 34px; padding: 0 14px;
    border-radius: 10px; border: 1px solid var(--stroke);
    background: rgba(15, 23, 42, 0.7); color: #cbd5e1; font-size: 0.82rem; font-weight: 650;
    cursor: pointer; transition: all 0.14s ease;
  }
  .wt-se-tab:hover { border-color: rgba(129, 140, 248, 0.5); color: #fff; }
  .wt-se-tab.active { background: rgba(99, 102, 241, 0.24); border-color: #6366f1; color: #fff; }
  .wt-se-cnt {
    font-size: 0.7rem; padding: 1px 6px; border-radius: 999px;
    background: rgba(148, 163, 184, 0.16); color: #cbd5e1;
  }
  .wt-sec-right { display: flex; align-items: center; gap: 10px; flex-wrap: wrap; }
  .wt-spoiler-toggle {
    display: inline-flex; align-items: center; gap: 6px; height: 32px; padding: 0 12px;
    border-radius: 999px; border: 1px solid rgba(148, 163, 184, 0.24);
    background: rgba(15, 23, 42, 0.72); color: #cbd5e1; font-size: 0.78rem; font-weight: 650;
    cursor: pointer; transition: all 0.14s ease;
  }
  .wt-spoiler-toggle:hover { border-color: rgba(129, 140, 248, 0.55); color: #fff; }
  .wt-spoiler-toggle.active {
    background: rgba(99, 102, 241, 0.24); border-color: #6366f1; color: #e0e7ff;
  }
  .wt-ep-thumb.spoiler-masked img {
    filter: blur(16px) brightness(0.62); transform: scale(1.1);
  }
  .wt-ep-spoiler-tag {
    position: absolute; left: 8px; bottom: 8px; z-index: 2;
    display: inline-flex; align-items: center; gap: 4px; padding: 2px 7px;
    border-radius: 6px; background: rgba(15, 23, 42, 0.88);
    border: 1px solid rgba(148, 163, 184, 0.3); color: #cbd5e1;
    font-size: 0.64rem; font-weight: 700;
  }
  .wt-ep-desc.masked { font-style: italic; color: #64748b; }
  .wt-loading-hint { font-size: 0.76rem; color: var(--muted); }
  .wt-empty-msg { margin: 0; font-size: 0.85rem; color: var(--muted); }

  .wt-ep-grid {
    display: grid;
    grid-template-columns: repeat(auto-fill, minmax(min(276px, 100%), 1fr));
    gap: 16px;
  }
  .wt-ep-card {
    display: flex; flex-direction: column; padding: 0; overflow: hidden;
    border-radius: 13px; border: 1px solid rgba(148, 163, 184, 0.16);
    background: rgba(15, 23, 42, 0.76); color: var(--text);
    transition: transform 0.16s ease, border-color 0.16s ease, box-shadow 0.16s ease;
  }
  .wt-ep-card:hover {
    transform: translateY(-3px);
    border-color: rgba(129, 140, 248, 0.55);
    box-shadow: 0 14px 30px rgba(0, 0, 0, 0.42);
  }
  .wt-ep-card.stream-card:hover { border-color: rgba(34, 211, 238, 0.62); }
  .wt-ep-card.playing { border-color: #34d399; box-shadow: 0 0 0 1px rgba(52, 211, 153, 0.45); }
  .wt-ep-main {
    display: flex; flex-direction: column; flex: 1; width: 100%; text-align: left;
    padding: 0; border: none; background: transparent; color: inherit; cursor: pointer;
  }
  .wt-ep-actions {
    display: flex; justify-content: flex-end; align-items: center; gap: 6px;
    padding: 0 11px 10px;
  }
  .wt-ep-dl-btn {
    display: inline-flex; align-items: center; gap: 5px; height: 28px; padding: 0 10px;
    border-radius: 8px; border: 1px solid rgba(148, 163, 184, 0.24);
    background: rgba(15, 23, 42, 0.8); color: #cbd5e1;
    font-size: 0.72rem; font-weight: 650; cursor: pointer;
    transition: border-color 0.14s ease, color 0.14s ease, background 0.14s ease;
  }
  .wt-ep-dl-btn:hover:not(:disabled) { border-color: rgba(129, 140, 248, 0.6); color: #fff; background: rgba(30, 41, 59, 0.9); }
  .wt-ep-dl-btn.done { border-color: rgba(52, 211, 153, 0.45); color: #6ee7b7; }
  .wt-ep-dl-btn:disabled { opacity: 0.7; cursor: wait; }

  .wt-ep-thumb {
    position: relative; width: 100%; aspect-ratio: 16 / 9; overflow: hidden;
    background: linear-gradient(145deg, #1e293b, #0f172a);
  }
  .wt-ep-thumb img { width: 100%; height: 100%; object-fit: cover; display: block; transition: transform 0.3s ease; }
  .wt-ep-thumb img.is-fallback { filter: brightness(0.68) saturate(1.1); }
  .wt-ep-card:hover .wt-ep-thumb img { transform: scale(1.04); }
  .wt-ep-thumb-ph {
    width: 100%; height: 100%; display: flex; flex-direction: column; align-items: center; justify-content: center;
    gap: 6px; color: #94a3b8; font-size: 0.78rem; font-weight: 750;
  }
  .wt-ep-num {
    position: absolute; left: 8px; top: 8px; padding: 2px 7px; border-radius: 6px;
    background: rgba(6, 10, 22, 0.84); backdrop-filter: blur(6px);
    color: #e2e8f0; font-size: 0.68rem; font-weight: 800; border: 1px solid rgba(148, 163, 184, 0.22);
  }
  .wt-ep-badge {
    position: absolute; right: 8px; top: 8px; display: inline-flex; align-items: center; gap: 4px;
    padding: 2px 7px; border-radius: 6px; font-size: 0.64rem; font-weight: 750;
    background: rgba(6, 10, 22, 0.86); backdrop-filter: blur(6px);
  }
  .wt-ep-badge.downloaded { color: #6ee7b7; border: 1px solid rgba(16, 185, 129, 0.45); }
  .wt-ep-badge.stream { color: #67e8f9; border: 1px solid rgba(34, 211, 238, 0.48); }

  .wt-ep-play-ov {
    position: absolute; inset: 0; display: grid; place-items: center;
    background: rgba(5, 9, 20, 0.45); opacity: 0; transition: opacity 0.16s ease;
  }
  .wt-ep-card:hover .wt-ep-play-ov, .wt-ep-main:focus-visible .wt-ep-play-ov { opacity: 1; }
  .wt-ep-play-dot {
    width: 44px; height: 44px; border-radius: 50%; display: grid; place-items: center;
    background: linear-gradient(135deg, #6366f1, #3b82f6); color: #fff;
    box-shadow: 0 8px 22px rgba(0, 0, 0, 0.5); padding-left: 2px;
  }
  .wt-ep-play-dot.stream {
    background: linear-gradient(135deg, #06b6d4, #6366f1); padding-left: 0;
  }
  .wt-ep-prog { position: absolute; left: 0; right: 0; bottom: 0; height: 4px; background: rgba(15, 23, 42, 0.8); }
  .wt-ep-prog span { display: block; height: 100%; background: #34d399; }

  .wt-ep-body { padding: 11px 13px 13px; display: flex; flex-direction: column; gap: 5px; flex: 1; }
  .wt-ep-head-row { display: flex; align-items: center; justify-content: space-between; gap: 6px; }
  .wt-ep-head-row strong {
    font-size: 0.88rem; font-weight: 700; color: #f8fafc;
    white-space: nowrap; overflow: hidden; text-overflow: ellipsis;
  }
  :global(.wt-done-ic) { color: #34d399; flex-shrink: 0; }
  .wt-ep-meta {
    display: flex; align-items: center; gap: 9px; flex-wrap: wrap;
    font-size: 0.72rem; color: #94a3b8;
  }
  .wt-ep-meta span { display: inline-flex; align-items: center; gap: 3px; }
  .cyan-txt { color: #67e8f9; font-weight: 650; }
  .wt-ep-desc {
    margin: 2px 0 0; font-size: 0.77rem; color: #94a3b8; line-height: 1.42;
    display: -webkit-box; -webkit-line-clamp: 2; line-clamp: 2; -webkit-box-orient: vertical; overflow: hidden;
  }

  /* Cast Strip */
  .wt-cast-sec { display: flex; flex-direction: column; gap: 12px; }
  .wt-cast-head { display: flex; align-items: center; gap: 8px; color: #cbd5e1; }
  .wt-cast-head h3 { margin: 0; font-size: 0.96rem; font-weight: 750; color: #f8fafc; }
  .wt-cast-rail {
    display: flex; gap: 14px; overflow-x: auto; padding-bottom: 6px;
    scrollbar-width: thin;
  }
  .wt-cast-card {
    flex: 0 0 96px; display: flex; flex-direction: column; align-items: center; text-align: center; gap: 5px;
  }
  .wt-cast-avatar {
    width: 72px; height: 72px; border-radius: 50%; overflow: hidden;
    background: rgba(30, 41, 59, 0.9); border: 1px solid rgba(148, 163, 184, 0.24);
    display: grid; place-items: center; color: #94a3b8; font-weight: 800; font-size: 1.2rem;
  }
  .wt-cast-avatar img { width: 100%; height: 100%; object-fit: cover; }
  .wt-cast-card strong {
    font-size: 0.76rem; font-weight: 700; color: #f1f5f9; width: 100%;
    white-space: nowrap; overflow: hidden; text-overflow: ellipsis;
  }
  .wt-cast-card span {
    font-size: 0.69rem; color: #94a3b8; width: 100%;
    white-space: nowrap; overflow: hidden; text-overflow: ellipsis;
  }

  @media (max-width: 720px) {
    .wt-show { gap: 12px; }
    .wt-hero { padding: 12px 14px 16px; gap: 14px; border-radius: 14px; }
    .wt-hero-content {
      grid-template-columns: 92px minmax(0, 1fr);
      gap: 12px;
      align-items: start;
    }
    .wt-poster-col { width: 92px; }
    .wt-poster, .wt-poster-ph { border-radius: 10px; }
    .wt-info-col { gap: 7px; }
    .wt-title { font-size: 1.24rem; line-height: 1.18; }
    .wt-tagline { font-size: 0.8rem; }
    .wt-meta-row { gap: 8px; font-size: 0.76rem; }
    .wt-overview {
      font-size: 0.82rem;
      line-height: 1.45;
      display: -webkit-box;
      -webkit-line-clamp: 3;
      line-clamp: 3;
      -webkit-box-orient: vertical;
      overflow: hidden;
    }
    .wt-cta-row {
      width: 100%;
      margin-top: 4px;
    }
    .wt-cta-primary {
      width: 100%;
      justify-content: center;
      height: 44px;
      font-size: 0.92rem;
    }
    .wt-cta-sec {
      width: 100%;
      justify-content: center;
      height: 40px;
    }
    .wt-episodes-sec { padding: 12px; gap: 12px; }
    .wt-season-tabs {
      flex-wrap: nowrap;
      overflow-x: auto;
      max-width: 100%;
      padding-bottom: 4px;
      scrollbar-width: none;
    }
    .wt-season-tabs::-webkit-scrollbar { display: none; }
    .wt-se-tab { flex-shrink: 0; height: 34px; padding: 0 12px; font-size: 0.78rem; }
    .wt-ep-grid { grid-template-columns: 1fr; gap: 10px; }
    .wt-ep-card {
      flex-direction: column;
      border-radius: 11px;
    }
    .wt-ep-main {
      flex-direction: row;
      align-items: stretch;
    }
    .wt-ep-actions {
      padding: 6px 10px 8px;
      border-top: 1px solid rgba(148, 163, 184, 0.12);
    }
    .wt-ep-dl-btn { min-height: 36px; padding: 0 12px; }
    .wt-ep-thumb {
      width: 126px;
      flex: 0 0 126px;
      aspect-ratio: 16 / 10;
      min-height: 78px;
    }
    .wt-ep-play-ov {
      opacity: 1;
      background: rgba(5, 9, 20, 0.24);
    }
    .wt-ep-play-dot {
      width: 34px;
      height: 34px;
    }
    .wt-ep-badge { display: none; }
    .wt-ep-body { padding: 8px 10px; gap: 4px; min-width: 0; }
    .wt-ep-head-row strong { font-size: 0.84rem; }
    .wt-ep-meta { font-size: 0.7rem; gap: 6px; }
    .wt-ep-desc { font-size: 0.73rem; -webkit-line-clamp: 2; line-clamp: 2; }
  }
</style>
