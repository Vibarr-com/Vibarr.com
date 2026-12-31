<script>
  import { onDestroy } from 'svelte';
  import { portal } from '../lib/portal.js';
  import { apiUrl } from '../lib/base.js';
  import { t, getLang, fmtNum } from '../lib/i18n.svelte.js';
  import { formatRuntime } from '../lib/format.js';
  import {
    X, Star, Plus, Inbox, EyeOff, Ban, Layers, Wrench, Check, Users, Tv,
    ArrowLeft, ChevronRight, Volume2, VolumeX, Music, Clock, Play,
    Bookmark, ThumbsUp, Flag, MoreHorizontal
  } from '@lucide/svelte';
  import PersonFilmographyModal from './PersonFilmographyModal.svelte';
  import { discovery } from '../lib/stores/discovery.svelte.js';
  import { library } from '../lib/stores/library.svelte.js';
  import { router } from '../lib/stores/router.svelte.js';
  import { serverData } from '../lib/stores/serverData.svelte.js';
  import { ui } from '../lib/stores/ui.svelte.js';
  import { session } from '../lib/stores/workspace.svelte.js';

  let { item = null, requested = false, canAdd = true, requestsForMembers = false, setupAction = null, onSetup, onClose, onSelectItem, onAdd, onRequest, onBlacklist } = $props();

  let slotAny = $state(true);
  let slot4k = $state(false);
  let slot1080 = $state(false);
  let slotDirectors = $state(false);
  let slotsFor = '';
  let busy = $state(false);
  let actionError = $state('');
  let moreMenuOpen = $state(false);

  // Granular TV request picker state (default: entire show)
  let tvScopes = $state({ allow_tv_all_seasons: true, allow_tv_seasons: true, allow_tv_episodes: true });
  let tvMode = $state('title'); // title | season | episode
  let tvSeasons = $state([]);
  let tvSeasonsLoading = $state(false);
  let pickedSeasons = $state([]);
  let activeEpSeason = $state(0);
  let seasonEpisodes = $state([]);
  let epsLoading = $state(false);
  let pickedEpisodes = $state([]); // ["S:E", ...]

  // Cast & Director credits + Person Filmography + Expanded Showcase
  let credits = $state({ directors: [], cast: [] });
  let selectedPerson = $state(null);

  // Watchlist bookmark & unreleased auto-request state
  let inWatchlist = $state(false);
  let watchlistBusy = $state(false);
  let autoRequestWhenAvailable = $state(false);

  // "+1 Notify Me Too" household request voting state
  let fetchedActiveRequest = $state(null);
  let voteOverride = $state(null); // { count, voted }
  let voteBusy = $state(false);

  // Defective video issue report drawer state
  let showIssueDrawer = $state(false);
  let issueCategory = $state('corrupt_file');
  let issueDescription = $state('');
  let issueBusy = $state(false);
  let issueSubmitted = $state(false);

  const ISSUE_CATEGORIES = [
    { value: 'corrupt_file', label: 'Corrupt / Stalls' },
    { value: 'missing_audio', label: 'Wrong Audio / Language' },
    { value: 'bad_subtitles', label: 'Bad Subtitles' },
    { value: 'wrong_media', label: 'Wrong File' },
  ];

  let expandedDetails = $state(false);
  let showcase = $state(null);
  let showcaseLoading = $state(false);
  let showcaseSeq = 0;

  // Ambient Theme Song audio (only active inside the expanded See More page)
  let themePlaying = $state(false);
  let audioEl = null;
  let fadeTimer = null;

  const noMovieSlots = $derived(item?.media_type === 'movie' && !slotAny && !slot4k && !slot1080 && !slotDirectors);
  const canRequestGranular = $derived(item?.media_type === 'tv' && (tvScopes.allow_tv_seasons || tvScopes.allow_tv_episodes));
  const missingTVSelection = $derived(
    item?.media_type === 'tv' &&
    ((tvMode === 'season' && pickedSeasons.length === 0) || (tvMode === 'episode' && pickedEpisodes.length === 0))
  );

  const effectiveDirectors = $derived(
    showcase?.directors?.length ? showcase.directors : credits.directors
  );
  const effectiveCast = $derived(
    showcase?.cast?.length ? showcase.cast : credits.cast
  );
  const compactCreditsLine = $derived.by(() => {
    const parts = [];
    if (effectiveDirectors.length > 0) {
      parts.push(`${effectiveDirectors[0].role || t('Director')}: ${effectiveDirectors.slice(0, 2).map((d) => d.name).join(', ')}`);
    }
    if (effectiveCast.length > 0) {
      parts.push(`${t('Starring')}: ${effectiveCast.slice(0, 3).map((c) => c.name).join(', ')}`);
    }
    return parts.join(' · ');
  });

  const displayBackdrop = $derived(showcase?.backdrop_url || item?.backdrop_url || '');
  const displayPoster = $derived(showcase?.poster_url || item?.poster_url || '');
  const displayOverview = $derived(showcase?.overview || item?.overview || t('No synopsis available for this title.'));
  const displayRating = $derived(showcase?.rating > 0 ? showcase.rating : (item?.rating || 0));

  function personInitials(name) {
    const parts = String(name || '').trim().split(/\s+/).filter(Boolean);
    if (parts.length === 0) return '?';
    if (parts.length === 1) return parts[0].slice(0, 2).toUpperCase();
    return (parts[0][0] + parts[parts.length - 1][0]).toUpperCase();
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
      audioEl = null;
      themePlaying = false;
      return;
    }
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
        if (audioEl === a) audioEl = null;
        themePlaying = false;
      }
    }, 28);
  }

  function startThemeAudio(audioPath) {
    if (typeof Audio === 'undefined' || !audioPath) return;
    stopThemeAudio(true);
    const a = new Audio(apiUrl(audioPath));
    a.loop = false;
    a.volume = 0;
    a.preload = 'auto';
    audioEl = a;
    a.addEventListener('ended', () => {
      if (audioEl === a) themePlaying = false;
    });
    a.addEventListener('error', () => {
      if (audioEl === a) themePlaying = false;
    });
    a.play()
      .then(() => {
        if (audioEl !== a) return;
        themePlaying = true;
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
        if (audioEl === a) themePlaying = false;
      });
  }

  function toggleThemePlayback() {
    const audioPath = showcase?.theme?.audio_url;
    if (!audioPath) return;
    if (themePlaying) {
      stopThemeAudio(false);
    } else {
      startThemeAudio(audioPath);
    }
  }

  const localHit = $derived.by(() => {
    if (!item || !(item.tmdb_id > 0)) return null;
    const list = item.media_type === 'tv' ? library.tv.items : library.movies.items;
    return list.find((x) => x?.tmdb_id > 0 && x.tmdb_id === item.tmdb_id) || null;
  });
  const localHitHasFiles = $derived.by(() => {
    if (!localHit) return false;
    if (item?.media_type === 'tv') {
      return (localHit.available_count || 0) > 0 || (localHit.episodes || []).some((ep) => ep.status === 'available' || Boolean(ep.file_path));
    }
    return (localHit.slots || []).some((sl) => sl.status === 'available' || Boolean(sl.file_path));
  });
  const inLibrary = $derived(Boolean(item?.playable || item?.title_id > 0 || discovery.inLibrary(item)));
  const canWatch = $derived(Boolean(item?.playable || localHitHasFiles) && session.profile.module_web_player !== false);
  const canReportIssue = $derived(Boolean(item?.playable || canWatch));

  const isUnreleased = $derived.by(() => {
    if (!item || inLibrary || canWatch) return false;
    if (item.unreleased) return true;
    const nowYear = new Date().getFullYear();
    if (Number(item.year) > nowYear) return true;
    const today = new Date().toISOString().slice(0, 10);
    if (item.release_date && String(item.release_date).slice(0, 10) > today) return true;
    if (item.digital_release_date && String(item.digital_release_date).slice(0, 10) > today) return true;
    const st = String(showcase?.status || item?.status || '');
    return /unreleased|upcoming|planned|in production|post production|rumored|announced/i.test(st);
  });

  const activeRequest = $derived.by(() => {
    if (!item || !(item.tmdb_id > 0)) return null;
    const mt = item.media_type === 'tv' ? 'tv' : 'movie';
    const fromStore = (serverData.mediaRequests || []).find(
      (r) => r?.tmdb_id === item.tmdb_id && (r.media_type === 'tv' ? 'tv' : 'movie') === mt && (r.status === 'pending' || r.status === 'approved')
    );
    if (fromStore) return fromStore;
    if (fetchedActiveRequest && fetchedActiveRequest.tmdb_id === item.tmdb_id) return fetchedActiveRequest;
    if (item.request_id > 0 && (item.request_status === 'pending' || item.request_status === 'approved')) {
      return {
        id: item.request_id,
        tmdb_id: item.tmdb_id,
        media_type: mt,
        status: item.request_status,
        requested_by: item.requested_by || '',
        vote_count: Number(item.vote_count) || 1,
        viewer_voted: Boolean(item.viewer_voted || item.has_voted),
      };
    }
    return null;
  });

  const effectiveVoteCount = $derived(
    voteOverride !== null
      ? voteOverride.count
      : Math.max(1, Number(activeRequest?.vote_count ?? item?.vote_count ?? 1) || 1)
  );
  const viewerHasVoted = $derived(
    voteOverride !== null
      ? voteOverride.voted
      : Boolean(
          activeRequest?.viewer_voted ||
          activeRequest?.has_voted ||
          (activeRequest?.requested_by && session.user?.username && activeRequest.requested_by === session.user.username)
        )
  );

  function watchNow() {
    if (!item) return;
    const mediaType = item.media_type === 'tv' ? 'tv' : 'movie';
    const hit = localHit;
    const targetTitleId = item?.title_id || hit?.id;
    handleClose(true);
    router.navigate('media-player', targetTitleId ? { title_id: String(targetTitleId), media_type: mediaType } : null);
  }

  function handleClose(force = false) {
    if (busy && !force) return;
    stopThemeAudio(true);
    expandedDetails = false;
    selectedPerson = null;
    onClose?.();
  }

  function closeSeeMore() {
    stopThemeAudio(false);
    expandedDetails = false;
    selectedPerson = null;
  }

  async function openSeeMore() {
    if (!item?.tmdb_id) return;
    expandedDetails = true;
    selectedPerson = null;
    if (showcase && showcase.tmdb_id === item.tmdb_id) {
      if (showcase.theme?.available && showcase.theme?.audio_url && !themePlaying) {
        startThemeAudio(showcase.theme.audio_url);
      }
      return;
    }
    const mt = item.media_type === 'tv' ? 'tv' : 'movie';
    const tid = item.tmdb_id;
    const seq = ++showcaseSeq;
    showcaseLoading = true;
    try {
      const res = await fetch(`/api/v1/discover/showcase/${mt}/${tid}?lang=${encodeURIComponent(getLang())}`);
      const curMt = item?.media_type === 'tv' ? 'tv' : 'movie';
      if (seq !== showcaseSeq || item?.tmdb_id !== tid || curMt !== mt) return;
      if (res.ok) {
        const d = await res.json();
        const curMt2 = item?.media_type === 'tv' ? 'tv' : 'movie';
        if (seq !== showcaseSeq || item?.tmdb_id !== tid || curMt2 !== mt) return;
        showcase = d;
        if (expandedDetails && d?.theme?.available && d?.theme?.audio_url) {
          startThemeAudio(d.theme.audio_url);
        }
      }
    } catch {
      // Fall back gracefully to already-loaded modal item & credits.
    } finally {
      if (seq === showcaseSeq) showcaseLoading = false;
    }
  }

  onDestroy(() => {
    stopThemeAudio(true);
  });

  $effect(() => {
    const cur = item;
    // A feed refresh can swap in a newer copy of the same title: everything typed or picked stays then.
    const key = cur ? `${cur.media_type}:${cur.tmdb_id}` : '';
    const opened = key !== slotsFor;
    if (opened) {
      slotsFor = key;
      stopThemeAudio(true);
      actionError = '';
      busy = false;
      moreMenuOpen = false;
      slotAny = true;
      slot4k = false;
      slot1080 = false;
      slotDirectors = false;
      credits = { directors: [], cast: [] };
      selectedPerson = null;
      inWatchlist = !!cur?.in_watchlist;
      watchlistBusy = false;
      autoRequestWhenAvailable = !!cur?.auto_request;
      fetchedActiveRequest = null;
      voteOverride = null;
      voteBusy = false;
      showIssueDrawer = false;
      issueCategory = 'corrupt_file';
      issueDescription = '';
      issueBusy = false;
      issueSubmitted = false;
      expandedDetails = false;
      showcase = null;
      showcaseLoading = false;
      showcaseSeq++;
      tvSeasons = [];
      pickedSeasons = [];
      seasonEpisodes = [];
      pickedEpisodes = [];
      activeEpSeason = 0;
      epsLoading = false;
      seasonSeq++;
      tvMode = 'title';
    }
    if (!cur || !cur.tmdb_id) return;

    const mt = cur.media_type === 'tv' ? 'tv' : 'movie';
    const tid = cur.tmdb_id;
    fetch(`/api/v1/discover/credits/${mt}/${tid}?lang=${encodeURIComponent(getLang())}`)
      .then((r) => (r.ok ? r.json() : null))
      .then((d) => {
        const curMt = item?.media_type === 'tv' ? 'tv' : 'movie';
        if (item?.tmdb_id === tid && curMt === mt && d) {
          credits = { directors: d.directors || [], cast: d.cast || [] };
        }
      })
      .catch(() => {});

    if (opened && mt === 'tv') {
      tvSeasonsLoading = true;
      Promise.all([
        fetch('/api/v1/requests/scopes').then((r) => (r.ok ? r.json() : null)).catch(() => null),
        fetch(`/api/v1/discover/tv/${tid}/seasons`).then((r) => (r.ok ? r.json() : null)).catch(() => null),
      ]).then(([sc, sd]) => {
        if (item?.tmdb_id !== tid || item?.media_type !== 'tv') return;
        if (sc) {
          tvScopes = {
            allow_tv_all_seasons: sc.allow_tv_all_seasons !== false,
            allow_tv_seasons: sc.allow_tv_seasons !== false,
            allow_tv_episodes: sc.allow_tv_episodes !== false,
          };
          if (!tvScopes.allow_tv_all_seasons) {
            tvMode = tvScopes.allow_tv_seasons ? 'season' : 'episode';
          }
        }
        if (sd?.seasons?.length) {
          tvSeasons = sd.seasons;
          activeEpSeason = sd.seasons[0].season_number;
          if (tvMode === 'episode') {
            loadSeasonEpisodes(activeEpSeason);
          }
        }
      }).finally(() => {
        if (item?.tmdb_id === tid) tvSeasonsLoading = false;
      });
    }
  });

  let seasonSeq = 0;

  // Sync Watchlist state & lookup active household request ID when a title opens.
  $effect(() => {
    const cur = item;
    if (!cur || !(cur.tmdb_id > 0)) return;
    const mt = cur.media_type === 'tv' ? 'tv' : 'movie';
    const tid = cur.tmdb_id;
    const ctrl = new AbortController();

    fetch('/api/v1/watchlist', { signal: ctrl.signal })
      .then((r) => (r.ok ? r.json() : null))
      .then((d) => {
        if (ctrl.signal.aborted || item?.tmdb_id !== tid) return;
        const list = Array.isArray(d) ? d : (Array.isArray(d?.items) ? d.items : []);
        const hit = list.find((w) => Number(w?.tmdb_id) === tid && (w?.media_type === 'tv' ? 'tv' : 'movie') === mt);
        inWatchlist = Boolean(hit);
        if (hit) autoRequestWhenAvailable = Boolean(hit.auto_request);
      })
      .catch(() => {});

    const mightHaveReq = requested || cur.request_status === 'pending' || cur.request_status === 'approved';
    const inStore = (serverData.mediaRequests || []).some(
      (r) => r?.tmdb_id === tid && (r.media_type === 'tv' ? 'tv' : 'movie') === mt && (r.status === 'pending' || r.status === 'approved')
    );
    if (mightHaveReq && !inStore && !(cur.request_id > 0)) {
      fetch('/api/v1/requests', { signal: ctrl.signal })
        .then((r) => (r.ok ? r.json() : null))
        .then((list) => {
          if (ctrl.signal.aborted || item?.tmdb_id !== tid || !Array.isArray(list)) return;
          const match = list.find(
            (r) => r?.tmdb_id === tid && (r.media_type === 'tv' ? 'tv' : 'movie') === mt && (r.status === 'pending' || r.status === 'approved')
          );
          if (match) fetchedActiveRequest = match;
        })
        .catch(() => {});
    }

    return () => ctrl.abort();
  });

  async function loadSeasonEpisodes(seasonNum) {
    if (!item?.tmdb_id || !seasonNum) return;
    const seq = ++seasonSeq;
    activeEpSeason = seasonNum;
    epsLoading = true;
    seasonEpisodes = [];
    const tid = item.tmdb_id;
    try {
      const res = await fetch(`/api/v1/discover/tv/${tid}/season/${seasonNum}`);
      if (res.ok && seq === seasonSeq && item?.tmdb_id === tid && activeEpSeason === seasonNum) {
        const d = await res.json();
        if (seq === seasonSeq && item?.tmdb_id === tid && activeEpSeason === seasonNum) {
          seasonEpisodes = d.episodes || [];
        }
      }
    } catch {
      // non-fatal network error; user can re-select the season to retry
    } finally {
      if (seq === seasonSeq && item?.tmdb_id === tid) epsLoading = false;
    }
  }

  function toggleSeason(num) {
    pickedSeasons = pickedSeasons.includes(num) ? pickedSeasons.filter((x) => x !== num) : [...pickedSeasons, num];
  }

  function toggleEpisode(sNum, eNum) {
    const k = `${sNum}:${eNum}`;
    pickedEpisodes = pickedEpisodes.includes(k) ? pickedEpisodes.filter((x) => x !== k) : [...pickedEpisodes, k];
  }

  function openPerson(person) {
    if (!person?.id) return;
    selectedPerson = person;
  }

  function notifyWatchlistChanged() {
    if (typeof window !== 'undefined') {
      window.dispatchEvent(new CustomEvent('vibarr:watchlist-changed'));
    }
  }

  async function saveWatchlistEntry(nextAutoReq = autoRequestWhenAvailable) {
    if (!item?.tmdb_id || watchlistBusy) return;
    const mt = item.media_type === 'tv' ? 'tv' : 'movie';
    const tid = item.tmdb_id;
    watchlistBusy = true;
    actionError = '';
    try {
      const res = await fetch('/api/v1/watchlist', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          media_type: mt,
          tmdb_id: tid,
          title: item.title || '',
          year: Number(item.year) || 0,
          poster_path: displayPoster || item.poster_path || item.poster_url || '',
          poster_url: displayPoster || item.poster_url || '',
          auto_request: Boolean(nextAutoReq),
        }),
      });
      if (item?.tmdb_id !== tid) return;
      if (res.ok) {
        const d = await res.json().catch(() => ({}));
        if (item?.tmdb_id !== tid) return;
        inWatchlist = true;
        autoRequestWhenAvailable = Boolean(nextAutoReq) && !d.auto_request_note;
        if (d.auto_request_note) actionError = t(d.auto_request_note);
        notifyWatchlistChanged();
      } else {
        const d = await res.json().catch(() => ({}));
        actionError = d.detail || t('Could not save to Watchlist.');
      }
    } catch {
      if (item?.tmdb_id === tid) actionError = t('Network error updating Watchlist.');
    } finally {
      if (item?.tmdb_id === tid) watchlistBusy = false;
    }
  }

  async function toggleWatchlist() {
    if (!item?.tmdb_id || watchlistBusy) return;
    if (!inWatchlist) {
      await saveWatchlistEntry(autoRequestWhenAvailable);
      return;
    }
    const mt = item.media_type === 'tv' ? 'tv' : 'movie';
    const tid = item.tmdb_id;
    watchlistBusy = true;
    actionError = '';
    try {
      const res = await fetch(`/api/v1/watchlist/${mt}/${tid}`, { method: 'DELETE' });
      if (item?.tmdb_id !== tid) return;
      if (res.ok || res.status === 404) {
        inWatchlist = false;
        notifyWatchlistChanged();
      } else {
        const d = await res.json().catch(() => ({}));
        actionError = d.detail || t('Could not remove from Watchlist.');
      }
    } catch {
      if (item?.tmdb_id === tid) actionError = t('Network error updating Watchlist.');
    } finally {
      if (item?.tmdb_id === tid) watchlistBusy = false;
    }
  }

  async function onToggleAutoRequest(e) {
    const checked = Boolean(e.currentTarget.checked);
    autoRequestWhenAvailable = checked;
    if (inWatchlist) {
      await saveWatchlistEntry(checked);
    }
  }

  async function voteForRequest() {
    const req = activeRequest;
    if (!req?.id || voteBusy) return;
    voteBusy = true;
    actionError = '';
    const reqId = req.id;
    try {
      const res = await fetch(`/api/v1/requests/${reqId}/vote`, { method: 'POST' });
      const d = await res.json().catch(() => ({}));
      if (res.ok) {
        const nextVoted = d?.voted !== undefined ? Boolean(d.voted) : !viewerHasVoted;
        const fallbackCount = nextVoted ? effectiveVoteCount + 1 : Math.max(1, effectiveVoteCount - 1);
        const nextCount = Number(d?.vote_count ?? fallbackCount) || 1;
        voteOverride = { count: nextCount, voted: nextVoted };
        ui.notice = nextVoted
          ? t('Added your +1 — we will notify you as soon as this title is ready to watch.')
          : t('Removed your notification vote.');
        await serverData.refreshAll();
      } else {
        actionError = d.detail || t('Could not record your vote.');
      }
    } catch {
      actionError = t('Network error recording vote.');
    } finally {
      voteBusy = false;
    }
  }

  async function submitVideoIssue(e) {
    e?.preventDefault?.();
    if (!item || issueBusy) return;
    issueBusy = true;
    actionError = '';
    const mt = item.media_type === 'tv' ? 'tv' : 'movie';
    const titleId = Number(item.title_id || localHit?.id || 0);
    try {
      const res = await fetch('/api/v1/issues', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          media_type: mt,
          title_id: titleId,
          rel_path: item.rel_path || '',
          title_name: item.title || '',
          category: issueCategory,
          description: issueDescription.trim(),
        }),
      });
      if (res.ok) {
        issueSubmitted = true;
        showIssueDrawer = false;
        issueDescription = '';
        ui.notice = t('Video issue reported — thank you!');
      } else {
        const d = await res.json().catch(() => ({}));
        actionError = d.detail || t('Could not submit video issue report.');
      }
    } catch {
      actionError = t('Network error reporting video issue.');
    } finally {
      issueBusy = false;
    }
  }

  async function doAdd() {
    if (!item || noMovieSlots) return;
    const target = item;
    const sameTarget = () => Boolean(item) && item.media_type === target.media_type && item.tmdb_id === target.tmdb_id;
    busy = true;
    actionError = '';
    try {
      const slots = [];
      if (slotAny) slots.push({ label: 'Best Available', profile: 'any', edition: 'Standard' });
      if (slot4k) slots.push({ label: '4K DV Remux', profile: '2160p-dv-remux', edition: 'Standard' });
      if (slot1080) slots.push({ label: '1080p Direct-Play', profile: '1080p-direct', edition: 'Standard' });
      if (slotDirectors) slots.push({ label: "Director's Cut", profile: '2160p-dv-remux', edition: "Director's Cut" });
      const res = await onAdd?.(target, slots);
      if (!sameTarget()) return;
      if (typeof res === 'string') { actionError = res; return; }
      handleClose(true);
    } catch (err) {
      if (sameTarget()) actionError = err?.message || 'Failed to add title to library.';
    } finally {
      if (sameTarget()) busy = false;
    }
  }

  async function doRequest() {
    if (!item || missingTVSelection) return;
    const target = item;
    const sameTarget = () => Boolean(item) && item.media_type === target.media_type && item.tmdb_id === target.tmdb_id;
    const targets = [];
    if (target.media_type === 'tv') {
      if (tvMode === 'season') {
        for (const sn of pickedSeasons) targets.push({ scope: 'season', season_number: sn });
      } else if (tvMode === 'episode') {
        for (const k of pickedEpisodes) {
          const [sn, en] = k.split(':').map(Number);
          if (sn > 0 && en > 0) targets.push({ scope: 'episode', season_number: sn, episode_number: en });
        }
      }
    }
    if (requested && targets.length === 0) return;
    busy = true;
    actionError = '';
    try {
      const res = await onRequest?.(target, targets);
      if (!sameTarget()) return;
      if (typeof res === 'string') { actionError = res; return; }
      handleClose(true);
    } catch (err) {
      if (sameTarget()) actionError = err?.message || 'Failed to submit request.';
    } finally {
      if (sameTarget()) busy = false;
    }
  }

  async function doBlacklist(scope) {
    if (!item) return;
    const target = item;
    const sameTarget = () => Boolean(item) && item.media_type === target.media_type && item.tmdb_id === target.tmdb_id;
    busy = true;
    actionError = '';
    try {
      const ok = await onBlacklist?.(target, scope);
      if (!sameTarget()) return;
      if (ok === false) { actionError = t('Could not update blacklist.'); return; }
      handleClose(true);
    } catch (err) {
      if (sameTarget()) actionError = err?.message || 'Failed to update blacklist.';
    } finally {
      if (sameTarget()) busy = false;
    }
  }

  function onKeydown(e) {
    if (e.key !== 'Escape' || !item || busy) return;
    if (selectedPerson) {
      selectedPerson = null;
      return;
    }
    if (moreMenuOpen) {
      moreMenuOpen = false;
      return;
    }
    if (showIssueDrawer) {
      showIssueDrawer = false;
      return;
    }
    if (expandedDetails) {
      closeSeeMore();
      return;
    }
    handleClose();
  }
</script>

<svelte:window onkeydown={onKeydown} />

{#if item}
  <div
    class="md-backdrop"
    class:expanded={expandedDetails}
    use:portal
    role="presentation"
    onclick={(e) => { if (e.target === e.currentTarget) handleClose(); }}
  >
    <div class="md-modal" class:expanded={expandedDetails} role="dialog" aria-modal="true" aria-label={item.title}>
      <div class="md-hero" class:expanded={expandedDetails} style:background-image={displayBackdrop ? `url("${displayBackdrop}")` : 'none'}>
        <div class="md-hero-fade"></div>

        {#if expandedDetails}
          <button type="button" class="md-back-pill" onclick={closeSeeMore}>
            <ArrowLeft size={15} /> {t('Back')}
          </button>
        {/if}

        <div class="md-hero-right">
          {#if expandedDetails && showcase?.theme?.available && showcase?.theme?.audio_url}
            <button
              type="button"
              class="md-theme-pill"
              class:playing={themePlaying}
              onclick={toggleThemePlayback}
              title={showcase.theme.track_name || t('Play Theme Song')}
              aria-label={themePlaying ? t('Mute theme song') : t('Play theme song')}
            >
              {#if themePlaying}
                <Volume2 size={14} />
                <span class="md-eq" aria-hidden="true"><i></i><i></i><i></i></span>
                <span>{t('Theme')}</span>
              {:else}
                <VolumeX size={14} />
                <span>{t('Play Theme')}</span>
              {/if}
            </button>
          {/if}
          <button type="button" class="md-close" disabled={busy} onclick={() => handleClose()} aria-label={t('Close')}><X size={18} /></button>
        </div>
      </div>

      <div class="md-body" class:expanded={expandedDetails}>
        <div class="md-top">
          <div class="md-poster-wrap" class:expanded={expandedDetails}>
            {#if displayPoster}
              <img class="md-poster" src={displayPoster} alt={item.title} />
            {:else}
              <div class="md-poster-ph"><span>{item.title}</span></div>
            {/if}
            {#if requested}
              <span class="md-req-ribbon" aria-label={inLibrary ? t('In Library') : t('Requested')}>{inLibrary ? t('In Library') : t('Requested')}</span>
            {/if}
          </div>

          <div class="md-meta">
            <div class="md-pills">
              <span class="v-pill" class:gold={item.media_type === 'movie'} class:cyan={item.media_type === 'tv'}>
                {item.media_type === 'tv' ? t('TV SERIES') : t('MOVIE')}
              </span>
              {#if item.year}<span class="v-pill tnum">{item.year}</span>{/if}
              {#if expandedDetails && showcase?.runtime_min > 0}
                <span class="v-pill tnum"><Clock size={11} /> {formatRuntime(showcase.runtime_min)}</span>
              {/if}
              {#if expandedDetails && showcase?.network}
                <span class="v-pill">{showcase.network}</span>
              {/if}
              {#if displayRating > 0}
                <span class="md-star tnum"><Star size={13} fill="currentColor" /> {fmtNum(displayRating, 1)}</span>
              {/if}
            </div>
            <h2>{item.title}</h2>
            {#if expandedDetails && showcase?.tagline}
              <p class="md-tagline">“{showcase.tagline}”</p>
            {/if}
            <p class="md-overview" class:clamped={!expandedDetails}>{displayOverview}</p>

            {#if expandedDetails && showcase?.genres?.length > 0}
              <div class="md-genres">
                {#each showcase.genres.slice(0, 5) as g (g)}
                  <span class="md-genre-chip">{g}</span>
                {/each}
                {#if showcase.status}
                  <span class="md-genre-chip status">{showcase.status}</span>
                {/if}
              </div>
            {/if}
          </div>
        </div>

        {#if !expandedDetails}
          <div class="md-teaser-bar">
            {#if effectiveDirectors.length > 0 || effectiveCast.length > 0}
              <div class="md-credit-chips" aria-label={t('Cast & Directors')}>
                {#each effectiveDirectors.slice(0, 2) as d (`qd:${d.id || d.name}`)}
                  {#if d.id > 0}
                    <button type="button" class="md-credit-chip dir" onclick={() => openPerson(d)} title={`${d.role || t('Director')}: ${d.name}`}>
                      <span class="md-chip-role">{d.role || t('Director')}:</span> {d.name}
                    </button>
                  {:else}
                    <span class="md-credit-chip dir static"><span class="md-chip-role">{d.role || t('Director')}:</span> {d.name}</span>
                  {/if}
                {/each}
                {#each effectiveCast.slice(0, 4) as c (`qc:${c.id || c.name}`)}
                  {#if c.id > 0}
                    <button type="button" class="md-credit-chip" onclick={() => openPerson(c)} title={c.role ? `${c.name} — ${c.role}` : c.name}>
                      {c.name}
                    </button>
                  {:else}
                    <span class="md-credit-chip static">{c.name}</span>
                  {/if}
                {/each}
              </div>
            {:else if compactCreditsLine}
              <p class="md-credits-teaser" title={compactCreditsLine}>{compactCreditsLine}</p>
            {:else}
              <p class="md-credits-teaser muted">{t('Full cast, details & soundtrack preview')}</p>
            {/if}
            {#if item.tmdb_id > 0}
              <button type="button" class="md-seemore-btn" onclick={openSeeMore}>
                <Music size={13} /> {t('See More')} <ChevronRight size={14} />
              </button>
            {/if}
          </div>
        {/if}

        {#if expandedDetails}
          {#if showcaseLoading && effectiveDirectors.length === 0 && effectiveCast.length === 0}
            <p class="md-sub-note">{t('Loading showcase details…')}</p>
          {:else if effectiveDirectors.length > 0 || effectiveCast.length > 0}
            <section class="md-cast-section" aria-label={t('Cast & Crew')}>
              <span class="md-slots-lbl"><Users size={14} /> {t('Cast & Directors')}</span>
              <div class="md-cast-rail">
                {#each effectiveDirectors as d (`d:${d.id || d.name}`)}
                  {#if d.id > 0}
                    <button type="button" class="md-cast-card dir" onclick={() => openPerson(d)}>
                      <div class="md-cast-photo">
                        {#if d.profile_url}
                          <img src={d.profile_url} alt={d.name} loading="lazy" />
                        {:else}
                          <span>{personInitials(d.name)}</span>
                        {/if}
                      </div>
                      <strong title={d.name}>{d.name}</strong>
                      <span class="md-cast-role dir-role" title={d.role || t('Director')}>{d.role || t('Director')}</span>
                    </button>
                  {:else}
                    <div class="md-cast-card dir static">
                      <div class="md-cast-photo"><span>{personInitials(d.name)}</span></div>
                      <strong title={d.name}>{d.name}</strong>
                      <span class="md-cast-role dir-role">{d.role || t('Director')}</span>
                    </div>
                  {/if}
                {/each}
                {#each effectiveCast as c (`c:${c.id || c.name}`)}
                  {#if c.id > 0}
                    <button type="button" class="md-cast-card" onclick={() => openPerson(c)}>
                      <div class="md-cast-photo">
                        {#if c.profile_url}
                          <img src={c.profile_url} alt={c.name} loading="lazy" />
                        {:else}
                          <span>{personInitials(c.name)}</span>
                        {/if}
                      </div>
                      <strong title={c.name}>{c.name}</strong>
                      {#if c.role}
                        <span class="md-cast-role" title={c.role}>{c.role}</span>
                      {/if}
                    </button>
                  {:else}
                    <div class="md-cast-card static">
                      <div class="md-cast-photo"><span>{personInitials(c.name)}</span></div>
                      <strong title={c.name}>{c.name}</strong>
                      {#if c.role}<span class="md-cast-role">{c.role}</span>{/if}
                    </div>
                  {/if}
                {/each}
              </div>
            </section>
          {/if}
        {/if}

        {#if item.media_type === 'tv' && canRequestGranular && tvSeasons.length > 0}
          <div class="md-slots">
            <span class="md-slots-lbl"><Tv size={14} /> {t('TV Request Scope')}</span>
            <div class="md-slot-row">
              {#if tvScopes.allow_tv_all_seasons}
                <button type="button" class="slot-pill" class:on={tvMode === 'title'} onclick={() => (tvMode = 'title')}>
                  {t('Entire Show (Default)')}
                </button>
              {/if}
              {#if tvScopes.allow_tv_seasons}
                <button type="button" class="slot-pill" class:on={tvMode === 'season'} onclick={() => (tvMode = 'season')}>
                  {t('Specific Seasons')}
                </button>
              {/if}
              {#if tvScopes.allow_tv_episodes}
                <button
                  type="button"
                  class="slot-pill"
                  class:on={tvMode === 'episode'}
                  onclick={() => {
                    tvMode = 'episode';
                    if (seasonEpisodes.length === 0 && activeEpSeason > 0) loadSeasonEpisodes(activeEpSeason);
                  }}
                >
                  {t('Single Episodes')}
                </button>
              {/if}
            </div>

            {#if tvMode === 'season'}
              <div class="md-slot-row" style="margin-top:8px;">
                {#each tvSeasons as se (se.season_number)}
                  <button
                    type="button"
                    class="slot-pill"
                    class:on={pickedSeasons.includes(se.season_number)}
                    onclick={() => toggleSeason(se.season_number)}
                  >
                    {t('Season')} {se.season_number} {#if se.episode_count > 0}({se.episode_count}){/if}
                  </button>
                {/each}
              </div>
              {#if pickedSeasons.length === 0}
                <p class="md-slot-warn">{t('Select at least one season to request.')}</p>
              {/if}
            {:else if tvMode === 'episode'}
              <div class="md-ep-bar">
                <select
                  id="md-ep-season-select"
                  name="md_ep_season_select"
                  class="v-input"
                  aria-label={t('Choose Season')}
                  value={activeEpSeason}
                  onchange={(e) => loadSeasonEpisodes(Number(e.currentTarget.value))}
                >
                  {#each tvSeasons as se (se.season_number)}
                    <option value={se.season_number}>{t('Season')} {se.season_number}</option>
                  {/each}
                </select>
                {#if pickedEpisodes.length > 0}
                  <span class="v-pill emerald tnum">{pickedEpisodes.length} {t('selected')}</span>
                {/if}
              </div>
              {#if epsLoading}
                <p class="md-sub-note">{t('Loading episodes…')}</p>
              {:else}
                <div class="md-ep-list">
                  {#each seasonEpisodes as ep (ep.episode_number)}
                    {@const ek = `${activeEpSeason}:${ep.episode_number}`}
                    <button
                      type="button"
                      class="md-ep-pill"
                      class:on={pickedEpisodes.includes(ek)}
                      onclick={() => toggleEpisode(activeEpSeason, ep.episode_number)}
                    >
                      <span class="tnum">E{String(ep.episode_number).padStart(2, '0')}</span>
                      <span>{ep.name || `${t('Episode')} ${ep.episode_number}`}</span>
                    </button>
                  {/each}
                </div>
              {/if}
              {#if pickedEpisodes.length === 0}
                <p class="md-slot-warn">{t('Select at least one episode to request.')}</p>
              {/if}
            {/if}
          </div>
        {/if}

        {#if canAdd && !inLibrary && item.media_type === 'movie'}
          <div class="md-slots">
            <span class="md-slots-lbl"><Layers size={14} /> {t('Quality Slots (Multi-Version)')}</span>
            <div class="md-slot-row">
              <label class="slot-pill" class:on={slotAny}><input id="mediadetailmodal-input-0" name="mediadetailmodal_input_0" type="checkbox" bind:checked={slotAny} hidden /> {t('No Profile (Best Available)')}</label>
              <label class="slot-pill" class:on={slot4k}><input id="mediadetailmodal-input-1" name="mediadetailmodal_input_1" type="checkbox" bind:checked={slot4k} hidden /> 4K DV Remux</label>
              <label class="slot-pill" class:on={slot1080}><input id="mediadetailmodal-input-2" name="mediadetailmodal_input_2" type="checkbox" bind:checked={slot1080} hidden /> 1080p Direct-Play</label>
              <label class="slot-pill" class:on={slotDirectors}><input id="mediadetailmodal-input-3" name="mediadetailmodal_input_3" type="checkbox" bind:checked={slotDirectors} hidden /> Director's Cut</label>
            </div>
            {#if noMovieSlots}
              <p class="md-slot-warn">{t('Select at least one quality slot to add this movie.')}</p>
            {/if}
          </div>
        {/if}

        {#if isUnreleased && item.tmdb_id > 0}
          <div class="md-wl-unreleased">
            <label class="md-autoreq-chk">
              <input
                id="md-watchlist-autoreq"
                name="md_watchlist_autoreq"
                type="checkbox"
                checked={autoRequestWhenAvailable}
                disabled={watchlistBusy}
                onchange={onToggleAutoRequest}
              />
              <span>{t('Auto-request when available')}</span>
            </label>
          </div>
        {/if}

        {#if showIssueDrawer && canReportIssue}
          <form class="md-issue-drawer" onsubmit={submitVideoIssue}>
            <div class="md-issue-head">
              <span class="md-slots-lbl" style="margin-bottom:0;"><Flag size={13} /> {t('Report Video Issue')}</span>
              <button type="button" class="v-btn-ghost xs-b" onclick={() => (showIssueDrawer = false)}>{t('Cancel')}</button>
            </div>
            <div class="md-issue-chips" role="group" aria-label={t('Issue category')}>
              {#each ISSUE_CATEGORIES as cat (cat.value)}
                <button
                  type="button"
                  class="md-issue-chip"
                  class:active={issueCategory === cat.value}
                  aria-pressed={issueCategory === cat.value}
                  onclick={() => (issueCategory = cat.value)}
                >
                  {t(cat.label)}
                </button>
              {/each}
            </div>
            <div class="md-issue-row">
              <input
                id="md-issue-desc"
                name="md_issue_desc"
                type="text"
                class="v-input md-issue-in"
                placeholder={t('Optional details (e.g. freezes around 15m, out-of-sync audio)…')}
                aria-label={t('Issue details')}
                maxlength="500"
                bind:value={issueDescription}
              />
              <button type="submit" class="v-btn sm-bl" disabled={issueBusy}>
                {issueBusy ? t('Sending…') : t('Submit Report')}
              </button>
            </div>
          </form>
        {/if}

        {#if actionError}
          <div class="md-err" role="alert">{actionError}</div>
        {/if}

        <div class="md-actions">
          {#if setupAction}
            <div class="md-setup-bar">
              <span>{t(setupAction.hint)}</span>
              <button type="button" class="v-btn" onclick={() => onSetup?.(setupAction.route)}>
                <Wrench size={15} /> {t(setupAction.label)}
              </button>
            </div>
          {:else}
            <div class="md-primary-acts">
              {#if canWatch}
                <button type="button" class="v-btn" onclick={watchNow}>
                  <Play size={15} fill="currentColor" /> {t('Watch Now')}
                </button>
              {/if}
              {#if !canAdd && !requestsForMembers && !inLibrary}
                <p class="md-req-off">{t('Requests are turned off for household accounts right now. Ask the owner if you would like something added.')}</p>
              {:else if activeRequest?.id > 0 && !inLibrary && tvMode === 'title'}
                <button
                  type="button"
                  class="md-req-btn vote"
                  class:active={viewerHasVoted}
                  aria-pressed={viewerHasVoted}
                  disabled={busy || voteBusy}
                  onclick={voteForRequest}
                >
                  {#if viewerHasVoted}
                    <Check size={15} /> {t('Notifying You')} <span class="tnum">({effectiveVoteCount})</span>
                  {:else}
                    <ThumbsUp size={15} /> {t('+1 Notify Me Too')} <span class="tnum">({effectiveVoteCount})</span>
                  {/if}
                </button>
              {:else if ((requested && tvMode === 'title') || (inLibrary && !canAdd && !requestsForMembers)) && !(canWatch && inLibrary && tvMode === 'title')}
                <button type="button" class="md-req-btn requested" disabled>
                  <Check size={15} /> {inLibrary ? t('In Library') : t('Already Requested')}
                </button>
              {:else if !(canWatch && inLibrary && tvMode === 'title')}
                <button type="button" class="md-req-btn" disabled={busy || missingTVSelection} onclick={doRequest}>
                  <Inbox size={15} /> {tvMode === 'season' ? t('Request Selected Seasons') : tvMode === 'episode' ? t('Request Selected Episodes') : t('Request Title')}
                </button>
              {/if}
              {#if canAdd && !inLibrary}
                <button type="button" class="v-btn" disabled={busy || noMovieSlots} onclick={doAdd}>
                  <Plus size={15} /> {busy ? t('Adding…') : t('Add to Library')}
                </button>
              {/if}
              {#if item.tmdb_id > 0}
                <button
                  type="button"
                  class="v-btn-ghost sm-bl md-wl-btn"
                  class:active={inWatchlist}
                  aria-pressed={inWatchlist}
                  disabled={watchlistBusy}
                  onclick={toggleWatchlist}
                  title={inWatchlist ? t('Remove from your Watchlist') : t('Save to your Watchlist')}
                >
                  <Bookmark size={14} fill={inWatchlist ? 'currentColor' : 'none'} />
                  {inWatchlist ? t('Watchlisted') : t('Watchlist')}
                </button>
              {/if}
            </div>
          {/if}
          <div class="md-bl-acts">
            <div class="md-more-wrap">
              <button
                type="button"
                class="v-btn-ghost sm-bl"
                aria-haspopup="menu"
                aria-expanded={moreMenuOpen}
                aria-label={t('More')}
                title={t('More')}
                onclick={() => (moreMenuOpen = !moreMenuOpen)}
              >
                <MoreHorizontal size={15} /> {t('More')}
              </button>
              {#if moreMenuOpen}
                <div class="md-more-menu" role="menu">
                  {#if canReportIssue}
                    <button
                      type="button"
                      role="menuitem"
                      class="md-more-item"
                      disabled={busy || issueBusy}
                      onclick={() => { moreMenuOpen = false; showIssueDrawer = !showIssueDrawer; issueSubmitted = false; }}
                    >
                      <Flag size={13} /> {issueSubmitted ? t('Issue Reported') : t('Report Video Issue')}
                    </button>
                  {/if}
                  <button
                    type="button"
                    role="menuitem"
                    class="md-more-item"
                    disabled={busy}
                    onclick={() => { moreMenuOpen = false; doBlacklist('personal'); }}
                  >
                    <EyeOff size={14} /> {t('Hide for Me')}
                  </button>
                  {#if canAdd && requestsForMembers}
                    <button
                      type="button"
                      role="menuitem"
                      class="md-more-item danger"
                      disabled={busy}
                      onclick={() => { moreMenuOpen = false; doBlacklist('global'); }}
                    >
                      <Ban size={14} /> {t('Hide for Everyone')}
                    </button>
                  {/if}
                </div>
              {/if}
            </div>
          </div>
        </div>
      </div>
    </div>
  </div>
{/if}

<PersonFilmographyModal
  person={selectedPerson}
  {canAdd}
  requestedKeys={discovery.requestedKeys}
  {setupAction}
  {onSetup}
  onClose={() => (selectedPerson = null)}
  onCloseAll={() => { selectedPerson = null; handleClose(true); }}
  onSelectItem={(cr) => { selectedPerson = null; onSelectItem?.(cr); }}
  {onAdd}
  {onRequest}
/>

<style>
  .md-req-off { margin: 0; font-size: 0.86rem; color: var(--muted); line-height: 1.45; }
  .md-backdrop {
    position: fixed; inset: 0; z-index: 200;
    background: rgba(6, 10, 19, 0.8);
    backdrop-filter: blur(8px); -webkit-backdrop-filter: blur(8px);
    display: grid; place-items: center; padding: 20px;
    animation: vFadeRise 0.18s ease;
  }
  .md-modal {
    width: 100%; max-width: 650px; max-height: calc(100dvh - 40px); overflow-y: auto;
    border-radius: 18px;
    background: #111827; border: 1px solid rgba(99, 102, 241, 0.24);
    box-shadow: 0 24px 64px rgba(0, 0, 0, 0.65);
    transition: max-width 0.2s ease;
    animation: vFadeRise 0.18s ease;
  }
  .md-modal.expanded {
    max-width: 860px;
  }
  .md-hero {
    position: relative; height: 196px; background-color: #1e293b;
    background-size: cover; background-position: center 22%;
    transition: height 0.2s ease;
  }
  .md-hero.expanded {
    height: 268px;
  }
  .md-hero-fade {
    position: absolute; inset: 0;
    background: linear-gradient(180deg, rgba(17, 24, 39, 0.3) 0%, rgba(17, 24, 39, 0.68) 60%, rgba(17, 24, 39, 0.99) 100%);
  }
  .md-back-pill {
    position: absolute; top: 14px; left: 14px; z-index: 3;
    display: inline-flex; align-items: center; gap: 6px;
    height: 34px; padding: 0 13px; border-radius: 999px;
    border: 1px solid rgba(255, 255, 255, 0.18);
    background: rgba(15, 23, 42, 0.8); backdrop-filter: blur(8px); -webkit-backdrop-filter: blur(8px);
    color: #f8fafc; font-size: 0.8rem; font-weight: 700; cursor: pointer;
  }
  .md-back-pill:hover { border-color: #818cf8; color: #fff; }
  .md-hero-right {
    position: absolute; top: 14px; right: 14px; z-index: 3;
    display: flex; align-items: center; gap: 8px;
  }
  .md-theme-pill {
    display: inline-flex; align-items: center; gap: 6px;
    height: 34px; padding: 0 12px; border-radius: 999px;
    border: 1px solid rgba(129, 140, 248, 0.38);
    background: rgba(15, 23, 42, 0.82); backdrop-filter: blur(8px); -webkit-backdrop-filter: blur(8px);
    color: #e2e8f0; font-size: 0.78rem; font-weight: 700; cursor: pointer;
    transition: all 0.15s ease;
  }
  .md-theme-pill:hover { border-color: #818cf8; color: #fff; }
  .md-theme-pill.playing {
    background: rgba(99, 102, 241, 0.28);
    border-color: rgba(165, 180, 252, 0.65);
    color: #e0e7ff;
  }
  .md-eq { display: inline-flex; align-items: flex-end; gap: 2px; height: 11px; }
  .md-eq i {
    display: block; width: 2px; border-radius: 2px; background: #a5b4fc;
    animation: mdEq 0.75s ease-in-out infinite alternate;
  }
  .md-eq i:nth-child(1) { height: 5px; animation-delay: 0s; }
  .md-eq i:nth-child(2) { height: 10px; animation-delay: 0.18s; }
  .md-eq i:nth-child(3) { height: 6px; animation-delay: 0.35s; }
  @keyframes mdEq { from { transform: scaleY(0.45); } to { transform: scaleY(1); } }

  .md-close {
    width: 34px; height: 34px; border-radius: 9px;
    border: 1px solid rgba(255, 255, 255, 0.15);
    background: rgba(15, 23, 42, 0.78); color: #e2e8f0;
    display: grid; place-items: center; cursor: pointer;
  }
  .md-close:hover { border-color: #818cf8; color: #fff; }

  .md-body { padding: 0 24px 24px; margin-top: -82px; position: relative; z-index: 2; }
  .md-body.expanded { margin-top: -108px; padding: 0 28px 28px; }
  .md-top { display: flex; gap: 20px; align-items: flex-end; }
  .md-poster-wrap {
    position: relative; width: 124px; height: 186px; border-radius: 12px; overflow: hidden; flex-shrink: 0;
    border: 2px solid rgba(99, 102, 241, 0.35); box-shadow: 0 12px 30px rgba(0, 0, 0, 0.55);
  }
  .md-poster-wrap.expanded {
    width: 148px; height: 222px;
  }
  .md-poster, .md-poster-ph {
    width: 100%; height: 100%; object-fit: cover; display: block;
  }
  .md-req-ribbon {
    position: absolute;
    top: 15px;
    right: -30px;
    width: 108px;
    padding: 3px 0;
    text-align: center;
    transform: rotate(45deg);
    font-size: 0.54rem;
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
  .md-poster-ph {
    display: grid; place-items: center; padding: 12px; text-align: center;
    background: #1e293b; color: #94a3b8; font-size: 0.78rem; font-weight: 600;
  }
  .md-meta { flex: 1; min-width: 0; padding-bottom: 4px; }
  .md-pills { display: flex; align-items: center; gap: 7px; flex-wrap: wrap; margin-bottom: 8px; }
  .md-star { display: inline-flex; align-items: center; gap: 4px; color: #fbbf24; font-weight: 700; font-size: 0.84rem; }
  .md-meta h2 { margin: 0; font-size: 1.44rem; font-weight: 800; color: #f8fafc; line-height: 1.18; }
  .md-tagline { margin: 6px 0 0; font-size: 0.84rem; font-style: italic; color: #a5b4fc; }
  .md-overview { margin: 9px 0 0; font-size: 0.86rem; color: #cbd5e1; line-height: 1.56; }
  .md-overview.clamped {
    display: -webkit-box;
    -webkit-line-clamp: 3;
    line-clamp: 3;
    -webkit-box-orient: vertical;
    overflow: hidden;
  }
  .md-genres { display: flex; flex-wrap: wrap; gap: 6px; margin-top: 11px; }
  .md-genre-chip {
    padding: 3px 9px; border-radius: 999px; font-size: 0.7rem; font-weight: 600;
    background: rgba(30, 41, 59, 0.85); border: 1px solid rgba(148, 163, 184, 0.2); color: #cbd5e1;
  }
  .md-genre-chip.status { border-color: rgba(16, 185, 129, 0.35); color: #6ee7b7; background: rgba(16, 185, 129, 0.1); }

  /* Compact 1-line teaser + See More button (replaces noisy pill cloud on quick view) */
  .md-teaser-bar {
    margin-top: 14px;
    padding: 10px 13px;
    border-radius: 11px;
    background: rgba(15, 23, 42, 0.68);
    border: 1px solid rgba(148, 163, 184, 0.14);
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 12px;
  }
  .md-credits-teaser {
    margin: 0;
    font-size: 0.78rem;
    color: #cbd5e1;
    white-space: nowrap;
    overflow: hidden;
    text-overflow: ellipsis;
    min-width: 0;
    flex: 1;
  }
  .md-credits-teaser.muted { color: #94a3b8; }
  .md-seemore-btn {
    display: inline-flex;
    align-items: center;
    gap: 5px;
    flex-shrink: 0;
    height: 30px;
    padding: 0 11px;
    border-radius: 999px;
    border: 1px solid rgba(129, 140, 248, 0.42);
    background: rgba(99, 102, 241, 0.18);
    color: #c7d2fe;
    font-size: 0.76rem;
    font-weight: 700;
    cursor: pointer;
    transition: all 0.15s ease;
  }
  .md-seemore-btn:hover {
    background: rgba(99, 102, 241, 0.32);
    border-color: #818cf8;
    color: #fff;
  }

  /* Portrait cast rail inside expanded See More view */
  .md-cast-section { margin-top: 20px; }
  .md-cast-rail {
    display: flex;
    gap: 12px;
    overflow-x: auto;
    padding: 4px 2px 10px;
    scrollbar-width: thin;
  }
  .md-cast-card {
    flex: 0 0 96px;
    width: 96px;
    padding: 0;
    border: none;
    background: transparent;
    text-align: left;
    color: #f8fafc;
    cursor: pointer;
    display: flex;
    flex-direction: column;
    gap: 5px;
  }
  .md-cast-card.static { cursor: default; }
  .md-cast-photo {
    width: 96px;
    height: 118px;
    border-radius: 11px;
    overflow: hidden;
    background: linear-gradient(155deg, #1e293b, #0f172a);
    border: 1px solid rgba(148, 163, 184, 0.2);
    display: grid;
    place-items: center;
    color: #94a3b8;
    font-size: 1rem;
    font-weight: 800;
    transition: border-color 0.15s ease, transform 0.15s ease;
  }
  .md-cast-card.dir .md-cast-photo { border-color: rgba(245, 158, 11, 0.48); }
  .md-cast-card:hover .md-cast-photo { border-color: #818cf8; transform: translateY(-2px); }
  .md-cast-photo img { width: 100%; height: 100%; object-fit: cover; object-position: center 18%; display: block; }
  .md-cast-card strong {
    font-size: 0.76rem;
    line-height: 1.2;
    white-space: nowrap;
    overflow: hidden;
    text-overflow: ellipsis;
  }
  .md-cast-role {
    font-size: 0.68rem;
    color: #94a3b8;
    line-height: 1.2;
    white-space: nowrap;
    overflow: hidden;
    text-overflow: ellipsis;
  }
  .md-cast-role.dir-role { color: #fbbf24; font-weight: 600; }

  .md-slots {
    margin-top: 16px; padding: 13px 15px; border-radius: 12px;
    background: rgba(15, 23, 42, 0.72); border: 1px solid rgba(71, 85, 105, 0.35);
  }
  .md-slots-lbl { display: inline-flex; align-items: center; gap: 6px; font-size: 0.74rem; font-weight: 700; text-transform: uppercase; letter-spacing: 0.08em; color: #a5b4fc; margin-bottom: 9px; }
  .md-slot-row { display: flex; gap: 8px; flex-wrap: wrap; }
  .slot-pill {
    padding: 6px 13px; border-radius: 8px; font-size: 0.8rem; font-weight: 600;
    border: 1px solid rgba(71, 85, 105, 0.45); background: rgba(30, 41, 59, 0.6);
    color: #94a3b8; cursor: pointer; transition: all 0.14s ease;
  }
  .slot-pill.on { background: rgba(99, 102, 241, 0.2); border-color: #6366f1; color: #e0e7ff; }
  .md-slot-warn { margin: 8px 0 0; font-size: 0.76rem; color: #fbbf24; }
  .md-err {
    margin-top: 14px; padding: 9px 12px; border-radius: 9px;
    background: rgba(244, 63, 94, 0.14); border: 1px solid rgba(244, 63, 94, 0.35);
    color: #fda4af; font-size: 0.82rem;
  }

  .md-actions {
    margin-top: 18px; padding-top: 15px; border-top: 1px solid rgba(71, 85, 105, 0.3);
    display: flex; justify-content: space-between; align-items: center; gap: 12px; flex-wrap: wrap;
  }
  .md-setup-bar {
    width: 100%; display: flex; align-items: center; justify-content: space-between; gap: 12px; flex-wrap: wrap;
    padding: 12px 14px; border-radius: 10px;
    background: rgba(99, 102, 241, 0.12); border: 1px solid rgba(99, 102, 241, 0.34);
    color: #c7d2fe; font-size: 0.82rem; line-height: 1.45;
  }
  .md-setup-bar span { flex: 1; min-width: 180px; }
  .md-primary-acts, .md-bl-acts { display: flex; gap: 9px; flex-wrap: wrap; }
  .md-req-btn {
    display: inline-flex; align-items: center; gap: 7px; height: 40px; padding: 0 17px;
    border-radius: 10px; border: none; background: var(--amber-gradient); color: #0f172a;
    font-size: 0.86rem; font-weight: 700; cursor: pointer;
    box-shadow: 0 3px 12px rgba(245, 158, 11, 0.28);
  }
  .md-req-btn:hover { filter: brightness(1.07); transform: translateY(-1px); }
  .md-req-btn.requested {
    background: rgba(16, 185, 129, 0.18);
    color: #6ee7b7;
    border: 1px solid rgba(16, 185, 129, 0.42);
    box-shadow: none;
    cursor: default;
  }
  .md-req-btn.requested:hover { filter: none; transform: none; }
  .md-req-btn.vote {
    background: rgba(99, 102, 241, 0.22);
    color: #e0e7ff;
    border: 1px solid rgba(129, 140, 248, 0.55);
    box-shadow: none;
  }
  .md-req-btn.vote.active {
    background: rgba(16, 185, 129, 0.2);
    color: #6ee7b7;
    border-color: rgba(16, 185, 129, 0.48);
  }
  .sm-bl { height: 36px; font-size: 0.8rem; padding: 0 12px; }
  .md-wl-btn.active {
    background: rgba(245, 158, 11, 0.18);
    border-color: rgba(251, 191, 36, 0.55);
    color: #fde68a;
  }
  .md-wl-unreleased {
    margin-top: 12px; padding: 8px 12px; border-radius: 10px;
    background: rgba(245, 158, 11, 0.08); border: 1px solid rgba(245, 158, 11, 0.25);
  }
  .md-autoreq-chk {
    display: inline-flex; align-items: center; gap: 8px;
    font-size: 0.79rem; font-weight: 600; color: #fde68a; cursor: pointer;
  }
  .md-autoreq-chk input { accent-color: #f59e0b; width: 15px; height: 15px; margin: 0; cursor: pointer; }

  .md-credit-chips {
    display: flex; align-items: center; gap: 6px; flex-wrap: wrap; flex: 1; min-width: 0;
  }
  .md-credit-chip {
    display: inline-flex; align-items: center; gap: 4px;
    padding: 3px 9px; border-radius: 999px;
    border: 1px solid rgba(148, 163, 184, 0.24);
    background: rgba(30, 41, 59, 0.72); color: #e2e8f0;
    font-size: 0.74rem; font-weight: 600; cursor: pointer;
    transition: border-color 0.14s ease, background 0.14s ease;
  }
  .md-credit-chip:hover:not(.static) {
    border-color: #818cf8; background: rgba(99, 102, 241, 0.22); color: #fff;
  }
  .md-credit-chip.dir { border-color: rgba(245, 158, 11, 0.38); }
  .md-credit-chip.static { cursor: default; }
  .md-chip-role { color: #fbbf24; font-weight: 700; }

  .md-issue-drawer {
    margin-top: 14px; padding: 12px 14px; border-radius: 11px;
    background: rgba(15, 23, 42, 0.82); border: 1px solid rgba(245, 158, 11, 0.32);
    display: flex; flex-direction: column; gap: 9px;
  }
  .md-issue-head { display: flex; align-items: center; justify-content: space-between; gap: 10px; }
  .md-issue-chips { display: flex; flex-wrap: wrap; gap: 6px; }
  .md-issue-chip {
    padding: 5px 10px; border-radius: 8px;
    border: 1px solid rgba(148, 163, 184, 0.24);
    background: rgba(30, 41, 59, 0.7); color: #cbd5e1;
    font-size: 0.75rem; font-weight: 600; cursor: pointer;
  }
  .md-issue-chip:hover { border-color: rgba(251, 191, 36, 0.5); color: #fff; }
  .md-issue-chip.active {
    background: rgba(245, 158, 11, 0.22);
    border-color: rgba(251, 191, 36, 0.65);
    color: #fde68a;
  }
  .md-issue-row { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
  .md-issue-in { flex: 1 1 220px; height: 36px; font-size: 0.8rem; }

  .md-sub-note { margin: 10px 0 0; font-size: 0.78rem; color: #94a3b8; }
  .md-ep-bar { display: flex; align-items: center; gap: 8px; margin-top: 8px; }
  .md-ep-bar select { max-width: 180px; }
  .md-ep-list {
    display: grid; grid-template-columns: repeat(auto-fill, minmax(180px, 1fr)); gap: 6px;
    margin-top: 8px; max-height: 165px; overflow-y: auto;
  }
  .md-ep-pill {
    display: flex; align-items: center; gap: 6px; padding: 6px 9px; border-radius: 8px;
    text-align: left; font-size: 0.75rem; cursor: pointer;
    background: rgba(15, 23, 42, 0.75); border: 1px solid rgba(148, 163, 184, 0.22); color: #cbd5e1;
  }
  .md-ep-pill.on { background: rgba(99, 102, 241, 0.25); border-color: #818cf8; color: #fff; }

  .md-more-wrap { position: relative; }
  .md-more-menu {
    position: absolute; right: 0; bottom: calc(100% + 6px); z-index: 30;
    min-width: 185px; padding: 6px; border-radius: 11px;
    background: rgba(15, 23, 42, 0.96); border: 1px solid rgba(148, 163, 184, 0.24);
    box-shadow: 0 12px 30px rgba(0, 0, 0, 0.45);
    display: flex; flex-direction: column; gap: 2px;
  }
  .md-more-item {
    display: flex; align-items: center; gap: 8px; width: 100%; padding: 8px 10px;
    border: none; border-radius: 8px; background: transparent; color: #e2e8f0;
    font-size: 0.8rem; font-weight: 600; text-align: left; cursor: pointer;
  }
  .md-more-item:hover { background: rgba(99, 102, 241, 0.2); color: #fff; }
  .md-more-item.danger { color: #fda4af; }
  .md-more-item.danger:hover { background: rgba(244, 63, 94, 0.18); color: #fecdd3; }

  @media (prefers-reduced-motion: reduce) {
    .md-eq i { animation: none; }
  }

  @media (max-width: 640px) {
    .md-backdrop { padding: 10px; }
    .md-backdrop.expanded { padding: 0; }
    .md-modal { max-height: calc(100dvh - 20px); }
    .md-modal.expanded {
      max-width: 100%;
      height: 100dvh;
      max-height: 100dvh;
      border-radius: 0;
      border: none;
    }
    .md-hero { height: 132px; }
    .md-hero.expanded { height: 190px; }
    .md-body { padding: 0 15px 18px; margin-top: -54px; }
    .md-body.expanded { padding: 0 16px 24px; margin-top: -66px; }
    .md-top { gap: 13px; align-items: flex-end; }
    .md-poster-wrap { width: 84px; height: 126px; }
    .md-poster-wrap.expanded { width: 98px; height: 147px; }
    .md-meta h2 { font-size: 1.18rem; }
    .md-overview { font-size: 0.82rem; }
    .md-teaser-bar { flex-direction: column; align-items: stretch; gap: 8px; }
    .md-seemore-btn { justify-content: center; }
    .md-cast-card { flex: 0 0 82px; width: 82px; }
    .md-cast-photo { width: 82px; height: 100px; }
    .md-actions { flex-direction: column; align-items: stretch; }
    .md-primary-acts, .md-bl-acts { width: 100%; }
    .md-primary-acts > :global(button), .md-bl-acts > :global(button) { flex: 1; justify-content: center; }
  }
</style>
