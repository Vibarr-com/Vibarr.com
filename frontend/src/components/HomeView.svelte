<script>
  import {
    Search, Film, Tv, Compass, Download, HardDrive, Cpu, ShieldCheck, ShieldAlert,
    CheckCircle2, Circle, ArrowRight, Plus, Inbox, Star, X, Calendar, CalendarClock,
    RefreshCw, Activity, Layers, PlayCircle, Sparkles, Rocket, EyeOff, Wrench,
    SlidersHorizontal, ArrowUp, ArrowDown, RotateCcw, Check, Play, AlertTriangle, BarChart3,
    Bookmark
  } from '@lucide/svelte';
  import { onMount, onDestroy } from 'svelte';
  import PosterCarousel from './PosterCarousel.svelte';
  import ContinueRail from './ContinueRail.svelte';
  import HouseholdSpotlight from './HouseholdSpotlight.svelte';
  import { retiredClients } from './settings/downloadClients.js';
  import { getLang, t, fmtNum, uiLocale } from '../lib/i18n.svelte.js';
  import { downloaderReadiness } from '../lib/setupReadiness.js';
  import { router } from '../lib/stores/router.svelte.js';
  import { session } from '../lib/stores/workspace.svelte.js';

  let {
    summary = null,
    workspaceProfile = null,
    isOwner = false,
    canStreamOnDemand = false,
    setupAction = null,
    movies = [], tvSeries = [], indexers = [], downloadClients = [],
    downloadQueue = [], hooks = [], ledger = [], doctor = null,
    optimizerInfo = null, smartHunt = [], smartLoading = false, smartShuffling = false, smartSummary = '',
    continueWatching = [], showSmartHunt = true,
    requestedKeys = {},
    profiles = [], externalApps = [],
    onNav, onQuickAdd, onQuickRequest, onQuickBlacklist = null, onInspect, onResumeWatching, onRemoveWatching, onSyncUnsynced,
    onShuffleSmartHunt = null, onConfigureSmartHunt = null
  } = $props();

  const torrentsEnabled = $derived(workspaceProfile ? Boolean(workspaceProfile.torrents_enabled) : false);
  const usenetEnabled = $derived(workspaceProfile ? Boolean(workspaceProfile.usenet_enabled) : true);
  const requestsEnabled = $derived(workspaceProfile ? workspaceProfile.module_requests !== false : true);
  const requestsForMembers = $derived(workspaceProfile ? workspaceProfile.requests_for_members === true : false);
  const playerEnabled = $derived(workspaceProfile ? workspaceProfile.module_web_player !== false : true);
  const mediaConvertEnabled = $derived(workspaceProfile ? workspaceProfile.module_media_convert === true : false);
  const modePillLabel = $derived(
    workspaceProfile?.download_mode === 'torrent' ? 'Torrents Only'
    : workspaceProfile?.download_mode === 'both' ? 'Usenet + Torrents'
    : 'Usenet Only'
  );

  let searchQuery = $state('');
  let searchResults = $state([]);
  let searchError = $state('');
  let searching = $state(false);
  let searchSeq = 0;
  let searchTimer;
  let searchAbort = null;
  let syncingBulk = $state(false);

  // Personal recommendations ("Because You Watched..."), New Episodes Dropped, & My Watchlist
  let newEpisodes = $state([]);
  let recRails = $state([]);
  let watchlistItems = $state([]);
  let recAbort = null;
  let wlAbort = null;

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
    if ((workspaceProfile?.media_scope || 'both') === 'none') return;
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
    if ((workspaceProfile?.media_scope || 'both') === 'none') return;
    if (wlAbort) wlAbort.abort();
    const ctrl = new AbortController();
    wlAbort = ctrl;
    try {
      const res = await fetch('/api/v1/watchlist', { signal: ctrl.signal });
      if (!res.ok || ctrl.signal.aborted) return;
      const data = await res.json();
      if (ctrl.signal.aborted) return;
      watchlistItems = Array.isArray(data) ? data : (Array.isArray(data?.items) ? data.items : []);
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

  const lib = $derived(summary?.library || {
    movies: movies.length,
    movie_slots: movies.reduce((a, m) => a + (m.slots?.length || 0), 0),
    movie_slots_available: 0,
    movie_slots_missing: 0,
    series: tvSeries.length,
    episodes: tvSeries.reduce((a, s) => a + (s.episodes?.length || 0), 0),
    episodes_available: 0,
    episodes_grabbed: 0,
    episodes_missing: 0,
    episodes_undated: 0,
    series_unsynced: 0,
  });

  const ops = $derived(isOwner ? summary?.ops || null : null);
  // A child's Smart Hunt row is the list a grown-up picked, so shuffling or tuning it does nothing.
  const isKid = $derived(session.user?.role === 'kid');
  /** Translate a phrase with {name} placeholders, then fill them in. */
  const tf = (key, vars) => Object.entries(vars).reduce((out, [k, v]) => out.replaceAll(`{${k}}`, String(v)), t(key));
  const totalAvailable = $derived((lib.movie_slots_available || 0) + (lib.episodes_available || 0));
  const totalMissing = $derived((lib.movie_slots_missing || 0) + (lib.episodes_missing || 0));

  const healthyIndexers = $derived(
    ops ? ops.indexers.healthy : indexers.filter((i) => i.health_status === 'healthy' || i.status === 'healthy').length
  );
  const totalIndexers = $derived(ops ? ops.indexers.total : indexers.length);
  const totalClients = $derived(ops ? ops.download_clients : downloadClients.length);
  const totalHooks = $derived(ops ? ops.webhooks : hooks.length);
  const activeDownloadStates = new Set(['queued', 'grabbed', 'downloading', 'completed', 'stable', 'unpacking', 'unpacked', 'importing']);
  const activeDownloads = $derived(ops ? ops.active_downloads : downloadQueue.filter((d) => activeDownloadStates.has(d.state)).length);

  // ── Quick Setup Guide (owner-only, mode-tailored, one-click dismissible) ──
  const SETUP_GUIDE_KEY = 'vibarr_hide_setup_guide';
  function readGuideHidden() {
    try {
      return typeof localStorage !== 'undefined' && localStorage.getItem(SETUP_GUIDE_KEY) === '1';
    } catch {
      return false;
    }
  }
  let guideHidden = $state(readGuideHidden());
  function dismissGuide() {
    guideHidden = true;
    try { localStorage.setItem(SETUP_GUIDE_KEY, '1'); } catch {}
  }

  const stackMode = $derived(workspaceProfile?.stack_mode || 'vibarr');
  const guideModeLabel = $derived(
    stackMode === 'apps_only' ? '3rd-Party Apps Only'
    : stackMode === 'mixed' ? `${modePillLabel} + Apps`
    : modePillLabel
  );

  // Root folder readiness: the saved Media Library path must exist and be writable.
  let mediaFolderOk = $state(false);
  let mediaFolderPath = $state('');
  async function checkMediaFolder() {
    try {
      const sres = await fetch('/api/v1/settings');
      if (!sres.ok) return;
      const sdata = await sres.json();
      mediaFolderPath = (sdata.media_dir || '').trim();
      if (!mediaFolderPath) return;
      const vres = await fetch('/api/v1/system/path/validate', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ path: mediaFolderPath }),
      });
      if (vres.ok) {
        const v = await vres.json();
        mediaFolderOk = !!v.valid;
      }
    } catch {}
  }
  onMount(() => {
    if (isOwner && !guideHidden) checkMediaFolder();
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

  const hasApp = (kind) => (externalApps || []).some((a) => (a.app_type || '').toLowerCase() === kind);
  const vpnGuardOn = $derived(!!ops?.vpn?.kill_switch_enabled);

  const mediaScope = $derived(workspaceProfile?.media_scope || 'both');
  const iptvChannels = $derived(ops?.iptv?.channels || 0);
  const iptvStep = $derived({
    id: 'iptv',
    title: 'Add Live TV (IPTV) Sources',
    desc: iptvChannels > 0
      ? tf(ops?.iptv?.guides > 0 ? '{n} channels · TV guide connected' : '{n} channels · no TV guide yet', { n: iptvChannels })
      : 'Connect your M3U playlist and XMLTV guide to start watching live channels',
    done: iptvChannels > 0,
    route: 'media-iptv',
    optional: true,
  });
  const setupSteps = $derived.by(() => {
    if (mediaScope === 'none') {
      const minSteps = [];
      if (workspaceProfile?.module_web_player !== false || workspaceProfile?.module_media_convert) {
        minSteps.push({
          id: 'folders',
          title: 'Choose Media Folders',
          desc: mediaFolderOk ? tf('Media Library ready at {path}', { path: mediaFolderPath }) : 'Point Vibarr to your local video folders for Web Player or Convert',
          done: mediaFolderOk,
          route: 'config-folders',
        });
      }
      if (workspaceProfile?.module_iptv) minSteps.push(iptvStep);
      minSteps.push({ id: 'alerts', title: 'Webhooks & Alerts', desc: totalHooks > 0 ? tf('{n} webhook active', { n: totalHooks }) : 'Optional: Discord, Telegram, ntfy or Apprise alerts', done: totalHooks > 0, route: 'requests-notifications', optional: true });
      return minSteps;
    }
    if (stackMode === 'apps_only') {
      const appSteps = [];
      if (mediaScope !== 'tv') {
        appSteps.push({ id: 'radarr', title: 'Connect Radarr', desc: hasApp('radarr') ? 'Radarr connected for movies' : 'Link your existing Radarr so movie requests flow straight to it', done: hasApp('radarr'), route: 'config-migration' });
      }
      if (mediaScope !== 'movies') {
        appSteps.push({ id: 'sonarr', title: 'Connect Sonarr', desc: hasApp('sonarr') ? 'Sonarr connected for TV & anime' : 'Link your existing Sonarr for TV & anime requests', done: hasApp('sonarr'), route: 'config-migration' });
      }
      appSteps.push(
        { id: 'alerts', title: 'Webhooks & Alerts', desc: totalHooks > 0 ? tf('{n} webhook active', { n: totalHooks }) : 'Optional: Discord, Telegram, ntfy or Apprise alerts', done: totalHooks > 0, route: 'requests-notifications', optional: true },
      );
      return appSteps;
    }
    const clientStepTitle = torrentsEnabled && usenetEnabled
      ? 'Set Up Built-In Usenet & Torrents'
      : torrentsEnabled
        ? 'Configure Built-In BitTorrent'
        : 'Add Usenet Provider (Built-In)';
    const dl = downloaderReadiness({ ops, downloadClients, usenetEnabled, torrentsEnabled });
    const clientStepDesc = dl.ready
      ? tf('{n} downloader configured', { n: dl.usenet + dl.torrent })
      : dl.retired > 0 && !dl.any
        ? 'A download app from an older version is left over and cannot be used. Remove it and add your Usenet provider.'
        : dl.switchedOff > 0 && !dl.any
          ? 'Your Usenet provider is switched off. Switch it on or add another one.'
          : torrentsEnabled && usenetEnabled && dl.usenet > 0
            ? 'Usenet is ready. Turn on the built-in torrent engine too.'
            : torrentsEnabled && usenetEnabled && dl.torrent > 0
              ? 'Torrents are ready. Add your Usenet provider too.'
              : torrentsEnabled && usenetEnabled
                ? 'Enter your Usenet login and enable Vibarr’s Built-In BitTorrent engine behind VPN Guard'
                : torrentsEnabled
                  ? 'Configure Vibarr’s Built-In BitTorrent engine behind VPN Guard'
                  : 'Enter your Usenet server login inside Vibarr — no extra download containers needed';
    const steps = [
      { id: 'indexers', title: 'Connect Indexers', desc: totalIndexers > 0 ? tf('{healthy} of {total} healthy', { healthy: healthyIndexers, total: totalIndexers }) : (torrentsEnabled && usenetEnabled ? 'Add Newznab or Torznab sources' : torrentsEnabled ? 'Add Torznab torrent indexers' : 'Add Newznab Usenet indexers'), done: totalIndexers > 0, route: 'config-indexers' },
      { id: 'clients', title: clientStepTitle, desc: clientStepDesc, done: dl.ready, route: 'config-clients' },
      { id: 'folders', title: 'Choose Root Folders', desc: mediaFolderOk ? tf('Media Library ready at {path}', { path: mediaFolderPath }) : 'Pick your Media Library and Downloads folders with the folder browser', done: mediaFolderOk, route: 'config-folders' },
      { id: 'profiles', title: 'Review Quality Profiles', desc: (profiles?.length || 0) > 0 ? tf('{n} profiles ready', { n: profiles.length }) : 'Pick the resolution and quality you prefer', done: (profiles?.length || 0) > 0, route: 'config-profiles' },
    ];
    if (workspaceProfile?.module_iptv) steps.push(iptvStep);
    if (torrentsEnabled) {
      steps.push({ id: 'vpn', title: 'Turn On VPN Guard', desc: vpnGuardOn ? 'Torrents pause automatically if the tunnel drops' : 'Pause torrents automatically if your VPN tunnel drops', done: vpnGuardOn, route: 'config-vpn' });
    }
    steps.push({ id: 'alerts', title: 'Webhooks & Alerts', desc: totalHooks > 0 ? tf('{n} webhook active', { n: totalHooks }) : 'Optional: Discord, Telegram, ntfy or Apprise alerts', done: totalHooks > 0, route: 'requests-notifications', optional: true });
    if (stackMode === 'mixed') {
      const linked = (externalApps || []).length;
      steps.push({ id: 'apps', title: 'Connect 3rd-Party Apps', desc: linked > 0 ? tf('{n} app connected', { n: linked }) : 'Optional: link Radarr, Sonarr or Prowlarr alongside Vibarr', done: linked > 0, route: 'config-migration', optional: true });
    }
    const libCount = mediaScope === 'movies' ? lib.movies : mediaScope === 'tv' ? lib.series : (lib.movies + lib.series);
    const libDesc = libCount > 0
      ? (mediaScope === 'movies' ? tf('{n} movies tracked', { n: lib.movies }) : mediaScope === 'tv' ? tf('{n} series tracked', { n: lib.series }) : tf('{movies} movies · {series} series tracked', { movies: lib.movies, series: lib.series }))
      : 'Add titles from Smart Hunt or the search bar above';
    steps.push({ id: 'library', title: 'Build Your Library', desc: libDesc, done: libCount > 0, route: 'media-collection' });
    return steps;
  });
  const readyCount = $derived(setupSteps.filter((st) => st.done).length);
  const setupComplete = $derived(setupSteps.every((st) => st.done || st.optional));
  const nextSetupStep = $derived(setupSteps.find((st) => !st.done && !st.optional) || setupSteps.find((st) => !st.done) || null);
  const showGuide = $derived(isOwner && !guideHidden);

  // Download app entries kept from an older version: explained once on Home, until dismissed or removed.
  const OLD_CLIENTS_KEY = 'vibarr_old_clients_notice';
  const oldClients = $derived(isOwner ? retiredClients(downloadClients) : []);
  const oldClientsKey = $derived(oldClients.map((c) => c.id).join(','));
  let oldClientsDismissed = $state((() => {
    try { return typeof localStorage !== 'undefined' ? localStorage.getItem(OLD_CLIENTS_KEY) || '' : ''; } catch { return ''; }
  })());
  function dismissOldClients() {
    oldClientsDismissed = oldClientsKey;
    try { localStorage.setItem(OLD_CLIENTS_KEY, oldClientsKey); } catch {}
  }
  const queueGuardEnabled = $derived(workspaceProfile ? workspaceProfile.module_queue_guard === true : false);

  // ── Customizable Home Layout (visibility + ordering, persisted in localStorage) ──
  const HOME_LAYOUT_KEY = 'vibarr_home_layout_v1';
  const DEFAULT_HOME_ORDER = ['smart_hunt', 'calendar', 'overview', 'health'];
  const SECTION_META = {
    smart_hunt: { label: 'Smart Hunt', desc: 'Recommended & trending posters' },
    calendar: { label: 'Upcoming Calendar', desc: 'Auto-hides when nothing airs in the next 7 days' },
    overview: { label: 'Stack Overview', desc: 'Movies, TV, Indexers & Downloads tiles' },
    health: { label: 'System Health', desc: 'Disk brake & network ledger' },
  };

  function loadHomeLayout() {
    const def = { order: [...DEFAULT_HOME_ORDER], hidden: {} };
    try {
      if (typeof localStorage === 'undefined') return def;
      const raw = localStorage.getItem(HOME_LAYOUT_KEY);
      if (!raw) return def;
      const parsed = JSON.parse(raw);
      const valid = Array.isArray(parsed?.order)
        ? parsed.order.filter((k) => DEFAULT_HOME_ORDER.includes(k))
        : [];
      for (const k of DEFAULT_HOME_ORDER) {
        if (!valid.includes(k)) valid.push(k);
      }
      const hidden = parsed?.hidden && typeof parsed.hidden === 'object' ? parsed.hidden : {};
      return { order: valid, hidden };
    } catch {
      return def;
    }
  }

  let homeLayout = $state(loadHomeLayout());
  let customizingHome = $state(false);

  function persistHomeLayout(next) {
    homeLayout = next;
    try { localStorage.setItem(HOME_LAYOUT_KEY, JSON.stringify(next)); } catch {}
  }

  function toggleHomeSection(id) {
    const hidden = { ...(homeLayout.hidden || {}), [id]: !homeLayout.hidden?.[id] };
    persistHomeLayout({ ...homeLayout, hidden });
  }

  function moveHomeSection(id, dir) {
    const visible = customizableSections;
    const visIdx = visible.indexOf(id);
    const targetId = visible[visIdx + dir];
    if (visIdx < 0 || !targetId) return;
    const order = [...homeLayout.order];
    const idx = order.indexOf(id);
    const nextIdx = order.indexOf(targetId);
    if (idx < 0 || nextIdx < 0) return;
    [order[idx], order[nextIdx]] = [order[nextIdx], order[idx]];
    persistHomeLayout({ ...homeLayout, order });
  }

  function resetHomeLayout() {
    persistHomeLayout({ order: [...DEFAULT_HOME_ORDER], hidden: {} });
  }

  const customizableSections = $derived(
    homeLayout.order.filter((id) => {
      if (id === 'smart_hunt' && (!showSmartHunt || mediaScope === 'none')) return false;
      if (id === 'calendar' && mediaScope === 'none') return false;
      if (id === 'health' && !isOwner) return false;
      return true;
    })
  );

  // Only show the 7-day calendar on Home when there is actually something upcoming (or undated tracked episodes to sync).
  const hasCalendarActivity = $derived(
    (summary?.upcoming?.total || 0) > 0 || (isOwner && (lib.episodes_undated || 0) > 0)
  );

  // Only show Stack Overview cards that are actually configured or active (no empty 0/0 clutter on fresh installs).
  const showMoviesCard = $derived(isOwner && (lib.movies > 0 || hasApp('radarr')));
  const showTVCard = $derived(isOwner && (lib.series > 0 || hasApp('sonarr')));
  const showIndexersCard = $derived(isOwner && stackMode !== 'apps_only' && totalIndexers > 0);
  const showDownloadsCard = $derived(isOwner && (totalClients > 0 || activeDownloads > 0));
  const showMemberRequestsCard = $derived(!isOwner && requestsEnabled);
  const showMemberPlayerCard = $derived(!isOwner && playerEnabled && (totalAvailable > 0 || continueWatching.length > 0));
  const hasOverviewCards = $derived(
    showMoviesCard || showTVCard || showIndexersCard || showDownloadsCard || showMemberRequestsCard || showMemberPlayerCard
  );

  // Build 7-day UTC strip from summary.upcoming.start (or UTC today)
  function parseYMD(s) {
    const [y, m, d] = s.split('-').map(Number);
    return new Date(Date.UTC(y, m - 1, d));
  }
  function addDaysUTC(d, n) {
    return new Date(Date.UTC(d.getUTCFullYear(), d.getUTCMonth(), d.getUTCDate() + n));
  }
  function ymdStr(d) {
    return d.toISOString().slice(0, 10);
  }
  function pad2(n) {
    return String(n).padStart(2, '0');
  }

  const upcomingDays = $derived.by(() => {
    const startStr = summary?.upcoming?.start || ymdStr(new Date());
    const startDate = parseYMD(startStr);
    const byDate = {};
    for (const it of summary?.upcoming?.items || []) {
      if (!byDate[it.date]) byDate[it.date] = [];
      byDate[it.date].push(it);
    }
    const wkFmt = new Intl.DateTimeFormat(uiLocale(), { weekday: 'short', timeZone: 'UTC' });
    const mdFmt = new Intl.DateTimeFormat(uiLocale(), { month: 'short', day: 'numeric', timeZone: 'UTC' });
    return Array.from({ length: 7 }, (_, i) => {
      const dt = addDaysUTC(startDate, i);
      const y = ymdStr(dt);
      return {
        ymd: y,
        isToday: i === 0,
        wk: wkFmt.format(dt),
        md: mdFmt.format(dt),
        items: byDate[y] || [],
      };
    });
  });

  const storageStatus = $derived.by(() => {
    const brake = !!ops?.storage?.brake_on;
    const free = ops?.storage?.free_gb ?? doctor?.free_disk_gb ?? null;
    const floor = ops?.storage?.floor_gb ?? 10;
    if (brake) return { label: 'BRAKE ON', tone: 'rose', free, floor };
    if (free !== null && free < floor * 1.5) return { label: 'Low', tone: 'amber', free, floor };
    if (free === null) return { label: 'Checking', tone: 'slate', free, floor };
    return { label: 'OK', tone: 'emerald', free, floor };
  });

  // The storage line stops saying "Checking" when no reading arrives in time.
  const STORAGE_WAIT_MS = 12000;
  let storageUnknown = $state(false);
  $effect(() => {
    if (storageStatus.free !== null) {
      storageUnknown = false;
      return;
    }
    const timer = setTimeout(() => (storageUnknown = true), STORAGE_WAIT_MS);
    return () => clearTimeout(timer);
  });

  const vpnChip = $derived.by(() => {
    if (!ops?.vpn) return { label: 'Off', tone: 'slate' };
    if (!ops.vpn.kill_switch_enabled) return { label: 'Off', tone: 'slate' };
    if (ops.vpn.healthy) return { label: 'Protected', tone: 'emerald' };
    return { label: 'Tunnel Down', tone: 'rose' };
  });

  const autoImportChip = $derived.by(() => {
    if (!ops?.auto_import) return { label: 'Off', tone: 'slate' };
    if (!ops.auto_import.enabled) return { label: 'Off', tone: 'slate' };
    if (ops.auto_import.worker_paused) return { label: 'Paused', tone: 'amber' };
    return { label: 'On', tone: 'emerald' };
  });

  const missingHuntChip = $derived.by(() => {
    const mh = ops?.missing_hunt;
    if (!mh || !mh.enabled) return { label: 'Off', tone: 'slate' };
    return mh.dry_run ? { label: 'Dry-run', tone: 'indigo' } : { label: 'Live', tone: 'emerald' };
  });

  function itemDotTone(it, today) {
    if (it.status === 'available') return 'emerald';
    if (it.status === 'grabbed') return 'indigo';
    if (it.date > today) return 'violet';
    return 'amber';
  }

  function itemShortLabel(it) {
    if (it.kind === 'episode') {
      return `S${pad2(it.season_number)}E${pad2(it.episode_number)} · ${it.title}`;
    }
    return it.league ? `${it.league} · ${it.participants || it.title}` : it.title;
  }

  function handleSearchInput() {
    clearTimeout(searchTimer);
    if (searchAbort) searchAbort.abort();
    const q = searchQuery.trim();
    if (q.length < 2) {
      searchSeq++;
      searchResults = [];
      searching = false;
      return;
    }
    searching = true;
    const mySeq = ++searchSeq;
    searchTimer = setTimeout(async () => {
      searchAbort = new AbortController();
      try {
        searchError = '';
        const res = await fetch(`/api/v1/discover/search?q=${encodeURIComponent(q)}&lang=${encodeURIComponent(getLang())}`, { signal: searchAbort.signal });
        if (mySeq !== searchSeq) return;
        if (res.ok) {
          searchResults = (await res.json()).items || [];
        } else {
          searchResults = [];
          searchError = `Search unavailable (HTTP ${res.status}).`;
        }
      } catch (err) {
        if (err?.name !== 'AbortError' && mySeq === searchSeq) {
          searchResults = [];
          searchError = 'Network error reaching discovery search.';
        }
      } finally {
        if (mySeq === searchSeq) searching = false;
      }
    }, 320);
  }

  function clearSearch() {
    clearTimeout(searchTimer);
    if (searchAbort) searchAbort.abort();
    searchSeq++;
    searchQuery = '';
    searchResults = [];
    searchError = '';
    searching = false;
  }

  onDestroy(() => {
    clearTimeout(searchTimer);
    if (searchAbort) searchAbort.abort();
    if (recAbort) recAbort.abort();
    if (wlAbort) wlAbort.abort();
  });

  // Live Now Playing telemetry for the server owner (polled every 20s while Home is open).
  let pulse = $state(null);

  $effect(() => {
    if (!isOwner) {
      pulse = null;
      return;
    }
    let alive = true;
    let ctrl = null;
    async function pollPulse() {
      if (typeof document !== 'undefined' && document.hidden) return;
      ctrl?.abort();
      ctrl = new AbortController();
      try {
        const res = await fetch('/api/v1/system/pulse', { signal: ctrl.signal });
        if (alive && res.ok) {
          const data = await res.json();
          if (alive) pulse = data;
        }
      } catch {
        // Keep last pulse snapshot on transient network hiccup.
      }
    }
    pollPulse();
    const interval = setInterval(pollPulse, 20000);
    return () => {
      alive = false;
      ctrl?.abort();
      clearInterval(interval);
    };
  });

  const nowPlayingItems = $derived.by(() => {
    if (!isOwner || !pulse) return [];
    const watchers = Array.isArray(pulse.active_watchers) ? pulse.active_watchers : [];
    const transcodes = Array.isArray(pulse.live_transcodes) ? pulse.live_transcodes : [];
    if (watchers.length === 0 && transcodes.length === 0) return [];

    const unmatchedTx = [...transcodes];
    const cards = [];

    for (const w of watchers) {
      const txIdx = unmatchedTx.findIndex((tx) => tx.user_id > 0 && tx.user_id === w.user_id);
      const tx = txIdx >= 0 ? unmatchedTx.splice(txIdx, 1)[0] : null;
      const epTag = w.season > 0 || w.episode > 0 ? `S${pad2(w.season || 0)}E${pad2(w.episode || 0)}` : '';
      let modeLabel = 'Direct Play';
      let modeTone = 'emerald';
      if (tx?.mode === 'transcode') {
        const hw = tx.worker_backend && tx.worker_backend !== 'software' ? ` · ${tx.worker_backend.toUpperCase()}` : '';
        modeLabel = `Transcode${hw}`;
        modeTone = 'amber';
      } else if (tx?.mode === 'direct_stream') {
        modeLabel = 'Direct Stream';
        modeTone = 'indigo';
      }
      cards.push({
        key: `w:${w.user_id}:${w.updated_at || w.title}`,
        username: w.username || 'Viewer',
        title: w.title || 'Media',
        episodeTag: epTag,
        progressPct: Math.min(100, Math.max(0, Math.round(Number(w.progress_pct) || 0))),
        modeLabel,
        modeTone,
        liveNow: Boolean(w.live_now || tx),
      });
    }

    for (const tx of unmatchedTx) {
      const isDirectStream = tx.mode === 'direct_stream';
      const hw = !isDirectStream && tx.worker_backend && tx.worker_backend !== 'software' ? ` · ${tx.worker_backend.toUpperCase()}` : '';
      const pct = tx.duration_s > 0 ? Math.min(100, Math.max(0, Math.round(((tx.start_s || 0) / tx.duration_s) * 100))) : 0;
      cards.push({
        key: `tx:${tx.id}`,
        username: tx.username || 'Viewer',
        title: tx.title || 'Live Playback',
        episodeTag: '',
        progressPct: pct,
        modeLabel: isDirectStream ? 'Direct Stream' : `Transcode${hw}`,
        modeTone: isDirectStream ? 'indigo' : 'amber',
        liveNow: true,
      });
    }

    return cards;
  });

  // Actionable Server Health Attention banner from Doctor checks (owner-only, dismissible).
  const DOCTOR_ALERT_KEY = 'vibarr_dismissed_doctor_home';
  const DOCTOR_ACTION_ROUTES = {
    open_roots: { route: 'config-folders', label: 'Fix Folders' },
    open_indexers: { route: 'config-indexers', label: 'Open Indexers' },
    open_clients: { route: 'config-clients', label: 'Open Downloaders' },
    open_vpn: { route: 'config-vpn', label: 'Open VPN' },
    open_backups: { route: 'system-backups', label: 'Open Backups' },
    open_queue: { route: 'media-queue', label: 'Open Queue' },
    open_convert: { route: 'convert-queue', label: 'Open Convert' },
    open_cleanup: { route: 'guard-storage', label: 'Storage Cleanup' },
    open_storage: { route: 'guard-storage', label: 'Storage Cleanup' },
    open_general: { route: 'system-general', label: 'Open Settings' },
    open_settings: { route: 'system-general', label: 'Open Settings' },
  };

  const doctorAlerts = $derived.by(() => {
    if (!isOwner || !Array.isArray(doctor?.checks)) return [];
    const rank = { error: 0, warn: 1 };
    return doctor.checks
      .filter((c) => c && (c.status === 'error' || c.status === 'warn'))
      .sort((a, b) => (rank[a.status] ?? 2) - (rank[b.status] ?? 2));
  });
  const doctorAlertsSig = $derived(doctorAlerts.map((c) => `${c.status}:${c.name}`).join('|'));
  const doctorHasErrors = $derived(doctorAlerts.some((c) => c.status === 'error'));
  const topDoctorAction = $derived.by(() => {
    const firstWithRoute = doctorAlerts.find((c) => c.action && DOCTOR_ACTION_ROUTES[c.action]);
    return firstWithRoute ? DOCTOR_ACTION_ROUTES[firstWithRoute.action] : null;
  });
  let dismissedDoctorSig = $state((() => {
    try {
      return typeof sessionStorage !== 'undefined' ? sessionStorage.getItem(DOCTOR_ALERT_KEY) || '' : '';
    } catch {
      return '';
    }
  })());
  function dismissDoctorBanner() {
    dismissedDoctorSig = doctorAlertsSig;
    try { sessionStorage.setItem(DOCTOR_ALERT_KEY, doctorAlertsSig); } catch {}
  }

  function canWatchSearchHit(item) {
    return Boolean(playerEnabled && item?.playable && item?.title_id > 0);
  }

  function watchSearchHit(item) {
    if (!item?.title_id) return;
    router.navigate('media-player', {
      title_id: String(item.title_id),
      media_type: item.media_type === 'tv' ? 'tv' : 'movie',
    });
  }

  function inLibrarySearchHit(item) {
    if (!item) return false;
    if (item.playable || item.title_id > 0 || item.request_status === 'in_library') return true;
    return item.tmdb_id > 0 && requestedKeys[`${item.media_type === 'tv' ? 'tv' : 'movie'}:${item.tmdb_id}`] === 'in_library';
  }

  function isRequested(item) {
    if (!item) return false;
    if (item.playable || item.title_id > 0 || item.request_status === 'pending' || item.request_status === 'approved' || item.request_status === 'in_library') return true;
    if (!(item.tmdb_id > 0)) return false;
    return Boolean(requestedKeys[`${item.media_type === 'tv' ? 'tv' : 'movie'}:${item.tmdb_id}`]);
  }

  async function triggerBulkSync() {
    if (!onSyncUnsynced || syncingBulk) return;
    syncingBulk = true;
    try {
      await onSyncUnsynced();
    } catch {
      // Errors are surfaced by the caller's notice handler; keep busy state clean.
    } finally {
      syncingBulk = false;
    }
  }
</script>

<!-- Top Global Media Search Bar -->
<div class="home-search-bar">
  <div class="hs-input-wrap">
    <Search size={17} class="hs-icon" />
    <input
      id="homeview-input-1"
      name="homeview_input_1"
      class="hs-input"
      type="search"
      aria-label={t('Search Movies & TV Shows…')}
      placeholder={t('Search Movies & TV Shows…')}
      bind:value={searchQuery}
      oninput={handleSearchInput}
    />
    {#if searchQuery}
      <button type="button" class="hs-clear" aria-label={t('Clear search')} onclick={clearSearch}><X size={15} /></button>
    {/if}
  </div>
</div>

<!-- Live Search Poster Results -->
{#if searchQuery.trim().length >= 2}
  <section class="v-card search-panel">
    <div class="sp-head">
      <div>
        <p class="v-kicker">LIVE DISCOVERY SEARCH</p>
        <h3>{searching ? 'Searching TMDB…' : `Results for “${searchQuery.trim()}”`}</h3>
      </div>
      <button type="button" class="v-btn-ghost sm-btn" onclick={clearSearch}>Clear</button>
    </div>
    {#if !searching && searchError}
      <p class="sp-empty" style="color: #fca5a5;">
        {searchError}
        <button type="button" class="v-btn-ghost sm-btn" style="margin-left: 8px;" onclick={handleSearchInput}>Retry</button>
      </p>
    {:else if !searching && searchResults.length === 0}
      <p class="sp-empty">No matching movies or TV series found.</p>
    {:else}
      <div class="sp-grid">
        {#each searchResults as item (`${item.media_type}:${item.tmdb_id}`)}
          <div class="sp-card">
            <button type="button" class="sp-poster-btn" aria-label="Inspect {item.title}" onclick={() => onInspect?.(item)}>
              {#if item.poster_url}
                <img src={item.poster_url} alt={item.title} loading="lazy" decoding="async" />
              {:else}
                <div class="sp-poster-ph" aria-hidden="true"></div>
              {/if}
            </button>
            <div class="sp-info">
              <div class="sp-top">
                <span class="v-pill" class:gold={item.media_type === 'movie'} class:cyan={item.media_type === 'tv'}>{item.media_type}</span>
                {#if item.rating > 0}<span class="sp-rate tnum"><Star size={11} fill="currentColor" /> {fmtNum(item.rating, 1)}</span>{/if}
              </div>
              <strong title={item.title}>{item.title}</strong>
              <span class="sp-yr tnum">{item.year || '—'}</span>
              <div class="sp-acts">
                {#if setupAction}
                  <button type="button" class="sp-btn gold" title={t(setupAction.hint)} onclick={() => onNav?.(setupAction.route)}>
                    <Wrench size={12} /> {t(setupAction.label)}
                  </button>
                {:else if canWatchSearchHit(item)}
                  <button type="button" class="sp-btn watch" onclick={() => watchSearchHit(item)}>
                    <Play size={12} fill="currentColor" /> {t('Watch Now')}
                  </button>
                {:else}
                  {#if isOwner && !inLibrarySearchHit(item)}
                    <button type="button" class="sp-btn gold" onclick={() => onQuickAdd?.(item)}><Plus size={13} /> Library</button>
                  {/if}
                  {#if isRequested(item)}
                    <button type="button" class="sp-btn requested" disabled><Check size={12} /> {inLibrarySearchHit(item) ? t('In Library') : t('Requested')}</button>
                  {:else if requestsEnabled}
                    <button type="button" class="sp-btn ghost" onclick={() => onQuickRequest?.(item)}><Inbox size={12} /> {t('Request')}</button>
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

<!-- Actionable Server Health Attention Banner (Owner Only; suppressed while first-time walkthrough is open) -->
{#if isOwner && !(showGuide && !setupComplete) && doctorAlerts.length > 0 && dismissedDoctorSig !== doctorAlertsSig}
  {@const lead = doctorAlerts[0]}
  <div class="doc-alert-banner" class:is-err={doctorHasErrors} role="status">
    <span class="dab-ic">
      {#if doctorHasErrors}<ShieldAlert size={16} />{:else}<AlertTriangle size={16} />{/if}
    </span>
    <div class="dab-copy">
      <strong>{t('Server Health Attention')}</strong>
      <span>
        <b>{lead.name}:</b> {lead.detail}
        {#if doctorAlerts.length > 1}
          <em>(+{doctorAlerts.length - 1} {t('more')})</em>
        {/if}
      </span>
    </div>
    <div class="dab-acts">
      {#if topDoctorAction}
        <button type="button" class="v-btn oc-btn" onclick={() => onNav?.(topDoctorAction.route)}>
          <Wrench size={12} /> {t(topDoctorAction.label)}
        </button>
      {/if}
      <button type="button" class={topDoctorAction ? 'v-btn-ghost oc-btn' : 'v-btn oc-btn'} onclick={() => onNav?.('system-doctor')}>
        {t('Open Doctor')}
      </button>
      <button type="button" class="v-btn-ghost oc-btn" aria-label={t('Dismiss message')} onclick={dismissDoctorBanner}>×</button>
    </div>
  </div>
{/if}

<!-- Live Now Playing Strip (Owner Only, auto-appears when streams or live transcodes are active) -->
{#if isOwner && nowPlayingItems.length > 0}
  <section class="v-card now-playing-strip" aria-label={t('Now Playing')}>
    <div class="np-head">
      <div class="np-title-wrap">
        <span class="np-live-dot" aria-hidden="true"></span>
        <span class="v-kicker">{t('NOW PLAYING')}</span>
        <span class="st-pill emerald tnum">{nowPlayingItems.length} {t('active')}</span>
      </div>
      <button type="button" class="v-btn-ghost oc-btn np-stats-btn" onclick={() => onNav?.('media-player', { tab: 'stats' })}>
        <BarChart3 size={13} /> {t('View Watch Stats')} <ArrowRight size={12} />
      </button>
    </div>
    <div class="np-grid">
      {#each nowPlayingItems as np (np.key)}
        <div class="np-card">
          <div class="np-card-top">
            <span class="np-user">
              <i class="np-dot" class:live={np.liveNow}></i>
              <strong>{np.username}</strong>
            </span>
            <span class="st-pill {np.modeTone}">{np.modeLabel}</span>
          </div>
          <div class="np-media">
            <strong class="np-media-title" title={np.title}>{np.title}</strong>
            {#if np.episodeTag}
              <span class="np-ep tnum">{np.episodeTag}</span>
            {/if}
          </div>
          <div class="np-prog">
            <div class="np-prog-track"><span style="width: {np.progressPct}%"></span></div>
            <span class="np-pct tnum">{np.progressPct}%</span>
          </div>
        </div>
      {/each}
    </div>
  </section>
{/if}

<!-- Household / Family / Child-Safe Cinematic Spotlight (non-owners only) -->
{#if !isOwner && searchQuery.trim().length < 2}
  <HouseholdSpotlight
    {continueWatching}
    {smartHunt}
    {playerEnabled}
    {requestsEnabled}
    {isRequested}
    {onResumeWatching}
    onOpenWatch={() => onNav?.('media-player')}
    {onQuickRequest}
    {onInspect}
  />
{/if}

<!-- Live Status Telemetry Strip -->
{#if summary}
  <section class="status-strip" aria-label={t('Live platform telemetry')}>
    {#if isOwner}
      <button type="button" class="st-chip" onclick={() => onNav?.('media-collection')}>
        <Layers size={13} class="st-ic indigo" />
        <span class="st-k">Library</span>
        <strong class="tnum">{tf('{ready} ready · {missing} missing', { ready: totalAvailable, missing: totalMissing })}</strong>
      </button>
    {/if}

    {#if playerEnabled && (totalAvailable > 0 || (workspaceProfile?.delivery_mode !== 'download' && (isOwner || canStreamOnDemand)))}
      <button type="button" class="st-chip st-watch" onclick={() => onNav?.('media-player')}>
        <PlayCircle size={14} class="st-ic emerald" />
        <strong>{t('Watch Library')}</strong>
        {#if totalAvailable > 0}<span class="st-pill emerald tnum">{totalAvailable}</span>{/if}
      </button>
    {/if}

    {#if isOwner}
      <button type="button" class="st-chip" onclick={() => onNav?.('media-calendar')}>
        <Calendar size={13} class="st-ic violet" />
        <span class="st-k">Next 7 Days</span>
        <strong class="tnum">{summary.upcoming?.total || 0}</strong>
      </button>
    {/if}

    {#if requestsEnabled && (!isOwner || (requestsForMembers && (summary.requests?.pending_all ?? 0) > 0))}
      <button type="button" class="st-chip" onclick={() => onNav?.('requests-queue')}>
        <Inbox size={13} class="st-ic amber" />
        <span class="st-k">{isOwner ? 'Pending Requests' : 'My Pending'}</span>
        <strong class="tnum">{isOwner ? (summary.requests?.pending_all ?? 0) : (summary.requests?.pending_mine ?? 0)}</strong>
      </button>
    {/if}

    {#if isOwner && ops}
      <!-- Settings that look as expected stay off Home; a chip appears only when it needs a look -->
      {#if torrentsEnabled}
        <button type="button" class="st-chip" onclick={() => onNav?.('config-vpn')}>
          {#if vpnChip.tone === 'rose'}
            <ShieldAlert size={13} class="st-ic rose" />
          {:else}
            <ShieldCheck size={13} class="st-ic {vpnChip.tone}" />
          {/if}
          <span class="st-k">VPN</span>
          <span class="st-pill {vpnChip.tone}">{vpnChip.label}</span>
        </button>
      {/if}

      {#if stackMode !== 'apps_only' && autoImportChip.label !== 'On'}
        <button type="button" class="st-chip" onclick={() => onNav?.('config-folders')}>
          <Sparkles size={13} class="st-ic {autoImportChip.tone}" />
          <span class="st-k">Auto-Import</span>
          <span class="st-pill {autoImportChip.tone}">{autoImportChip.label}</span>
        </button>
      {/if}

      {#if ops.missing_hunt?.enabled}
        <button type="button" class="st-chip" onclick={() => onNav?.('system-scheduling')}>
          <Activity size={13} class="st-ic {missingHuntChip.tone}" />
          <span class="st-k">Missing Hunt</span>
          <span class="st-pill {missingHuntChip.tone}">{missingHuntChip.label}</span>
        </button>
      {/if}
    {/if}

    {#if summary.partial?.length}
      <span class="st-pill slate">Some stats unavailable</span>
    {/if}

    <button
      type="button"
      class="st-chip st-cust"
      class:active={customizingHome}
      aria-expanded={customizingHome}
      aria-label={t('Customize Home')}
      title={t('Customize Home')}
      onclick={() => (customizingHome = !customizingHome)}
    >
      <SlidersHorizontal size={16} class="st-ic indigo" />
    </button>
  </section>
{/if}

{#if customizingHome}
  <section class="v-card cust-panel" aria-label={t('Customize Home layout')}>
    <div class="cust-head">
      <div>
        <p class="v-kicker">{t('HOMEPAGE LAYOUT')}</p>
        <h3>{t('Show, Hide & Rearrange Sections')}</h3>
      </div>
      <div class="cust-acts">
        <button type="button" class="v-btn-ghost sm-btn" onclick={resetHomeLayout}>
          <RotateCcw size={13} /> {t('Reset Layout')}
        </button>
        <button type="button" class="v-btn sm-btn" onclick={() => (customizingHome = false)}>
          {t('Done')}
        </button>
      </div>
    </div>
    <div class="cust-list">
      {#each customizableSections as secId, idx (secId)}
        {@const meta = SECTION_META[secId]}
        {@const isHidden = Boolean(homeLayout.hidden?.[secId])}
        <div class="cust-row" class:is-off={isHidden}>
          <div class="cust-move">
            <button
              type="button"
              class="cust-mv-btn"
              disabled={idx === 0}
              aria-label="Move {meta.label} up"
              onclick={() => moveHomeSection(secId, -1)}
            ><ArrowUp size={13} /></button>
            <button
              type="button"
              class="cust-mv-btn"
              disabled={idx === customizableSections.length - 1}
              aria-label="Move {meta.label} down"
              onclick={() => moveHomeSection(secId, 1)}
            ><ArrowDown size={13} /></button>
          </div>
          <div class="cust-info">
            <strong>{t(meta.label)}</strong>
            <span>{t(meta.desc)}</span>
          </div>
          <label class="v-switch">
            <input
              id="home-sec-toggle-{secId}"
              name="home_sec_toggle_{secId}"
              type="checkbox"
              aria-label="Show {meta.label}"
              checked={!isHidden}
              onchange={() => toggleHomeSection(secId)}
            />
            <span class="v-switch-track"></span>
          </label>
        </div>
      {/each}
    </div>
  </section>
{/if}

{#if oldClients.length > 0 && oldClientsDismissed !== oldClientsKey}
  <div class="old-clients-note" role="status">
    <span>
      <strong>{t('Vibarr now downloads by itself')}</strong> —
      {tf('{list} from an earlier version are no longer used and were switched off during the update.', { list: oldClients.map((c) => c.label).filter((v, i, a) => a.indexOf(v) === i).join(', ') })}
      {t('Unfinished downloads they had will be searched again; your library files were not touched.')}
    </span>
    <button type="button" class="v-btn-ghost oc-btn" onclick={() => onNav?.('config-clients')}>{t('Review downloaders')}</button>
    <button type="button" class="v-btn-ghost oc-btn" aria-label={t('Dismiss message')} onclick={dismissOldClients}>×</button>
  </div>
{/if}

<!-- First-Time Tailored Setup Walkthrough (Owner Only, above the fold until finished or skipped) -->
{#if showGuide && !setupComplete}
  <section class="v-card setup-walkthrough" aria-labelledby="home-setup-guide-title">
    <div class="sw-head">
      <div>
        <p class="v-kicker"><Rocket size={12} class="sg-kick-ic" /> {t('FIRST-TIME SETUP WALKTHROUGH')}</p>
        <div class="sw-title-row">
          <h3 id="home-setup-guide-title">{t('Get Your Stack Running')}</h3>
          <span class="st-pill indigo">{guideModeLabel}</span>
          <span class="v-pill gold tnum">{tf('{done} / {total} steps done', { done: readyCount, total: setupSteps.length })}</span>
        </div>
        <p class="sw-sub">{t('Follow these tailored steps based on your selections to set up indexers, downloaders, and folders — or skip anytime.')}</p>
      </div>
      <div class="sw-acts">
        <button type="button" class="v-btn-ghost sm-btn" onclick={dismissGuide}>
          <EyeOff size={13} /> {t('Skip Walkthrough')}
        </button>
      </div>
    </div>

    <div class="sg-progress" role="progressbar" aria-label={t('Setup progress')} aria-valuemin="0" aria-valuemax={setupSteps.length} aria-valuenow={readyCount}>
      <div class="sg-progress-fill" style="width: {setupSteps.length ? Math.round((readyCount / setupSteps.length) * 100) : 0}%;"></div>
    </div>

    <ol class="check-rows sw-grid">
      {#each setupSteps as st (st.id)}
        <li class="check-row" class:is-done={st.done} class:is-next={nextSetupStep?.id === st.id}>
          <span class="chk-ic" class:done={st.done}>
            {#if st.done}<CheckCircle2 size={18} />{:else}<Circle size={18} />{/if}
          </span>
          <div class="chk-body">
            <strong>{t(st.title)}{#if st.optional && !st.done}<em class="sg-opt">{t('Optional')}</em>{/if}</strong>
            <span>{t(st.desc)}</span>
          </div>
          {#if st.done}
            <button type="button" class="v-btn-ghost sg-btn" aria-label={`${t('Review')}: ${t(st.title)}`} onclick={() => onNav?.(st.route)}>{t('Review')}</button>
          {:else}
            <button type="button" class={nextSetupStep?.id === st.id ? 'v-btn sg-btn' : 'v-btn-ghost sg-btn'} aria-label={`${t('Set Up')}: ${t(st.title)}`} onclick={() => onNav?.(st.route)}>{t('Set Up')} <ArrowRight size={13} /></button>
          {/if}
        </li>
      {/each}
    </ol>
  </section>
{/if}

<!-- Continue Watching Rail -->
{#if playerEnabled}
  <ContinueRail items={continueWatching} onResume={onResumeWatching} onRemove={onRemoveWatching} />
{/if}

<!-- New Episodes for Shows You Watch + My Watchlist + Personalized "Because You Watched..." Rails -->
{#if searchQuery.trim().length < 2 && mediaScope !== 'none'}
  {#if newEpisodes.length > 0 && playerEnabled}
    <section class="home-pers-rail" aria-label={t('New Episodes for Shows You Watch')}>
      <div class="hpr-head">
        <span class="hpr-emblem emerald"><Tv size={16} /></span>
        <h2>{t('New Episodes for Shows You Watch')}</h2>
        <span class="st-pill emerald tnum">{newEpisodes.length}</span>
      </div>
      <div class="hpr-ep-strip">
        {#each newEpisodes as ep (`home-ep:${ep.title_id}:${ep.episode_id || ep.episode_number || 0}`)}
          {@const sNum = ep.season_number ?? ep.season ?? 0}
          {@const eNum = ep.episode_number ?? ep.episode ?? 0}
          {@const badge = ep.episode_code || `S${pad2(sNum)}E${pad2(eNum)}`}
          {@const unwatched = Number(ep.unwatched_count ?? ep.new_count ?? 1) || 1}
          {@const showName = ep.series_title || ep.show_title || ep.title || t('TV Series')}
          {@const epName = ep.episode_title || (ep.series_title ? ep.title : ep.name) || ''}
          <div class="hpr-ep-card">
            <div class="hpr-ep-top">
              <span class="hpr-ep-code tnum">{badge}</span>
              <span class="hpr-ep-unwatched tnum">{tf('{n} unwatched', { n: unwatched })}</span>
            </div>
            <strong class="hpr-ep-show" title={showName}>{showName}</strong>
            {#if epName}
              <span class="hpr-ep-name" title={epName}>{epName}</span>
            {/if}
            <button type="button" class="v-btn sm-btn hpr-watch-btn" onclick={() => watchDroppedEpisode(ep)}>
              <Play size={13} fill="currentColor" /> {t('Watch Now')}
            </button>
          </div>
        {/each}
      </div>
    </section>
  {/if}

  {#if watchlistItems.length > 0 && !isKid}
    <section class="home-pers-rail" aria-label={t('My Watchlist')}>
      <div class="hpr-head">
        <span class="hpr-emblem amber"><Bookmark size={16} fill="currentColor" /></span>
        <h2>{t('My Watchlist')}</h2>
        <span class="v-pill gold tnum">{watchlistItems.length}</span>
      </div>
      <div class="hpr-wl-strip">
        {#each watchlistItems as wl (`home-wl:${wl.media_type}:${wl.tmdb_id}`)}
          {@const readyNow = canWatchSearchHit(wl)}
          {@const poster = resolvePosterUrl(wl)}
          <div class="hpr-wl-card" class:ready={readyNow}>
            <button
              type="button"
              class="hpr-wl-poster"
              aria-label={wl.title}
              onclick={() => onInspect?.({ ...wl, poster_url: poster })}
            >
              {#if poster}
                <img src={poster} alt={wl.title} loading="lazy" decoding="async" />
              {:else}
                <div class="hpr-wl-ph"><span>{wl.title}</span></div>
              {/if}
              {#if readyNow}
                <span class="hpr-wl-badge">{t('Ready to Watch')}</span>
              {/if}
            </button>
            <button
              type="button"
              class="hpr-wl-rm"
              title={t('Remove from Watchlist')}
              aria-label={`${t('Remove from Watchlist')}: ${wl.title}`}
              onclick={() => removeWatchlistItem(wl)}
            >
              <X size={12} />
            </button>
            <div class="hpr-wl-meta">
              <strong title={wl.title}>{wl.title}</strong>
              <span class="tnum">{wl.year || '—'}</span>
              {#if readyNow}
                <button type="button" class="hpr-wl-watch" onclick={() => watchSearchHit(wl)}>
                  <Play size={11} fill="currentColor" /> {t('Watch Now')}
                </button>
              {:else}
                <button type="button" class="hpr-wl-det" onclick={() => onInspect?.({ ...wl, poster_url: poster })}>
                  {t('Details')}
                </button>
              {/if}
            </div>
          </div>
        {/each}
      </div>
    </section>
  {/if}
{/if}

<!-- Customizable & Reorderable Home Sections -->
{#each homeLayout.order as secId (secId)}
  {#if secId === 'smart_hunt' && showSmartHunt && !homeLayout.hidden?.smart_hunt && (isOwner || smartLoading || smartHunt.length > 0)}
    <PosterCarousel
      title="Smart Hunt"
      icon="flame"
      items={smartHunt}
      loading={smartLoading}
      canAdd={isOwner}
      {requestedKeys}
      hideRequested={!isKid}
      subtitle={smartSummary}
      shuffling={smartShuffling}
      onShuffle={isKid ? null : onShuffleSmartHunt}
      onConfigure={isKid ? null : onConfigureSmartHunt}
      {setupAction}
      onSetup={(r) => onNav?.(r)}
      onAdd={onQuickAdd}
      onRequest={onQuickRequest}
      onBlacklist={onQuickBlacklist}
      onInspect={onInspect}
    />
    {#if !isKid && searchQuery.trim().length < 2}
      {#each recRails as rail, ri (`home-rec:${rail.seed_tmdb_id || rail.seed_title || ri}`)}
        <PosterCarousel
          title={rail.seed_title ? tf('Because You Watched {title}', { title: rail.seed_title }) : (rail.title || t('Recommended For You'))}
          icon="trending"
          items={rail.items}
          loading={false}
          canAdd={isOwner}
          {requestedKeys}
          {setupAction}
          onSetup={(r) => onNav?.(r)}
          onAdd={onQuickAdd}
          onRequest={onQuickRequest}
          onBlacklist={onQuickBlacklist}
          onInspect={onInspect}
        />
      {/each}
    {/if}
  {:else if secId === 'calendar' && !homeLayout.hidden?.calendar && hasCalendarActivity}
    <!-- Upcoming 7-Day Release Strip (shown automatically only when upcoming items or undated tracked shows exist) -->
    <section class="v-card upcoming-block">
      <div class="ab-head">
        <div class="ab-title-wrap">
          <Calendar size={17} class="c-ic" />
          <div>
            <p class="v-kicker">RELEASE SCHEDULE · NEXT 7 DAYS (UTC)</p>
            <h3>Upcoming TV Episodes &amp; Sports</h3>
          </div>
        </div>
        <div class="ab-acts">
          {#if isOwner && (lib.series_unsynced > 0 || lib.episodes_undated > 0) && onSyncUnsynced}
            <button type="button" class="v-btn sm-btn" disabled={syncingBulk} onclick={triggerBulkSync}>
              <RefreshCw size={13} /> {syncingBulk ? t('Syncing…') : tf('Sync {n} from TMDB', { n: lib.episodes_undated || lib.series_unsynced })}
            </button>
          {/if}
          {#if isOwner}
            <button type="button" class="v-btn-ghost sm-btn" onclick={() => onNav?.('media-calendar')}>Open Calendar</button>
          {/if}
          <button type="button" class="v-btn-ghost sm-btn" title={t('Hide calendar from Home')} aria-label={t('Hide calendar from Home')} onclick={() => toggleHomeSection('calendar')}><EyeOff size={13} /></button>
        </div>
      </div>

      <div class="up-grid">
        {#each upcomingDays as d (d.ymd)}
          <svelte:element
            this={isOwner ? 'button' : 'div'}
            type={isOwner ? 'button' : undefined}
            role={isOwner ? 'button' : 'group'}
            class="up-day"
            class:today={d.isToday}
            onclick={isOwner ? () => onNav?.('media-calendar') : undefined}
          >
            <div class="up-day-head">
              <span class="up-wk">{d.wk}</span>
              <span class="up-md tnum">{d.md}</span>
            </div>
            {#if d.items.length === 0}
              <span class="up-none">—</span>
            {:else}
              <div class="up-items">
                {#each d.items.slice(0, 3) as it (`${it.kind}-${it.episode_id || it.title_id}`)}
                  <span class="up-pill">
                    <i class="up-dot {itemDotTone(it, summary?.upcoming?.start || d.ymd)}"></i>
                    <span class="up-txt">{itemShortLabel(it)}</span>
                    {#if it.air_date_guarded}
                      <CalendarClock size={10} class="up-guard" />
                    {/if}
                  </span>
                {/each}
                {#if d.items.length > 3}
                  <span class="up-more tnum">{tf('+{n} more', { n: d.items.length - 3 })}</span>
                {/if}
              </div>
            {/if}
          </svelte:element>
        {/each}
      </div>

      {#if (summary?.upcoming?.total || 0) === 0}
        <p class="up-foot">
          Nothing airs in the next 7 days.
          {#if isOwner && lib.episodes_undated > 0}
            {tf(lib.episodes_undated === 1 ? '1 TV episode has no air date yet. Press Sync from TMDB above to fill in the schedule.' : '{n} TV episodes have no air date yet. Press Sync from TMDB above to fill in the schedule.', { n: lib.episodes_undated })}
          {/if}
        </p>
      {/if}
    </section>
  {:else if secId === 'overview' && !homeLayout.hidden?.overview && hasOverviewCards}
    <!-- Stack Overview — Only Configured / Active Double-Ring Stat Cards (Role-Aware) -->
    <section class="activity-block">
      <div class="ab-head">
        <div>
          <h2>{t(isOwner ? 'Library Overview' : 'Your Media Hub')}</h2>
        </div>
        {#if isOwner && queueGuardEnabled}
          <button type="button" class="v-btn-ghost sm-btn" onclick={() => onNav?.('guard-stalled')}>{t('Queue Guard')}</button>
        {/if}
      </div>

      <div class="ring-grid">
        {#if showMoviesCard}
          <button type="button" class="v-card ring-card" onclick={() => onNav?.('media-collection')}>
            <div class="dbl-ring gold"><Film size={21} /></div>
            <h3>{t('Movies')}</h3>
            <p class="card-desc">{t('Tracked & ready')}</p>
            <div class="stat-duo tnum">
              <div><strong>{lib.movies}</strong><span>{t('Titles')}</span></div>
              <div class="sep"></div>
              <div><strong>{lib.movie_slots_available}</strong><span>{t('Ready')}</span></div>
            </div>
          </button>
        {/if}

        {#if showTVCard}
          <button type="button" class="v-card ring-card" onclick={() => onNav?.('media-tv')}>
            <div class="dbl-ring gold"><Tv size={21} /></div>
            <h3>{t('TV & Anime')}</h3>
            <p class="card-desc">{t('Series & episodes')}</p>
            <div class="stat-duo tnum">
              <div><strong>{lib.series}</strong><span>{t('Series')}</span></div>
              <div class="sep"></div>
              <div><strong>{lib.episodes_available}</strong><span>{t('Ready')}</span></div>
            </div>
          </button>
        {/if}

        {#if showIndexersCard}
          <button type="button" class="v-card ring-card" onclick={() => onNav?.('config-indexers')}>
            <div class="dbl-ring cyan"><Compass size={21} /></div>
            <h3>{t('Index Master')}</h3>
            <p class="card-desc">{torrentsEnabled && usenetEnabled ? 'Newznab & Torznab' : torrentsEnabled ? 'Torznab Feeds' : 'Newznab Feeds'}</p>
            <div class="stat-duo tnum">
              <div><strong>{healthyIndexers}</strong><span>{t('Healthy')}</span></div>
              <div class="sep"></div>
              <div><strong>{totalIndexers}</strong><span>{t('Total')}</span></div>
            </div>
          </button>
        {/if}

        {#if showDownloadsCard}
          <button type="button" class="v-card ring-card" onclick={() => onNav?.('media-queue')}>
            <div class="dbl-ring emerald"><Download size={21} /></div>
            <h3>{t('Downloads')}</h3>
            <p class="card-desc">{t('Active & recent')}</p>
            <div class="stat-duo tnum">
              <div><strong>{activeDownloads}</strong><span>{t('Active')}</span></div>
              <div class="sep"></div>
              <div><strong>{totalClients}</strong><span>{t('Clients')}</span></div>
            </div>
          </button>
        {/if}

        {#if showMemberRequestsCard}
          <button type="button" class="v-card ring-card" onclick={() => onNav?.('requests-queue')}>
            <div class="dbl-ring cyan"><Inbox size={21} /></div>
            <h3>{t('My Requests')}</h3>
            <p class="card-desc">{t('Household Request Queue')}</p>
            <div class="stat-duo tnum">
              <div><strong>{summary?.requests?.pending_mine ?? 0}</strong><span>{t('Pending')}</span></div>
              <div class="sep"></div>
              <div><strong>{summary?.upcoming?.total ?? 0}</strong><span>{t('Upcoming')}</span></div>
            </div>
          </button>
        {/if}

        {#if showMemberPlayerCard}
          <button type="button" class="v-card ring-card" onclick={() => onNav?.('media-player')}>
            <div class="dbl-ring emerald"><PlayCircle size={21} /></div>
            <h3>{t('Web Player')}</h3>
            <p class="card-desc">{t('Direct-Play Streaming')}</p>
            <div class="stat-duo tnum">
              <div><strong>{continueWatching.length}</strong><span>{t('In Progress')}</span></div>
              <div class="sep"></div>
              <div><strong>{totalAvailable}</strong><span>{t('Playable')}</span></div>
            </div>
          </button>
        {/if}
      </div>
    </section>
  {:else if secId === 'health' && isOwner && !homeLayout.hidden?.health}
    <!-- System Health (Owner Only; Setup Walkthrough lives at the top until complete or skipped) -->
    <section class="home-bottom solo">
      <div class="v-card">
        <div class="hb-head">
          <div>
            <p class="v-kicker">SYSTEM HEALTH</p>
            <h3>Engine &amp; Hardware</h3>
          </div>
          <button type="button" class="v-btn-ghost sm-btn" onclick={() => onNav?.('system-doctor')}>Open Doctor</button>
        </div>
        <div class="health-list">
          <div class="h-item">
            <HardDrive size={17} class="h-ic {storageStatus.tone === 'rose' ? 'rose' : 'gold'}" />
            <div class="h-body">
              <strong>Storage &amp; Safety Brake</strong>
              <span class="tnum">
                {storageStatus.free !== null
                  ? tf('{free} GB free · floor {floor} GB', { free: fmtNum(storageStatus.free, 1), floor: storageStatus.floor })
                  : storageUnknown ? t('Could not read free space. Open Doctor to check.') : t('Checking storage…')}
              </span>
            </div>
            <span class="st-pill {storageStatus.tone}">{storageUnknown && storageStatus.free === null && storageStatus.tone === 'slate' ? t('Unknown') : storageStatus.label}</span>
          </div>

          {#if mediaConvertEnabled}
            <div class="h-item">
              <Cpu size={17} class="h-ic cyan" />
              <div class="h-body">
                <strong>GPU Video Optimizer</strong>
                <span>{optimizerInfo?.hardware?.recommended_hw ? tf('{hw} hardware acceleration ready', { hw: optimizerInfo.hardware.recommended_hw.toUpperCase() }) : t('Software fallback ready')}</span>
              </div>
              <span class="v-pill cyan">{optimizerInfo?.hardware?.recommended_hw || 'CPU'}</span>
            </div>

            <div class="h-item">
              <Activity size={17} class="h-ic indigo" />
              <div class="h-body">
                <strong>Active Transcodes</strong>
                <span class="tnum">{tf('{n} queued or running encode job(s)', { n: ops?.active_transcodes ?? 0 })}</span>
              </div>
              <span class="st-pill {(ops?.active_transcodes ?? 0) > 0 ? 'indigo' : 'slate'} tnum">{ops?.active_transcodes ?? 0}</span>
            </div>
          {/if}

          <div class="h-item">
            <ShieldCheck size={17} class="h-ic emerald" />
            <div class="h-body">
              <strong>Transparent Network Ledger</strong>
              <span class="tnum">{tf('{n} external host(s) logged · 100% local SQLite', { n: ops?.ledger_hosts ?? ledger.length })}</span>
            </div>
            <span class="st-pill slate">Logged</span>
          </div>
        </div>
      </div>
    </section>
  {/if}
{/each}

<style>
  .home-search-bar { margin-bottom: 16px; }
  .old-clients-note {
    display: flex; align-items: center; gap: 10px; flex-wrap: wrap;
    padding: 10px 14px; border-radius: 10px; margin-bottom: 14px;
    background: rgba(245, 165, 36, 0.10); border: 1px solid rgba(245, 165, 36, 0.32);
    color: #fde68a; font-size: 0.84rem; line-height: 1.45;
  }
  .old-clients-note > span { flex: 1 1 320px; min-width: 0; }
  .oc-btn { height: 28px; padding: 0 11px; font-size: 0.76rem; flex-shrink: 0; }
  .setup-walkthrough {
    margin-bottom: 18px;
    border-color: rgba(99, 102, 241, 0.34);
    background: linear-gradient(135deg, rgba(99, 102, 241, 0.09), rgba(15, 23, 42, 0.84) 55%);
  }
  .sw-head { display: flex; justify-content: space-between; align-items: flex-start; gap: 14px; flex-wrap: wrap; margin-bottom: 12px; }
  .sw-title-row { display: flex; align-items: center; gap: 9px; flex-wrap: wrap; margin-top: 3px; }
  .sw-title-row h3 { margin: 0; font-size: 1.06rem; }
  .sw-sub { margin: 5px 0 0; font-size: 0.8rem; color: var(--muted); }
  .sw-acts { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
  .check-rows.sw-grid { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 9px; }
  @media (max-width: 1100px) { .check-rows.sw-grid { grid-template-columns: 1fr; } }
  .check-row.is-next { border-color: rgba(99, 102, 241, 0.48); background: rgba(99, 102, 241, 0.1); }
  .st-cust { margin-left: auto; width: 34px; padding: 0; justify-content: center; }
  .st-cust.active { border-color: rgba(99, 102, 241, 0.55); background: rgba(99, 102, 241, 0.14); }
  .cust-panel {
    margin-bottom: 18px;
    border-color: rgba(99, 102, 241, 0.32);
    background: rgba(15, 23, 42, 0.85);
  }
  .cust-head { display: flex; justify-content: space-between; align-items: center; gap: 12px; flex-wrap: wrap; margin-bottom: 12px; }
  .cust-head h3 { margin: 2px 0 0; font-size: 0.98rem; }
  .cust-acts { display: flex; gap: 8px; flex-wrap: wrap; }
  .cust-list { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 9px; }
  @media (max-width: 780px) { .cust-list { grid-template-columns: 1fr; } }
  .cust-row {
    display: flex; align-items: center; gap: 11px; padding: 10px 12px; border-radius: 10px;
    background: rgba(15, 23, 42, 0.65); border: 1px solid rgba(148, 163, 184, 0.16);
  }
  .cust-row.is-off { opacity: 0.58; }
  .cust-move { display: flex; flex-direction: column; gap: 3px; }
  .cust-mv-btn {
    width: 24px; height: 22px; border-radius: 6px; border: 1px solid var(--stroke);
    background: rgba(15, 23, 42, 0.8); color: #cbd5e1; display: grid; place-items: center; cursor: pointer;
  }
  .cust-mv-btn:hover:not(:disabled) { border-color: #6366f1; color: #fff; }
  .cust-mv-btn:disabled { opacity: 0.3; cursor: not-allowed; }
  .cust-info { flex: 1; min-width: 0; }
  .cust-info strong { display: block; font-size: 0.84rem; color: var(--text); }
  .cust-info span { display: block; font-size: 0.74rem; color: var(--muted); margin-top: 2px; }
  .hs-input-wrap { position: relative; display: flex; align-items: center; }
  :global(.hs-icon) { position: absolute; left: 15px; color: var(--muted); pointer-events: none; }
  .hs-input {
    width: 100%; height: 46px; padding: 0 42px 0 44px; border-radius: 12px;
    border: 1px solid var(--stroke-strong); background: var(--surface); color: var(--text);
    font-size: 0.92rem; box-shadow: var(--shadow); transition: border-color 0.16s ease, box-shadow 0.16s ease;
  }
  .hs-input::placeholder { color: var(--dim); }
  .hs-input:focus { outline: none; border-color: #6366f1; box-shadow: 0 0 0 3px rgba(99, 102, 241, 0.18), var(--shadow); }
  .hs-clear {
    position: absolute; right: 12px; width: 28px; height: 28px; border-radius: 8px;
    border: none; background: transparent; color: var(--muted); display: grid; place-items: center; cursor: pointer;
  }
  .hs-clear:hover { color: var(--text); }

  .status-strip {
    display: flex; align-items: center; gap: 8px; flex-wrap: wrap;
    margin-bottom: 20px;
  }
  @media (max-width: 720px) {
    .status-strip {
      flex-wrap: nowrap;
      overflow-x: auto;
      scrollbar-width: none;
      -webkit-overflow-scrolling: touch;
      padding-bottom: 2px;
    }
    .status-strip::-webkit-scrollbar { display: none; }
    .st-chip { flex-shrink: 0; }
  }
  .st-chip {
    display: inline-flex; align-items: center; gap: 7px; height: 34px; padding: 0 12px;
    border-radius: 99px; border: 1px solid rgba(99, 102, 241, 0.18);
    background: rgba(15, 23, 42, 0.72); color: var(--text); font-size: 0.78rem;
    cursor: pointer; transition: border-color 0.15s, background 0.15s;
  }
  .st-chip:hover { border-color: rgba(129, 140, 248, 0.48); background: rgba(24, 34, 62, 0.88); }
  .st-chip.st-watch { border-color: rgba(16, 185, 129, 0.4); background: rgba(16, 185, 129, 0.12); }
  .st-chip.st-watch:hover { border-color: #34d399; background: rgba(16, 185, 129, 0.2); }
  .st-k { color: var(--muted); font-weight: 500; }
  .st-chip strong { font-weight: 700; color: #f8fafc; }
  :global(.st-ic.indigo) { color: #818cf8; }
  :global(.st-ic.violet) { color: #a78bfa; }
  :global(.st-ic.amber) { color: #fbbf24; }
  :global(.st-ic.emerald) { color: #34d399; }
  :global(.st-ic.rose) { color: #fb7185; }
  :global(.st-ic.slate) { color: #94a3b8; }

  .st-pill {
    display: inline-flex; align-items: center; padding: 2px 8px; border-radius: 99px;
    font-size: 0.69rem; font-weight: 700; letter-spacing: 0.03em; text-transform: uppercase;
    border: 1px solid transparent;
  }
  .st-pill.emerald { background: rgba(34, 197, 94, 0.16); border-color: rgba(34, 197, 94, 0.35); color: #86efac; }
  .st-pill.indigo  { background: rgba(99, 102, 241, 0.18); border-color: rgba(129, 140, 248, 0.4); color: #c7d2fe; }
  .st-pill.amber   { background: rgba(245, 158, 11, 0.16); border-color: rgba(245, 158, 11, 0.38); color: #fcd34d; }
  .st-pill.rose    { background: rgba(244, 63, 94, 0.18); border-color: rgba(244, 63, 94, 0.45); color: #fda4af; }
  .st-pill.slate   { background: rgba(100, 116, 139, 0.18); border-color: rgba(148, 163, 184, 0.25); color: #cbd5e1; }

  .search-panel { margin-bottom: 24px; }
  .sp-head { display: flex; justify-content: space-between; align-items: center; margin-bottom: 14px; }
  .sp-head h3 { margin: 0; font-size: 1.05rem; }
  .sp-empty { margin: 0; color: var(--muted); font-size: 0.86rem; }
  .sp-grid { display: grid; grid-template-columns: repeat(auto-fill, minmax(230px, 1fr)); gap: 12px; }
  .sp-card {
    display: flex; gap: 12px; padding: 10px; border-radius: 12px;
    background: var(--canvas); border: 1px solid var(--stroke);
  }
  .sp-poster-btn { border: none; padding: 0; background: transparent; cursor: pointer; flex-shrink: 0; }
  .sp-card img { width: 62px; height: 93px; object-fit: cover; border-radius: 8px; display: block; }
  .sp-info { display: flex; flex-direction: column; min-width: 0; flex: 1; }
  .sp-top { display: flex; justify-content: space-between; align-items: center; gap: 6px; margin-bottom: 4px; }
  .sp-rate { display: inline-flex; align-items: center; gap: 3px; font-size: 0.72rem; color: var(--gold-text); font-weight: 700; }
  .sp-info strong { font-size: 0.86rem; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
  .sp-yr { font-size: 0.75rem; color: var(--muted); margin-top: 2px; }
  .sp-acts { display: flex; gap: 6px; margin-top: auto; padding-top: 8px; }
  .sp-btn {
    flex: 1; display: inline-flex; align-items: center; justify-content: center; gap: 4px;
    height: 28px; border-radius: 7px; font-size: 0.72rem; font-weight: 700; cursor: pointer; border: none;
  }
  .sp-btn.gold { background: rgba(99, 102, 241, 0.25); color: #e0e7ff; border: 1px solid rgba(129, 140, 248, 0.4); }
  .sp-btn.ghost { background: rgba(245, 158, 11, 0.14); color: #fcd34d; border: 1px solid rgba(245, 158, 11, 0.32); }
  .sp-btn.requested { background: rgba(16, 185, 129, 0.16); color: #6ee7b7; border: 1px solid rgba(16, 185, 129, 0.38); cursor: default; }
  .sp-btn.watch { background: linear-gradient(135deg, #10b981, #34d399); color: #052e16; }

  .doc-alert-banner {
    display: flex; align-items: center; gap: 11px; flex-wrap: wrap;
    padding: 10px 14px; border-radius: 11px; margin-bottom: 14px;
    background: rgba(245, 158, 11, 0.1); border: 1px solid rgba(245, 158, 11, 0.35);
    color: #fde68a; font-size: 0.83rem; line-height: 1.45;
  }
  .doc-alert-banner.is-err {
    background: rgba(244, 63, 94, 0.11); border-color: rgba(244, 63, 94, 0.42);
    color: #fecdd3;
  }
  .dab-ic { display: grid; place-items: center; flex-shrink: 0; }
  .dab-copy { flex: 1 1 280px; min-width: 0; display: flex; flex-wrap: wrap; gap: 6px; align-items: baseline; }
  .dab-copy strong { color: #fff; font-size: 0.84rem; }
  .dab-copy span { color: inherit; opacity: 0.94; }
  .dab-copy em { font-style: normal; opacity: 0.78; margin-left: 4px; }
  .dab-acts { display: inline-flex; align-items: center; gap: 7px; flex-wrap: wrap; flex-shrink: 0; }

  .now-playing-strip {
    margin-bottom: 16px; padding: 12px 15px;
    border-color: rgba(16, 185, 129, 0.32);
    background: linear-gradient(135deg, rgba(16, 185, 129, 0.08), rgba(15, 23, 42, 0.86) 60%);
  }
  .np-head { display: flex; justify-content: space-between; align-items: center; gap: 10px; flex-wrap: wrap; margin-bottom: 10px; }
  .np-title-wrap { display: inline-flex; align-items: center; gap: 8px; }
  .np-title-wrap .v-kicker { margin: 0; color: #6ee7b7; }
  .np-live-dot {
    width: 8px; height: 8px; border-radius: 999px; background: #10b981;
    box-shadow: 0 0 0 3px rgba(16, 185, 129, 0.24);
  }
  .np-stats-btn { display: inline-flex; align-items: center; gap: 5px; }
  .np-grid { display: grid; grid-template-columns: repeat(auto-fill, minmax(230px, 1fr)); gap: 10px; }
  .np-card {
    display: flex; flex-direction: column; gap: 7px; padding: 10px 12px; border-radius: 10px;
    background: rgba(15, 23, 42, 0.72); border: 1px solid rgba(148, 163, 184, 0.16);
  }
  .np-card-top { display: flex; justify-content: space-between; align-items: center; gap: 8px; }
  .np-user { display: inline-flex; align-items: center; gap: 6px; font-size: 0.79rem; color: #cbd5e1; min-width: 0; }
  .np-user strong { color: #f8fafc; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
  .np-dot { width: 7px; height: 7px; border-radius: 999px; background: #f59e0b; flex-shrink: 0; }
  .np-dot.live { background: #10b981; box-shadow: 0 0 6px rgba(16, 185, 129, 0.7); }
  .np-media { display: flex; align-items: center; gap: 7px; min-width: 0; }
  .np-media-title { font-size: 0.86rem; color: #f8fafc; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; flex: 1; min-width: 0; }
  .np-ep {
    font-size: 0.7rem; font-weight: 700; padding: 2px 6px; border-radius: 5px;
    background: rgba(99, 102, 241, 0.2); border: 1px solid rgba(129, 140, 248, 0.38); color: #c7d2fe; flex-shrink: 0;
  }
  .np-prog { display: flex; align-items: center; gap: 8px; }
  .np-prog-track { flex: 1; height: 5px; border-radius: 999px; background: rgba(51, 65, 85, 0.75); overflow: hidden; }
  .np-prog-track span { display: block; height: 100%; border-radius: 999px; background: linear-gradient(90deg, #10b981, #38bdf8); }
  .np-pct { font-size: 0.73rem; font-weight: 700; color: #94a3b8; }

  .upcoming-block { margin: 22px 0; display: flex; flex-direction: column; gap: 12px; }
  .ab-title-wrap { display: flex; align-items: center; gap: 10px; }
  .ab-title-wrap h3 { margin: 2px 0 0; font-size: 1rem; color: #f8fafc; }
  .ab-acts { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }

  .up-grid { display: grid; grid-template-columns: repeat(7, minmax(0, 1fr)); gap: 8px; }
  @media (max-width: 980px) {
    .up-grid { grid-template-columns: repeat(auto-fill, minmax(125px, 1fr)); }
  }
  @media (max-width: 600px) {
    .up-grid {
      grid-template-columns: none; grid-auto-flow: column; grid-auto-columns: 140px;
      overflow-x: auto; scroll-snap-type: x proximity; padding-bottom: 4px;
    }
    .up-day { scroll-snap-align: start; min-height: 76px; }
  }
  .up-day {
    min-height: 88px; padding: 8px; border-radius: 10px; text-align: left;
    display: flex; flex-direction: column; gap: 6px;
    background: rgba(15, 23, 42, 0.65); border: 1px solid rgba(148, 163, 184, 0.14);
    color: var(--text); transition: border-color 0.15s, background 0.15s;
    overflow: hidden;
  }
  button.up-day { cursor: pointer; }
  button.up-day:hover { border-color: rgba(129, 140, 248, 0.45); background: rgba(20, 30, 54, 0.85); }
  .up-day.today { border-color: #6366f1; box-shadow: inset 0 0 0 1px rgba(99, 102, 241, 0.42); }
  .up-day-head { display: flex; justify-content: space-between; align-items: baseline; gap: 4px; }
  .up-wk { font-size: 0.7rem; font-weight: 700; text-transform: uppercase; letter-spacing: 0.05em; color: var(--muted); }
  .up-day.today .up-wk { color: #a5b4fc; }
  .up-md { font-size: 0.72rem; color: #cbd5e1; font-weight: 600; }
  .up-none { font-size: 0.76rem; color: var(--dim); margin-top: 6px; }
  .up-items { display: flex; flex-direction: column; gap: 3px; width: 100%; }
  .up-pill {
    display: flex; align-items: center; gap: 5px; font-size: 0.68rem; color: #e2e8f0;
    background: rgba(30, 41, 59, 0.75); padding: 2px 5px; border-radius: 5px; overflow: hidden;
  }
  .up-txt { flex: 1; min-width: 0; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
  .up-dot { width: 6px; height: 6px; border-radius: 99px; flex-shrink: 0; }
  .up-dot.emerald { background: #22c55e; }
  .up-dot.indigo  { background: #818cf8; }
  .up-dot.amber   { background: #f59e0b; }
  .up-dot.violet  { background: #8b5cf6; }
  :global(.up-guard) { color: #c4b5fd; flex-shrink: 0; }
  .up-more { font-size: 0.66rem; color: var(--muted); }
  .up-foot { margin: 0; font-size: 0.79rem; color: var(--muted); }

  .activity-block { margin-bottom: 22px; }
  .ab-head { display: flex; justify-content: space-between; align-items: center; gap: 12px; flex-wrap: wrap; margin-bottom: 14px; }
  .ab-head h2 { margin: 2px 0 0; font-size: 1.15rem; }
  .sm-btn { height: 32px; font-size: 0.78rem; padding: 0 12px; }

  .ring-grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(220px, 1fr)); gap: 14px; }

  .ring-card {
    display: flex; flex-direction: column; align-items: center; text-align: center;
    padding: 20px 14px; cursor: pointer; transition: transform 0.16s ease, border-color 0.16s ease;
  }
  .ring-card:hover { transform: translateY(-2px); border-color: rgba(129, 140, 248, 0.45); }
  .dbl-ring {
    width: 52px; height: 52px; border-radius: 99px; display: grid; place-items: center;
    margin-bottom: 12px; border: 2px solid transparent;
  }
  .dbl-ring.gold    { background: rgba(99, 102, 241, 0.16); border-color: rgba(129, 140, 248, 0.45); color: #a5b4fc; box-shadow: 0 0 0 4px rgba(99, 102, 241, 0.08); }
  .dbl-ring.cyan    { background: rgba(56, 189, 248, 0.14); border-color: rgba(56, 189, 248, 0.42); color: #7dd3fc; box-shadow: 0 0 0 4px rgba(56, 189, 248, 0.07); }
  .dbl-ring.emerald { background: rgba(34, 197, 94, 0.14); border-color: rgba(34, 197, 94, 0.42); color: #86efac; box-shadow: 0 0 0 4px rgba(34, 197, 94, 0.07); }
  .ring-card h3 { margin: 0 0 3px; font-size: 0.98rem; color: #f8fafc; }
  .card-desc { margin: 0 0 14px; font-size: 0.76rem; color: var(--muted); }
  .stat-duo {
    width: 100%; display: flex; justify-content: center; align-items: center; gap: 16px;
    padding-top: 10px; border-top: 1px solid var(--stroke);
  }
  .stat-duo strong { display: block; font-size: 1.08rem; color: #f8fafc; }
  .stat-duo span { display: block; font-size: 0.7rem; color: var(--muted); text-transform: uppercase; letter-spacing: 0.05em; }
  .stat-duo .sep { width: 1px; height: 24px; background: var(--stroke); }

  .home-bottom { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 16px; }
  @media (max-width: 960px) { .home-bottom { grid-template-columns: 1fr; } }
  .hb-head { display: flex; justify-content: space-between; align-items: flex-start; gap: 10px; margin-bottom: 14px; }
  .hb-head h3 { margin: 2px 0 0; font-size: 1rem; }

  .home-bottom.solo { grid-template-columns: 1fr; }
  .check-rows { display: flex; flex-direction: column; gap: 8px; list-style: none; margin: 0; padding: 0; }
  :global(.sg-kick-ic) { vertical-align: -2px; margin-right: 3px; }
  .sg-mode { margin: 6px 0 0; font-size: 0.75rem; color: var(--muted); display: flex; align-items: center; gap: 6px; flex-wrap: wrap; }
  .sg-progress { height: 6px; border-radius: 999px; background: var(--canvas); border: 1px solid var(--stroke); overflow: hidden; margin: -4px 0 12px; }
  .sg-progress-fill { height: 100%; background: linear-gradient(90deg, #818cf8, #34d399); border-radius: 999px; transition: width 0.3s ease; }
  .check-row.is-done { opacity: 0.85; }
  .check-row.is-done .chk-body strong { color: var(--muted); }
  .sg-opt { font-style: normal; font-size: 0.66rem; font-weight: 700; text-transform: uppercase; letter-spacing: 0.05em; color: var(--dim); margin-left: 8px; padding: 1px 6px; border: 1px solid var(--stroke); border-radius: 999px; }
  .sg-btn { height: 30px; padding: 0 11px; font-size: 0.76rem; flex-shrink: 0; display: inline-flex; align-items: center; gap: 4px; white-space: nowrap; }
  .sg-foot { display: flex; justify-content: space-between; align-items: center; gap: 10px; flex-wrap: wrap; margin-top: 12px; }
  .sg-hint { font-size: 0.72rem; color: var(--dim); }
  .sg-dismiss { height: 30px; padding: 0 11px; font-size: 0.76rem; display: inline-flex; align-items: center; gap: 5px; }
  .check-row {
    width: 100%; display: flex; align-items: center; gap: 12px; padding: 10px 12px;
    border-radius: 10px; border: 1px solid var(--stroke); background: var(--canvas);
    color: var(--text); text-align: left; transition: border-color 0.15s;
  }
  .check-row:hover { border-color: rgba(129, 140, 248, 0.45); }
  .chk-ic { color: var(--dim); display: grid; place-items: center; flex-shrink: 0; }
  .chk-ic.done { color: #34d399; }
  .chk-body { flex: 1; min-width: 0; }
  .chk-body strong { display: block; font-size: 0.85rem; }
  .chk-body span { display: block; font-size: 0.75rem; color: var(--muted); margin-top: 2px; }

  .health-list { display: grid; grid-template-columns: repeat(auto-fit, minmax(340px, 1fr)); gap: 10px; }
  @media (max-width: 600px) {
    .health-list { grid-template-columns: 1fr; }
    .ring-grid { grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 10px; }
    .ring-card { padding: 14px 10px; }
    .dbl-ring { width: 40px; height: 40px; margin-bottom: 8px; }
    .card-desc { display: none; }
    .ring-card h3 { margin-bottom: 10px; }
    .stat-duo { gap: 10px; }
  }
  .h-item {
    display: flex; align-items: center; gap: 12px; padding: 10px 12px;
    border-radius: 10px; border: 1px solid var(--stroke); background: var(--canvas);
  }
  :global(.h-ic.gold) { color: #fbbf24; flex-shrink: 0; }
  :global(.h-ic.rose) { color: #fb7185; flex-shrink: 0; }
  :global(.h-ic.cyan) { color: #38bdf8; flex-shrink: 0; }
  :global(.h-ic.indigo) { color: #818cf8; flex-shrink: 0; }
  :global(.h-ic.emerald) { color: #34d399; flex-shrink: 0; }
  .h-body { flex: 1; min-width: 0; }
  .h-body strong { display: block; font-size: 0.85rem; }
  .h-body span { display: block; font-size: 0.75rem; color: var(--muted); margin-top: 2px; }

  .home-pers-rail { margin-bottom: 22px; }
  .hpr-head { display: flex; align-items: center; gap: 10px; margin-bottom: 11px; }
  .hpr-head h2 { margin: 0; font-size: 1.2rem; font-weight: 700; color: #f8fafc; }
  .hpr-emblem { width: 30px; height: 30px; border-radius: 9px; display: grid; place-items: center; }
  .hpr-emblem.emerald { background: rgba(16, 185, 129, 0.14); color: #34d399; border: 1px solid rgba(16, 185, 129, 0.32); }
  .hpr-emblem.amber { background: rgba(245, 158, 11, 0.14); color: #fbbf24; border: 1px solid rgba(245, 158, 11, 0.32); }
  .hpr-ep-strip, .hpr-wl-strip {
    display: flex; gap: 14px; overflow-x: auto; padding: 4px 2px 12px;
    scroll-snap-type: x proximity; scrollbar-width: thin;
  }
  .hpr-ep-card {
    flex: 0 0 228px; width: 228px; scroll-snap-align: start;
    display: flex; flex-direction: column; gap: 6px;
    padding: 12px 14px; border-radius: 12px;
    background: linear-gradient(145deg, rgba(16, 185, 129, 0.09), rgba(15, 23, 42, 0.85));
    border: 1px solid rgba(16, 185, 129, 0.3);
  }
  .hpr-ep-top { display: flex; align-items: center; justify-content: space-between; gap: 6px; }
  .hpr-ep-code {
    padding: 2px 7px; border-radius: 6px; font-size: 0.71rem; font-weight: 800;
    background: rgba(99, 102, 241, 0.22); border: 1px solid rgba(129, 140, 248, 0.42); color: #c7d2fe;
  }
  .hpr-ep-unwatched {
    padding: 2px 7px; border-radius: 999px; font-size: 0.69rem; font-weight: 700;
    background: rgba(16, 185, 129, 0.18); color: #6ee7b7;
  }
  .hpr-ep-show { font-size: 0.88rem; color: #f8fafc; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
  .hpr-ep-name { font-size: 0.76rem; color: #94a3b8; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
  .hpr-watch-btn { margin-top: auto; width: 100%; justify-content: center; }

  .hpr-wl-card {
    position: relative; flex: 0 0 144px; width: 144px; scroll-snap-align: start;
    display: flex; flex-direction: column;
    border-radius: 12px; overflow: hidden;
    background: rgba(20, 30, 48, 0.62); border: 1px solid rgba(148, 163, 184, 0.14);
  }
  .hpr-wl-card.ready { border-color: rgba(16, 185, 129, 0.48); box-shadow: 0 0 20px -8px rgba(16, 185, 129, 0.4); }
  .hpr-wl-poster {
    position: relative; width: 144px; height: 210px; padding: 0; border: none;
    background: #1e293b; cursor: pointer; overflow: hidden; display: block;
  }
  .hpr-wl-poster img { width: 100%; height: 100%; object-fit: cover; display: block; }
  .hpr-wl-ph {
    width: 100%; height: 100%; display: grid; place-items: center; padding: 10px;
    font-size: 0.76rem; font-weight: 600; color: var(--muted); text-align: center;
  }
  .hpr-wl-badge {
    position: absolute; left: 7px; bottom: 7px;
    padding: 2px 7px; border-radius: 6px;
    background: rgba(16, 185, 129, 0.94); color: #052e16;
    font-size: 0.62rem; font-weight: 800; text-transform: uppercase;
  }
  .hpr-wl-rm {
    position: absolute; top: 7px; right: 7px; z-index: 3;
    width: 25px; height: 25px; border-radius: 999px;
    border: 1px solid rgba(255, 255, 255, 0.2);
    background: rgba(15, 23, 42, 0.85); color: #fda4af;
    display: grid; place-items: center; cursor: pointer;
  }
  .hpr-wl-rm:hover { background: rgba(225, 29, 72, 0.92); color: #fff; }
  .hpr-wl-meta { padding: 8px 9px 9px; display: flex; flex-direction: column; gap: 3px; flex: 1; }
  .hpr-wl-meta strong { font-size: 0.79rem; color: #f8fafc; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
  .hpr-wl-meta span { font-size: 0.71rem; color: var(--muted); }
  .hpr-wl-watch, .hpr-wl-det {
    margin-top: 4px; height: 27px; border-radius: 7px; border: none;
    display: inline-flex; align-items: center; justify-content: center; gap: 4px;
    font-size: 0.72rem; font-weight: 700; cursor: pointer;
  }
  .hpr-wl-watch { background: linear-gradient(135deg, #10b981, #34d399); color: #052e16; }
  .hpr-wl-det { background: rgba(30, 41, 59, 0.8); border: 1px solid rgba(148, 163, 184, 0.22); color: #cbd5e1; }
</style>
