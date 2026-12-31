<script>
  import { onMount, onDestroy } from 'svelte';
  import {
    Tv, CalendarClock, Search, RefreshCw, Trash2, X,
    Upload, Link, FileText, ListVideo, Plus, Zap, Star, Pencil, Save, KeyRound, Sparkles,
    Users, Power,
  } from '@lucide/svelte';
  import { apiUrl } from '../lib/base.js';
  import { t, uiLocale } from '../lib/i18n.svelte.js';
  import IptvToolbar from './iptv/IptvToolbar.svelte';
  import AppShell from './appshell/AppShell.svelte';
  import { liveTvMenu } from '../lib/appMenus.js';
  import { session } from '../lib/stores/workspace.svelte.js';
  import IptvPlayerOverlay from './iptv/IptvPlayerOverlay.svelte';
  import IptvFailoverExportsDrawer from './IptvFailoverExportsDrawer.svelte';

  let {
    isOwner = false,
    initialTab = '',
    onBack,
    onSettingsPatched,
    onNotice,
  } = $props();

  // ── Channel list state ────────────────────────────────────────────────────
  let channels = $state([]);
  let totalChannels = $state(0);
  let matchedTotal = $state(0);
  let favCount = $state(0);
  let summaryGroups = $state([]);
  let loading = $state(true);
  let loadingMore = $state(false);
  let loadError = $state('');
  let view = $state('channels'); // channels | guide | sources | settings
  let preferRemux = $state((() => {
    try { return localStorage.getItem('vibarr_iptv_prefer_remux') === '1'; } catch { return false; }
  })());
  let confirmDisableIptv = $state(false);
  let disableBusy = $state(false);
  let groupFilter = $state('');
  let favOnly = $state(false);
  let query = $state('');
  let showHidden = $state(false);
  let now = $state(Date.now());
  let channelReqSeq = 0;
  let searchTimer = null;

  // ── Guide state ───────────────────────────────────────────────────────────
  let guide = $state(null);
  let guideLoading = $state(false);
  let guideError = $state('');
  const GUIDE_HOURS = 6;
  const HOUR_PX = 260;

  // ── Player state ──────────────────────────────────────────────────────────
  let current = $state(null);
  let videoEl = $state(null);
  let remux = $state(false);
  let autoFellBack = $state(false);
  let playError = $state('');
  let notice = $state('');
  let noticeTimer = null;
  // A failed or dropped stream is retried a few times before the viewer is asked to.
  const MAX_RECONNECTS = 3;
  let reconnects = $state(0);
  let reconnecting = $state(false);
  let streamTry = $state(0);
  let reconnectTimer = null;
  let playingSince = 0;
  let openEnded = false; // the playing stream has no fixed length, so it is live
  let dropped = false; // a live stream ended by itself and is being started again
  let playerEntry = ''; // id of the open player's own history entry
  let muted = $state(false);
  let volume = $state(1);

  // ── Household access (owner) ──────────────────────────────────────────────
  let membersCanWatch = $state(false);
  let memberStreams = $state(1);
  let householdBusy = $state(false);

  // ── Quick-Setup state (shown inline when Live TV has no channels yet) ─────
  let quickTab = $state('links'); // links | xtream
  let qsName = $state('');
  let qsM3uUrl = $state('');
  let qsEpgUrl = $state('');
  let qsXtreamHost = $state('');
  let qsXtreamUser = $state('');
  let qsXtreamPass = $state('');
  let qsBusy = $state(false);
  let qsStepMsg = $state('');
  let qsErr = $state('');

  // ── Pagination for huge 20,000+ channel playlists ─────────────────────────
  const PAGE_STEP = 120;
  const GUIDE_STEP = 60;
  const GUIDE_MAX = 250;
  let guideLimit = $state(GUIDE_STEP);
  let channelsPagerEl = $state(null);
  let guidePagerEl = $state(null);

  // ── Sources manager state ─────────────────────────────────────────────────
  let playlists = $state([]);
  let epgs = $state([]);
  let sourcesError = $state('');
  let busy = $state({});
  let sourceCount = $derived(playlists.length + epgs.length);

  let plName = $state('');
  let plMode = $state('url'); // url | file | text
  let plUrl = $state('');
  let plText = $state('');
  let plFile = $state(null);
  let plRefresh = $state(24);
  let plSaving = $state(false);

  let epgName = $state('');
  let epgMode = $state('url'); // url | file
  let epgUrl = $state('');
  let epgFile = $state(null);
  let epgRefresh = $state(24);
  let epgSaving = $state(false);

  let brokenLogos = $state({});

  // Inline source edit (one row at a time): { kind, id, name, url, refresh, isUpload }
  let editing = $state(null);
  let editSaving = $state(false);

  const REFRESH_OPTS = [
    { v: 0, label: 'Manual' },
    { v: 6, label: 'Every 6h' },
    { v: 12, label: 'Every 12h' },
    { v: 24, label: 'Every 24h' },
  ];

  // Whole-hour corrections for a guide published in the wrong time zone.
  const GUIDE_SHIFT_HOURS = Array.from({ length: 25 }, (_, i) => i - 12);

  const canHls = (() => {
    if (typeof document === 'undefined') return false;
    try {
      const v = document.createElement('video');
      return !!v.canPlayType('application/vnd.apple.mpegurl');
    } catch {
      return false;
    }
  })();

  let groupCounts = $derived(Object.fromEntries(summaryGroups.map((g) => [g.name, g.count])));

  let groups = $derived(summaryGroups.map((g) => g.name));

  let hasActiveFilters = $derived(Boolean(groupFilter || favOnly || query.trim()));
  let hasMoreChannels = $derived(matchedTotal > channels.length);

  // Favorites first; the sort is stable so the server's playlist order is kept within each tier.
  function favFirst(list) {
    return [...list].sort((a, b) => (b.is_favorite ? 1 : 0) - (a.is_favorite ? 1 : 0));
  }

  function matches(c) {
    if (favOnly && !c.is_favorite) return false;
    if (groupFilter && (c.group_title || '').trim() !== groupFilter) return false;
    const q = query.trim().toLowerCase();
    if (!q) return true;
    return (
      (c.name || '').toLowerCase().includes(q) ||
      (c.number || '').toLowerCase().includes(q) ||
      (c.group_title || '').toLowerCase().includes(q) ||
      (c.on_now?.title || '').toLowerCase().includes(q)
    );
  }

  $effect(() => {
    void query;
    void groupFilter;
    void favOnly;
    guideLimit = GUIDE_STEP;
  });

  $effect(() => {
    const el = channelsPagerEl;
    const more = hasMoreChannels;
    const busyLoad = loadingMore;
    const err = loadError;
    void channels.length;
    if (!el || !more || busyLoad || err || typeof IntersectionObserver === 'undefined') return;
    const obs = new IntersectionObserver((entries) => {
      if (entries.some((e) => e.isIntersecting)) {
        loadChannels(true, { append: true, refreshSummary: false });
      }
    }, { rootMargin: '420px 0px' });
    obs.observe(el);
    return () => obs.disconnect();
  });

  $effect(() => {
    const el = guidePagerEl;
    const more = guideRows.length > visibleGuideRows.length;
    void guideLimit;
    if (!el || !more || typeof IntersectionObserver === 'undefined') return;
    const obs = new IntersectionObserver((entries) => {
      if (entries.some((e) => e.isIntersecting)) {
        guideLimit += GUIDE_STEP;
      }
    }, { rootMargin: '420px 0px' });
    obs.observe(el);
    return () => obs.disconnect();
  });

  function applyFilterChange() {
    loadChannels(false, { refreshSummary: false });
    if (view === 'guide') loadGuide();
  }

  function onSearchInput() {
    clearTimeout(searchTimer);
    searchTimer = setTimeout(() => {
      loadChannels(true, { refreshSummary: false });
      if (view === 'guide') loadGuide();
    }, 250);
  }

  function clearFilters() {
    clearTimeout(searchTimer);
    query = '';
    groupFilter = '';
    favOnly = false;
    applyFilterChange();
  }
  let guideRows = $derived(favFirst((guide?.channels || []).filter(matches)));
  let guideCapped = $derived.by(() => {
    if ((guide?.channels || []).length < GUIDE_MAX) return false;
    if (query.trim() || favOnly) return true;
    const known = groupFilter ? groupCounts[groupFilter] || 0 : totalChannels;
    return known === 0 || known > GUIDE_MAX;
  });
  let visibleGuideRows = $derived(guideRows.slice(0, guideLimit));

  let playerPosition = $derived.by(() => {
    if (!current) return '';
    const idx = channels.findIndex((c) => c.id === current.id);
    return idx >= 0 ? `${idx + 1} / ${matchedTotal || channels.length}` : '';
  });

  let streamURL = $derived(
    current ? apiUrl(`/api/v1/player/iptv/stream/${current.id}?${remux ? 'remux=1&' : ''}try=${streamTry}`) : ''
  );

  // ── Helpers ───────────────────────────────────────────────────────────────
  function ts(s) {
    const n = Date.parse(s || '');
    return Number.isFinite(n) ? n : 0;
  }
  function hhmm(s) {
    const n = ts(s);
    if (!n) return '';
    return new Date(n).toLocaleTimeString(uiLocale(), { hour: 'numeric', minute: '2-digit' });
  }
  function progressOf(p) {
    if (!p) return 0;
    const a = ts(p.start), b = ts(p.end);
    if (!a || !b || b <= a) return 0;
    return Math.min(100, Math.max(0, ((now - a) / (b - a)) * 100));
  }
  function liveNow(c) {
    // Promote up_next to on_now once the current show has ended between refreshes.
    if (c?.on_now && ts(c.on_now.end) > now) return c.on_now;
    if (c?.up_next && ts(c.up_next.start) <= now && ts(c.up_next.end) > now) return c.up_next;
    return null;
  }
  function liveNext(c) {
    const on = liveNow(c);
    if (c?.up_next && on !== c.up_next) return c.up_next;
    return null;
  }
  function initials(name) {
    const parts = String(name || '?').replace(/[^\p{L}\p{N}\s]/gu, ' ').trim().split(/\s+/).filter(Boolean);
    if (parts.length === 0) return '?';
    if (parts.length === 1) return parts[0].slice(0, 2).toUpperCase();
    return (parts[0][0] + parts[1][0]).toUpperCase();
  }
  function fmtDate(s) {
    const n = ts(s);
    return n ? new Date(n).toLocaleString(uiLocale()) : '';
  }
  function flash(msg) {
    notice = msg;
    clearTimeout(noticeTimer);
    noticeTimer = setTimeout(() => (notice = ''), 6000);
  }
  async function errText(res) {
    const d = await res.json().catch(() => ({}));
    return d.detail || `HTTP ${res.status}`;
  }

  // ── Loading ───────────────────────────────────────────────────────────────
  async function loadSummary() {
    try {
      const qs = isOwner && showHidden ? '?all=1' : '';
      const res = await fetch(`/api/v1/player/iptv/groups${qs}`);
      if (!res.ok) return;
      const d = await res.json();
      totalChannels = Number(d?.total) || 0;
      favCount = Number(d?.favorites) || 0;
      summaryGroups = Array.isArray(d?.groups) ? d.groups : [];
    } catch {}
  }

  async function loadChannels(silent = false, { append = false, refreshSummary = !append } = {}) {
    const seq = ++channelReqSeq;
    if (append) {
      loadingMore = true;
    } else if (!silent) {
      loading = true;
    }
    loadError = '';
    try {
      const params = new URLSearchParams();
      // A background refresh keeps as many rows as the viewer has loaded.
      const limit = silent && !append ? Math.max(channels.length, PAGE_STEP) : PAGE_STEP;
      params.set('limit', String(limit));
      params.set('offset', String(append ? channels.length : 0));
      if (isOwner && showHidden) params.set('all', '1');
      if (groupFilter) params.set('group', groupFilter);
      if (favOnly) params.set('favorites', '1');
      if (query.trim()) params.set('q', query.trim());

      const summaryTask = refreshSummary ? loadSummary() : Promise.resolve();
      const res = await fetch(`/api/v1/player/iptv/channels?${params.toString()}`);
      await summaryTask;
      if (seq !== channelReqSeq) return;
      if (!res.ok) {
        const msg = await errText(res);
        if (seq === channelReqSeq) loadError = msg;
        return;
      }
      const list = await res.json();
      const page = Array.isArray(list) ? list : [];
      const hdrTotal = Number.parseInt(res.headers.get('X-Total-Count') || '', 10);
      if (append) {
        const seen = new Set(channels.map((x) => x.id));
        channels = [...channels, ...page.filter((x) => !seen.has(x.id))];
      } else {
        channels = page;
      }
      matchedTotal = Number.isFinite(hdrTotal) && hdrTotal >= 0 ? hdrTotal : channels.length;
      if (!hasActiveFilters && totalChannels < matchedTotal) {
        totalChannels = matchedTotal;
      }
      if (current) {
        const fresh = channels.find((c) => c.id === current.id);
        if (fresh) current = fresh;
      }
    } catch {
      if (seq === channelReqSeq) loadError = t('Network error loading channels.');
    } finally {
      if (seq === channelReqSeq) {
        loading = false;
        loadingMore = false;
      }
    }
  }

  let guideReqSeq = 0;

  async function loadGuide() {
    const seq = ++guideReqSeq;
    guideLoading = true;
    guideError = '';
    try {
      const params = new URLSearchParams({ hours: String(GUIDE_HOURS), limit: String(GUIDE_MAX) });
      if (isOwner && showHidden) params.set('all', '1');
      if (groupFilter) params.set('group', groupFilter);
      if (favOnly) params.set('favorites', '1');
      if (query.trim()) params.set('q', query.trim());
      const res = await fetch(`/api/v1/player/iptv/guide?${params.toString()}`);
      if (seq !== guideReqSeq) return;
      if (!res.ok) {
        const msg = await errText(res);
        if (seq === guideReqSeq) guideError = msg;
        return;
      }
      const data = await res.json();
      if (seq !== guideReqSeq) return;
      guide = data;
    } catch {
      if (seq === guideReqSeq) guideError = t('Network error loading the guide.');
    } finally {
      if (seq === guideReqSeq) guideLoading = false;
    }
  }

  async function quickConnect(e) {
    e.preventDefault();
    qsErr = '';
    let m3uUrl = '';
    let epgUrl = '';
    let baseName = qsName.trim() || 'Live TV';
    if (quickTab === 'links') {
      m3uUrl = qsM3uUrl.trim();
      epgUrl = qsEpgUrl.trim();
      if (!m3uUrl) {
        qsErr = t('Paste your M3U / M3U8 playlist link to continue.');
        return;
      }
    } else {
      let host = qsXtreamHost.trim().replace(/\/+$/, '');
      const u = qsXtreamUser.trim();
      const p = qsXtreamPass.trim();
      if (!host || !u || !p) {
        qsErr = t('Enter your Xtream Server URL, Username, and Password.');
        return;
      }
      if (!/^https?:\/\//i.test(host)) host = 'http://' + host;
      const q = new URLSearchParams({ username: u, password: p });
      m3uUrl = `${host}/get.php?${q.toString()}&type=m3u_plus&output=ts`;
      epgUrl = `${host}/xmltv.php?${q.toString()}`;
      if (!qsName.trim()) {
        try { baseName = new URL(host).hostname; } catch { baseName = 'Live TV'; }
      }
    }

    qsBusy = true;
    qsStepMsg = t('Connecting playlist & syncing channels…');
    try {
      const pRes = await fetch('/api/v1/iptv/playlists', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ name: baseName, url: m3uUrl, auto_refresh_hours: 24 }),
      });
      if (!pRes.ok) {
        qsErr = await errText(pRes);
        return;
      }
      const pd = await pRes.json().catch(() => ({}));
      if (pd.sync_error) {
        // Nothing was loaded, so do not leave an empty source behind for every failed attempt.
        if (pd.playlist?.id) await fetch(`/api/v1/iptv/playlists/${pd.playlist.id}`, { method: 'DELETE' }).catch(() => {});
        const hint = quickTab === 'xtream' ? ` ${t('Check the server address, username and password, and that the subscription is active.')}` : '';
        qsErr = `${t('Could not load your channels:')} ${pd.sync_error}.${hint}`;
        await loadSources();
        return;
      }
      const chCount = pd.sync?.count ?? pd.playlist?.channel_count ?? 0;

      let epgNote = '';
      if (epgUrl) {
        qsStepMsg = `${chCount.toLocaleString(uiLocale())} ${t('channels loaded — syncing TV Guide (EPG)…')}`;
        try {
          const eRes = await fetch('/api/v1/iptv/epg', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ name: `${baseName} Guide`, url: epgUrl, auto_refresh_hours: 24 }),
          });
          if (eRes.ok) {
            const ed = await eRes.json().catch(() => ({}));
            if (ed.sync_error) {
              epgNote = ` (${t('EPG sync issue:')} ${ed.sync_error})`;
            } else {
              const pCount = ed.sync?.count ?? ed.epg?.program_count ?? 0;
              epgNote = ` · ${pCount.toLocaleString(uiLocale())} ${t('guide programs')}`;
            }
          } else {
            epgNote = ` (${t('EPG setup failed:')} ${await errText(eRes)})`;
          }
        } catch {
          epgNote = ` (${t('EPG network error — you can add the TV Guide later in Sources')})`;
        }
      }

      qsM3uUrl = '';
      qsEpgUrl = '';
      qsXtreamPass = '';
      flash(`${t('Live TV ready!')} ${chCount.toLocaleString(uiLocale())} ${t('channels')}${epgNote}`);
      await loadSources();
      await loadChannels();
    } catch {
      qsErr = t('Network error while connecting Live TV. Please try again.');
    } finally {
      qsBusy = false;
      qsStepMsg = '';
    }
  }

  function refreshAll() {
    loadChannels();
    if (view === 'guide') loadGuide();
    if (view === 'sources' && isOwner) loadSources();
    if (view === 'settings' && isOwner) loadHousehold();
  }

  function setView(v) {
    if ((v === 'sources' || v === 'settings') && !isOwner) return;
    view = v;
    if (v === 'guide' && !guide && !guideLoading) loadGuide();
    if (v === 'sources' && isOwner) loadSources();
    if (v === 'settings' && isOwner) loadHousehold();
  }

  function setPreferRemux(on) {
    preferRemux = !!on;
    try {
      if (preferRemux) localStorage.setItem('vibarr_iptv_prefer_remux', '1');
      else localStorage.removeItem('vibarr_iptv_prefer_remux');
    } catch {}
    flash(preferRemux ? t('Compatibility Remux set as default for Live TV.') : t('Direct / HLS set as default when supported.'));
  }

  async function disableIptvModule() {
    if (!confirmDisableIptv) {
      confirmDisableIptv = true;
      setTimeout(() => { confirmDisableIptv = false; }, 5000);
      return;
    }
    confirmDisableIptv = false;
    disableBusy = true;
    try {
      const res = await fetch('/api/v1/settings', {
        method: 'PATCH',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ module_iptv: false }),
      });
      if (!res.ok) {
        flash(await errText(res));
        return;
      }
      const updated = await res.json().catch(() => null);
      if (updated) onSettingsPatched?.(updated);
      onNotice?.(t('Live TV (IPTV) turned off. Re-enable anytime from Workspace Mode & Tools.'));
    } catch {
      flash(t('Network error. Please try again.'));
    } finally {
      disableBusy = false;
    }
  }

  function toggleHidden() {
    loadChannels();
    if (guide || view === 'guide') loadGuide();
  }

  // ── Player ────────────────────────────────────────────────────────────────
  function resetPlayback() {
    clearTimeout(reconnectTimer);
    reconnecting = false;
    reconnects = 0;
    playError = '';
    autoFellBack = false;
    openEnded = false;
    dropped = false;
  }

  function tune(c) {
    if (!c) return;
    const sameChannel = current?.id === c.id;
    resetPlayback();
    // Respect owner/browser Compatibility Remux preference or fall back when HLS isn't native.
    remux = preferRemux || !canHls;
    if (sameChannel) streamTry += 1;
    // The player gets its own history entry so the browser Back button closes it.
    // Entries from before a reload stay in the history, so each opening has its own id.
    if (!current && !playerEntry) {
      const id = `${Date.now()}-${Math.random()}`;
      try {
        history.pushState({ ...(history.state || {}), iptvPlayer: id }, '');
        playerEntry = id;
      } catch {}
    }
    current = c;
    if (view === 'sources' || view === 'settings') view = 'channels';
  }

  function stopPlayback() {
    if (videoEl) {
      try { videoEl.pause(); videoEl.removeAttribute('src'); videoEl.load(); } catch {}
    }
    resetPlayback();
    current = null;
  }

  function closePlayer() {
    if (playerEntry && history.state?.iptvPlayer === playerEntry) {
      history.back(); // onPopState stops playback
      return;
    }
    playerEntry = '';
    stopPlayback();
  }

  function onPopState() {
    if (!playerEntry || history.state?.iptvPlayer === playerEntry) return;
    playerEntry = '';
    stopPlayback();
  }

  function step(dir) {
    if (!channels.length) return;
    const idx = current ? channels.findIndex((c) => c.id === current.id) : -1;
    const next = channels[(idx + dir + channels.length) % channels.length];
    tune(next);
  }

  function setRemux(on) {
    if (remux === on) return;
    resetPlayback();
    remux = on;
  }

  function retryPlayback() {
    resetPlayback();
    streamTry += 1;
  }

  function onVideoPlaying() {
    playingSince = Date.now();
    openEnded = videoEl?.duration === Infinity;
    dropped = false;
  }

  // Why the server would refuse this channel right now, without opening a stream: '' when it would not.
  async function startRefusal(ch) {
    try {
      const res = await fetch(apiUrl(`/api/v1/player/iptv/stream/${ch.id}?check=1`));
      if (res.status === 429) return t('All Live TV screens are in use right now. Try again in a little while.');
      if (res.status === 403 || res.status === 404) return t('This channel is no longer available.');
    } catch {}
    return '';
  }

  let errorPendingKey = '';

  async function onVideoError() {
    if (!current || reconnecting || playError) return;
    const ch = current;
    const mode = remux;
    const attempt = streamTry;
    const key = `${ch.id}:${mode ? 1 : 0}:${attempt}`;
    if (errorPendingKey === key) return;
    errorPendingKey = key;
    let refusal = '';
    try {
      refusal = await startRefusal(ch);
    } finally {
      if (errorPendingKey === key) errorPendingKey = '';
    }
    if (current?.id !== ch.id || remux !== mode || streamTry !== attempt) return; // the viewer moved on meanwhile
    if (refusal) {
      playError = refusal;
      return;
    }
    if (!remux && !dropped) {
      remux = true;
      autoFellBack = true;
      flash(t('Direct playback failed. Switched to Compatibility Remux.'));
      return;
    }
    // A stream that had been playing for a while earns a fresh set of retries.
    if (playingSince && Date.now() - playingSince > 30e3) reconnects = 0;
    playingSince = 0;
    if (reconnects >= MAX_RECONNECTS) {
      playError = t('This channel could not be played. The source may be offline, or FFmpeg is not available on the server.');
      return;
    }
    reconnects += 1;
    reconnecting = true;
    reconnectTimer = setTimeout(() => {
      reconnecting = false;
      streamTry += 1;
    }, 2000 * reconnects);
  }

  // A live stream only ends when the upstream drops, so treat that like an error.
  function onVideoEnded() {
    if (!remux && !openEnded) return;
    dropped = true;
    onVideoError();
  }

  // ── Owner: household access ───────────────────────────────────────────────
  async function loadHousehold() {
    try {
      const res = await fetch('/api/v1/settings');
      if (!res.ok) return;
      const d = await res.json();
      membersCanWatch = d.iptv_for_members === true;
      memberStreams = Number(d.iptv_member_streams) || 1;
    } catch {}
  }

  async function saveHousehold(patch, el = null) {
    householdBusy = true;
    let ok = false;
    try {
      const res = await fetch('/api/v1/settings', {
        method: 'PATCH',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(patch),
      });
      if (res.ok) ok = true;
      else flash(await errText(res));
    } catch {
      flash(t('Network error. Please try again.'));
    } finally {
      await loadHousehold();
      if (!ok && el) {
        if (el.type === 'checkbox') el.checked = membersCanWatch;
        else el.value = String(memberStreams);
      }
      householdBusy = false;
    }
  }

  // ── Owner: channel toggles ────────────────────────────────────────────────
  async function patchChannel(c, field, value, el = null) {
    const key = `ch-${c.id}-${field}`;
    busy = { ...busy, [key]: true };
    const revert = () => {
      if (el && el.type === 'checkbox') el.checked = Boolean(c[field]);
    };
    try {
      const res = await fetch(`/api/v1/iptv/channels/${c.id}`, {
        method: 'PATCH',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ [field]: value }),
      });
      if (!res.ok) {
        revert();
        flash(await errText(res));
        return;
      }
      const updated = await res.json().catch(() => null);
      const nextVal = updated?.[field] ?? value;
      channels = channels.map((x) => (x.id === c.id ? { ...x, [field]: nextVal } : x));
      if (guide) {
        guide = {
          ...guide,
          channels: guide.channels.map((x) => (x.id === c.id ? { ...x, [field]: nextVal } : x)),
        };
      }
      if (field === 'is_favorite') {
        favCount = Math.max(0, favCount + (nextVal ? 1 : -1));
        if (!nextVal && favOnly) {
          channels = channels.filter((x) => x.id !== c.id);
          matchedTotal = Math.max(0, matchedTotal - 1);
          if (favCount === 0) {
            favOnly = false;
            applyFilterChange();
          }
        }
        loadSummary();
      }
      if (field === 'enabled' && !nextVal && !showHidden) {
        channels = channels.filter((x) => x.id !== c.id);
        matchedTotal = Math.max(0, matchedTotal - 1);
        totalChannels = Math.max(0, totalChannels - 1);
        if (current?.id === c.id) closePlayer();
        loadSummary();
      } else if (field === 'enabled') {
        loadSummary();
      }
    } catch {
      revert();
      flash(t('Network error. Please try again.'));
    } finally {
      const { [key]: _, ...rest } = busy;
      busy = rest;
    }
  }

  // ── Owner: sources ────────────────────────────────────────────────────────
  async function loadSources() {
    sourcesError = '';
    try {
      const [pr, er] = await Promise.all([fetch('/api/v1/iptv/playlists'), fetch('/api/v1/iptv/epg')]);
      if (pr.ok) playlists = await pr.json();
      else sourcesError = await errText(pr);
      if (er.ok) epgs = await er.json();
      else sourcesError = sourcesError || (await errText(er));
    } catch {
      sourcesError = t('Network error. Please try again.');
    }
  }

  function openSources() {
    setView('sources');
  }

  function readFile(file, asDataURL) {
    return new Promise((resolve, reject) => {
      const r = new FileReader();
      r.onload = () => resolve(String(r.result || ''));
      r.onerror = () => reject(r.error);
      if (asDataURL) r.readAsDataURL(file);
      else r.readAsText(file);
    });
  }

  async function addPlaylist(e) {
    e.preventDefault();
    if (plSaving) return;
    if (!plName.trim()) return flash(t('Name is required.'));
    const body = { name: plName.trim(), auto_refresh_hours: Number(plRefresh) || 0 };
    plSaving = true;
    try {
      try {
        if (plMode === 'url') {
          if (!plUrl.trim()) return flash(t('Enter a URL first.'));
          body.url = plUrl.trim();
        } else if (plMode === 'file') {
          if (!plFile) return flash(t('Choose a file first.'));
          body.content = await readFile(plFile, false);
          body.content_encoding = 'plain';
          body.filename = plFile.name;
        } else {
          if (!plText.trim()) return flash(t('Paste the M3U text first.'));
          body.content = plText;
          body.content_encoding = 'plain';
          body.filename = 'pasted.m3u';
        }
      } catch {
        return flash(t('Could not read that file.'));
      }
      const res = await fetch('/api/v1/iptv/playlists', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(body),
      });
      if (!res.ok) return flash(await errText(res));
      const d = await res.json().catch(() => ({}));
      if (d.sync_error) flash(`${t('Added, but the first sync failed:')} ${d.sync_error}`);
      else flash(`${t('Playlist added.')} ${d.sync?.count ?? d.playlist?.channel_count ?? 0} ${t('channels')}`);
      plName = ''; plUrl = ''; plText = ''; plFile = null;
      await loadSources();
      await loadChannels(true);
      if (guide) loadGuide();
    } catch {
      flash(t('Network error. Please try again.'));
    } finally {
      plSaving = false;
    }
  }

  async function addEpg(e) {
    e.preventDefault();
    if (epgSaving) return;
    if (!epgName.trim()) return flash(t('Name is required.'));
    const body = { name: epgName.trim(), auto_refresh_hours: Number(epgRefresh) || 0 };
    epgSaving = true;
    try {
      try {
        if (epgMode === 'url') {
          if (!epgUrl.trim()) return flash(t('Enter a URL first.'));
          body.url = epgUrl.trim();
        } else {
          if (!epgFile) return flash(t('Choose a file first.'));
          const gz = /\.gz$/i.test(epgFile.name);
          const raw = await readFile(epgFile, gz);
          body.content = gz ? raw.slice(raw.indexOf(',') + 1) : raw;
          body.content_encoding = gz ? 'base64' : 'plain';
          body.filename = epgFile.name;
        }
      } catch {
        return flash(t('Could not read that file.'));
      }
      const res = await fetch('/api/v1/iptv/epg', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(body),
      });
      if (!res.ok) return flash(await errText(res));
      const d = await res.json().catch(() => ({}));
      if (d.sync_error) flash(`${t('Added, but the first sync failed:')} ${d.sync_error}`);
      else flash(`${t('Guide added.')} ${d.sync?.count ?? d.epg?.program_count ?? 0} ${t('programs')}`);
      epgName = ''; epgUrl = ''; epgFile = null;
      await loadSources();
      await loadChannels(true);
      loadGuide();
    } catch {
      flash(t('Network error. Please try again.'));
    } finally {
      epgSaving = false;
    }
  }

  async function syncSource(kind, src) {
    const key = `${kind}-${src.id}-sync`;
    busy = { ...busy, [key]: true };
    try {
      let res = await fetch(`/api/v1/iptv/${kind}/${src.id}/sync`, { method: 'POST' });
      if (res.status === 409) {
        // The server refuses a refresh that would drop most of the lineup until the owner confirms it.
        const d = await res.clone().json().catch(() => ({}));
        if (d.code === 'lineup_shrink') {
          const msg = `${t('The provider sent far fewer channels than you have saved, so nothing was changed.')} (${d.received} / ${d.saved})\n\n${t('Replace your channel list with the smaller one anyway?')}`;
          if (!confirm(msg)) {
            await loadSources();
            return;
          }
          res = await fetch(`/api/v1/iptv/${kind}/${src.id}/sync?confirm_shrink=1`, { method: 'POST' });
        }
      }
      if (!res.ok) flash(await errText(res));
      else flash(t('Sync complete.'));
      await loadSources();
      await loadChannels(true);
      if (guide) loadGuide();
    } catch {
      flash(t('Network error. Please try again.'));
    } finally {
      const { [key]: _, ...rest } = busy;
      busy = rest;
    }
  }

  async function deleteSource(kind, src) {
    const msg = kind === 'playlists'
      ? t('Delete this playlist and all of its channels?')
      : t('Delete this guide source and its program data?');
    if (!confirm(`${msg}\n\n${src.name}`)) return;
    const key = `${kind}-${src.id}-del`;
    busy = { ...busy, [key]: true };
    try {
      const res = await fetch(`/api/v1/iptv/${kind}/${src.id}`, { method: 'DELETE' });
      if (!res.ok) flash(await errText(res));
      await loadSources();
      await loadChannels(true);
      if (res.ok && kind === 'playlists' && current?.playlist_id === src.id) closePlayer();
      if (guide) loadGuide();
    } catch {
      flash(t('Network error. Please try again.'));
    } finally {
      const { [key]: _, ...rest } = busy;
      busy = rest;
    }
  }

  function startEdit(kind, src) {
    editing = {
      kind,
      id: src.id,
      name: src.name || '',
      url: '',
      refresh: Number(src.auto_refresh_hours) || 0,
      offset: Number(src.time_offset_minutes) || 0,
      isUpload: src.source_type === 'upload' || !src.redacted_url,
    };
  }

  function cancelEdit() {
    editing = null;
  }

  async function saveEdit(e) {
    e.preventDefault();
    if (!editing) return;
    const name = editing.name.trim();
    if (!name) return flash(t('Name is required.'));
    const body = { name, auto_refresh_hours: Number(editing.refresh) || 0 };
    if (editing.kind === 'epg') body.time_offset_minutes = Number(editing.offset) || 0;
    // A blank URL keeps the saved (secret) source untouched on the server.
    if (editing.url.trim()) body.url = editing.url.trim();
    editSaving = true;
    try {
      const res = await fetch(`/api/v1/iptv/${editing.kind}/${editing.id}`, {
        method: 'PATCH',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(body),
      });
      if (!res.ok) return flash(await errText(res));
      flash(body.url ? t('Source updated. Sync to load the new URL.') : t('Source updated.'));
      editing = null;
      await loadSources();
      if (body.time_offset_minutes !== undefined) {
        loadChannels(true);
        if (guide) loadGuide();
      }
    } catch {
      flash(t('Network error. Please try again.'));
    } finally {
      editSaving = false;
    }
  }

  // ── Guide geometry ────────────────────────────────────────────────────────
  let gStart = $derived(ts(guide?.start) || now);
  let gEnd = $derived(ts(guide?.end) || now + GUIDE_HOURS * 3600e3);
  let gSpan = $derived(Math.max(1, gEnd - gStart));
  let gWidth = $derived(Math.round((gSpan / 3600e3) * HOUR_PX));
  let ticks = $derived.by(() => {
    const out = [];
    const step = 30 * 60e3;
    let tk = Math.ceil(gStart / step) * step;
    for (; tk < gEnd; tk += step) out.push(tk);
    return out;
  });
  let nowPct = $derived(Math.min(100, Math.max(0, ((now - gStart) / gSpan) * 100)));

  function blockStyle(p) {
    const a = Math.max(ts(p.start), gStart);
    const b = Math.min(ts(p.end), gEnd);
    const left = ((a - gStart) / gSpan) * 100;
    const width = Math.max(0.4, ((b - a) / gSpan) * 100);
    return `left:${left}%;width:${width}%`;
  }

  // ── Lifecycle ─────────────────────────────────────────────────────────────
  let clock = null;
  let poll = null;
  onMount(() => {
    loadChannels();
    if (initialTab && initialTab !== view) setView(initialTab);
    if (isOwner) {
      loadSources();
      loadHousehold();
    }
    window.addEventListener('popstate', onPopState);
    clock = setInterval(() => (now = Date.now()), 30e3);
    poll = setInterval(() => {
      if (document.hidden) return;
      loadChannels(true);
      if (view === 'guide') loadGuide();
    }, 5 * 60e3);
  });
  onDestroy(() => {
    window.removeEventListener('popstate', onPopState);
    clearInterval(clock);
    clearInterval(poll);
    clearTimeout(noticeTimer);
    clearTimeout(reconnectTimer);
    clearTimeout(searchTimer);
    if (videoEl) {
      try {
        videoEl.pause();
        videoEl.removeAttribute('src');
        videoEl.load();
      } catch {}
    }
  });
</script>

<AppShell
  name={t('Live TV')}
  icon={Tv}
  accent="52, 211, 153"
  menu={liveTvMenu({ isOwner, channelCount: totalChannels, sourceCount })}
  active={view}
  onSelect={setView}
  {onBack}
>
  {#snippet toolbar()}
    <IptvToolbar liveChannelName={current?.name || ''} loading={loading || guideLoading} onRefresh={refreshAll} />
  {/snippet}

  <div class="iptv-body">
  {#if notice}
    <div class="iptv-notice" role="status">
      <span>{notice}</span>
      <button type="button" class="icon-btn" aria-label={t('Close')} onclick={() => (notice = '')}><X size={14} /></button>
    </div>
  {/if}

  {#if current}
    <IptvPlayerOverlay
      channel={current}
      {streamURL}
      onNow={liveNow(current)}
      upNext={liveNext(current)}
      progress={liveNow(current) ? progressOf(liveNow(current)) : 0}
      fmtTime={hhmm}
      position={playerPosition}
      {remux}
      {playError}
      {reconnecting}
      {reconnects}
      maxReconnects={MAX_RECONNECTS}
      {autoFellBack}
      bind:muted
      bind:volume
      bind:videoEl
      onClose={closePlayer}
      onPrev={() => step(-1)}
      onNext={() => step(1)}
      onSetRemux={setRemux}
      onRetry={retryPlayback}
      {onVideoError}
      {onVideoEnded}
      {onVideoPlaying}
    />
  {/if}

  <!-- ── Toolbar (Channels & TV Guide) ───────────────────────────────── -->
  {#if view === 'channels' || view === 'guide'}
  <section class="v-card toolbar">
    <div class="tb-row">
      <div class="search">
        <Search size={14} class="s-ic" />
        <input id="iptv-search" name="iptv-search" type="search" class="v-input" aria-label={t('Search channels…')} placeholder={t('Search channels…')} autocomplete="off" bind:value={query} oninput={onSearchInput} />
      </div>
      {#if isOwner && totalChannels > 0}
        <div class="tb-right">
          <label class="hid-toggle" for="iptv-show-hidden">
            <input id="iptv-show-hidden" name="iptv-show-hidden" type="checkbox" bind:checked={showHidden} onchange={toggleHidden} />
            <span>{t('Show Hidden')}</span>
          </label>
        </div>
      {/if}
    </div>
    {#if groups.length > 0 || favCount > 0}
      <div class="pills" role="group" aria-label={t('Groups')}>
        <button type="button" class="gpill" class:active={groupFilter === '' && !favOnly} aria-pressed={groupFilter === '' && !favOnly} onclick={() => { groupFilter = ''; favOnly = false; applyFilterChange(); }}>{t('All')} <span class="tnum">{totalChannels.toLocaleString(uiLocale())}</span></button>
        {#if favCount > 0}
          <button type="button" class="gpill fav" class:active={favOnly} aria-pressed={favOnly} onclick={() => { favOnly = !favOnly; applyFilterChange(); }}><Star size={12} /> {t('Favorites')} <span class="tnum">{favCount.toLocaleString(uiLocale())}</span></button>
        {/if}
        {#if groups.length > 12}
          <select
            id="iptv-group-select"
            name="iptv_group_select"
            aria-label={t('Filter by Category')}
            class="v-input group-sel"
            bind:value={groupFilter}
            onchange={applyFilterChange}
          >
            <option value="">{t('All Categories')} ({groups.length})</option>
            {#each groups as g (g)}
              <option value={g}>{g} ({groupCounts[g] || 0})</option>
            {/each}
          </select>
        {:else}
          {#each groups as g (g)}
            <button type="button" class="gpill" class:active={groupFilter === g} aria-pressed={groupFilter === g} onclick={() => { groupFilter = groupFilter === g ? '' : g; applyFilterChange(); }} data-no-i18n>{g} <span class="tnum">{groupCounts[g] || 0}</span></button>
          {/each}
        {/if}
      </div>
    {/if}
  </section>
  {/if}

  <!-- ── Sources & EPG tab (owner) ───────────────────────────────────── -->
  {#if isOwner && view === 'sources'}
    <section class="v-card sources-page">
      <div class="src-head">
        <div>
          <p class="v-kicker">{t('Live TV Sources')}</p>
          <h3>{t('Manage Sources (M3U & XMLTV)')}</h3>
        </div>
      </div>
      {#if sourcesError}<div class="iptv-err" role="alert">{sourcesError}</div>{/if}

      <div class="src-grid">
        <!-- Playlists -->
        <div class="src-col">
          <h4><ListVideo size={16} class="c-ic" /> {t('M3U / M3U8 Playlists')}</h4>
          <form class="src-form" onsubmit={addPlaylist}>
            <div class="v-field">
              <label class="v-field-label" for="iptv-pl-name">{t('Name')}</label>
              <input id="iptv-pl-name" name="iptv-pl-name" type="text" class="v-input" autocomplete="off" placeholder={t('e.g. Home IPTV')} bind:value={plName} />
            </div>
            <div class="v-seg mode" role="group" aria-label={t('Source')}>
              <button type="button" class:active={plMode === 'url'} aria-pressed={plMode === 'url'} onclick={() => (plMode = 'url')}><Link size={13} /> {t('URL')}</button>
              <button type="button" class:active={plMode === 'file'} aria-pressed={plMode === 'file'} onclick={() => (plMode = 'file')}><Upload size={13} /> {t('Upload File')}</button>
              <button type="button" class:active={plMode === 'text'} aria-pressed={plMode === 'text'} onclick={() => (plMode = 'text')}><FileText size={13} /> {t('Paste M3U Text')}</button>
            </div>
            {#if plMode === 'url'}
              <div class="v-field">
                <label class="v-field-label" for="iptv-pl-url">{t('Playlist URL')}</label>
                <input id="iptv-pl-url" name="iptv-pl-url" type="text" inputmode="url" autocapitalize="off" spellcheck="false" class="v-input" autocomplete="off" placeholder="https://…/playlist.m3u8" bind:value={plUrl} />
              </div>
            {:else if plMode === 'file'}
              <div class="v-field">
                <label class="v-field-label" for="iptv-pl-file">{t('Playlist File (.m3u / .m3u8)')}</label>
                <input id="iptv-pl-file" name="iptv-pl-file" type="file" class="v-input file" accept=".m3u,.m3u8,audio/x-mpegurl,application/vnd.apple.mpegurl" onchange={(e) => (plFile = e.currentTarget.files?.[0] || null)} />
              </div>
            {:else}
              <div class="v-field">
                <label class="v-field-label" for="iptv-pl-text">{t('M3U Text')}</label>
                <textarea id="iptv-pl-text" name="iptv-pl-text" class="v-textarea" rows="6" spellcheck="false" placeholder="#EXTM3U" bind:value={plText}></textarea>
              </div>
            {/if}
            <div class="form-row">
              <div class="v-field">
                <label class="v-field-label" for="iptv-pl-refresh">{t('Auto-Refresh')}</label>
                <select id="iptv-pl-refresh" name="iptv-pl-refresh" class="v-input" bind:value={plRefresh}>
                  {#each REFRESH_OPTS as o (o.v)}<option value={o.v}>{t(o.label)}</option>{/each}
                </select>
              </div>
              <button type="submit" class="v-btn" disabled={plSaving}><Plus size={14} /> {plSaving ? t('Adding…') : t('Add Playlist')}</button>
            </div>
          </form>

          <div class="src-list">
            {#each playlists as p (p.id)}
              {@render sourceRow('playlists', p, p.channel_count, t('channels'))}
            {:else}
              <p class="muted sm">{t('No playlists yet.')}</p>
            {/each}
          </div>
        </div>

        <!-- EPG -->
        <div class="src-col">
          <h4><CalendarClock size={16} class="c-ic" /> {t('XMLTV EPG Guides')}</h4>
          <form class="src-form" onsubmit={addEpg}>
            <div class="v-field">
              <label class="v-field-label" for="iptv-epg-name">{t('Name')}</label>
              <input id="iptv-epg-name" name="iptv-epg-name" type="text" class="v-input" autocomplete="off" placeholder={t('e.g. Local Guide')} bind:value={epgName} />
            </div>
            <div class="v-seg mode" role="group" aria-label={t('Source')}>
              <button type="button" class:active={epgMode === 'url'} aria-pressed={epgMode === 'url'} onclick={() => (epgMode = 'url')}><Link size={13} /> {t('URL')}</button>
              <button type="button" class:active={epgMode === 'file'} aria-pressed={epgMode === 'file'} onclick={() => (epgMode = 'file')}><Upload size={13} /> {t('Upload File')}</button>
            </div>
            {#if epgMode === 'url'}
              <div class="v-field">
                <label class="v-field-label" for="iptv-epg-url">{t('Guide URL')}</label>
                <input id="iptv-epg-url" name="iptv-epg-url" type="text" inputmode="url" autocapitalize="off" spellcheck="false" class="v-input" autocomplete="off" placeholder="https://…/guide.xml.gz" bind:value={epgUrl} />
              </div>
            {:else}
              <div class="v-field">
                <label class="v-field-label" for="iptv-epg-file">{t('Guide File (.xml / .xml.gz)')}</label>
                <input id="iptv-epg-file" name="iptv-epg-file" type="file" class="v-input file" accept=".xml,.gz,.xml.gz,application/xml,text/xml,application/gzip" onchange={(e) => (epgFile = e.currentTarget.files?.[0] || null)} />
              </div>
            {/if}
            <div class="form-row">
              <div class="v-field">
                <label class="v-field-label" for="iptv-epg-refresh">{t('Auto-Refresh')}</label>
                <select id="iptv-epg-refresh" name="iptv-epg-refresh" class="v-input" bind:value={epgRefresh}>
                  {#each REFRESH_OPTS as o (o.v)}<option value={o.v}>{t(o.label)}</option>{/each}
                </select>
              </div>
              <button type="submit" class="v-btn" disabled={epgSaving}><Plus size={14} /> {epgSaving ? t('Adding…') : t('Add XMLTV Guide')}</button>
            </div>
          </form>

          <div class="src-list">
            {#each epgs as g (g.id)}
              {@render sourceRow('epg', g, g.program_count, t('programs'))}
            {:else}
              <p class="muted sm">{t('No guide sources yet.')}</p>
            {/each}
          </div>
        </div>
      </div>
      <IptvFailoverExportsDrawer onNotice={flash} />
    </section>
  {:else if isOwner && view === 'settings'}
    <div class="iptv-settings-page">
      <div class="iptv-set-head">
        <div>
          <p class="v-kicker">{t('LIVE TV CONFIGURATION')}</p>
          <h2>{t('Live TV Settings')}</h2>
          <p class="muted">{t('Household sharing, concurrent provider stream limits, playback defaults, and module visibility.')}</p>
        </div>
      </div>

      <div class="iptv-set-grid">
        <section class="v-card iptv-set-card">
          <div class="iptv-sec-bar">
            <span class="iptv-sec-ic emerald"><Users size={15} /></span>
            <span class="iptv-sec-cap">{t('HOUSEHOLD SHARING & LIMITS')}</span>
          </div>
          <div class="household inline-hh">
            <label class="hh-switch" for="iptv-members-watch">
              <input id="iptv-members-watch" name="iptv-members-watch" type="checkbox" checked={membersCanWatch} disabled={householdBusy} onchange={(e) => saveHousehold({ iptv_for_members: e.currentTarget.checked }, e.currentTarget)} />
              <span>
                <strong>{t('Let household members watch Live TV')}</strong>
                <small>{t('They can browse and play channels but can never see or change your provider details.')}</small>
              </span>
            </label>
            {#if membersCanWatch}
              <div class="hh-limit">
                <label class="v-field-label" for="iptv-member-streams">{t('Household screens at the same time')}</label>
                <select id="iptv-member-streams" name="iptv-member-streams" class="v-input" value={memberStreams} disabled={householdBusy} onchange={(e) => saveHousehold({ iptv_member_streams: Number(e.currentTarget.value) }, e.currentTarget)}>
                  {#each [1, 2, 3, 4, 5, 6, 8, 10] as n}
                    <option value={n}>{n}</option>
                  {/each}
                </select>
                <small>{t("Each screen uses one of your provider's connections.")}</small>
              </div>
            {/if}
          </div>
        </section>

        <section class="v-card iptv-set-card">
          <div class="iptv-sec-bar">
            <span class="iptv-sec-ic cyan"><Zap size={15} /></span>
            <span class="iptv-sec-cap">{t('PLAYBACK & VISIBILITY')}</span>
          </div>
          <div class="iptv-set-toggle">
            <div>
              <strong>{t('Default to Compatibility Remux')}</strong>
              <p class="muted sm">{t('Use server-side FFmpeg remuxing by default instead of direct browser HLS playback. Saved in this browser.')}</p>
            </div>
            <label class="v-switch">
              <input id="iptv-set-remux" name="iptv_set_remux" type="checkbox" aria-label={t('Default to Compatibility Remux')} checked={preferRemux} onchange={(e) => setPreferRemux(e.currentTarget.checked)} />
              <span class="v-switch-track"></span>
            </label>
          </div>
          <div class="iptv-set-divider"></div>
          <div class="iptv-set-toggle">
            <div>
              <strong>{t('Show Hidden Channels')}</strong>
              <p class="muted sm">{t('Include disabled channels in the channel list and TV Guide so you can re-enable them.')}</p>
            </div>
            <label class="v-switch">
              <input id="iptv-set-hidden" name="iptv_set_hidden" type="checkbox" aria-label={t('Show Hidden Channels')} bind:checked={showHidden} onchange={toggleHidden} />
              <span class="v-switch-track"></span>
            </label>
          </div>
        </section>

        <section class="v-card iptv-set-card">
          <div class="iptv-sec-bar">
            <span class="iptv-sec-ic indigo"><ListVideo size={15} /></span>
            <span class="iptv-sec-cap">{t('SOURCES & FAILOVER')}</span>
          </div>
          <p class="muted">{t('Add M3U playlists, Xtream Codes logins, XMLTV program guides, failover streams, and M3U/XMLTV exports.')}</p>
          <div class="iptv-set-acts">
            <button type="button" class="v-btn sm-p" onclick={() => setView('sources')}>
              <ListVideo size={14} /> {t('Sources & EPG')} ({sourceCount})
            </button>
          </div>
        </section>

        <section class="v-card iptv-set-card iptv-danger-card">
          <div class="iptv-sec-bar">
            <span class="iptv-sec-ic rose"><Power size={15} /></span>
            <span class="iptv-sec-cap">{t('MODULE VISIBILITY')}</span>
          </div>
          <p class="muted">{t('Turn off Live TV to remove it from the sidebar. Your playlists, favorites, and guide sources remain safely stored.')}</p>
          <div class="iptv-set-acts">
            <button type="button" class={confirmDisableIptv ? 'v-btn-danger sm-p' : 'v-btn-ghost sm-p'} disabled={disableBusy} onclick={disableIptvModule}>
              <Power size={14} /> {confirmDisableIptv ? t('Click Again to Turn Off Live TV') : t('Turn Off Live TV Module')}
            </button>
          </div>
        </section>
      </div>
    </div>
  {/if}

  {#snippet sourceRow(kind, s, count, unit)}
    {@const isEditing = editing?.kind === kind && editing?.id === s.id}
    <div class="src-row" class:editing={isEditing}>
      <div class="src-meta">
        <strong data-no-i18n>{s.name}</strong>
        <span class="src-url">{s.source_type === 'upload' || !s.redacted_url ? t('Uploaded file') : s.redacted_url}</span>
        <span class="src-stats tnum">
          {count ?? 0} {unit} ·
          {s.last_synced_at ? `${t('Last synced')} ${fmtDate(s.last_synced_at)}` : t('Never synced')}
          {#if s.auto_refresh_hours > 0} · {t('Every')} {s.auto_refresh_hours}h{/if}
        </span>
        {#if s.last_error}<span class="v-pill coral err-pill" title={s.last_error}>{t('Error')}: {s.last_error}</span>{/if}
      </div>
      <div class="src-actions">
        <button type="button" class="v-btn-ghost sm-p" aria-expanded={isEditing} onclick={() => (isEditing ? cancelEdit() : startEdit(kind, s))}>
          <Pencil size={13} /> {t('Edit')}
        </button>
        <button type="button" class="v-btn-ghost sm-p" disabled={busy[`${kind}-${s.id}-sync`]} onclick={() => syncSource(kind, s)}>
          <RefreshCw size={13} class={busy[`${kind}-${s.id}-sync`] ? 'spin' : ''} /> {busy[`${kind}-${s.id}-sync`] ? t('Syncing…') : t('Sync Now')}
        </button>
        <button type="button" class="v-btn-danger sm-p" disabled={busy[`${kind}-${s.id}-del`]} onclick={() => deleteSource(kind, s)}><Trash2 size={13} /> {t('Delete')}</button>
      </div>
      {#if isEditing && editing}
        {@const fid = `iptv-edit-${kind}-${s.id}`}
        <form class="src-edit" onsubmit={saveEdit}>
          <div class="v-field">
            <label class="v-field-label" for={fid + '-name'}>{t('Name')}</label>
            <input id={fid + '-name'} name={fid + '-name'} type="text" class="v-input" autocomplete="off" maxlength="200" bind:value={editing.name} />
          </div>
          <div class="v-field">
            <label class="v-field-label" for={fid + '-url'}>{t('New URL (optional)')}</label>
            <input id={fid + '-url'} name={fid + '-url'} type="text" inputmode="url" autocapitalize="off" spellcheck="false" class="v-input" autocomplete="off" placeholder={editing.isUpload ? t('Leave blank to keep the uploaded file') : t('Leave blank to keep the current URL')} bind:value={editing.url} />
          </div>
          <div class="form-row">
            <div class="v-field">
              <label class="v-field-label" for={fid + '-refresh'}>{t('Auto-Refresh')}</label>
              <select id={fid + '-refresh'} name={fid + '-refresh'} class="v-input" bind:value={editing.refresh}>
                {#each REFRESH_OPTS as o (o.v)}<option value={o.v}>{t(o.label)}</option>{/each}
                {#if !REFRESH_OPTS.some((o) => o.v === editing.refresh)}
                  <option value={editing.refresh}>{t('Every')} {editing.refresh}h</option>
                {/if}
              </select>
            </div>
            {#if kind === 'epg'}
              <div class="v-field">
                <label class="v-field-label" for={fid + '-offset'}>{t('Guide time shift')}</label>
                <select id={fid + '-offset'} name={fid + '-offset'} class="v-input" title={t('Use this when every program shows too early or too late.')} bind:value={editing.offset}>
                  {#each GUIDE_SHIFT_HOURS as h (h)}<option value={h * 60}>{h > 0 ? '+' : ''}{h} h</option>{/each}
                  {#if editing.offset % 60 !== 0 || Math.abs(editing.offset) > 720}
                    <option value={editing.offset}>{editing.offset > 0 ? '+' : ''}{editing.offset} min</option>
                  {/if}
                </select>
              </div>
            {/if}
            <div class="edit-acts">
              <button type="button" class="v-btn-ghost sm-p" onclick={cancelEdit}>{t('Cancel')}</button>
              <button type="submit" class="v-btn sm-p" disabled={editSaving}><Save size={13} /> {editSaving ? t('Saving…') : t('Save')}</button>
            </div>
          </div>
        </form>
      {/if}
    </div>
  {/snippet}

  <!-- ── Content ─────────────────────────────────────────────────────── -->
  {#if view === 'channels' || view === 'guide'}
  {#if loading}
    <section class="v-card"><p class="muted">{t('Loading channels…')}</p></section>
  {:else if loadError}
    <section class="v-card">
      <div class="iptv-err spread">
        <span>{loadError}</span>
        <button type="button" class="v-btn-ghost sm-p" onclick={() => loadChannels()}>{t('Retry')}</button>
      </div>
    </section>
  {:else if totalChannels === 0 && channels.length === 0 && !hasActiveFilters}
    {#if isOwner}
      <section class="v-card quick-setup">
        <div class="qs-head">
          <div class="qs-ic"><Tv size={24} /></div>
          <div>
            <p class="v-kicker">{t('QUICK SETUP · LIVE TV (IPTV)')}</p>
            <h3>{t('Connect Your Live TV in One Step')}</h3>
            <p class="muted">{t('Paste your M3U playlist and optional XMLTV TV Guide links — or sign in with Xtream Codes. Credentials are stored write-only and masked in logs.')}</p>
          </div>
        </div>

        <div class="v-seg qs-tabs" role="tablist" aria-label={t('IPTV setup method')}>
          <button type="button" role="tab" aria-selected={quickTab === 'links'} class:active={quickTab === 'links'} onclick={() => { quickTab = 'links'; qsErr = ''; }}>
            <Link size={14} /> {t('Playlist & EPG Links')}
          </button>
          <button type="button" role="tab" aria-selected={quickTab === 'xtream'} class:active={quickTab === 'xtream'} onclick={() => { quickTab = 'xtream'; qsErr = ''; }}>
            <KeyRound size={14} /> {t('Xtream Codes Login')}
          </button>
        </div>

        <form class="qs-form" onsubmit={quickConnect}>
          <div class="v-field">
            <label class="v-field-label" for="iptv-qs-name">{t('Provider Label (Optional)')}</label>
            <input id="iptv-qs-name" name="iptv_qs_name" type="text" class="v-input" autocomplete="off" placeholder={t('e.g. Home IPTV')} bind:value={qsName} />
          </div>

          {#if quickTab === 'links'}
            <div class="v-field">
              <label class="v-field-label" for="iptv-qs-m3u">{t('1. Channel Playlist URL (M3U / M3U8)')}</label>
              <input id="iptv-qs-m3u" name="iptv_qs_m3u" type="text" inputmode="url" autocapitalize="off" spellcheck="false" autocomplete="off" class="v-input" placeholder="https://provider.example/iptv/…/playlist" bind:value={qsM3uUrl} required />
            </div>
            <div class="v-field">
              <label class="v-field-label" for="iptv-qs-epg">{t('2. TV Guide URL (XMLTV EPG — Optional)')}</label>
              <input id="iptv-qs-epg" name="iptv_qs_epg" type="text" inputmode="url" autocapitalize="off" spellcheck="false" autocomplete="off" class="v-input" placeholder="https://epg.example/guide.xml.gz" bind:value={qsEpgUrl} />
              <span class="qs-tip">{t('Works with standard .m3u / .m3u8 / .xml.gz links as well as extensionless provider URLs (e.g. /Default).')}</span>
            </div>
          {:else}
            <div class="v-field">
              <label class="v-field-label" for="iptv-qs-xhost">{t('Server URL')}</label>
              <input id="iptv-qs-xhost" name="iptv_qs_xhost" type="text" inputmode="url" autocapitalize="off" spellcheck="false" autocomplete="off" class="v-input" placeholder="http://provider.example:8080" bind:value={qsXtreamHost} required />
            </div>
            <div class="qs-two">
              <div class="v-field">
                <label class="v-field-label" for="iptv-qs-xuser">{t('Username')}</label>
                <input id="iptv-qs-xuser" name="iptv_qs_xuser" type="text" autocapitalize="off" spellcheck="false" autocomplete="off" class="v-input" bind:value={qsXtreamUser} required />
              </div>
              <div class="v-field">
                <label class="v-field-label" for="iptv-qs-xpass">{t('Password')}</label>
                <input id="iptv-qs-xpass" name="iptv_qs_xpass" type="password" autocomplete="off" class="v-input" bind:value={qsXtreamPass} required />
              </div>
            </div>
            <span class="qs-tip">{t('Vibarr automatically builds both the M3U Plus playlist and XMLTV guide URLs from your Xtream Codes login.')}</span>
          {/if}

          {#if qsErr}<div class="iptv-err" role="alert">{qsErr}</div>{/if}
          {#if qsStepMsg}<p class="qs-progress"><RefreshCw size={14} class="spin" /> {qsStepMsg}</p>{/if}

          <div class="qs-foot">
            <button type="submit" class="v-btn" disabled={qsBusy}>
              <Sparkles size={15} /> {qsBusy ? t('Connecting…') : t('Connect Live TV')}
            </button>
            <button type="button" class="v-btn-ghost sm-p" onclick={openSources}>
              <Upload size={14} /> {t('Or upload an .m3u / .xml file')}
            </button>
          </div>
        </form>
      </section>
    {:else}
      <section class="v-card empty">
        <Tv size={38} />
        {#if session.user?.role === 'kid'}
          <h4>{t('No channels picked yet')}</h4>
          <p>{t('A grown-up picks the channels for this profile. Ask them to add some.')}</p>
        {:else}
          <h4>{t("Live TV isn't set up yet")}</h4>
          <p>{t('Ask the server owner to add a channel playlist to enable Live TV.')}</p>
        {/if}
      </section>
    {/if}
  {:else if view === 'channels'}
    {#if channels.length === 0}
      <section class="v-card empty">
        <Search size={34} />
        <h4>{t('Nothing matches these filters')}</h4>
        <p>{t('Try a different search or group, or clear the filters to see every channel.')}</p>
        <button type="button" class="v-btn-ghost" onclick={clearFilters}><X size={15} /> {t('Clear Filters')}</button>
      </section>
    {:else}
      <div class="ch-grid">
        {#each channels as c (c.id)}
          {@const on = liveNow(c)}
          {@const nx = liveNext(c)}
          <article class="ch-card" class:playing={current?.id === c.id} class:off={c.enabled === false}>
            <button type="button" class="ch-tune" onclick={() => tune(c)}>
              <div class="ch-top">
                <div class="logo">
                  {#if c.logo_url && !brokenLogos[c.id]}
                    <img src={apiUrl(c.logo_url)} alt="" loading="lazy" referrerpolicy="no-referrer" onerror={() => (brokenLogos = { ...brokenLogos, [c.id]: true })} />
                  {:else}
                    <span data-no-i18n>{initials(c.name)}</span>
                  {/if}
                </div>
                <div class="ch-name">
                  <strong data-no-i18n>{#if c.is_favorite && !isOwner}<Star size={12} class="fav-ic" aria-label={t('Favorite')} />{/if}{#if c.number}<span class="num tnum">{c.number}</span>{/if}{c.name}</strong>
                  {#if c.group_title}<span class="gtag" data-no-i18n>{c.group_title}</span>{/if}
                </div>
                {#if current?.id === c.id}<span class="v-pill emerald live-pill">{t('Live')}</span>{/if}
              </div>
              <div class="ch-now">
                {#if on}
                  <span class="now-title" data-no-i18n>{on.title}</span>
                  <div class="bar"><div class="fill" style="width:{progressOf(on)}%"></div></div>
                  <span class="tnum range">{hhmm(on.start)} – {hhmm(on.end)}</span>
                {:else}
                  <span class="muted sm">{t('No guide data')}</span>
                {/if}
                {#if nx}
                  <span class="next" data-no-i18n><em>{t('Up Next')}:</em> {nx.title} <span class="tnum">{hhmm(nx.start)}</span></span>
                {/if}
              </div>
            </button>
            {#if isOwner}
              <div class="ch-admin">
                <label class="mini" for={'iptv-kid-' + c.id}>
                  <span class="v-switch sm">
                    <input id={'iptv-kid-' + c.id} name={'iptv-kid-' + c.id} type="checkbox" checked={c.kid_safe} disabled={busy[`ch-${c.id}-kid_safe`]} onchange={(e) => patchChannel(c, 'kid_safe', e.currentTarget.checked, e.currentTarget)} />
                    <span class="v-switch-track"></span>
                  </span>
                  {t('Child-Safe')}
                </label>
                <label class="mini" for={'iptv-en-' + c.id}>
                  <span class="v-switch sm">
                    <input id={'iptv-en-' + c.id} name={'iptv-en-' + c.id} type="checkbox" checked={c.enabled} disabled={busy[`ch-${c.id}-enabled`]} onchange={(e) => patchChannel(c, 'enabled', e.currentTarget.checked, e.currentTarget)} />
                    <span class="v-switch-track"></span>
                  </span>
                  {t('Enabled')}
                </label>
                <button
                  type="button"
                  class="star-btn"
                  class:on={c.is_favorite}
                  aria-pressed={!!c.is_favorite}
                  aria-label={c.is_favorite ? t('Remove from Favorites') : t('Add to Favorites')}
                  title={c.is_favorite ? t('Remove from Favorites') : t('Add to Favorites')}
                  disabled={busy[`ch-${c.id}-is_favorite`]}
                  onclick={() => patchChannel(c, 'is_favorite', !c.is_favorite)}
                >
                  <Star size={15} />
                </button>
              </div>
            {/if}
          </article>
        {/each}
      </div>
      {#if hasMoreChannels}
        <div class="pager-bar" bind:this={channelsPagerEl}>
          <span class="muted tnum">{t('Showing')} {channels.length.toLocaleString(uiLocale())} {t('of')} {matchedTotal.toLocaleString(uiLocale())} {t('channels')}</span>
          <button type="button" class="v-btn-ghost sm-p" disabled={loadingMore} onclick={() => loadChannels(true, { append: true, refreshSummary: false })}>
            {loadingMore ? t('Loading…') : t('Load {count} more channels').replace('{count}', String(Math.min(PAGE_STEP, matchedTotal - channels.length)))}
          </button>
        </div>
      {/if}
    {/if}
  {:else}
    <section class="v-card guide-card">
      {#if guideLoading && !guide}
        <p class="muted">{t('Loading guide…')}</p>
      {:else if guideError}
        <div class="iptv-err spread">
          <span>{guideError}</span>
          <button type="button" class="v-btn-ghost sm-p" onclick={loadGuide}>{t('Retry')}</button>
        </div>
      {:else if guideRows.length === 0}
        <div class="empty">
          <Search size={34} />
          <h4>{t('Nothing matches these filters')}</h4>
          <p>{t('Try a different search or group, or clear the filters to see every channel.')}</p>
          <button type="button" class="v-btn-ghost" onclick={clearFilters}><X size={15} /> {t('Clear Filters')}</button>
        </div>
      {:else}
        <div class="guide-scroll">
          <div class="guide" style="--gw:{gWidth}px">
            <div class="g-row g-head">
              <div class="g-ch g-corner tnum">{new Date(gStart).toLocaleDateString(uiLocale(), { weekday: 'short', month: 'short', day: 'numeric' })}</div>
              <div class="g-track">
                {#each ticks as tk (tk)}
                  <span class="tick tnum" style="left:{((tk - gStart) / gSpan) * 100}%">{new Date(tk).toLocaleTimeString(uiLocale(), { hour: 'numeric', minute: '2-digit' })}</span>
                {/each}
                <span class="now-line head" style="left:{nowPct}%"></span>
              </div>
            </div>
            {#each visibleGuideRows as gc (gc.id)}
              <div class="g-row" class:playing={current?.id === gc.id}>
                <button type="button" class="g-ch" onclick={() => tune(gc)} title={t('Watch')}>
                  <div class="logo sm">
                    {#if gc.logo_url && !brokenLogos[gc.id]}
                      <img src={apiUrl(gc.logo_url)} alt="" loading="lazy" referrerpolicy="no-referrer" onerror={() => (brokenLogos = { ...brokenLogos, [gc.id]: true })} />
                    {:else}
                      <span data-no-i18n>{initials(gc.name)}</span>
                    {/if}
                  </div>
                  <span class="g-name" data-no-i18n>{#if gc.number}<span class="num tnum">{gc.number}</span>{/if}{gc.name}</span>
                </button>
                <div class="g-track">
                  {#each gc.programs || [] as p, i (p.start + ':' + i)}
                    <button
                      type="button"
                      class="prog"
                      class:live={ts(p.start) <= now && ts(p.end) > now}
                      style={blockStyle(p)}
                      title={`${p.title}${p.subtitle ? ' — ' + p.subtitle : ''}\n${hhmm(p.start)} – ${hhmm(p.end)}${p.description ? '\n\n' + p.description : ''}`}
                      onclick={() => tune(gc)}
                    >
                      <strong data-no-i18n>{p.title}</strong>
                      <span class="tnum">{hhmm(p.start)} – {hhmm(p.end)}</span>
                    </button>
                  {:else}
                    <button type="button" class="prog empty-prog" style="left:0;width:100%" onclick={() => tune(gc)}>{t('No guide data')}</button>
                  {/each}
                  <span class="now-line" style="left:{nowPct}%"></span>
                </div>
              </div>
            {/each}
          </div>
        </div>
        {#if guideRows.length > visibleGuideRows.length}
          <div class="pager-bar" bind:this={guidePagerEl}>
            <span class="muted tnum">{t('Showing')} {visibleGuideRows.length} {t('of')} {guideRows.length} {t('guide channels')}</span>
            <button type="button" class="v-btn-ghost sm-p" onclick={() => (guideLimit += GUIDE_STEP)}>
              {t('Load {count} more guide channels').replace('{count}', String(Math.min(GUIDE_STEP, guideRows.length - visibleGuideRows.length)))}
            </button>
          </div>
        {/if}
        {#if guideCapped}
          <p class="guide-cap muted">{t('The guide lists the first {count} channels. Search or pick a group to see the others.').replace('{count}', String(GUIDE_MAX))}</p>
        {/if}
      {/if}
    </section>
  {/if}
  {/if}
  </div>
</AppShell>

<style>
  .iptv-body { padding: 18px 22px 44px; display: flex; flex-direction: column; gap: 16px; width: 100%; min-width: 0; }
  .iptv-settings-page { display: flex; flex-direction: column; gap: 18px; width: 100%; }
  .iptv-set-head h2 { margin: 2px 0 4px; font-size: 1.35rem; font-weight: 700; color: #f8fafc; }
  .iptv-set-grid { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 16px; }
  .iptv-set-card { display: flex; flex-direction: column; gap: 12px; }
  .iptv-danger-card { border-color: rgba(244, 63, 94, 0.2); }
  .iptv-sec-bar { display: flex; align-items: center; gap: 9px; }
  .iptv-sec-ic { width: 28px; height: 28px; border-radius: 8px; display: inline-flex; align-items: center; justify-content: center; }
  .iptv-sec-ic.emerald { background: rgba(16, 185, 129, 0.18); color: #6ee7b7; }
  .iptv-sec-ic.cyan { background: rgba(6, 182, 212, 0.18); color: #67e8f9; }
  .iptv-sec-ic.indigo { background: rgba(99, 102, 241, 0.18); color: #a5b4fc; }
  .iptv-sec-ic.rose { background: rgba(244, 63, 94, 0.16); color: #fda4af; }
  .iptv-sec-cap { font-size: 0.74rem; font-weight: 700; letter-spacing: 0.08em; color: #cbd5e1; }
  .iptv-set-toggle { display: flex; align-items: center; justify-content: space-between; gap: 14px; }
  .iptv-set-toggle strong { display: block; font-size: 0.9rem; color: #f1f5f9; margin-bottom: 2px; }
  .iptv-set-divider { height: 1px; background: rgba(148, 163, 184, 0.12); }
  .iptv-set-acts { display: flex; gap: 8px; flex-wrap: wrap; margin-top: auto; padding-top: 4px; }
  .household.inline-hh { margin: 0; border: none; padding: 0; }
  .sources-page { display: flex; flex-direction: column; gap: 14px; }
  .muted { color: var(--muted); font-size: 0.86rem; margin: 0; }
  .muted.sm, .sm { font-size: 0.78rem; }
  .sm-p { height: 32px; font-size: 0.78rem; padding: 0 11px; }
  .icon-btn { background: none; border: 0; color: inherit; cursor: pointer; display: inline-flex; padding: 2px; }

  .iptv-notice {
    display: flex; justify-content: space-between; align-items: center; gap: 10px;
    padding: 10px 14px; border-radius: 10px; font-size: 0.84rem;
    background: rgba(99, 102, 241, 0.12); border: 1px solid rgba(99, 102, 241, 0.35); color: var(--indigo-text);
  }
  .iptv-err {
    margin-top: 10px; padding: 10px 14px; border-radius: 9px; font-size: 0.83rem;
    background: rgba(239, 68, 68, 0.12); border: 1px solid rgba(239, 68, 68, 0.38); color: #fca5a5;
    overflow-wrap: anywhere;
  }
  .iptv-err.spread { display: flex; justify-content: space-between; align-items: center; gap: 10px; flex-wrap: wrap; margin-top: 0; }

  /* Logos */
  .logo {
    width: 46px; height: 46px; flex-shrink: 0; border-radius: 10px; overflow: hidden;
    display: grid; place-items: center; background: rgba(15, 23, 42, 0.85);
    border: 1px solid rgba(99, 102, 241, 0.22);
  }
  .logo.sm { width: 32px; height: 32px; border-radius: 7px; }
  .logo img { width: 100%; height: 100%; object-fit: contain; padding: 4px; }
  .logo span {
    font-weight: 800; font-size: 0.86rem; letter-spacing: 0.03em; color: #c7d2fe;
    background: linear-gradient(135deg, rgba(99, 102, 241, 0.35), rgba(129, 140, 248, 0.12));
    width: 100%; height: 100%; display: grid; place-items: center;
  }
  .logo.sm span { font-size: 0.68rem; }

  /* Progress */
  .bar { height: 5px; border-radius: 99px; background: rgba(51, 65, 85, 0.7); overflow: hidden; }
  .fill { height: 100%; background: var(--accent-gradient); border-radius: 99px; transition: width 0.4s ease; }
  .range { font-size: 0.74rem; color: var(--muted); }

  .household { display: flex; flex-wrap: wrap; gap: 14px 28px; align-items: flex-start; margin: 0 0 18px; padding: 14px 16px; border: 1px solid var(--stroke); border-radius: 12px; }
  .hh-switch { display: flex; gap: 10px; align-items: flex-start; flex: 1 1 320px; cursor: pointer; }
  .hh-switch input { margin-top: 3px; }
  .hh-switch span, .hh-limit { display: flex; flex-direction: column; gap: 4px; }
  .hh-switch small, .hh-limit small { color: var(--muted); font-size: 0.78rem; }
  .hh-limit { flex: 0 1 240px; }

  /* Toolbar */
  .toolbar { display: flex; flex-direction: column; gap: 12px; }
  .tb-row { display: flex; align-items: center; gap: 12px; flex-wrap: wrap; }
  .search { position: relative; flex: 1 1 220px; min-width: 180px; }
  .search .v-input { padding-left: 32px; height: 38px; width: 100%; }
  .search :global(.s-ic) { position: absolute; left: 11px; top: 50%; transform: translateY(-50%); color: var(--dim); pointer-events: none; }
  .tb-right { display: flex; align-items: center; gap: 10px; flex-wrap: wrap; }
  .hid-toggle { display: inline-flex; align-items: center; gap: 7px; font-size: 0.8rem; color: var(--text-secondary); cursor: pointer; }
  .group-sel { height: 32px; max-width: 280px; font-size: 0.78rem; padding: 0 10px; }
  .guide-cap { margin: 0; padding: 10px 14px; text-align: center; font-size: 13px; }
  .pager-bar {
    display: flex; align-items: center; justify-content: center; gap: 14px; flex-wrap: wrap;
    margin-top: 14px; padding-top: 12px; border-top: 1px solid rgba(148, 163, 184, 0.12);
  }
  .quick-setup { display: flex; flex-direction: column; gap: 16px; max-width: 680px; margin: 0 auto; width: 100%; }
  .qs-head { display: flex; align-items: flex-start; gap: 14px; }
  .qs-ic {
    width: 48px; height: 48px; flex-shrink: 0; border-radius: 12px; display: grid; place-items: center;
    background: rgba(99, 102, 241, 0.16); border: 1px solid rgba(99, 102, 241, 0.35); color: #a5b4fc;
  }
  .qs-head h3 { margin: 2px 0 6px; font-size: 1.18rem; }
  .qs-tabs { align-self: flex-start; }
  .qs-form { display: flex; flex-direction: column; gap: 12px; }
  .qs-two { display: grid; grid-template-columns: 1fr 1fr; gap: 10px; }
  .qs-tip { font-size: 0.75rem; color: var(--muted); line-height: 1.4; }
  .qs-progress {
    margin: 0; display: inline-flex; align-items: center; gap: 8px; font-size: 0.82rem; color: #93c5fd;
  }
  .qs-foot { display: flex; align-items: center; justify-content: space-between; gap: 10px; flex-wrap: wrap; padding-top: 4px; }
  @media (max-width: 640px) { .qs-two { grid-template-columns: 1fr; } }
  .hid-toggle input { accent-color: #6366f1; width: 15px; height: 15px; }
  .pills { display: flex; gap: 6px; overflow-x: auto; padding-bottom: 2px; scrollbar-width: thin; }
  .gpill {
    flex-shrink: 0; height: 30px; padding: 0 12px; border-radius: 999px; font-size: 0.76rem; font-weight: 600;
    background: rgba(15, 23, 42, 0.7); border: 1px solid var(--stroke); color: var(--muted); cursor: pointer;
    display: inline-flex; align-items: center; gap: 6px; white-space: nowrap; transition: all 0.14s ease;
  }
  .gpill:hover { color: var(--text); border-color: rgba(99, 102, 241, 0.45); }
  .gpill.active { background: var(--accent-gradient); color: #fff; border-color: transparent; }
  .gpill span { opacity: 0.75; }
  .gpill.fav { color: #fbbf24; border-color: rgba(251, 191, 36, 0.35); }
  .gpill.fav.active { color: #fff; }

  /* Sources */
  .src-head { display: flex; justify-content: space-between; align-items: flex-start; gap: 12px; margin-bottom: 14px; }
  .src-head h3 { margin: 0; font-size: 1.05rem; }
  .src-grid { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 18px; }
  .src-col {
    display: flex; flex-direction: column; gap: 12px; min-width: 0;
    padding: 16px; border-radius: 12px; background: rgba(15, 23, 42, 0.55); border: 1px solid var(--stroke);
  }
  .src-col h4 { margin: 0; display: flex; align-items: center; gap: 8px; font-size: 0.95rem; }
  .src-form { display: flex; flex-direction: column; gap: 10px; }
  .mode { align-self: flex-start; }
  .form-row { display: flex; align-items: flex-end; gap: 10px; flex-wrap: wrap; }
  .form-row .v-field { flex: 1 1 160px; }
  .form-row .v-btn { height: 40px; }
  .v-input.file { padding: 7px 10px; height: auto; }
  .src-list { display: flex; flex-direction: column; gap: 8px; }
  .src-row {
    display: flex; justify-content: space-between; align-items: center; gap: 10px; flex-wrap: wrap;
    padding: 10px 12px; border-radius: 10px; background: rgba(17, 24, 39, 0.75); border: 1px solid var(--stroke);
  }
  .src-meta { display: flex; flex-direction: column; gap: 3px; min-width: 0; flex: 1 1 200px; }
  .src-meta strong { font-size: 0.86rem; }
  .src-url { font-size: 0.74rem; color: var(--dim); overflow-wrap: anywhere; font-family: ui-monospace, monospace; }
  .src-stats { font-size: 0.74rem; color: var(--muted); }
  .err-pill { align-self: flex-start; max-width: 100%; white-space: normal; overflow-wrap: anywhere; }
  .src-actions { display: flex; gap: 6px; flex-wrap: wrap; }
  .src-row.editing { border-color: rgba(99, 102, 241, 0.5); }
  .src-edit {
    flex: 1 1 100%; display: flex; flex-direction: column; gap: 10px; min-width: 0;
    padding-top: 10px; border-top: 1px dashed rgba(99, 102, 241, 0.3);
  }
  .src-edit .v-input { width: 100%; box-sizing: border-box; }
  .edit-acts { display: flex; gap: 6px; align-items: center; }
  :global(.spin) { animation: iptvSpin 0.9s linear infinite; }
  @keyframes iptvSpin { to { transform: rotate(360deg); } }

  /* Empty */
  .empty { padding: 46px 20px; text-align: center; color: var(--muted); display: flex; flex-direction: column; align-items: center; gap: 10px; }
  .empty h4 { margin: 4px 0 0; color: var(--text); font-size: 1.05rem; }
  .empty p { margin: 0; font-size: 0.86rem; max-width: 56ch; line-height: 1.5; }

  /* Channel cards */
  .ch-grid { display: grid; grid-template-columns: repeat(auto-fill, minmax(280px, 1fr)); gap: 12px; }
  .ch-card {
    display: flex; flex-direction: column; border-radius: 12px; overflow: hidden;
    background: var(--surface); border: 1px solid var(--stroke); box-shadow: var(--shadow);
    transition: border-color 0.14s ease, transform 0.14s ease;
  }
  .ch-card:hover { border-color: rgba(99, 102, 241, 0.45); transform: translateY(-1px); }
  .ch-card.playing { border-color: #6366f1; background: rgba(99, 102, 241, 0.12); }
  .ch-card.off { opacity: 0.55; }
  .ch-tune {
    display: flex; flex-direction: column; gap: 10px; padding: 12px 14px; flex: 1;
    background: none; border: 0; color: var(--text); text-align: left; cursor: pointer; width: 100%;
  }
  .ch-top { display: flex; align-items: center; gap: 11px; min-width: 0; }
  .ch-name { display: flex; flex-direction: column; gap: 4px; min-width: 0; flex: 1; align-items: flex-start; }
  .ch-name strong { font-size: 0.9rem; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; max-width: 100%; }
  .num { color: #818cf8; margin-right: 7px; font-weight: 800; }
  .gtag {
    font-size: 0.66rem; font-weight: 700; padding: 2px 8px; border-radius: 999px; max-width: 100%;
    background: var(--indigo-soft); color: var(--indigo-text); border: 1px solid rgba(99, 102, 241, 0.3);
    white-space: nowrap; overflow: hidden; text-overflow: ellipsis;
  }
  .live-pill { flex-shrink: 0; }
  .ch-now { display: flex; flex-direction: column; gap: 5px; min-width: 0; }
  .now-title { font-size: 0.84rem; font-weight: 600; color: var(--text-secondary); white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
  .next { font-size: 0.74rem; color: var(--muted); white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
  .next em { font-style: normal; color: #818cf8; font-weight: 600; }
  .ch-admin {
    display: flex; align-items: center; gap: 14px; padding: 8px 14px; border-top: 1px solid var(--stroke); background: rgba(15, 23, 42, 0.5);
  }
  .star-btn {
    margin-left: auto; width: 30px; height: 26px; border-radius: 7px; display: inline-grid; place-items: center;
    background: transparent; border: 1px solid transparent; color: var(--dim); cursor: pointer;
    transition: color 0.14s ease, border-color 0.14s ease;
  }
  .star-btn:hover { color: #fbbf24; border-color: rgba(251, 191, 36, 0.35); }
  .star-btn.on { color: #fbbf24; }
  .star-btn.on :global(svg) { fill: currentColor; }
  .star-btn:disabled { opacity: 0.5; cursor: default; }
  .ch-name :global(.fav-ic) { color: #fbbf24; fill: currentColor; margin-right: 5px; vertical-align: -1px; }
  .mini { display: inline-flex; align-items: center; gap: 7px; font-size: 0.74rem; color: var(--muted); cursor: pointer; }
  .v-switch.sm { width: 34px; height: 19px; }
  .v-switch.sm .v-switch-track::after { width: 13px; height: 13px; }
  .v-switch.sm input:checked + .v-switch-track::after { transform: translateX(15px); }

  /* Guide */
  .guide-card { padding: 0; overflow: hidden; }
  .guide-card > .muted, .guide-card > .iptv-err { margin: 18px; }
  .guide-scroll { overflow: auto; max-height: 68vh; }
  .guide { --chw: 190px; min-width: calc(var(--chw) + var(--gw)); }
  .g-row { display: flex; border-bottom: 1px solid rgba(71, 85, 105, 0.25); min-height: 58px; }
  .g-row.playing .g-ch { background: rgba(99, 102, 241, 0.2); }
  .g-head { position: sticky; top: 0; z-index: 3; min-height: 36px; background: var(--surface-solid); }
  .g-ch {
    position: sticky; left: 0; z-index: 2; width: var(--chw); flex-shrink: 0;
    display: flex; align-items: center; gap: 9px; padding: 8px 10px;
    background: var(--surface-solid); border: 0; border-right: 1px solid rgba(99, 102, 241, 0.2);
    color: var(--text); text-align: left; cursor: pointer; font-size: 0.8rem;
  }
  button.g-ch:hover { background: #1a2236; }
  .g-corner { cursor: default; font-size: 0.72rem; color: var(--muted); font-weight: 700; z-index: 4; }
  .g-name { white-space: nowrap; overflow: hidden; text-overflow: ellipsis; font-weight: 600; }
  .g-track { position: relative; flex: 1; min-width: var(--gw); }
  .tick {
    position: absolute; top: 0; bottom: 0; padding: 9px 0 0 6px; font-size: 0.7rem; color: var(--muted);
    border-left: 1px solid rgba(71, 85, 105, 0.35); white-space: nowrap;
  }
  .prog {
    position: absolute; top: 5px; bottom: 5px; padding: 5px 8px; border-radius: 7px; overflow: hidden;
    display: flex; flex-direction: column; justify-content: center; gap: 2px; text-align: left;
    background: rgba(30, 41, 59, 0.85); border: 1px solid rgba(71, 85, 105, 0.45); color: var(--text-secondary);
    cursor: pointer; font-size: 0.74rem; transition: border-color 0.12s ease, background 0.12s ease;
    box-sizing: border-box;
  }
  .prog strong, .prog span { white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
  .prog span { color: var(--dim); font-size: 0.68rem; }
  .prog:hover { border-color: rgba(129, 140, 248, 0.7); background: rgba(51, 65, 85, 0.9); }
  .prog.live { background: rgba(99, 102, 241, 0.2); border-color: rgba(99, 102, 241, 0.55); color: var(--text); }
  .prog.live span { color: #a5b4fc; }
  .empty-prog { color: var(--dim); font-style: italic; background: rgba(15, 23, 42, 0.45); }
  .now-line { position: absolute; top: 0; bottom: 0; width: 2px; background: #f87171; pointer-events: none; z-index: 1; box-shadow: 0 0 6px rgba(248, 113, 113, 0.6); }

  @media (max-width: 900px) {
    .src-grid, .iptv-set-grid { grid-template-columns: 1fr; }
  }
  @media (max-width: 720px) {
    .iptv-body { padding: 12px 12px 24px; }
    .tb-right { width: 100%; justify-content: space-between; }
    .ch-grid { grid-template-columns: 1fr; }
    .guide { --chw: 120px; }
    .g-ch .logo { display: none; }
    .src-head { flex-direction: column; }
  }
</style>
