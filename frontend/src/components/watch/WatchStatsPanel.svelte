<script module>
  /** Hour of the viewer's day that an hour counted in UTC falls in (its midpoint, for half-hour time zones). */
  export function localHourFromUtc(utcHour, offsetMin) {
    const h = Math.floor((utcHour * 60 + 30 + offsetMin) / 60);
    return ((h % 24) + 24) % 24;
  }

  /** Request parameters for the overview, with as many history rows as the server gives. */
  export function overviewParams({ days, userId = '', mediaType = '', q = '' }) {
    const params = new URLSearchParams({
      days: String(days),
      user_id: String(userId || ''),
      media_type: String(mediaType || ''),
      limit: '200',
    });
    if (q) params.set('q', q);
    return params;
  }

  /** Loaded rows that match the search plus the rows the server found, newest first, each once. */
  export function mergeHistory(matching, found) {
    const seen = new Set(matching.map((row) => row.id));
    const extra = found.filter((row) => !seen.has(row.id));
    if (extra.length === 0) return matching;
    return [...matching, ...extra].sort((a, b) =>
      String(b.updated_at || '').localeCompare(String(a.updated_at || '')));
  }

  export const STOP_MESSAGE_CHIPS = [
    'Server maintenance — back shortly',
    'Stream limit reached',
    'Please lower playback quality',
  ];

  /** Short name of a weekday (0 is Sunday) in the given locale. */
  export function weekdayLabel(day, locale) {
    return new Intl.DateTimeFormat(locale, { weekday: 'short', timeZone: 'UTC' }).format(Date.UTC(2023, 0, 1 + day));
  }

  /** Hour of the day as the given locale writes it: "3 PM", "15 Uhr". */
  export function hourLabel(hour, locale) {
    return new Intl.DateTimeFormat(locale, { hour: 'numeric', timeZone: 'UTC' }).format(Date.UTC(2023, 0, 1, hour));
  }
</script>

<script>
  import { onMount, onDestroy } from 'svelte';
  import {
    Activity, AlertTriangle, ArrowLeft, Calendar, CheckCircle2, Clock, Film, Flame, Globe,
    Layers, Monitor, Pause, Play, RefreshCw, Search, ShieldCheck, Sparkles, Square,
    Trash2, Trophy, Tv, User, Users, Wifi, Wrench, X, Zap,
  } from '@lucide/svelte';
  import { apiUrl } from '../../lib/base.js';
  import { portal } from '../../lib/portal.js';
  import { trapFocus } from '../../lib/a11y.js';
  import { fmtNum, t, uiLocale } from '../../lib/i18n.svelte.js';
  import { confirmAction } from '../../lib/stores/confirm.svelte.js';

  let {
    isOwner = false,
    onNotice = null,
    onBackToLibrary = null,
  } = $props();

  const RANGE_OPTIONS = [
    { days: 7, label: '7d' },
    { days: 14, label: '14d' },
    { days: 30, label: '30d' },
    { days: 90, label: '90d' },
  ];

  let days = $state(30);
  let userFilter = $state('');
  let typeFilter = $state('');
  let searchQuery = $state('');
  let chartMetric = $state('plays'); // 'plays' | 'hours'
  let hoveredBar = $state(-1);

  let data = $state(null);
  let loading = $state(true);
  let refreshing = $state(false);
  let errorMsg = $state('');
  let togglingEnabled = $state(false);
  let clearingHistory = $state(false);
  let stoppingStreamId = $state('');
  let stopTargetStream = $state(null);
  let stopStreamMessage = $state('');
  let stopDialogEl = $state(null);
  let reqSeq = 0;
  let pollTimer = null;
  let destroyed = false;

  function pad2(n) {
    return String(Math.max(0, Math.floor(Number(n) || 0))).padStart(2, '0');
  }

  function formatClock(sec) {
    const total = Math.max(0, Math.floor(Number(sec) || 0));
    const h = Math.floor(total / 3600);
    const m = Math.floor((total % 3600) / 60);
    const s = total % 60;
    if (h > 0) return `${h}:${pad2(m)}:${pad2(s)}`;
    return `${pad2(m)}:${pad2(s)}`;
  }

  function formatWatchTime(sec) {
    const total = Math.max(0, Math.floor(Number(sec) || 0));
    if (total <= 0) return '0m';
    if (total < 60) return `${total}s`;
    const mins = Math.round(total / 60);
    if (mins < 60) return `${mins}m`;
    const h = Math.floor(mins / 60);
    const rem = mins % 60;
    return rem > 0 ? `${h}h ${rem}m` : `${h}h`;
  }

  function formatDateTime(iso) {
    if (!iso) return '—';
    const dt = new Date(iso);
    if (Number.isNaN(dt.getTime())) return String(iso);
    try {
      return new Intl.DateTimeFormat(undefined, {
        month: 'short',
        day: 'numeric',
        hour: 'numeric',
        minute: '2-digit',
      }).format(dt);
    } catch {
      return dt.toLocaleString();
    }
  }

  function formatShortDate(dateStr) {
    if (!dateStr) return '';
    const parts = String(dateStr).slice(0, 10).split('-');
    if (parts.length === 3) {
      const dt = new Date(Number(parts[0]), Number(parts[1]) - 1, Number(parts[2]));
      if (!Number.isNaN(dt.getTime())) {
        try {
          return new Intl.DateTimeFormat(undefined, { month: 'short', day: 'numeric' }).format(dt);
        } catch {}
      }
    }
    return String(dateStr).slice(5, 10);
  }

  function normalizeModeKey(raw) {
    const m = String(raw || '').trim().toLowerCase().replace(/[\s-]+/g, '_');
    if (m === 'direct_stream' || m === 'remux') return 'direct_stream';
    if (m === 'transcode' || m === 'live_transcode' || m === 'hls_transcode') return 'transcode';
    if (m === 'ondemand' || m === 'on_demand') return 'ondemand';
    if (m === 'peer' || m === 'connected_server' || m === 'exchange') return 'peer';
    return 'direct_play';
  }

  function modeBadgeMeta(raw) {
    const key = normalizeModeKey(raw);
    if (key === 'direct_stream') return { label: t('Direct Stream'), cls: 'cyan' };
    if (key === 'transcode') return { label: t('Live Transcode'), cls: 'indigo' };
    if (key === 'ondemand') return { label: t('On-Demand'), cls: 'amber' };
    if (key === 'peer') return { label: t('Connected Server'), cls: 'violet' };
    return { label: t('Direct Play'), cls: 'emerald' };
  }

  function episodeTag(item) {
    const s = Number(item?.season) || 0;
    const e = Number(item?.episode) || 0;
    if (s > 0 && e > 0) return `S${pad2(s)}E${pad2(e)}`;
    if (e > 0) return `E${pad2(e)}`;
    return '';
  }

  function formatItemHeadline(item) {
    const base = item?.title || t('Untitled');
    const code = episodeTag(item);
    const epTitle = item?.episode_title || item?.episode_name || '';
    if (code && epTitle) return `${base} · ${code} — ${epTitle}`;
    if (code) return `${base} · ${code}`;
    if (Number(item?.year) > 0) return `${base} (${item.year})`;
    return base;
  }

  function isLanStream(s) {
    if (typeof s?.is_lan === 'boolean') return s.is_lan;
    if (typeof s?.lan === 'boolean') return s.lan;
    if (typeof s?.is_remote === 'boolean') return !s.is_remote;
    const net = String(s?.network || s?.location || s?.scope || '').toLowerCase();
    if (net === 'remote' || net === 'wan' || net === 'external') return false;
    return true;
  }

  function streamProgressPct(s) {
    const pos = Number(s?.position_s ?? s?.watched_sec ?? 0);
    const dur = Number(s?.duration_s ?? 0);
    if (dur <= 0 || pos <= 0) return 0;
    return Math.min(100, Math.max(1, Math.round((pos / dur) * 100)));
  }

  function historyCompletionPct(row) {
    if (row?.completed) return 100;
    if (Number.isFinite(Number(row?.completion_pct)) && Number(row?.completion_pct) > 0) {
      return Math.min(100, Math.max(0, Math.round(Number(row.completion_pct))));
    }
    const watched = Number(row?.watched_sec ?? row?.position_s ?? 0);
    const dur = Number(row?.duration_s ?? 0);
    if (dur <= 0 || watched <= 0) return 0;
    return Math.min(100, Math.max(1, Math.round((watched / dur) * 100)));
  }

  async function loadOverview({ quiet = false } = {}) {
    if (destroyed) return;
    const seq = ++reqSeq;
    if (!quiet && !data) loading = true;
    else refreshing = true;
    if (!quiet) errorMsg = '';

    const qs = overviewParams({ days, userId: isOwner ? userFilter : '', mediaType: typeFilter });

    try {
      const res = await fetch(`/api/v1/watch-stats/overview?${qs.toString()}`);
      if (destroyed || seq !== reqSeq) return;
      if (!res.ok) {
        const d = await res.json().catch(() => ({}));
        if (seq !== reqSeq) return;
        errorMsg = d.detail || `${t('Unable to load watch statistics')} (HTTP ${res.status}).`;
        return;
      }
      const payload = await res.json();
      if (destroyed || seq !== reqSeq) return;
      data = payload || {};
      errorMsg = '';
    } catch {
      if (!destroyed && seq === reqSeq) {
        errorMsg = t('Network error loading watch statistics.');
      }
    } finally {
      if (!destroyed && seq === reqSeq) {
        loading = false;
        refreshing = false;
      }
    }
  }

  let initializedFilters = false;
  let lastFilterKey = '';
  $effect(() => {
    const key = `${days}:${isOwner ? userFilter : ''}:${typeFilter}`;
    if (!initializedFilters) {
      initializedFilters = true;
      lastFilterKey = key;
      void loadOverview({ quiet: false });
      return;
    }
    if (key !== lastFilterKey) {
      lastFilterKey = key;
      hoveredBar = -1;
      void loadOverview({ quiet: Boolean(data) });
    }
  });

  // The search asks the server too, so plays older than the loaded rows are found.
  // Kept apart from loadOverview: the totals and charts do not follow the search box.
  let found = $state.raw({ key: '', rows: [], failed: false });
  const searchTerm = $derived(searchQuery.trim());
  const searchKey = $derived(
    searchTerm ? JSON.stringify([days, isOwner ? userFilter : '', typeFilter, searchTerm]) : ''
  );
  const searchPending = $derived(searchKey !== '' && found.key !== searchKey);

  async function searchHistory(key, params) {
    let rows = [];
    let failed = false;
    try {
      const res = await fetch(`/api/v1/watch-stats/overview?${params}`);
      if (res.ok) {
        const d = await res.json();
        if (Array.isArray(d?.history)) rows = d.history;
      } else {
        failed = true;
      }
    } catch {
      failed = true;
    }
    if (!destroyed && key === searchKey) found = { key, rows, failed };
  }

  $effect(() => {
    const key = searchKey;
    if (!key) return;
    const params = overviewParams({ days, userId: isOwner ? userFilter : '', mediaType: typeFilter, q: searchTerm });
    const timer = setTimeout(() => void searchHistory(key, params), 300);
    return () => clearTimeout(timer);
  });

  async function setCollectionEnabled(nextEnabled) {
    if (!isOwner || togglingEnabled) return;
    togglingEnabled = true;
    const prev = data ? data.enabled !== false : true;
    if (data) data = { ...data, enabled: nextEnabled };
    try {
      const res = await fetch('/api/v1/watch-stats/settings', {
        method: 'PATCH',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ enabled: Boolean(nextEnabled) }),
      });
      if (!res.ok) {
        const d = await res.json().catch(() => ({}));
        if (data) data = { ...data, enabled: prev };
        onNotice?.(d.detail || t('Could not update watch statistics setting.'));
        return;
      }
      const d = await res.json().catch(() => null);
      const confirmed = typeof d?.enabled === 'boolean' ? d.enabled : Boolean(nextEnabled);
      if (data) data = { ...data, enabled: confirmed };
      onNotice?.(confirmed ? t('Watch statistics collection enabled.') : t('Watch statistics collection paused.'));
      void loadOverview({ quiet: true });
    } catch {
      if (data) data = { ...data, enabled: prev };
      onNotice?.(t('Network error updating watch statistics setting.'));
    } finally {
      togglingEnabled = false;
    }
  }

  async function handleClearHistory() {
    if (!isOwner || clearingHistory) return;
    const ok = await confirmAction({
      title: t('Clear Watch History?'),
      message: t('This permanently deletes recorded watch history and leaderboards for all users. Active playback and saved resume positions stay intact.'),
      confirmLabel: t('Clear History'),
      cancelLabel: t('Cancel'),
      tone: 'danger',
    });
    if (!ok) return;
    clearingHistory = true;
    try {
      const res = await fetch('/api/v1/watch-stats/history', { method: 'DELETE' });
      if (!res.ok) {
        const d = await res.json().catch(() => ({}));
        onNotice?.(d.detail || t('Could not clear watch history.'));
        return;
      }
      userFilter = '';
      found = { ...found, rows: [] };
      onNotice?.(t('Watch history cleared.'));
      await loadOverview({ quiet: false });
    } catch {
      onNotice?.(t('Network error clearing watch history.'));
    } finally {
      clearingHistory = false;
    }
  }

  function handleStopStream(stream) {
    const sid = stream?.stream_id || stream?.id || '';
    if (!isOwner || !sid || stoppingStreamId) return;
    stopTargetStream = stream;
    stopStreamMessage = '';
  }

  function closeStopDialog() {
    if (stoppingStreamId) return;
    stopTargetStream = null;
    stopStreamMessage = '';
  }

  async function confirmStopStreamWithMessage(e) {
    e?.preventDefault?.();
    const stream = stopTargetStream;
    const sid = stream?.stream_id || stream?.id || '';
    if (!isOwner || !sid || stoppingStreamId) return;
    stoppingStreamId = sid;
    try {
      const res = await fetch(`/api/v1/watch-stats/streams/${encodeURIComponent(sid)}/stop`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ message: stopStreamMessage.trim() }),
      });
      if (!res.ok) {
        const d = await res.json().catch(() => ({}));
        onNotice?.(d.detail || t('Could not stop active stream.'));
        return;
      }
      stopTargetStream = null;
      stopStreamMessage = '';
      onNotice?.(t('Stream stopped and viewer notified.'));
      await loadOverview({ quiet: true });
    } catch {
      onNotice?.(t('Network error stopping active stream.'));
    } finally {
      stoppingStreamId = '';
    }
  }

  $effect(() => {
    const el = stopDialogEl;
    if (!el) return;
    const prev = document.activeElement;
    el.focus();
    const onKey = (ev) => {
      if (ev.key === 'Escape' && !ev.defaultPrevented && !stoppingStreamId) {
        ev.preventDefault();
        closeStopDialog();
      }
    };
    window.addEventListener('keydown', onKey);
    return () => {
      window.removeEventListener('keydown', onKey);
      if (prev && typeof prev.focus === 'function' && prev.isConnected) prev.focus();
    };
  });

  function toggleUserFilter(uid) {
    if (!isOwner) return;
    const next = String(uid ?? '');
    if (!next) return;
    userFilter = String(userFilter) === next ? '' : next;
  }

  onMount(() => {
    pollTimer = setInterval(() => {
      if (typeof document === 'undefined' || document.visibilityState === 'visible') {
        void loadOverview({ quiet: true });
      }
    }, 15000);
    const onVis = () => {
      if (typeof document !== 'undefined' && document.visibilityState === 'visible') {
        void loadOverview({ quiet: true });
      }
    };
    if (typeof document !== 'undefined') {
      document.addEventListener('visibilitychange', onVis);
    }
    return () => {
      if (typeof document !== 'undefined') {
        document.removeEventListener('visibilitychange', onVis);
      }
    };
  });

  onDestroy(() => {
    destroyed = true;
    if (pollTimer) {
      clearInterval(pollTimer);
      pollTimer = null;
    }
  });

  const statsEnabled = $derived(data ? data.enabled !== false : true);

  const activeStreams = $derived.by(() => {
    const raw = data?.active_streams ?? data?.now_playing ?? data?.streams;
    return Array.isArray(raw) ? raw : [];
  });

  const modeCounts = $derived.by(() => {
    const counts = {
      direct_play: 0,
      direct_stream: 0,
      transcode: 0,
      ondemand: 0,
      peer: 0,
    };
    const src = data?.mode_breakdown ?? data?.playback_modes ?? data?.modes;
    if (Array.isArray(src)) {
      for (const entry of src) {
        const k = normalizeModeKey(entry?.play_mode ?? entry?.mode ?? entry?.key);
        counts[k] = (counts[k] || 0) + (Number(entry?.plays ?? entry?.count ?? 0) || 0);
      }
      return counts;
    }
    if (src && typeof src === 'object') {
      for (const [rawKey, val] of Object.entries(src)) {
        const k = normalizeModeKey(rawKey);
        const n = typeof val === 'object' && val !== null
          ? Number(val.plays ?? val.count ?? 0)
          : Number(val);
        counts[k] = (counts[k] || 0) + (Number.isFinite(n) && n > 0 ? n : 0);
      }
      return counts;
    }
    const hist = Array.isArray(data?.history) ? data.history : [];
    for (const row of hist) {
      const k = normalizeModeKey(row?.play_mode);
      counts[k] = (counts[k] || 0) + 1;
    }
    return counts;
  });

  const totalModeCount = $derived(
    modeCounts.direct_play + modeCounts.direct_stream + modeCounts.transcode + modeCounts.ondemand + modeCounts.peer
  );

  const modeSegments = $derived.by(() => {
    const base = [
      { key: 'direct_play', label: t('Direct Play'), count: modeCounts.direct_play, cls: 'emerald' },
      { key: 'direct_stream', label: t('Direct Stream'), count: modeCounts.direct_stream, cls: 'cyan' },
      { key: 'transcode', label: t('Live Transcode'), count: modeCounts.transcode, cls: 'indigo' },
      { key: 'ondemand', label: t('On-Demand'), count: modeCounts.ondemand, cls: 'amber' },
    ];
    if (modeCounts.peer > 0) {
      base.push({ key: 'peer', label: t('Connected Server'), count: modeCounts.peer, cls: 'violet' });
    }
    const denom = totalModeCount || 1;
    return base.map((seg) => ({
      ...seg,
      pct: totalModeCount > 0 ? (seg.count / denom) * 100 : 0,
    }));
  });

  const kpiRoot = $derived(data?.kpis || data?.summary || data?.totals || data || {});
  const totalPlays = $derived(Number(kpiRoot.total_plays ?? data?.total_plays ?? kpiRoot.plays ?? 0) || 0);
  const totalWatchedSec = $derived(
    Number(kpiRoot.total_watched_sec ?? kpiRoot.watched_sec ?? kpiRoot.watch_time_sec ?? data?.total_watched_sec ?? data?.watched_sec ?? 0) || 0
  );
  const uniqueViewers = $derived(
    Number(kpiRoot.unique_viewers ?? kpiRoot.unique_users ?? data?.unique_viewers ?? data?.unique_users ?? 0) || 0
  );
  const completedPlays = $derived(
    Number(kpiRoot.completed_plays ?? kpiRoot.completed ?? data?.completed_plays ?? 0) || 0
  );
  const directPlayPct = $derived.by(() => {
    const raw = kpiRoot.direct_play_pct ?? data?.direct_play_pct;
    if (raw !== undefined && raw !== null && Number.isFinite(Number(raw))) {
      return Math.min(100, Math.max(0, Number(raw)));
    }
    if (totalModeCount > 0) {
      return Math.min(100, Math.max(0, (modeCounts.direct_play / totalModeCount) * 100));
    }
    return 0;
  });

  const dailyRows = $derived.by(() => {
    const raw = Array.isArray(data?.daily) ? data.daily : [];
    return raw.map((d) => {
      const date = String(d?.date || d?.day || '');
      const plays = Math.max(0, Number(d?.plays ?? d?.count ?? 0) || 0);
      const watchedSec = Math.max(
        0,
        Number(d?.watched_sec ?? d?.watch_sec ?? (Number(d?.hours) > 0 ? Number(d.hours) * 3600 : 0)) || 0
      );
      const hours = d?.hours !== undefined && Number.isFinite(Number(d.hours))
        ? Math.max(0, Number(d.hours))
        : watchedSec / 3600;
      return {
        date,
        shortDate: formatShortDate(date),
        plays,
        watchedSec,
        hours,
      };
    });
  });

  const chartMax = $derived.by(() => {
    let peak = 0;
    for (const r of dailyRows) {
      const v = chartMetric === 'hours' ? r.hours : r.plays;
      if (v > peak) peak = v;
    }
    if (chartMetric === 'hours') {
      if (peak <= 1) return 1;
      return Math.ceil(peak * 1.15 * 2) / 2;
    }
    if (peak <= 4) return 4;
    return Math.ceil(peak * 1.15);
  });

  const labelStep = $derived(
    dailyRows.length > 45 ? 10 : dailyRows.length > 21 ? 5 : dailyRows.length > 10 ? 2 : 1
  );

  const topMovies = $derived(Array.isArray(data?.top_movies) ? data.top_movies : []);
  const topTV = $derived(Array.isArray(data?.top_tv) ? data.top_tv : []);
  const topUsers = $derived(Array.isArray(data?.top_users) ? data.top_users : []);

  const historyRows = $derived.by(() => {
    const raw = data?.history ?? data?.recent_history ?? data?.items;
    return Array.isArray(raw) ? raw : [];
  });

  const userOptions = $derived.by(() => {
    if (!isOwner) return [];
    const map = new Map();
    const sources = [
      ...(Array.isArray(data?.users) ? data.users : []),
      ...(Array.isArray(data?.all_users) ? data.all_users : []),
      ...topUsers,
      ...historyRows,
    ];
    for (const item of sources) {
      const uid = Number(item?.user_id ?? item?.id ?? 0);
      const uname = String(item?.username ?? item?.name ?? '').trim();
      if (uid > 0 && !map.has(String(uid))) {
        map.set(String(uid), uname || `${t('User')} #${uid}`);
      }
    }
    return [...map.entries()]
      .map(([id, name]) => ({ id, name }))
      .sort((a, b) => a.name.localeCompare(b.name));
  });

  const filteredHistory = $derived.by(() => {
    const q = searchTerm.toLowerCase();
    const matching = historyRows.filter((row) => {
      if (typeFilter === 'movie' && row?.media_type === 'tv') return false;
      if (typeFilter === 'tv' && row?.media_type && row.media_type !== 'tv') return false;
      if (isOwner && userFilter && String(row?.user_id ?? '') !== String(userFilter)) return false;
      if (!q) return true;
      const hay = [
        row?.title || '',
        row?.episode_title || '',
        episodeTag(row),
        isOwner ? (row?.username || '') : '',
        row?.client_name || '',
      ].join(' ').toLowerCase();
      return hay.includes(q);
    });
    return searchKey && found.key === searchKey ? mergeHistory(matching, found.rows) : matching;
  });

  const selectedViewerLabel = $derived(
    userFilter ? (userOptions.find((u) => u.id === String(userFilter))?.name || `${t('User')} #${userFilter}`) : ''
  );

  function formatHourClock(hour) {
    return `${pad2(((Number(hour) || 0) % 24 + 24) % 24)}:00`;
  }

  const hourlyBuckets = $derived.by(() => {
    const buckets = Array.from({ length: 24 }, (_, h) => ({
      hour: h,
      label: hourLabel(h, uiLocale()),
      clock: formatHourClock(h),
      plays: 0,
      watchedSec: 0,
    }));
    // The server counts hours in UTC.
    const offsetMin = -new Date().getTimezoneOffset();
    const raw = data?.hourly_activity;
    if (Array.isArray(raw)) {
      for (let i = 0; i < raw.length; i++) {
        const item = raw[i];
        if (typeof item === 'number') {
          if (i < 24) buckets[localHourFromUtc(i, offsetMin)].plays = Math.max(0, item);
        } else if (item && typeof item === 'object') {
          const h = Number(item.hour ?? i);
          if (Number.isInteger(h) && h >= 0 && h < 24) {
            const b = buckets[localHourFromUtc(h, offsetMin)];
            b.plays = Math.max(0, Number(item.plays ?? item.count ?? 0) || 0);
            b.watchedSec = Math.max(
              0,
              Number(item.watched_sec ?? item.watch_sec ?? (Number(item.hours) > 0 ? Number(item.hours) * 3600 : 0)) || 0
            );
          }
        }
      }
    }
    return buckets;
  });

  const hourlyMax = $derived.by(() => {
    let m = 0;
    for (const b of hourlyBuckets) {
      const score = b.watchedSec > 0 ? b.watchedSec : b.plays;
      if (score > m) m = score;
    }
    return m;
  });

  const hasHourlySignal = $derived(hourlyBuckets.some((b) => b.plays > 0 || b.watchedSec > 0));

  // Quietest 3-hour window for owner maintenance guidance.
  const quietMaintenanceInfo = $derived.by(() => {
    if (!isOwner || !hasHourlySignal) return null;
    let bestStart = 3;
    let bestScore = Infinity;
    for (let start = 0; start < 24; start++) {
      let sum = 0;
      for (let k = 0; k < 3; k++) {
        const b = hourlyBuckets[(start + k) % 24];
        sum += (b.watchedSec / 60) + b.plays * 10;
      }
      // Prefer overnight hours (02:00-06:00) on exact ties.
      const tieBias = start >= 2 && start <= 5 ? -0.01 : 0;
      if (sum + tieBias < bestScore) {
        bestScore = sum + tieBias;
        bestStart = start;
      }
    }
    const quietSet = new Set([bestStart, (bestStart + 1) % 24, (bestStart + 2) % 24]);
    const endHour = (bestStart + 3) % 24;
    return {
      quietSet,
      windowLabel: `${formatHourClock(bestStart)}–${formatHourClock(endHour)}`,
    };
  });

  const weekdayBuckets = $derived.by(() => {
    const raw = data?.weekday_activity;
    if (Array.isArray(raw) && raw.length > 0) {
      return raw.slice(0, 7).map((item, idx) => {
        if (typeof item === 'number') {
          return {
            idx,
            label: weekdayLabel(idx, uiLocale()),
            plays: Math.max(0, item),
            watchedSec: 0,
          };
        }
        const dayIdx = Number.isInteger(Number(item?.weekday ?? item?.day_index))
          ? Number(item?.weekday ?? item?.day_index)
          : idx;
        return {
          idx: dayIdx,
          label: weekdayLabel(dayIdx, uiLocale()),
          plays: Math.max(0, Number(item?.plays ?? item?.count ?? 0) || 0),
          watchedSec: Math.max(
            0,
            Number(item?.watched_sec ?? item?.watch_sec ?? (Number(item?.hours) > 0 ? Number(item.hours) * 3600 : 0)) || 0
          ),
        };
      });
    }
    return Array.from({ length: 7 }, (_, idx) => ({ idx, label: weekdayLabel(idx, uiLocale()), plays: 0, watchedSec: 0 }));
  });

  const weekdayMax = $derived.by(() => {
    let m = 0;
    for (const d of weekdayBuckets) {
      const score = d.watchedSec > 0 ? d.watchedSec : d.plays;
      if (score > m) m = score;
    }
    return m;
  });

  const recapSummary = $derived.by(() => {
    const rc = data?.recap && typeof data.recap === 'object' ? data.recap : {};
    const hours = rc.total_hours !== undefined && Number.isFinite(Number(rc.total_hours))
      ? Number(rc.total_hours)
      : totalWatchedSec / 3600;
    const compRate = rc.completion_rate_pct ?? rc.completion_rate;
    const completionPct = compRate !== undefined && Number.isFinite(Number(compRate))
      ? Math.min(100, Math.max(0, Math.round(Number(compRate))))
      : (totalPlays > 0 ? Math.min(100, Math.round((completedPlays / totalPlays) * 100)) : 0);

    const topMovieObj = typeof rc.top_movie === 'object' && rc.top_movie ? rc.top_movie : topMovies[0];
    const topMovieTitle = typeof rc.top_movie === 'string' && rc.top_movie
      ? rc.top_movie
      : (topMovieObj?.title || '');

    const topShowRaw = rc.top_show ?? rc.top_tv;
    const topShowObj = typeof topShowRaw === 'object' && topShowRaw ? topShowRaw : topTV[0];
    const topShowTitle = typeof topShowRaw === 'string' && topShowRaw
      ? topShowRaw
      : (topShowObj?.title || '');

    let favDay = t(String(rc.favorite_day || rc.peak_day || rc.favorite_watch_day || rc.peak_weekday || ''));
    if (!favDay && weekdayMax > 0) {
      const bestDay = [...weekdayBuckets].sort((a, b) => (b.watchedSec || b.plays) - (a.watchedSec || a.plays))[0];
      if (bestDay && (bestDay.plays > 0 || bestDay.watchedSec > 0)) favDay = bestDay.label;
    }

    // Taken from the local-time buckets: the recap's own peak hour is in UTC.
    let peakHourLbl = '';
    if (hourlyMax > 0) {
      const bestHr = [...hourlyBuckets].sort((a, b) => (b.watchedSec || b.plays) - (a.watchedSec || a.plays))[0];
      if (bestHr && (bestHr.plays > 0 || bestHr.watchedSec > 0)) peakHourLbl = bestHr.clock;
    }

    let computedStreak = 0;
    for (let i = dailyRows.length - 1; i >= 0; i--) {
      if (dailyRows[i].plays > 0 || dailyRows[i].watchedSec > 0) computedStreak++;
      else if (i < dailyRows.length - 1) break;
    }
    const streakDays = Number(rc.active_streak_days ?? rc.active_streak ?? rc.streak_days ?? rc.active_days ?? computedStreak) || 0;

    return {
      totalHours: hours,
      completionPct,
      topMovieTitle,
      topShowTitle,
      favDay,
      peakHourLbl,
      streakDays,
      hasData: Boolean(data?.recap) || totalPlays > 0 || totalWatchedSec > 0,
    };
  });
</script>

<div class="wst-wrap">
  <!-- Header & Admin Privacy Bar -->
  <header class="v-card wst-header">
    <div class="wst-head-left">
      {#if !isOwner && onBackToLibrary}
        <button type="button" class="crumb-back" onclick={() => onBackToLibrary?.()}>
          <ArrowLeft size={14} /> {t('Back to Library')}
        </button>
      {/if}
      <div>
        <p class="v-kicker">{isOwner ? t('WATCH ACTIVITY & ANALYTICS') : t('PERSONAL PLAYBACK SUMMARY')}</p>
        <h2>{isOwner ? t('Watch Statistics') : t('My Watch Activity')}</h2>
        <p class="wst-sub">
          {isOwner
            ? t('Live streams, playback delivery breakdown, top titles, and household watch history.')
            : t('Your live streams, watch time, most-watched titles, and recent playback history.')}
        </p>
      </div>
    </div>

    <div class="wst-head-controls">
      <div class="v-seg" role="group" aria-label={t('Time range')}>
        {#each RANGE_OPTIONS as opt (opt.days)}
          <button
            type="button"
            class:active={days === opt.days}
            aria-pressed={days === opt.days}
            onclick={() => { days = opt.days; }}
          >
            {opt.label}
          </button>
        {/each}
      </div>

      <button
        type="button"
        class="v-btn-ghost sm-b wst-ctl-btn"
        disabled={loading || refreshing}
        onclick={() => loadOverview({ quiet: false })}
        title={t('Refresh statistics')}
      >
        <RefreshCw size={14} class={loading || refreshing ? 'wst-spin' : ''} />
        <span>{t('Refresh')}</span>
      </button>

      {#if isOwner}
        <details class="wst-priv-details">
          <summary class="v-btn-ghost sm-b wst-ctl-btn">
            <ShieldCheck size={14} />
            <span>{t('Settings')}</span>
          </summary>
          <div class="wst-privacy-bar wst-priv-popover">
            <div class="wst-priv-toggle">
              <label class="wst-priv-lbl" for="watch-stats-collect-enabled">
                <ShieldCheck size={14} />
                <span>{t('Collect Watch Statistics')}</span>
              </label>
              <label class="v-switch">
                <input
                  id="watch-stats-collect-enabled"
                  name="watch_stats_collect_enabled"
                  type="checkbox"
                  checked={statsEnabled}
                  disabled={togglingEnabled}
                  aria-label={t('Collect Watch Statistics')}
                  onchange={(e) => setCollectionEnabled(e.currentTarget.checked)}
                />
                <span class="v-switch-track"></span>
              </label>
            </div>

            <button
              type="button"
              class="v-btn-danger sm-b wst-ctl-btn"
              disabled={clearingHistory}
              onclick={handleClearHistory}
            >
              <Trash2 size={13} />
              <span>{clearingHistory ? t('Clearing…') : t('Clear History')}</span>
            </button>
          </div>
        </details>
      {/if}
    </div>
  </header>

  {#if errorMsg}
    <div class="wst-alert coral" role="alert">
      <div class="wst-alert-txt">
        <AlertTriangle size={16} />
        <span>{errorMsg}</span>
      </div>
      <button type="button" class="v-btn-ghost sm-b" onclick={() => loadOverview({ quiet: false })}>
        {t('Retry')}
      </button>
    </div>
  {/if}

  {#if data && !statsEnabled}
    <section class="wst-paused-banner" role="status">
      <div class="wst-paused-copy">
        <span class="wst-paused-ic"><Pause size={17} /></span>
        <div>
          <strong>{t('Watch Statistics Collection Paused')}</strong>
          <p>
            {t('Historical playback logging is turned off for privacy. New playback sessions are not recorded to watch history while collection is paused.')}
          </p>
        </div>
      </div>
      {#if isOwner}
        <button
          type="button"
          class="v-btn sm-b wst-ctl-btn"
          disabled={togglingEnabled}
          onclick={() => setCollectionEnabled(true)}
        >
          <Play size={13} />
          <span>{togglingEnabled ? t('Enabling…') : t('Resume Collection')}</span>
        </button>
      {/if}
    </section>
  {/if}

  <!-- Live "Now Playing" Section -->
  <section class="v-card wst-section">
    <div class="wst-sec-head">
      <div class="wst-sec-title">
        <span class="wst-live-dot" class:active={activeStreams.length > 0}></span>
        <div>
          <p class="v-kicker">{t('REAL-TIME PLAYBACK')}</p>
          <h3>{t('Now Playing')}</h3>
        </div>
      </div>
      <span class="v-pill tnum" class:emerald={activeStreams.length > 0}>
        {activeStreams.length} {activeStreams.length === 1 ? t('Active Stream') : t('Active Streams')}
      </span>
    </div>

    {#if loading && !data}
      <p class="wst-empty-note">{t('Checking active streams…')}</p>
    {:else if activeStreams.length === 0}
      <div class="wst-idle-box">
        <Monitor size={18} />
        <span>{isOwner ? t('No active streams right now. Live playback cards appear here automatically.') : t('You have no active streams playing right now.')}</span>
      </div>
    {:else}
      <div class="wst-live-grid">
        {#each activeStreams as stream, idx (stream.stream_id || stream.id || idx)}
          {@const modeMeta = modeBadgeMeta(stream.play_mode || stream.mode)}
          {@const lan = isLanStream(stream)}
          {@const pct = streamProgressPct(stream)}
          {@const posSec = Number(stream.position_s ?? stream.watched_sec ?? 0)}
          {@const durSec = Number(stream.duration_s ?? 0)}
          {@const epCode = episodeTag(stream)}
          {@const sid = stream.stream_id || stream.id || ''}
          <article class="wst-stream-card">
            <div class="wst-stream-top">
              <div class="wst-poster">
                {#if stream.poster_url}
                  <img src={apiUrl(stream.poster_url)} alt={stream.title || ''} loading="lazy" />
                {:else}
                  <div class="wst-poster-ph">
                    {#if stream.media_type === 'tv' || epCode}<Tv size={20} />{:else}<Film size={20} />{/if}
                  </div>
                {/if}
              </div>

              <div class="wst-stream-info">
                <div class="wst-stream-title-row">
                  <strong class="wst-stream-title" title={formatItemHeadline(stream)}>
                    {stream.title || t('Untitled')}
                  </strong>
                  {#if stream.paused}
                    <span class="v-pill amber"><Pause size={10} /> {t('Paused')}</span>
                  {:else}
                    <span class="v-pill emerald"><Play size={10} /> {t('Playing')}</span>
                  {/if}
                </div>

                {#if epCode || stream.episode_title}
                  <p class="wst-stream-ep">
                    {#if epCode}<span class="tnum">{epCode}</span>{/if}
                    {#if epCode && stream.episode_title} · {/if}
                    {#if stream.episode_title}{stream.episode_title}{/if}
                  </p>
                {:else if Number(stream.year) > 0}
                  <p class="wst-stream-ep tnum">{stream.year}</p>
                {/if}

                <div class="wst-badges">
                  {#if stream.username}
                    <span class="wst-chip user"><User size={11} /> {stream.username}</span>
                  {/if}
                  <span class="wst-chip"><Monitor size={11} /> {stream.client_name || stream.client || t('Web Player')}</span>
                  <span class="v-pill {modeMeta.cls}">{modeMeta.label}</span>
                  <span class="wst-chip" class:lan={lan} class:remote={!lan}>
                    {#if lan}<Wifi size={11} /> {t('LAN')}{:else}<Globe size={11} /> {t('Remote')}{/if}
                  </span>
                  {#if stream.multi_ip || stream.multi_location}
                    <span
                      class="v-pill amber"
                      title={t('This account is streaming simultaneously from multiple network locations.')}
                    >
                      <AlertTriangle size={11} /> {t('Multi-Location')}
                    </span>
                  {/if}
                </div>
              </div>
            </div>

            <div class="wst-stream-foot">
              <div class="wst-prog-wrap">
                <div class="wst-prog-track" role="progressbar" aria-valuemin="0" aria-valuemax="100" aria-valuenow={pct}>
                  <span class="wst-prog-fill" class:paused={Boolean(stream.paused)} style="width: {pct}%"></span>
                </div>
                <div class="wst-prog-meta tnum">
                  <span>{formatClock(posSec)}{#if durSec > 0} / {formatClock(durSec)}{/if}</span>
                  {#if durSec > 0}<span>{pct}%</span>{/if}
                </div>
              </div>

              {#if isOwner && sid}
                <button
                  type="button"
                  class="v-btn-danger sm-b wst-stop-btn"
                  disabled={stoppingStreamId === sid}
                  onclick={() => handleStopStream(stream)}
                >
                  <Square size={11} />
                  <span>{stoppingStreamId === sid ? t('Stopping…') : t('Stop Stream')}</span>
                </button>
              {/if}
            </div>
          </article>
        {/each}
      </div>
    {/if}
  </section>

  <!-- KPI Strip -->
  <section class="wst-kpi-grid" aria-label={t('Key playback metrics')}>
    <div class="v-card wst-kpi">
      <div class="wst-kpi-top">
        <span class="wst-kpi-lbl">{t('Total Plays')}</span>
        <span class="wst-kpi-ic indigo"><Play size={15} /></span>
      </div>
      <strong class="wst-kpi-val tnum">{totalPlays.toLocaleString()}</strong>
      <span class="wst-kpi-hint">{t('Last')} {days} {t('days')}</span>
    </div>

    <div class="v-card wst-kpi">
      <div class="wst-kpi-top">
        <span class="wst-kpi-lbl">{t('Watch Time')}</span>
        <span class="wst-kpi-ic cyan"><Clock size={15} /></span>
      </div>
      <strong class="wst-kpi-val tnum">{formatWatchTime(totalWatchedSec)}</strong>
      <span class="wst-kpi-hint">{fmtNum(totalWatchedSec / 3600, 1)} {t('hours total')}</span>
    </div>

    {#if isOwner}
      <div class="v-card wst-kpi">
        <div class="wst-kpi-top">
          <span class="wst-kpi-lbl">{t('Unique Viewers')}</span>
          <span class="wst-kpi-ic amber"><Users size={15} /></span>
        </div>
        <strong class="wst-kpi-val tnum">{uniqueViewers.toLocaleString()}</strong>
        <span class="wst-kpi-hint">{userFilter ? t('Filtered viewer') : t('Active accounts')}</span>
      </div>
    {:else}
      <div class="v-card wst-kpi">
        <div class="wst-kpi-top">
          <span class="wst-kpi-lbl">{t('Completed Plays')}</span>
          <span class="wst-kpi-ic emerald"><CheckCircle2 size={15} /></span>
        </div>
        <strong class="wst-kpi-val tnum">{completedPlays.toLocaleString()}</strong>
        <span class="wst-kpi-hint">{t('Watched to completion')}</span>
      </div>
    {/if}

    <div class="v-card wst-kpi">
      <div class="wst-kpi-top">
        <span class="wst-kpi-lbl">{t('Direct Play %')}</span>
        <span class="wst-kpi-ic emerald"><Zap size={15} /></span>
      </div>
      <strong class="wst-kpi-val tnum">{Math.round(directPlayPct)}%</strong>
      <span class="wst-kpi-hint">{t('Zero-transcode native playback')}</span>
    </div>
  </section>

  <!-- Watch Recap Summary Card -->
  {#if recapSummary.hasData}
    <section class="v-card wst-recap-card" aria-label={t('Watch Recap Summary')}>
      <div class="wst-recap-head">
        <div class="wst-recap-title">
          <span class="wst-recap-ic"><Sparkles size={16} /></span>
          <div>
            <p class="v-kicker">{t('WATCH RECAP HIGHLIGHTS')}</p>
            <h3>{isOwner ? t('Household Watch Recap') : t('Your Watch Recap')}</h3>
          </div>
        </div>
        {#if recapSummary.streakDays > 0}
          <span class="wst-streak-pill tnum">
            <Flame size={14} /> {recapSummary.streakDays} {recapSummary.streakDays === 1 ? t('Day Streak') : t('Day Active Streak')}
          </span>
        {/if}
      </div>

      <div class="wst-recap-grid">
        <div class="wst-recap-tile">
          <span class="wst-recap-lbl"><Clock size={12} /> {t('Total Hours')}</span>
          <strong class="tnum">{fmtNum(recapSummary.totalHours, 1)}h</strong>
        </div>

        <div class="wst-recap-tile">
          <span class="wst-recap-lbl"><CheckCircle2 size={12} /> {t('Completion Rate')}</span>
          <strong class="tnum">{recapSummary.completionPct}%</strong>
        </div>

        <div class="wst-recap-tile">
          <span class="wst-recap-lbl"><Film size={12} /> {t('Top Movie')}</span>
          <strong title={recapSummary.topMovieTitle || t('None yet')}>{recapSummary.topMovieTitle || '—'}</strong>
        </div>

        <div class="wst-recap-tile">
          <span class="wst-recap-lbl"><Tv size={12} /> {t('Top Show')}</span>
          <strong title={recapSummary.topShowTitle || t('None yet')}>{recapSummary.topShowTitle || '—'}</strong>
        </div>

        <div class="wst-recap-tile">
          <span class="wst-recap-lbl"><Calendar size={12} /> {t('Favorite Day & Peak Hour')}</span>
          <strong class="tnum">
            {#if recapSummary.favDay || recapSummary.peakHourLbl}
              {[recapSummary.favDay, recapSummary.peakHourLbl].filter(Boolean).join(' · ')}
            {:else}
              —
            {/if}
          </strong>
        </div>

        <div class="wst-recap-tile">
          <span class="wst-recap-lbl"><Trophy size={12} /> {t('Active Streak')}</span>
          <strong class="tnum">{recapSummary.streakDays} {recapSummary.streakDays === 1 ? t('day') : t('days')}</strong>
        </div>
      </div>
    </section>
  {/if}

  <!-- Daily Activity Pure-SVG Bar Chart + Playback Mode Breakdown -->
  <div class="wst-analytics-grid">
    <section class="v-card wst-section wst-chart-card">
      <div class="wst-sec-head">
        <div>
          <p class="v-kicker">{t('DAILY PLAYBACK TREND')}</p>
          <h3>{t('Daily Activity')}</h3>
        </div>
        <div class="v-seg" role="tablist" aria-label={t('Daily chart metric')}>
          <button
            type="button"
            role="tab"
            class:active={chartMetric === 'plays'}
            aria-selected={chartMetric === 'plays'}
            onclick={() => { chartMetric = 'plays'; }}
          >
            {t('Plays')}
          </button>
          <button
            type="button"
            role="tab"
            class:active={chartMetric === 'hours'}
            aria-selected={chartMetric === 'hours'}
            onclick={() => { chartMetric = 'hours'; }}
          >
            {t('Hours Watched')}
          </button>
        </div>
      </div>

      {#if dailyRows.length === 0}
        <div class="wst-idle-box">
          <Activity size={18} />
          <span>{t('No daily playback activity recorded for this range yet.')}</span>
        </div>
      {:else}
        {@const colW = 24}
        {@const plotH = 150}
        {@const svgW = Math.max(1, dailyRows.length * colW)}
        {@const activeRow = hoveredBar >= 0 && hoveredBar < dailyRows.length ? dailyRows[hoveredBar] : null}
        {@const tipLeftPct = hoveredBar >= 0 ? Math.min(88, Math.max(12, ((hoveredBar + 0.5) / dailyRows.length) * 100)) : 50}
        <div class="wst-chart-shell">
          <div class="wst-y-axis tnum" aria-hidden="true">
            <span>{chartMetric === 'hours' ? `${fmtNum(chartMax, chartMax < 5 ? 1 : 0)}h` : chartMax}</span>
            <span>{chartMetric === 'hours' ? `${fmtNum(chartMax / 2, 1)}h` : Math.round(chartMax / 2)}</span>
            <span>0</span>
          </div>

          <div class="wst-plot-col">
            <div class="wst-plot-box">
              {#if activeRow}
                <div class="wst-tooltip" style="left: {tipLeftPct}%;">
                  <strong>{activeRow.shortDate || activeRow.date}</strong>
                  <span class="tnum">
                    {activeRow.plays} {activeRow.plays === 1 ? t('play') : t('plays')} · {formatWatchTime(activeRow.watchedSec)}
                  </span>
                </div>
              {/if}

              <svg
                class="wst-svg"
                viewBox="0 0 {svgW} {plotH}"
                preserveAspectRatio="none"
                aria-hidden="true"
              >
                <defs>
                  <linearGradient id="wst-bar-grad" x1="0" y1="0" x2="0" y2="1">
                    <stop offset="0%" stop-color="#818cf8" stop-opacity="0.96" />
                    <stop offset="100%" stop-color="#4f46e5" stop-opacity="0.62" />
                  </linearGradient>
                  <linearGradient id="wst-bar-grad-hi" x1="0" y1="0" x2="0" y2="1">
                    <stop offset="0%" stop-color="#38bdf8" stop-opacity="1" />
                    <stop offset="100%" stop-color="#6366f1" stop-opacity="0.88" />
                  </linearGradient>
                </defs>

                <line x1="0" y1="1" x2={svgW} y2="1" class="wst-grid-line" />
                <line x1="0" y1={plotH / 2} x2={svgW} y2={plotH / 2} class="wst-grid-line" />
                <line x1="0" y1={plotH - 1} x2={svgW} y2={plotH - 1} class="wst-axis-line" />

                {#each dailyRows as row, i (row.date || i)}
                  {@const val = chartMetric === 'hours' ? row.hours : row.plays}
                  {@const ratio = chartMax > 0 ? Math.min(1, val / chartMax) : 0}
                  {@const barH = val > 0 ? Math.max(4, ratio * (plotH - 8)) : 0}
                  {@const barPad = dailyRows.length > 45 ? 3 : 4.5}
                  {@const bx = i * colW + barPad}
                  {@const bw = Math.max(4, colW - barPad * 2)}
                  {@const by = plotH - barH}
                  {#if hoveredBar === i}
                    <rect x={i * colW} y="0" width={colW} height={plotH} class="wst-col-glow" />
                  {/if}
                  {#if barH > 0}
                    <rect
                      x={bx}
                      y={by}
                      width={bw}
                      height={barH}
                      rx="3"
                      fill={hoveredBar === i ? 'url(#wst-bar-grad-hi)' : 'url(#wst-bar-grad)'}
                    />
                  {/if}
                {/each}
              </svg>

              <div
                class="wst-hit-grid"
                style="grid-template-columns: repeat({dailyRows.length}, minmax(0, 1fr));"
              >
                {#each dailyRows as row, i (row.date || i)}
                  <button
                    type="button"
                    class="wst-bar-hit"
                    aria-label={`${row.shortDate || row.date}: ${row.plays} ${t('plays')}, ${formatWatchTime(row.watchedSec)}`}
                    onmouseenter={() => { hoveredBar = i; }}
                    onmouseleave={() => { if (hoveredBar === i) hoveredBar = -1; }}
                    onfocus={() => { hoveredBar = i; }}
                    onblur={() => { if (hoveredBar === i) hoveredBar = -1; }}
                  ></button>
                {/each}
              </div>
            </div>

            <div
              class="wst-x-axis tnum"
              style="grid-template-columns: repeat({dailyRows.length}, minmax(0, 1fr));"
              aria-hidden="true"
            >
              {#each dailyRows as row, i (row.date || i)}
                <span>
                  {#if i % labelStep === 0 || i === dailyRows.length - 1}
                    {row.shortDate}
                  {/if}
                </span>
              {/each}
            </div>
          </div>
        </div>
      {/if}
    </section>

    <section class="v-card wst-section wst-modes-card">
      <div class="wst-sec-head">
        <div>
          <p class="v-kicker">{t('DELIVERY EFFICIENCY')}</p>
          <h3>{t('Playback Modes')}</h3>
        </div>
        <span class="v-pill tnum">{totalModeCount} {t('Sessions')}</span>
      </div>

      <div class="wst-stack-bar" role="img" aria-label={t('Playback mode distribution')}>
        {#if totalModeCount === 0}
          <span class="wst-stack-empty"></span>
        {:else}
          {#each modeSegments as seg (seg.key)}
            {#if seg.count > 0}
              <span
                class="wst-stack-seg {seg.cls}"
                style="width: {seg.pct}%"
                title="{seg.label}: {seg.count} ({Math.round(seg.pct)}%)"
              ></span>
            {/if}
          {/each}
        {/if}
      </div>

      <div class="wst-mode-legend">
        {#each modeSegments as seg (seg.key)}
          <div class="wst-mode-row">
            <div class="wst-mode-name">
              <span class="wst-mode-dot {seg.cls}"></span>
              <span>{seg.label}</span>
            </div>
            <div class="wst-mode-nums tnum">
              <strong>{seg.count.toLocaleString()}</strong>
              <span>{Math.round(seg.pct)}%</span>
            </div>
          </div>
        {/each}
      </div>
    </section>
  </div>

  <!-- 24-Hour & 7-Day Peak Activity Heatmap -->
  {#if data && (Array.isArray(data.hourly_activity) || Array.isArray(data.weekday_activity) || totalPlays > 0)}
    <section class="v-card wst-section wst-heatmap-card" aria-label={t('Peak activity rhythms')}>
      <div class="wst-sec-head">
        <div>
          <p class="v-kicker">{t('PEAK VIEWING RHYTHMS')}</p>
          <h3>{t('24-Hour & 7-Day Activity Heatmap')}</h3>
        </div>
        {#if quietMaintenanceInfo}
          <span class="wst-maint-pill tnum" title={t('Lowest-activity window recommended for updates, backups, or library scans')}>
            <Wrench size={13} />
            {t('Quietest Maintenance Hours')}: <strong>{quietMaintenanceInfo.windowLabel}</strong>
          </span>
        {/if}
      </div>

      <div class="wst-heat-block">
        <div class="wst-heat-lbl-row">
          <span class="wst-heat-sub">{t('Hour of Day (00:00 – 23:00)')}</span>
          {#if isOwner && quietMaintenanceInfo}
            <span class="wst-quiet-legend"><span class="q-dot"></span> {t('Quietest maintenance window')}</span>
          {/if}
        </div>
        <div class="wst-hour-strip">
          {#each hourlyBuckets as hb (hb.hour)}
            {@const rawVal = hb.watchedSec > 0 ? hb.watchedSec : hb.plays}
            {@const intensity = hourlyMax > 0 ? Math.min(1, rawVal / hourlyMax) : 0}
            {@const isQuiet = Boolean(quietMaintenanceInfo?.quietSet?.has(hb.hour))}
            <div
              class="wst-hour-cell"
              class:quiet={isQuiet}
              class:active-cell={rawVal > 0}
              style="--heat-alpha: {(rawVal > 0 ? 0.18 + intensity * 0.78 : 0.05).toFixed(2)};"
              title={`${hb.clock}: ${hb.plays} ${hb.plays === 1 ? t('play') : t('plays')}${hb.watchedSec > 0 ? ` · ${formatWatchTime(hb.watchedSec)}` : ''}${isQuiet ? ` (${t('Quietest maintenance hour')})` : ''}`}
            >
              <span class="wst-hour-bar"></span>
              <small class="tnum">{hb.hour % 3 === 0 ? hb.label : ''}</small>
            </div>
          {/each}
        </div>
      </div>

      <div class="wst-heat-block">
        <span class="wst-heat-sub">{t('Day of Week')}</span>
        <div class="wst-weekday-grid">
          {#each weekdayBuckets as wb, i (`${wb.label}:${i}`)}
            {@const rawVal = wb.watchedSec > 0 ? wb.watchedSec : wb.plays}
            {@const intensity = weekdayMax > 0 ? Math.min(1, rawVal / weekdayMax) : 0}
            <div
              class="wst-day-tile"
              style="--day-alpha: {(rawVal > 0 ? 0.16 + intensity * 0.72 : 0.05).toFixed(2)};"
              title={`${wb.label}: ${wb.plays} ${wb.plays === 1 ? t('play') : t('plays')}${wb.watchedSec > 0 ? ` · ${formatWatchTime(wb.watchedSec)}` : ''}`}
            >
              <strong>{wb.label}</strong>
              <span class="tnum">
                {wb.plays} {wb.plays === 1 ? t('play') : t('plays')}
                {#if wb.watchedSec > 0} · {formatWatchTime(wb.watchedSec)}{/if}
              </span>
            </div>
          {/each}
        </div>
      </div>
    </section>
  {/if}

  <!-- Leaderboards Grid -->
  <section class="wst-leaders-grid" aria-label={t('Most watched leaderboards')}>
    <div class="v-card wst-section">
      <div class="wst-sec-head">
        <div>
          <p class="v-kicker">{t('TOP FILMS')}</p>
          <h3>{t('Most Watched Movies')}</h3>
        </div>
        <Film size={16} class="c-ic" />
      </div>

      {#if topMovies.length === 0}
        <p class="wst-empty-note">{t('No movie plays recorded in this window.')}</p>
      {:else}
        <ol class="wst-leader-list">
          {#each topMovies as item, idx (`movie:${item.title_id || ''}:${item.title || idx}`)}
            <li class="wst-leader-item">
              <span class="wst-rank tnum">{idx + 1}</span>
              <div class="wst-mini-poster">
                {#if item.poster_url}
                  <img src={apiUrl(item.poster_url)} alt={item.title || ''} loading="lazy" />
                {:else}
                  <div class="wst-mini-ph"><Film size={14} /></div>
                {/if}
              </div>
              <div class="wst-leader-meta">
                <strong title={item.title || ''}>
                  {item.title || t('Untitled')}
                  {#if Number(item.year) > 0}<span class="wst-yr tnum">({item.year})</span>{/if}
                </strong>
                <span class="tnum">
                  {Number(item.plays ?? item.count ?? 0).toLocaleString()} {Number(item.plays ?? item.count ?? 0) === 1 ? t('play') : t('plays')}
                  · {formatWatchTime(item.watched_sec ?? item.watch_sec ?? 0)}
                </span>
              </div>
            </li>
          {/each}
        </ol>
      {/if}
    </div>

    <div class="v-card wst-section">
      <div class="wst-sec-head">
        <div>
          <p class="v-kicker">{t('TOP SHOWS')}</p>
          <h3>{t('Most Watched TV Series')}</h3>
        </div>
        <Tv size={16} class="c-ic" />
      </div>

      {#if topTV.length === 0}
        <p class="wst-empty-note">{t('No TV episode plays recorded in this window.')}</p>
      {:else}
        <ol class="wst-leader-list">
          {#each topTV as item, idx (`tv:${item.title_id || ''}:${item.title || idx}`)}
            <li class="wst-leader-item">
              <span class="wst-rank tnum">{idx + 1}</span>
              <div class="wst-mini-poster">
                {#if item.poster_url}
                  <img src={apiUrl(item.poster_url)} alt={item.title || ''} loading="lazy" />
                {:else}
                  <div class="wst-mini-ph"><Tv size={14} /></div>
                {/if}
              </div>
              <div class="wst-leader-meta">
                <strong title={item.title || ''}>{item.title || t('Untitled')}</strong>
                <span class="tnum">
                  {Number(item.plays ?? item.count ?? 0).toLocaleString()} {Number(item.plays ?? item.count ?? 0) === 1 ? t('play') : t('plays')}
                  · {formatWatchTime(item.watched_sec ?? item.watch_sec ?? 0)}
                </span>
              </div>
            </li>
          {/each}
        </ol>
      {/if}
    </div>

    {#if isOwner && topUsers.length > 0}
      <div class="v-card wst-section">
        <div class="wst-sec-head">
          <div>
            <p class="v-kicker">{t('HOUSEHOLD ACTIVITY')}</p>
            <h3>{t('Top Viewers')}</h3>
          </div>
          <Users size={16} class="c-ic" />
        </div>

        <div class="wst-leader-list">
          {#each topUsers as u, idx (`user:${u.user_id ?? idx}`)}
            {@const uid = String(u.user_id ?? u.id ?? '')}
            {@const isSelected = Boolean(uid) && String(userFilter) === uid}
            <button
              type="button"
              class="wst-user-btn"
              class:active={isSelected}
              aria-pressed={isSelected}
              onclick={() => toggleUserFilter(uid)}
              title={isSelected ? t('Click to clear viewer filter') : t('Click to filter watch history by this viewer')}
            >
              <span class="wst-rank tnum">{idx + 1}</span>
              <span class="wst-avatar">{String(u.username || '?').slice(0, 1).toUpperCase()}</span>
              <div class="wst-leader-meta">
                <strong>{u.username || `${t('User')} #${uid}`}</strong>
                <span class="tnum">
                  {Number(u.plays ?? u.count ?? 0).toLocaleString()} {Number(u.plays ?? u.count ?? 0) === 1 ? t('play') : t('plays')}
                  · {formatWatchTime(u.watched_sec ?? u.watch_sec ?? 0)}
                </span>
              </div>
              {#if isSelected}
                <span class="v-pill indigo">{t('Filtered')}</span>
              {/if}
            </button>
          {/each}
        </div>
      </div>
    {/if}
  </section>

  <!-- Watch History Table -->
  <section class="v-card wst-section">
    <div class="wst-history-head">
      <div>
        <p class="v-kicker">{t('SESSION LOG')}</p>
        <h3>{t('Watch History')}</h3>
      </div>

      <div class="wst-history-filters">
        {#if isOwner}
          <select
            id="watch-stats-user-filter"
            name="watch_stats_user_filter"
            class="v-input wst-user-sel"
            aria-label={t('Filter by viewer')}
            bind:value={userFilter}
          >
            <option value="">{t('All Viewers')}</option>
            {#each userOptions as u (u.id)}
              <option value={u.id}>{u.name}</option>
            {/each}
          </select>
        {/if}

        <div class="v-seg" role="group" aria-label={t('Filter by media type')}>
          <button
            type="button"
            class:active={typeFilter === ''}
            aria-pressed={typeFilter === ''}
            onclick={() => { typeFilter = ''; }}
          >
            {t('All')}
          </button>
          <button
            type="button"
            class:active={typeFilter === 'movie'}
            aria-pressed={typeFilter === 'movie'}
            onclick={() => { typeFilter = 'movie'; }}
          >
            <Film size={12} /> {t('Movies')}
          </button>
          <button
            type="button"
            class:active={typeFilter === 'tv'}
            aria-pressed={typeFilter === 'tv'}
            onclick={() => { typeFilter = 'tv'; }}
          >
            <Tv size={12} /> {t('TV')}
          </button>
        </div>

        <div class="wst-search-box">
          <Search size={14} class="wst-search-ic" />
          <input
            id="watch-stats-history-search"
            name="watch_stats_history_search"
            class="v-input wst-search-in"
            type="search"
            aria-label={t('Search watch history')}
            placeholder={t('Search history…')}
            bind:value={searchQuery}
          />
          {#if searchQuery}
            <button
              type="button"
              class="wst-search-clear"
              aria-label={t('Clear search')}
              onclick={() => { searchQuery = ''; }}
            >
              <X size={13} />
            </button>
          {/if}
        </div>
      </div>
    </div>

    {#if isOwner && selectedViewerLabel}
      <div class="wst-active-filter">
        <span>{t('Showing activity for')} <strong>{selectedViewerLabel}</strong></span>
        <button type="button" class="v-btn-ghost sm-b" onclick={() => { userFilter = ''; }}>
          <X size={12} /> {t('Clear Filter')}
        </button>
      </div>
    {/if}

    {#if loading && !data}
      <p class="wst-empty-note">{t('Loading watch history…')}</p>
    {:else if filteredHistory.length === 0}
      <div class="wst-idle-box">
        <Layers size={18} />
        <span>
          {searchPending
            ? t('Searching…')
            : searchKey && found.failed
            ? t('Unable to load watch statistics')
            : searchQuery || userFilter || typeFilter
            ? t('No watch history entries match your active filters.')
            : t('No playback sessions recorded in this time window yet.')}
        </span>
      </div>
    {:else}
      <div class="wst-table-wrap">
        <table class="wst-table">
          <thead>
            <tr>
              <th>{t('Date / Time')}</th>
              {#if isOwner}<th>{t('Viewer')}</th>{/if}
              <th>{t('Title')}</th>
              <th>{t('Mode')}</th>
              <th>{t('Watched')}</th>
              <th>{t('Completion')}</th>
            </tr>
          </thead>
          <tbody>
            {#each filteredHistory as row, idx (row.id || row.session_key || `${row.updated_at || ''}:${idx}`)}
              {@const modeMeta = modeBadgeMeta(row.play_mode || row.mode)}
              {@const pct = historyCompletionPct(row)}
              {@const done = Boolean(row.completed) || pct >= 95}
              {@const epCode = episodeTag(row)}
              <tr>
                <td class="tnum wst-td-date">{formatDateTime(row.updated_at || row.started_at)}</td>
                {#if isOwner}
                  <td>
                    <span class="wst-chip user">
                      <User size={11} />
                      {row.username || `${t('User')} #${row.user_id || '?'}`}
                    </span>
                  </td>
                {/if}
                <td class="wst-td-title">
                  <div class="wst-hist-title-cell">
                    <div class="wst-mini-poster sm">
                      {#if row.poster_url}
                        <img src={apiUrl(row.poster_url)} alt="" loading="lazy" />
                      {:else}
                        <div class="wst-mini-ph">
                          {#if row.media_type === 'tv' || epCode}<Tv size={12} />{:else}<Film size={12} />{/if}
                        </div>
                      {/if}
                    </div>
                    <div class="wst-hist-copy">
                      <strong>{row.title || row.rel_path || t('Untitled')}</strong>
                      {#if epCode || row.episode_title}
                        <span>
                          {#if epCode}<span class="tnum">{epCode}</span>{/if}
                          {#if epCode && row.episode_title} — {/if}
                          {#if row.episode_title}{row.episode_title}{/if}
                        </span>
                      {:else if Number(row.year) > 0}
                        <span class="tnum">{row.year}</span>
                      {/if}
                    </div>
                  </div>
                </td>
                <td>
                  <span class="v-pill {modeMeta.cls}">{modeMeta.label}</span>
                </td>
                <td class="tnum wst-td-dur">{formatWatchTime(row.watched_sec ?? row.position_s ?? 0)}</td>
                <td class="wst-td-comp">
                  {#if done}
                    <span class="wst-done-pill"><CheckCircle2 size={13} /> {t('Completed')}</span>
                  {:else}
                    <div class="wst-comp-cell tnum">
                      <div class="wst-mini-bar"><span style="width: {pct}%"></span></div>
                      <span>{pct}%</span>
                    </div>
                  {/if}
                </td>
              </tr>
            {/each}
          </tbody>
        </table>
      </div>
    {/if}
  </section>
</div>

{#if isOwner && stopTargetStream}
  {@const targetViewer = stopTargetStream.username || t('viewer')}
  <div
    class="wst-modal-backdrop"
    use:portal
    role="presentation"
    onclick={(e) => { if (e.target === e.currentTarget) closeStopDialog(); }}
  >
    <div
      bind:this={stopDialogEl}
      class="wst-stop-dialog"
      role="dialog"
      aria-modal="true"
      aria-labelledby="stop-stream-dialog-title"
      tabindex="-1"
      use:trapFocus
    >
      <div class="wst-stop-head">
        <div>
          <p class="v-kicker">{t('OWNER STREAM CONTROL')}</p>
          <h3 id="stop-stream-dialog-title">{t('Stop Stream & Send Message')}</h3>
        </div>
        <button type="button" class="v-btn-ghost sm-b" aria-label={t('Close')} onclick={closeStopDialog}>
          <X size={15} />
        </button>
      </div>

      <p class="wst-stop-copy">
        {t('End active playback immediately for')} <strong>{targetViewer}</strong>
        ({formatItemHeadline(stopTargetStream)}). {t('Your message appears immediately on the viewer’s screen.')}
      </p>

      <form class="wst-stop-form" onsubmit={confirmStopStreamWithMessage}>
        <div class="wst-stop-chips" role="group" aria-label={t('Quick message presets')}>
          {#each STOP_MESSAGE_CHIPS as chip (chip)}
            <button
              type="button"
              class="wst-msg-chip"
              class:active={stopStreamMessage === t(chip)}
              aria-pressed={stopStreamMessage === t(chip)}
              onclick={() => { stopStreamMessage = stopStreamMessage === t(chip) ? '' : t(chip); }}
            >
              {t(chip)}
            </button>
          {/each}
        </div>

        <label class="wst-msg-field" for="stop-stream-message">
          <span>{t('Custom Message (Optional)')}</span>
          <input
            id="stop-stream-message"
            name="stop_stream_message"
            class="v-input"
            type="text"
            maxlength="280"
            placeholder={t('e.g. Server maintenance starting in 2 minutes — back shortly!')}
            bind:value={stopStreamMessage}
          />
        </label>

        <div class="wst-stop-actions">
          <button type="button" class="v-btn-ghost sm-b" disabled={Boolean(stoppingStreamId)} onclick={closeStopDialog}>
            {t('Cancel')}
          </button>
          <button type="submit" class="v-btn-danger sm-b" disabled={Boolean(stoppingStreamId)}>
            <Square size={12} />
            <span>{stoppingStreamId ? t('Stopping…') : t('Stop Stream')}</span>
          </button>
        </div>
      </form>
    </div>
  </div>
{/if}

<style>
  .wst-wrap {
    display: flex;
    flex-direction: column;
    gap: 18px;
    width: 100%;
    min-width: 0;
  }

  .wst-header {
    display: flex;
    justify-content: space-between;
    align-items: flex-start;
    gap: 16px;
    flex-wrap: wrap;
  }
  .wst-head-left {
    display: flex;
    flex-direction: column;
    align-items: flex-start;
    gap: 10px;
    min-width: 0;
  }
  .wst-head-left h2 {
    margin: 0;
    font-size: 1.32rem;
    font-weight: 700;
    color: #f8fafc;
  }
  .wst-sub {
    margin: 4px 0 0;
    font-size: 0.85rem;
    color: var(--muted);
    max-width: 62ch;
  }
  .wst-head-controls {
    display: flex;
    align-items: center;
    gap: 10px;
    flex-wrap: wrap;
  }
  .wst-ctl-btn {
    min-height: 40px;
    padding: 0 13px;
  }

  .wst-privacy-bar {
    display: flex;
    align-items: center;
    gap: 10px;
    flex-wrap: wrap;
    padding-left: 10px;
    border-left: 1px solid var(--stroke);
  }
  .wst-priv-toggle {
    display: inline-flex;
    align-items: center;
    gap: 10px;
    min-height: 40px;
    padding: 4px 12px;
    border-radius: 10px;
    background: rgba(15, 23, 42, 0.65);
    border: 1px solid var(--stroke);
  }
  .wst-priv-lbl {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    font-size: 0.8rem;
    font-weight: 600;
    color: #e2e8f0;
    cursor: pointer;
  }

  :global(.wst-spin) {
    animation: wst-rot 0.85s linear infinite;
  }
  @keyframes wst-rot {
    to { transform: rotate(360deg); }
  }

  .wst-alert {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 12px;
    flex-wrap: wrap;
    padding: 12px 16px;
    border-radius: 12px;
    font-size: 0.84rem;
    font-weight: 600;
  }
  .wst-alert.coral {
    background: var(--coral-soft);
    border: 1px solid rgba(239, 68, 68, 0.36);
    color: #fca5a5;
  }
  .wst-alert-txt {
    display: inline-flex;
    align-items: center;
    gap: 9px;
  }

  .wst-paused-banner {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 14px;
    flex-wrap: wrap;
    padding: 15px 18px;
    border-radius: 13px;
    background: linear-gradient(135deg, rgba(245, 158, 11, 0.13), rgba(15, 23, 42, 0.82));
    border: 1px solid rgba(245, 158, 11, 0.4);
  }
  .wst-paused-copy {
    display: flex;
    align-items: flex-start;
    gap: 12px;
    min-width: 0;
    flex: 1;
  }
  .wst-paused-ic {
    width: 34px;
    height: 34px;
    border-radius: 10px;
    flex-shrink: 0;
    display: grid;
    place-items: center;
    background: rgba(245, 158, 11, 0.2);
    color: #fbbf24;
  }
  .wst-paused-copy strong {
    display: block;
    font-size: 0.92rem;
    color: #fef3c7;
  }
  .wst-paused-copy p {
    margin: 3px 0 0;
    font-size: 0.82rem;
    color: #cbd5e1;
    line-height: 1.45;
  }

  .wst-section {
    display: flex;
    flex-direction: column;
    gap: 14px;
  }
  .wst-sec-head {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 12px;
    flex-wrap: wrap;
  }
  .wst-sec-head h3,
  .wst-history-head h3 {
    margin: 0;
    font-size: 1.05rem;
    font-weight: 700;
    color: #f8fafc;
  }
  .wst-sec-title {
    display: flex;
    align-items: center;
    gap: 11px;
  }
  .wst-live-dot {
    width: 10px;
    height: 10px;
    border-radius: 50%;
    background: #475569;
    flex-shrink: 0;
  }
  .wst-live-dot.active {
    background: #22c55e;
    box-shadow: 0 0 0 4px rgba(34, 197, 94, 0.2);
  }

  .wst-empty-note {
    margin: 0;
    font-size: 0.84rem;
    color: var(--muted);
  }
  .wst-idle-box {
    display: flex;
    align-items: center;
    gap: 10px;
    padding: 16px;
    border-radius: 11px;
    background: rgba(15, 23, 42, 0.55);
    border: 1px dashed rgba(148, 163, 184, 0.22);
    color: var(--muted);
    font-size: 0.84rem;
  }

  .wst-live-grid {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(min(300px, 100%), 1fr));
    gap: 14px;
  }
  .wst-stream-card {
    display: flex;
    flex-direction: column;
    justify-content: space-between;
    gap: 13px;
    padding: 14px;
    border-radius: 12px;
    background: linear-gradient(155deg, rgba(15, 23, 42, 0.88), rgba(17, 24, 39, 0.72));
    border: 1px solid rgba(99, 102, 241, 0.22);
    box-shadow: 0 8px 24px rgba(0, 0, 0, 0.28);
    min-width: 0;
  }
  .wst-stream-top {
    display: flex;
    align-items: flex-start;
    gap: 12px;
    min-width: 0;
  }
  .wst-poster {
    width: 54px;
    height: 80px;
    border-radius: 8px;
    overflow: hidden;
    flex-shrink: 0;
    background: #1e293b;
    border: 1px solid rgba(148, 163, 184, 0.16);
  }
  .wst-poster img {
    width: 100%;
    height: 100%;
    object-fit: cover;
    display: block;
  }
  .wst-poster-ph {
    width: 100%;
    height: 100%;
    display: grid;
    place-items: center;
    color: #64748b;
  }
  .wst-stream-info {
    flex: 1;
    min-width: 0;
    display: flex;
    flex-direction: column;
    gap: 6px;
  }
  .wst-stream-title-row {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 8px;
  }
  .wst-stream-title {
    font-size: 0.92rem;
    font-weight: 700;
    color: #f8fafc;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .wst-stream-ep {
    margin: 0;
    font-size: 0.78rem;
    color: #94a3b8;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .wst-badges {
    display: flex;
    align-items: center;
    gap: 6px;
    flex-wrap: wrap;
    margin-top: 2px;
  }
  .wst-chip {
    display: inline-flex;
    align-items: center;
    gap: 4px;
    padding: 3px 8px;
    border-radius: 999px;
    font-size: 0.71rem;
    font-weight: 600;
    background: rgba(30, 41, 59, 0.85);
    color: #cbd5e1;
    border: 1px solid rgba(148, 163, 184, 0.22);
    white-space: nowrap;
  }
  .wst-chip.user {
    color: #c7d2fe;
    border-color: rgba(129, 140, 248, 0.35);
    background: rgba(99, 102, 241, 0.14);
  }
  .wst-chip.lan {
    color: #6ee7b7;
    border-color: rgba(16, 185, 129, 0.35);
    background: rgba(16, 185, 129, 0.12);
  }
  .wst-chip.remote {
    color: #93c5fd;
    border-color: rgba(96, 165, 250, 0.35);
    background: rgba(59, 130, 246, 0.14);
  }
  :global(.v-pill.violet) {
    background: rgba(168, 85, 247, 0.16);
    color: #d8b4fe;
    border-color: rgba(168, 85, 247, 0.36);
  }

  .wst-stream-foot {
    display: flex;
    align-items: flex-end;
    justify-content: space-between;
    gap: 12px;
    flex-wrap: wrap;
  }
  .wst-prog-wrap {
    flex: 1;
    min-width: 170px;
    display: flex;
    flex-direction: column;
    gap: 5px;
  }
  .wst-prog-track {
    height: 6px;
    border-radius: 999px;
    background: rgba(30, 41, 59, 0.9);
    overflow: hidden;
  }
  .wst-prog-fill {
    display: block;
    height: 100%;
    border-radius: 999px;
    background: linear-gradient(90deg, #6366f1, #38bdf8);
    transition: width 0.25s ease;
  }
  .wst-prog-fill.paused {
    background: #f59e0b;
  }
  .wst-prog-meta {
    display: flex;
    justify-content: space-between;
    font-size: 0.73rem;
    color: #94a3b8;
  }
  .wst-stop-btn {
    min-height: 36px;
  }

  .wst-kpi-grid {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(min(210px, 100%), 1fr));
    gap: 14px;
  }
  .wst-kpi {
    display: flex;
    flex-direction: column;
    gap: 6px;
    padding: 18px 20px;
  }
  .wst-kpi-top {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 8px;
  }
  .wst-kpi-lbl {
    font-size: 0.78rem;
    font-weight: 600;
    color: var(--muted);
  }
  .wst-kpi-ic {
    width: 30px;
    height: 30px;
    border-radius: 9px;
    display: grid;
    place-items: center;
  }
  .wst-kpi-ic.indigo { background: rgba(99, 102, 241, 0.16); color: #a5b4fc; }
  .wst-kpi-ic.cyan { background: rgba(56, 189, 248, 0.16); color: #7dd3fc; }
  .wst-kpi-ic.amber { background: rgba(245, 158, 11, 0.16); color: #fcd34d; }
  .wst-kpi-ic.emerald { background: rgba(34, 197, 94, 0.16); color: #86efac; }
  .wst-kpi-val {
    font-size: 1.55rem;
    font-weight: 800;
    color: #f8fafc;
    letter-spacing: -0.02em;
  }
  .wst-kpi-hint {
    font-size: 0.74rem;
    color: #64748b;
  }

  .wst-analytics-grid {
    display: grid;
    grid-template-columns: minmax(min(300px, 100%), 1.85fr) minmax(min(280px, 100%), 1fr);
    gap: 16px;
  }
  .wst-chart-card,
  .wst-modes-card {
    min-width: 0;
  }

  .wst-chart-shell {
    display: grid;
    grid-template-columns: auto minmax(0, 1fr);
    gap: 10px;
    align-items: stretch;
    padding-top: 10px;
  }
  .wst-y-axis {
    display: flex;
    flex-direction: column;
    justify-content: space-between;
    padding-bottom: 22px;
    font-size: 0.71rem;
    color: #64748b;
    text-align: right;
    min-width: 30px;
  }
  .wst-plot-col {
    display: flex;
    flex-direction: column;
    gap: 6px;
    min-width: 0;
  }
  .wst-plot-box {
    position: relative;
    height: 164px;
    width: 100%;
  }
  .wst-svg {
    width: 100%;
    height: 100%;
    display: block;
    overflow: visible;
  }
  .wst-grid-line {
    stroke: rgba(148, 163, 184, 0.14);
    stroke-width: 1;
    stroke-dasharray: 3 3;
    vector-effect: non-scaling-stroke;
  }
  .wst-axis-line {
    stroke: rgba(148, 163, 184, 0.28);
    stroke-width: 1;
    vector-effect: non-scaling-stroke;
  }
  .wst-col-glow {
    fill: rgba(99, 102, 241, 0.1);
  }
  .wst-hit-grid {
    position: absolute;
    inset: 0;
    display: grid;
  }
  .wst-bar-hit {
    margin: 0;
    padding: 0;
    border: none;
    background: transparent;
    cursor: pointer;
    height: 100%;
    width: 100%;
  }
  .wst-bar-hit:focus-visible {
    outline: 1px solid var(--indigo-hover);
    outline-offset: -1px;
  }
  .wst-tooltip {
    position: absolute;
    top: -10px;
    transform: translate(-50%, -100%);
    z-index: 5;
    pointer-events: none;
    padding: 6px 10px;
    border-radius: 8px;
    background: rgba(15, 23, 42, 0.96);
    border: 1px solid rgba(129, 140, 248, 0.45);
    box-shadow: 0 10px 24px rgba(0, 0, 0, 0.45);
    display: flex;
    flex-direction: column;
    gap: 2px;
    white-space: nowrap;
  }
  .wst-tooltip strong {
    font-size: 0.74rem;
    color: #f8fafc;
  }
  .wst-tooltip span {
    font-size: 0.71rem;
    color: #a5b4fc;
  }
  .wst-x-axis {
    display: grid;
    font-size: 0.68rem;
    color: #64748b;
    min-height: 16px;
  }
  .wst-x-axis span {
    white-space: nowrap;
    overflow: visible;
  }

  .wst-stack-bar {
    display: flex;
    height: 14px;
    width: 100%;
    border-radius: 999px;
    overflow: hidden;
    background: rgba(15, 23, 42, 0.75);
    border: 1px solid rgba(148, 163, 184, 0.16);
  }
  .wst-stack-empty {
    width: 100%;
    height: 100%;
    background: rgba(51, 65, 85, 0.35);
  }
  .wst-stack-seg {
    height: 100%;
    transition: width 0.25s ease;
  }
  .wst-stack-seg.emerald, .wst-mode-dot.emerald { background: #22c55e; }
  .wst-stack-seg.cyan, .wst-mode-dot.cyan { background: #38bdf8; }
  .wst-stack-seg.indigo, .wst-mode-dot.indigo { background: #6366f1; }
  .wst-stack-seg.amber, .wst-mode-dot.amber { background: #f59e0b; }
  .wst-stack-seg.violet, .wst-mode-dot.violet { background: #a855f7; }

  .wst-mode-legend {
    display: flex;
    flex-direction: column;
    gap: 9px;
  }
  .wst-mode-row {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 10px;
    font-size: 0.82rem;
  }
  .wst-mode-name {
    display: inline-flex;
    align-items: center;
    gap: 8px;
    color: #e2e8f0;
  }
  .wst-mode-dot {
    width: 9px;
    height: 9px;
    border-radius: 50%;
    flex-shrink: 0;
  }
  .wst-mode-nums {
    display: inline-flex;
    align-items: center;
    gap: 8px;
    color: var(--muted);
  }
  .wst-mode-nums strong {
    color: #f8fafc;
  }

  .wst-leaders-grid {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(min(300px, 100%), 1fr));
    gap: 16px;
  }
  .wst-leader-list {
    list-style: none;
    margin: 0;
    padding: 0;
    display: flex;
    flex-direction: column;
    gap: 8px;
  }
  .wst-leader-item,
  .wst-user-btn {
    display: flex;
    align-items: center;
    gap: 10px;
    padding: 8px 10px;
    border-radius: 10px;
    background: rgba(15, 23, 42, 0.55);
    border: 1px solid rgba(148, 163, 184, 0.12);
    min-width: 0;
  }
  .wst-user-btn {
    width: 100%;
    min-height: 44px;
    text-align: left;
    color: var(--text);
    cursor: pointer;
    transition: border-color 0.15s ease, background 0.15s ease;
  }
  .wst-user-btn:hover {
    border-color: rgba(99, 102, 241, 0.45);
    background: rgba(30, 41, 59, 0.65);
  }
  .wst-user-btn.active {
    border-color: #6366f1;
    background: rgba(99, 102, 241, 0.16);
  }
  .wst-rank {
    width: 22px;
    font-size: 0.76rem;
    font-weight: 700;
    color: #94a3b8;
    text-align: center;
    flex-shrink: 0;
  }
  .wst-mini-poster {
    width: 34px;
    height: 50px;
    border-radius: 6px;
    overflow: hidden;
    flex-shrink: 0;
    background: #1e293b;
    border: 1px solid rgba(148, 163, 184, 0.16);
  }
  .wst-mini-poster.sm {
    width: 28px;
    height: 40px;
  }
  .wst-mini-poster img {
    width: 100%;
    height: 100%;
    object-fit: cover;
    display: block;
  }
  .wst-mini-ph {
    width: 100%;
    height: 100%;
    display: grid;
    place-items: center;
    color: #64748b;
  }
  .wst-avatar {
    width: 32px;
    height: 32px;
    border-radius: 999px;
    display: grid;
    place-items: center;
    flex-shrink: 0;
    font-size: 0.8rem;
    font-weight: 700;
    color: #e0e7ff;
    background: linear-gradient(135deg, rgba(99, 102, 241, 0.4), rgba(56, 189, 248, 0.3));
    border: 1px solid rgba(129, 140, 248, 0.4);
  }
  .wst-leader-meta {
    flex: 1;
    min-width: 0;
    display: flex;
    flex-direction: column;
    gap: 2px;
  }
  .wst-leader-meta strong {
    font-size: 0.85rem;
    color: #f8fafc;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .wst-yr {
    font-weight: 500;
    color: #94a3b8;
    margin-left: 4px;
  }
  .wst-leader-meta span {
    font-size: 0.75rem;
    color: var(--muted);
  }

  .wst-history-head {
    display: flex;
    align-items: flex-end;
    justify-content: space-between;
    gap: 14px;
    flex-wrap: wrap;
  }
  .wst-history-filters {
    display: flex;
    align-items: center;
    gap: 10px;
    flex-wrap: wrap;
  }
  .wst-user-sel {
    height: 40px;
    width: auto;
    min-width: 156px;
    font-size: 0.83rem;
  }
  .wst-search-box {
    position: relative;
    display: flex;
    align-items: center;
    min-width: 200px;
  }
  :global(.wst-search-ic) {
    position: absolute;
    left: 11px;
    color: var(--muted);
    pointer-events: none;
  }
  .wst-search-in {
    height: 40px;
    padding: 0 30px 0 32px;
    font-size: 0.83rem;
  }
  .wst-search-clear {
    position: absolute;
    right: 6px;
    width: 28px;
    height: 28px;
    border: none;
    background: transparent;
    color: var(--muted);
    display: grid;
    place-items: center;
    cursor: pointer;
  }
  .wst-active-filter {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 10px;
    flex-wrap: wrap;
    padding: 8px 12px;
    border-radius: 9px;
    background: rgba(99, 102, 241, 0.12);
    border: 1px solid rgba(129, 140, 248, 0.3);
    font-size: 0.81rem;
    color: #c7d2fe;
  }

  .wst-table-wrap {
    width: 100%;
    overflow-x: auto;
    border-radius: 11px;
    border: 1px solid rgba(148, 163, 184, 0.14);
  }
  .wst-table {
    width: 100%;
    border-collapse: collapse;
    font-size: 0.83rem;
    min-width: 620px;
  }
  .wst-table th {
    text-align: left;
    padding: 10px 13px;
    font-size: 0.72rem;
    font-weight: 700;
    letter-spacing: 0.05em;
    text-transform: uppercase;
    color: #94a3b8;
    background: rgba(15, 23, 42, 0.75);
    border-bottom: 1px solid rgba(148, 163, 184, 0.16);
    white-space: nowrap;
  }
  .wst-table td {
    padding: 10px 13px;
    border-bottom: 1px solid rgba(148, 163, 184, 0.09);
    vertical-align: middle;
    color: #e2e8f0;
  }
  .wst-table tbody tr:last-child td {
    border-bottom: none;
  }
  .wst-table tbody tr:hover {
    background: rgba(99, 102, 241, 0.06);
  }
  .wst-td-date,
  .wst-td-dur {
    white-space: nowrap;
    color: #cbd5e1;
  }
  .wst-td-title {
    min-width: 210px;
  }
  .wst-hist-title-cell {
    display: flex;
    align-items: center;
    gap: 10px;
    min-width: 0;
  }
  .wst-hist-copy {
    display: flex;
    flex-direction: column;
    gap: 2px;
    min-width: 0;
  }
  .wst-hist-copy strong {
    font-size: 0.84rem;
    color: #f8fafc;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
    max-width: 340px;
  }
  .wst-hist-copy span {
    font-size: 0.75rem;
    color: #94a3b8;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
    max-width: 340px;
  }
  .wst-td-comp {
    white-space: nowrap;
  }
  .wst-done-pill {
    display: inline-flex;
    align-items: center;
    gap: 5px;
    font-size: 0.76rem;
    font-weight: 700;
    color: #4ade80;
  }
  .wst-comp-cell {
    display: inline-flex;
    align-items: center;
    gap: 8px;
    font-size: 0.76rem;
    color: #94a3b8;
  }
  .wst-mini-bar {
    width: 56px;
    height: 5px;
    border-radius: 999px;
    background: rgba(30, 41, 59, 0.9);
    overflow: hidden;
  }
  .wst-mini-bar span {
    display: block;
    height: 100%;
    border-radius: 999px;
    background: #818cf8;
  }

  /* Watch Recap Summary Card */
  .wst-recap-card {
    display: flex;
    flex-direction: column;
    gap: 14px;
    background: linear-gradient(145deg, rgba(30, 27, 75, 0.55), rgba(15, 23, 42, 0.9));
    border-color: rgba(129, 140, 248, 0.28);
  }
  .wst-recap-head {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 12px;
    flex-wrap: wrap;
  }
  .wst-recap-title {
    display: flex;
    align-items: center;
    gap: 11px;
  }
  .wst-recap-title h3 {
    margin: 0;
    font-size: 1.05rem;
    color: #f8fafc;
  }
  .wst-recap-ic {
    width: 34px;
    height: 34px;
    border-radius: 10px;
    display: grid;
    place-items: center;
    background: rgba(99, 102, 241, 0.22);
    color: #c7d2fe;
  }
  .wst-streak-pill {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    padding: 5px 12px;
    border-radius: 999px;
    background: rgba(245, 158, 11, 0.18);
    border: 1px solid rgba(251, 191, 36, 0.45);
    color: #fde68a;
    font-size: 0.78rem;
    font-weight: 700;
  }
  .wst-recap-grid {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(min(156px, 100%), 1fr));
    gap: 10px;
  }
  .wst-recap-tile {
    padding: 11px 13px;
    border-radius: 11px;
    background: rgba(15, 23, 42, 0.65);
    border: 1px solid rgba(148, 163, 184, 0.15);
    display: flex;
    flex-direction: column;
    gap: 5px;
    min-width: 0;
  }
  .wst-recap-lbl {
    display: inline-flex;
    align-items: center;
    gap: 5px;
    font-size: 0.73rem;
    font-weight: 600;
    color: #94a3b8;
  }
  .wst-recap-tile strong {
    font-size: 0.96rem;
    color: #f8fafc;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  /* 24-Hour & 7-Day Peak Activity Heatmap */
  .wst-maint-pill {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    padding: 5px 11px;
    border-radius: 999px;
    background: rgba(16, 185, 129, 0.14);
    border: 1px solid rgba(52, 211, 153, 0.38);
    color: #a7f3d0;
    font-size: 0.76rem;
  }
  .wst-heat-block {
    display: flex;
    flex-direction: column;
    gap: 8px;
  }
  .wst-heat-lbl-row {
    display: flex;
    justify-content: space-between;
    align-items: center;
    gap: 10px;
    flex-wrap: wrap;
  }
  .wst-heat-sub {
    font-size: 0.76rem;
    font-weight: 650;
    color: #94a3b8;
  }
  .wst-quiet-legend {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    font-size: 0.73rem;
    color: #6ee7b7;
  }
  .wst-quiet-legend .q-dot {
    width: 9px;
    height: 9px;
    border-radius: 3px;
    border: 1.5px dashed #34d399;
    background: rgba(16, 185, 129, 0.18);
  }
  .wst-hour-strip {
    display: grid;
    grid-template-columns: repeat(24, minmax(0, 1fr));
    gap: 4px;
  }
  .wst-hour-cell {
    display: flex;
    flex-direction: column;
    align-items: center;
    gap: 4px;
  }
  .wst-hour-bar {
    width: 100%;
    height: 36px;
    border-radius: 6px;
    background: rgba(99, 102, 241, var(--heat-alpha, 0.08));
    border: 1px solid rgba(129, 140, 248, 0.18);
    transition: transform 0.12s ease;
  }
  .wst-hour-cell.active-cell .wst-hour-bar {
    box-shadow: inset 0 0 10px rgba(56, 189, 248, 0.18);
  }
  .wst-hour-cell.quiet .wst-hour-bar {
    border: 1.5px dashed rgba(52, 211, 153, 0.75);
    background: rgba(16, 185, 129, 0.14);
  }
  .wst-hour-cell small {
    font-size: 0.65rem;
    color: #64748b;
    min-height: 14px;
    white-space: nowrap;
  }
  .wst-weekday-grid {
    display: grid;
    grid-template-columns: repeat(7, minmax(0, 1fr));
    gap: 8px;
  }
  .wst-day-tile {
    padding: 10px;
    border-radius: 10px;
    background: rgba(99, 102, 241, var(--day-alpha, 0.08));
    border: 1px solid rgba(129, 140, 248, 0.2);
    display: flex;
    flex-direction: column;
    gap: 3px;
    min-width: 0;
  }
  .wst-day-tile strong {
    font-size: 0.8rem;
    color: #f8fafc;
  }
  .wst-day-tile span {
    font-size: 0.71rem;
    color: #cbd5e1;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  /* Stop Stream & Send Message Modal */
  .wst-modal-backdrop {
    position: fixed;
    inset: 0;
    z-index: 240;
    background: rgba(4, 7, 16, 0.8);
    backdrop-filter: blur(8px);
    display: flex;
    align-items: center;
    justify-content: center;
    padding: 16px;
  }
  .wst-stop-dialog {
    width: min(500px, 100%);
    padding: 20px 22px;
    border-radius: 16px;
    background: linear-gradient(160deg, rgba(15, 23, 42, 0.98), rgba(9, 14, 26, 0.99));
    border: 1px solid rgba(239, 68, 68, 0.36);
    box-shadow: 0 24px 60px rgba(0, 0, 0, 0.65);
    display: flex;
    flex-direction: column;
    gap: 14px;
  }
  .wst-stop-head {
    display: flex;
    align-items: flex-start;
    justify-content: space-between;
    gap: 12px;
  }
  .wst-stop-head h3 {
    margin: 2px 0 0;
    font-size: 1.1rem;
    color: #f8fafc;
  }
  .wst-stop-copy {
    margin: 0;
    font-size: 0.84rem;
    color: #cbd5e1;
    line-height: 1.45;
  }
  .wst-stop-form {
    display: flex;
    flex-direction: column;
    gap: 12px;
  }
  .wst-stop-chips {
    display: flex;
    flex-wrap: wrap;
    gap: 7px;
  }
  .wst-msg-chip {
    padding: 6px 11px;
    border-radius: 999px;
    border: 1px solid rgba(148, 163, 184, 0.26);
    background: rgba(30, 41, 59, 0.72);
    color: #cbd5e1;
    font-size: 0.76rem;
    font-weight: 600;
    cursor: pointer;
    transition: all 0.14s ease;
  }
  .wst-msg-chip:hover {
    border-color: rgba(129, 140, 248, 0.55);
    color: #fff;
  }
  .wst-msg-chip.active {
    background: rgba(99, 102, 241, 0.28);
    border-color: rgba(165, 180, 252, 0.75);
    color: #fff;
  }
  .wst-msg-field {
    display: flex;
    flex-direction: column;
    gap: 6px;
    font-size: 0.79rem;
    font-weight: 600;
    color: #e2e8f0;
  }
  .wst-stop-actions {
    display: flex;
    justify-content: flex-end;
    gap: 8px;
    margin-top: 2px;
  }

  @media (max-width: 920px) {
    .wst-analytics-grid {
      grid-template-columns: minmax(0, 1fr);
    }
    .wst-privacy-bar {
      padding-left: 0;
      border-left: none;
    }
  }

  @media (max-width: 680px) {
    .wst-hour-strip {
      grid-template-columns: repeat(12, minmax(0, 1fr));
    }
    .wst-weekday-grid {
      grid-template-columns: repeat(2, minmax(0, 1fr));
    }
    .wst-head-controls,
    .wst-history-filters {
      width: 100%;
    }
    .wst-search-box,
    .wst-user-sel {
      flex: 1;
      min-width: 0;
    }
    .wst-hist-copy strong,
    .wst-hist-copy span {
      max-width: 210px;
    }
  }
  .wst-priv-details { position: relative; }
  .wst-priv-details > summary { list-style: none; cursor: pointer; }
  .wst-priv-details > summary::-webkit-details-marker { display: none; }
  .wst-priv-popover {
    position: absolute; right: 0; top: calc(100% + 6px); z-index: 30;
    flex-direction: column; align-items: stretch; min-width: 240px; padding: 10px 12px;
    background: rgba(15, 23, 42, 0.96); border: 1px solid rgba(148, 163, 184, 0.24);
    box-shadow: 0 12px 28px rgba(0, 0, 0, 0.45);
  }
</style>
