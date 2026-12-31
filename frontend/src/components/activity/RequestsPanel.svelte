<script>
  import { t, tf } from '../../lib/i18n.svelte.js';
  import {
    Inbox, Check, X, Plus, Trash2, AlertTriangle, Play, Zap, Search,
    ThumbsUp, ShieldAlert, ShieldCheck, RefreshCw, RotateCcw
  } from '@lucide/svelte';
  import NumericSelect from '../NumericSelect.svelte';
  import { formatSpeed, fmtETA } from './format.js';
  import { confirmAction } from '../../lib/stores/confirm.svelte.js';
  import { router } from '../../lib/stores/router.svelte.js';
  import { session } from '../../lib/stores/workspace.svelte.js';

  let {
    mediaRequests = [],
    mediaIssues = [],
    reqProgress = {},
    isOwner = false,
    playerEnabled = true,
    speedInBits = false,
    showNewReq = $bindable(),
    newReqTitle = $bindable(),
    newReqType = $bindable(),
    newReqYear = $bindable(),
    onRefresh,
    onRequestsChanged,
    onIssuesChanged,
    onWatchTitle,
    onNotice,
  } = $props();

  const curYear = new Date().getFullYear();
  const reqYearOptions = $derived([
    { value: 0, label: t('Not sure') },
    { value: curYear + 1, label: `${curYear + 1} (${t('Upcoming')})` },
    { value: curYear, label: `${curYear} (${t('Current')})` },
    { value: curYear - 1, label: `${curYear - 1}` },
    { value: curYear - 2, label: `${curYear - 2}` },
    { value: curYear - 3, label: `${curYear - 3}` },
  ]);

  let issueBusyIds = $state({});
  let issueSourceFilter = $state('all'); // 'all' | 'system' | 'user'
  let scanningHealth = $state(false);
  let voteOverrides = $state({}); // request_id -> { count, voted }
  let voteBusyIds = $state({});

  let readyNotices = $state([]);
  let readyBusyId = $state(0);
  let readyLoadSeq = 0;

  async function loadReadyNotices() {
    const seq = ++readyLoadSeq;
    try {
      const res = await fetch('/api/v1/requests/ready');
      if (!res.ok || seq !== readyLoadSeq) return;
      const list = await res.json();
      if (seq !== readyLoadSeq) return;
      readyNotices = Array.isArray(list) ? list : [];
    } catch {
      // The list below still shows each request's state.
    }
  }

  $effect(() => {
    void mediaRequests;
    loadReadyNotices();
  });

  async function dismissReady(id) {
    if (readyBusyId === id) return;
    readyBusyId = id;
    readyLoadSeq++;
    try {
      const res = await fetch(`/api/v1/requests/${id}/ready/dismiss`, { method: 'POST' });
      if (res.ok || res.status === 404) {
        readyNotices = readyNotices.filter((n) => n.request_id !== id);
      } else {
        onNotice?.(t('Could not dismiss the notice.'));
      }
    } catch {
      onNotice?.(t('Could not dismiss the notice.'));
    } finally {
      if (readyBusyId === id) readyBusyId = 0;
    }
  }

  const fmtSpeed = (kbps) => formatSpeed(kbps, speedInBits);

  function reqStageStep(stage) {
    switch (stage) {
      case 'available': return 4;
      case 'importing':
      case 'unpacking':
      case 'downloading':
      case 'paused':
      case 'queued':
      case 'warning':
      case 'partial': return 3;
      case 'searching': return 2;
      default: return 1;
    }
  }

  function reqTone(st) {
    if (st === 'available' || st === 'fulfilled') return 'emerald';
    if (st === 'denied' || st === 'warning') return 'coral';
    if (st === 'pending' || st === 'paused' || st === 'queued') return 'amber';
    if (st === 'unpacking' || st === 'importing' || st === 'partial') return 'cyan';
    return 'indigo';
  }

  function reqStageLabel(stage) {
    switch (stage) {
      case 'available': return t('Ready');
      case 'partial': return t('Partial');
      case 'importing': return t('Importing');
      case 'unpacking': return t('Unpacking');
      case 'downloading': return t('Downloading');
      case 'paused': return t('Paused');
      case 'queued': return t('Queued');
      case 'warning': return t('Attention');
      case 'searching': return t('Searching');
      case 'denied': return t('Denied');
      default: return t('Pending');
    }
  }

  let submittingReq = $state(false);
  let reqBusyIds = $state({});

  // Triage toolbar & bulk approve/deny state
  let statusFilter = $state('all'); // all | pending | downloading | ready | denied
  let requesterFilter = $state('');
  let mediaTypeFilter = $state('all'); // all | movie | tv
  let sortBy = $state('newest'); // newest | votes | oldest
  let searchQuery = $state('');
  let selectedIds = $state({}); // request_id -> true
  let bulkBusy = $state(false);

  function reqVoteCount(rq) {
    if (!rq) return 0;
    const ov = voteOverrides[rq.id];
    if (ov) return ov.count;
    return Number(rq.vote_count) || 0;
  }

  function reqViewerVoted(rq) {
    if (!rq) return false;
    const ov = voteOverrides[rq.id];
    if (ov) return ov.voted;
    return Boolean(
      rq.viewer_voted ||
      rq.has_voted ||
      (rq.requested_by && session.user?.username && rq.requested_by === session.user.username)
    );
  }

  function reqStatusReason(rq, rp, st) {
    const explicit = String(rq?.status_reason || rp?.status_reason || '').trim();
    if (explicit) return explicit;
    if (rq?.playable || rp?.playable || st === 'available' || rq?.status === 'fulfilled') {
      return t('Ready to Watch');
    }
    return '';
  }

  async function voteRequest(rq) {
    if (!rq?.id || voteBusyIds[rq.id]) return;
    const id = rq.id;
    voteBusyIds = { ...voteBusyIds, [id]: true };
    const prevCount = Math.max(1, reqVoteCount(rq) || 1);
    const prevVoted = reqViewerVoted(rq);
    try {
      const res = await fetch(`/api/v1/requests/${id}/vote`, { method: 'POST' });
      const d = await res.json().catch(() => ({}));
      if (res.ok) {
        const nextVoted = d?.voted !== undefined ? Boolean(d.voted) : !prevVoted;
        const fallback = nextVoted ? prevCount + 1 : Math.max(1, prevCount - 1);
        const nextCount = Number(d?.vote_count ?? fallback) || 1;
        voteOverrides = { ...voteOverrides, [id]: { count: nextCount, voted: nextVoted } };
        await onRefresh?.();
      } else {
        onNotice?.(d.detail || t('Could not update request vote.'));
      }
    } catch {
      onNotice?.(t('Network error updating request vote.'));
    } finally {
      const { [id]: _, ...rest } = voteBusyIds;
      voteBusyIds = rest;
    }
  }

  function openWatchForRequest(rq, rp) {
    const tid = Number(rq?.title_id || rp?.title_id || 0);
    if (!tid) return;
    const mt = (rp?.media_type || rq?.media_type) === 'tv' ? 'tv' : 'movie';
    if (onWatchTitle) {
      onWatchTitle(mt, tid);
    } else {
      router.navigate('media-player', { title_id: String(tid), media_type: mt });
    }
  }

  function requestBucket(rq, rp) {
    const st = rp?.stage || rq.status;
    if (rq.status === 'denied' || st === 'denied') return 'denied';
    if (rq.status === 'pending') return 'pending';
    if (rq.status === 'fulfilled' || st === 'available') return 'ready';
    return 'downloading';
  }

  const statusCounts = $derived.by(() => {
    const counts = { all: mediaRequests.length, pending: 0, downloading: 0, ready: 0, denied: 0 };
    for (const rq of mediaRequests) {
      const b = requestBucket(rq, reqProgress[rq.id] || null);
      counts[b] = (counts[b] || 0) + 1;
    }
    return counts;
  });

  const distinctRequesters = $derived.by(() => {
    const set = new Set();
    for (const rq of mediaRequests) {
      if (rq.requested_by) set.add(rq.requested_by);
    }
    return [...set].sort((a, b) => a.localeCompare(b));
  });

  $effect(() => {
    if (requesterFilter && !distinctRequesters.includes(requesterFilter)) {
      requesterFilter = '';
    }
  });

  const filteredRequests = $derived.by(() => {
    const q = searchQuery.trim().toLowerCase();
    const list = mediaRequests.filter((rq) => {
      const rp = reqProgress[rq.id] || null;
      if (statusFilter !== 'all' && requestBucket(rq, rp) !== statusFilter) return false;
      if (isOwner && requesterFilter && rq.requested_by !== requesterFilter) return false;
      if (mediaTypeFilter !== 'all' && rq.media_type !== mediaTypeFilter) return false;
      if (q) {
        const hitTitle = (rq.title || '').toLowerCase().includes(q);
        const hitUser = (rq.requested_by || '').toLowerCase().includes(q);
        const hitYear = rq.year ? String(rq.year).includes(q) : false;
        const hitReason = (rq.status_reason || '').toLowerCase().includes(q);
        if (!hitTitle && !hitUser && !hitYear && !hitReason) return false;
      }
      return true;
    });
    return [...list].sort((a, b) => {
      if (sortBy === 'votes') {
        const diff = reqVoteCount(b) - reqVoteCount(a);
        if (diff !== 0) return diff;
      } else if (sortBy === 'oldest') {
        return (a.id || 0) - (b.id || 0);
      }
      return (b.id || 0) - (a.id || 0);
    });
  });

  const hasActiveFilters = $derived(
    statusFilter !== 'all' || requesterFilter !== '' || mediaTypeFilter !== 'all' || sortBy !== 'newest' || searchQuery.trim() !== ''
  );

  function resetTriageFilters() {
    statusFilter = 'all';
    requesterFilter = '';
    mediaTypeFilter = 'all';
    sortBy = 'newest';
    searchQuery = '';
  }

  const visiblePendingRequests = $derived(filteredRequests.filter((rq) => rq.status === 'pending'));
  const pendingIdSet = $derived(new Set(mediaRequests.filter((rq) => rq.status === 'pending').map((rq) => rq.id)));

  // Prune selections whenever requests change state or leave the visible list.
  $effect(() => {
    const visiblePendingSet = new Set(visiblePendingRequests.map((rq) => rq.id));
    let changed = false;
    const next = {};
    for (const [k, on] of Object.entries(selectedIds)) {
      const num = Number(k);
      if (on && pendingIdSet.has(num) && visiblePendingSet.has(num)) {
        next[num] = true;
      } else if (on) {
        changed = true;
      }
    }
    if (changed) selectedIds = next;
  });

  const selectedPendingIds = $derived(
    Object.keys(selectedIds)
      .filter((k) => selectedIds[k])
      .map(Number)
      .filter((id) => pendingIdSet.has(id))
  );

  const allVisiblePendingSelected = $derived(
    visiblePendingRequests.length > 0 && visiblePendingRequests.every((rq) => Boolean(selectedIds[rq.id]))
  );

  function toggleSelectRequest(id) {
    if (selectedIds[id]) {
      const { [id]: _, ...rest } = selectedIds;
      selectedIds = rest;
    } else {
      selectedIds = { ...selectedIds, [id]: true };
    }
  }

  function toggleSelectAllPending() {
    if (allVisiblePendingSelected) {
      selectedIds = {};
    } else {
      const next = { ...selectedIds };
      for (const rq of visiblePendingRequests) next[rq.id] = true;
      selectedIds = next;
    }
  }

  async function runBulkRequests(action) {
    const ids = selectedPendingIds;
    if (bulkBusy || ids.length === 0) return;
    if (action === 'deny') {
      const ok = await confirmAction({
        title: t('Deny Selected Requests?'),
        message: tf('Deny {n} selected requests?', { n: ids.length }),
        confirmLabel: `${t('Deny Selected')} (${ids.length})`,
        cancelLabel: t('Cancel'),
        tone: 'danger',
      });
      if (!ok) return;
    }
    bulkBusy = true;
    try {
      let totalProcessed = 0;
      let totalSkipped = 0;
      const batchErrors = [];
      let lastError = '';
      for (let i = 0; i < ids.length; i += 100) {
        const batch = ids.slice(i, i + 100);
        const res = await fetch('/api/v1/requests/bulk', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ action, ids: batch }),
        });
        const d = await res.json().catch(() => ({}));
        if (res.ok) {
          totalProcessed += Number(d.processed ?? d.updated ?? 0) || 0;
          totalSkipped += Number(d.skipped ?? 0) || 0;
          if (Array.isArray(d.errors) && d.errors.length > 0) {
            batchErrors.push(...d.errors);
          }
        } else {
          lastError = d.detail || (action === 'approve' ? t('Could not approve selected requests.') : t('Could not deny selected requests.'));
          break;
        }
      }
      if (!lastError) {
        selectedIds = {};
        const n = totalProcessed;
        const notes = [action === 'approve' ? tf('Requests approved: {n}.', { n }) : tf('Requests denied: {n}.', { n })];
        if (totalSkipped > 0) notes.push(tf('Skipped: {n}.', { n: totalSkipped }));
        if (batchErrors.length > 0) notes.push(tf('Failed: {n} ({why}).', { n: batchErrors.length, why: batchErrors.slice(0, 2).join('; ') }));
        onNotice?.(notes.join(' '));
      } else {
        onNotice?.(lastError);
      }
      await onRefresh?.();
      await onRequestsChanged?.();
    } catch {
      onNotice?.(t('Network error updating requests.'));
    } finally {
      bulkBusy = false;
    }
  }

  async function createRequest(e) {
    e.preventDefault();
    if (submittingReq) return;
    submittingReq = true;
    try {
      const res = await fetch('/api/v1/requests', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ title: newReqTitle, media_type: newReqType, year: Number(newReqYear) || 0 }),
      });
      if (res.ok) {
        const created = await res.json().catch(() => ({}));
        newReqTitle = ''; newReqYear = 0; showNewReq = false;
        onNotice?.(created.status === 'approved'
          ? tf('Approved & added “{title}” directly to your Library.', { title: created.title })
          : t('Request submitted.'));
        await onRefresh?.();
        await onRequestsChanged?.();
      } else {
        onNotice?.((await res.json().catch(() => ({}))).detail || t('Request failed'));
      }
    } catch {
      onNotice?.(t('Network error submitting request.'));
    } finally {
      submittingReq = false;
    }
  }

  async function updateIssueStatus(issue, status) {
    if (issueBusyIds[issue.id]) return;
    issueBusyIds = { ...issueBusyIds, [issue.id]: true };
    try {
      const res = await fetch(`/api/v1/issues/${issue.id}`, {
        method: 'PATCH',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ status }),
      });
      if (res.ok) {
        onNotice?.(tf('Issue #{id}: {status}.', { id: issue.id, status: statusLabel(status) }));
        await onIssuesChanged?.();
      } else {
        const d = await res.json().catch(() => ({}));
        onNotice?.(d.detail || t('Could not update issue status.'));
      }
    } catch {
      onNotice?.(t('Network error updating issue status.'));
    } finally {
      const { [issue.id]: _, ...rest } = issueBusyIds;
      issueBusyIds = rest;
    }
  }

  /** @param {string} status */
  function statusLabel(status) {
    // "Open" alone is translated as the button verb.
    if (status === 'open') return t('Still open');
    if (status === 'fulfilled') return t('Ready');
    const text = String(status || '').replaceAll('_', ' ');
    return t(text.charAt(0).toUpperCase() + text.slice(1));
  }

  function issueSourceKind(iss) {
    return iss?.source === 'system' ? 'system' : 'user';
  }

  const issueCounts = $derived.by(() => {
    let sys = 0;
    let usr = 0;
    for (const iss of mediaIssues) {
      if (issueSourceKind(iss) === 'system') sys++;
      else usr++;
    }
    return { all: mediaIssues.length, system: sys, user: usr };
  });

  const filteredIssues = $derived.by(() => {
    if (issueSourceFilter === 'all') return mediaIssues;
    return mediaIssues.filter((iss) => issueSourceKind(iss) === issueSourceFilter);
  });

  function formatIssueTimestamp(sec) {
    const total = Math.floor(Number(sec) || 0);
    if (total <= 0) return '';
    const h = Math.floor(total / 3600);
    const m = Math.floor((total % 3600) / 60);
    const s = total % 60;
    const pad = (n) => String(n).padStart(2, '0');
    return h > 0 ? `${h}:${pad(m)}:${pad(s)}` : `${m}:${pad(s)}`;
  }

  function formatStreamMode(mode) {
    const m = String(mode || '').trim().toLowerCase();
    if (!m) return '';
    if (m === 'direct_play' || m === 'directplay') return t('Direct Play');
    if (m === 'direct_stream' || m === 'directstream') return t('Direct Stream');
    if (m === 'transcode' || m === 'hls') return t('Transcode');
    return mode;
  }

  function parseDiagnosticsSummary(raw) {
    if (!raw) return null;
    let obj = raw;
    if (typeof raw === 'string') {
      const trimmed = raw.trim();
      if (!trimmed || trimmed === '{}') return null;
      try {
        obj = JSON.parse(trimmed);
      } catch {
        return { codecs: '', container: '', warning: trimmed };
      }
    }
    if (!obj || typeof obj !== 'object') return null;
    const vCodec = obj.video_codec || obj.vcodec || obj.codec || '';
    const aCodec = obj.audio_codec || obj.acodec || '';
    const container = obj.container || obj.format || obj.ext || '';
    const codecs = [vCodec, aCodec].filter(Boolean).map((c) => String(c).toUpperCase()).join(' / ');
    let warning = '';
    if (Array.isArray(obj.warnings) && obj.warnings.length > 0) {
      warning = obj.warnings.slice(0, 2).join(' · ');
    } else {
      warning = String(obj.warning || obj.probe_error || obj.error || obj.reason || obj.detail || '').trim();
    }
    const cleanContainer = String(container).trim().toUpperCase();
    if (!codecs && !cleanContainer && !warning) return null;
    return { codecs, container: cleanContainer, warning };
  }

  async function scanLibraryHealth() {
    if (scanningHealth) return;
    scanningHealth = true;
    try {
      const res = await fetch('/api/v1/issues/scan', { method: 'POST' });
      const d = await res.json().catch(() => ({}));
      if (res.ok) {
        const scanned = Number(d.scanned ?? d.files_scanned ?? d.checked ?? d.total ?? 0);
        const flagged = Number(d.flagged ?? d.issues_flagged ?? d.created ?? 0);
        onNotice?.(tf('Scanned {n} files — {m} issues flagged', { n: scanned, m: flagged }));
        await onIssuesChanged?.();
      } else {
        onNotice?.(d.detail || t('Library health scan failed.'));
      }
    } catch {
      onNotice?.(t('Network error running library health scan.'));
    } finally {
      scanningHealth = false;
    }
  }

  async function verifyIssueFile(issue) {
    if (issueBusyIds[issue.id]) return;
    issueBusyIds = { ...issueBusyIds, [issue.id]: true };
    try {
      const res = await fetch(`/api/v1/issues/${issue.id}/verify`, { method: 'POST' });
      const d = await res.json().catch(() => ({}));
      if (res.ok) {
        onNotice?.(d.detail || d.message || (d.healthy === false ? t('Verification confirmed file errors.') : t('File verification complete.')));
        await onIssuesChanged?.();
      } else {
        onNotice?.(d.detail || t('Could not verify media file.'));
      }
    } catch {
      onNotice?.(t('Network error verifying media file.'));
    } finally {
      const { [issue.id]: _, ...rest } = issueBusyIds;
      issueBusyIds = rest;
    }
  }

  async function replaceIssueFile(issue) {
    if (issueBusyIds[issue.id]) return;
    issueBusyIds = { ...issueBusyIds, [issue.id]: true };
    try {
      const res = await fetch(`/api/v1/issues/${issue.id}/replace`, { method: 'POST' });
      const d = await res.json().catch(() => ({}));
      if (res.ok) {
        onNotice?.(d.detail || d.message || t('Queued replacement search — current file kept until upgrade imports.'));
        await onIssuesChanged?.();
      } else {
        onNotice?.(d.detail || t('Could not queue replacement search.'));
      }
    } catch {
      onNotice?.(t('Network error queueing replacement search.'));
    } finally {
      const { [issue.id]: _, ...rest } = issueBusyIds;
      issueBusyIds = rest;
    }
  }

  async function deleteIssue(issue) {
    if (issueBusyIds[issue.id]) return;
    const ok = await confirmAction({
      title: t('Delete Reported Issue?'),
      message: `${t('Delete this reported issue permanently?')}\n\n${issue.title_name || issue.rel_path || `#${issue.id}`}`,
      confirmLabel: t('Delete'),
      cancelLabel: t('Cancel'),
      tone: 'danger',
    });
    if (!ok) return;
    issueBusyIds = { ...issueBusyIds, [issue.id]: true };
    try {
      const res = await fetch(`/api/v1/issues/${issue.id}`, { method: 'DELETE' });
      if (res.ok) {
        onNotice?.(tf('Deleted issue #{id}.', { id: issue.id }));
        await onIssuesChanged?.();
      } else {
        const d = await res.json().catch(() => ({}));
        onNotice?.(d.detail || t('Could not delete issue.'));
      }
    } catch {
      onNotice?.(t('Network error deleting issue.'));
    } finally {
      const { [issue.id]: _, ...rest } = issueBusyIds;
      issueBusyIds = rest;
    }
  }

  function formatReqTarget(tg) {
    if (!tg) return '';
    if (tg.scope === 'season') return `S${String(tg.season_number).padStart(2, '0')}`;
    if (tg.scope === 'episode') return `S${String(tg.season_number).padStart(2, '0')}E${String(tg.episode_number).padStart(2, '0')}`;
    return t('All Seasons');
  }

  async function approveRequest(id) {
    if (reqBusyIds[id]) return;
    reqBusyIds = { ...reqBusyIds, [id]: true };
    try {
      const res = await fetch(`/api/v1/requests/${id}/approve`, { method: 'POST' });
      if (res.ok) {
        onNotice?.(t('Approved and added to library with quality slots.'));
        await onRefresh?.();
        await onRequestsChanged?.();
      } else {
        const d = await res.json().catch(() => ({}));
        onNotice?.(d.detail || t('Could not approve request.'));
      }
    } catch {
      onNotice?.(t('Network error approving request.'));
    } finally {
      const { [id]: _, ...rest } = reqBusyIds;
      reqBusyIds = rest;
    }
  }

  async function denyRequest(id) {
    if (reqBusyIds[id]) return;
    reqBusyIds = { ...reqBusyIds, [id]: true };
    try {
      const res = await fetch(`/api/v1/requests/${id}/deny`, { method: 'POST' });
      if (res.ok) {
        await onRefresh?.();
        await onRequestsChanged?.();
      } else {
        const d = await res.json().catch(() => ({}));
        onNotice?.(d.detail || t('Could not deny request.'));
      }
    } catch {
      onNotice?.(t('Network error denying request.'));
    } finally {
      const { [id]: _, ...rest } = reqBusyIds;
      reqBusyIds = rest;
    }
  }
</script>

{#if showNewReq}
  <form class="v-drawer req-drawer" onsubmit={createRequest}>
    <div class="drawer-head">
      <p class="v-kicker">SUBMIT REQUEST</p>
      <h3>Request a Movie or Series</h3>
    </div>
    <div class="form-grid-3">
      <label class="v-field span-2">
        <span class="v-field-label">Title</span>
        <input id="activityview-input-1" name="activityview_input_1"  class="v-input" type="text" placeholder="e.g. Severance or Dune: Messiah" bind:value={newReqTitle} required />
      </label>
      <label class="v-field">
        <span class="v-field-label">Type</span>
        <select id="activityview-select-2" name="activityview_select_2" class="v-input" bind:value={newReqType}>
          <option value="movie">{t('Movie')}</option>
          <option value="tv">{t('TV Series')}</option>
        </select>
      </label>
      <div class="v-field">
        <label class="v-field-label" for="activityview-input-3">Year</label>
        <NumericSelect id="activityview-input-3" name="activityview_input_3" bind:value={newReqYear} options={reqYearOptions} min={1900} max={curYear + 2} />
      </div>
    </div>
    <div class="drawer-foot">
      <button type="button" class="v-btn-ghost" disabled={submittingReq} onclick={() => (showNewReq = false)}>Cancel</button>
      <button type="submit" class="v-btn" disabled={submittingReq}><Plus size={15} /> {submittingReq ? t('Submitting…') : t('Submit Request')}</button>
    </div>
  </form>
{/if}

{#if readyNotices.length > 0}
  <div class="ready-notices" role="status">
    {#each readyNotices as n (n.request_id)}
      <div class="v-card ready-notice">
        <span class="ready-text"><Check size={15} /> {tf('{title} is ready to watch.', { title: n.year ? `${n.title} (${n.year})` : n.title })}</span>
        <button type="button" class="v-btn-ghost xs-b" disabled={readyBusyId === n.request_id} onclick={() => dismissReady(n.request_id)}>
          <X size={13} /> {t('Dismiss')}
        </button>
      </div>
    {/each}
  </div>
{/if}

{#if mediaRequests.length === 0}
  <div class="v-card empty-hero">
    <div class="empty-ring"><Inbox size={26} /></div>
    <h3>{isOwner ? t('No Pending Requests') : t('No requests yet')}</h3>
    {#if session.user?.role === 'kid'}
      <p>{t('Open Discover and pick something to ask for.')}</p>
    {:else}
      <p>{isOwner ? t('Requests submitted by household users or connected AI assistants appear here for one-click approval.') : t('Ask for a movie or show and it appears here while it is being found and downloaded.')}</p>
      <button type="button" class="v-btn" onclick={() => (showNewReq = true)}><Plus size={15} /> Create Request</button>
    {/if}
  </div>
{:else}
  {#if statusCounts.all >= 6 || statusFilter !== 'all' || requesterFilter || mediaTypeFilter !== 'all' || searchQuery.trim()}
  <div class="req-triage-bar">
    <div class="req-pills" role="group" aria-label={t('Filter requests by status')}>
      <button type="button" class="req-pill" class:active={statusFilter === 'all'} aria-pressed={statusFilter === 'all'} onclick={() => (statusFilter = 'all')}>
        {t('All')} <span class="tnum">({statusCounts.all})</span>
      </button>
      <button type="button" class="req-pill" class:active={statusFilter === 'pending'} aria-pressed={statusFilter === 'pending'} onclick={() => (statusFilter = 'pending')}>
        {t('Pending')} <span class="tnum">({statusCounts.pending})</span>
      </button>
      <button type="button" class="req-pill" class:active={statusFilter === 'downloading'} aria-pressed={statusFilter === 'downloading'} onclick={() => (statusFilter = 'downloading')}>
        {t('Downloading')} <span class="tnum">({statusCounts.downloading})</span>
      </button>
      <button type="button" class="req-pill" class:active={statusFilter === 'ready'} aria-pressed={statusFilter === 'ready'} onclick={() => (statusFilter = 'ready')}>
        {t('Ready')} <span class="tnum">({statusCounts.ready})</span>
      </button>
      <button type="button" class="req-pill" class:active={statusFilter === 'denied'} aria-pressed={statusFilter === 'denied'} onclick={() => (statusFilter = 'denied')}>
        {t('Denied')} <span class="tnum">({statusCounts.denied})</span>
      </button>
    </div>

    <div class="req-filters">
      {#if isOwner}
        <select
          id="requests-filter-requester"
          name="requests_filter_requester"
          class="v-input req-sel"
          aria-label={t('Requester')}
          bind:value={requesterFilter}
        >
          <option value="">{t('All Users')}</option>
          {#each distinctRequesters as u (u)}
            <option value={u}>{u}</option>
          {/each}
        </select>
      {/if}

      <select
        id="requests-filter-media-type"
        name="requests_filter_media_type"
        class="v-input req-sel"
        aria-label={t('Media Type')}
        bind:value={mediaTypeFilter}
      >
        <option value="all">{t('All')}</option>
        <option value="movie">{t('Movies')}</option>
        <option value="tv">{t('TV')}</option>
      </select>

      <select
        id="requests-sort-by"
        name="requests_sort_by"
        class="v-input req-sel"
        aria-label={t('Sort requests')}
        bind:value={sortBy}
      >
        <option value="newest">{t('Newest First')}</option>
        <option value="votes">{t('Most Wanted (Votes)')}</option>
        <option value="oldest">{t('Oldest First')}</option>
      </select>

      <div class="req-search-wrap">
        <Search size={14} class="req-search-ic" />
        <input
          id="requests-filter-search"
          name="requests_filter_search"
          type="search"
          class="v-input req-search-in"
          placeholder={t('Search title…')}
          aria-label={t('Search requests by title')}
          bind:value={searchQuery}
        />
        {#if searchQuery}
          <button type="button" class="req-search-clr" aria-label={t('Clear search')} onclick={() => (searchQuery = '')}>
            <X size={13} />
          </button>
        {/if}
      </div>
    </div>
  </div>
  {/if}

  {#if isOwner && (visiblePendingRequests.length > 0 || selectedPendingIds.length > 0)}
    <div class="req-bulk-bar" class:has-sel={selectedPendingIds.length > 0}>
      <label class="req-select-all">
        <input
          id="requests-select-all-pending"
          name="requests_select_all_pending"
          type="checkbox"
          checked={allVisiblePendingSelected}
          disabled={bulkBusy || visiblePendingRequests.length === 0}
          onchange={toggleSelectAllPending}
        />
        <span>{t('Select All Pending')} <span class="tnum">({visiblePendingRequests.length})</span></span>
      </label>

      {#if selectedPendingIds.length > 0}
        <div class="req-bulk-acts">
          <button
            type="button"
            class="v-btn xs-b"
            disabled={bulkBusy}
            onclick={() => runBulkRequests('approve')}
          >
            <Check size={14} /> {t('Approve Selected')} <span class="tnum">({selectedPendingIds.length})</span>
          </button>
          <button
            type="button"
            class="v-btn-danger xs-b"
            disabled={bulkBusy}
            onclick={() => runBulkRequests('deny')}
          >
            <X size={14} /> {t('Deny Selected')} <span class="tnum">({selectedPendingIds.length})</span>
          </button>
          <button
            type="button"
            class="v-btn-ghost xs-b"
            disabled={bulkBusy}
            onclick={() => (selectedIds = {})}
          >
            {t('Clear')}
          </button>
        </div>
      {/if}
    </div>
  {/if}

  {#if filteredRequests.length === 0}
    <div class="v-card req-filter-empty">
      <p>{t('No requests match your current filters.')}</p>
      {#if hasActiveFilters}
        <button type="button" class="v-btn-ghost xs-b" onclick={resetTriageFilters}>{t('Reset Filters')}</button>
      {/if}
    </div>
  {:else}
    <div class="req-grid">
      {#each filteredRequests as rq (rq.id)}
        {@const rp = reqProgress[rq.id] || null}
        {@const st = rp?.stage || rq.status}
        {@const step = reqStageStep(st)}
        {@const reason = reqStatusReason(rq, rp, st)}
        {@const votes = reqVoteCount(rq)}
        {@const voted = reqViewerVoted(rq)}
        {@const watchTitleId = Number(rq.title_id || rp?.title_id || 0)}
        {@const canWatchReq = Boolean(playerEnabled && watchTitleId > 0 && (rq.playable || rp?.playable || st === 'available' || st === 'partial' || rp?.stream_ready))}
        <div class="v-card req-card" class:gold-edge={rq.status === 'pending'} class:is-selected={Boolean(selectedIds[rq.id])}>
          <div class="card-head">
            <div class="card-head-left">
              {#if isOwner && rq.status === 'pending'}
                <input
                  id="req-select-{rq.id}"
                  name="req_select_{rq.id}"
                  type="checkbox"
                  class="req-chk"
                  aria-label={`${t('Select request')}: ${rq.title}`}
                  checked={Boolean(selectedIds[rq.id])}
                  disabled={bulkBusy || Boolean(reqBusyIds[rq.id])}
                  onchange={() => toggleSelectRequest(rq.id)}
                />
              {/if}
              <div class="card-head-copy">
                <h4 class="item-title">{rq.title}</h4>
                <span class="item-meta">{rq.media_type.toUpperCase()} {#if rq.year}· {rq.year}{/if} · {tf('by {name}', { name: rq.requested_by })}</span>
                {#if reason}
                  <div class="req-reason-badge" class:ready={canWatchReq || st === 'available' || rq.status === 'fulfilled'}>
                    {reason}
                  </div>
                {/if}
                <div class="req-tag-row">
                  {#if votes > 0}
                    <span class="v-pill indigo tnum" style="font-size:0.68rem; padding:1px 7px;">
                      {tf('{n} wanted', { n: votes })}
                    </span>
                  {/if}
                  {#if rq.targets?.length > 0}
                    {#each rq.targets.slice(0, 8) as tg, ti (ti)}
                      <span class="v-pill cyan tnum" style="font-size:0.68rem; padding:1px 7px;">{formatReqTarget(tg)}</span>
                    {/each}
                    {#if rq.targets.length > 8}<span class="v-pill tnum" style="font-size:0.68rem;">+{rq.targets.length - 8}</span>{/if}
                  {/if}
                </div>
              </div>
            </div>
            <span class="v-pill {reqTone(st)}">
              {#if rp && rq.status === 'approved'}{reqStageLabel(st)}{:else}{statusLabel(rq.status)}{/if}
            </span>
          </div>

          {#if rq.status === 'approved'}
            <div class="req-prog-box">
              <div class="req-steps" aria-label={t('Request progress')}>
                <span class="req-step done">{t('Requested')}</span>
                <span class="req-step-sep">›</span>
                <span class="req-step" class:done={step >= 2}>{t('Approved')}</span>
                <span class="req-step-sep">›</span>
                <span class="req-step" class:done={step >= 3} class:active={step === 3}>{t('Downloading')}</span>
                <span class="req-step-sep">›</span>
                <span class="req-step" class:done={step >= 4}>{t('Ready')}</span>
              </div>

              <div class="prog-track req-prog-track">
                <div
                  class="prog-fill"
                  class:ready={st === 'available'}
                  class:unpacking={st === 'unpacking' || st === 'importing' || st === 'partial'}
                  class:paused={st === 'paused' || st === 'queued'}
                  class:stalled={st === 'warning'}
                  class:searching={st === 'searching'}
                  style:width={`${st === 'searching' ? 18 : Math.min(100, Math.max(0, rp?.progress_pct || 0))}%`}
                ></div>
              </div>

              <div class="req-prog-meta tnum">
                <span class="req-prog-detail">
                  {t(rp?.detail || 'Approved — waiting for release grab')}
                  {#if rp?.speed_kbps > 0} · {fmtSpeed(rp.speed_kbps)}{/if}
                  {#if rp?.eta_seconds > 0} · {fmtETA(rp.eta_seconds)}{/if}
                </span>
                <div class="req-prog-right">
                  {#if rp?.source}<span class="cat-chip">{rp.source}</span>{/if}
                  {#if rp && (rp.progress_pct > 0 || st === 'available')}
                    <strong class="req-pct">{rp.progress_pct.toFixed(st === 'available' ? 0 : 1)}%</strong>
                  {/if}
                </div>
              </div>

              {#if rp?.status_messages?.length > 0}
                <div class="stall-note"><AlertTriangle size={12} /> {rp.status_messages[0]}</div>
              {/if}
            </div>
          {/if}

          <div class="req-actions">
            {#if canWatchReq}
              <button
                type="button"
                class="v-btn xs-b"
                onclick={() => openWatchForRequest(rq, rp)}
              >
                {#if rp?.stream_ready && st !== 'available' && !rq.playable}
                  <Zap size={14} /> {t('Stream Now')}
                {:else}
                  <Play size={14} fill="currentColor" /> {t('Watch Now')}
                {/if}
              </button>
            {/if}

            {#if rq.status === 'pending' && isOwner}
              <button type="button" class="v-btn" disabled={bulkBusy || !!reqBusyIds[rq.id]} onclick={() => approveRequest(rq.id)}><Check size={15} /> Approve & Add</button>
              <button type="button" class="v-btn-ghost" disabled={bulkBusy || !!reqBusyIds[rq.id]} onclick={() => denyRequest(rq.id)}><X size={15} /> Deny</button>
            {/if}

            {#if (rq.status === 'pending' || rq.status === 'approved') && !canWatchReq}
              <button
                type="button"
                class="req-vote-btn"
                class:active={voted}
                aria-pressed={voted}
                disabled={Boolean(voteBusyIds[rq.id])}
                title={voted ? t('You will be notified when ready') : t('+1 Notify Me Too')}
                onclick={() => voteRequest(rq)}
              >
                <ThumbsUp size={13} />
                <span>{voted ? t('+1 Voted') : '+1'}</span>
                {#if votes > 0}<span class="tnum">({votes})</span>{/if}
              </button>
            {/if}
          </div>
        </div>
      {/each}
    </div>
  {/if}
{/if}

{#if mediaIssues.length > 0 || isOwner}
  <section class="v-card" style="margin-top: 18px;">
    <div class="iss-toolbar">
      <div>
        <p class="v-kicker">{t('MEDIA ISSUES & LIBRARY HEALTH')}</p>
        <h3 style="margin:0;">
          {t('Reported Playback & File Issues')}
          <span class="tnum">({mediaIssues.filter((x) => x.status === 'open' || x.status === 'in_progress').length} {t('open')})</span>
        </h3>
      </div>

      <div class="iss-toolbar-acts">
        <div class="req-pills" role="group" aria-label={t('Filter issues by source')}>
          <button
            type="button"
            class="req-pill"
            class:active={issueSourceFilter === 'all'}
            aria-pressed={issueSourceFilter === 'all'}
            onclick={() => (issueSourceFilter = 'all')}
          >
            {t('All')} <span class="tnum">({issueCounts.all})</span>
          </button>
          <button
            type="button"
            class="req-pill"
            class:active={issueSourceFilter === 'system'}
            aria-pressed={issueSourceFilter === 'system'}
            onclick={() => (issueSourceFilter = 'system')}
          >
            {t('Auto-Flagged')} <span class="tnum">({issueCounts.system})</span>
          </button>
          <button
            type="button"
            class="req-pill"
            class:active={issueSourceFilter === 'user'}
            aria-pressed={issueSourceFilter === 'user'}
            onclick={() => (issueSourceFilter = 'user')}
          >
            {t('User Reported')} <span class="tnum">({issueCounts.user})</span>
          </button>
        </div>

        {#if isOwner}
          <button
            type="button"
            class="v-btn-ghost xs-b"
            disabled={scanningHealth}
            onclick={scanLibraryHealth}
          >
            <RefreshCw size={13} class={scanningHealth ? 'iss-spin' : ''} />
            {scanningHealth ? t('Scanning…') : t('Scan Library Health')}
          </button>
        {/if}
      </div>
    </div>

    {#if filteredIssues.length === 0}
      <p class="iss-empty">
        {mediaIssues.length === 0
          ? t('No playback or file health issues reported. Run Scan Library Health anytime to probe your media files.')
          : t('No issues match the selected source filter.')}
      </p>
    {:else}
      <div class="req-grid">
        {#each filteredIssues as iss (iss.id)}
          {@const isAuto = issueSourceKind(iss) === 'system'}
          {@const failAt = formatIssueTimestamp(iss.position_sec)}
          {@const modeLabel = formatStreamMode(iss.stream_mode)}
          {@const diag = parseDiagnosticsSummary(iss.diagnostics_json)}
          <div class="v-card req-card" class:gold-edge={iss.status === 'open'}>
            <div class="card-head">
              <div>
                <div class="iss-source-row">
                  <span class="v-pill" class:cyan={isAuto} class:gold={!isAuto}>
                    {#if isAuto}
                      <ShieldAlert size={11} /> {t('Auto-Flagged')}
                    {:else}
                      {t('User Reported')}
                    {/if}
                  </span>
                  {#if modeLabel}
                    <span class="cat-chip">{modeLabel}</span>
                  {/if}
                  {#if failAt}
                    <span class="cat-chip fail tnum">{tf('Failed at {time}', { time: failAt })}</span>
                  {/if}
                </div>
                <h4 class="item-title" style="margin-top:6px;">{iss.title_name || iss.rel_path}</h4>
                <span class="item-meta">{iss.category.replace('_', ' ')} · {t('by')} {iss.reported_by}{#if iss.rel_path} · {iss.rel_path}{/if}</span>
              </div>
              <span class="v-pill" class:amber={iss.status === 'open' || iss.status === 'in_progress'} class:emerald={iss.status === 'resolved'} class:coral={iss.status === 'dismissed'}>
                {statusLabel(iss.status)}
              </span>
            </div>

            {#if diag}
              <div class="iss-diag-box">
                {#if diag.container || diag.codecs}
                  <span class="iss-diag-tech mono">
                    {[diag.container, diag.codecs].filter(Boolean).join(' · ')}
                  </span>
                {/if}
                {#if diag.warning}
                  <span class="iss-diag-warn">{diag.warning}</span>
                {/if}
              </div>
            {/if}

            {#if iss.description}
              <p class="item-meta" style="margin:6px 0 0; color:#cbd5e1;">{iss.description}</p>
            {/if}
            {#if iss.resolution_note}
              <p class="item-meta" style="margin:4px 0 0; color:#6ee7b7;">{iss.resolution_note}</p>
            {/if}
            {#if isOwner}
              <div class="req-actions" style="margin-top:10px;">
                <button
                  type="button"
                  class="v-btn-ghost xs-b"
                  disabled={!!issueBusyIds[iss.id]}
                  onclick={() => verifyIssueFile(iss)}
                  title={t('Probe and verify media file integrity')}
                >
                  <ShieldCheck size={13} /> {t('Verify File')}
                </button>
                {#if iss.status !== 'resolved'}
                  <button
                    type="button"
                    class="v-btn-ghost xs-b"
                    disabled={!!issueBusyIds[iss.id]}
                    onclick={() => replaceIssueFile(iss)}
                    title={t('Queue replacement search without deleting current file')}
                  >
                    <RotateCcw size={13} /> {t('Replace / Re-Search')}
                  </button>
                  <button type="button" class="v-btn xs-b" disabled={!!issueBusyIds[iss.id]} onclick={() => updateIssueStatus(iss, 'resolved')}>
                    <Check size={13} /> {t('Resolve')}
                  </button>
                {/if}
                {#if iss.status === 'open'}
                  <button type="button" class="v-btn-ghost xs-b" disabled={!!issueBusyIds[iss.id]} onclick={() => updateIssueStatus(iss, 'dismissed')}>
                    <X size={13} /> {t('Dismiss')}
                  </button>
                {/if}
                <button type="button" class="v-btn-danger xs-b" disabled={!!issueBusyIds[iss.id]} onclick={() => deleteIssue(iss)}>
                  <Trash2 size={13} /> {t('Delete')}
                </button>
              </div>
            {/if}
          </div>
        {/each}
      </div>
    {/if}
  </section>
{/if}

<style>
  .req-drawer { margin-bottom: 18px; }
  .drawer-head { margin-bottom: 14px; }
  .drawer-head h3 { margin: 0; font-size: 1.04rem; font-weight: 700; }
  .form-grid-3 { display: grid; grid-template-columns: repeat(auto-fit, minmax(190px, 1fr)); gap: 14px; }
  .span-2 { grid-column: span 2; }
  .drawer-foot { display: flex; justify-content: flex-end; gap: 10px; margin-top: 16px; }
  .ready-notices { display: flex; flex-direction: column; gap: 8px; margin-bottom: 16px; }
  .ready-notice { display: flex; align-items: center; justify-content: space-between; gap: 12px; padding: 10px 14px; border-color: rgba(16, 185, 129, 0.45); }
  .ready-notice button, .ready-text :global(svg) { flex-shrink: 0; }
  .ready-text { display: inline-flex; align-items: center; gap: 8px; min-width: 0; overflow-wrap: anywhere; font-size: 0.9rem; font-weight: 600; color: #6ee7b7; }
  .req-triage-bar {
    display: flex; align-items: center; justify-content: space-between; gap: 10px; flex-wrap: wrap;
    margin-bottom: 12px; padding: 10px 12px; border-radius: 11px;
    background: rgba(15, 23, 42, 0.65); border: 1px solid rgba(148, 163, 184, 0.16);
  }
  .req-pills { display: flex; align-items: center; gap: 6px; flex-wrap: wrap; }
  .req-pill {
    display: inline-flex; align-items: center; gap: 5px; height: 32px; padding: 0 11px;
    border-radius: 8px; border: 1px solid rgba(148, 163, 184, 0.2);
    background: rgba(15, 23, 42, 0.8); color: #cbd5e1; font-size: 0.79rem; font-weight: 600; cursor: pointer;
  }
  .req-pill:hover { border-color: rgba(129, 140, 248, 0.45); color: #f8fafc; }
  .req-pill.active {
    background: rgba(99, 102, 241, 0.24); border-color: rgba(129, 140, 248, 0.62); color: #fff;
  }
  .req-filters { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
  .req-sel { height: 32px; padding: 0 10px; font-size: 0.79rem; width: auto; min-width: 118px; }
  .req-search-wrap { position: relative; width: 210px; }
  :global(.req-search-ic) { position: absolute; left: 10px; top: 50%; transform: translateY(-50%); color: #64748b; pointer-events: none; }
  .req-search-in { height: 32px; width: 100%; padding: 0 28px 0 30px; font-size: 0.79rem; }
  .req-search-clr {
    position: absolute; right: 4px; top: 50%; transform: translateY(-50%); width: 24px; height: 24px;
    border: none; background: transparent; color: #94a3b8; display: grid; place-items: center; cursor: pointer;
  }
  .req-bulk-bar {
    display: flex; align-items: center; justify-content: space-between; gap: 10px; flex-wrap: wrap;
    margin-bottom: 14px; padding: 9px 13px; border-radius: 10px;
    background: rgba(15, 23, 42, 0.55); border: 1px solid rgba(148, 163, 184, 0.16);
  }
  .req-bulk-bar.has-sel {
    background: rgba(99, 102, 241, 0.12); border-color: rgba(129, 140, 248, 0.45);
  }
  .req-select-all {
    display: inline-flex; align-items: center; gap: 8px; font-size: 0.81rem; font-weight: 600;
    color: #e2e8f0; cursor: pointer; user-select: none;
  }
  .req-select-all input, .req-chk { accent-color: #6366f1; width: 15px; height: 15px; cursor: pointer; margin: 0; }
  .req-chk { margin-top: 3px; flex-shrink: 0; }
  .req-bulk-acts { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
  .req-filter-empty {
    display: flex; align-items: center; justify-content: space-between; gap: 12px; flex-wrap: wrap;
    padding: 18px 20px; color: var(--muted); font-size: 0.86rem;
  }
  .req-filter-empty p { margin: 0; }
  .req-grid { display: grid; grid-template-columns: repeat(auto-fill, minmax(290px, 1fr)); gap: 16px; }
  .card-head { display: flex; justify-content: space-between; align-items: flex-start; gap: 10px; }
  .card-head-left { display: flex; align-items: flex-start; gap: 9px; min-width: 0; flex: 1; }
  .card-head-copy { min-width: 0; flex: 1; overflow-wrap: anywhere; }
  .req-card.is-selected { border-color: rgba(129, 140, 248, 0.65); box-shadow: 0 0 0 1px rgba(99, 102, 241, 0.35); }
  .item-title { margin: 0; font-size: 1rem; font-weight: 700; }
  .item-meta { display: block; font-size: 0.78rem; color: var(--muted); margin-top: 3px; }
  .req-actions { display: flex; flex-wrap: wrap; gap: 8px; margin-top: 14px; }
  .req-card { display: flex; flex-direction: column; gap: 10px; }
  .req-card .card-head > div:first-child { min-width: 0; overflow-wrap: anywhere; }
  .req-prog-box { display: flex; flex-direction: column; gap: 7px; padding-top: 8px; border-top: 1px solid rgba(148, 163, 184, 0.1); }
  .req-steps { display: flex; align-items: center; gap: 5px; flex-wrap: wrap; font-size: 0.7rem; font-weight: 600; color: var(--muted); }
  .req-step.done { color: #a5b4fc; }
  .req-step.active { color: #6ee7b7; }
  .req-step-sep { opacity: 0.4; }
  .req-prog-track { height: 6px; }
  .prog-fill.ready { background: linear-gradient(90deg, #10b981, #34d399); }
  .prog-fill.searching { background: linear-gradient(90deg, #4f46e5, #818cf8); opacity: 0.55; }
  .req-prog-meta { display: flex; justify-content: space-between; align-items: center; gap: 8px; flex-wrap: wrap; font-size: 0.76rem; color: #cbd5e1; }
  .req-prog-detail { color: var(--muted); }
  .req-prog-right { display: inline-flex; align-items: center; gap: 6px; }
  .req-pct { color: #f8fafc; font-size: 0.78rem; }
  .empty-hero { text-align: center; padding: 48px 24px; display: flex; flex-direction: column; align-items: center; gap: 10px; }
  .empty-ring { width: 64px; height: 64px; border-radius: 50%; display: grid; place-items: center; background: var(--indigo-soft); color: #818cf8; border: 2px solid #6366f1; box-shadow: 0 0 0 7px rgba(99, 102, 241, 0.08), 0 0 24px rgba(99, 102, 241, 0.3); margin-bottom: 4px; }
  .empty-hero h3 { margin: 0; font-size: 1.14rem; }
  .empty-hero p { margin: 0; color: var(--muted); font-size: 0.86rem; max-width: 46ch; }
  .cat-chip { padding: 1px 6px; border-radius: 5px; background: rgba(99, 102, 241, 0.16); color: #c7d2fe; font-size: 0.7rem; font-weight: 600; }
  .cat-chip.fail { background: rgba(244, 63, 94, 0.16); color: #fda4af; }
  .req-reason-badge {
    margin-top: 6px; padding: 4px 9px; border-radius: 7px;
    background: rgba(99, 102, 241, 0.13); border: 1px solid rgba(129, 140, 248, 0.28);
    color: #e0e7ff; font-size: 0.76rem; font-weight: 600; line-height: 1.35;
  }
  .req-reason-badge.ready {
    background: rgba(16, 185, 129, 0.14); border-color: rgba(52, 211, 153, 0.38); color: #6ee7b7;
  }
  .req-tag-row { display: flex; gap: 5px; flex-wrap: wrap; margin-top: 6px; }
  .req-vote-btn {
    display: inline-flex; align-items: center; gap: 5px;
    height: 30px; padding: 0 10px; border-radius: 8px;
    border: 1px solid rgba(148, 163, 184, 0.25);
    background: rgba(15, 23, 42, 0.8); color: #cbd5e1;
    font-size: 0.76rem; font-weight: 700; cursor: pointer;
  }
  .req-vote-btn:hover:not(:disabled) { border-color: #818cf8; color: #fff; }
  .req-vote-btn.active {
    background: rgba(99, 102, 241, 0.24); border-color: rgba(129, 140, 248, 0.65); color: #e0e7ff;
  }
  .req-vote-btn:disabled { opacity: 0.55; cursor: not-allowed; }
  .iss-toolbar {
    display: flex; align-items: flex-start; justify-content: space-between; gap: 12px; flex-wrap: wrap;
    margin-bottom: 14px;
  }
  .iss-toolbar-acts { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
  .iss-empty { margin: 4px 0 0; font-size: 0.84rem; color: var(--muted); }
  .iss-source-row { display: flex; align-items: center; gap: 6px; flex-wrap: wrap; }
  .iss-diag-box {
    display: flex; flex-direction: column; gap: 3px;
    padding: 7px 10px; border-radius: 8px;
    background: rgba(15, 23, 42, 0.72); border: 1px solid rgba(148, 163, 184, 0.16);
    font-size: 0.74rem;
  }
  .iss-diag-tech { color: #a5b4fc; font-weight: 600; }
  .iss-diag-warn { color: #fde68a; line-height: 1.35; }
  :global(.iss-spin) { animation: issSpin 0.9s linear infinite; }
  @keyframes issSpin { to { transform: rotate(360deg); } }
  .stall-note { display: inline-flex; align-items: center; gap: 6px; font-size: 0.76rem; color: #fda4af; }
  .prog-track { height: 7px; border-radius: 999px; background: rgba(51, 65, 85, 0.7); overflow: hidden; }
  .prog-fill { height: 100%; border-radius: 999px; background: linear-gradient(90deg, #6366f1, #818cf8); transition: width 0.3s ease; }
  .prog-fill.unpacking { background: linear-gradient(90deg, #06b6d4, #38bdf8); }
  .prog-fill.paused { background: linear-gradient(90deg, #d97706, #fbbf24); }
  .prog-fill.stalled { background: linear-gradient(90deg, #ef4444, #f59e0b); }
  @media (max-width: 780px) { .form-grid-3 { grid-template-columns: 1fr; } .span-2 { grid-column: span 1; } }
  @media (max-width: 640px) {
    .req-filters { width: 100%; }
    .req-sel { flex: 1 1 130px; min-width: 0; }
    .req-search-wrap { width: 100%; flex: 1 1 100%; }
    .req-grid { grid-template-columns: 1fr; }
    .req-prog-meta { flex-direction: column; align-items: flex-start; }
  }
</style>
