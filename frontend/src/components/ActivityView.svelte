<script>
  import { t, fmtNum, tf } from '../lib/i18n.svelte.js';
  import { connection } from '../lib/connection.svelte.js';
  import { onMount, untrack } from 'svelte';
  import {
    AlertTriangle, Archive, Ban, ChevronLeft, ChevronRight, ChevronsLeft, ChevronsRight,
    Download, HardDrive, Layers, Plus, Radio, RefreshCw, Search, Server, Sprout, X
  } from '@lucide/svelte';
  import RequestsPanel from './activity/RequestsPanel.svelte';
  import DownloadsToolbar from './activity/DownloadsToolbar.svelte';
  import SpeedLimitStrip from './activity/SpeedLimitStrip.svelte';
  import AppShell from './appshell/AppShell.svelte';
  import VpnSettings from './settings/VpnSettings.svelte';
  import { downloadsMenu } from '../lib/appMenus.js';
  import CompactTransferTable from './activity/CompactTransferTable.svelte';
  import SeedingList from './activity/SeedingList.svelte';
  import FailedList from './activity/FailedList.svelte';
  import StagingHealthPanel from './activity/StagingHealthPanel.svelte';
  import ImportHistoryList from './activity/ImportHistoryList.svelte';
  import AppQueuePanel from './activity/AppQueuePanel.svelte';
  import BlocklistPanel from './activity/BlocklistPanel.svelte';
  import EventLogPanel from './activity/EventLogPanel.svelte';
  import ProviderScorecardPanel from './activity/ProviderScorecardPanel.svelte';
  import ImportModal from './activity/ImportModal.svelte';
  import DownloadersSettings from './settings/DownloadersSettings.svelte';
  import { effectiveDownloadModes, protocolLabelFor, downloaderLabelFor } from './settings/workspaceSummary.js';
  import { downloaderReadiness } from '../lib/setupReadiness.js';
  import { itemKey, fmtSizeMB, fill, statusWord, supersededDownloads } from './activity/format.js';
  import { visibleSelection, pruneSelection, bulkMoveTargets } from './activityBulk.js';
  import { speedPresetFor } from './activitySpeed.js';
  import { coalescedLoader, refreshWithHistory } from './activityHistory.js';
  import { session } from '../lib/stores/workspace.svelte.js';

  let {
    downloadQueue = [], mediaRequests = [], liveEvents = [], downloadClients = [],
    workspaceProfile = {}, isOwner = false, queuedJobs = 0, section = 'activity',
    initialTab = 'requests', onRefresh, onPlayPath, onWatchTitle, onNotice, onBack, onOpenGeneral, onSettingsPatched,
  } = $props();
  let tab = $state('requests');
  let appTab = $state('downloads'); // downloads | history | messages | settings | settings-vpn
  let historySub = $state('all'); // all | success | failed_all | pending | seeding
  let messagesSub = $state('blocklist'); // blocklist | staging | events
  let dlDensity = $state((() => {
    try {
      const v = window.localStorage?.getItem('vibarr_dl_density');
      return v === 'normal' ? 'normal' : 'compact';
    } catch {
      return 'compact';
    }
  })());
  let savedSettings = $state(null);
  let settingsLoading = $state(false);

  $effect(() => {
    if (!initialTab) return;
    tab = initialTab;
    if (section !== 'requests') {
      if (initialTab === 'blocklist') {
        appTab = 'messages';
        messagesSub = 'blocklist';
      } else if (initialTab === 'events') {
        appTab = 'messages';
        messagesSub = 'events';
      } else if (initialTab === 'settings' || initialTab === 'settings-vpn') {
        appTab = initialTab;
        untrack(() => ensureDownloadSettings());
      } else {
        appTab = 'downloads';
      }
    }
  });

  async function ensureDownloadSettings() {
    if (!isOwner || settingsLoading) return;
    settingsLoading = true;
    try {
      const res = await fetch('/api/v1/settings');
      if (res.ok) savedSettings = await res.json();
    } catch {
      // Ignore transient error; user can retry by reopening Settings tab.
    } finally {
      settingsLoading = false;
    }
  }

  function selectAppTab(next) {
    appTab = next;
    if (next === 'downloads') {
      if (dlFilter === 'history' || dlFilter === 'failed' || dlFilter === 'seeding' || dlFilter === 'staging') {
        dlFilter = 'active';
      }
      pollLive();
    } else if (next === 'history') {
      dlFilter = historySub === 'seeding' ? 'seeding' : historySub === 'client_failed' ? 'failed' : 'history';
      pollLive(true);
      loadHistory();
    } else if (next === 'messages') {
      if (messagesSub === 'blocklist') loadBlocklist();
      if (messagesSub === 'staging') loadStagingHealth();
    } else if (next === 'settings' || next === 'settings-vpn') {
      ensureDownloadSettings();
    }
  }

  function selectHistorySub(sub) {
    historySub = sub;
    dlFilter = sub === 'seeding' ? 'seeding' : sub === 'client_failed' ? 'failed' : 'history';
  }

  function selectMessagesSub(sub) {
    messagesSub = sub;
    if (sub === 'blocklist') loadBlocklist();
    if (sub === 'staging') loadStagingHealth();
  }

  const effModes = $derived(effectiveDownloadModes(workspaceProfile, savedSettings));
  const effUsenetEnabled = $derived(effModes.usenetEnabled);
  const effTorrentsEnabled = $derived(effModes.torrentsEnabled);
  const effProtocolLabel = $derived(protocolLabelFor(savedSettings || workspaceProfile));
  const effDownloaderLabel = $derived(downloaderLabelFor(savedSettings || workspaceProfile));
  const externalAppsActive = $derived((savedSettings?.stack_mode || workspaceProfile?.stack_mode || 'vibarr') !== 'vibarr');
  const hasDownloader = $derived(
    downloaderReadiness({ downloadClients, usenetEnabled: effUsenetEnabled, torrentsEnabled: effTorrentsEnabled }).any || liveTorrentsEnabled
  );

  let showNewReq = $state(false);
  let newReqTitle = $state('');
  let newReqType = $state('movie');
  let newReqYear = $state(0);
  let reqProgress = $state({}); // request_id -> RequestProgress
  let reqProgressLoading = $state(false);

  // Connected external apps (Sonarr / Radarr) live queue correlated with downloaders
  let appQueueItems = $state([]);
  let appQueueSummary = $state({ app_queue_count: 0, client_queue_count: 0, matched_count: 0, warning_count: 0 });
  let appQueueErrors = $state([]);

  // Live Unified Download Manager state (Vibarr Built-In Usenet & BitTorrent)
  let liveItems = $state([]);
  let liveLoaded = $state(false);
  let liveLoadFailed = $state(false);
  let liveSeeding = $state([]);
  let liveFailed = $state([]);
  let liveErrors = $state([]);
  let liveSpeedLimits = $state([]);
  let liveStrikes = $state([]);
  let maxStrikes = $state(3);
  let liveTorrentsEnabled = $state(false);
  let liveFreeDiskGB = $state(-1);
  let liveDiskFloorGB = $state(10);
  let liveStats = $state({
    total_download_kbps: 0,
    total_upload_kbps: 0,
    total_remaining_mb: 0,
    overall_eta_s: 0,
    active_count: 0,
    downloading_count: 0,
    unpacking_count: 0,
    paused_count: 0,
    stalled_count: 0,
    seeding_count: 0,
    failed_count: 0,
  });
  let polling = $state(false);
  let autoRefresh = $state(true);
  let speedInBits = $state(false); // false = MB/s, true = Mbps
  let dlFilter = $state('active'); // active | unpacking | paused | stalled | usenet | torrent | seeding | failed | staging | history
  let dlSearch = $state('');
  let dlSortBy = $state('queue'); // queue | priority | progress | speed | eta | size | name | client | added | status
  let dlSortDir = $state('asc'); // asc | desc
  let rowBusy = $state({}); // key -> true
  let removePromptKey = $state('');
  let bulkBusy = $state(false);
  let confirmBulkAction = $state(''); // '' | 'pause_all' | 'resume_all'
  let speedPreset = $state('0'); // '0' | '5120' | '10240' | '25600' | '51200' | '102400' | 'custom'
  let customSpeedMB = $state(15);
  let speedBusy = $state(false);
  let appliedSpeedPreset = '0';

  // Paging: the per-page choice is remembered in this browser (0 = show everything).
  const PAGE_SIZES = [25, 50, 100, 0];
  const PAGE_SIZE_KEY = 'vibarr_dl_page_size';
  function readPageSize() {
    try {
      const raw = window.localStorage?.getItem(PAGE_SIZE_KEY);
      const v = raw === null ? 25 : Number(raw);
      return PAGE_SIZES.includes(v) ? v : 25;
    } catch {
      return 25;
    }
  }
  let dlPageSize = $state(readPageSize());
  let dlPage = $state(1);
  function onPageSizeChange(e) {
    dlPageSize = Number(e.currentTarget.value) || 0;
    dlPage = 1;
    try {
      window.localStorage?.setItem(PAGE_SIZE_KEY, String(dlPageSize));
    } catch {}
  }

  // Multi-select state for the live queue.
  let selectedKeys = $state({}); // key -> true
  let bulkRemovePrompt = $state(false);
  const MAX_DRAG_STEPS = 30;

  // Staging Unpack & Archive Health state
  let stagingReport = $state(null);
  let stagingLoading = $state(false);
  let pollSeq = 0;
  let lastActionSeq = 0;
  let activePollAbort = null;

  let sweepingImport = $state(false);
  let importTarget = $state(null);
  let blocklist = $state([]);
  let newBlockTitle = $state('');
  let newBlockReason = $state('');

  const diskBrakeOn = $derived(liveFreeDiskGB >= 0 && liveFreeDiskGB < liveDiskFloorGB);
  const diskSpaceWarning = $derived(diskBrakeOn ||
    liveFreeDiskGB >= 0 && liveStats.total_remaining_mb > 0 &&
    (liveStats.total_remaining_mb / 1024) > Math.max(0, liveFreeDiskGB - liveDiskFloorGB)
  );

  const clientQueueCounts = $derived.by(() => {
    const m = {};
    for (const it of liveItems) {
      m[it.client_id] = (m[it.client_id] || 0) + 1;
    }
    return m;
  });

  const filteredLiveItems = $derived.by(() => {
    const q = dlSearch.trim().toLowerCase();
    const list = liveItems.filter((it) => {
      switch (dlFilter) {
        case 'unpacking':
          if (it.state !== 'unpacking' && it.state !== 'checking') return false;
          break;
        case 'paused':
          if (!it.paused) return false;
          break;
        case 'stalled':
          if (!it.stalled && it.state !== 'error') return false;
          break;
        case 'usenet':
          if (it.protocol !== 'usenet') return false;
          break;
        case 'torrent':
          if (it.protocol !== 'torrent') return false;
          break;
      }
      if (!q) return true;
      return (
        (it.title || '').toLowerCase().includes(q) ||
        (it.client_name || '').toLowerCase().includes(q) ||
        (it.category || '').toLowerCase().includes(q) ||
        (it.status || '').toLowerCase().includes(q) ||
        (it.protocol || '').toLowerCase().includes(q)
      );
    });
    const dir = dlSortDir === 'asc' ? 1 : -1;
    return [...list].sort((a, b) => {
      let cmp = 0;
      switch (dlSortBy) {
        case 'priority':
          cmp = (b.priority_num || 2) - (a.priority_num || 2);
          if (cmp === 0) cmp = (a.queue_position ?? 9999) - (b.queue_position ?? 9999);
          break;
        case 'progress':
          cmp = (b.progress_pct || 0) - (a.progress_pct || 0);
          break;
        case 'speed':
          cmp = (b.speed_kbps || 0) - (a.speed_kbps || 0);
          break;
        case 'eta': {
          const ea = a.eta_seconds > 0 ? a.eta_seconds : 99999999;
          const eb = b.eta_seconds > 0 ? b.eta_seconds : 99999999;
          cmp = ea - eb;
          break;
        }
        case 'size':
          cmp = (b.size_mb || 0) - (a.size_mb || 0);
          break;
        case 'name':
          cmp = (a.title || '').localeCompare(b.title || '');
          break;
        case 'client':
          cmp = (a.client_name || '').localeCompare(b.client_name || '');
          if (cmp === 0) cmp = (a.queue_position ?? 9999) - (b.queue_position ?? 9999);
          break;
        case 'added':
          cmp = (b.added_at || 0) - (a.added_at || 0);
          break;
        case 'status':
          cmp = statusWord(a).localeCompare(statusWord(b));
          if (cmp === 0) cmp = (a.queue_position ?? 9999) - (b.queue_position ?? 9999);
          break;
        default: // queue
          cmp = (a.client_id - b.client_id) || ((a.queue_position ?? 9999) - (b.queue_position ?? 9999));
          break;
      }
      return cmp * dir;
    });
  });

  const filteredSeeding = $derived.by(() => {
    const q = dlSearch.trim().toLowerCase();
    return liveSeeding.filter((s) =>
      !q ||
      (s.title || '').toLowerCase().includes(q) ||
      (s.client_name || '').toLowerCase().includes(q) ||
      (s.category || '').toLowerCase().includes(q)
    );
  });

  const filteredFailed = $derived.by(() => {
    const q = dlSearch.trim().toLowerCase();
    return liveFailed.filter((f) =>
      !q ||
      (f.name || '').toLowerCase().includes(q) ||
      (f.client_name || '').toLowerCase().includes(q) ||
      (f.fail_reason || '').toLowerCase().includes(q)
    );
  });

  // Live queue entries and client failures by client and job, so History can show where a download really is.
  const liveByKey = $derived.by(() => {
    const m = {};
    for (const it of liveItems) m[itemKey(it)] = it;
    for (const f of liveFailed) m[itemKey(f)] = f;
    return m;
  });

  // The shared download list only holds the newest 50, so History loads its own, longer list.
  const HISTORY_LIMIT = 1000;
  let historyRows = $state(null);
  let historyTotal = $state(0);
  const loadHistory = coalescedLoader(async () => {
    try {
      const res = await fetch(`/api/v1/downloads?limit=${HISTORY_LIMIT}`);
      if (res.ok) {
        const d = await res.json().catch(() => null);
        if (d && Array.isArray(d.items)) {
          historyRows = d.items;
          historyTotal = Number(d.total) || d.items.length;
        }
      }
    } catch {
      // keep the last list on a transient error
    }
  });
  const refreshHistoryToo = refreshWithHistory(() => onRefresh?.(), loadHistory);
  const historySource = $derived(historyRows ?? downloadQueue);
  const supersededHistory = $derived(supersededDownloads(historySource));

  const historyCounts = $derived.by(() => {
    let success = 0;
    let failed = 0;
    let pending = 0;
    for (const d of historySource) {
      if (d.state === 'imported') success++;
      else if (d.state === 'failed' || d.state === 'blocked') failed++;
      else pending++;
    }
    return { all: historySource.length, success, failed, pending };
  });

  const filteredHistory = $derived.by(() => {
    const q = dlSearch.trim().toLowerCase();
    return historySource.filter((d) => {
      if (historySub === 'success' && d.state !== 'imported') return false;
      if (historySub === 'failed_all' && d.state !== 'failed' && d.state !== 'blocked') return false;
      if (historySub === 'pending' && (d.state === 'imported' || d.state === 'failed' || d.state === 'blocked')) return false;
      if (!q) return true;
      return (
        (d.release_title || '').toLowerCase().includes(q) ||
        (d.client_name || '').toLowerCase().includes(q) ||
        (d.protocol || '').toLowerCase().includes(q) ||
        (d.state || '').toLowerCase().includes(q) ||
        (d.final_path || '').toLowerCase().includes(q) ||
        (d.last_error || '').toLowerCase().includes(q)
      );
    });
  });

  const currentList = $derived(
    dlFilter === 'seeding' ? filteredSeeding
      : dlFilter === 'failed' ? filteredFailed
      : dlFilter === 'history' ? filteredHistory
      : dlFilter === 'staging' ? []
      : filteredLiveItems
  );
  const pageCount = $derived(dlPageSize === 0 ? 1 : Math.max(1, Math.ceil(currentList.length / dlPageSize)));
  const currentPage = $derived(Math.min(Math.max(1, dlPage), pageCount));
  const pageItems = $derived(
    dlPageSize === 0 ? currentList : currentList.slice((currentPage - 1) * dlPageSize, currentPage * dlPageSize)
  );
  const pageFrom = $derived(currentList.length === 0 ? 0 : (dlPageSize === 0 ? 1 : (currentPage - 1) * dlPageSize + 1));
  const pageTo = $derived(dlPageSize === 0 ? currentList.length : Math.min(currentList.length, currentPage * dlPageSize));

  // Changing the view, search or sort always starts again at the first page.
  $effect(() => {
    void dlFilter; void dlSearch; void dlSortBy; void dlSortDir;
    dlPage = 1;
  });

  const liveListShown = $derived(
    dlFilter !== 'seeding' && dlFilter !== 'failed' && dlFilter !== 'history' && dlFilter !== 'staging'
  );
  const selectedItems = $derived(visibleSelection(liveListShown ? pageItems : [], selectedKeys));
  const pageAllSelected = $derived(
    liveListShown && pageItems.length > 0 && pageItems.every((it) => selectedKeys[itemKey(it)])
  );
  // A tick never outlives its row on screen: another filter, search, sort or page drops it.
  $effect(() => {
    const shown = liveListShown ? pageItems : [];
    untrack(() => {
      const kept = pruneSelection(selectedKeys, shown);
      if (kept === selectedKeys) return;
      selectedKeys = kept;
      if (Object.keys(kept).length === 0) bulkRemovePrompt = false;
    });
  });
  // Dragging needs the real queue order on screen: queue sort, ascending, with nothing filtered out.
  const canDragReorder = $derived(
    isOwner && dlSortBy === 'queue' && dlSortDir === 'asc' && dlFilter === 'active' && !dlSearch.trim()
  );

  function clearSelection() {
    selectedKeys = {};
    bulkRemovePrompt = false;
  }

  async function sendControl(it, action, extra = {}) {
    const res = await fetch('/api/v1/downloads/live/control', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({
        client_id: it.client_id,
        external_id: it.external_id,
        action,
        current_pos: it.queue_position ?? 0,
        queue_len: clientQueueCounts[it.client_id] || 0,
        release_title: it.title || it.name || '',
        ...extra,
      }),
    });
    return res.ok;
  }

  // Applies one action to every selected download, then refreshes the list once.
  async function runSelected(action, extra = {}) {
    if (bulkBusy || selectedItems.length === 0) return;
    bulkBusy = true;
    lastActionSeq = ++pollSeq;
    const targets = bulkMoveTargets(action, selectedItems, clientQueueCounts);
    let done = 0;
    try {
      for (const it of targets) {
        try {
          if (await sendControl(it, action, extra)) done++;
        } catch {}
      }
      const failed = targets.length - done;
      onNotice?.(failed > 0
        ? fill(t('{n} downloads updated, {m} could not be changed.'), { n: done, m: failed })
        : fill(t('{n} downloads updated.'), { n: done }));
      if (action === 'remove') clearSelection();
    } finally {
      await pollLive(true).catch(() => {});
      if (extra.blocklist) await loadBlocklist().catch(() => {});
      bulkBusy = false;
    }
  }

  // The download clients only understand top / up / down / bottom, so a drop is replayed as the
  // shortest run of those moves.
  async function moveToPosition(it, to) {
    const len = clientQueueCounts[it.client_id] || 0;
    const from = it.queue_position ?? 0;
    to = Math.max(0, Math.min(len - 1, to));
    if (to === from) return;
    const direct = Math.abs(to - from);
    const viaTop = 1 + to;
    const viaBottom = 1 + (len - 1 - to);
    let plan;
    if (viaTop < direct && viaTop <= viaBottom) plan = { first: 'top', pos: 0 };
    else if (viaBottom < direct) plan = { first: 'bottom', pos: len - 1 };
    else plan = { first: '', pos: from };
    const steps = Math.abs(to - plan.pos) + (plan.first ? 1 : 0);
    if (steps > MAX_DRAG_STEPS) {
      onNotice?.(t('That is too far to drag in one go. Use Move to top or Move to bottom first, then drag from there.'));
      return;
    }
    const key = itemKey(it);
    rowBusy = { ...rowBusy, [key]: true };
    lastActionSeq = ++pollSeq;
    let ok = true;
    try {
      let pos = from;
      if (plan.first) {
        ok = await sendControl({ ...it, queue_position: pos }, plan.first);
        pos = plan.pos;
      }
      while (ok && pos !== to) {
        const dir = to > pos ? 'down' : 'up';
        ok = await sendControl({ ...it, queue_position: pos }, dir);
        pos += dir === 'down' ? 1 : -1;
      }
      onNotice?.(t(ok ? 'Queue order updated.' : 'The download client did not accept the new position.'));
      await pollLive(true);
    } catch {
      onNotice?.('Network error sending command to download client.');
    } finally {
      const next = { ...rowBusy };
      delete next[key];
      rowBusy = next;
    }
  }

  async function runImportSweep() {
    if (sweepingImport) return;
    sweepingImport = true;
    try {
      const res = await fetch('/api/v1/downloads/import-sweep', { method: 'POST' });
      const d = await res.json().catch(() => ({}));
      if (res.status === 409) {
        onNotice?.('Import sweep is already running.');
        return;
      }
      if (!res.ok) {
        onNotice?.(d.detail || 'Import sweep failed.');
        return;
      }
      onNotice?.(`Import sweep: ${d.imported || 0} imported · ${d.skipped || 0} skipped · ${d.failed || 0} failed.`);
      await onRefresh?.();
    } catch {
      onNotice?.('Network error running import sweep.');
    } finally {
      sweepingImport = false;
    }
  }

  function openImportModal(dl) {
    importTarget = dl;
  }

  async function pollRequestProgress(silent = false) {
    if (reqProgressLoading) return;
    if (!silent) reqProgressLoading = true;
    try {
      const res = await fetch('/api/v1/requests/progress');
      if (res.ok) {
        const d = await res.json().catch(() => ({}));
        reqProgress = d.progress || {};
      }
    } catch {
      // keep last known progress silently on transient poll hiccup
    } finally {
      if (!silent) reqProgressLoading = false;
    }
  }

  async function pollAppQueues() {
    if (!isOwner) return;
    try {
      const res = await fetch('/api/v1/apps/queue');
      if (res.ok) {
        const d = await res.json().catch(() => ({}));
        appQueueItems = d.app_items || [];
        if (d.summary) appQueueSummary = d.summary;
        appQueueErrors = d.errors || [];
      }
    } catch {
      // non-fatal
    }
  }

  async function pollLive(silent = false) {
    if (!isOwner || (polling && !silent)) return;
    if (!silent) polling = true;
    const seq = ++pollSeq;
    activePollAbort?.abort();
    const ctrl = new AbortController();
    activePollAbort = ctrl;
    const hung = setTimeout(() => ctrl.abort(new DOMException('The queue did not answer in time.', 'TimeoutError')), 20000);
    try {
      const res = await fetch('/api/v1/downloads/live', { signal: ctrl.signal });
      if (seq < lastActionSeq || seq !== pollSeq) return; // Ignore stale poll older than latest user control action.
      if (res.ok) {
        const d = await res.json();
        if (seq < lastActionSeq || seq !== pollSeq) return;
        const allItems = d.items || [];
        liveItems = allItems;
        liveSeeding = Array.isArray(d.seeding)
          ? d.seeding
          : allItems.filter((it) => String(it?.state || '').toLowerCase() === 'seeding');
        liveFailed = d.failed || [];
        liveErrors = d.errors || [];
        liveSpeedLimits = d.speed_limits || [];
        liveStrikes = d.strikes || [];
        maxStrikes = d.max_strikes || 3;
        liveTorrentsEnabled = Boolean(d.torrents_enabled);
        liveFreeDiskGB = typeof d.free_disk_gb === 'number' ? d.free_disk_gb : -1;
        liveDiskFloorGB = typeof d.disk_floor_gb === 'number' ? d.disk_floor_gb : 10;
        if (d.stats) liveStats = d.stats;
        liveLoaded = true;
        liveLoadFailed = false;
      } else {
        liveLoadFailed = true;
        if (!silent) {
          const d = await res.json().catch(() => ({}));
          onNotice?.(d.detail || `Unable to poll download clients (HTTP ${res.status}).`);
        }
      }
    } catch (err) {
      if (err?.name !== 'AbortError') liveLoadFailed = true;
      if (err?.name !== 'AbortError' && !silent) {
        onNotice?.('Network error polling download clients.');
      }
    } finally {
      clearTimeout(hung);
      if (!silent || seq === pollSeq) polling = false;
    }
  }

  async function controlItem(it, action, extra = {}) {
    const key = itemKey(it);
    if (rowBusy[key]) return;
    rowBusy = { ...rowBusy, [key]: true };
    lastActionSeq = ++pollSeq;
    try {
      const res = await fetch('/api/v1/downloads/live/control', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          client_id: it.client_id,
          external_id: it.external_id,
          action,
          current_pos: it.queue_position ?? 0,
          queue_len: clientQueueCounts[it.client_id] || 0,
          release_title: it.title || it.name || '',
          ...extra,
        }),
      });
      const d = await res.json().catch(() => ({}));
      if (res.ok) {
        removePromptKey = '';
        onNotice?.(d.detail || `Action '${action}' succeeded.`);
        await pollLive(true);
        if (extra.blocklist) await loadBlocklist();
      } else {
        onNotice?.(d.detail || `Download action failed (HTTP ${res.status}).`);
      }
    } catch {
      onNotice?.('Network error sending command to download client.');
    } finally {
      const next = { ...rowBusy };
      delete next[key];
      rowBusy = next;
    }
  }

  let confirmBulkTimer;

  async function runBulkControl(action) {
    if (bulkBusy) return;
    if (confirmBulkAction !== action) {
      confirmBulkAction = action;
      clearTimeout(confirmBulkTimer);
      confirmBulkTimer = setTimeout(() => { if (confirmBulkAction === action) confirmBulkAction = ''; }, 4500);
      return;
    }
    clearTimeout(confirmBulkTimer);
    confirmBulkAction = '';
    bulkBusy = true;
    lastActionSeq = ++pollSeq;
    try {
      const res = await fetch('/api/v1/downloads/live/bulk', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ client_id: 0, action }),
      });
      const d = await res.json().catch(() => ({}));
      if (res.ok) {
        onNotice?.(d.detail || 'Bulk download command applied.');
        await pollLive(true);
      } else {
        onNotice?.(d.detail || `Bulk action failed (HTTP ${res.status}).`);
      }
    } catch {
      onNotice?.('Network error sending bulk command.');
    } finally {
      bulkBusy = false;
    }
  }

  // The speed limit box follows what the clients report, and only when that changes, so a
  // choice the owner is still making is left alone.
  const reportedSpeedKey = $derived(JSON.stringify(speedPresetFor(liveSpeedLimits)));
  $effect(() => {
    const reported = JSON.parse(reportedSpeedKey);
    if (!reported) return;
    appliedSpeedPreset = reported.preset;
    speedPreset = reported.preset;
    if (reported.customMB > 0) customSpeedMB = reported.customMB;
  });

  async function applySpeedLimit(limitKBps) {
    if (speedBusy) return;
    const val = Math.max(0, Math.round(Number(limitKBps) || 0));
    speedBusy = true;
    try {
      const res = await fetch('/api/v1/downloads/live/speed-limit', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ client_id: 0, limit_kbps: val }),
      });
      const d = await res.json().catch(() => ({}));
      if (res.ok) {
        if (Array.isArray(d.clients)) {
          liveSpeedLimits = d.clients;
          // A queue answer asked for before this one is older than the change.
          lastActionSeq = ++pollSeq;
        }
        onNotice?.(d.detail || 'Download speed limit updated.');
      } else {
        onNotice?.(d.detail || `Unable to update speed limit (HTTP ${res.status}).`);
        if (speedPreset !== 'custom') speedPreset = appliedSpeedPreset;
      }
    } catch {
      onNotice?.('Network error updating download speed limit.');
      if (speedPreset !== 'custom') speedPreset = appliedSpeedPreset;
    } finally {
      speedBusy = false;
    }
  }

  async function loadStagingHealth(silent = false) {
    if (!isOwner || stagingLoading) return;
    stagingLoading = true;
    try {
      const res = await fetch('/api/v1/downloads/staging-health');
      if (res.ok) {
        stagingReport = await res.json();
      } else if (!silent) {
        const d = await res.json().catch(() => ({}));
        onNotice?.(d.detail || `Staging health scan failed (HTTP ${res.status}).`);
      }
    } catch {
      if (!silent) onNotice?.('Network error scanning staging directory.');
    } finally {
      stagingLoading = false;
    }
  }

  async function loadBlocklist() {
    const res = await fetch('/api/v1/blocklist').catch(() => null);
    if (res?.ok) blocklist = await res.json().catch(() => blocklist);
  }

  let autoRetry = $state(false);

  async function loadAutoRetry() {
    const res = await fetch('/api/v1/settings').catch(() => null);
    if (res?.ok) autoRetry = !!(await res.json().catch(() => ({}))).failed_download_auto_retry;
  }

  let mediaIssues = $state([]);

  async function loadIssues() {
    try {
      const res = await fetch('/api/v1/issues');
      if (res.ok) mediaIssues = await res.json();
    } catch {}
  }

  onMount(() => {
    pollLive();
    pollRequestProgress(true);
    loadIssues();
    if (isOwner) {
      loadStagingHealth(true);
      if (externalAppsActive) pollAppQueues();
      loadAutoRetry();
    }
    if (isOwner && section !== 'requests') loadBlocklist();
    if (section !== 'requests') loadHistory();
    let tickCount = 0;
    const timer = setInterval(() => {
      tickCount++;
      if (document.hidden || !connection.online) return;
      const inDownloads = (section !== 'requests' ? (appTab === 'downloads' || appTab === 'history') : tab === 'downloads');
      if (inDownloads && autoRefresh && Object.keys(rowBusy).length === 0) {
        // Built-in engine: 3s while active transfers exist, 15s when idle.
        const hasActiveLocal = liveItems.length > 0 || liveStats.active_count > 0 || liveStats.unpacking_count > 0;
        if (hasActiveLocal || tickCount % 5 === 0) {
          pollLive(true);
        }
        if (appTab === 'history' && tickCount % 5 === 0) loadHistory();
        // Sonarr/Radarr bridge: gentle cadence (15s active -> 60s idle), skipped in Vibarr Only mode.
        if (isOwner && externalAppsActive) {
          const appEvery = appQueueItems.length > 0 ? 5 : 20;
          if (tickCount % appEvery === 0) pollAppQueues();
        }
      } else if (tab === 'requests' && tickCount % 5 === 0 && mediaRequests.some((r) => r.status === 'approved')) {
        // Gentle 15s request status refresh only while approved requests are open.
        pollRequestProgress(true);
      }
    }, 3000);
    const stopReconnect = connection.onReconnect(() => pollLive(true));
    return () => {
      clearInterval(timer);
      clearTimeout(confirmBulkTimer);
      stopReconnect();
      activePollAbort?.abort();
    };
  });

  $effect(() => {
    if (historySub === 'client_failed' && liveFailed.length === 0) {
      historySub = 'all';
      if (appTab === 'history') dlFilter = 'history';
    } else if (historySub === 'seeding' && !liveTorrentsEnabled) {
      historySub = 'all';
      if (appTab === 'history') dlFilter = 'history';
    }
  });
</script>

{#snippet noMatches()}
  <div class="empty-inline">
    <Search size={18} />
    <span>{t('No downloads match your search.')}</span>
    <button type="button" class="v-btn-ghost xs-q" onclick={() => (dlSearch = '')}>{t('Clear search')}</button>
  </div>
{/snippet}

{#snippet pager()}
  {#if currentList.length > 0}
    <div class="dm-pager">
      <span class="dm-pager-count tnum">{fill(t('{a}–{b} of {n}'), { a: pageFrom, b: pageTo, n: currentList.length })}</span>
      {#if pageCount > 1}
        <div class="dm-pager-nav">
          <button type="button" class="icon-btn" aria-label={t('First page')} title={t('First page')} disabled={currentPage === 1} onclick={() => (dlPage = 1)}><ChevronsLeft size={13} /></button>
          <button type="button" class="icon-btn" aria-label={t('Previous page')} title={t('Previous page')} disabled={currentPage === 1} onclick={() => (dlPage = currentPage - 1)}><ChevronLeft size={13} /></button>
          <span class="dm-pager-page tnum">{fill(t('Page {a} of {b}'), { a: currentPage, b: pageCount })}</span>
          <button type="button" class="icon-btn" aria-label={t('Next page')} title={t('Next page')} disabled={currentPage === pageCount} onclick={() => (dlPage = currentPage + 1)}><ChevronRight size={13} /></button>
          <button type="button" class="icon-btn" aria-label={t('Last page')} title={t('Last page')} disabled={currentPage === pageCount} onclick={() => (dlPage = pageCount)}><ChevronsRight size={13} /></button>
        </div>
      {/if}
    </div>
  {/if}
{/snippet}

{#if section === 'requests'}
  <div class="v-page-head">
    <div>
      <p class="v-kicker">{isOwner ? 'HOUSEHOLD REQUESTS' : t('MY REQUESTS')}</p>
      <h2>{isOwner ? t('Household Requests') : t('My Requests')}</h2>
      <p>{isOwner ? t('Approve requests from household users or AI assistants to auto-add with multi-version slots.') : t('Ask for a movie or show and follow it here until it is ready to watch.')}</p>
    </div>
    <div class="v-head-actions">
      {#if mediaRequests.length > 0}
        <button type="button" class="v-btn-ghost" onclick={() => { onRefresh?.(); pollRequestProgress(); }} disabled={reqProgressLoading}>
          <RefreshCw size={14} /> {reqProgressLoading ? t('Updating…') : t('Refresh Status')}
        </button>
      {/if}
      {#if session.user?.role !== 'kid'}
        <button type="button" class="v-btn" onclick={() => (showNewReq = !showNewReq)}>
          {#if showNewReq}<X size={15} /> {t('Close')}{:else}<Plus size={15} /> {t('New Request')}{/if}
        </button>
      {/if}
    </div>
  </div>

  <RequestsPanel
    {mediaRequests}
    {mediaIssues}
    {reqProgress}
    {isOwner}
    playerEnabled={workspaceProfile.module_web_player !== false}
    {speedInBits}
    bind:showNewReq
    bind:newReqTitle
    bind:newReqType
    bind:newReqYear
    {onRefresh}
    onRequestsChanged={() => pollRequestProgress(true)}
    onIssuesChanged={loadIssues}
    {onWatchTitle}
    {onNotice}
  />
{:else}
  <AppShell
    name={t('Downloads')}
    icon={Download}
    accent="129, 140, 248"
    menu={downloadsMenu({
      isOwner,
      torrentsEnabled: effTorrentsEnabled,
      queueCount: liveItems.length,
      historyCount: (historyRows ? historyTotal : downloadQueue.length) + (liveTorrentsEnabled ? liveSeeding.length : 0),
      messagesCount: blocklist.length + (stagingReport?.findings?.length || 0),
      messagesAlert: (stagingReport?.findings?.length || 0) > 0,
    })}
    active={appTab === 'settings-vpn' && !effTorrentsEnabled ? 'settings' : appTab}
    onSelect={selectAppTab}
    {onBack}
  >
    {#snippet toolbar()}
      <DownloadsToolbar
        {liveStats}
        {liveTorrentsEnabled}
        {liveFreeDiskGB}
        {diskSpaceWarning}
        {isOwner}
        {polling}
        bind:speedInBits
        bind:autoRefresh
        bind:speedPreset
        bind:customSpeedMB
        {speedBusy}
        {bulkBusy}
        {confirmBulkAction}
        onRefreshLive={() => { pollLive(); if (isOwner) pollAppQueues(); }}
        {applySpeedLimit}
        {runBulkControl}
      />
    {/snippet}
    <SpeedLimitStrip {liveSpeedLimits} {confirmBulkAction} {speedInBits} />

    {#if liveErrors.length > 0}
      <div class="dl-banner warn"><AlertTriangle size={14} /> <span>{liveErrors.join(' · ')}</span></div>
    {/if}
    {#if diskBrakeOn}
      <div class="dl-banner warn" role="status">
        <HardDrive size={14} />
        <span><strong>{t('Low-Disk Safety Brake')}:</strong> {fill(t('{free} GB free is below the {floor} GB floor. New downloads wait until you free space or lower the floor in Settings → General.'), { free: liveFreeDiskGB.toFixed(1), floor: liveDiskFloorGB })}</span>
      </div>
    {:else if diskSpaceWarning}
      <div class="dl-banner warn">
        <HardDrive size={14} />
        <span><strong>{t('Low Staging Space Warning')}:</strong> {tf('{left} remaining ({free} GB free, {floor} GB floor).', { left: fmtSizeMB(liveStats.total_remaining_mb), free: fmtNum(liveFreeDiskGB, 1), floor: liveDiskFloorGB })}</span>
      </div>
    {/if}

    {#if appTab === 'downloads'}
      <CompactTransferTable
        {liveItems}
        liveLoaded={liveLoaded || !isOwner}
        {liveLoadFailed}
        onRetryLive={() => pollLive()}
        {filteredLiveItems}
        {pageItems}
        {selectedItems}
        {liveStats}
        {liveStrikes}
        {maxStrikes}
        {liveTorrentsEnabled}
        {hasDownloader}
        onOpenSettings={() => selectAppTab('settings')}
        {isOwner}
        {canDragReorder}
        {pageAllSelected}
        bind:dlSearch
        bind:dlFilter
        bind:dlSortBy
        bind:dlSortDir
        {dlPageSize}
        {onPageSizeChange}
        bind:density={dlDensity}
        {speedInBits}
        {rowBusy}
        {bulkBusy}
        {sweepingImport}
        bind:selectedKeys
        bind:bulkRemovePrompt
        bind:removePromptKey
        {controlItem}
        {runSelected}
        {clearSelection}
        {moveToPosition}
        {runImportSweep}
        {pager}
        {noMatches}
      />

      {#if isOwner && (appQueueItems.length > 0 || appQueueErrors.length > 0)}
        <div class="dl-app-pad">
          <AppQueuePanel {appQueueItems} {appQueueSummary} {appQueueErrors} {speedInBits} />
        </div>
      {/if}

    {:else if appTab === 'history'}
      <div class="dl-subbar">
        <div class="dl-subpills" role="tablist" aria-label={t('History status filter')}>
          <button type="button" role="tab" class="dl-subpill" class:active={historySub === 'all'} aria-selected={historySub === 'all'} onclick={() => selectHistorySub('all')}>
            <Layers size={14} /> {t('All')} <span class="tnum">({historyCounts.all})</span>
          </button>
          <button type="button" role="tab" class="dl-subpill" class:active={historySub === 'success'} aria-selected={historySub === 'success'} onclick={() => selectHistorySub('success')}>
            {t('Success')} <span class="tnum">({historyCounts.success})</span>
          </button>
          <button type="button" role="tab" class="dl-subpill" class:active={historySub === 'failed_all'} aria-selected={historySub === 'failed_all'} class:err={historyCounts.failed > 0} onclick={() => selectHistorySub('failed_all')}>
            <AlertTriangle size={14} /> {t('Failed')} <span class="tnum">({historyCounts.failed})</span>
          </button>
          <button type="button" role="tab" class="dl-subpill" class:active={historySub === 'pending'} aria-selected={historySub === 'pending'} onclick={() => selectHistorySub('pending')}>
            {t('In Progress')} <span class="tnum">({historyCounts.pending})</span>
          </button>
          {#if liveFailed.length > 0}
            <button type="button" role="tab" class="dl-subpill" class:active={historySub === 'client_failed'} aria-selected={historySub === 'client_failed'} class:err={liveFailed.length > 0} onclick={() => selectHistorySub('client_failed')}>
              <AlertTriangle size={14} /> {t('Client Failures')} <span class="tnum">({liveFailed.length})</span>
            </button>
          {/if}
          {#if historyRows && historyTotal > historyRows.length}
            <span class="dl-hist-note">{fill(t('Showing the newest {n} of {total}'), { n: historyRows.length, total: historyTotal })}</span>
          {/if}
          {#if liveTorrentsEnabled}
            <button type="button" role="tab" class="dl-subpill" class:active={historySub === 'seeding'} aria-selected={historySub === 'seeding'} onclick={() => selectHistorySub('seeding')}>
              <Sprout size={14} /> {t('Seeding')} <span class="tnum">({liveSeeding.length})</span>
            </button>
          {/if}
        </div>
        <div class="dl-subsearch">
          <Search size={15} class="dl-subsearch-ic" />
          <input
            id="dl-history-search"
            name="dl_history_search"
            type="search"
            class="dl-subsearch-in"
            placeholder={t('Filter history…')}
            aria-label={t('Filter history')}
            bind:value={dlSearch}
          />
          {#if dlSearch}
            <button type="button" class="dl-subsearch-clr" aria-label={t('Clear search')} onclick={() => (dlSearch = '')}><X size={14} /></button>
          {/if}
        </div>
      </div>

      {#if historySub === 'seeding'}
        <SeedingList {filteredSeeding} {pageItems} {dlSearch} {rowBusy} {isOwner} {controlItem} {pager} {noMatches} />
      {:else if historySub === 'client_failed'}
        <FailedList {filteredFailed} {pageItems} {dlSearch} {rowBusy} {isOwner} {controlItem} {pager} {noMatches} />
      {:else}
        <ImportHistoryList
          {filteredHistory}
          superseded={supersededHistory}
          {liveByKey}
          {pageItems}
          {dlSearch}
          {isOwner}
          bind:autoRetry
          {onPlayPath}
          {openImportModal}
          onRefresh={refreshHistoryToo}
          {onNotice}
          {pager}
          {noMatches}
        />
      {/if}

    {:else if appTab === 'messages'}
      <div class="dl-subbar">
        <div class="dl-subpills" role="tablist">
          <button type="button" role="tab" class="dl-subpill" class:active={messagesSub === 'blocklist'} aria-selected={messagesSub === 'blocklist'} onclick={() => selectMessagesSub('blocklist')}>
            <Ban size={13} /> {t('Blocklist')} <span class="tnum">({blocklist.length})</span>
          </button>
          {#if isOwner}
            <button type="button" role="tab" class="dl-subpill" class:active={messagesSub === 'staging'} aria-selected={messagesSub === 'staging'} class:err={(stagingReport?.findings?.length || 0) > 0} onclick={() => selectMessagesSub('staging')}>
              <Archive size={13} /> {t('Archive Health')} <span class="tnum">({stagingReport?.findings?.length || 0})</span>
            </button>
          {/if}
          {#if isOwner && effUsenetEnabled}
            <button type="button" role="tab" class="dl-subpill" class:active={messagesSub === 'providers'} aria-selected={messagesSub === 'providers'} onclick={() => selectMessagesSub('providers')}>
              <Server size={13} /> {t('Provider Stats')}
            </button>
          {/if}
          <button type="button" role="tab" class="dl-subpill" class:active={messagesSub === 'events'} aria-selected={messagesSub === 'events'} onclick={() => selectMessagesSub('events')}>
            <Radio size={13} /> {t('Event Log')} <span class="tnum">({liveEvents.length})</span>
          </button>
        </div>
      </div>

      {#if messagesSub === 'blocklist'}
        <BlocklistPanel {blocklist} bind:newBlockTitle bind:newBlockReason {loadBlocklist} {onNotice} />
      {:else if messagesSub === 'staging'}
        <div class="dl-app-pad">
          <StagingHealthPanel {stagingReport} {stagingLoading} {loadStagingHealth} {onNotice} />
        </div>
      {:else if messagesSub === 'providers' && isOwner}
        <div class="dl-app-pad">
          <ProviderScorecardPanel />
        </div>
      {:else}
        <EventLogPanel {liveEvents} {queuedJobs} />
      {/if}

    {:else if appTab === 'settings-vpn' && isOwner && effTorrentsEnabled}
      <div class="dl-app-pad dl-settings-wrap">
        <VpnSettings {isOwner} {onNotice} />
      </div>
    {:else if (appTab === 'settings' || appTab === 'settings-vpn') && isOwner}
      <div class="dl-app-pad dl-settings-wrap">
        <DownloadersSettings
          {downloadClients}
          {effTorrentsEnabled}
          {effUsenetEnabled}
          protocolLabel={effProtocolLabel}
          downloaderLabel={effDownloaderLabel}
          {onRefresh}
          {onNotice}
          {onOpenGeneral}
        />
      </div>
    {/if}
  </AppShell>
{/if}

{#if importTarget}
  <ImportModal {importTarget} onClose={() => (importTarget = null)} onRefresh={refreshHistoryToo} {onNotice} />
{/if}

<style>
  .dl-banner {
    display: flex;
    align-items: center;
    gap: 8px;
    padding: 8px 16px;
    font-size: 0.8rem;
  }
  .dl-banner.warn {
    background: rgba(245, 158, 11, 0.12);
    border-bottom: 1px solid rgba(245, 158, 11, 0.32);
    color: #fde68a;
  }
  .dl-subbar {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 12px;
    flex-wrap: wrap;
    padding: 10px 20px;
    background: rgba(13, 21, 38, 0.9);
    border-bottom: 1px solid rgba(148, 163, 184, 0.16);
  }
  .dl-subpills { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
  .dl-subpill {
    display: inline-flex;
    align-items: center;
    gap: 7px;
    height: 36px;
    padding: 0 13px;
    border-radius: 8px;
    border: 1px solid rgba(148, 163, 184, 0.2);
    background: rgba(15, 23, 42, 0.78);
    color: #cbd5e1;
    font-size: 0.88rem;
    font-weight: 600;
    cursor: pointer;
  }
  .dl-subpill.active {
    background: rgba(99, 102, 241, 0.24);
    border-color: rgba(129, 140, 248, 0.6);
    color: #fff;
  }
  .dl-subpill.err { border-color: rgba(244, 63, 94, 0.5); color: #fda4af; }
  .dl-subsearch { position: relative; width: 250px; }
  :global(.dl-subsearch-ic) { position: absolute; left: 11px; top: 50%; transform: translateY(-50%); color: #64748b; pointer-events: none; }
  .dl-subsearch-in {
    width: 100%; height: 36px; padding: 0 30px 0 34px; border-radius: 8px;
    border: 1px solid rgba(148, 163, 184, 0.22); background: rgba(2, 6, 23, 0.72); color: #f8fafc; font-size: 0.88rem;
  }
  .dl-subsearch-clr {
    position: absolute; right: 5px; top: 50%; transform: translateY(-50%); width: 26px; height: 26px;
    border: none; background: transparent; color: #94a3b8; display: grid; place-items: center; cursor: pointer;
  }
  .dl-app-pad { padding: 18px 20px; }
  .dl-settings-wrap { width: 100%; max-width: none; }
  .xs-q { padding: 5px 11px; font-size: 0.84rem; height: auto; }
  .empty-inline { margin: 16px 20px; display: flex; align-items: center; gap: 10px; padding: 16px; border-radius: 10px; background: rgba(15, 23, 42, 0.6); border: 1px dashed var(--stroke); color: var(--muted); font-size: 0.9rem; }
  .dm-pager { display: flex; align-items: center; justify-content: space-between; gap: 10px; flex-wrap: wrap; margin-top: 12px; font-size: 0.86rem; color: var(--muted); }
  .dm-pager-nav { display: inline-flex; align-items: center; gap: 4px; }
  .dm-pager-page { padding: 0 8px; color: var(--text); }
  .icon-btn {
    width: 28px; height: 28px; border-radius: 7px; border: 1px solid var(--stroke);
    background: rgba(15, 23, 42, 0.7); color: #cbd5e1; display: grid; place-items: center; cursor: pointer;
  }
  .icon-btn:hover:not(:disabled) { border-color: #818cf8; color: #fff; }
  .icon-btn:disabled { opacity: 0.35; cursor: not-allowed; }
  @media (max-width: 768px) {
    .dl-subbar { padding: 8px 12px; }
    .dl-subsearch { width: 100%; }
    .dl-app-pad { padding: 12px 12px calc(76px + env(safe-area-inset-bottom, 0px)); }
    .dm-pager-nav .icon-btn { width: 40px; height: 40px; }
  }
  .dl-hist-note { align-self: center; font-size: 0.8rem; color: #94a3b8; }
</style>
