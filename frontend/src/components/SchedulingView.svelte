<script>
  import { portal } from '../lib/portal.js';
  import { t, fmtNum, uiLocale, tf } from '../lib/i18n.svelte.js';
  import { friendlySummary } from './scheduleSummary.js';
  import { onMount, onDestroy } from 'svelte';
  import {
    ArrowLeft, CalendarClock, Recycle, History, Play, Plus, Save, X, Trash2,
    ShieldCheck, AlertTriangle, Eye, Clock, CheckCircle2, RotateCcw, BookmarkCheck, HardDrive
  } from '@lucide/svelte';
  import NumericSelect from './NumericSelect.svelte';
  import { router } from '../lib/stores/router.svelte.js';
  import { confirmAction } from '../lib/stores/confirm.svelte.js';

  let { initialTab = 'schedules', workspaceProfile = null, onBack, onNotice } = $props();

  let tab = $state('schedules');
  $effect(() => { if (initialTab) tab = initialTab; });

  let serverTime = $state(null);
  let schedules = $state([]);
  let history = $state([]);
  let rules = $state([]);
  let runs = $state([]);
  let trashItems = $state([]);
  let leavingSoon = $state([]);
  let storageCurrent = $state(null);
  let storageHistory = $state([]);
  let busyTrashId = $state(0);
  let busyKeepId = $state(0);
  let purgingExpired = $state(false);
  let loading = $state(true);
  let loadError = $state('');
  let pollTimer = null;

  const weekdayOptions = [
    { value: 0, label: 'Sunday' },
    { value: 1, label: 'Monday' },
    { value: 2, label: 'Tuesday' },
    { value: 3, label: 'Wednesday' },
    { value: 4, label: 'Thursday' },
    { value: 5, label: 'Friday' },
    { value: 6, label: 'Saturday' },
  ];
  const hourOptions = Array.from({ length: 24 }, (_, h) => ({
    value: h,
    label: `${String(h).padStart(2, '0')}:00`,
  }));
  const minuteOptions = [0, 15, 30, 45].map((m) => ({
    value: m,
    label: `:${String(m).padStart(2, '0')}`,
  }));

  let showAddRule = $state(false);
  let newName = $state('Prune Watched 1080p (>30d)');
  let newScope = $state('movie');
  let availableProfiles = $state([]);
  let selectedProfiles = $state([]);
  let selectedRes = $state(['1080p', '720p']);
  let newWatchedDays = $state(30);
  let newAddedDays = $state(14);
  let newGraceDays = $state(0);
  let newRequireWatched = $state(true);
  let newKeep4K = $state(true);
  let newProtectKids = $state(true);
  let newKeepLast = $state(true);
  let savingSchedIds = $state({});
  let runningSchedId = $state(0);

  const graceDaysOptions = [
    { value: 0, label: '0 days (Immediate)' },
    { value: 3, label: '3 days (Leaving Soon)' },
    { value: 7, label: '7 days (Recommended)' },
    { value: 14, label: '14 days' },
    { value: 30, label: '30 days' },
  ];

  const CLEANUP_RES_OPTIONS = ['2160p', '1080p', '720p', '480p'];
  const maxItemsPerRunOptions = [
    { value: 1, label: '1 item' },
    { value: 3, label: '3 items (Balanced)' },
    { value: 5, label: '5 items' },
    { value: 10, label: '10 items (Max)' },
  ];
  const minRetryHoursOptions = [
    { value: 0, label: 'Off (No cooldown)' },
    { value: 6, label: '6 hours (Recommended)' },
    { value: 12, label: '12 hours' },
    { value: 24, label: '24 hours' },
    { value: 48, label: '48 hours' },
  ];
  const maxActiveQueueOptions = [
    { value: 0, label: 'Off (Unlimited)' },
    { value: 5, label: '5 active' },
    { value: 10, label: '10 active (Recommended)' },
    { value: 20, label: '20 active' },
    { value: 50, label: '50 active' },
  ];
  const dailyDownloadGBOptions = [
    { value: 0, label: 'Off (Unlimited)' },
    { value: 50, label: '50 GB / day' },
    { value: 100, label: '100 GB / day' },
    { value: 250, label: '250 GB / day' },
    { value: 500, label: '500 GB / day' },
  ];
  const quietHoursOptions = [
    { value: '', label: 'Off (Run anytime)', start: -1, end: -1 },
    { value: '18-23', label: 'Evenings (18:00–23:00)', start: 18, end: 23 },
    { value: '8-22', label: 'Daytime (08:00–22:00)', start: 8, end: 22 },
    { value: '0-6', label: 'Late night (00:00–06:00)', start: 0, end: 6 },
  ];
  function quietHoursKey(payload) {
    const s = Number(payload?.quiet_start_hour);
    const e = Number(payload?.quiet_end_hour);
    if (!Number.isFinite(s) || !Number.isFinite(e) || s < 0 || e < 0 || s === e) return '';
    return `${s}-${e}`;
  }
  const watchedDaysOptions = [
    { value: 7, label: '7 days' },
    { value: 14, label: '14 days' },
    { value: 30, label: '30 days (Recommended)' },
    { value: 60, label: '60 days' },
    { value: 90, label: '90 days' },
    { value: 180, label: '180 days' },
    { value: 365, label: '365 days' },
  ];
  const addedDaysOptions = [
    { value: 0, label: '0 days (No grace)' },
    { value: 7, label: '7 days' },
    { value: 14, label: '14 days (Recommended)' },
    { value: 30, label: '30 days' },
    { value: 90, label: '90 days' },
  ];

  function toggleChip(list, item) {
    return list.includes(item) ? list.filter((x) => x !== item) : [...list, item];
  }

  let activePreviewRun = $state(null);
  let previewItems = $state([]);
  let previewFilter = $state('all');
  let previewLoading = $state(false);

  let applyTarget = $state(null); // { rule, run }
  let deleteConfirmText = $state('');
  let applying = $state(false);

  const taskMeta = {
    disk_sweep: { label: 'System Health & Low-Disk Safety Brake', desc: 'Reclaims expired job leases and checks free disk space against your safety floor.' },
    swaparr_sweep: { label: 'Queue Guard Sweep', desc: 'Checks live download clients for stalled/slow items, seeding targets, and applies strike rules.' },
    verified_backup: { label: 'Verified SQLite Auto-Backup', desc: 'Runs VACUUM INTO + integrity_check and keeps the latest automatic snapshots.' },
    smart_cleanup: { label: 'Smart Storage Cleanup Rules', desc: 'Evaluates enabled pruning rules (defaults to safe Dry-Run preview).' },
    creator_sync: { label: 'Creator Channels Metadata Sync', desc: 'Queues yt-dlp flat-playlist sync jobs for monitored YouTube channels.' },
    missing_hunt: { label: 'Automated Missing Hunt', desc: 'Searches monitored missing movie slots & aired episodes, auto-pushing accepted releases to your download clients (Dry-Run until armed).' },
  };

  const presets = [
    { value: 'every_5m', label: 'Every 5 min' },
    { value: 'every_15m', label: 'Every 15 min' },
    { value: 'every_30m', label: 'Every 30 min' },
    { value: 'hourly', label: 'Hourly' },
    { value: 'every_6h', label: 'Every 6 hours' },
    { value: 'daily', label: 'Daily' },
    { value: 'weekly', label: 'Weekly' },
  ];

  function isTaskRelevant(sc) {
    if (sc?.enabled) return true;
    if (!workspaceProfile) return true;
    switch (sc?.task) {
      case 'creator_sync':
        return workspaceProfile.module_creators !== false;
      case 'swaparr_sweep':
        return workspaceProfile.module_queue_guard !== false;
      case 'smart_cleanup':
        return workspaceProfile.module_cleanup !== false;
      case 'missing_hunt':
        return workspaceProfile.stack_mode !== 'apps_only';
      default:
        return true;
    }
  }

  let visibleSchedules = $derived(schedules.filter(isTaskRelevant));
  let cleanupOn = $derived(!workspaceProfile || workspaceProfile.module_cleanup !== false);
  // Deleting a title with its files fills the recycle bin with the tool off too.
  let cleanupVisible = $derived(cleanupOn || tab === 'cleanup' || trashItems.length > 0);

  let filteredPreviewItems = $derived(
    previewItems.filter((it) => previewFilter === 'all' || it.action === previewFilter)
  );

  let loadSeq = 0;

  async function loadAll(silent = false) {
    const seq = ++loadSeq;
    if (!silent) loading = true;
    loadError = '';
    try {
      const [tRes, sRes, hRes, rRes, runRes, pRes, trRes, lsRes, shRes] = await Promise.all([
        fetch('/api/v1/system/time'),
        fetch('/api/v1/system/schedules'),
        fetch('/api/v1/system/schedules/history?limit=40'),
        fetch('/api/v1/cleanup/rules'),
        fetch('/api/v1/cleanup/runs?limit=20'),
        fetch('/api/v1/decision/profiles'),
        fetch('/api/v1/cleanup/trash'),
        fetch('/api/v1/cleanup/leaving-soon'),
        fetch('/api/v1/cleanup/storage-history?days=30'),
      ]);
      if (seq !== loadSeq) return;
      const [
        nextServerTime,
        nextSchedules,
        nextHistory,
        nextRules,
        nextRuns,
        nextProfilesData,
        nextTrash,
        nextLeavingSoon,
        nextStorage,
      ] = await Promise.all([
        tRes.ok ? tRes.json().catch(() => null) : Promise.resolve(null),
        sRes.ok ? sRes.json().catch(() => null) : Promise.resolve(null),
        hRes.ok ? hRes.json().catch(() => null) : Promise.resolve(null),
        rRes.ok ? rRes.json().catch(() => null) : Promise.resolve(null),
        runRes.ok ? runRes.json().catch(() => null) : Promise.resolve(null),
        pRes.ok ? pRes.json().catch(() => ({})) : Promise.resolve(null),
        trRes.ok ? trRes.json().catch(() => null) : Promise.resolve(null),
        lsRes.ok ? lsRes.json().catch(() => null) : Promise.resolve(null),
        shRes.ok ? shRes.json().catch(() => ({})) : Promise.resolve(null),
      ]);
      if (seq !== loadSeq) return;
      if (tRes.ok && nextServerTime !== null) serverTime = nextServerTime;
      if (sRes.ok && nextSchedules !== null) schedules = nextSchedules;
      else if (!sRes.ok) loadError = tf('Unable to load schedules (HTTP {status}).', { status: sRes.status });
      if (hRes.ok && nextHistory !== null) history = nextHistory;
      if (rRes.ok && nextRules !== null) rules = nextRules;
      if (runRes.ok && nextRuns !== null) runs = nextRuns;
      if (pRes.ok && nextProfilesData !== null) {
        availableProfiles = nextProfilesData.profiles || (Array.isArray(nextProfilesData) ? nextProfilesData : []);
      }
      if (trRes.ok && nextTrash !== null) trashItems = nextTrash;
      if (lsRes.ok && nextLeavingSoon !== null) leavingSoon = nextLeavingSoon;
      if (shRes.ok && nextStorage !== null) {
        storageCurrent = nextStorage.current || null;
        storageHistory = Array.isArray(nextStorage.history) ? nextStorage.history : [];
      }
    } catch {
      if (seq !== loadSeq) return;
      loadError = t('Network error loading schedules and cleanup rules.');
    } finally {
      if (seq === loadSeq) loading = false;
    }
  }

  function startRunPoll() {
    if (pollTimer) clearInterval(pollTimer);
    let ticks = 0;
    const id = setInterval(async () => {
      ticks++;
      await loadAll(true);
      const anyRunning = schedules.some((x) => x.last_status === 'running');
      if (!anyRunning || ticks >= 15) {
        clearInterval(id);
        if (pollTimer === id) pollTimer = null;
      }
    }, 1500);
    pollTimer = id;
  }

  onDestroy(() => {
    if (pollTimer) {
      clearInterval(pollTimer);
      pollTimer = null;
    }
  });

  async function updateSchedule(sc, patch) {
    if (savingSchedIds[sc.id]) return;
    savingSchedIds = { ...savingSchedIds, [sc.id]: true };
    try {
      const res = await fetch(`/api/v1/system/schedules/${sc.id}`, {
        method: 'PATCH',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(patch),
      });
      if (res.ok) {
        const updated = await res.json();
        schedules = schedules.map((x) => (x.id === sc.id ? updated : x));
        onNotice?.(tf('Updated schedule for {name}.', { name: t(taskMeta[sc.task]?.label || sc.task) }));
      } else {
        const d = await res.json().catch(() => ({}));
        onNotice?.(d.detail || tf('Failed to update schedule (HTTP {status}).', { status: res.status }));
        await loadAll();
      }
    } catch {
      onNotice?.(t('Network error updating schedule.'));
      await loadAll();
    } finally {
      const next = { ...savingSchedIds };
      delete next[sc.id];
      savingSchedIds = next;
    }
  }

  // A scheduled run deletes only when both this schedule and the rule are live.
  async function toggleCleanupSchedule(sc) {
    const isDry = sc.payload?.dry_run !== false;
    if (isDry) {
      const ok = await confirmAction({
        title: t('Storage Cleanup'),
        message: t('Let scheduled cleanup delete files? Each run will move files that match your armed rules to the recycle bin, and permanently delete recycle bin files whose restore time has passed.'),
        confirmLabel: t('Arm Live'),
        tone: 'warning',
      });
      if (!ok) return;
    }
    await updateSchedule(sc, { payload: { ...(sc.payload || {}), dry_run: !isDry } });
  }

  async function runScheduleNow(sc) {
    if (runningSchedId === sc.id) return;
    runningSchedId = sc.id;
    try {
      const res = await fetch(`/api/v1/system/schedules/${sc.id}/run`, { method: 'POST' });
      if (res.ok) {
        onNotice?.(tf('Started {name}.', { name: t(taskMeta[sc.task]?.label || sc.task) }));
        await loadAll(true);
        startRunPoll();
      } else {
        const d = await res.json().catch(() => ({}));
        onNotice?.(d.detail || t('Could not start task.'));
      }
    } catch {
      onNotice?.(t('Network error starting scheduled task.'));
    } finally {
      if (runningSchedId === sc.id) runningSchedId = 0;
    }
  }

  async function restoreTrash(item) {
    if (busyTrashId === item.id) return;
    busyTrashId = item.id;
    try {
      const res = await fetch(`/api/v1/cleanup/trash/${item.id}/restore`, { method: 'POST' });
      const d = await res.json().catch(() => ({}));
      if (res.ok) {
        onNotice?.(tf('Restored “{name}” back to your library.', { name: item.title_name || item.original_rel_path }));
        await loadAll(true);
      } else {
        onNotice?.(d.detail ? t(d.detail) : t('Could not restore item.'));
      }
    } catch {
      onNotice?.(t('Network error restoring item from Recycle Bin.'));
    } finally {
      busyTrashId = 0;
    }
  }

  async function purgeTrash(item) {
    if (busyTrashId === item.id) return;
    const ok = await confirmAction({
      title: t('Delete Forever'),
      message: tf('Permanently delete “{name}” from the Recycle Bin? This cannot be undone.', { name: item.title_name || item.original_rel_path }),
      confirmLabel: t('Delete Forever'),
      tone: 'danger',
    });
    if (!ok) return;
    busyTrashId = item.id;
    try {
      const res = await fetch(`/api/v1/cleanup/trash/${item.id}`, { method: 'DELETE' });
      if (res.ok) {
        onNotice?.(t('Permanently deleted item from Recycle Bin.'));
        await loadAll(true);
      } else {
        onNotice?.((await res.json().catch(() => ({}))).detail || t('Failed to delete item.'));
      }
    } catch {
      onNotice?.(t('Network error deleting item from Recycle Bin.'));
    } finally {
      busyTrashId = 0;
    }
  }

  async function purgeExpiredTrash() {
    if (purgingExpired) return;
    purgingExpired = true;
    try {
      const res = await fetch('/api/v1/cleanup/trash/purge-expired', { method: 'POST' });
      const d = await res.json().catch(() => ({}));
      if (res.ok) {
        onNotice?.(tf('Purged {n} expired recycle bin item(s) ({size} freed).', { n: d.purged_count || 0, size: fmtGB(d.freed_bytes || 0) }));
        await loadAll(true);
      } else {
        onNotice?.(d.detail || t('Failed to purge expired recycle bin items.'));
      }
    } catch {
      onNotice?.(t('Network error purging expired recycle bin items.'));
    } finally {
      purgingExpired = false;
    }
  }

  async function keepLeavingSoon(item) {
    if (busyKeepId === item.id) return;
    busyKeepId = item.id;
    try {
      const res = await fetch(`/api/v1/cleanup/leaving-soon/${item.id}/keep`, { method: 'POST' });
      if (res.ok) {
        onNotice?.(tf('Pinned “{name}” — it is now protected from cleanup.', { name: item.title_name }));
        await loadAll(true);
      } else {
        onNotice?.((await res.json().catch(() => ({}))).detail || t('Could not keep item.'));
      }
    } catch {
      onNotice?.(t('Network error pinning item.'));
    } finally {
      busyKeepId = 0;
    }
  }

  let creatingRule = $state(false);
  let togglingRuleId = $state(0);

  async function createRule(e) {
    e.preventDefault();
    if (creatingRule) return;
    creatingRule = true;
    try {
      const res = await fetch('/api/v1/cleanup/rules', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          name: newName,
          media_scope: newScope,
          match_profiles_csv: selectedProfiles.join(','),
          match_resolutions_csv: selectedRes.join(','),
          min_days_since_watched: Number(newWatchedDays) || 30,
          min_days_since_added: Number(newAddedDays) || 0,
          grace_days: Number(newGraceDays) || 0,
          require_watched: newRequireWatched,
          keep_4k: newKeep4K,
          protect_kids: newProtectKids,
          keep_last_copy: newKeepLast,
        }),
      });
      const d = await res.json().catch(() => ({}));
      if (res.ok) {
        showAddRule = false;
        onNotice?.(tf('Created cleanup rule “{name}” in safe Dry-Run mode.', { name: d.name }));
        await loadAll();
      } else {
        onNotice?.(d.detail || t('Failed to create rule.'));
      }
    } catch {
      onNotice?.(t('Network error creating cleanup rule.'));
    } finally {
      creatingRule = false;
    }
  }

  async function toggleRuleDryRun(r) {
    if (togglingRuleId === r.id) return;
    const nextDry = !r.dry_run;
    if (!nextDry) {
      const ok = await confirmAction({
        title: t('Arm Live'),
        message: `${t('Arm this cleanup rule for LIVE file deletion? Matching media will be pruned when the rule runs.')}\n\n${r.name}`,
        confirmLabel: t('Arm Live'),
        tone: 'warning',
      });
      if (!ok) return;
    }
    togglingRuleId = r.id;
    try {
      const res = await fetch(`/api/v1/cleanup/rules/${r.id}`, {
        method: 'PATCH',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ dry_run: nextDry, confirm_live: !nextDry }),
      });
      if (res.ok) {
        const u = await res.json();
        rules = rules.map((x) => (x.id === r.id ? u : x));
        onNotice?.(u.dry_run ? tf('Rule “{name}” switched back to Dry-Run.', { name: u.name }) : tf('Rule “{name}” armed for LIVE deletion.', { name: u.name }));
        const sc = visibleSchedules.find((x) => x.task === 'smart_cleanup');
        if (!u.dry_run && sc && sc.payload?.dry_run !== false) await toggleCleanupSchedule(sc);
      } else {
        const d = await res.json().catch(() => ({}));
        onNotice?.(d.detail || t('Could not update rule mode.'));
      }
    } catch {
      onNotice?.(t('Network error updating rule mode.'));
    } finally {
      togglingRuleId = 0;
    }
  }

  let deletingRuleId = $state(0);

  async function deleteRule(r) {
    if (deletingRuleId) return;
    const ok = await confirmAction({
      title: t('Delete rule'),
      message: `${t('Delete this cleanup rule? Its settings cannot be recovered.')}\n\n${r.name}`,
      confirmLabel: t('Delete'),
      tone: 'danger',
    });
    if (!ok) return;
    deletingRuleId = r.id;
    try {
      const res = await fetch(`/api/v1/cleanup/rules/${r.id}`, { method: 'DELETE' });
      if (!res.ok) {
        const d = await res.json().catch(() => ({}));
        onNotice?.(d.detail || t('Could not delete the cleanup rule.'));
        return;
      }
      onNotice?.(t('Cleanup rule removed.'));
      await loadAll();
    } catch {
      onNotice?.(t('Could not delete the cleanup rule.'));
    } finally {
      deletingRuleId = 0;
    }
  }

  let inspectSeq = 0;
  let previewSeq = 0;

  async function previewRule(r) {
    const seq = ++inspectSeq;
    const pSeq = ++previewSeq;
    previewLoading = true;
    try {
      const res = await fetch(`/api/v1/cleanup/rules/${r.id}/preview`, { method: 'POST' });
      const data = await res.json().catch(() => ({}));
      if (seq !== inspectSeq) return;
      if (res.ok) {
        activePreviewRun = data.run;
        previewItems = data.items || [];
        previewFilter = 'all';
        onNotice?.(tf('Preview complete: {eligible} eligible, {protected} protected.', { eligible: data.run.candidates, protected: data.run.protected }));
        await loadAll();
      } else {
        onNotice?.(data.detail || t('Preview failed. Set the Media Library Root in Settings → Root Folders & Paths, then try again.'));
      }
    } catch {
      if (seq === inspectSeq) onNotice?.(t('Network error running cleanup preview.'));
    } finally {
      if (pSeq === previewSeq) previewLoading = false;
    }
  }

  async function inspectRun(run) {
    const seq = ++inspectSeq;
    activePreviewRun = run;
    previewItems = [];
    previewFilter = 'all';
    try {
      const res = await fetch(`/api/v1/cleanup/runs/${run.id}/items`);
      if (seq !== inspectSeq) return;
      if (res.ok) {
        const items = await res.json();
        if (seq === inspectSeq) previewItems = items;
      } else {
        const d = await res.json().catch(() => ({}));
        onNotice?.(d.detail || t('Could not load cleanup preview items.'));
      }
    } catch {
      if (seq === inspectSeq) onNotice?.(t('Network error loading cleanup preview items.'));
    }
  }

  async function executeApply() {
    if (!applyTarget || deleteConfirmText !== 'DELETE') return;
    applying = true;
    try {
      const res = await fetch(`/api/v1/cleanup/rules/${applyTarget.rule.id}/apply`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ preview_run_id: applyTarget.run.id, confirm: 'DELETE' }),
      });
      const data = await res.json().catch(() => ({}));
      if (res.ok) {
        onNotice?.(tf('Applied cleanup: deleted {n} file(s), reclaimed {size}.', { n: data.deleted, size: fmtGB(data.bytes_reclaimed) }));
        applyTarget = null;
        deleteConfirmText = '';
        await loadAll();
        await inspectRun(data);
      } else {
        onNotice?.(data.detail || t('Apply refused.'));
      }
    } catch {
      onNotice?.(t('Network error applying cleanup rule.'));
    } finally {
      applying = false;
    }
  }

  function fmtGB(bytes) {
    if (!bytes || bytes <= 0) return '0.00 GB';
    return `${fmtNum((bytes / (1024 * 1024 * 1024)), 2)} GB`;
  }

  function fmtShortTS(iso) {
    if (!iso) return t('Never');
    try {
      return new Date(iso).toLocaleString(uiLocale(), { month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit' });
    } catch { return iso; }
  }

  function statusClass(st) {
    switch (st) {
      case 'ok': case 'deleted': return 'st-green';
      case 'running': return 'st-indigo';
      case 'skipped': case 'would_delete': return 'st-amber';
      case 'error': case 'failed': case 'refused': return 'st-red';
      default: return 'st-slate';
    }
  }

  onMount(() => {
    loadAll();
    return () => {
      if (pollTimer) clearInterval(pollTimer);
    };
  });
</script>

{#snippet recycleBin()}
    <section class="v-card sched-card">
      <div class="card-head">
        <div>
          <p class="v-kicker">{t('7-DAY UNDO SAFETY NET')}</p>
          <h3>{t('Library Recycle Bin')} <span class="tnum">({trashItems.length})</span></h3>
        </div>
        {#if trashItems.length > 0}
          <button type="button" class="v-btn-ghost xs-b" disabled={purgingExpired} onclick={purgeExpiredTrash}>
            <Trash2 size={12} /> {purgingExpired ? t('Purging…') : t('Purge Expired')}
          </button>
        {/if}
      </div>
      {#if trashItems.length === 0}
        <p class="muted">{t('Recycle Bin is empty. When a Live cleanup rule removes a file, it moves safely here for 7 days so you can restore it in one click.')}</p>
      {:else}
        <div class="tbl-scroll">
          <table class="cl-tbl">
            <thead><tr><th>{t('Title')}</th><th>{t('Size')}</th><th>{t('Auto-Purges')}</th><th>{t('Actions')}</th></tr></thead>
            <tbody>
              {#each trashItems as ti (ti.id)}
                <tr>
                  <td><strong>{ti.title_name || ti.original_rel_path}</strong><div class="sub-p">{ti.original_rel_path}</div></td>
                  <td class="tnum">{fmtGB(ti.size_bytes)}</td>
                  <td class="tnum">{ti.expires_at.slice(0, 10)}</td>
                  <td>
                    <div style="display:flex; gap:6px; flex-wrap:wrap;">
                      <button type="button" class="v-btn xs-b" disabled={busyTrashId === ti.id} onclick={() => restoreTrash(ti)}>
                        <RotateCcw size={12} /> {t('Restore')}
                      </button>
                      <button type="button" class="del-act xs-b" disabled={busyTrashId === ti.id} onclick={() => purgeTrash(ti)}>
                        <Trash2 size={12} /> {t('Delete Forever')}
                      </button>
                    </div>
                  </td>
                </tr>
              {/each}
            </tbody>
          </table>
        </div>
      {/if}
    </section>
{/snippet}

<svelte:window onkeydown={(e) => { if (e.key === 'Escape') { if (applyTarget && !applying) applyTarget = null; } }} />

<div class="sc-wrap">
  <div class="crumb-bar">
    <div class="crumb-left">
      <button type="button" class="crumb-back" onclick={onBack}><ArrowLeft size={14} /> Back</button>
      <span class="crumb-path"><CalendarClock size={14} class="c-ic" /> {t('Automation')} <span class="c-sep">›</span> <strong>{t(tab === 'cleanup' ? (cleanupOn ? 'Storage Cleanup' : 'Library Recycle Bin') : tab === 'history' ? 'Run History' : 'Scheduling')}</strong></span>
    </div>
    <div class="crumb-r">
      {#if serverTime}
        <span class="time-pill tnum"><Clock size={12} /> {serverTime.tz} · {serverTime.now}</span>
      {/if}
    </div>
  </div>

  <p class="view-intro">
    {#if tab === 'cleanup'}Free up disk space safely: rules preview what they would remove first, and nothing is deleted until you confirm.
    {:else if tab === 'history'}A record of every scheduled task Vibarr ran, when it ran, and how it went.
    {:else}Choose when Vibarr's background jobs run, like library scans, searches and backups.{/if}
  </p>

  <div class="tab-bar" role="tablist">
    <button type="button" role="tab" class="tab-btn" class:active={tab === 'schedules'} aria-selected={tab === 'schedules'} onclick={() => (tab = 'schedules')}>
      <CalendarClock size={14} /> Scheduled Tasks <span class="tnum">({visibleSchedules.length})</span>
    </button>
    {#if cleanupVisible}
      <button type="button" role="tab" class="tab-btn" class:active={tab === 'cleanup'} aria-selected={tab === 'cleanup'} onclick={() => (tab = 'cleanup')}>
        <Recycle size={14} /> {cleanupOn ? t('Storage Cleanup') : t('Library Recycle Bin')} <span class="tnum">({cleanupOn ? rules.length : trashItems.length})</span>
      </button>
    {/if}
    <button type="button" role="tab" class="tab-btn" class:active={tab === 'history'} aria-selected={tab === 'history'} onclick={() => (tab = 'history')}>
      <History size={14} /> Run History <span class="tnum">({history.length})</span>
    </button>
  </div>

  {#if loadError}
    <div class="v-card sched-err-card" role="alert">
      <AlertTriangle size={15} />
      <span>{loadError}</span>
      <button type="button" class="v-btn-ghost xs-b" onclick={() => loadAll()}>Retry</button>
    </div>
  {/if}

  {#if tab === 'schedules'}
    <section class="v-card sched-card">
      <div class="card-head">
        <div>
          <h3>Recurring Background Tasks</h3>
        </div>
      </div>

      {#if loading}
        <p class="muted">Loading schedules…</p>
      {:else}
        <div class="sched-list">
          {#each visibleSchedules as sc (sc.id)}
            <div class="sched-row">
              <div class="sc-toggle">
                <label class="v-switch">
                  <input id="sched-enabled-{sc.task}" aria-label={t(taskMeta[sc.task]?.label || sc.task)} type="checkbox" name="sched_enabled_{sc.task}" checked={sc.enabled} onchange={(e) => updateSchedule(sc, { enabled: e.currentTarget.checked })} />
                  <span class="v-switch-track"></span>
                </label>
              </div>
              <div class="sc-info">
                <div class="sc-title-row">
                  <strong>{t(taskMeta[sc.task]?.label || sc.task)}</strong>
                  <span class="st-pill {statusClass(sc.last_status)}" title={sc.last_error || friendlySummary(sc.last_summary, t)}>{sc.last_status}</span>
                  {#if sc.task === 'missing_hunt'}
                    {@const isDry = sc.payload?.dry_run !== false}
                    <span class="st-pill {isDry ? 'st-amber' : 'st-green'}">{isDry ? 'DRY-RUN' : 'LIVE AUTO-GRAB'}</span>
                  {/if}
                  {#if sc.task === 'smart_cleanup'}
                    {@const isDry = sc.payload?.dry_run !== false}
                    <span class="st-pill {isDry ? 'st-amber' : 'st-red'}">{isDry ? t('DRY RUN') : t('LIVE')}</span>
                  {/if}
                </div>
                <p class="sc-desc">{t(taskMeta[sc.task]?.desc || '')}</p>
                <div class="sc-meta tnum">
                  <span>{t('Last:')} {fmtShortTS(sc.last_run_at)}</span>
                  <span>·</span>
                  <span>{t('Next:')} {fmtShortTS(sc.next_run_at)}</span>
                  {#if sc.last_summary}<span>·</span><span class="sc-sum">{friendlySummary(sc.last_summary, t)}</span>{/if}
                </div>
                {#if sc.last_status === 'error' && sc.last_error}
                  <p class="sc-err-inline" role="alert">{sc.last_error}</p>
                {/if}
                {#if sc.task === 'missing_hunt'}
                  {@const isDry = sc.payload?.dry_run !== false}
                  <div class="mh-opts">
                    <div class="mh-max-lbl">
                      <label for="sched-{sc.task}-max">{t('Max items / run')}</label>
                      <div class="mh-num-sel">
                        <NumericSelect
                          id={`sched-${sc.task}-max`}
                          name={`sched_${sc.task}_max_items`}
                          value={sc.payload?.max_items_per_run ?? 3}
                          options={maxItemsPerRunOptions}
                          min={1}
                          max={10}
                          unit="items"
                          onchange={(v) => {
                            const clamped = Math.max(1, Math.min(10, Number(v) || 3));
                            updateSchedule(sc, { payload: { ...(sc.payload || {}), dry_run: isDry, max_items_per_run: clamped } });
                          }}
                        />
                      </div>
                    </div>
                    <div class="mh-max-lbl">
                      <label for="sched-{sc.task}-cooldown">{t('Retry cooldown')}</label>
                      <div class="mh-num-sel">
                        <NumericSelect
                          id={`sched-${sc.task}-cooldown`}
                          name={`sched_${sc.task}_min_retry_hours`}
                          value={sc.payload?.min_retry_hours ?? 6}
                          options={minRetryHoursOptions}
                          min={0}
                          max={720}
                          unit="hrs"
                          onchange={(v) => {
                            const clamped = Math.max(0, Math.min(720, Number(v) || 0));
                            updateSchedule(sc, { payload: { ...(sc.payload || {}), dry_run: isDry, min_retry_hours: clamped } });
                          }}
                        />
                      </div>
                    </div>
                    <div class="mh-max-lbl">
                      <label for="sched-{sc.task}-qbrake">{t('Queue brake')}</label>
                      <div class="mh-num-sel">
                        <NumericSelect
                          id={`sched-${sc.task}-qbrake`}
                          name={`sched_${sc.task}_max_active_queue`}
                          value={sc.payload?.max_active_queue ?? 10}
                          options={maxActiveQueueOptions}
                          min={0}
                          max={500}
                          unit="active"
                          onchange={(v) => {
                            const clamped = Math.max(0, Math.min(500, Number(v) || 0));
                            updateSchedule(sc, { payload: { ...(sc.payload || {}), dry_run: isDry, max_active_queue: clamped } });
                          }}
                        />
                      </div>
                    </div>
                    <div class="mh-max-lbl">
                      <label for="sched-{sc.task}-dailygb">{t('Daily GB cap')}</label>
                      <div class="mh-num-sel">
                        <NumericSelect
                          id={`sched-${sc.task}-dailygb`}
                          name={`sched_${sc.task}_daily_download_gb`}
                          value={sc.payload?.daily_download_gb ?? 0}
                          options={dailyDownloadGBOptions}
                          min={0}
                          max={100000}
                          unit="GB"
                          onchange={(v) => {
                            const clamped = Math.max(0, Math.min(100000, Number(v) || 0));
                            updateSchedule(sc, { payload: { ...(sc.payload || {}), dry_run: isDry, daily_download_gb: clamped } });
                          }}
                        />
                      </div>
                    </div>
                    <div class="mh-max-lbl">
                      <label for="sched-{sc.task}-quiet">{t('Quiet hours')}</label>
                      <div class="mh-num-sel">
                        <select
                          id="sched-{sc.task}-quiet"
                          name="sched_{sc.task}_quiet_hours"
                          class="v-input"
                          value={quietHoursKey(sc.payload)}
                          onchange={(e) => {
                            const opt = quietHoursOptions.find((o) => o.value === e.currentTarget.value) || quietHoursOptions[0];
                            updateSchedule(sc, {
                              payload: {
                                ...(sc.payload || {}),
                                dry_run: isDry,
                                quiet_start_hour: opt.start,
                                quiet_end_hour: opt.end,
                              },
                            });
                          }}
                        >
                          {#each quietHoursOptions as qh}
                            <option value={qh.value}>{t(qh.label)}</option>
                          {/each}
                        </select>
                      </div>
                    </div>
                    <button
                      type="button"
                      class="v-btn-ghost xs-b"
                      title={sc.payload?.include_upgrades
                        ? 'Also hunts quality upgrades for available movies below their Intent Profile cutoff (+15 score margin prevents loops)'
                        : 'Missing titles only — click to also hunt quality upgrades for cutoff-unmet movies'}
                      onclick={() => {
                        updateSchedule(sc, {
                          payload: {
                            ...(sc.payload || {}),
                            dry_run: isDry,
                            include_upgrades: !sc.payload?.include_upgrades,
                          },
                        });
                      }}
                    >
                      {sc.payload?.include_upgrades ? t('Upgrades: ON') : t('Missing Only')}
                    </button>
                    <button
                      type="button"
                      class="v-btn-ghost xs-b"
                      onclick={async () => {
                        if (isDry) {
                          const ok = await confirmAction({
                            title: t('Automated Missing Hunt'),
                            message: t('Arm Automated Missing Hunt for LIVE grabs? Accepted releases will be pushed to your enabled download clients automatically.'),
                            confirmLabel: t('Arm Live'),
                            tone: 'warning',
                          });
                          if (!ok) return;
                        }
                        updateSchedule(sc, { payload: { ...(sc.payload || {}), dry_run: !isDry, max_items_per_run: sc.payload?.max_items_per_run ?? 3 } });
                      }}
                    >
                      {isDry ? t('Arm Live') : t('Switch to Dry-Run')}
                    </button>
                  </div>
                {/if}
                {#if sc.task === 'smart_cleanup'}
                  <div class="mh-opts">
                    <button type="button" class="v-btn-ghost xs-b" disabled={!!savingSchedIds[sc.id]} onclick={() => toggleCleanupSchedule(sc)}>
                      {sc.payload?.dry_run !== false ? t('Arm Live') : t('Switch to Dry-Run')}
                    </button>
                  </div>
                {/if}
              </div>
              <div class="sc-controls">
                {#if sc.task === 'verified_backup' && Number(sc.payload?.interval_hours) >= 1}
                  <span class="sc-interval">{t('Every')} {Number(sc.payload.interval_hours)} h</span>
                  <button type="button" class="v-btn-ghost xs-b" title={t('The backup interval is set in Backup / Restore.')} onclick={() => router.navigate('system-backups')}>
                    {t('Change in Backup / Restore')}
                  </button>
                {:else}
                <select id="sched-preset-{sc.task}"
                  class="v-input sc-sel"
                  name="preset_{sc.task}"
                  aria-label={tf('Frequency for {task}', { task: t(taskMeta[sc.task]?.label || sc.task) })}
                  value={sc.preset}
                  onchange={(e) => updateSchedule(sc, { preset: e.currentTarget.value })}
                >
                  {#each presets as p}<option value={p.value}>{t(p.label)}</option>{/each}
                </select>
                {#if sc.preset === 'weekly'}
                  <select
                    id="sched-weekday-{sc.task}"
                    name="weekday_{sc.task}"
                    aria-label={tf('Day of week for {task}', { task: t(taskMeta[sc.task]?.label || sc.task) })}
                    class="v-input sc-time-sel"
                    value={sc.weekday ?? 0}
                    onchange={(e) => updateSchedule(sc, { weekday: Number(e.currentTarget.value) })}
                  >
                    {#each weekdayOptions as d}<option value={d.value}>{t(d.label)}</option>{/each}
                  </select>
                {/if}
                {#if sc.preset === 'daily' || sc.preset === 'weekly'}
                  <select
                    id="sched-hour-{sc.task}"
                    name="hour_{sc.task}"
                    aria-label={tf('Run hour for {task}', { task: t(taskMeta[sc.task]?.label || sc.task) })}
                    class="v-input sc-time-sel"
                    value={sc.at_hour ?? 0}
                    onchange={(e) => updateSchedule(sc, { at_hour: Number(e.currentTarget.value) })}
                  >
                    {#each hourOptions as h}<option value={h.value}>{h.label}</option>{/each}
                  </select>
                  <select
                    id="sched-min-{sc.task}"
                    name="min_{sc.task}"
                    aria-label={tf('Run minute for {task}', { task: t(taskMeta[sc.task]?.label || sc.task) })}
                    class="v-input sc-time-sel"
                    value={minuteOptions.some((m) => m.value === (sc.at_minute ?? 0)) ? (sc.at_minute ?? 0) : (sc.at_minute ?? 0)}
                    onchange={(e) => updateSchedule(sc, { at_minute: Number(e.currentTarget.value) })}
                  >
                    {#each minuteOptions as m}<option value={m.value}>{m.label}</option>{/each}
                    {#if !minuteOptions.some((m) => m.value === (sc.at_minute ?? 0))}
                      <option value={sc.at_minute ?? 0}>:{String(sc.at_minute ?? 0).padStart(2, '0')}</option>
                    {/if}
                  </select>
                {/if}
                {/if}
                <button type="button" class="v-btn-ghost xs-b" disabled={sc.last_status === 'running'} onclick={() => runScheduleNow(sc)}>
                  <Play size={12} /> {sc.last_status === 'running' ? 'Running…' : 'Run Now'}
                </button>
              </div>
            </div>
          {/each}
        </div>
      {/if}
    </section>

  {:else if tab === 'cleanup'}
    {#if !cleanupOn}{@render recycleBin()}{/if}
    <section class="v-card sched-card">
      <div class="card-head">
        <div>
          <h3>Smart Cleanup Rules</h3>
        </div>
        <button type="button" class="v-btn sm-b" onclick={() => (showAddRule = !showAddRule)}>
          {#if showAddRule}<X size={14} /> Close{:else}<Plus size={14} /> New Cleanup Rule{/if}
        </button>
      </div>

      <div class="guard-note">
        <ShieldCheck size={16} />
        <span>New rules always start in <strong>Dry-Run</strong> mode. Pinned favorites, active household mid-watches, 4K copies, and Child allowlisted titles are protected automatically.</span>
      </div>

      {#if showAddRule}
        <form class="rule-form" onsubmit={createRule}>
          <div class="form-grid-3">
            <label class="v-field" for="cl-name">
              <span class="v-field-label">Rule Name</span>
              <input id="cl-name" name="rule_name" class="v-input" type="text" bind:value={newName} required />
            </label>
            <label class="v-field" for="cl-scope">
              <span class="v-field-label">Media Scope</span>
              <select id="cl-scope" name="media_scope" class="v-input" bind:value={newScope}>
                <option value="movie">{t('Movies Only')}</option>
                <option value="tv">{t('TV Episodes Only')}</option>
                <option value="both">{t('Movies & TV')}</option>
              </select>
            </label>
            <div class="v-field">
              <label class="v-field-label" for="cl-days">Days Since Watched</label>
              <NumericSelect id="cl-days" name="min_days_watched" bind:value={newWatchedDays} options={watchedDaysOptions} min={1} max={3650} unit="days" />
            </div>
          </div>

          <div class="form-grid-3" style="margin-top: 10px;">
            <div class="v-field">
              <span class="v-field-label">{t('Match Slot Profiles')} {t(selectedProfiles.length === 0 ? '(Any)' : '')}</span>
              <div class="cl-chip-grid">
                {#each availableProfiles as p (p.id)}
                  <label class="cl-chip" class:on={selectedProfiles.includes(p.id)}>
                    <input
                      id="cl-prof-{p.id}"
                      name="cl_prof_{p.id}"
                      type="checkbox"
                      checked={selectedProfiles.includes(p.id)}
                      onchange={() => (selectedProfiles = toggleChip(selectedProfiles, p.id))}
                    />
                    <span>{p.name || p.id}</span>
                  </label>
                {:else}
                  <span class="sub-p">All slot profiles</span>
                {/each}
              </div>
            </div>
            <div class="v-field">
              <span class="v-field-label">{t('Match Resolutions')} {t(selectedRes.length === 0 ? '(Any)' : '')}</span>
              <div class="cl-chip-grid">
                {#each CLEANUP_RES_OPTIONS as resOpt (resOpt)}
                  <label class="cl-chip" class:on={selectedRes.includes(resOpt)}>
                    <input
                      id="cl-res-{resOpt}"
                      name="cl_res_{resOpt}"
                      type="checkbox"
                      checked={selectedRes.includes(resOpt)}
                      onchange={() => (selectedRes = toggleChip(selectedRes, resOpt))}
                    />
                    <span>{resOpt}</span>
                  </label>
                {/each}
              </div>
            </div>
            <div class="v-field">
              <label class="v-field-label" for="cl-added">Min Days Since Added</label>
              <NumericSelect id="cl-added" name="min_days_added" bind:value={newAddedDays} options={addedDaysOptions} min={0} max={3650} unit="days" />
            </div>
          </div>

          <div class="form-grid-3" style="margin-top: 10px;">
            <div class="v-field">
              <label class="v-field-label" for="cl-grace">{t('Leaving Soon Grace Period')}</label>
              <NumericSelect id="cl-grace" name="grace_days" bind:value={newGraceDays} options={graceDaysOptions} min={0} max={90} unit="days" />
            </div>
          </div>

          <div class="chk-grid">
            <label class="chk-box"><input id="schedulingview-input-extra-3"  type="checkbox" name="req_watched" bind:checked={newRequireWatched} /> <span>Require Watched</span></label>
            <label class="chk-box"><input id="schedulingview-input-extra-4"  type="checkbox" name="keep_4k" bind:checked={newKeep4K} /> <span>Always Keep 4K / 2160p</span></label>
            <label class="chk-box"><input id="schedulingview-input-extra-5"  type="checkbox" name="protect_kids" bind:checked={newProtectKids} /> <span>Protect Child Allowlist</span></label>
            <label class="chk-box"><input id="schedulingview-input-extra-6"  type="checkbox" name="keep_last" bind:checked={newKeepLast} /> <span>Keep Last Movie Copy</span></label>
          </div>

          <div class="form-foot">
            <button type="button" class="v-btn-ghost xs-b" onclick={() => (showAddRule = false)}>Cancel</button>
            <button type="submit" class="v-btn xs-b" disabled={creatingRule}><Save size={13} /> {#if creatingRule}{t('Saving…')}{:else}Save Rule (Preview Only){/if}</button>
          </div>
        </form>
      {/if}

      {#if rules.length === 0}
        <div class="empty-dashed">
          <Recycle size={26} />
          <h4>No storage cleanup rules configured</h4>
          <p>Create a Dry-Run rule (e.g. “Prune watched 1080p after 30 days, keep 4K &amp; favorites”) to preview reclaimable space safely.</p>
          {#if !showAddRule}
            <button type="button" class="v-btn sm-b" onclick={() => (showAddRule = true)}><Plus size={14} /> Create First Rule</button>
          {/if}
        </div>
      {:else}
        <div class="rule-list">
          {#each rules as r (r.id)}
            <div class="rule-row">
              <div class="rule-info">
                <div class="sc-title-row">
                  <strong>{r.name}</strong>
                  <span class="st-pill {r.dry_run ? 'st-amber' : 'st-red'}">{r.dry_run ? 'DRY RUN' : 'LIVE'}</span>
                </div>
                <div class="sc-meta">
                  <span>{r.media_scope.toUpperCase()}</span>
                  <span>·</span>
                  <span>{r.match_profiles_csv || 'Any profile'}</span>
                  <span>·</span>
                  <span>{r.require_watched ? tf('Watched ≥{n}d', { n: r.min_days_since_watched }) : 'Any watch state'}</span>
                  <span>·</span>
                  <span>{t('Keeps: pinned')}{r.keep_4k ? ', 4K' : ''}{t(r.protect_kids ? ', child' : '')}{t(r.keep_last_copy ? ', last copy' : '')}</span>
                  {#if r.grace_days > 0}<span>·</span><span>{t('Grace')}: {r.grace_days}d</span>{/if}
                </div>
              </div>
              <div class="rule-acts">
                <button type="button" class="v-btn-ghost xs-b" onclick={() => toggleRuleDryRun(r)}>
                  {r.dry_run ? 'Arm Live' : 'Set Dry-Run'}
                </button>
                <button type="button" class="v-btn xs-b" disabled={previewLoading} onclick={() => previewRule(r)}>
                  <Eye size={12} /> Preview
                </button>
                <button
                  type="button"
                  class="del-act xs-b"
                  disabled={r.dry_run || !activePreviewRun || activePreviewRun.rule_id !== r.id || activePreviewRun.mode !== 'preview' || activePreviewRun.candidates === 0}
                  onclick={() => { applyTarget = { rule: r, run: activePreviewRun }; deleteConfirmText = ''; }}
                >
                  Apply
                </button>
                <button type="button" class="ic-del" title="Delete rule" disabled={deletingRuleId === r.id} onclick={() => deleteRule(r)}><Trash2 size={13} /></button>
              </div>
            </div>
          {/each}
        </div>
      {/if}
    </section>

    {#if storageCurrent}
      <section class="v-card sched-card">
        <div class="card-head">
          <div>
            <p class="v-kicker">{t('STORAGE GROWTH & SAVINGS')}</p>
            <h3><HardDrive size={15} style="vertical-align: -2px; margin-right: 6px;" />{t('Library Storage Overview')}</h3>
          </div>
        </div>
        <div class="storage-kpis tnum">
          <div class="sk-box">
            <span class="sk-lbl">{t('Library Media')}</span>
            <strong>{fmtGB(storageCurrent.library_bytes)}</strong>
          </div>
          <div class="sk-box">
            <span class="sk-lbl">{t('Disk Free')}</span>
            <strong>{fmtGB(storageCurrent.free_bytes)}</strong>
          </div>
          <div class="sk-box">
            <span class="sk-lbl">{t('Cleanup Reclaimed')}</span>
            <strong class="ok-txt">{fmtGB(storageCurrent.reclaimed_bytes)}</strong>
          </div>
          <div class="sk-box">
            <span class="sk-lbl">{t('Conversion Saved')}</span>
            <strong class="ok-txt">{fmtGB(storageCurrent.converted_saved_bytes)}</strong>
          </div>
          <div class="sk-box">
            <span class="sk-lbl">{t('In Recycle Bin')}</span>
            <strong>{fmtGB(storageCurrent.trash_bytes)}</strong>
          </div>
        </div>
        {#if storageHistory.length > 1}
          {@const maxLib = Math.max(1, ...storageHistory.map((h) => Number(h.library_bytes) || 0))}
          <div class="storage-bars" aria-label={t('30-day library size history')}>
            {#each storageHistory as pt (pt.day)}
              <div class="sb-col" title={tf('{day}: {library} library · {free} free', { day: pt.day, library: fmtGB(pt.library_bytes), free: fmtGB(pt.free_bytes) })}>
                <div class="sb-fill" style={`height: ${Math.max(8, Math.round(((Number(pt.library_bytes) || 0) / maxLib) * 100))}%`}></div>
              </div>
            {/each}
          </div>
        {/if}
      </section>
    {/if}

    {#if leavingSoon.length > 0}
      <section class="v-card sched-card">
        <div class="card-head">
          <div>
            <p class="v-kicker">{t('GRACE PERIOD SHELF')}</p>
            <h3>{t('Leaving Soon')} <span class="tnum">({leavingSoon.length})</span></h3>
          </div>
        </div>
        <div class="tbl-scroll">
          <table class="cl-tbl">
            <thead><tr><th>{t('Title')}</th><th>{t('Size')}</th><th>{t('Scheduled Removal')}</th><th>{t('Action')}</th></tr></thead>
            <tbody>
              {#each leavingSoon as ls (ls.id)}
                <tr>
                  <td><strong>{ls.title_name}</strong><div class="sub-p">{ls.rel_path}</div></td>
                  <td class="tnum">{fmtGB(ls.size_bytes)}</td>
                  <td class="tnum">{ls.delete_after_at.slice(0, 10)}</td>
                  <td>
                    <button type="button" class="v-btn xs-b" disabled={busyKeepId === ls.id} onclick={() => keepLeavingSoon(ls)}>
                      <BookmarkCheck size={12} /> {busyKeepId === ls.id ? t('Keeping…') : t('Keep (Pin)')}
                    </button>
                  </td>
                </tr>
              {/each}
            </tbody>
          </table>
        </div>
      </section>
    {/if}

    {#if cleanupOn}{@render recycleBin()}{/if}

    {#if activePreviewRun}
      <section class="v-card sched-card">
        <div class="card-head">
          <div>
            <p class="v-kicker">{activePreviewRun.mode === 'apply' ? 'APPLIED RUN DETAILS' : 'DRY-RUN PREVIEW'}</p>
            <h3>{activePreviewRun.rule_name} · {activePreviewRun.candidates} {t('Candidate(s) (')}{fmtGB(activePreviewRun.bytes_candidate)}) · {activePreviewRun.protected} {t('Protected')}</h3>
          </div>
          <div class="chip-row">
            {#each [['all', 'All'], ['would_delete', 'Would Delete'], ['protected', 'Protected'], ['deleted', 'Deleted'], ['refused', 'Refused']] as [val, lbl]}
              <button type="button" class="f-chip" class:active={previewFilter === val} aria-pressed={previewFilter === val} onclick={() => (previewFilter = val)}>{t(lbl)}</button>
            {/each}
          </div>
        </div>

        {#if filteredPreviewItems.length === 0}
          <p class="muted">No items match this filter.</p>
        {:else}
          <div class="tbl-scroll">
            <table class="cl-tbl">
              <thead>
                <tr><th>Title</th><th>Item</th><th>Res</th><th>Size</th><th>Outcome &amp; Reason</th></tr>
              </thead>
              <tbody>
                {#each filteredPreviewItems as it (it.id)}
                  <tr>
                    <td><strong>{it.title_name}</strong><div class="sub-p">{it.rel_path}</div></td>
                    <td>{it.item_label}</td>
                    <td class="tnum">{it.resolution}</td>
                    <td class="tnum">{fmtGB(it.size_bytes)}</td>
                    <td>
                      <span class="st-pill {statusClass(it.action)}">{it.action}</span>
                      {#if it.reason}<span class="reason-txt">{it.reason}</span>{/if}
                    </td>
                  </tr>
                {/each}
              </tbody>
            </table>
          </div>
        {/if}
      </section>
    {/if}

    {#if runs.length > 0}
      <section class="v-card sched-card">
        <div class="card-head"><div><p class="v-kicker">AUDIT TRAIL</p><h3>Recent Cleanup Runs</h3></div></div>
        <div class="tbl-scroll">
          <table class="cl-tbl">
            <thead><tr><th>Time</th><th>Rule</th><th>Mode</th><th>Deleted</th><th>Reclaimed</th><th>State</th></tr></thead>
            <tbody>
              {#each runs as rn (rn.id)}
                <tr class="click-row" onclick={() => inspectRun(rn)}>
                  <td class="tnum">{fmtShortTS(rn.started_at)}</td>
                  <td><strong>{rn.rule_name}</strong></td>
                  <td>{rn.mode} ({rn.trigger})</td>
                  <td class="tnum">{rn.deleted} / {rn.candidates}</td>
                  <td class="tnum">{fmtGB(rn.bytes_reclaimed)}</td>
                  <td><span class="st-pill {statusClass(rn.state)}">{rn.state}</span></td>
                </tr>
              {/each}
            </tbody>
          </table>
        </div>
      </section>
    {/if}

  {:else}
    <section class="v-card sched-card">
      <div class="card-head"><div><p class="v-kicker">SCHEDULER ACTIVITY</p><h3>Recent Scheduled Executions</h3></div></div>
      {#if history.length === 0}
        <p class="muted">No scheduled runs recorded yet. Trigger any task with <strong>Run Now</strong> on the Scheduled Tasks tab.</p>
      {:else}
        <div class="tbl-scroll">
          <table class="cl-tbl">
            <thead><tr><th>Time</th><th>Task</th><th>Trigger</th><th>Duration</th><th>Status</th><th>Summary</th></tr></thead>
            <tbody>
              {#each history as h (h.id)}
                <tr>
                  <td class="tnum">{fmtShortTS(h.ts)}</td>
                  <td><strong>{t(taskMeta[h.task]?.label || h.task)}</strong></td>
                  <td>{h.data?.trigger || 'schedule'}</td>
                  <td class="tnum">{h.data?.duration_ms ?? 0} ms</td>
                  <td><span class="st-pill {statusClass(h.data?.status)}">{h.data?.status || 'ok'}</span></td>
                  <td class="sum-cell">{h.data?.error || friendlySummary(h.data?.summary, t) || '—'}</td>
                </tr>
              {/each}
            </tbody>
          </table>
        </div>
      {/if}
    </section>
  {/if}
</div>

{#if applyTarget}
  <div class="modal-bg" use:portal role="presentation" onclick={(e) => { if (e.target === e.currentTarget && !applying) applyTarget = null; }}>
    <div class="v-card modal-box" role="dialog" aria-modal="true" aria-labelledby="sched-apply-title">
      <div class="modal-head">
        <AlertTriangle size={20} class="warn-ic" />
        <h3 id="sched-apply-title">Confirm Live File Deletion</h3>
      </div>
      <p>
        This will permanently delete up to <strong>{applyTarget.run.candidates}</strong> file(s)
        (<strong>{fmtGB(applyTarget.run.bytes_candidate)}</strong>) matching rule <strong>{applyTarget.rule.name}</strong>.
        Every safety guard (pinned, 4K, child, mid-watch, symlink check) will be re-verified before each unlink.
      </p>
      <label class="v-field" for="confirm-del">
        <span class="v-field-label">{t('To confirm, type this word in capital letters:')} <code>DELETE</code></span>
        <input id="confirm-del" name="confirm_delete" class="v-input" type="text" placeholder="DELETE" data-no-i18n bind:value={deleteConfirmText} />
      </label>
      <div class="form-foot">
        <button type="button" class="v-btn-ghost xs-b" onclick={() => (applyTarget = null)}>Cancel</button>
        <button type="button" class="del-act solid xs-b" disabled={deleteConfirmText !== 'DELETE' || applying} onclick={executeApply}>
          {applying ? 'Deleting…' : 'Delete Verified Files'}
        </button>
      </div>
    </div>
  </div>
{/if}

<style>
  .sc-interval { font-size: 0.82rem; font-weight: 600; color: var(--text-secondary, #cbd5e1); }
  .sc-wrap { display: flex; flex-direction: column; gap: 14px; }
  .crumb-r { display: flex; align-items: center; gap: 10px; }
  .time-pill {
    display: inline-flex; align-items: center; gap: 6px; padding: 5px 11px; border-radius: 999px;
    background: rgba(15, 23, 42, 0.85); border: 1px solid rgba(99, 102, 241, 0.3);
    color: #c7d2fe; font-size: 0.76rem; font-weight: 600;
  }

  .tab-bar { display: flex; gap: 8px; flex-wrap: wrap; }
  .tab-btn {
    display: inline-flex; align-items: center; gap: 7px; padding: 8px 14px; border-radius: 9px;
    background: rgba(15, 23, 42, 0.65); border: 1px solid rgba(148, 163, 184, 0.16);
    color: #94a3b8; font-size: 0.82rem; font-weight: 600; cursor: pointer;
  }
  .tab-btn.active { background: rgba(99, 102, 241, 0.2); border-color: rgba(129, 140, 248, 0.5); color: #f8fafc; }

  .sched-card { padding: 18px; display: flex; flex-direction: column; gap: 14px; }
  .card-head { display: flex; align-items: center; justify-content: space-between; gap: 12px; flex-wrap: wrap; }
  .card-head h3 { margin: 2px 0 0; font-size: 1rem; color: #f8fafc; }
  .muted { color: #94a3b8; font-size: 0.84rem; margin: 0; }
  .xs-b { height: 30px; padding: 0 10px; font-size: 0.76rem; }

  .sched-list, .rule-list { display: flex; flex-direction: column; gap: 10px; }
  .sched-row, .rule-row {
    display: flex; align-items: center; gap: 14px; flex-wrap: wrap;
    padding: 13px 14px; border-radius: 10px;
    background: rgba(15, 23, 42, 0.62); border: 1px solid rgba(148, 163, 184, 0.14);
  }
  .sc-info, .rule-info { flex: 1; min-width: 240px; display: flex; flex-direction: column; gap: 3px; }
  .sc-title-row { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
  .sc-title-row strong { font-size: 0.9rem; color: #f8fafc; }
  .sc-desc { margin: 0; font-size: 0.78rem; color: #94a3b8; }
  .sc-meta { display: flex; gap: 6px; flex-wrap: wrap; font-size: 0.73rem; color: var(--dim); margin-top: 2px; }
  .sc-sum { color: #a5b4fc; }
  .sc-err-inline { margin: 5px 0 0; font-size: 0.78rem; color: #fda4af; background: rgba(244, 63, 94, 0.12); border: 1px solid rgba(244, 63, 94, 0.3); border-radius: 7px; padding: 5px 9px; overflow-wrap: anywhere; }
  .sc-time-sel { height: 34px; font-size: 0.78rem; padding: 0 8px; width: auto; min-width: 72px; }
  .sched-err-card { display: flex; align-items: center; gap: 10px; flex-wrap: wrap; border-color: rgba(244, 63, 94, 0.4) !important; background: rgba(244, 63, 94, 0.1) !important; color: #fda4af; font-size: 0.85rem; }
  .sc-controls, .rule-acts { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
  .sc-sel { height: 30px; width: 135px; font-size: 0.76rem; padding: 0 8px; }

  .guard-note {
    display: flex; align-items: center; gap: 10px; padding: 10px 14px; border-radius: 9px;
    background: rgba(16, 185, 129, 0.1); border: 1px solid rgba(16, 185, 129, 0.3); color: #a7f3d0; font-size: 0.82rem;
  }
  .rule-form {
    padding: 14px; border-radius: 10px;
    background: rgba(15, 23, 42, 0.78); border: 1px solid rgba(99, 102, 241, 0.28);
  }
  .form-grid-3 { display: grid; grid-template-columns: repeat(auto-fit, minmax(190px, 1fr)); gap: 10px; }
  .chk-grid { display: flex; gap: 12px; flex-wrap: wrap; margin-top: 12px; }
  .chk-box { display: inline-flex; align-items: center; gap: 6px; font-size: 0.8rem; color: #cbd5e1; cursor: pointer; }
  .form-foot { display: flex; justify-content: flex-end; gap: 8px; margin-top: 14px; }

  .view-intro {
    margin: -4px 2px 0; font-size: 0.87rem; line-height: 1.5; color: var(--muted); max-width: 72ch;
  }
  .empty-dashed {
    display: flex; flex-direction: column; align-items: center; text-align: center; gap: 8px;
    padding: 36px 20px; border: 1px dashed rgba(99, 102, 241, 0.3); border-radius: 10px; color: #94a3b8;
  }
  .empty-dashed h4 { margin: 4px 0 0; color: #f8fafc; }
  .empty-dashed p { margin: 0; max-width: 460px; font-size: 0.83rem; }

  .del-act {
    display: inline-flex; align-items: center; gap: 5px; border-radius: 7px; font-weight: 700; cursor: pointer;
    background: rgba(239, 68, 68, 0.14); border: 1px solid rgba(239, 68, 68, 0.4); color: #fca5a5;
  }
  .del-act.solid { background: #dc2626; border-color: #ef4444; color: #fff; }
  .del-act:disabled { opacity: 0.38; cursor: not-allowed; }
  .ic-del {
    width: 30px; height: 30px; border-radius: 7px; display: grid; place-items: center; cursor: pointer;
    background: rgba(239, 68, 68, 0.1); border: 1px solid rgba(239, 68, 68, 0.25); color: #fca5a5;
  }

  .chip-row { display: flex; gap: 6px; flex-wrap: wrap; }
  .f-chip {
    padding: 4px 10px; border-radius: 999px; font-size: 0.72rem; font-weight: 600; cursor: pointer;
    background: rgba(15, 23, 42, 0.75); border: 1px solid rgba(148, 163, 184, 0.2); color: #94a3b8;
  }
  .f-chip.active { background: rgba(99, 102, 241, 0.24); border-color: rgba(129, 140, 248, 0.55); color: #f8fafc; }

  .tbl-scroll { overflow-x: auto; }
  .cl-tbl { width: 100%; border-collapse: collapse; font-size: 0.8rem; }
  .cl-tbl th { text-align: left; padding: 8px 10px; font-size: 0.7rem; text-transform: uppercase; letter-spacing: 0.05em; color: #94a3b8; border-bottom: 1px solid rgba(148, 163, 184, 0.14); }
  .cl-tbl td { padding: 9px 10px; border-bottom: 1px solid rgba(148, 163, 184, 0.08); }
  .click-row { cursor: pointer; }
  .click-row:hover { background: rgba(99, 102, 241, 0.08); }
  .sub-p { font-size: 0.71rem; color: var(--dim); }
  .reason-txt { margin-left: 6px; font-size: 0.74rem; color: #cbd5e1; }
  .sum-cell { max-width: 320px; word-break: break-word; color: #cbd5e1; }

  .st-pill {
    display: inline-flex; align-items: center; padding: 2px 8px; border-radius: 999px;
    font-size: 0.67rem; font-weight: 700; text-transform: uppercase; letter-spacing: 0.05em;
  }
  .st-green { background: rgba(16, 185, 129, 0.16); color: #6ee7b7; border: 1px solid rgba(16, 185, 129, 0.35); }
  .st-amber { background: rgba(245, 158, 11, 0.16); color: #fcd34d; border: 1px solid rgba(245, 158, 11, 0.35); }
  .st-indigo { background: rgba(99, 102, 241, 0.22); color: #a5b4fc; border: 1px solid rgba(129, 140, 248, 0.45); }
  .st-red { background: rgba(239, 68, 68, 0.16); color: #fca5a5; border: 1px solid rgba(239, 68, 68, 0.35); }
  .st-slate { background: rgba(100, 116, 139, 0.18); color: #cbd5e1; border: 1px solid rgba(148, 163, 184, 0.25); }

  .modal-bg {
    position: fixed; inset: 0; z-index: 200; display: grid; place-items: center; padding: 16px;
    background: rgba(6, 10, 19, 0.78); backdrop-filter: blur(8px); -webkit-backdrop-filter: blur(8px);
  }
  .modal-box { width: min(440px, 92vw); padding: 20px; display: flex; flex-direction: column; gap: 12px; }
  .modal-head { display: flex; align-items: center; gap: 10px; }
  .modal-head h3 { margin: 0; font-size: 1.05rem; color: #f8fafc; }
  .modal-head :global(.warn-ic) { color: #f87171; }
  .modal-box p { margin: 0; font-size: 0.84rem; color: #cbd5e1; line-height: 1.45; }
  .mh-opts { display: flex; align-items: center; gap: 10px; flex-wrap: wrap; margin-top: 8px; }
  .mh-max-lbl { display: inline-flex; align-items: center; gap: 7px; font-size: 0.76rem; color: #cbd5e1; }
  .mh-num-sel { width: 170px; }
  .cl-chip-grid { display: flex; flex-wrap: wrap; gap: 6px; margin-top: 2px; }
  .cl-chip {
    display: inline-flex; align-items: center; gap: 5px;
    padding: 4px 10px; border-radius: 999px; font-size: 0.75rem; font-weight: 600;
    cursor: pointer; user-select: none;
    background: rgba(15, 23, 42, 0.78); border: 1px solid rgba(148, 163, 184, 0.22); color: #94a3b8;
    transition: border-color 0.14s, background 0.14s, color 0.14s;
  }
  .cl-chip input { position: absolute; opacity: 0; width: 0; height: 0; pointer-events: none; }
  .cl-chip.on {
    background: rgba(99, 102, 241, 0.24); border-color: rgba(129, 140, 248, 0.6); color: #eef2ff;
  }
  .storage-kpis {
    display: grid; grid-template-columns: repeat(auto-fit, minmax(140px, 1fr)); gap: 10px;
  }
  .sk-box {
    display: flex; flex-direction: column; gap: 4px;
    padding: 10px 12px; border-radius: 10px;
    background: rgba(15, 23, 42, 0.6); border: 1px solid rgba(148, 163, 184, 0.16);
  }
  .sk-lbl { font-size: 0.72rem; color: #94a3b8; text-transform: uppercase; letter-spacing: 0.04em; }
  .sk-box strong { font-size: 1.05rem; color: #f8fafc; }
  .ok-txt { color: #34d399 !important; }
  .storage-bars {
    display: flex; align-items: flex-end; gap: 4px; height: 46px; margin-top: 12px;
    padding: 6px 8px; border-radius: 8px; background: rgba(15, 23, 42, 0.45);
    border: 1px solid rgba(148, 163, 184, 0.12);
  }
  .sb-col { flex: 1; height: 100%; display: flex; align-items: flex-end; min-width: 4px; }
  .sb-fill {
    width: 100%; border-radius: 3px 3px 0 0;
    background: linear-gradient(180deg, #818cf8 0%, rgba(99, 102, 241, 0.45) 100%);
  }
  @media (max-width: 720px) {
    .form-grid-3 { grid-template-columns: 1fr; }
    .chk-grid { grid-template-columns: 1fr; }
  }
</style>
