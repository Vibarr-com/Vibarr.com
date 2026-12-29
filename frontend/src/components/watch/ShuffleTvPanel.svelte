<script>
  import { onMount, onDestroy, untrack } from 'svelte';
  import {
    Tv, Film, Play, Shuffle, ChevronUp, ChevronDown, SkipForward,
    RotateCcw, Clock, Radio, Zap, EyeOff, Eye, RefreshCw, Columns3, List,
  } from '@lucide/svelte';
  import { apiUrl } from '../../lib/base.js';
  import { t } from '../../lib/i18n.svelte.js';

  let {
    activeChannelId = '',
    hideSpoilers = false,
    onTuneIn = null,
    onLineupLoaded = null,
    onNotice = null,
  } = $props();

  let channels = $state([]);
  let selectedId = $state('');
  let loading = $state(true);
  let reshuffling = $state(false);
  let errorMsg = $state('');
  let seed = $state('');
  let startFromBeginning = $state(false);
  let epgLayout = $state('horizontal'); // 'horizontal' | 'vertical'
  let fetchedAtMs = $state(Date.now());
  let nowMs = $state(Date.now());
  let revealedKeys = $state({});

  let tickTimer = null;
  let reqSeq = 0;
  let destroyed = false;

  function pad2(n) {
    return String(Math.max(0, Math.floor(Number(n) || 0))).padStart(2, '0');
  }

  function formatDurationMin(sec) {
    const s = Math.max(0, Math.floor(Number(sec) || 0));
    if (s <= 0) return '';
    const mins = Math.max(1, Math.round(s / 60));
    if (mins < 60) return `${mins}m`;
    const h = Math.floor(mins / 60);
    const rem = mins % 60;
    return rem > 0 ? `${h}h ${rem}m` : `${h}h`;
  }

  function formatClockOffset(sec) {
    const total = Math.max(0, Math.floor(Number(sec) || 0));
    const h = Math.floor(total / 3600);
    const m = Math.floor((total % 3600) / 60);
    const s = total % 60;
    if (h > 0) return `${h}:${pad2(m)}:${pad2(s)}`;
    return `${m}:${pad2(s)}`;
  }

  function formatWallTime(msOrIso) {
    if (!msOrIso) return '';
    const dt = typeof msOrIso === 'number' ? new Date(msOrIso) : new Date(String(msOrIso));
    if (Number.isNaN(dt.getTime())) return '';
    try {
      return new Intl.DateTimeFormat(undefined, { hour: 'numeric', minute: '2-digit' }).format(dt);
    } catch {
      return `${pad2(dt.getHours())}:${pad2(dt.getMinutes())}`;
    }
  }

  function normalizeProgram(raw, fallbackIdx = 0) {
    if (!raw || typeof raw !== 'object') return null;
    const dur = Number(
      raw.duration_s ?? raw.duration_sec ?? (Number(raw.runtime_min) > 0 ? Number(raw.runtime_min) * 60 : 0)
    ) || 1800;
    const season = Number(raw.season_number ?? raw.season) || 0;
    const episode = Number(raw.episode_number ?? raw.episode) || 0;
    const mt = String(raw.media_type || (season > 0 || episode > 0 ? 'tv' : 'movie')).toLowerCase();
    const title = String(raw.title || raw.show_title || raw.series_title || raw.name || t('Untitled'));
    const epTitle = String(raw.episode_title || raw.episode_name || '');
    return {
      key: String(raw.id || raw.key || `${raw.rel_path || raw.title_id || title}:${season}:${episode}:${fallbackIdx}`),
      rel_path: String(raw.rel_path || raw.path || ''),
      root_id: String(raw.root_id || ''),
      media_type: mt === 'tv' ? 'tv' : 'movie',
      title_id: Number(raw.title_id) || 0,
      episode_id: Number(raw.episode_id) || 0,
      tmdb_id: Number(raw.tmdb_id) || 0,
      title,
      episode_name: epTitle,
      season,
      episode,
      year: Number(raw.year) || 0,
      poster_url: String(raw.poster_url || ''),
      still_url: String(raw.still_url || raw.backdrop_url || ''),
      overview: String(raw.overview || raw.synopsis || ''),
      duration_s: dur,
      offset_sec: Math.max(0, Number(raw.live_offset_sec ?? raw.offset_sec ?? raw.offset_s ?? raw.position_sec ?? raw.position_s ?? 0) || 0),
      starts_in_sec: Math.max(0, Number(raw.starts_in_sec ?? 0) || 0),
      starts_at: raw.starts_at || raw.start_at || raw.start_time || '',
      ends_at: raw.ends_at || raw.end_at || raw.end_time || '',
      completed: Boolean(raw.completed || raw.watched),
      ext: String(raw.ext || (raw.rel_path ? String(raw.rel_path).split('.').pop() : '') || ''),
      size_bytes: Number(raw.size_bytes) || 0,
      can_stream: Boolean(raw.can_stream || (!raw.rel_path && Number(raw.title_id) > 0)),
      subtitles: Array.isArray(raw.subtitles) ? raw.subtitles : [],
    };
  }

  function normalizeChannel(raw, idx) {
    const id = String(raw?.id || raw?.slug || raw?.key || `ch-${idx + 1}`);
    const num = Number(raw?.number || raw?.channel_number) || (101 + idx);
    const name = String(raw?.name || raw?.title || `${t('Channel')} ${num}`);
    const rawNow = raw?.now_playing || raw?.current || raw?.current_program || null;
    const rawQueue = Array.isArray(raw?.up_next)
      ? raw.up_next
      : Array.isArray(raw?.schedule)
        ? raw.schedule
        : Array.isArray(raw?.programs)
          ? raw.programs
          : Array.isArray(raw?.items)
            ? raw.items
            : [];

    let nowProg = rawNow ? normalizeProgram(rawNow, 0) : null;
    let restRaw = rawQueue;
    if (!nowProg && rawQueue.length > 0) {
      nowProg = normalizeProgram(rawQueue[0], 0);
      restRaw = rawQueue.slice(1);
    }
    const baseOffset = Math.max(
      0,
      Number(raw?.offset_sec ?? raw?.offset_s ?? nowProg?.offset_sec ?? 0) || 0
    );
    if (nowProg) {
      nowProg = { ...nowProg, offset_sec: baseOffset };
    }
    const upNext = restRaw
      .slice(0, 12)
      .map((item, i) => normalizeProgram(item, i + 1))
      .filter(Boolean);

    return {
      id,
      number: num,
      name,
      description: String(raw?.description || raw?.tagline || ''),
      category: String(raw?.category || raw?.kind || ''),
      total_items: Number(raw?.item_count ?? raw?.total_items ?? (upNext.length + (nowProg ? 1 : 0))) || 0,
      offset_sec: baseOffset,
      now_playing: nowProg,
      up_next: upNext,
    };
  }

  export async function loadChannels(nextSeed = seed, { quiet = false } = {}) {
    if (destroyed) return;
    const seq = ++reqSeq;
    if (!quiet && channels.length === 0) loading = true;
    else reshuffling = true;
    errorMsg = '';

    const qs = nextSeed ? `?seed=${encodeURIComponent(nextSeed)}` : '';
    try {
      const res = await fetch(`/api/v1/player/shuffle-tv${qs}`);
      if (destroyed || seq !== reqSeq) return;
      if (!res.ok) {
        const d = await res.json().catch(() => ({}));
        if (seq !== reqSeq) return;
        errorMsg = d.detail || `${t('Unable to load Shuffle TV channels')} (HTTP ${res.status}).`;
        return;
      }
      const d = await res.json();
      if (destroyed || seq !== reqSeq) return;
      const rawList = Array.isArray(d?.channels) ? d.channels : (Array.isArray(d) ? d : []);
      const normalized = rawList.map(normalizeChannel).filter((c) => c.now_playing || c.up_next.length > 0);
      channels = normalized;
      fetchedAtMs = Date.now();
      nowMs = fetchedAtMs;
      if (d?.seed !== undefined && d?.seed !== null && nextSeed) {
        seed = String(d.seed);
      }
      if (normalized.length > 0) {
        const keep = normalized.find((c) => c.id === (selectedId || activeChannelId));
        selectedId = keep ? keep.id : normalized[0].id;
      } else {
        selectedId = '';
      }
      onLineupLoaded?.(normalized);
    } catch {
      if (!destroyed && seq === reqSeq) {
        errorMsg = t('Network error loading Shuffle TV guide.');
      }
    } finally {
      if (!destroyed && seq === reqSeq) {
        loading = false;
        reshuffling = false;
      }
    }
  }

  function handleReshuffle() {
    const nextSeed = String(Math.floor(Date.now() % 1000000000));
    seed = nextSeed;
    void loadChannels(nextSeed, { quiet: true });
    onNotice?.(t('Shuffle TV channel lineups refreshed.'));
  }

  // Only a new active channel moves the selection; the guide moving on leaves the viewer's choice alone.
  $effect(() => {
    if (activeChannelId && untrack(() => channels.some((c) => c.id === activeChannelId))) {
      selectedId = activeChannelId;
    }
  });

  const selectedChannel = $derived(
    channels.find((c) => c.id === selectedId) || channels[0] || null
  );

  const elapsedSinceFetchSec = $derived(Math.max(0, Math.floor((nowMs - fetchedAtMs) / 1000)));

  function liveOffsetFor(ch) {
    const np = ch?.now_playing;
    if (!np) return 0;
    const raw = (Number(ch.offset_sec) || 0) + elapsedSinceFetchSec;
    const dur = Math.max(1, Number(np.duration_s) || 1800);
    return Math.min(Math.max(0, dur - 5), raw);
  }

  // Programs play back to back, so a guide left open moves on when one ends.
  function moveOnEndedPrograms() {
    const elapsed = Math.max(0, Math.floor((nowMs - fetchedAtMs) / 1000));
    const lengthOf = (prog) => Math.max(1, Number(prog.duration_s) || 1800);
    const ended = (ch) => ch.now_playing && ch.offset_sec + elapsed >= lengthOf(ch.now_playing);
    if (!channels.some(ended)) return;
    channels = channels.map((ch) => {
      if (!ch.now_playing) return ch;
      // The start times sent by the server count from the last load; without them they follow the live point.
      const queue = [ch.now_playing, ...ch.up_next].map((prog) => ({ ...prog, offset_sec: 0, starts_in_sec: 0, starts_at: '', ends_at: '' }));
      let offset = (ch.offset_sec + elapsed) % queue.reduce((sum, prog) => sum + lengthOf(prog), 0);
      while (offset >= lengthOf(queue[0])) {
        offset -= lengthOf(queue[0]);
        queue.push(queue.shift());
      }
      const [current, ...upNext] = queue;
      return { ...ch, offset_sec: offset, now_playing: { ...current, offset_sec: offset }, up_next: upNext };
    });
    fetchedAtMs += elapsed * 1000;
    onLineupLoaded?.(channels);
  }

  function livePctFor(ch) {
    const np = ch?.now_playing;
    if (!np || !np.duration_s) return 0;
    return Math.min(100, Math.max(2, Math.round((liveOffsetFor(ch) / np.duration_s) * 100)));
  }

  function programHeadline(prog) {
    if (!prog) return '';
    if (prog.media_type === 'tv' && prog.season > 0 && prog.episode > 0) {
      const code = `S${pad2(prog.season)}E${pad2(prog.episode)}`;
      return prog.episode_name && !shouldMaskEpisode(prog) ? `${prog.title} · ${code} — ${prog.episode_name}` : `${prog.title} · ${code}`;
    }
    return prog.year > 0 ? `${prog.title} (${prog.year})` : prog.title;
  }

  function shouldMaskEpisode(prog) {
    if (!hideSpoilers || !prog || prog.media_type !== 'tv' || prog.completed) return false;
    return !revealedKeys[prog.key];
  }

  function revealProgram(key, e) {
    e?.stopPropagation?.();
    revealedKeys = { ...revealedKeys, [key]: true };
  }

  function tuneChannel(ch, { fromStart = startFromBeginning } = {}) {
    if (!ch || !ch.now_playing) return;
    selectedId = ch.id;
    const startSec = fromStart ? 0 : liveOffsetFor(ch);
    onTuneIn?.(ch, ch.now_playing, startSec, ch.up_next);
  }

  function stepChannel(delta) {
    if (channels.length < 2) return;
    const curIdx = Math.max(0, channels.findIndex((c) => c.id === selectedChannel?.id));
    const nextIdx = (curIdx + delta + channels.length) % channels.length;
    const nextCh = channels[nextIdx];
    selectedId = nextCh.id;
    if (activeChannelId) {
      tuneChannel(nextCh);
    }
  }

  function skipToNextProgram() {
    const ch = selectedChannel;
    if (!ch || ch.up_next.length === 0) return;
    const [nextProg, ...rest] = ch.up_next;
    const rotated = ch.now_playing ? [...rest, { ...ch.now_playing, offset_sec: 0 }] : rest;
    const updated = {
      ...ch,
      offset_sec: 0,
      now_playing: { ...nextProg, offset_sec: 0 },
      up_next: rotated,
    };
    channels = channels.map((item) => (item.id === ch.id ? updated : item));
    fetchedAtMs = Date.now();
    nowMs = fetchedAtMs;
    onLineupLoaded?.(channels);
    onTuneIn?.(updated, updated.now_playing, 0, updated.up_next);
  }

  function playUpcomingAt(index) {
    const ch = selectedChannel;
    if (!ch || index < 0 || index >= ch.up_next.length) return;
    const chosen = ch.up_next[index];
    const remaining = ch.up_next.slice(index + 1).concat(
      ch.now_playing ? [{ ...ch.now_playing, offset_sec: 0 }] : [],
      ch.up_next.slice(0, index)
    );
    const updated = {
      ...ch,
      offset_sec: 0,
      now_playing: { ...chosen, offset_sec: 0 },
      up_next: remaining,
    };
    channels = channels.map((item) => (item.id === ch.id ? updated : item));
    fetchedAtMs = Date.now();
    nowMs = fetchedAtMs;
    onLineupLoaded?.(channels);
    onTuneIn?.(updated, updated.now_playing, 0, updated.up_next);
  }

  const upcomingSchedule = $derived.by(() => {
    const ch = selectedChannel;
    if (!ch) return [];
    const np = ch.now_playing;
    const remSec = np ? Math.max(30, (Number(np.duration_s) || 1800) - liveOffsetFor(ch)) : 0;
    let cursorMs = nowMs + remSec * 1000;
    return (ch.up_next || []).slice(0, 12).map((prog, idx) => {
      const exactMs = prog.starts_in_sec > 0
        ? fetchedAtMs + prog.starts_in_sec * 1000
        : cursorMs;
      const startLabel = prog.starts_at ? formatWallTime(prog.starts_at) : formatWallTime(exactMs);
      cursorMs += Math.max(60, Number(prog.duration_s) || 1800) * 1000;
      return {
        ...prog,
        idx,
        startLabel,
      };
    });
  });

  onMount(() => {
    void loadChannels('', { quiet: false });
    tickTimer = setInterval(() => {
      nowMs = Date.now();
      moveOnEndedPrograms();
    }, 1000);
  });

  onDestroy(() => {
    destroyed = true;
    if (tickTimer) {
      clearInterval(tickTimer);
      tickTimer = null;
    }
  });
</script>

<section class="stv-wrap">
  <header class="v-card stv-header">
    <div class="stv-head-left">
      <span class="stv-live-pill"><Radio size={13} /> {t('24/7 VIRTUAL CHANNELS')}</span>
      <h2>{t('Shuffle TV Guide')}</h2>
      <p>{t('Lean-back themed channels programmed from your playable movies and series — jump in live or start any program from the beginning.')}</p>
    </div>

    <div class="stv-head-actions">
      <div class="v-seg" role="group" aria-label={t('Channel surf controls')}>
        <button
          type="button"
          onclick={() => stepChannel(-1)}
          disabled={channels.length < 2}
          aria-label={t('Channel Down')}
          title={t('Channel Down')}
        >
          <ChevronDown size={14} /> {t('CH')}
        </button>
        <button
          type="button"
          onclick={() => stepChannel(1)}
          disabled={channels.length < 2}
          aria-label={t('Channel Up')}
          title={t('Channel Up')}
        >
          <ChevronUp size={14} /> {t('CH')}
        </button>
      </div>

      <button
        type="button"
        class="stv-toggle-pill"
        class:active={startFromBeginning}
        aria-pressed={startFromBeginning}
        onclick={() => { startFromBeginning = !startFromBeginning; }}
        title={t('Start tuned programs at 0:00 instead of the live schedule offset')}
      >
        <RotateCcw size={13} />
        <span>{t('Start from Beginning')}</span>
      </button>

      <button
        type="button"
        class="v-btn-ghost sm-b"
        disabled={loading || reshuffling}
        onclick={handleReshuffle}
      >
        <Shuffle size={14} class={reshuffling ? 'stv-spin' : ''} />
        <span>{reshuffling ? t('Shuffling…') : t('Re-Shuffle')}</span>
      </button>
    </div>
  </header>

  {#if loading && channels.length === 0}
    <div class="v-card stv-empty">
      <RefreshCw size={22} class="stv-spin" />
      <p>{t('Building 24/7 virtual channels from your library…')}</p>
    </div>
  {:else if errorMsg}
    <div class="v-card stv-empty">
      <p class="stv-err">{errorMsg}</p>
      <button type="button" class="v-btn sm-b" onclick={() => loadChannels(seed, { quiet: false })}>
        {t('Retry')}
      </button>
    </div>
  {:else if channels.length === 0}
    <div class="v-card stv-empty">
      <Tv size={28} />
      <strong>{t('No Virtual Channels Ready Yet')}</strong>
      <p>{t('Add movies or TV episodes to your playable library to unlock 24/7 Shuffle TV channels.')}</p>
    </div>
  {:else}
    <div class="stv-layout">
      <!-- Live TV Channel Guide Sidebar -->
      <aside class="v-card stv-sidebar" aria-label={t('Virtual channels')}>
        <div class="stv-side-head">
          <span class="v-kicker">{t('CHANNEL LINEUP')}</span>
          <span class="v-pill tnum">{channels.length} {t('Channels')}</span>
        </div>

        <div class="stv-chan-list">
          {#each channels as ch (ch.id)}
            {@const isSelected = selectedChannel?.id === ch.id}
            {@const isOnAir = activeChannelId === ch.id}
            {@const pct = livePctFor(ch)}
            <button
              type="button"
              class="stv-chan-btn"
              class:active={isSelected}
              class:on-air={isOnAir}
              aria-pressed={isSelected}
              onclick={() => { selectedId = ch.id; }}
              ondblclick={() => tuneChannel(ch)}
            >
              <div class="stv-chan-top">
                <span class="stv-chan-num tnum">CH {ch.number}</span>
                <strong class="stv-chan-name">{ch.name}</strong>
                {#if isOnAir}
                  <span class="stv-onair-tag">{t('ON AIR')}</span>
                {/if}
              </div>
              {#if ch.now_playing}
                <span class="stv-chan-now" title={programHeadline(ch.now_playing)}>
                  {programHeadline(ch.now_playing)}
                </span>
                <div class="stv-chan-bar" aria-hidden="true">
                  <span style="width: {pct}%"></span>
                </div>
              {/if}
            </button>
          {/each}
        </div>
      </aside>

      <!-- Selected Channel Now Playing + 12-Item EPG Strip -->
      {#if selectedChannel}
        {@const np = selectedChannel.now_playing}
        {@const curOffset = liveOffsetFor(selectedChannel)}
        {@const curPct = livePctFor(selectedChannel)}
        {@const remSec = np ? Math.max(0, (Number(np.duration_s) || 0) - curOffset) : 0}
        {@const maskNow = shouldMaskEpisode(np)}
        <div class="stv-main">
          {#if np}
            <article class="v-card stv-hero">
              {#if np.still_url || np.poster_url}
                <div class="stv-hero-bg" aria-hidden="true">
                  <img
                    src={apiUrl(np.still_url || np.poster_url)}
                    alt=""
                    class:blurred={maskNow}
                  />
                  <div class="stv-hero-scrim"></div>
                </div>
              {/if}

              <div class="stv-hero-body">
                <div class="stv-hero-poster" class:masked={maskNow}>
                  {#if np.poster_url || np.still_url}
                    <img src={apiUrl(np.poster_url || np.still_url)} alt={np.title} />
                  {:else}
                    <div class="stv-poster-ph">
                      {#if np.media_type === 'tv'}<Tv size={28} />{:else}<Film size={28} />{/if}
                    </div>
                  {/if}
                </div>

                <div class="stv-hero-info">
                  <div class="stv-hero-badges">
                    <span class="stv-live-dot-badge">
                      <span class="dot"></span> {t('NOW PLAYING')} · CH {selectedChannel.number}
                    </span>
                    <span class="v-pill indigo">{selectedChannel.name}</span>
                    {#if np.can_stream && !np.rel_path}
                      <span class="v-pill cyan"><Zap size={11} /> {t('Instant Stream')}</span>
                    {/if}
                  </div>

                  <h3>{programHeadline(np)}</h3>

                  {#if selectedChannel.description}
                    <p class="stv-chan-desc">{selectedChannel.description}</p>
                  {/if}

                  {#if np.overview}
                    {#if maskNow}
                      <button
                        type="button"
                        class="stv-spoiler-mask"
                        onclick={(e) => revealProgram(np.key, e)}
                      >
                        <EyeOff size={13} />
                        <span>{t('Episode synopsis hidden by Anti-Spoiler Mode — click to reveal')}</span>
                      </button>
                    {:else}
                      <p class="stv-synopsis">{np.overview}</p>
                    {/if}
                  {/if}

                  <div class="stv-live-meter">
                    <div class="stv-meter-labels tnum">
                      <span>
                        {#if startFromBeginning}
                          {t('Starts at')} 0:00 ({t('Live at')} {formatClockOffset(curOffset)})
                        {:else}
                          {t('Live at')} {formatClockOffset(curOffset)} / {formatClockOffset(np.duration_s)}
                        {/if}
                      </span>
                      <span>{formatDurationMin(remSec)} {t('left')}</span>
                    </div>
                    <div class="stv-meter-rail" role="progressbar" aria-valuemin="0" aria-valuemax="100" aria-valuenow={curPct}>
                      <span style="width: {curPct}%"></span>
                    </div>
                  </div>

                  <div class="stv-cta-row">
                    <button
                      type="button"
                      class="stv-tune-btn"
                      onclick={() => tuneChannel(selectedChannel)}
                    >
                      <Play size={16} fill="currentColor" />
                      <span>
                        {startFromBeginning
                          ? t('Play from Beginning')
                          : (activeChannelId === selectedChannel.id ? t('Jump to Live') : t('Tune In Live'))}
                      </span>
                    </button>

                    {#if !startFromBeginning && curOffset >= 15}
                      <button
                        type="button"
                        class="v-btn-ghost sm-b"
                        onclick={() => tuneChannel(selectedChannel, { fromStart: true })}
                      >
                        <RotateCcw size={14} /> {t('Watch from Start')}
                      </button>
                    {/if}

                    {#if upcomingSchedule.length > 0}
                      <button
                        type="button"
                        class="v-btn-ghost sm-b"
                        onclick={skipToNextProgram}
                      >
                        <SkipForward size={14} /> {t('Skip to Next Program')}
                      </button>
                    {/if}
                  </div>
                </div>
              </div>
            </article>
          {/if}

          <!-- Up Next (12 items) Horizontal / Vertical EPG Strip -->
          <section class="v-card stv-epg">
            <div class="stv-epg-head">
              <div>
                <p class="v-kicker">{t('ELECTRONIC PROGRAM GUIDE')}</p>
                <h4>{t('Up Next')} <span class="v-pill tnum">{upcomingSchedule.length}</span></h4>
              </div>

              <div class="v-seg" role="group" aria-label={t('Guide layout')}>
                <button
                  type="button"
                  class:active={epgLayout === 'horizontal'}
                  aria-pressed={epgLayout === 'horizontal'}
                  onclick={() => { epgLayout = 'horizontal'; }}
                  title={t('Horizontal strip')}
                >
                  <Columns3 size={13} /> {t('Strip')}
                </button>
                <button
                  type="button"
                  class:active={epgLayout === 'vertical'}
                  aria-pressed={epgLayout === 'vertical'}
                  onclick={() => { epgLayout = 'vertical'; }}
                  title={t('Vertical schedule')}
                >
                  <List size={13} /> {t('Schedule')}
                </button>
              </div>
            </div>

            {#if upcomingSchedule.length === 0}
              <p class="stv-empty-sub">{t('Continuous rotation repeats after the current program.')}</p>
            {:else}
              <div class="stv-epg-items" class:vertical={epgLayout === 'vertical'}>
                {#each upcomingSchedule as prog (prog.key + ':' + prog.idx)}
                  {@const masked = shouldMaskEpisode(prog)}
                  <div class="stv-epg-card">
                    <button
                      type="button"
                      class="stv-epg-play"
                      onclick={() => playUpcomingAt(prog.idx)}
                    >
                      <div class="stv-epg-thumb" class:masked>
                        {#if prog.still_url || prog.poster_url}
                          <img src={apiUrl(prog.still_url || prog.poster_url)} alt="" loading="lazy" />
                        {:else}
                          <div class="stv-epg-ph">
                            {#if prog.media_type === 'tv'}<Tv size={18} />{:else}<Film size={18} />{/if}
                          </div>
                        {/if}
                        {#if prog.startLabel}
                          <span class="stv-epg-time tnum"><Clock size={10} /> {prog.startLabel}</span>
                        {/if}
                        {#if masked}
                          <span class="stv-epg-mask-pill"><EyeOff size={10} /> {t('Spoiler Shield')}</span>
                        {/if}
                      </div>

                      <div class="stv-epg-meta">
                        <strong title={programHeadline(prog)}>{programHeadline(prog)}</strong>
                        <div class="stv-epg-sub tnum">
                          <span>{prog.media_type === 'tv' ? t('Series') : t('Movie')}</span>
                          {#if prog.duration_s > 0}
                            <span>· {formatDurationMin(prog.duration_s)}</span>
                          {/if}
                        </div>
                        {#if prog.overview && epgLayout === 'vertical'}
                          <p class="stv-epg-desc">
                            {masked ? t('Synopsis hidden until watched.') : prog.overview}
                          </p>
                        {/if}
                      </div>
                    </button>
                    {#if masked}
                      <button
                        type="button"
                        class="stv-epg-reveal"
                        aria-label={t('Reveal episode details')}
                        title={t('Reveal episode details')}
                        onclick={(e) => revealProgram(prog.key, e)}
                      >
                        <Eye size={12} />
                      </button>
                    {/if}
                  </div>
                {/each}
              </div>
            {/if}
          </section>
        </div>
      {/if}
    </div>
  {/if}
</section>

<style>
  .stv-wrap { display: flex; flex-direction: column; gap: 16px; width: 100%; min-width: 0; }
  .stv-header {
    display: flex; justify-content: space-between; align-items: flex-start; gap: 16px; flex-wrap: wrap;
  }
  .stv-head-left h2 { margin: 6px 0 4px; font-size: 1.28rem; color: #f8fafc; }
  .stv-head-left p { margin: 0; font-size: 0.84rem; color: var(--muted); max-width: 64ch; }
  .stv-live-pill {
    display: inline-flex; align-items: center; gap: 6px; padding: 3px 10px; border-radius: 999px;
    background: rgba(239, 68, 68, 0.16); border: 1px solid rgba(248, 113, 113, 0.42);
    color: #fca5a5; font-size: 0.68rem; font-weight: 800; letter-spacing: 0.06em;
  }
  .stv-head-actions { display: flex; align-items: center; gap: 10px; flex-wrap: wrap; }

  .stv-toggle-pill {
    display: inline-flex; align-items: center; gap: 6px; height: 34px; padding: 0 12px;
    border-radius: 9px; border: 1px solid rgba(148, 163, 184, 0.24);
    background: rgba(15, 23, 42, 0.72); color: #cbd5e1; font-size: 0.8rem; font-weight: 600; cursor: pointer;
    transition: all 0.15s ease;
  }
  .stv-toggle-pill:hover { border-color: rgba(129, 140, 248, 0.55); color: #fff; }
  .stv-toggle-pill.active {
    background: rgba(99, 102, 241, 0.24); border-color: rgba(129, 140, 248, 0.75); color: #e0e7ff;
  }

  :global(.stv-spin) { animation: stvRot 0.85s linear infinite; }
  @keyframes stvRot { to { transform: rotate(360deg); } }

  .stv-empty {
    padding: 38px 20px; text-align: center; display: flex; flex-direction: column;
    align-items: center; gap: 10px; color: var(--muted);
  }
  .stv-empty strong { color: #f8fafc; font-size: 1rem; }
  .stv-err { color: #fca5a5; margin: 0; font-weight: 600; }

  .stv-layout {
    display: grid; grid-template-columns: 290px minmax(0, 1fr); gap: 16px; align-items: start;
  }
  .stv-sidebar {
    display: flex; flex-direction: column; gap: 10px; padding: 14px;
    max-height: 76vh; overflow-y: auto;
  }
  .stv-side-head { display: flex; justify-content: space-between; align-items: center; gap: 8px; }
  .stv-chan-list { display: flex; flex-direction: column; gap: 7px; }
  .stv-chan-btn {
    display: flex; flex-direction: column; gap: 5px; width: 100%; text-align: left;
    padding: 10px 11px; border-radius: 11px; cursor: pointer;
    background: rgba(15, 23, 42, 0.62); border: 1px solid rgba(148, 163, 184, 0.14);
    color: #e2e8f0; transition: all 0.15s ease;
  }
  .stv-chan-btn:hover { border-color: rgba(129, 140, 248, 0.45); background: rgba(30, 41, 59, 0.72); }
  .stv-chan-btn.active {
    border-color: #6366f1; background: linear-gradient(135deg, rgba(99, 102, 241, 0.22), rgba(15, 23, 42, 0.85));
    box-shadow: 0 6px 18px rgba(0, 0, 0, 0.3);
  }
  .stv-chan-btn.on-air { border-color: rgba(52, 211, 153, 0.65); }
  .stv-chan-top { display: flex; align-items: center; gap: 7px; min-width: 0; }
  .stv-chan-num {
    font-size: 0.68rem; font-weight: 800; padding: 2px 6px; border-radius: 5px;
    background: rgba(148, 163, 184, 0.16); color: #a5b4fc; flex-shrink: 0;
  }
  .stv-chan-name {
    font-size: 0.84rem; font-weight: 700; color: #f8fafc;
    overflow: hidden; text-overflow: ellipsis; white-space: nowrap; flex: 1;
  }
  .stv-onair-tag {
    font-size: 0.6rem; font-weight: 800; padding: 2px 6px; border-radius: 999px;
    background: rgba(16, 185, 129, 0.24); color: #6ee7b7; border: 1px solid rgba(52, 211, 153, 0.45);
  }
  .stv-chan-now {
    font-size: 0.74rem; color: #94a3b8;
    overflow: hidden; text-overflow: ellipsis; white-space: nowrap;
  }
  .stv-chan-bar {
    height: 3px; border-radius: 999px; background: rgba(30, 41, 59, 0.9); overflow: hidden;
  }
  .stv-chan-bar span { display: block; height: 100%; background: linear-gradient(90deg, #6366f1, #38bdf8); }

  .stv-main { display: flex; flex-direction: column; gap: 16px; min-width: 0; }

  .stv-hero {
    position: relative; overflow: hidden; padding: 22px;
    background: linear-gradient(150deg, rgba(15, 23, 42, 0.96), rgba(8, 13, 25, 0.98));
  }
  .stv-hero-bg { position: absolute; inset: 0; pointer-events: none; overflow: hidden; }
  .stv-hero-bg img {
    width: 100%; height: 100%; object-fit: cover; opacity: 0.26; filter: blur(10px) saturate(1.2); transform: scale(1.08);
  }
  .stv-hero-bg img.blurred { filter: blur(28px) brightness(0.6); }
  .stv-hero-scrim {
    position: absolute; inset: 0;
    background: linear-gradient(90deg, rgba(7, 11, 22, 0.94) 0%, rgba(7, 11, 22, 0.76) 60%, rgba(7, 11, 22, 0.88) 100%);
  }
  .stv-hero-body {
    position: relative; z-index: 2;
    display: grid; grid-template-columns: 128px minmax(0, 1fr); gap: 20px; align-items: start;
  }
  .stv-hero-poster {
    width: 128px; aspect-ratio: 2 / 3; border-radius: 12px; overflow: hidden;
    background: #1e293b; border: 1px solid rgba(255, 255, 255, 0.14);
    box-shadow: 0 12px 30px rgba(0, 0, 0, 0.48);
  }
  .stv-hero-poster img { width: 100%; height: 100%; object-fit: cover; display: block; }
  .stv-hero-poster.masked img { filter: blur(14px) brightness(0.7); transform: scale(1.1); }
  .stv-poster-ph { width: 100%; height: 100%; display: grid; place-items: center; color: #64748b; }

  .stv-hero-info { display: flex; flex-direction: column; gap: 10px; min-width: 0; }
  .stv-hero-badges { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
  .stv-live-dot-badge {
    display: inline-flex; align-items: center; gap: 6px; padding: 3px 10px; border-radius: 999px;
    background: rgba(239, 68, 68, 0.2); border: 1px solid rgba(248, 113, 113, 0.45);
    color: #fecaca; font-size: 0.7rem; font-weight: 800; letter-spacing: 0.04em;
  }
  .stv-live-dot-badge .dot {
    width: 7px; height: 7px; border-radius: 50%; background: #ef4444;
    box-shadow: 0 0 8px #ef4444;
  }
  .stv-hero-info h3 { margin: 0; font-size: 1.35rem; font-weight: 800; color: #f8fafc; line-height: 1.2; }
  .stv-chan-desc { margin: 0; font-size: 0.82rem; color: #a5b4fc; font-weight: 600; }
  .stv-synopsis {
    margin: 0; font-size: 0.85rem; color: #cbd5e1; line-height: 1.5;
    display: -webkit-box; -webkit-line-clamp: 3; line-clamp: 3; -webkit-box-orient: vertical; overflow: hidden;
  }
  .stv-spoiler-mask {
    display: inline-flex; align-items: center; gap: 7px; align-self: flex-start;
    padding: 6px 11px; border-radius: 9px; border: 1px dashed rgba(148, 163, 184, 0.35);
    background: rgba(15, 23, 42, 0.72); color: #94a3b8; font-size: 0.79rem; cursor: pointer;
  }
  .stv-spoiler-mask:hover { color: #f8fafc; border-color: rgba(129, 140, 248, 0.6); }

  .stv-live-meter { display: flex; flex-direction: column; gap: 5px; max-width: 520px; margin-top: 2px; }
  .stv-meter-labels { display: flex; justify-content: space-between; font-size: 0.76rem; color: #94a3b8; font-weight: 600; }
  .stv-meter-rail { height: 6px; border-radius: 999px; background: rgba(30, 41, 59, 0.9); overflow: hidden; }
  .stv-meter-rail span { display: block; height: 100%; background: linear-gradient(90deg, #6366f1, #22d3ee); }

  .stv-cta-row { display: flex; align-items: center; gap: 10px; flex-wrap: wrap; margin-top: 4px; }
  .stv-tune-btn {
    display: inline-flex; align-items: center; gap: 8px; height: 40px; padding: 0 18px;
    border-radius: 10px; border: none; cursor: pointer;
    background: linear-gradient(135deg, #6366f1, #3b82f6); color: #fff;
    font-size: 0.88rem; font-weight: 750;
    box-shadow: 0 8px 22px rgba(99, 102, 241, 0.4);
  }
  .stv-tune-btn:hover { filter: brightness(1.08); }

  .stv-epg { display: flex; flex-direction: column; gap: 12px; }
  .stv-epg-head { display: flex; justify-content: space-between; align-items: center; gap: 12px; flex-wrap: wrap; }
  .stv-epg-head h4 { margin: 2px 0 0; font-size: 1rem; color: #f8fafc; display: inline-flex; align-items: center; gap: 8px; }
  .stv-empty-sub { margin: 0; font-size: 0.83rem; color: var(--muted); }

  .stv-epg-items {
    display: grid; grid-auto-flow: column; grid-auto-columns: 218px;
    gap: 12px; overflow-x: auto; padding-bottom: 6px; scrollbar-width: thin;
  }
  .stv-epg-items.vertical {
    grid-auto-flow: row; grid-auto-columns: auto; grid-template-columns: 1fr; overflow-x: visible;
  }
  .stv-epg-card {
    position: relative; border-radius: 11px; overflow: hidden;
    background: rgba(15, 23, 42, 0.72); border: 1px solid rgba(148, 163, 184, 0.16);
    transition: border-color 0.15s ease, transform 0.15s ease;
  }
  .stv-epg-card:hover { border-color: rgba(129, 140, 248, 0.55); transform: translateY(-2px); }
  .stv-epg-play {
    display: flex; flex-direction: column; width: 100%; text-align: left;
    padding: 0; border: none; background: transparent; color: inherit; cursor: pointer;
  }
  .stv-epg-items.vertical .stv-epg-play {
    flex-direction: row; align-items: center; gap: 12px; padding: 8px;
  }
  .stv-epg-thumb {
    position: relative; width: 100%; aspect-ratio: 16 / 9; background: #1e293b; overflow: hidden; flex-shrink: 0;
  }
  .stv-epg-items.vertical .stv-epg-thumb { width: 148px; border-radius: 8px; }
  .stv-epg-thumb img { width: 100%; height: 100%; object-fit: cover; display: block; }
  .stv-epg-thumb.masked img { filter: blur(15px) brightness(0.65); transform: scale(1.1); }
  .stv-epg-ph { width: 100%; height: 100%; display: grid; place-items: center; color: #64748b; }
  .stv-epg-time {
    position: absolute; left: 7px; top: 7px; display: inline-flex; align-items: center; gap: 4px;
    padding: 2px 7px; border-radius: 6px; background: rgba(6, 10, 22, 0.85);
    color: #e2e8f0; font-size: 0.68rem; font-weight: 700;
  }
  .stv-epg-mask-pill {
    position: absolute; right: 7px; bottom: 7px; display: inline-flex; align-items: center; gap: 4px;
    padding: 2px 6px; border-radius: 6px; background: rgba(15, 23, 42, 0.88);
    color: #cbd5e1; font-size: 0.64rem; font-weight: 700;
  }
  .stv-epg-meta { padding: 9px 11px 11px; display: flex; flex-direction: column; gap: 4px; min-width: 0; flex: 1; }
  .stv-epg-meta strong {
    font-size: 0.83rem; color: #f8fafc;
    overflow: hidden; text-overflow: ellipsis; white-space: nowrap;
  }
  .stv-epg-sub { font-size: 0.72rem; color: #94a3b8; display: flex; gap: 5px; }
  .stv-epg-desc {
    margin: 2px 0 0; font-size: 0.76rem; color: #94a3b8;
    display: -webkit-box; -webkit-line-clamp: 2; line-clamp: 2; -webkit-box-orient: vertical; overflow: hidden;
  }
  .stv-epg-reveal {
    position: absolute; top: 7px; right: 7px; width: 26px; height: 26px;
    border-radius: 7px; border: 1px solid rgba(148, 163, 184, 0.3);
    background: rgba(15, 23, 42, 0.85); color: #e2e8f0; display: grid; place-items: center; cursor: pointer;
  }

  @media (max-width: 900px) {
    .stv-layout { grid-template-columns: 1fr; }
    .stv-sidebar { max-height: 250px; }
  }
  @media (max-width: 640px) {
    .stv-hero-body { grid-template-columns: 88px minmax(0, 1fr); gap: 12px; }
    .stv-hero-poster { width: 88px; }
    .stv-hero-info h3 { font-size: 1.08rem; }
  }
</style>
