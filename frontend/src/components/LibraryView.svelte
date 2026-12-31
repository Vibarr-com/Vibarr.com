<script>
  import { untrack } from 'svelte';
  import { t, tf } from '../lib/i18n.svelte.js';
  import { confirmAction, confirmState } from '../lib/stores/confirm.svelte.js';
  import { portal } from '../lib/portal.js';
  import { apiGet, apiPost, apiPut, apiPatch, apiDelete, apiErrorMessage, ApiError } from '../lib/api/client.js';
  import { compareTitles, matchesLibraryQuery, mergeById } from '../lib/stores/libraryLoader.js';
  import {
    Film, Tv, Plus, Trash2, Layers, Search, X, ArrowLeftRight,
    Pin, Eye, EyeOff, ChevronRight, ChevronDown, RefreshCw, Lock, Play,
    LayoutGrid, List, Zap, HardDrive
  } from '@lucide/svelte';
  import ReleaseSearchModal from './ReleaseSearchModal.svelte';
  import RemoveTitleModal from './RemoveTitleModal.svelte';
  import OnDemandStreamModal from './watch/OnDemandStreamModal.svelte';
  import TmdbPicker from './TmdbPicker.svelte';
  import NumericSelect from './NumericSelect.svelte';
  import LibraryRootSelect from './LibraryRootSelect.svelte';
  import UpgradeRadarPanel from './UpgradeRadarPanel.svelte';

  const curYear = new Date().getFullYear();
  const yearOptions = [
    { value: 0, label: 'Not sure' },
    { value: curYear + 1, label: `${curYear + 1} (Upcoming)` },
    { value: curYear, label: `${curYear} (Current)` },
    { value: curYear - 1, label: `${curYear - 1}` },
    { value: curYear - 2, label: `${curYear - 2}` },
    { value: curYear - 3, label: `${curYear - 3}` },
  ];
  const seasonCountOptions = [1, 2, 3, 4, 5, 6, 8, 10, 12].map((n) => ({
    value: n,
    label: `${n} ${n === 1 ? 'Season' : 'Seasons'}`,
  }));
  const epsPerSeasonOptions = [6, 8, 10, 12, 13, 20, 24].map((n) => ({
    value: n,
    label: `${n} Episodes`,
  }));

  const VIEW_MODE_KEY = 'vibarr_library_view_mode';

  let {
    library,
    profiles = [],
    isOwner = false,
    playerEnabled = true,
    mediaScope = 'both',
    deliveryMode = 'both',
    canStreamOnDemand = false,
    initialTab = 'movies',
    onRefresh,
    onNotice,
    onPlayPath,
    onOpenMigration,
    onOpenVPN,
    onOpenIndexers,
    onOpenClients,
  } = $props();

  const movies = $derived(library.movies.items);
  const tvSeries = $derived(library.tv.items);
  // Titles found by the server search stay reachable even when their page is not loaded yet.
  const knownMovies = $derived(mergeById(movies, library.searchResults.movies));
  const knownSeries = $derived(mergeById(tvSeries, library.searchResults.tv));

  let tab = $state('movies');
  $effect(() => {
    if (mediaScope === 'movies') tab = 'movies';
    else if (mediaScope === 'tv') tab = 'tv';
    else if (initialTab) tab = initialTab;
  });

  let viewMode = $state((() => {
    try {
      return localStorage.getItem(VIEW_MODE_KEY) === 'list' ? 'list' : 'posters';
    } catch {
      return 'posters';
    }
  })());
  function setViewMode(mode) {
    viewMode = mode;
    try { localStorage.setItem(VIEW_MODE_KEY, mode); } catch {}
  }

  let filterText = $state('');
  let statusFilter = $state('all');
  let flagFilter = $state('any');
  let sortBy = $state('title_asc');
  let showAdd = $state(false);

  function clearFilters() {
    filterText = '';
    statusFilter = 'all';
    flagFilter = 'any';
  }

  // Selected title for the centered detail modal (stays reactive to movies/tvSeries refreshes)
  let detailTarget = $state(null); // { kind: 'movie' | 'tv', id: number } | null
  let onDemandTarget = $state(null); // { mediaType: 'movie' | 'tv', titleId: number, episodeId: number, titleName: string } | null
  const onDemandAvailable = $derived(deliveryMode !== 'download' && (isOwner || canStreamOnDemand));
  const activeMovie = $derived(
    detailTarget?.kind === 'movie' ? (knownMovies.find((m) => m.id === detailTarget.id) || null) : null
  );
  const activeSeries = $derived(
    detailTarget?.kind === 'tv' ? (knownSeries.find((s) => s.id === detailTarget.id) || null) : null
  );

  // Names Vibarr gives a quality slot itself; these are translated, a name typed by the owner is not.
  const BUILT_IN_SLOTS = ['Default', 'Best Available', 'Imported'];

  let newMovieTitle = $state('');
  let addingMovie = $state(false);
  let addingSlot = $state(false);
  let addingTV = $state(false);
  let newMovieYear = $state(0);
  let newMovieRoot = $state('');
  let newTVRoot = $state('');
  let slot4k = $state(true);
  let slot1080 = $state(true);
  let slotDirectors = $state(false);

  let newTVTitle = $state('');
  let newTVYear = $state(0);
  let newTVSeasons = $state(1);
  let newTVEps = $state(10);

  let addSlotMovieId = $state(0);
  let addSlotLabel = $state('');
  let addSlotProfile = $state('any');

  let openSeasons = $state({});
  let loadedEpisodes = $state({});
  let loadedSeriesSynced = $state({});
  let loadingEpisodes = $state({});
  let episodeLoadSeq = new Map();
  let detailOverviews = $state({});
  let movieLimit = $state(60);
  let tvLimit = $state(60);
  let growMovies = $state(true);
  let growTV = $state(true);
  let searchModalTarget = $state(null);

  let lastSeriesStamps = new Map();
  $effect(() => {
    const nextStamps = new Map();
    const changed = new Set();
    for (const s of tvSeries || []) {
      const st = `${s.available_count ?? ''}:${s.grabbed_count ?? ''}:${s.skipped_count ?? ''}:${s.episode_count ?? ''}`;
      nextStamps.set(s.id, st);
      if (lastSeriesStamps.has(s.id) && lastSeriesStamps.get(s.id) !== st) {
        changed.add(s.id);
      }
    }
    const hadPrev = lastSeriesStamps.size > 0;
    lastSeriesStamps = nextStamps;
    if (!hadPrev || changed.size === 0) return;
    untrack(() => {
      const nextLoaded = { ...loadedEpisodes };
      let pruned = false;
      for (const id of changed) {
        if (id !== detailTarget?.id && id in nextLoaded) {
          delete nextLoaded[id];
          pruned = true;
        }
      }
      if (pruned) loadedEpisodes = nextLoaded;
      if (detailTarget?.kind === 'tv' && changed.has(detailTarget.id)) {
        loadSeriesEpisodes(detailTarget.id, true);
      }
    });
  });

  $effect(() => {
    void filterText;
    void statusFilter;
    void flagFilter;
    void sortBy;
    movieLimit = 60;
    tvLimit = 60;
  });

  $effect(() => {
    const q = filterText.trim();
    const timer = setTimeout(() => library.searchLibrary(q), q ? 300 : 0);
    return () => clearTimeout(timer);
  });

  /** @param {'movies' | 'tv'} kind @param {boolean} all */
  async function loadFromServer(kind, all) {
    if (kind === 'movies') growMovies = true;
    else growTV = true;
    await (all ? library.loadAll(kind) : library.loadMore(kind));
    if (kind === 'movies') movieLimit += 60;
    else tvLimit += 60;
  }

  // A large library is drawn 60 titles at a time as the end of the list scrolls into view.
  // Reading the limit re-attaches the observer after each step, so a tall window keeps filling.
  /** @param {'movies' | 'tv'} kind */
  function growInView(kind) {
    return (/** @type {Element} */ el) => {
      const on = kind === 'movies' ? growMovies : growTV;
      void (kind === 'movies' ? movieLimit : tvLimit);
      if (!on || typeof IntersectionObserver === 'undefined') return;
      const obs = new IntersectionObserver((entries) => {
        if (!entries.some((e) => e.isIntersecting)) return;
        if (kind === 'movies') movieLimit += 60;
        else tvLimit += 60;
      }, { rootMargin: '420px 0px' });
      obs.observe(el);
      return () => obs.disconnect();
    };
  }

  /** @param {'movies' | 'tv'} kind */
  function fetchMoreInView(kind) {
    return (/** @type {Element} */ el) => {
      const busy = library.busy[kind];
      void library[kind]?.items?.length;
      if (busy || typeof IntersectionObserver === 'undefined') return;
      const obs = new IntersectionObserver((entries) => {
        if (!entries.some((e) => e.isIntersecting)) return;
        if (library.busy[kind]) return;
        void loadFromServer(kind, false);
      }, { rootMargin: '420px 0px' });
      obs.observe(el);
      return () => obs.disconnect();
    };
  }

  let busyPin = $state({});
  let busyMon = $state({});
  let busySync = $state({});
  let busyProfile = $state({});
  let manualTMDBOpen = $state({});
  let scanningLibrary = $state(false);

  async function scanLibraryNow() {
    if (!isOwner || scanningLibrary) return;
    scanningLibrary = true;
    try {
      const res = await apiPost('/api/v1/library/scan', {});
      const matched = Number(res?.matched || 0);
      const updated = Number(res?.updated || 0);
      const cleared = Number(res?.cleared_missing || 0);
      const fulfilled = Number(res?.requests_fulfilled || 0);
      const parts = [];
      if (matched > 0) parts.push(`${matched} ${t('collected')}`);
      if (updated > 0) parts.push(`${updated} ${t('updated')}`);
      if (cleared > 0) parts.push(`${cleared} ${t('missing on disk')}`);
      if (fulfilled > 0) parts.push(`${fulfilled} ${t('requests ready')}`);
      onNotice?.(parts.length > 0
        ? `${t('Library scan complete:')} ${parts.join(', ')}.`
        : t('Library scan complete — everything is up to date.'));
      await onRefresh?.();
    } catch (err) {
      onNotice?.(failure(err, t('Library scan failed')));
    } finally {
      scanningLibrary = false;
    }
  }

  async function loadMovieOverview(id) {
    try {
      const data = await apiGet(`/api/v1/movies/${id}`);
      detailOverviews = { ...detailOverviews, [`movie:${id}`]: data?.overview || '' };
    } catch {
      // The card list already has everything else the modal shows.
    }
  }

  function openDetail(kind, id) {
    detailTarget = { kind, id };
    addSlotMovieId = 0;
    if (kind === 'movie') loadMovieOverview(id);
    if (kind === 'tv') {
      const sr = knownSeries.find((s) => s.id === id);
      const firstSeason = sr?.seasons?.[0]?.season ?? 1;
      const k = seasonKey(id, firstSeason);
      if (!openSeasons[k]) {
        openSeasons = { ...openSeasons, [k]: true };
      }
      loadSeriesEpisodes(id);
    }
  }

  function closeDetail() {
    detailTarget = null;
    addSlotMovieId = 0;
  }

  function handleWindowKeydown(e) {
    if (e.key === 'Escape' && !e.defaultPrevented && !confirmState.open && detailTarget && !searchModalTarget && !removeTarget && !onDemandTarget) {
      closeDetail();
    }
  }

  function movieSummaryStatus(m) {
    const slots = m.slots || [];
    if (slots.some((sl) => sl.status === 'available')) return 'available';
    if (slots.some((sl) => sl.status === 'grabbed')) return 'grabbed';
    return 'missing';
  }

  function movieCounts(m) {
    const slots = m.slots || [];
    const total = slots.length;
    const have = slots.filter((sl) => sl.status === 'available').length;
    const grabbed = slots.filter((sl) => sl.status === 'grabbed').length;
    const pct = total > 0 ? Math.min(100, Math.round((have / total) * 100)) : 0;
    return { have, grabbed, total, pct };
  }

  function firstPlayableMovieSlot(m) {
    return (m.slots || []).find((sl) => sl.status === 'available' && sl.file_path) || null;
  }

  function movieStatusLabel(st) {
    if (st === 'available') return t('Ready');
    if (st === 'grabbed') return t('Grabbed');
    return t('Missing');
  }

  function seriesStatusKey(sr) {
    const c = seriesCounts(sr);
    const wanted = c.total - c.skipped;
    if (wanted > 0 && c.have >= wanted) return 'available';
    if ((sr.grabbed_count || 0) > 0) return 'grabbed';
    if (c.have > 0) return 'partial';
    return 'missing';
  }

  async function syncMovie(m, explicitTMDB = 0) {
    const key = `movie:${m.id}`;
    if (!isOwner || busySync[key]) return;
    busySync = { ...busySync, [key]: true };
    try {
      const payload = explicitTMDB > 0 ? { tmdb_id: Number(explicitTMDB) } : {};
      const body = await apiPost(`/api/v1/movies/${m.id}/sync`, payload) || {};
      manualTMDBOpen = { ...manualTMDBOpen, [key]: false };
      const parts = [tf('Synced "{title}" (TMDB #{id}).', { title: m.title, id: body.tmdb_id })];
      if (body.poster_updated) parts.push(t('Poster updated.'));
      if (body.overview_updated) parts.push(t('Overview updated.'));
      onNotice?.(parts.join(' '));
      await onRefresh?.();
      if (detailTarget?.kind === 'movie' && detailTarget.id === m.id) loadMovieOverview(m.id);
    } catch (err) {
      onNotice?.(syncFailure(err, key, t('Network error syncing movie metadata.')));
    } finally {
      busySync = { ...busySync, [key]: false };
    }
  }

  async function syncSeries(sr, explicitTMDB = 0) {
    if (!isOwner || busySync[sr.id]) return;
    busySync = { ...busySync, [sr.id]: true };
    try {
      const payload = explicitTMDB > 0 ? { tmdb_id: Number(explicitTMDB) } : {};
      const body = await apiPost(`/api/v1/tv/${sr.id}/sync`, payload) || {};
      manualTMDBOpen = { ...manualTMDBOpen, [sr.id]: false };
      const summary = tf('Synced "{title}": +{added} added, {names} names, {dates} air dates, {pruned} removed.', {
        title: sr.title,
        added: body.episodes_added || 0,
        names: body.names_updated || 0,
        dates: body.air_dates_updated || 0,
        pruned: body.pruned || 0,
      });
      onNotice?.(body.partial ? `${summary} ${t('Some seasons could not be read.')}` : summary);
      if (loadedEpisodes[sr.id] || detailTarget?.id === sr.id) {
        await loadSeriesEpisodes(sr.id, true);
      }
      await onRefresh?.();
    } catch (err) {
      onNotice?.(syncFailure(err, sr.id, t('Network error syncing episodes from TMDB.')));
    } finally {
      busySync = { ...busySync, [sr.id]: false };
    }
  }

  // A title TMDB could not match opens the manual TMDB ID field.
  function syncFailure(err, key, networkMessage) {
    if (!(err instanceof ApiError)) return networkMessage;
    if (err.status === 422 && err.code === 'no_match') {
      manualTMDBOpen = { ...manualTMDBOpen, [key]: true };
      return apiErrorMessage(err, t('No confident TMDB match — enter TMDB ID below.'));
    }
    return apiErrorMessage(err, tf('TMDB sync failed (HTTP {status}).', { status: err.status }));
  }

  function matchesFlags(item) {
    if (flagFilter === 'monitored') return !!item.monitored;
    if (flagFilter === 'unmonitored') return !item.monitored;
    if (flagFilter === 'pinned') return !!item.pinned;
    return true;
  }

  function matchesMovieStatus(m) {
    if (statusFilter === 'all') return true;
    const slots = m.slots || [];
    return slots.some((sl) => sl.status === statusFilter);
  }

  function matchesSeriesStatus(sr) {
    if (statusFilter === 'all') return true;
    const eps = loadedEpisodes[sr.id] || sr.episodes || [];
    if (eps.length > 0) {
      const wanted = eps.filter((ep) => !isSkippedEpisode(ep));
      if (statusFilter === 'available') return wanted.length > 0 && wanted.every((ep) => ep.status === 'available');
      return wanted.some((ep) => ep.status === statusFilter);
    }
    if ((sr.episode_count || 0) === 0) return statusFilter === 'missing';
    const tot = (sr.episode_count || 0) - (sr.skipped_count || 0);
    const have = sr.available_count || 0;
    const grabbed = sr.grabbed_count || 0;
    if (statusFilter === 'available') return tot > 0 && have >= tot;
    if (statusFilter === 'grabbed') return grabbed > 0;
    if (statusFilter === 'missing') return (have + grabbed) < tot;
    return true;
  }

  function sortItems(list, kind) {
    const arr = [...list];
    const rank = (item) => {
      const st = kind === 'movie' ? movieSummaryStatus(item) : seriesStatusKey(item);
      if (st === 'missing') return 0;
      if (st === 'partial') return 1;
      if (st === 'grabbed') return 2;
      return 3;
    };
    arr.sort((a, b) => {
      if (sortBy === 'title_desc') return compareTitles(b.title, a.title);
      if (sortBy === 'year_desc') return (Number(b.year) || 0) - (Number(a.year) || 0) || compareTitles(a.title, b.title);
      if (sortBy === 'year_asc') return (Number(a.year) || 9999) - (Number(b.year) || 9999) || compareTitles(a.title, b.title);
      if (sortBy === 'missing_first') return rank(a) - rank(b) || compareTitles(a.title, b.title);
      return compareTitles(a.title, b.title);
    });
    return arr;
  }

  const filteredMovies = $derived.by(() => {
    const q = filterText.trim().toLowerCase();
    const list = knownMovies.filter((m) => matchesLibraryQuery(m, q) && matchesFlags(m) && matchesMovieStatus(m));
    return sortItems(list, 'movie');
  });

  const visibleMovies = $derived(filteredMovies.slice(0, movieLimit));

  const filteredTV = $derived.by(() => {
    const q = filterText.trim().toLowerCase();
    const list = knownSeries.filter((s) => matchesLibraryQuery(s, q) && matchesFlags(s) && matchesSeriesStatus(s));
    return sortItems(list, 'tv');
  });

  const visibleTV = $derived(filteredTV.slice(0, tvLimit));

  async function loadSeriesEpisodes(seriesId, force = false) {
    if (!force && (loadedEpisodes[seriesId] || loadingEpisodes[seriesId])) return;
    const seq = (episodeLoadSeq.get(seriesId) || 0) + 1;
    episodeLoadSeq.set(seriesId, seq);
    loadingEpisodes = { ...loadingEpisodes, [seriesId]: true };
    try {
      const data = await apiGet(`/api/v1/tv/${seriesId}`);
      if (episodeLoadSeq.get(seriesId) !== seq) return;
      loadedEpisodes = { ...loadedEpisodes, [seriesId]: data?.episodes || [] };
      detailOverviews = { ...detailOverviews, [`tv:${seriesId}`]: data?.overview || '' };
      if (data?.meta_synced_at) {
        loadedSeriesSynced = { ...loadedSeriesSynced, [seriesId]: data.meta_synced_at };
      }
    } catch {
      // non-fatal; user can retry by toggling
    } finally {
      if (episodeLoadSeq.get(seriesId) === seq) {
        loadingEpisodes = { ...loadingEpisodes, [seriesId]: false };
      }
    }
  }

  function seasonsForSeries(sr) {
    const eps = loadedEpisodes[sr.id] || (sr.episodes && sr.episodes.length > 0 ? sr.episodes : null);
    if (eps) {
      return groupSeasons(eps);
    }
    return (sr.seasons || []).map((se) => ({
      season: se.season,
      episodes: [],
      have: se.have || 0,
      grabbed: se.grabbed || 0,
      total: se.total || 0,
      skipped: se.skipped || 0,
    }));
  }

  /** A missing episode that automatic search leaves alone is not wanted. */
  function isSkippedEpisode(ep) {
    return ep.status === 'missing' && !!ep.unmonitored;
  }

  function seriesCounts(sr) {
    const eps = loadedEpisodes[sr.id] || (sr.episodes && sr.episodes.length > 0 ? sr.episodes : null);
    if (eps) {
      return {
        have: eps.filter((e) => e.status === 'available').length,
        total: eps.length,
        skipped: eps.filter(isSkippedEpisode).length,
      };
    }
    return {
      have: sr.available_count || 0,
      total: sr.episode_count || 0,
      skipped: sr.skipped_count || 0,
    };
  }

  function groupSeasons(episodes) {
    const map = new Map();
    for (const ep of episodes || []) {
      const sn = ep.season_number ?? 1;
      if (!map.has(sn)) map.set(sn, []);
      map.get(sn).push(ep);
    }
    return [...map.entries()]
      .sort((a, b) => a[0] - b[0])
      .map(([season, eps]) => {
        const have = eps.filter((e) => e.status === 'available').length;
        const grabbed = eps.filter((e) => e.status === 'grabbed').length;
        return { season, episodes: eps, have, grabbed, total: eps.length, skipped: eps.filter(isSkippedEpisode).length };
      });
  }

  function seasonKey(seriesId, seasonNum) {
    return `${seriesId}:${seasonNum}`;
  }

  function toggleSeason(sr, seasonNum) {
    const k = seasonKey(sr.id, seasonNum);
    const nextOpen = !openSeasons[k];
    openSeasons = { ...openSeasons, [k]: nextOpen };
    if (nextOpen && !loadedEpisodes[sr.id] && (!sr.episodes || sr.episodes.length === 0)) {
      loadSeriesEpisodes(sr.id);
    }
  }

  function pad2(n) {
    return String(n ?? 0).padStart(2, '0');
  }

  function failure(err, what) {
    return apiErrorMessage(err, err instanceof ApiError ? `${what} (HTTP ${err.status}).` : `${what}.`);
  }

  async function addMovie(e) {
    e.preventDefault();
    if (addingMovie) return;
    addingMovie = true;
    const slots = [];
    if (slot4k) slots.push({ label: '4K DV Remux', profile: '2160p-dv-remux', edition: 'Standard' });
    if (slot1080) slots.push({ label: '1080p Direct-Play', profile: '1080p-direct', edition: 'Standard' });
    if (slotDirectors) slots.push({ label: "Director's Cut", profile: '2160p-dv-remux', edition: "Director's Cut" });
    try {
      const created = await apiPost('/api/v1/movies', { title: newMovieTitle, year: Number(newMovieYear) || 0, slots, ...(newMovieRoot ? { root_id: newMovieRoot } : {}) });
      newMovieTitle = '';
      newMovieYear = 0;
      showAdd = false;
      onNotice?.(t('Added to your library. Looking up the poster and details…'));
      await onRefresh?.();
      // A title typed by hand has no metadata yet: match it now, or open the manual picker.
      if (created?.id && !(created.tmdb_id > 0)) {
        openDetail('movie', created.id);
        await syncMovie(created);
      }
    } catch (err) {
      onNotice?.(failure(err, t('Failed to add movie')));
    } finally {
      addingMovie = false;
    }
  }

  let busyDelete = $state({});
  // Removing a title keeps its files unless the owner ticks "Also delete its files" in the dialog.
  let removeTarget = $state(null);

  function removedNotice(item, data) {
    const moved = Number(data?.files?.moved || 0);
    const note = `${t('Removed from your library:')} ${item.title}`;
    return moved > 0 ? `${note}. ${t('{n} file(s) moved to the recycle bin.').replace('{n}', String(moved))}` : note;
  }

  async function removeTitle(kind, item, alsoFiles) {
    const key = `${kind}:${item.id}`;
    if (busyDelete[key]) return;
    busyDelete = { ...busyDelete, [key]: true };
    try {
      const data = await apiDelete(`/api/v1/${kind === 'movie' ? 'movies' : 'tv'}/${item.id}${alsoFiles ? '?delete_files=true' : ''}`);
      if (detailTarget?.kind === kind && detailTarget.id === item.id) closeDetail();
      onNotice?.(removedNotice(item, data));
      await onRefresh?.();
    } catch (err) {
      const isMovie = kind === 'movie';
      onNotice?.(err instanceof ApiError
        ? t(failure(err, isMovie ? t('Failed to remove movie') : t('Failed to remove series')))
        : isMovie ? t('Network error removing movie.') : t('Network error removing series.'));
    } finally {
      busyDelete = { ...busyDelete, [key]: false };
    }
  }

  function deleteMovie(m) {
    if (!busyDelete[`movie:${m.id}`]) removeTarget = { kind: 'movie', item: m };
  }

  async function addSlotToMovie(e, movieId) {
    e.preventDefault();
    if (addingSlot || !addSlotLabel.trim()) return;
    addingSlot = true;
    try {
      const data = await apiPost(`/api/v1/movies/${movieId}/slots`, { label: addSlotLabel.trim(), profile: addSlotProfile || 'any', edition: 'Standard' }) || {};
      addSlotLabel = '';
      addSlotMovieId = 0;
      onNotice?.(tf('Added quality slot "{name}".', { name: data.label }));
      await onRefresh?.();
    } catch (err) {
      onNotice?.(apiErrorMessage(err, t('Could not add slot.')));
    } finally {
      addingSlot = false;
    }
  }

  async function deleteSlot(movieId, slot) {
    const key = `slot:${slot.id}`;
    if (busyDelete[key]) return;
    const ok = await confirmAction({
      title: t('Remove Quality Version'),
      message: `${t('Remove quality version:')} ${slot.label}\n\n${t('Files already on disk are kept.')}`,
      confirmLabel: t('Remove'),
      tone: 'danger',
    });
    if (!ok) return;
    busyDelete = { ...busyDelete, [key]: true };
    try {
      const data = await apiDelete(`/api/v1/movies/${movieId}/slots/${slot.id}`) || {};
      onNotice?.(data.file_kept
        ? tf('Slot removed (file kept on disk: {path}).', { path: data.file_kept })
        : tf('Slot "{name}" removed.', { name: slot.label }));
      await onRefresh?.();
    } catch (err) {
      onNotice?.(apiErrorMessage(err, t('Cannot remove slot.')));
    } finally {
      busyDelete = { ...busyDelete, [key]: false };
    }
  }

  async function togglePin(item) {
    if (!isOwner || busyPin[item.id]) return;
    const next = !item.pinned;
    busyPin = { ...busyPin, [item.id]: true };
    try {
      await apiPut(`/api/v1/titles/${item.id}/pin`, { pinned: next });
      onNotice?.(next
        ? tf('"{title}" pinned — protected from Smart Cleanup.', { title: item.title })
        : tf('"{title}" unpinned.', { title: item.title }));
      await onRefresh?.();
    } catch (err) {
      onNotice?.(apiErrorMessage(err, t('Failed to update pin.')));
    } finally {
      busyPin = { ...busyPin, [item.id]: false };
    }
  }

  async function toggleMonitored(item) {
    if (!isOwner || busyMon[item.id]) return;
    const next = !item.monitored;
    busyMon = { ...busyMon, [item.id]: true };
    try {
      await apiPatch(`/api/v1/titles/${item.id}/monitored`, { monitored: next });
      onNotice?.(next
        ? tf('"{title}" is now monitored.', { title: item.title })
        : tf('"{title}" paused (unmonitored).', { title: item.title }));
      await onRefresh?.();
    } catch (err) {
      onNotice?.(apiErrorMessage(err, t('Failed to update monitoring.')));
    } finally {
      busyMon = { ...busyMon, [item.id]: false };
    }
  }

  async function addTV(e) {
    e.preventDefault();
    if (addingTV) return;
    addingTV = true;
    try {
      const created = await apiPost('/api/v1/tv', {
        title: newTVTitle,
        year: Number(newTVYear) || 0,
        initial_seasons: Number(newTVSeasons) || 1,
        eps_per_season: Number(newTVEps) || 6,
        ...(newTVRoot ? { root_id: newTVRoot } : {}),
      });
      newTVTitle = '';
      newTVYear = 0;
      newTVSeasons = 1;
      newTVEps = 10;
      showAdd = false;
      onNotice?.(t('Added to your library. Looking up the poster and details…'));
      await onRefresh?.();
      if (created?.id && !(created.tmdb_id > 0)) {
        openDetail('tv', created.id);
        await syncSeries(created);
      }
    } catch (err) {
      onNotice?.(failure(err, t('Failed to add series')));
    } finally {
      addingTV = false;
    }
  }

  function deleteTV(sr) {
    if (!busyDelete[`tv:${sr.id}`]) removeTarget = { kind: 'tv', item: sr };
  }

  async function updateSlotProfile(movieId, slotId, nextProfile, prevProfile, selectEl) {
    const key = `slot:${slotId}`;
    if (busyProfile[key] || !nextProfile) return;
    busyProfile = { ...busyProfile, [key]: true };
    try {
      await apiPatch(`/api/v1/movies/${movieId}/slots/${slotId}`, { profile: nextProfile });
      onNotice?.(t('Quality profile updated.'));
      await onRefresh?.();
    } catch (err) {
      if (selectEl) selectEl.value = prevProfile;
      onNotice?.(apiErrorMessage(err, t('Could not update quality profile.')));
    } finally {
      busyProfile = { ...busyProfile, [key]: false };
    }
  }

  async function updateSeriesProfile(seriesId, nextProfile, prevProfile, selectEl) {
    const key = `tv:${seriesId}`;
    if (busyProfile[key] || !nextProfile) return;
    busyProfile = { ...busyProfile, [key]: true };
    try {
      await apiPatch(`/api/v1/tv/${seriesId}/profile`, { profile: nextProfile });
      onNotice?.(t('Quality profile updated.'));
      await onRefresh?.();
    } catch (err) {
      if (selectEl) selectEl.value = prevProfile;
      onNotice?.(apiErrorMessage(err, t('Could not update quality profile.')));
    } finally {
      busyProfile = { ...busyProfile, [key]: false };
    }
  }

  function openMovieSearch(m, sl) {
    searchModalTarget = {
      kind: 'movie',
      titleId: m.id,
      slotId: sl.id,
      title: m.year ? `${m.title} (${m.year})` : m.title,
      subtitle: sl.label,
      profileId: sl.profile || 'any',
    };
  }

  function openEpisodeSearch(sr, ep) {
    const code = `S${pad2(ep.season_number)}E${pad2(ep.episode_number)}`;
    searchModalTarget = {
      kind: 'episode',
      titleId: sr.id,
      episodeId: ep.id,
      title: sr.title,
      subtitle: ep.name ? `${code} · ${ep.name}` : code,
      profileId: sr.profile || 'any',
    };
  }

  function openSeasonSearch(sr, seasonNum) {
    searchModalTarget = {
      kind: 'season',
      titleId: sr.id,
      season: seasonNum,
      title: sr.title,
      subtitle: `${t('Season')} ${pad2(seasonNum)} · ${t('Season Pack')}`,
      profileId: sr.profile || 'any',
    };
  }
</script>

<svelte:window onkeydown={handleWindowKeydown} />

{#snippet listPending(kind)}
  {#if library.failed[kind] && !library.busy[kind]}
    <div class="v-card empty-hero" role="alert">
      <h3>{t('Could not load your library')}</h3>
      <p>{t('Vibarr did not answer. Nothing was changed; try again in a moment.')}</p>
      <div class="empty-acts">
        <button type="button" class="v-btn" onclick={() => (library.loaded ? library.reload() : library.ensureLoaded())}><RefreshCw size={15} /> {t('Retry')}</button>
      </div>
    </div>
  {:else}
    <div class="v-card empty-hero" aria-busy="true">
      <p>{t('Loading your library…')}</p>
    </div>
  {/if}
{/snippet}

{#snippet serverMore(kind)}
  {@const list = library[kind]}
  <div class="lib-more-row" {@attach fetchMoreInView(kind)}>
    <span class="tnum lib-more-meta">{t('Showing')} {list.items.length} / {list.total}</span>
    {#if library.busy[kind]}
      <span class="lib-more-meta">{t('Loading more titles…')}</span>
    {:else}
      <button type="button" class="v-btn-ghost" onclick={() => loadFromServer(kind, false)}>{t('Load More')}</button>
      <button type="button" class="v-btn-ghost" onclick={() => loadFromServer(kind, true)}>{t('Show all')}</button>
    {/if}
  </div>
{/snippet}

<div class="lib-toolbar">
  <div class="v-seg" role="tablist">
    {#if mediaScope !== 'tv'}
      <button type="button" role="tab" class:active={tab === 'movies'} aria-selected={tab === 'movies'} onclick={() => { tab = 'movies'; showAdd = false; }}>
        <Film size={15} /> {t('Movies')} <span class="tnum">({filteredMovies.length}/{Math.max(library.moviesTotal, movies.length)})</span>
      </button>
    {/if}
    {#if mediaScope !== 'movies'}
      <button type="button" role="tab" class:active={tab === 'tv'} aria-selected={tab === 'tv'} onclick={() => { tab = 'tv'; showAdd = false; }}>
        <Tv size={15} /> {t('TV Shows')} <span class="tnum">({filteredTV.length}/{Math.max(library.tvTotal, tvSeries.length)})</span>
      </button>
    {/if}
  </div>

  <div class="filter-bar">
    <div class="search-wrap">
      <Search size={14} class="s-ic" />
      <input id="libraryview-input-1" name="libraryview_input_1" class="v-input s-in" type="search" aria-label={t('Filter titles…')} placeholder={t('Filter titles…')} bind:value={filterText} />
    </div>
    <select id="lib-filter-status" name="lib_filter_status" class="v-input f-sel" aria-label={t('Filter by status')} bind:value={statusFilter}>
      <option value="all">{t('All Statuses')}</option>
      <option value="available">{t('Available')}</option>
      <option value="grabbed">{t('Grabbed')}</option>
      <option value="missing">{t('Missing')}</option>
    </select>
    <select id="lib-filter-flags" name="lib_filter_flags" class="v-input f-sel" aria-label={t('Filter by flag')} bind:value={flagFilter}>
      <option value="any">{t('Any State')}</option>
      <option value="monitored">{t('Monitored')}</option>
      <option value="unmonitored">{t('Unmonitored')}</option>
      <option value="pinned">{t('Pinned')}</option>
    </select>
    <select id="lib-sort" name="lib_sort" class="v-input f-sel" aria-label={t('Sort library')} bind:value={sortBy}>
      <option value="title_asc">{t('Title A–Z')}</option>
      <option value="title_desc">{t('Title Z–A')}</option>
      <option value="year_desc">{t('Newest First')}</option>
      <option value="year_asc">{t('Oldest First')}</option>
      <option value="missing_first">{t('Missing First')}</option>
    </select>
    <div class="view-seg" role="group" aria-label={t('Library layout')}>
      <button type="button" class:active={viewMode === 'posters'} aria-pressed={viewMode === 'posters'} title={t('Posters')} aria-label={t('Posters')} onclick={() => setViewMode('posters')}>
        <LayoutGrid size={14} />
      </button>
      <button type="button" class:active={viewMode === 'list'} aria-pressed={viewMode === 'list'} title={t('Compact list')} aria-label={t('Compact list')} onclick={() => setViewMode('list')}>
        <List size={14} />
      </button>
    </div>
    {#if isOwner}
      <button
        type="button"
        class="v-btn-ghost scan-btn"
        onclick={scanLibraryNow}
        disabled={scanningLibrary}
        title={t('Scan library folders now to refresh collected movies & episodes')}
        aria-label={scanningLibrary ? t('Scanning…') : t('Scan Library')}
      >
        <RefreshCw size={14} class={scanningLibrary ? 'spin-ic' : ''} />
        <span class="mob-lbl">{scanningLibrary ? t('Scanning…') : t('Scan Library')}</span>
      </button>
      <button type="button" class="v-btn add-btn" onclick={() => (showAdd = !showAdd)}>
        {#if showAdd}<X size={15} /> {t('Close')}{:else}<Plus size={15} /> {tab === 'movies' ? t('Add Movie') : t('Add Series')}{/if}
      </button>
    {/if}
  </div>
</div>

{#if tab === 'movies'}
  {#if showAdd && isOwner}
    <form class="v-drawer add-drawer" onsubmit={addMovie}>
      <div class="drawer-head">
        <div>
          <p class="v-kicker">NEW MOVIE TITLE</p>
          <h3>Add Movie with Independent Quality Slots</h3>
        </div>
      </div>
      <div class="form-grid-2">
        <label class="v-field">
          <span class="v-field-label">Movie Title</span>
          <input id="libraryview-input-2" name="libraryview_input_2" class="v-input" type="text" placeholder="e.g. Dune: Part Two" bind:value={newMovieTitle} required />
        </label>
        <div class="v-field">
          <label class="v-field-label" for="libraryview-input-3">Release Year</label>
          <NumericSelect id="libraryview-input-3" name="libraryview_input_3" bind:value={newMovieYear} options={yearOptions} min={1900} max={curYear + 2} />
        </div>
        <LibraryRootSelect kind="movie" id="libraryview-movie-root" name="libraryview_movie_root" bind:value={newMovieRoot} />
      </div>
      <div class="v-field" style="margin-top: 14px;">
        <span class="v-field-label">Tracked Quality Slots</span>
        <div class="slot-cards">
          <label class="v-tile compact" class:selected={slot4k}>
            <input id="libraryview-input-4" name="libraryview_input_4" type="checkbox" bind:checked={slot4k} hidden />
            <strong>4K DV Remux</strong>
            <span class="slot-sub">Home Theater · Dolby Vision + TrueHD</span>
          </label>
          <label class="v-tile compact" class:selected={slot1080}>
            <input id="libraryview-input-5" name="libraryview_input_5" type="checkbox" bind:checked={slot1080} hidden />
            <strong>1080p Direct-Play</strong>
            <span class="slot-sub">Remote &amp; Mobile · Zero Transcoding</span>
          </label>
          <label class="v-tile compact" class:selected={slotDirectors}>
            <input id="libraryview-input-6" name="libraryview_input_6" type="checkbox" bind:checked={slotDirectors} hidden />
            <strong>Director's Cut</strong>
            <span class="slot-sub">Alternate Edition · Kept Alongside Standard</span>
          </label>
        </div>
      </div>
      <div class="drawer-foot">
        <button type="button" class="v-btn-ghost" onclick={() => (showAdd = false)}>Cancel</button>
        <button type="submit" class="v-btn" disabled={addingMovie}><Plus size={15} /> {addingMovie ? t('Adding…') : t('Add to Library')}</button>
      </div>
    </form>
  {/if}

  {#if movies.length === 0 && !library.ready.movies}
    {@render listPending('movies')}
  {:else if filteredMovies.length === 0}
    <div class="v-card empty-hero">
      <div class="empty-ring"><Film size={28} /></div>
      <h3>{movies.length === 0 ? 'Your Movie Library Is Ready' : 'No Matching Movies'}</h3>
      <p>{movies.length === 0 ? 'Add your first movie with independent 4K & 1080p quality slots, or import your catalog in one click.' : 'Try clearing or widening your search and status filters above.'}</p>
      {#if movies.length === 0 && isOwner}
        <div class="empty-acts">
          <button type="button" class="v-btn" onclick={() => (showAdd = true)}><Plus size={15} /> Add First Movie</button>
          <button type="button" class="v-btn-ghost" onclick={() => onOpenMigration?.()}><ArrowLeftRight size={15} /> Import from 3rd-Party Apps</button>
        </div>
      {:else if movies.length > 0}
        <div class="empty-acts">
          <button type="button" class="v-btn-ghost" onclick={clearFilters}><X size={14} /> {t('Clear Filters')}</button>
        </div>
      {/if}
    </div>
  {:else if viewMode === 'posters'}
    <div class="poster-wall">
      {#each visibleMovies as m (m.id)}
        {@const mc = movieCounts(m)}
        {@const streamReady = onDemandAvailable && mc.have === 0 && mc.grabbed === 0}
        {@const barState = mc.total > 0 && mc.have >= mc.total ? 'available' : mc.have > 0 ? 'partial' : mc.grabbed > 0 ? 'grabbed' : streamReady ? 'stream' : 'missing'}
        {@const barPct = (barState === 'grabbed' || barState === 'stream') && mc.pct === 0 ? 100 : mc.pct}
        {@const playable = playerEnabled && onPlayPath ? firstPlayableMovieSlot(m) : null}
        <div class="col-card" class:dimmed={!m.monitored}>
          <div class="col-poster-wrap">
            <button type="button" class="col-poster-btn" onclick={() => openDetail('movie', m.id)}>
              {#if m.poster_url}
                <span class="v-sr-only" data-no-i18n>{m.title}{m.year ? ` (${m.year})` : ''}</span>
                <img class="col-poster-img" src={m.poster_url} alt="" loading="lazy" />
              {:else}
                <div class="col-poster-fallback">
                  <Film size={26} />
                  <span data-no-i18n>{m.title}</span>
                </div>
              {/if}
              {#if m.pinned || !m.monitored}
                <span class="col-flags">
                  {#if m.pinned}<span class="col-flag pin" title={t('Pinned')}><Pin size={10} /><span class="v-sr-only">{t('Pinned')}</span></span>{/if}
                  {#if !m.monitored}<span class="col-flag off" title={t('Unmonitored')}><EyeOff size={10} /><span class="v-sr-only">{t('Unmonitored')}</span></span>{/if}
                </span>
              {/if}
              <span class="col-bar {barState}">
                <span class="col-bar-fill {barState}" style="width: {barPct}%"></span>
                <span class="col-bar-text tnum">
                  {#if mc.total > 1 && !streamReady}
                    <span>{mc.have}/{mc.total} {t('slots')}</span>
                    <span>{mc.pct}%</span>
                  {:else if barState === 'available'}
                    <span>{t('Downloaded')}</span>
                    <span>100%</span>
                  {:else if barState === 'grabbed'}
                    <span>{t('Grabbed')}</span>
                    <span>…</span>
                  {:else if barState === 'stream'}
                    <span>{t('Stream on Demand')}</span>
                    <span>⚡</span>
                  {:else}
                    <span>{t('Missing')}</span>
                    <span>0%</span>
                  {/if}
                </span>
              </span>
            </button>
            {#if playable}
              <button
                type="button"
                class="col-play-fab"
                aria-label="{t('Play')} {m.title}"
                title={t('Play')}
                onclick={() => onPlayPath(playable.file_path, playable.root_id || '')}
              >
                <Play size={13} fill="currentColor" />
              </button>
            {:else if onDemandAvailable}
              <button
                type="button"
                class="col-play-fab stream"
                aria-label="{t('Instant Stream')} {m.title}"
                title={t('Instant Stream')}
                onclick={() => (onDemandTarget = { mediaType: 'movie', titleId: m.id, episodeId: 0, titleName: m.title })}
              >
                <Zap size={13} />
              </button>
            {/if}
          </div>
          <button type="button" class="col-meta-btn" onclick={() => openDetail('movie', m.id)}>
            <strong title={m.title} data-no-i18n>{m.title}</strong>
            <span class="tnum">{m.year || '—'}{#if (m.slots?.length || 0) > 1} · {m.slots.length} {t('slots')}{/if}</span>
          </button>
        </div>
      {/each}
    </div>
  {:else}
    <div class="col-list">
      {#each visibleMovies as m (m.id)}
        {@const st = movieSummaryStatus(m)}
        {@const playable = playerEnabled && onPlayPath ? firstPlayableMovieSlot(m) : null}
        <div class="col-row" class:dimmed={!m.monitored}>
          <button type="button" class="col-row-main" onclick={() => openDetail('movie', m.id)}>
            <span class="col-thumb">
              {#if m.poster_url}
                <img src={m.poster_url} alt="" loading="lazy" />
              {:else}
                <Film size={14} />
              {/if}
            </span>
            <span class="col-row-title" title={m.title} data-no-i18n>{m.title}</span>
            <span class="col-row-year tnum">{m.year || '—'}</span>
            {#if st === 'available'}
              <span class="v-pill emerald"><HardDrive size={10} /> {t('Downloaded')}</span>
            {:else if st === 'missing' && onDemandAvailable}
              <span class="v-pill cyan"><Zap size={10} /> {t('Stream')}</span>
            {:else}
              <span class="v-pill" class:indigo={st === 'grabbed'} class:amber={st === 'missing'}>
                {movieStatusLabel(st)}
              </span>
            {/if}
            {#if m.slots?.[0]?.profile}
              <span class="col-row-prof">{m.slots.length > 1 ? `${m.slots.length} ${t('slots')}` : m.slots[0].profile}</span>
            {/if}
            {#if m.pinned}<span class="col-row-ic pin" title={t('Pinned')}><Pin size={12} /></span>{/if}
            {#if !m.monitored}<span class="col-row-ic off" title={t('Unmonitored')}><EyeOff size={12} /></span>{/if}
          </button>
          <div class="col-row-acts">
            {#if playable}
              <button type="button" class="mini-btn play" title={t('Play')} aria-label="{t('Play')} {m.title}" onclick={() => onPlayPath(playable.file_path, playable.root_id || '')}>
                <Play size={12} fill="currentColor" /> <span class="btn-txt">{t('Play')}</span>
              </button>
            {/if}
            {#if isOwner && m.slots?.[0]}
              <button type="button" class="mini-btn hunt" title={t('Search Releases')} onclick={() => openMovieSearch(m, m.slots[0])}>
                <Search size={12} />
              </button>
            {/if}
            <button type="button" class="mini-btn row-manage" onclick={() => openDetail('movie', m.id)}>
              {t('Manage')}
            </button>
          </div>
        </div>
      {/each}
    </div>
  {/if}

  {#if filteredMovies.length > movieLimit}
    <div class="lib-more-row" {@attach growInView('movies')}>
      <span class="tnum lib-more-meta">{t('Showing')} {visibleMovies.length} / {filteredMovies.length}</span>
      <button type="button" class="v-btn-ghost" onclick={() => (movieLimit += 60)}>{t('Load 60 more')}</button>
      {#if filteredMovies.length - movieLimit <= 300}
        <button type="button" class="v-btn-ghost" onclick={() => (movieLimit = filteredMovies.length)}>{t('Show all')}</button>
      {/if}
    </div>
  {:else if library.moviesHasMore}
    {@render serverMore('movies')}
  {/if}

  {#if isOwner}
    <div style="margin-top: 22px;">
      <UpgradeRadarPanel
        {movies}
        {profiles}
        onSearchUpgrade={(m, sl) => openMovieSearch(m, sl)}
        onInspectMovie={(m) => openDetail('movie', m.id)}
      />
    </div>
  {/if}

{:else}
  {#if showAdd && isOwner}
    <form class="v-drawer add-drawer" onsubmit={addTV}>
      <div class="drawer-head">
        <div>
          <p class="v-kicker">NEW SERIES</p>
          <h3>Add TV or Anime Series</h3>
        </div>
      </div>
      <div class="form-grid-4">
        <label class="v-field span-2">
          <span class="v-field-label">Series Title</span>
          <input id="libraryview-input-7" name="libraryview_input_7" class="v-input" type="text" placeholder="e.g. Attack on Titan" bind:value={newTVTitle} required />
        </label>
        <div class="v-field">
          <label class="v-field-label" for="libraryview-input-8">Premier Year</label>
          <NumericSelect id="libraryview-input-8" name="libraryview_input_8" bind:value={newTVYear} options={yearOptions} min={1900} max={curYear + 2} />
        </div>
        <div class="v-field">
          <label class="v-field-label" for="libraryview-select-9">Seasons</label>
          <NumericSelect id="libraryview-select-9" name="libraryview_select_9" bind:value={newTVSeasons} options={seasonCountOptions} min={1} max={100} unit="seasons" />
        </div>
        <div class="v-field">
          <label class="v-field-label" for="libraryview-select-10">Episodes / Season</label>
          <NumericSelect id="libraryview-select-10" name="libraryview_select_10" bind:value={newTVEps} options={epsPerSeasonOptions} min={1} max={200} unit="eps" />
        </div>
        <LibraryRootSelect kind="tv" id="libraryview-tv-root" name="libraryview_tv_root" bind:value={newTVRoot} />
      </div>
      <div class="drawer-foot">
        <button type="button" class="v-btn-ghost" onclick={() => (showAdd = false)}>Cancel</button>
        <button type="submit" class="v-btn" disabled={addingTV}><Plus size={15} /> {addingTV ? t('Adding…') : t('Add Series')}</button>
      </div>
    </form>
  {/if}

  {#if tvSeries.length === 0 && !library.ready.tv}
    {@render listPending('tv')}
  {:else if filteredTV.length === 0}
    <div class="v-card empty-hero">
      <div class="empty-ring cyan"><Tv size={28} /></div>
      <h3>{tvSeries.length === 0 ? 'No TV or Anime Tracked Yet' : 'No Matching Series'}</h3>
      <p>{tvSeries.length === 0 ? 'Add a series with canonical SxxExx + Anime Absolute mapping, or import from your 3rd-party apps.' : 'Try clearing or widening your search and status filters above.'}</p>
      {#if tvSeries.length === 0 && isOwner}
        <div class="empty-acts">
          <button type="button" class="v-btn" onclick={() => (showAdd = true)}><Plus size={15} /> Add First Series</button>
          <button type="button" class="v-btn-ghost" onclick={() => onOpenMigration?.()}><ArrowLeftRight size={15} /> Import from 3rd-Party Apps</button>
        </div>
      {:else if tvSeries.length > 0}
        <div class="empty-acts">
          <button type="button" class="v-btn-ghost" onclick={clearFilters}><X size={14} /> {t('Clear Filters')}</button>
        </div>
      {/if}
    </div>
  {:else if viewMode === 'posters'}
    <div class="poster-wall">
      {#each visibleTV as sr (sr.id)}
        {@const counts = seriesCounts(sr)}
        {@const st = seriesStatusKey(sr)}
        {@const streamReady = onDemandAvailable && counts.have === 0 && (sr.grabbed_count || 0) === 0}
        {@const barState = streamReady ? 'stream' : st}
        {@const pct = streamReady ? 100 : (counts.total > 0 ? Math.min(100, Math.round((counts.have / counts.total) * 100)) : 0)}
        <div class="col-card" class:dimmed={!sr.monitored}>
          <div class="col-poster-wrap">
            <button type="button" class="col-poster-btn" onclick={() => openDetail('tv', sr.id)}>
              {#if sr.poster_url}
                <span class="v-sr-only" data-no-i18n>{sr.title}</span>
                <img class="col-poster-img" src={sr.poster_url} alt="" loading="lazy" />
              {:else}
                <div class="col-poster-fallback tv">
                  <Tv size={26} />
                  <span data-no-i18n>{sr.title}</span>
                </div>
              {/if}
              {#if counts.total === 0}
                <span class="col-status missing">{t('No episodes yet')}</span>
              {/if}
              {#if sr.pinned || !sr.monitored}
                <span class="col-flags">
                  {#if sr.pinned}<span class="col-flag pin" title={t('Pinned')}><Pin size={10} /><span class="v-sr-only">{t('Pinned')}</span></span>{/if}
                  {#if !sr.monitored}<span class="col-flag off" title={t('Unmonitored')}><EyeOff size={10} /><span class="v-sr-only">{t('Unmonitored')}</span></span>{/if}
                </span>
              {/if}
              {#if counts.total > 0}
                <span class="col-bar {barState}">
                  <span class="col-bar-fill {barState}" style="width: {pct}%"></span>
                  <span class="col-bar-text tnum">
                    {#if streamReady}
                      <span>{counts.total} {t('Eps')} · {t('Stream')}</span>
                      <span>⚡</span>
                    {:else}
                      <span>{counts.have} / {counts.total}</span>
                      <span>{pct}%</span>
                    {/if}
                  </span>
                </span>
              {/if}
            </button>
          </div>
          <button type="button" class="col-meta-btn" onclick={() => openDetail('tv', sr.id)}>
            <strong title={sr.title} data-no-i18n>{sr.title}</strong>
            <span class="tnum">{sr.year || '—'} · {(sr.seasons?.length || seasonsForSeries(sr).length)} {t('seasons')}</span>
          </button>
        </div>
      {/each}
    </div>
  {:else}
    <div class="col-list">
      {#each visibleTV as sr (sr.id)}
        {@const counts = seriesCounts(sr)}
        {@const st = seriesStatusKey(sr)}
        <div class="col-row" class:dimmed={!sr.monitored}>
          <button type="button" class="col-row-main" onclick={() => openDetail('tv', sr.id)}>
            <span class="col-thumb tv">
              {#if sr.poster_url}
                <img src={sr.poster_url} alt="" loading="lazy" />
              {:else}
                <Tv size={14} />
              {/if}
            </span>
            <span class="col-row-title" title={sr.title} data-no-i18n>{sr.title}</span>
            <span class="col-row-year tnum">{sr.year || '—'}</span>
            {#if st === 'available'}
              <span class="v-pill emerald tnum"><HardDrive size={10} /> {counts.have}/{counts.total} {t('Downloaded')}</span>
            {:else if st === 'missing' && onDemandAvailable}
              <span class="v-pill cyan tnum"><Zap size={10} /> {counts.total} {t('Stream')}</span>
            {:else}
              <span class="v-pill tnum" class:indigo={st === 'grabbed' || st === 'partial'} class:amber={st === 'missing'}>
                {counts.have}/{counts.total} {t('eps')}
              </span>
            {/if}
            {#if sr.profile}
              <span class="col-row-prof">{sr.profile}</span>
            {/if}
            {#if sr.pinned}<span class="col-row-ic pin" title={t('Pinned')}><Pin size={12} /></span>{/if}
            {#if !sr.monitored}<span class="col-row-ic off" title={t('Unmonitored')}><EyeOff size={12} /></span>{/if}
          </button>
          <div class="col-row-acts">
            <button type="button" class="mini-btn row-manage" onclick={() => openDetail('tv', sr.id)}>
              {t('Manage')}
            </button>
          </div>
        </div>
      {/each}
    </div>
  {/if}

  {#if filteredTV.length > tvLimit}
    <div class="lib-more-row" {@attach growInView('tv')}>
      <span class="tnum lib-more-meta">{t('Showing')} {visibleTV.length} / {filteredTV.length}</span>
      <button type="button" class="v-btn-ghost" onclick={() => (tvLimit += 60)}>{t('Load 60 more')}</button>
      {#if filteredTV.length - tvLimit <= 300}
        <button type="button" class="v-btn-ghost" onclick={() => (tvLimit = filteredTV.length)}>{t('Show all')}</button>
      {/if}
    </div>
  {:else if library.tvHasMore}
    {@render serverMore('tv')}
  {/if}
{/if}

<!-- Centered Title Detail Modal (keeps the main wall ultra-clean for 1,000+ titles) -->
{#if activeMovie}
  {@const m = activeMovie}
  <div class="cd-backdrop" use:portal role="presentation" onclick={(e) => { if (e.target === e.currentTarget) closeDetail(); }}>
    <div class="cd-dialog" role="dialog" aria-modal="true" aria-labelledby="cd-movie-title">
      <div class="cd-head">
        <div class="cd-head-l">
          <div class="cd-mini-poster">
            {#if m.poster_url}
              <img src={m.poster_url} alt="" />
            {:else}
              <Film size={22} />
            {/if}
          </div>
          <div class="cd-head-info">
            <div class="cd-pills">
              <span class="v-pill gold tnum">{m.year || 'Movie'}</span>
              {#if m.tmdb_id > 0}<span class="v-pill indigo tnum">TMDB</span>{/if}
              {#if m.pinned}<span class="v-pill amber"><Pin size={10} /> {t('Pinned')}</span>{/if}
              {#if !m.monitored}<span class="v-pill slate">{t('Unmonitored')}</span>{/if}
            </div>
            <h3 id="cd-movie-title" data-no-i18n>{m.title}</h3>
            {#if m.overview || detailOverviews[`movie:${m.id}`]}<p class="cd-overview" data-no-i18n>{m.overview || detailOverviews[`movie:${m.id}`]}</p>{/if}
          </div>
        </div>
        <button type="button" class="cd-close" aria-label={t('Close')} onclick={closeDetail}><X size={16} /></button>
      </div>

      {#if isOwner || onDemandAvailable}
        <div class="cd-actions">
          {#if onDemandAvailable}
            <button
              type="button"
              class="v-btn xs-a"
              onclick={() => {
                const target = { mediaType: 'movie', titleId: m.id, episodeId: 0, titleName: m.title };
                closeDetail();
                onDemandTarget = target;
              }}
            >
              <Zap size={13} /> {t('Instant Stream')}
            </button>
          {/if}
          {#if isOwner}
          <button type="button" class="v-btn-ghost xs-a" disabled={!!busySync[`movie:${m.id}`]} onclick={() => syncMovie(m)}>
            <RefreshCw size={13} class={busySync[`movie:${m.id}`] ? 'spin' : ''} /> {t('Sync TMDB')}
          </button>
          <button type="button" class="v-btn-ghost xs-a" class:is-pinned={m.pinned} onclick={() => togglePin(m)}>
            <Pin size={13} /> {m.pinned ? t('Unpin') : t('Pin')}
          </button>
          <button type="button" class="v-btn-ghost xs-a" class:is-mon={m.monitored} onclick={() => toggleMonitored(m)}>
            {#if m.monitored}<Eye size={13} /> {t('Monitored')}{:else}<EyeOff size={13} /> {t('Unmonitored')}{/if}
          </button>
          <button type="button" class="v-btn-ghost xs-a danger" disabled={!!busyDelete[`movie:${m.id}`]} onclick={() => deleteMovie(m)}>
            <Trash2 size={13} /> {t('Remove')}
          </button>
          {/if}
        </div>
      {/if}

      <div class="cd-body">
        {#if isOwner && manualTMDBOpen[`movie:${m.id}`]}
          <TmdbPicker
            inputId={`movie-tmdb-id-${m.id}`}
            inputName={`movie_tmdb_id_${m.id}`}
            kind="movie"
            initialQuery={m.title}
            busy={!!busySync[`movie:${m.id}`]}
            onPick={(tid) => syncMovie(m, tid)}
            onCancel={() => (manualTMDBOpen = { ...manualTMDBOpen, [`movie:${m.id}`]: false })}
          />
        {/if}

        <div class="cd-sec-hdr">{t('Quality Versions')}</div>
        {#each m.slots as sl (sl.id)}
          <div class="slot-line">
            <div class="slot-meta">
              <span class="slot-name" data-no-i18n={BUILT_IN_SLOTS.includes(sl.label) ? undefined : ''}><Layers size={13} /> {sl.label}</span>
              {#if isOwner && profiles.length > 0}
                <select
                  id="lib-slot-profile-{sl.id}"
                  name="lib_slot_profile_{sl.id}"
                  class="prof-inline-sel"
                  aria-label={t('Quality Profile')}
                  value={sl.profile || 'any'}
                  disabled={!!busyProfile[`slot:${sl.id}`]}
                  onchange={(e) => updateSlotProfile(m.id, sl.id, e.currentTarget.value, sl.profile || 'any', e.currentTarget)}
                >
                  {#each profiles as p}<option value={p.id}>{p.name}</option>{/each}
                </select>
              {:else}
                <span class="slot-prof">{sl.profile}</span>
              {/if}
            </div>
            <div class="slot-right">
              <span class="v-pill" class:emerald={sl.status === 'available'} class:indigo={sl.status === 'grabbed'} class:amber={sl.status === 'missing'}>
                {movieStatusLabel(sl.status)}
              </span>
              {#if playerEnabled && onPlayPath && sl.status === 'available' && sl.file_path}
                <button type="button" class="mini-btn play" title={t('Play')} onclick={() => { const p = sl.file_path; const r = sl.root_id || ''; closeDetail(); onPlayPath(p, r); }}>
                  <Play size={12} fill="currentColor" /> {t('Play')}
                </button>
              {/if}
              {#if isOwner}
                <button type="button" class="mini-btn hunt" title={t('Search Releases')} onclick={() => openMovieSearch(m, sl)}>
                  <Search size={12} /> {t('Search')}
                </button>
                {#if m.slots.length > 1}
                  <button type="button" class="mini-btn del" title={t('Delete slot')} disabled={!!busyDelete[`slot:${sl.id}`]} onclick={() => deleteSlot(m.id, sl)}>
                    <Trash2 size={12} />
                  </button>
                {/if}
              {/if}
            </div>
          </div>
        {/each}

        {#if isOwner}
          {#if addSlotMovieId === m.id}
            <form class="inline-slot-form" onsubmit={(e) => addSlotToMovie(e, m.id)}>
              <input
                id="lib-add-slot-label-{m.id}"
                name="lib_add_slot_label_{m.id}"
                class="v-input sm-in"
                type="text"
                placeholder="Slot label (e.g. 4K Remux)"
                bind:value={addSlotLabel}
                required
              />
              <select
                id="lib-add-slot-profile-{m.id}"
                name="lib_add_slot_profile_{m.id}"
                class="v-input sm-in"
                bind:value={addSlotProfile}
              >
                {#if profiles.length > 0}
                  {#each profiles as p}<option value={p.id}>{p.name}</option>{/each}
                {:else}
                  <option value="any">{t('No Profile (Best Available)')}</option>
                  <option value="1080p-direct">{t('1080p Direct-Play')}</option>
                  <option value="2160p-dv-remux">{t('2160p DV Remux')}</option>
                {/if}
              </select>
              <div class="inline-slot-acts">
                <button type="button" class="v-btn-ghost xs" onclick={() => (addSlotMovieId = 0)}>{t('Cancel')}</button>
                <button type="submit" class="v-btn xs">{t('Add Slot')}</button>
              </div>
            </form>
          {:else}
            <button
              type="button"
              class="add-slot-link"
              onclick={() => { addSlotMovieId = m.id; addSlotLabel = ''; addSlotProfile = 'any'; }}
            >
              <Plus size={12} /> {t('Add Quality Slot')}
            </button>
          {/if}
        {/if}
      </div>
    </div>
  </div>
{:else if activeSeries}
  {@const sr = activeSeries}
  {@const seasons = seasonsForSeries(sr)}
  {@const counts = seriesCounts(sr)}
  <div class="cd-backdrop" use:portal role="presentation" onclick={(e) => { if (e.target === e.currentTarget) closeDetail(); }}>
    <div class="cd-dialog" role="dialog" aria-modal="true" aria-labelledby="cd-tv-title">
      <div class="cd-head">
        <div class="cd-head-l">
          <div class="cd-mini-poster tv">
            {#if sr.poster_url}
              <img src={sr.poster_url} alt="" />
            {:else}
              <Tv size={22} />
            {/if}
          </div>
          <div class="cd-head-info">
            <div class="cd-pills">
              <span class="v-pill cyan tnum">{sr.year || 'Series'}</span>
              <span class="v-pill tnum">{counts.have}/{counts.total} {t('eps')}</span>
              {#if sr.tmdb_id > 0}<span class="v-pill indigo tnum">TMDB</span>{/if}
              {#if isOwner && !sr.meta_synced_at && !loadedSeriesSynced[sr.id]}<span class="v-pill amber">{t('Unsynced')}</span>{/if}
            </div>
            <h3 id="cd-tv-title" data-no-i18n>{sr.title}</h3>
            {#if sr.overview || detailOverviews[`tv:${sr.id}`]}<p class="cd-overview" data-no-i18n>{sr.overview || detailOverviews[`tv:${sr.id}`]}</p>{/if}
          </div>
        </div>
        <button type="button" class="cd-close" aria-label={t('Close')} onclick={closeDetail}><X size={16} /></button>
      </div>

      {#if isOwner}
        <div class="cd-actions">
          <button type="button" class="v-btn-ghost xs-a" disabled={!!busySync[sr.id]} onclick={() => syncSeries(sr)}>
            <RefreshCw size={13} class={busySync[sr.id] ? 'spin' : ''} /> {t('Sync TMDB')}
          </button>
          <button type="button" class="v-btn-ghost xs-a" class:is-pinned={sr.pinned} onclick={() => togglePin(sr)}>
            <Pin size={13} /> {sr.pinned ? t('Unpin') : t('Pin')}
          </button>
          <button type="button" class="v-btn-ghost xs-a" class:is-mon={sr.monitored} onclick={() => toggleMonitored(sr)}>
            {#if sr.monitored}<Eye size={13} /> {t('Monitored')}{:else}<EyeOff size={13} /> {t('Unmonitored')}{/if}
          </button>
          <button type="button" class="v-btn-ghost xs-a danger" disabled={!!busyDelete[`tv:${sr.id}`]} onclick={() => deleteTV(sr)}>
            <Trash2 size={13} /> {t('Remove')}
          </button>
        </div>
      {/if}

      <div class="cd-body">
        {#if isOwner && profiles.length > 0}
          <div class="tv-prof-row">
            <label class="tv-prof-lbl" for="lib-tv-profile-{sr.id}">{t('Quality Profile')}</label>
            <select
              id="lib-tv-profile-{sr.id}"
              name="lib_tv_profile_{sr.id}"
              class="prof-inline-sel"
              value={sr.profile || 'any'}
              disabled={!!busyProfile[`tv:${sr.id}`]}
              onchange={(e) => updateSeriesProfile(sr.id, e.currentTarget.value, sr.profile || 'any', e.currentTarget)}
            >
              {#each profiles as p}<option value={p.id}>{p.name}</option>{/each}
            </select>
          </div>
        {/if}

        {#if isOwner && manualTMDBOpen[sr.id]}
          <TmdbPicker
            inputId={`tmdb-id-${sr.id}`}
            inputName={`tmdb_id_${sr.id}`}
            kind="tv"
            initialQuery={sr.title}
            busy={!!busySync[sr.id]}
            onPick={(tid) => syncSeries(sr, tid)}
            onCancel={() => (manualTMDBOpen = { ...manualTMDBOpen, [sr.id]: false })}
          />
        {/if}

        {#each seasons as se (se.season)}
          {@const isOpen = !!openSeasons[seasonKey(sr.id, se.season)]}
          <div class="season-box">
            <div class="season-head-row">
              <button
                type="button"
                class="season-toggle"
                aria-expanded={isOpen}
                onclick={() => toggleSeason(sr, se.season)}
              >
                <span class="season-lbl">
                  {#if isOpen}<ChevronDown size={14} />{:else}<ChevronRight size={14} />{/if}
                  {t('Season')} {se.season}
                </span>
                <span class="season-counts tnum">
                  {se.have}/{se.total} {t('available')}
                  {#if se.grabbed > 0} · <em class="indigo-txt">{se.grabbed} {t('grabbed')}</em>{/if}
                  {#if se.skipped > 0} · {se.skipped} {t('unmonitored')}{/if}
                </span>
              </button>
              {#if isOwner && se.season > 0}
                <button
                  type="button"
                  class="mini-btn hunt season-search-btn"
                  aria-label="{t('Search Season')} {se.season}"
                  title={t('Search Season')}
                  onclick={() => openSeasonSearch(sr, se.season)}
                >
                  <Search size={12} /> {t('Search Season')}
                </button>
              {/if}
            </div>
            {#if isOpen}
              <div class="ep-list">
                {#if loadingEpisodes[sr.id] && se.episodes.length === 0}
                  <div class="ep-loading">{t('Loading episodes…')}</div>
                {:else}
                  {#each se.episodes as ep (ep.id)}
                    {@const epPlayable = playerEnabled && onPlayPath && ep.status === 'available' && ep.file_path}
                    <div class="ep-row">
                      <span class="ep-code tnum">S{pad2(ep.season_number)}E{pad2(ep.episode_number)}</span>
                      <span class="ep-name" title={ep.name || `Episode ${ep.episode_number}`} data-no-i18n={ep.name ? '' : undefined}>
                        {ep.name || `Episode ${ep.episode_number}`}
                      </span>
                      {#if ep.meta_locked}
                        <span class="ep-lock" title="Edited by you; TMDB sync will not overwrite"><Lock size={11} /></span>
                      {/if}
                      {#if ep.air_date}
                        <span class="ep-air tnum">{ep.air_date}</span>
                      {/if}
                      {#if ep.status === 'available'}
                        <span class="v-pill emerald" title={t('Downloaded')}><HardDrive size={10} /> <span class="ep-pill-txt">{t('Downloaded')}</span></span>
                      {:else if ep.status === 'missing' && ep.unmonitored}
                        <span class="v-pill slate" title={t('Automatic search skips this episode')}><EyeOff size={10} /> <span class="ep-pill-txt">{t('Unmonitored')}</span></span>
                      {:else if ep.status === 'missing' && onDemandAvailable}
                        <span class="v-pill cyan" title={t('Stream')}><Zap size={10} /> <span class="ep-pill-txt">{t('Stream')}</span></span>
                      {:else}
                        <span class="v-pill" class:indigo={ep.status === 'grabbed'} class:amber={ep.status === 'missing'}>
                          {movieStatusLabel(ep.status)}
                        </span>
                      {/if}
                      {#if epPlayable}
                        <button
                          type="button"
                          class="mini-btn play"
                          aria-label="{t('Play')} S{pad2(ep.season_number)}E{pad2(ep.episode_number)}"
                          title={t('Play')}
                          onclick={() => { const p = ep.file_path; const r = ep.root_id || ''; closeDetail(); onPlayPath(p, r); }}
                        >
                          <Play size={12} fill="currentColor" />
                        </button>
                      {/if}
                      {#if onDemandAvailable && !epPlayable}
                        <button
                          type="button"
                          class="mini-btn play"
                          aria-label="Instant stream S{pad2(ep.season_number)}E{pad2(ep.episode_number)}"
                          title={t('Instant Stream')}
                          onclick={() => {
                            const target = {
                              mediaType: 'tv',
                              titleId: sr.id,
                              episodeId: ep.id,
                              titleName: `${sr.title} · S${pad2(ep.season_number)}E${pad2(ep.episode_number)}${ep.name ? ` — ${ep.name}` : ''}`,
                            };
                            closeDetail();
                            onDemandTarget = target;
                          }}
                        >
                          <Zap size={12} />
                        </button>
                      {/if}
                      {#if isOwner}
                        <button
                          type="button"
                          class="mini-btn hunt"
                          aria-label="Search releases for S{pad2(ep.season_number)}E{pad2(ep.episode_number)}"
                          title={t('Search Releases')}
                          onclick={() => openEpisodeSearch(sr, ep)}
                        >
                          <Search size={12} />
                        </button>
                      {/if}
                    </div>
                  {/each}
                {/if}
              </div>
            {/if}
          </div>
        {/each}
      </div>
    </div>
  </div>
{/if}

<ReleaseSearchModal
  target={searchModalTarget}
  onClose={() => (searchModalTarget = null)}
  onGrabbed={onRefresh}
  {onOpenVPN}
  {onOpenIndexers}
  {onOpenClients}
  {onNotice}
/>

{#if onDemandTarget}
  <OnDemandStreamModal
    mediaType={onDemandTarget.mediaType}
    titleId={onDemandTarget.titleId}
    episodeId={onDemandTarget.episodeId}
    titleName={onDemandTarget.titleName}
    {isOwner}
    autoFullscreen={true}
    onClose={() => (onDemandTarget = null)}
    {onNotice}
  />
{/if}

{#if removeTarget && isOwner}
  <RemoveTitleModal
    item={removeTarget.item}
    onCancel={() => (removeTarget = null)}
    onConfirm={(alsoFiles) => { const r = removeTarget; removeTarget = null; removeTitle(r.kind, r.item, alsoFiles); }}
  />
{/if}

<style>
  .lib-toolbar {
    display: flex; align-items: center; justify-content: space-between; gap: 12px; flex-wrap: wrap;
    margin-bottom: 18px;
  }
  .filter-bar { display: flex; flex-wrap: wrap; align-items: center; gap: 8px; }
  .search-wrap { position: relative; display: flex; align-items: center; }
  :global(.s-ic) { position: absolute; left: 11px; color: var(--dim); pointer-events: none; }
  .s-in { padding-left: 32px; width: 190px; height: 36px; font-size: 0.82rem; }
  .f-sel { width: auto; min-width: 118px; height: 36px; font-size: 0.8rem; }
  @media (max-width: 720px) {
    .filter-bar { width: 100%; }
    .search-wrap { flex: 1 1 100%; }
    .s-in { width: 100%; }
    .f-sel { min-width: 0; flex: 1 1 110px; }
  }
  .add-btn, .scan-btn { height: 36px; padding: 0 13px; font-size: 0.82rem; }
  :global(.spin-ic) { animation: libSpin 0.9s linear infinite; }
  @keyframes libSpin { from { transform: rotate(0deg); } to { transform: rotate(360deg); } }

  .view-seg {
    display: inline-flex; padding: 3px; border-radius: 9px; gap: 2px;
    background: rgba(15, 23, 42, 0.78); border: 1px solid var(--stroke);
  }
  .view-seg button {
    width: 30px; height: 28px; display: grid; place-items: center; border-radius: 6px;
    border: none; background: transparent; color: var(--muted); cursor: pointer;
  }
  .view-seg button:hover { color: #f8fafc; }
  .view-seg button.active { background: rgba(99, 102, 241, 0.28); color: #e0e7ff; }

  /* Compact Poster Wall: 6–8 crisp posters per row on desktop, scales smoothly to 1,000+ titles */
  .poster-wall {
    display: grid;
    grid-template-columns: repeat(auto-fill, minmax(150px, 1fr));
    gap: 14px;
  }
  .col-card {
    display: flex; flex-direction: column; gap: 7px; min-width: 0;
    transition: opacity 0.14s ease;
  }
  .col-card.dimmed { opacity: 0.58; }
  .col-card:hover { opacity: 1; }
  .col-poster-wrap { position: relative; }
  .col-poster-btn {
    position: relative; display: block; width: 100%; aspect-ratio: 2 / 3;
    padding: 0; border-radius: 12px; overflow: hidden; cursor: pointer;
    background: linear-gradient(160deg, #162e52 0%, #0b1629 100%);
    border: 1px solid rgba(148, 163, 184, 0.18);
    transition: transform 0.16s ease, border-color 0.16s ease, box-shadow 0.16s ease;
  }
  .col-poster-btn:hover, .col-poster-btn:focus-visible {
    transform: translateY(-3px);
    border-color: rgba(129, 140, 248, 0.65);
    box-shadow: 0 12px 28px rgba(0, 0, 0, 0.45);
    outline: none;
  }
  .col-poster-img { width: 100%; height: 100%; object-fit: cover; display: block; }
  .col-poster-fallback {
    width: 100%; height: 100%; padding: 14px;
    display: flex; flex-direction: column; align-items: center; justify-content: center; gap: 10px;
    text-align: center; color: var(--gold);
  }
  .col-poster-fallback.tv { color: var(--cyan); }
  .col-poster-fallback span {
    font-size: 0.78rem; font-weight: 700; color: #e2e8f0;
    display: -webkit-box; -webkit-line-clamp: 3; line-clamp: 3; -webkit-box-orient: vertical; overflow: hidden;
  }
  .col-status {
    position: absolute; top: 8px; left: 8px; padding: 2px 7px; border-radius: 999px;
    display: inline-flex; align-items: center; gap: 3px;
    font-size: 0.65rem; font-weight: 800; letter-spacing: 0.04em; text-transform: uppercase;
    backdrop-filter: blur(8px); -webkit-backdrop-filter: blur(8px);
  }
  .col-status.missing { background: rgba(15, 23, 42, 0.82); color: #fcd34d; border: 1px solid rgba(251, 191, 36, 0.45); }
  .col-flags { position: absolute; top: 8px; right: 8px; display: flex; gap: 4px; }
  .col-flag {
    width: 20px; height: 20px; border-radius: 50%; display: grid; place-items: center;
    background: rgba(10, 15, 28, 0.8); backdrop-filter: blur(6px);
  }
  .col-flag.pin { color: #fbbf24; }
  .col-flag.off { color: #94a3b8; }
  .col-bar {
    position: absolute; left: 0; right: 0; bottom: 0; height: 22px;
    background: rgba(8, 13, 25, 0.84);
    border-top: 1px solid rgba(148, 163, 184, 0.2);
    backdrop-filter: blur(8px); -webkit-backdrop-filter: blur(8px);
    overflow: hidden;
  }
  .col-bar-fill {
    position: absolute; inset: 0 auto 0 0; height: 100%;
    background: linear-gradient(90deg, rgba(99, 102, 241, 0.78), rgba(56, 189, 248, 0.72));
    transition: width 0.25s ease;
  }
  .col-bar-fill.available {
    background: linear-gradient(90deg, rgba(16, 185, 129, 0.86), rgba(52, 211, 153, 0.78));
  }
  .col-bar-fill.stream {
    background: linear-gradient(90deg, rgba(8, 145, 178, 0.88), rgba(99, 102, 241, 0.82));
  }
  .col-bar-fill.missing {
    background: rgba(245, 158, 11, 0.35);
  }
  .col-bar-text {
    position: relative; z-index: 1; height: 100%;
    display: flex; align-items: center; justify-content: space-between;
    padding: 0 8px;
    font-size: 0.67rem; font-weight: 800; letter-spacing: 0.03em;
    color: #f8fafc;
    text-shadow: 0 1px 2px rgba(0, 0, 0, 0.7);
  }
  .col-bar.missing .col-bar-text { color: #fde68a; }
  .col-play-fab {
    position: absolute; right: 8px; bottom: 30px; width: 32px; height: 32px; border-radius: 50%;
    border: 1px solid rgba(52, 211, 153, 0.65); background: rgba(16, 185, 129, 0.92); color: #052e16;
    display: grid; place-items: center; cursor: pointer;
    box-shadow: 0 6px 16px rgba(0, 0, 0, 0.45);
    transition: transform 0.14s ease, background 0.14s ease;
  }
  .col-play-fab:hover { transform: scale(1.08); background: #34d399; }
  .col-play-fab.stream {
    border-color: rgba(103, 232, 249, 0.7); background: linear-gradient(135deg, #06b6d4 0%, #6366f1 100%); color: #fff;
  }
  .col-play-fab.stream:hover { background: linear-gradient(135deg, #22d3ee 0%, #818cf8 100%); }
  .col-meta-btn {
    display: flex; flex-direction: column; gap: 2px; padding: 0 2px;
    border: none; background: transparent; text-align: left; cursor: pointer; min-width: 0;
  }
  .col-meta-btn strong {
    font-size: 0.82rem; font-weight: 700; color: #f1f5f9;
    white-space: nowrap; overflow: hidden; text-overflow: ellipsis;
  }
  .col-meta-btn span { font-size: 0.72rem; color: var(--muted); }

  /* Ultra-compact List View for managing 1,000+ titles */
  .col-list { display: flex; flex-direction: column; gap: 6px; }
  .col-row {
    display: flex; align-items: center; justify-content: space-between; gap: 10px;
    padding: 6px 10px; border-radius: 10px;
    background: var(--surface); border: 1px solid var(--stroke);
    transition: border-color 0.14s ease, opacity 0.14s ease;
  }
  .col-row.dimmed { opacity: 0.6; }
  .col-row:hover { border-color: rgba(129, 140, 248, 0.45); opacity: 1; }
  .col-row-main {
    display: flex; align-items: center; gap: 10px; flex: 1; min-width: 0;
    border: none; background: transparent; color: inherit; text-align: left; cursor: pointer; padding: 0;
  }
  .col-thumb {
    width: 28px; height: 40px; border-radius: 5px; overflow: hidden; flex-shrink: 0;
    display: grid; place-items: center; background: rgba(15, 23, 42, 0.85); color: var(--gold);
  }
  .col-thumb.tv { color: var(--cyan); }
  .col-thumb img { width: 100%; height: 100%; object-fit: cover; }
  .col-row-title {
    font-size: 0.86rem; font-weight: 700; color: #f8fafc;
    flex: 1; min-width: 0; white-space: nowrap; overflow: hidden; text-overflow: ellipsis;
  }
  .col-row-year { font-size: 0.76rem; color: var(--muted); flex-shrink: 0; }
  .col-row-prof {
    font-size: 0.72rem; color: #94a3b8; padding: 2px 7px; border-radius: 6px;
    background: rgba(15, 23, 42, 0.7); border: 1px solid var(--stroke); flex-shrink: 0;
  }
  .col-row-ic { display: inline-flex; flex-shrink: 0; }
  .col-row-main .v-pill { flex-shrink: 0; white-space: nowrap; }
  .ep-row .v-pill, .ep-row .mini-btn { flex-shrink: 0; }
  .col-row-ic.pin { color: #fbbf24; }
  .col-row-ic.off { color: #94a3b8; }
  .col-row-acts { display: flex; align-items: center; gap: 6px; flex-shrink: 0; }

  /* Centered Detail Modal */
  .cd-backdrop {
    position: fixed; inset: 0; z-index: 190;
    background: rgba(6, 10, 19, 0.78); backdrop-filter: blur(8px); -webkit-backdrop-filter: blur(8px);
    display: grid; place-items: center; padding: 20px;
  }
  .cd-dialog {
    width: min(720px, 96vw); max-height: 86vh; display: flex; flex-direction: column;
    border-radius: 16px; overflow: hidden;
    background: linear-gradient(180deg, rgba(18, 28, 48, 0.99) 0%, rgba(12, 19, 34, 0.99) 100%);
    border: 1px solid rgba(99, 102, 241, 0.34);
    box-shadow: 0 28px 70px rgba(0, 0, 0, 0.65);
  }
  .cd-head {
    display: flex; justify-content: space-between; align-items: flex-start; gap: 14px;
    padding: 18px 20px 14px; border-bottom: 1px solid var(--stroke);
  }
  .cd-head-l { display: flex; gap: 14px; min-width: 0; flex: 1; }
  .cd-mini-poster {
    width: 62px; height: 93px; border-radius: 9px; overflow: hidden; flex-shrink: 0;
    display: grid; place-items: center; background: rgba(15, 23, 42, 0.85); color: var(--gold);
    border: 1px solid rgba(148, 163, 184, 0.2);
  }
  .cd-mini-poster.tv { color: var(--cyan); }
  .cd-mini-poster img { width: 100%; height: 100%; object-fit: cover; }
  .cd-head-info { min-width: 0; flex: 1; display: flex; flex-direction: column; gap: 6px; }
  .cd-pills { display: flex; align-items: center; gap: 6px; flex-wrap: wrap; }
  .cd-head-info h3 { margin: 0; font-size: 1.15rem; font-weight: 800; color: #f8fafc; line-height: 1.25; }
  .cd-overview {
    margin: 0; font-size: 0.79rem; color: var(--muted); line-height: 1.45;
    display: -webkit-box; -webkit-line-clamp: 3; line-clamp: 3; -webkit-box-orient: vertical; overflow: hidden;
  }
  .cd-close {
    width: 32px; height: 32px; border-radius: 9px; flex-shrink: 0;
    border: 1px solid var(--stroke); background: rgba(15, 23, 42, 0.65);
    color: var(--muted); display: grid; place-items: center; cursor: pointer;
  }
  .cd-close:hover { color: #fff; border-color: rgba(129, 140, 248, 0.5); }
  .cd-actions {
    display: flex; align-items: center; gap: 8px; flex-wrap: wrap;
    padding: 10px 20px; background: rgba(10, 15, 28, 0.5); border-bottom: 1px solid var(--stroke);
  }
  .xs-a { height: 30px; padding: 0 10px; font-size: 0.76rem; }
  .xs-a.is-pinned { border-color: rgba(245, 158, 11, 0.55); color: #fbbf24; }
  .xs-a.is-mon { border-color: rgba(16, 185, 129, 0.45); color: #34d399; }
  .xs-a.danger:hover { border-color: var(--coral); color: var(--coral); }
  .cd-body {
    flex: 1; overflow-y: auto; padding: 16px 20px 20px;
    display: flex; flex-direction: column; gap: 10px;
  }
  .cd-sec-hdr {
    font-size: 0.7rem; font-weight: 800; letter-spacing: 0.08em; text-transform: uppercase; color: var(--muted);
  }

  .add-drawer { margin-bottom: 20px; }
  .drawer-head { margin-bottom: 16px; }
  .drawer-head h3 { margin: 0; font-size: 1.05rem; font-weight: 700; }
  .form-grid-2 { display: grid; grid-template-columns: minmax(0, 1.8fr) minmax(120px, 0.7fr); gap: 14px; }
  .form-grid-4 { display: grid; grid-template-columns: repeat(3, minmax(0, 1fr)); gap: 14px; }
  .span-2 { grid-column: span 2; }
  .slot-cards { display: grid; grid-template-columns: repeat(3, minmax(0, 1fr)); gap: 12px; margin-top: 4px; }
  .v-tile.compact { padding: 13px 15px; gap: 4px; }
  .slot-sub { font-size: 0.76rem; color: var(--muted); }
  .drawer-foot { display: flex; justify-content: flex-end; gap: 10px; margin-top: 18px; }

  .empty-hero {
    text-align: center; padding: 52px 28px;
    display: flex; flex-direction: column; align-items: center; gap: 10px;
  }
  .empty-ring {
    width: 68px; height: 68px; border-radius: 50%; display: grid; place-items: center;
    background: var(--gold-soft); color: var(--gold); border: 2px solid var(--gold);
    box-shadow: 0 0 0 7px rgba(229, 185, 85, 0.08), 0 0 26px var(--gold-glow); margin-bottom: 6px;
  }
  .empty-ring.cyan {
    background: var(--cyan-soft); color: var(--cyan); border-color: var(--cyan);
    box-shadow: 0 0 0 7px rgba(74, 198, 232, 0.08), 0 0 24px rgba(74, 198, 232, 0.24);
  }
  .empty-hero h3 { margin: 0; font-size: 1.18rem; }
  .empty-hero p { margin: 0; color: var(--muted); font-size: 0.88rem; max-width: 48ch; line-height: 1.5; }
  .empty-acts { display: flex; gap: 10px; flex-wrap: wrap; justify-content: center; margin-top: 10px; }

  .slot-line {
    display: flex; justify-content: space-between; align-items: center; gap: 8px; flex-wrap: wrap;
    padding: 9px 11px; border-radius: 9px; background: var(--canvas); border: 1px solid var(--stroke); font-size: 0.82rem;
  }
  .slot-meta { display: flex; flex-direction: column; gap: 3px; min-width: 0; }
  .slot-name { display: inline-flex; align-items: center; gap: 6px; font-weight: 600; }
  .slot-prof { font-size: 0.7rem; color: var(--dim); padding-left: 19px; }
  .prof-inline-sel {
    max-width: 210px; padding: 3px 7px; border-radius: 6px;
    border: 1px solid var(--stroke); background: rgba(15, 23, 42, 0.7);
    color: var(--text-secondary); font-size: 0.74rem; cursor: pointer;
  }
  .tv-prof-row {
    display: flex; align-items: center; justify-content: space-between; gap: 8px;
    padding-bottom: 8px; border-bottom: 1px solid var(--border-subtle);
  }
  .tv-prof-lbl { font-size: 0.76rem; color: var(--muted); font-weight: 600; }
  .slot-right { display: flex; align-items: center; gap: 6px; flex-shrink: 0; }

  .mini-btn {
    display: inline-flex; align-items: center; gap: 4px;
    height: 27px; padding: 0 9px; border-radius: 7px;
    font-size: 0.74rem; font-weight: 600; cursor: pointer;
    border: 1px solid var(--stroke); background: rgba(15, 23, 42, 0.7); color: #cbd5e1;
  }
  .mini-btn:hover { border-color: rgba(129, 140, 248, 0.5); color: #fff; }
  .mini-btn.play { background: rgba(16, 185, 129, 0.18); border-color: rgba(16, 185, 129, 0.45); color: #6ee7b7; }
  .mini-btn.play:hover { background: rgba(16, 185, 129, 0.3); border-color: #34d399; color: #ecfdf5; }
  .mini-btn.hunt:hover { background: rgba(99, 102, 241, 0.24); border-color: rgba(129, 140, 248, 0.55); color: #e0e7ff; }
  .mini-btn.del { padding: 0 6px; color: var(--muted); }
  .mini-btn.del:hover { border-color: var(--coral); color: var(--coral); }

  .add-slot-link {
    align-self: flex-start; display: inline-flex; align-items: center; gap: 5px;
    background: transparent; border: none; color: #818cf8;
    font-size: 0.78rem; font-weight: 600; cursor: pointer; padding: 4px 2px;
  }
  .add-slot-link:hover { color: #a5b4fc; }
  .inline-slot-form {
    display: flex; flex-direction: column; gap: 7px; padding: 10px; border-radius: 9px;
    background: rgba(15, 23, 42, 0.6); border: 1px solid rgba(99, 102, 241, 0.3);
  }
  .sm-in { height: 34px; font-size: 0.8rem; }
  .inline-slot-acts { display: flex; justify-content: flex-end; gap: 6px; }
  .v-btn.xs, .v-btn-ghost.xs { padding: 4px 10px; font-size: 0.74rem; height: auto; }

  .season-box {
    border-radius: 10px; border: 1px solid var(--stroke); background: var(--canvas); overflow: hidden;
  }
  .season-head-row { display: flex; align-items: center; gap: 8px; padding-right: 8px; }
  .season-head-row .season-toggle { flex: 1; }
  .season-search-btn { white-space: nowrap; gap: 5px; padding: 4px 9px; font-size: 11px; }
  .season-toggle {
    width: 100%; padding: 9px 11px; background: transparent; border: none; color: var(--text);
    display: flex; justify-content: space-between; align-items: center; cursor: pointer;
    font-size: 0.82rem; font-weight: 600;
  }
  .season-toggle:hover { background: rgba(99, 102, 241, 0.08); }
  .season-lbl { display: inline-flex; align-items: center; gap: 5px; }
  .season-counts { font-size: 0.74rem; color: var(--muted); font-weight: 500; }
  .indigo-txt { font-style: normal; color: #a5b4fc; }

  .ep-list { border-top: 1px solid var(--stroke); display: flex; flex-direction: column; max-height: 260px; overflow-y: auto; }
  .ep-loading { padding: 8px 11px; font-size: 0.78rem; color: var(--muted); }
  .lib-more-row { display: flex; align-items: center; justify-content: center; gap: 10px; flex-wrap: wrap; margin-top: 20px; padding: 12px; }
  .lib-more-meta { font-size: 0.82rem; color: var(--muted); }
  .ep-row {
    display: flex; align-items: center; gap: 8px; padding: 7px 11px;
    border-bottom: 1px solid rgba(148, 163, 184, 0.08); font-size: 0.78rem;
  }
  .ep-row:last-child { border-bottom: none; }
  .ep-code { font-weight: 700; color: #a5b4fc; font-size: 0.75rem; flex-shrink: 0; }
  .ep-name { flex: 1; min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; color: var(--muted); }
  .ep-air { font-size: 0.71rem; color: var(--dim); flex-shrink: 0; }
  .ep-lock { color: #fbbf24; display: inline-flex; align-items: center; flex-shrink: 0; }

  :global(.spin) { animation: vSpin 0.9s linear infinite; }
  @keyframes vSpin { from { transform: rotate(0deg); } to { transform: rotate(360deg); } }

  @media (max-width: 780px) {
    .form-grid-2, .form-grid-4, .slot-cards { grid-template-columns: 1fr; }
    .span-2 { grid-column: span 1; }
    .poster-wall { grid-template-columns: repeat(auto-fill, minmax(126px, 1fr)); gap: 10px; }
    .col-row-prof { display: none; }
    .cd-backdrop { padding: 0; }
    .cd-dialog {
      width: 100vw;
      max-height: 100dvh;
      height: 100dvh;
      border-radius: 0;
      padding-top: env(safe-area-inset-top, 0px);
      padding-bottom: env(safe-area-inset-bottom, 0px);
    }
  }
  @media (pointer: coarse) {
    .col-play-fab { width: 42px; height: 42px; }
    .cd-close { width: 42px; height: 42px; }
    .xs-a { min-height: 40px; padding: 0 12px; }
    .mini-btn { min-height: 40px; min-width: 40px; padding: 0 11px; justify-content: center; }
  }
  @media (max-width: 640px) {
    .mob-lbl { display: none; }
    .col-row-year, .row-manage, .btn-txt, .ep-air, .ep-pill-txt { display: none; }
    .col-row { padding: 6px 8px; gap: 6px; }
    .col-row-main { gap: 8px; }
    .ep-row { padding: 7px 8px; gap: 6px; }
    .scan-btn { min-width: 38px; padding: 0 10px; justify-content: center; }
  }
</style>
