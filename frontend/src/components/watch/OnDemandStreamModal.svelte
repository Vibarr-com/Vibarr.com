<script>
  import { onMount, onDestroy } from 'svelte';
  import { apiUrl } from '../../lib/base.js';
  import { subscribeEvents } from '../../lib/events.js';
  import { session } from '../../lib/stores/workspace.svelte.js';
  import { portal } from '../../lib/portal.js';
  import { trapFocus } from '../../lib/a11y.js';
  import { getLang, t, tf } from '../../lib/i18n.svelte.js';
  import {
    X, Zap, Play, Shield, ShieldAlert, Plus, Trash2, Activity, Download,
    RefreshCw, HardDrive, CheckCircle2, AlertTriangle, Search, SlidersHorizontal, LoaderCircle,
    Flag,
  } from '@lucide/svelte';
  import CinemaPlayer from '../CinemaPlayer.svelte';

  let {
    mediaType = 'movie', // 'movie' | 'tv'
    titleId = 0,
    episodeId = 0,
    titleName = '',
    isOwner = false,
    inline = false,
    autoFullscreen = false,
    nextEpisodeTitle = '',
    onNextEpisode = null,
    audioBoost = $bindable('off'),
    onChangeAudioBoost = null,
    playbackRate = $bindable(1),
    onChangeSpeed = null,
    subtitlePreset = $bindable('default'),
    onChangeSubtitlePreset = null,
    onStreamTerminated = null,
    onUserInteract = null,
    onClose,
    onNotice,
  } = $props();

  let statusInfo = $state(null);
  let sources = $state([]);
  let loading = $state(true);
  let autoPlaying = $state(false);
  let autoStageMsg = $state('');
  let discovering = $state(false);
  let discoverNote = $state('');
  let err = $state('');

  // Owner-only collapsible Sources & Health Radar drawer (collapsed by default during 1-click auto-play)
  let showSourcesDrawer = $state(false);
  let showAdd = $state(false);
  let newProto = $state('usenet');
  let newTitle = $state('');
  let newURI = $state('');
  let savingSrc = $state(false);
  let probingId = $state(0);

  // Active playback state
  let playingBusy = $state(false);
  let seekingBusy = $state(false);
  let activeSession = $state(null);
  let activeSourceId = $state(0);
  let triedSourceIds = $state([]);
  let activeQualityLabel = $state('');
  let hasBackupSources = $state(false);
  let activeHLSId = $state('');
  let streamSrc = $state('');
  let activeDuration = $state(0);
  let timeOffset = $state(0);
  let activeBadge = $state('');
  let activeReason = $state('');
  let recoveryMsg = $state('');
  let vpnStatus = $state({ connected: false, kill_switch_enabled: false, status: 'unconfigured', country: '' });
  let keepingBusy = $state(false);
  let failoverBusy = $state(false);
  let videoEl = $state(null);
  let cinemaRef = $state(null);
  let activeTargetKey = '';

  // Owner Torrent No-VPN Warning confirmation dialog
  let vpnWarning = $state(null); // { source_id, message }
  let dontShowAgain = $state(false);

  // Defective video report popover + auto-flag + owner termination modal
  let showIssueForm = $state(false);
  let issueCategory = $state('playback');
  let issueDesc = $state('');
  let issueSending = $state(false);
  let issueFeedback = $state('');
  let terminatedModalMsg = $state('');
  let autoFlaggedKeys = new Set();
  let unsubTerminate = null;

  const QUICK_DEFECT_CHIPS = [
    { cat: 'playback', label: 'Buffering / freezes' },
    { cat: 'missing_audio', label: 'Audio out of sync' },
    { cat: 'bad_subtitles', label: 'Broken subtitles' },
    { cat: 'corrupt_file', label: 'Glitched video' },
  ];

  function currentStreamPosSec() {
    const cur = Number(videoEl?.currentTime || 0);
    return Math.max(0, Math.round(((Number(timeOffset) || 0) + (Number.isFinite(cur) && cur > 0 ? cur : 0)) * 10) / 10);
  }

  function buildDiagnosticsJson(extra = {}) {
    return JSON.stringify({
      stream_mode: 'ondemand',
      protocol: activeSession?.protocol || '',
      quality_label: activeQualityLabel || '',
      source_id: activeSourceId || 0,
      hls_session_id: activeHLSId || '',
      video_error_code: videoEl?.error?.code || 0,
      user_agent: typeof navigator !== 'undefined' ? navigator.userAgent : '',
      ...extra,
    });
  }

  async function submitStreamIssue(e, quickPreset = null) {
    e?.preventDefault?.();
    if (issueSending) return;
    const cat = quickPreset?.cat || issueCategory;
    const desc = quickPreset ? quickPreset.label : issueDesc.trim();
    issueSending = true;
    issueFeedback = '';
    try {
      const res = await fetch('/api/v1/issues', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          media_type: mediaType === 'tv' ? 'tv' : 'movie',
          title_id: Number(titleId || 0),
          episode_id: Number(episodeId || 0),
          rel_path: '',
          title_name: titleName || t('Untitled'),
          category: cat,
          description: desc,
          stream_mode: 'ondemand',
          position_sec: currentStreamPosSec(),
          diagnostics_json: buildDiagnosticsJson(),
        }),
      });
      if (res.ok) {
        issueDesc = '';
        showIssueForm = false;
        issueFeedback = t('Issue reported to the server owner.');
        onNotice?.(issueFeedback);
      } else {
        const d = await res.json().catch(() => ({}));
        issueFeedback = d.detail || t('Could not submit issue.');
      }
    } catch {
      issueFeedback = t('Network error submitting issue.');
    } finally {
      issueSending = false;
    }
  }

  function maybeAutoFlagDecodeError(errInfo = '') {
    const errCode = Number(videoEl?.error?.code || 0);
    if (errCode !== 3 && !String(errInfo).toLowerCase().includes('decode')) return;
    const dedupeKey = `odm:${mediaType}:${titleId}:${episodeId}:${activeSourceId}`;
    if (autoFlaggedKeys.has(dedupeKey)) return;
    autoFlaggedKeys.add(dedupeKey);
    fetch('/api/v1/issues', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({
        media_type: mediaType === 'tv' ? 'tv' : 'movie',
        title_id: Number(titleId || 0),
        episode_id: Number(episodeId || 0),
        rel_path: '',
        title_name: titleName || t('Untitled'),
        category: 'corrupt_file',
        description: 'Automatic diagnostic: browser MEDIA_ERR_DECODE after stream recovery failed.',
        stream_mode: 'ondemand',
        position_sec: currentStreamPosSec(),
        diagnostics_json: buildDiagnosticsJson({ auto_reason: 'MEDIA_ERR_DECODE' }),
      }),
    }).catch(() => {});
  }

  async function triggerTerminatedByOwner(customMsg) {
    const msg = String(customMsg || '').trim() || t('The server owner ended this active playback session.');
    try { videoEl?.pause?.(); } catch {}
    await cinemaRef?.exitFullscreen?.();
    await stopCurrentStream(false);
    if (onStreamTerminated) {
      onStreamTerminated(msg);
      return;
    }
    terminatedModalMsg = msg;
  }

  // VPN status only applies to BitTorrent streaming; Usenet uses direct encrypted provider connections.
  const showVpnBadge = $derived(
    isOwner && (
      activeSession?.protocol === 'torrent' ||
      Boolean(vpnWarning) ||
      (showSourcesDrawer && !activeSession && sources.some((s) => s.protocol === 'torrent'))
    )
  );

  let activeAbort = null;
  let seekAbort = null;
  let seekDebounceTimer = null;
  let seekSeq = 0;
  let keepaliveTimer = null;
  let recoveryAttempts = 0;
  let lastRecoveryPos = -1;
  let destroyed = false;

  function browserSupportsHLS() {
    if (typeof document === 'undefined' || typeof window === 'undefined') return false;
    const v = document.createElement('video');
    if (v.canPlayType('application/vnd.apple.mpegurl')) return true;
    return typeof window.MediaSource !== 'undefined' || typeof window.ManagedMediaSource !== 'undefined';
  }

  function detectClientCaps() {
    if (typeof document === 'undefined' || typeof navigator === 'undefined') {
      return { container_mp4: true, supports_hevc: false, supports_av1: false, supports_hls: false, is_apple_safari: false };
    }
    const ua = (navigator.userAgent || '').toLowerCase();
    const isIOS = /iphone|ipad|ipod/.test(ua) || (navigator.platform === 'MacIntel' && navigator.maxTouchPoints > 1);
    const isChromium = /chrome\/|chromium\/|edg\/|crios\//.test(ua);
    const isFirefox = /firefox\/|fxios\//.test(ua);
    const isSafari = isIOS || (/safari\//.test(ua) && !isChromium && !isFirefox && !/android/.test(ua));
    const v = document.createElement('video');
    const supportsHLS = browserSupportsHLS() || isIOS;
    const supportsHEVC = isIOS || Boolean(
      v.canPlayType('video/mp4; codecs="hvc1.1.6.L93.B0"') ||
      v.canPlayType('video/mp4; codecs="hev1.1.6.L93.B0"')
    );
    const supportsAV1 = !isIOS && Boolean(v.canPlayType('video/mp4; codecs="av01.0.04M.08"'));
    return {
      container_mp4: true,
      supports_hevc: supportsHEVC,
      supports_av1: supportsAV1,
      supports_hls: supportsHLS,
      is_apple_safari: isSafari,
      preferred_audio_lang: getLang() || (navigator.language || 'en').slice(0, 2),
    };
  }

  function buildKeepalivePayload(forcePaused = null) {
    const rawCur = Number(videoEl?.currentTime || 0);
    const offset = Number(timeOffset) || 0;
    const pos = Math.max(0, offset + (Number.isFinite(rawCur) && rawCur > 0 ? rawCur : 0));
    const rawDur = Number(videoEl?.duration || 0);
    const finiteDur = Number.isFinite(rawDur) && rawDur > 0 ? rawDur : 0;
    const knownDur = Number(activeDuration) || 0;
    const dur = (activeHLSId || streamSrc.includes('/fmp4'))
      ? (knownDur || finiteDur)
      : (finiteDur || knownDur);
    return {
      hls_session_id: activeHLSId || '',
      position_s: pos,
      duration_s: dur,
      paused: forcePaused !== null ? Boolean(forcePaused) : Boolean(videoEl?.paused),
    };
  }

  function postKeepalive(sid, payload, keepalive = false) {
    if (!sid) return Promise.resolve();
    return fetch(`/api/v1/ondemand/sessions/${encodeURIComponent(sid)}/keepalive`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      keepalive,
      body: JSON.stringify(payload),
    })
      .then(async (res) => {
        if (res.status === 403 && !keepalive) {
          const d = await res.json().catch(() => ({}));
          if (d?.code === 'stream_terminated') {
            void triggerTerminatedByOwner(d.message || d.detail);
          }
        }
      })
      .catch(() => {});
  }

  function stopKeepalive() {
    if (keepaliveTimer) {
      clearInterval(keepaliveTimer);
      keepaliveTimer = null;
    }
  }

  function startKeepalive() {
    stopKeepalive();
    keepaliveTimer = setInterval(() => {
      const sid = activeSession?.id;
      if (!sid) return;
      void postKeepalive(sid, buildKeepalivePayload(), false);
    }, 15000);
  }

  function cancelInFlight() {
    if (activeAbort) {
      try { activeAbort.abort(); } catch {}
      activeAbort = null;
    }
    if (seekDebounceTimer) {
      clearTimeout(seekDebounceTimer);
      seekDebounceTimer = null;
    }
    ++seekSeq;
    seekingBusy = false;
    if (seekAbort) {
      try { seekAbort.abort(); } catch {}
      seekAbort = null;
    }
  }

  async function loadOwnerSources() {
    if (!isOwner) return;
    const targetAtStart = activeTargetKey;
    try {
      const q = new URLSearchParams({ media_type: mediaType, title_id: String(titleId) });
      if (episodeId > 0) q.set('episode_id', String(episodeId));
      const res = await fetch(`/api/v1/ondemand/sources?${q}`);
      if (targetAtStart !== activeTargetKey) return;
      if (res.ok) {
        const d = await res.json();
        if (targetAtStart !== activeTargetKey) return;
        sources = d.sources || [];
      }
    } catch {}
  }

  async function initModal() {
    const targetAtStart = activeTargetKey;
    loading = true;
    err = '';
    try {
      const stRes = await fetch('/api/v1/ondemand/status');
      if (destroyed || targetAtStart !== activeTargetKey) return;
      if (stRes.ok) {
        statusInfo = await stRes.json();
        if (destroyed || targetAtStart !== activeTargetKey) return;
        if (isOwner && statusInfo?.vpn) vpnStatus = statusInfo.vpn;
      }
      if (statusInfo && !statusInfo.can_stream_ondemand) {
        loading = false;
        return;
      }
      const shouldAutoPlay = !isOwner || statusInfo?.auto_play_best !== false;
      loading = false;
      if (shouldAutoPlay) {
        await startAutoPlay(false);
      } else {
        showSourcesDrawer = true;
        await loadOwnerSources();
        if (destroyed || targetAtStart !== activeTargetKey) return;
        if (sources.length === 0) {
          await discoverSources(true);
        }
      }
    } catch {
      if (!destroyed && targetAtStart === activeTargetKey) {
        loading = false;
        err = t('Could not connect to streaming service.');
      }
    }
  }

  function cleanupAbortedSession(d) {
    if (!d) return;
    if (d.hls_session?.id) {
      fetch(`/api/v1/player/hls/${encodeURIComponent(d.hls_session.id)}`, { method: 'DELETE', keepalive: true }).catch(() => {});
    }
    if (d.session?.id) {
      fetch(`/api/v1/ondemand/sessions/${encodeURIComponent(d.session.id)}`, { method: 'DELETE', keepalive: true }).catch(() => {});
    }
  }

  let dialogEl = $state(null);

  $effect(() => {
    if (inline || !dialogEl) return;
    const prevFocused = document.activeElement;
    dialogEl.focus();
    const onWinKey = (e) => {
      if (e.key === 'Escape' && !e.defaultPrevented) {
        e.preventDefault();
        handleClose();
      }
    };
    window.addEventListener('keydown', onWinKey);
    return () => {
      window.removeEventListener('keydown', onWinKey);
      if (prevFocused && typeof prevFocused.focus === 'function' && prevFocused.isConnected) {
        prevFocused.focus();
      }
    };
  });

  async function startAutoPlay(acknowledgeNoVPN = false, excludeList = triedSourceIds, resumeSec = 0) {
    if (destroyed || autoPlaying || playingBusy) return;
    const targetAtStart = activeTargetKey;
    cancelInFlight();
    activeAbort = new AbortController();
    const sig = activeAbort.signal;

    autoPlaying = true;
    autoStageMsg = excludeList.length > 0
      ? t('Switching to another verified stream…')
      : t('Picking the best stream & checking playback health…');
    err = '';
    recoveryMsg = '';
    vpnWarning = null;

    try {
      const res = await fetch('/api/v1/ondemand/auto-play', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        signal: sig,
        body: JSON.stringify({
          media_type: mediaType,
          title_id: titleId,
          episode_id: episodeId,
          start_s: resumeSec > 5 ? Math.floor(resumeSec) : 0,
          acknowledge_no_vpn: acknowledgeNoVPN,
          dont_show_again: acknowledgeNoVPN && dontShowAgain,
          exclude_source_ids: excludeList,
          client: detectClientCaps(),
        }),
      });
      const d = await res.json().catch(() => ({}));
      if (destroyed || sig.aborted || targetAtStart !== activeTargetKey) {
        cleanupAbortedSession(d);
        return;
      }

      if (isOwner && Array.isArray(d.sources)) {
        sources = d.sources;
      }
      if (isOwner && d.vpn) {
        vpnStatus = d.vpn;
      }
      if (!res.ok) {
        if (res.status === 403 && d?.code === 'stream_terminated') {
          await triggerTerminatedByOwner(d.message || d.detail);
          return;
        }
        err = d.detail || t("This title isn't available for instant streaming right now.");
        if (isOwner) {
          showSourcesDrawer = true;
          if (sources.length === 0) {
            autoPlaying = false;
            autoStageMsg = '';
            void loadOwnerSources();
          }
        }
        return;
      }
      if (d.vpn_warning_required && isOwner) {
        dontShowAgain = false;
        vpnWarning = {
          source_id: d.source_id || 0,
          message: d.message || t('No active VPN detected. Streaming via BitTorrent exposes your IP address to peers in the swarm.'),
        };
        return;
      }
      applyPlayResponse(d);
    } catch (e) {
      if (e?.name !== 'AbortError') {
        err = t("This title isn't available for instant streaming right now.");
        if (isOwner) showSourcesDrawer = true;
      }
    } finally {
      autoPlaying = false;
      autoStageMsg = '';
    }
  }

  async function discoverSources(silentIfEmpty = false) {
    if (!isOwner || discovering) return;
    const targetAtStart = activeTargetKey;
    discovering = true;
    discoverNote = '';
    err = '';
    try {
      const res = await fetch('/api/v1/ondemand/discover', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          media_type: mediaType,
          title_id: titleId,
          episode_id: episodeId,
        }),
      });
      const d = await res.json().catch(() => ({}));
      if (targetAtStart !== activeTargetKey) return;
      if (!res.ok) {
        if (!silentIfEmpty) err = d.detail || t('Could not search indexers for stream sources.');
        return;
      }
      sources = d.sources || [];
      if (d.discovered_count > 0) {
        discoverNote = tf('Matching releases found for "{query}": {count}', { query: d.query, count: d.discovered_count });
        onNotice?.(discoverNote);
      } else if (d.message) {
        discoverNote = d.message;
      }
    } catch {
      if (targetAtStart === activeTargetKey && !silentIfEmpty) err = t('Network error searching configured indexers.');
    } finally {
      discovering = false;
    }
  }

  async function addSource(e) {
    e.preventDefault();
    if (!isOwner || savingSrc || !newURI.trim()) return;
    savingSrc = true;
    err = '';
    try {
      const res = await fetch('/api/v1/ondemand/sources', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          media_type: mediaType,
          title_id: titleId,
          episode_id: episodeId,
          protocol: newProto,
          release_title: newTitle.trim() || titleName,
          source_uri: newURI.trim(),
          probe_now: true,
        }),
      });
      const d = await res.json().catch(() => ({}));
      if (!res.ok) {
        err = d.detail || t('Could not attach stream source.');
        return;
      }
      newTitle = '';
      newURI = '';
      showAdd = false;
      onNotice?.(t('Stream source added & tested.'));
      await loadOwnerSources();
    } catch {
      err = t('Network error adding stream source.');
    } finally {
      savingSrc = false;
    }
  }

  async function probeSource(id) {
    if (!isOwner || probingId) return;
    probingId = id;
    err = '';
    try {
      const res = await fetch(`/api/v1/ondemand/sources/${id}/probe`, { method: 'POST' });
      const d = await res.json().catch(() => ({}));
      if (!res.ok) {
        err = d.detail || t('Health Radar probe failed.');
        return;
      }
      onNotice?.(d.health?.summary || t('Stream health checked.'));
      await loadOwnerSources();
    } catch {
      err = t('Network error probing stream source.');
    } finally {
      probingId = 0;
    }
  }

  async function removeSource(id) {
    if (!isOwner) return;
    if (!confirm(t('Remove this stream source?'))) return;
    err = '';
    try {
      const res = await fetch(`/api/v1/ondemand/sources/${id}`, { method: 'DELETE' });
      if (res.ok) {
        await loadOwnerSources();
      } else {
        const d = await res.json().catch(() => ({}));
        err = d.detail || t('Could not remove stream source.');
      }
    } catch {
      err = t('Network error removing stream source.');
    }
  }

  function applyPlayResponse(d) {
    if (isOwner && d.vpn) vpnStatus = d.vpn;
    activeSession = d.session || null;
    activeSourceId = Number(d.source_id || 0);
    activeQualityLabel = d.quality_label || '';
    hasBackupSources = Boolean(d.has_backup_sources);
    activeHLSId = d.hls_session?.id || '';
    activeDuration = Number(d.media?.duration_s) || 0;
    timeOffset = Number(d.hls_session?.start_s) || 0;
    activeReason = isOwner ? (d.decision?.reason || '') : '';
    recoveryAttempts = 0;
    lastRecoveryPos = -1;
    recoveryMsg = '';

    if (isOwner) {
      const protoTag = (d.session?.protocol || '').toUpperCase();
      activeBadge = [activeQualityLabel || t('Stream'), protoTag ? `${protoTag}${d.session?.is_rar ? ' RAR' : ''}` : '']
        .filter(Boolean)
        .join(' · ');
    } else {
      activeBadge = activeQualityLabel ? `${activeQualityLabel} · ${t('Stream')}` : t('Instant Stream');
    }

    const langQS = `lang=${encodeURIComponent(getLang() || (navigator?.language || 'en').slice(0, 2))}`;
    if (d.decision?.delivery === 'file' && d.direct_url) {
      streamSrc = d.direct_url;
    } else if (browserSupportsHLS() && d.playlist_url) {
      streamSrc = d.playlist_url;
    } else if (d.fmp4_url) {
      streamSrc = `${d.fmp4_url}${d.fmp4_url.includes('?') ? '&' : '?'}${langQS}`;
    } else if (d.direct_url) {
      streamSrc = d.direct_url;
    }
    if (activeSession?.id) {
      startKeepalive();
    }
    if (autoFullscreen) {
      requestAnimationFrame(() => cinemaRef?.enterFullscreen?.());
    }
  }

  async function startPlay(sourceId, acknowledgeNoVPN = false) {
    if (playingBusy || autoPlaying) return;
    cancelInFlight();
    const targetAtStart = activeTargetKey;
    stopCurrentStream(false);
    activeAbort = new AbortController();
    const sig = activeAbort.signal;
    playingBusy = true;
    err = '';
    vpnWarning = null;
    try {
      const res = await fetch('/api/v1/ondemand/play', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        signal: sig,
        body: JSON.stringify({
          source_id: sourceId || 0,
          media_type: mediaType,
          title_id: titleId,
          episode_id: episodeId,
          acknowledge_no_vpn: acknowledgeNoVPN,
          dont_show_again: acknowledgeNoVPN && dontShowAgain,
          client: detectClientCaps(),
        }),
      });
      const d = await res.json().catch(() => ({}));
      if (destroyed || sig.aborted || targetAtStart !== activeTargetKey) {
        cleanupAbortedSession(d);
        return;
      }
      if (!res.ok) {
        if (isOwner && d.vpn) vpnStatus = d.vpn;
        err = d.detail || t('Could not start on-demand stream.');
        return;
      }
      if (d.vpn_warning_required && isOwner) {
        if (d.vpn) vpnStatus = d.vpn;
        dontShowAgain = false;
        vpnWarning = {
          source_id: d.source_id || sourceId,
          message: d.message || t('No active VPN detected. Streaming via BitTorrent exposes your IP address to peers in the swarm.'),
        };
        return;
      }
      applyPlayResponse(d);
    } catch (e) {
      if (e?.name !== 'AbortError') {
        err = t('Network error starting on-demand stream.');
      }
    } finally {
      playingBusy = false;
    }
  }

  async function tryAnotherStream() {
    if (failoverBusy || autoPlaying) return;
    failoverBusy = true;
    try {
      const prevId = activeSourceId;
      const resumeSec = Math.max(0, Math.floor((Number(timeOffset) || 0) + (Number(videoEl?.currentTime) || 0)));
      const nextExcluded = prevId > 0 && !triedSourceIds.includes(prevId)
        ? [...triedSourceIds, prevId]
        : [...triedSourceIds];
      triedSourceIds = nextExcluded;
      await stopCurrentStream(false);
      await startAutoPlay(false, nextExcluded, resumeSec);
    } finally {
      failoverBusy = false;
    }
  }

  async function executeLiveSeek(targetSec) {
    if (!activeSession) return;
    const clamped = Math.max(0, activeDuration > 2 ? Math.min(activeDuration - 2, targetSec) : targetSec);
    if (browserSupportsHLS() && (activeHLSId || streamSrc.includes('.m3u8'))) {
      const seq = ++seekSeq;
      if (seekAbort) {
        try { seekAbort.abort(); } catch {}
      }
      const ctrl = new AbortController();
      seekAbort = ctrl;
      const oldHLS = activeHLSId;
      seekingBusy = true;
      err = '';
      try {
        const res = await fetch(`/api/v1/ondemand/sessions/${encodeURIComponent(activeSession.id)}/seek`, {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          signal: ctrl.signal,
          body: JSON.stringify({
            start_s: clamped,
            old_hls_session_id: oldHLS || '',
            client: detectClientCaps(),
          }),
        });
        const d = await res.json().catch(() => ({}));
        if (destroyed || ctrl.signal.aborted || seq !== seekSeq) {
          if (d?.hls_session?.id) {
            fetch(`/api/v1/player/hls/${encodeURIComponent(d.hls_session.id)}`, { method: 'DELETE', keepalive: true }).catch(() => {});
          }
          return;
        }
        if (!res.ok) {
          if (res.status === 403 && d?.code === 'stream_terminated') {
            await triggerTerminatedByOwner(d.message || d.detail);
            return;
          }
          err = d.detail || t('Could not seek to that point in the stream.');
          return;
        }
        activeHLSId = d.hls_session?.id || activeHLSId;
        timeOffset = Number(d.hls_session?.start_s ?? clamped);
        if (d.playlist_url) streamSrc = d.playlist_url;
        recoveryMsg = '';
      } catch (e) {
        if (!destroyed && e?.name !== 'AbortError' && seq === seekSeq) {
          err = t('Network error while seeking stream.');
        }
      } finally {
        if (seq === seekSeq) seekingBusy = false;
      }
    } else if (streamSrc.includes('/fmp4')) {
      const langQS = encodeURIComponent(getLang() || (navigator?.language || 'en').slice(0, 2));
      timeOffset = clamped;
      streamSrc = `/api/v1/ondemand/sessions/${activeSession.id}/fmp4?start=${encodeURIComponent(clamped.toFixed(2))}&lang=${langQS}`;
    } else if (videoEl) {
      timeOffset = 0;
      try { videoEl.currentTime = clamped; } catch {}
      recoveryMsg = '';
    }
  }

  function handleLiveSeek(targetSec, { immediate = false } = {}) {
    if (!activeSession) return;
    if (seekDebounceTimer) {
      clearTimeout(seekDebounceTimer);
      seekDebounceTimer = null;
    }
    if (immediate) {
      executeLiveSeek(targetSec);
      return;
    }
    seekDebounceTimer = setTimeout(() => {
      seekDebounceTimer = null;
      executeLiveSeek(targetSec);
    }, 300);
  }

  function handlePlaybackInterruption(reason) {
    if (!activeSession || seekingBusy || autoPlaying || playingBusy) return;
    const curAbs = Math.max(0, (Number(timeOffset) || 0) + (Number(videoEl?.currentTime) || 0));
    if (lastRecoveryPos >= 0 && Math.abs(curAbs - lastRecoveryPos) > 10) {
      recoveryAttempts = 0;
    }
    if (recoveryAttempts < 2) {
      recoveryAttempts++;
      lastRecoveryPos = curAbs;
      recoveryMsg = t('Reconnecting stream…');
      handleLiveSeek(curAbs, { immediate: true });
      return;
    }
    recoveryMsg = '';
    if (reason === 'error') {
      maybeAutoFlagDecodeError(reason);
    }
    err = reason === 'stall'
      ? t('This stream stalled while buffering. Try switching to another source.')
      : t('Playback was interrupted. Try switching to another source.');
  }

  function handlePlayerTimeUpdate() {
    if (recoveryMsg && videoEl && !videoEl.paused && videoEl.readyState >= 3) {
      recoveryMsg = '';
    }
  }

  function handlePlayerEnded() {
    if (!activeSession || activeDuration <= 60) return;
    const curAbs = (Number(timeOffset) || 0) + (Number(videoEl?.currentTime) || 0);
    // An early 'ended' more than 30s before known duration means ffmpeg exited unexpectedly.
    if (curAbs < activeDuration - 30) {
      handlePlaybackInterruption('early_end');
    }
  }

  async function keepInLibrary() {
    if (!isOwner || !activeSession || keepingBusy) return;
    keepingBusy = true;
    err = '';
    try {
      const res = await fetch(`/api/v1/ondemand/sessions/${activeSession.id}/keep`, { method: 'POST' });
      const d = await res.json().catch(() => ({}));
      if (!res.ok) {
        err = d.detail || t('Could not promote stream to Library download.');
        return;
      }
      activeSession = { ...activeSession, promoted: true };
      onNotice?.(d.message || t('Promoted to permanent Library download.'));
    } catch {
      err = t('Network error promoting stream to Library download.');
    } finally {
      keepingBusy = false;
    }
  }

  async function stopCurrentStream(keepalive = false) {
    stopKeepalive();
    if (seekDebounceTimer) {
      clearTimeout(seekDebounceTimer);
      seekDebounceTimer = null;
    }
    ++seekSeq;
    seekingBusy = false;
    if (seekAbort) {
      try { seekAbort.abort(); } catch {}
      seekAbort = null;
    }
    const sid = activeSession?.id;
    const hlsId = activeHLSId;
    const finalPayload = sid ? buildKeepalivePayload(true) : null;
    activeSession = null;
    activeHLSId = '';
    streamSrc = '';
    recoveryMsg = '';
    if (sid && finalPayload && finalPayload.position_s > 0) {
      if (keepalive) {
        void postKeepalive(sid, finalPayload, true);
      } else {
        await postKeepalive(sid, finalPayload, false);
      }
    }
    const calls = [];
    if (hlsId) {
      calls.push(fetch(`/api/v1/player/hls/${encodeURIComponent(hlsId)}`, { method: 'DELETE', keepalive }).catch(() => {}));
    }
    if (sid) {
      calls.push(fetch(`/api/v1/ondemand/sessions/${encodeURIComponent(sid)}`, { method: 'DELETE', keepalive }).catch(() => {}));
    }
    if (!keepalive && calls.length > 0) {
      await Promise.all(calls);
    }
  }

  function toggleOwnerSources() {
    showSourcesDrawer = !showSourcesDrawer;
    if (showSourcesDrawer && sources.length === 0) {
      loadOwnerSources();
    }
  }

  async function handleClose() {
    await cinemaRef?.exitFullscreen?.();
    cancelInFlight();
    await stopCurrentStream(false);
    onClose?.();
  }

  $effect(() => {
    const key = `${mediaType}:${titleId}:${episodeId}`;
    if (!titleId || key === activeTargetKey) return;
    const switching = activeTargetKey !== '';
    activeTargetKey = key;
    if (switching) {
      cancelInFlight();
      triedSourceIds = [];
      sources = [];
      showSourcesDrawer = false;
      vpnWarning = null;
      stopCurrentStream(false).then(() => {
        if (activeTargetKey === key) initModal();
      });
    } else {
      initModal();
    }
  });

  onMount(() => {
    const onUnload = () => stopCurrentStream(true);
    window.addEventListener('pagehide', onUnload);
    unsubTerminate = subscribeEvents(['message', 'player.stream_terminated'], (msg) => {
      if (destroyed || (!activeSession && !activeHLSId)) return;
      let payload = null;
      try { payload = JSON.parse(msg.data); } catch { return; }
      const evType = String(payload?.type || msg.type || '');
      if (evType !== 'player.stream_terminated') return;
      const data = payload?.data && typeof payload.data === 'object' ? payload.data : payload;
      const sid = String(data?.stream_id || data?.session_id || '');
      const matchesSession =
        (activeSession?.id && sid.includes(String(activeSession.id))) ||
        (activeHLSId && sid.includes(String(activeHLSId)));
      const myUid = Number(session.user?.id || 0);
      const evUid = Number(data?.user_id || 0);
      if (matchesSession || (myUid > 0 && evUid === myUid && !sid)) {
        void triggerTerminatedByOwner(data?.message || data?.reason || '');
      }
    });
    return () => {
      window.removeEventListener('pagehide', onUnload);
      unsubTerminate?.();
      unsubTerminate = null;
    };
  });
  onDestroy(() => {
    destroyed = true;
    unsubTerminate?.();
    unsubTerminate = null;
    cancelInFlight();
    stopCurrentStream(true);
  });
</script>

{#snippet playerBody()}
    {#if !inline}
      <div class="odm-head">
        <div class="odm-head-l">
          <span class="odm-ic"><Zap size={16} /></span>
          <div>
            <p class="v-kicker">{isOwner ? t('INSTANT WATCH ON DEMAND · LIBRARY TITLE') : t('NOW STREAMING')}</p>
            <h3 id="odm-title">{titleName}</h3>
          </div>
        </div>

        <div class="odm-head-r">
          {#if !isOwner && activeQualityLabel}
            <span class="v-pill cyan">{activeQualityLabel}</span>
          {/if}
          {#if isOwner}
            <button
              type="button"
              class="v-btn-ghost xs-b"
              class:active-pill={showSourcesDrawer}
              onclick={toggleOwnerSources}
            >
              <SlidersHorizontal size={12} /> {t('Sources')}{#if sources.length > 0} ({sources.length}){/if}
            </button>
            {#if showVpnBadge}
              <span class="vpn-hud" class:safe={vpnStatus.connected} class:exposed={!vpnStatus.connected} title={vpnStatus.reason || ''}>
                {#if vpnStatus.connected}
                  <Shield size={13} /> {t('VPN Protected')}{vpnStatus.country ? ` · ${vpnStatus.country}` : ''}
                {:else}
                  <ShieldAlert size={13} /> {vpnStatus.kill_switch_enabled ? t('VPN Down · Kill-Switch ON') : t('No VPN Active')}
                {/if}
              </span>
            {/if}
          {/if}
          <button type="button" class="odm-close" aria-label={t('Close')} onclick={handleClose}><X size={16} /></button>
        </div>
      </div>
    {/if}

    {#if statusInfo && !statusInfo.can_stream_ondemand}
      <div class="odm-empty-box">
        {t('On-demand streaming is not enabled for your account. Ask the server owner to turn on "Allow On-Demand Streaming" in Users.')}
      </div>
    {:else}
      <!-- Owner Torrent No-VPN Warning Dialog -->
      {#if isOwner && vpnWarning}
        <div class="vpn-warn-box" role="alertdialog" aria-labelledby="vpn-warn-title">
          <div class="vpn-warn-head">
            <ShieldAlert size={20} />
            <div>
              <h4 id="vpn-warn-title">{t('No Active VPN Detected')}</h4>
              <p>{vpnWarning.message}</p>
            </div>
          </div>
          <label class="vpn-warn-chk">
            <input id="odm-vpn-dont-show" name="odm_vpn_dont_show" type="checkbox" bind:checked={dontShowAgain} />
            <span>{t("Don't show this warning again (you can re-enable it anytime in Watch → Settings)")}</span>
          </label>
          <div class="vpn-warn-acts">
            <button type="button" class="v-btn-ghost sm-b" onclick={() => { vpnWarning = null; if (inline && !streamSrc) handleClose(); }}>{t('Cancel')}</button>
            <button
              type="button"
              class="v-btn sm-b"
              disabled={playingBusy || autoPlaying}
              onclick={() => vpnWarning.source_id ? startPlay(vpnWarning.source_id, true) : startAutoPlay(true)}
            >
              {playingBusy || autoPlaying ? t('Starting…') : t('Acknowledge & Stream Anyway')}
            </button>
          </div>
        </div>
      {/if}

      <!-- Calm Netflix-Style Cinema Loading Stage (zero raw release picker flash!) -->
      {#if (loading || autoPlaying || playingBusy) && !streamSrc}
        <div class="odm-loading-stage" class:inline-cinema={inline} role="status">
          {#if inline}
            <div class="odm-inline-load-head">
              <span class="odm-inline-load-title">{titleName}</span>
              <button type="button" class="odm-close" aria-label={t('Close')} onclick={handleClose}><X size={16} /></button>
            </div>
          {/if}
          <LoaderCircle size={32} class="odm-spin" />
          <strong>{t('Starting stream…')}</strong>
          <span>{autoStageMsg || t('Preparing instant playback…')}</span>
        </div>
      {/if}

      {#if err && !autoPlaying}
        <div class="odm-err" role="alert">
          <AlertTriangle size={15} />
          <span class="odm-err-txt">{err}</span>
          <button type="button" class="v-btn-ghost xs-b" onclick={async () => { await stopCurrentStream(); triedSourceIds = []; startAutoPlay(false, []); }}>
            <RefreshCw size={12} /> {t('Try Again')}
          </button>
          {#if inline && !streamSrc}
            <button type="button" class="v-btn-ghost xs-b" onclick={handleClose}><X size={12} /> {t('Close')}</button>
          {/if}
        </div>
      {/if}

      <!-- Active Player Stage (identical CinemaPlayer for both local and on-demand playback!) -->
      {#if streamSrc && activeSession}
        {@const streamMetaSummary = isOwner
          ? `${activeSession.cache_used_mb} / ${activeSession.cache_cap_mb} MB${activeSession.protocol === 'torrent' ? ` · ${activeSession.peers || 0} ${t('peers')}` : ''}${showVpnBadge ? (vpnStatus.connected ? ` · ${t('VPN Protected')}` : ` · ${t('No VPN Active')}`) : ''}`
          : ''}
        <div class="odm-stage" class:inline-stage={inline}>
          <CinemaPlayer
            bind:this={cinemaRef}
            bind:videoEl
            src={apiUrl(streamSrc)}
            title={titleName}
            playbackBadge={activeBadge}
            playbackReason={recoveryMsg || activeReason}
            errorMsg={!autoPlaying ? err : ''}
            transcodingBusy={seekingBusy}
            knownDuration={activeDuration}
            {timeOffset}
            {nextEpisodeTitle}
            {onNextEpisode}
            bind:audioBoost
            {onChangeAudioBoost}
            bind:playbackRate
            {onChangeSpeed}
            bind:subtitlePreset
            {onChangeSubtitlePreset}
            {onUserInteract}
            canReportIssue={true}
            onToggleIssueForm={() => { showIssueForm = !showIssueForm; issueFeedback = ''; }}
            streamMeta={streamMetaSummary}
            canSwitchSource={hasBackupSources || (isOwner && sources.length > 1)}
            switchingSource={failoverBusy || autoPlaying}
            switchSourceLabel={isOwner ? t('Switch Source') : t('Try Another Stream')}
            onSwitchSource={tryAnotherStream}
            canKeepInLibrary={isOwner}
            {keepingBusy}
            keptInLibrary={Boolean(activeSession.promoted)}
            onKeepInLibrary={keepInLibrary}
            canToggleSources={isOwner}
            sourceCount={sources.length}
            onToggleSources={toggleOwnerSources}
            onLiveSeek={(sec) => handleLiveSeek(sec)}
            onTimeUpdate={handlePlayerTimeUpdate}
            onPause={() => { if (activeSession?.id) void postKeepalive(activeSession.id, buildKeepalivePayload(true), false); }}
            onEnded={handlePlayerEnded}
            onStall={() => handlePlaybackInterruption('stall')}
            onError={() => handlePlaybackInterruption('error')}
            onClose={handleClose}
          />

          <div class="odm-stage-bar" class:below={inline}>
            <div class="odm-stage-meta">
              <span class="v-pill cyan">{activeBadge}</span>
              {#if isOwner}
                <span class="odm-chip"><HardDrive size={12} /> {activeSession.cache_used_mb} / {activeSession.cache_cap_mb} MB</span>
                {#if activeSession.protocol === 'torrent'}
                  <span class="odm-chip">{activeSession.peers || 0} {t('peers')} · {activeSession.web_seeds || 0} {t('web-seeds')}</span>
                {/if}
                {#if inline && showVpnBadge}
                  <span class="vpn-hud" class:safe={vpnStatus.connected} class:exposed={!vpnStatus.connected} title={vpnStatus.reason || ''}>
                    {#if vpnStatus.connected}
                      <Shield size={13} /> {t('VPN Protected')}{vpnStatus.country ? ` · ${vpnStatus.country}` : ''}
                    {:else}
                      <ShieldAlert size={13} /> {vpnStatus.kill_switch_enabled ? t('VPN Down · Kill-Switch ON') : t('No VPN Active')}
                    {/if}
                  </span>
                {/if}
              {/if}
            </div>
            <div class="odm-stage-acts">
              <button
                type="button"
                class="v-btn-ghost xs-b"
                class:active={showIssueForm}
                aria-expanded={showIssueForm}
                onclick={() => { showIssueForm = !showIssueForm; issueFeedback = ''; }}
              >
                <Flag size={12} /> {t('Report Issue')}
              </button>
              {#if hasBackupSources || (isOwner && sources.length > 1)}
                <button type="button" class="v-btn-ghost xs-b" disabled={failoverBusy || autoPlaying} onclick={tryAnotherStream}>
                  <RefreshCw size={12} /> {autoPlaying ? t('Switching…') : (isOwner ? t('Switch Source') : t('Try Another Stream'))}
                </button>
              {/if}
              {#if isOwner}
                <button type="button" class="v-btn xs-b" disabled={keepingBusy || activeSession.promoted} onclick={keepInLibrary}>
                  {#if activeSession.promoted}
                    <CheckCircle2 size={12} /> {t('Saving to Library')}
                  {:else}
                    <Download size={12} /> {keepingBusy ? t('Promoting…') : t('Download & Keep')}
                  {/if}
                </button>
                {#if inline}
                  <button
                    type="button"
                    class="v-btn-ghost xs-b"
                    class:active-pill={showSourcesDrawer}
                    onclick={toggleOwnerSources}
                  >
                    <SlidersHorizontal size={12} /> {t('Sources')}{#if sources.length > 0} ({sources.length}){/if}
                  </button>
                {/if}
              {/if}
            </div>
          </div>

          {#if issueFeedback}
            <div class="odm-info-note" role="status">{issueFeedback}</div>
          {/if}

          {#if showIssueForm}
            <form class="odm-issue-box" onsubmit={submitStreamIssue}>
              <div class="odm-issue-chips">
                <span class="odm-issue-lbl">{t('1-Click Report')}:</span>
                {#each QUICK_DEFECT_CHIPS as qc (qc.label)}
                  <button
                    type="button"
                    class="v-btn-ghost xs-b"
                    disabled={issueSending}
                    onclick={() => submitStreamIssue(null, qc)}
                  >
                    {t(qc.label)}
                  </button>
                {/each}
              </div>
              <div class="odm-issue-row">
                <select id="odm-issue-cat-live" name="odm_issue_cat" class="v-input" aria-label={t('Issue category')} bind:value={issueCategory}>
                  <option value="playback">{t('Playback failure / buffering')}</option>
                  <option value="bad_subtitles">{t('Incorrect or out-of-sync subtitles')}</option>
                  <option value="missing_audio">{t('Missing or wrong audio track')}</option>
                  <option value="wrong_media">{t('Wrong movie or episode')}</option>
                  <option value="corrupt_file">{t('Corrupt or glitched video')}</option>
                  <option value="other">{t('Other issue')}</option>
                </select>
                <input
                  id="odm-issue-desc-live"
                  name="odm_issue_desc"
                  class="v-input odm-issue-in"
                  type="text"
                  maxlength="400"
                  placeholder={t('Optional details (timestamp & stream diagnostics included automatically)…')}
                  bind:value={issueDesc}
                />
                <button type="submit" class="v-btn xs-b" disabled={issueSending}>
                  {issueSending ? t('Sending…') : t('Submit Issue')}
                </button>
                <button type="button" class="v-btn-ghost xs-b" onclick={() => { showIssueForm = false; }}>
                  {t('Cancel')}
                </button>
              </div>
            </form>
          {/if}
        </div>
      {/if}

      {#if terminatedModalMsg}
        <div class="vpn-warn-box" role="alertdialog" aria-labelledby="odm-term-title-live">
          <div class="vpn-warn-head">
            <AlertTriangle size={20} />
            <div>
              <h4 id="odm-term-title-live">{t('Stream Ended by Server Owner')}</h4>
              <p>{terminatedModalMsg}</p>
            </div>
          </div>
          <div class="vpn-warn-acts">
            <button type="button" class="v-btn sm-b" onclick={() => { terminatedModalMsg = ''; handleClose(); }}>
              {t('OK')}
            </button>
          </div>
        </div>
      {/if}

      <!-- Owner-Only Collapsible Release Picker & Health Radar (completely hidden from guests/members) -->
      {#if isOwner && showSourcesDrawer}
        <div class="odm-body" class:odm-mob-sheet={inline && Boolean(streamSrc)}>
          <div class="odm-sec-head">
            <div>
              <strong>{t('Matched Releases & Health Radar')}</strong>
              <span class="odm-sub">{t('Auto-Play picks the highest-ranked healthy release automatically. Use this panel to inspect, test, or manually override.')}</span>
            </div>
            <div class="odm-sec-acts">
              <button type="button" class="v-btn-ghost sm-b" disabled={discovering} onclick={() => discoverSources(false)}>
                <Search size={13} /> {discovering ? t('Searching Indexers…') : t('Find Releases')}
              </button>
              <button type="button" class="v-btn-ghost sm-b" onclick={() => (showAdd = !showAdd)}>
                {#if showAdd}<X size={13} /> {t('Close')}{:else}<Plus size={13} /> {t('Attach Source')}{/if}
              </button>
              <button type="button" class="v-btn-ghost sm-b odm-sheet-close" onclick={() => (showSourcesDrawer = false)}>
                <X size={13} /> {t('Done')}
              </button>
            </div>
          </div>

          {#if discoverNote}
            <div class="odm-info-note" role="status">{discoverNote}</div>
          {/if}

          {#if showAdd}
            <form class="odm-add-form" onsubmit={addSource}>
              <div class="odm-add-grid">
                <label class="v-field">
                  <span class="v-field-label">{t('Protocol')}</span>
                  <select id="odm-src-proto" name="odm_src_proto" class="v-input" bind:value={newProto}>
                    <option value="usenet">{t('Usenet NZB (Direct Video / Store RAR)')}</option>
                    <option value="torrent">{t('Torrent / Magnet / Web-Seed')}</option>
                  </select>
                </label>
                <label class="v-field">
                  <span class="v-field-label">{t('Release Label')}</span>
                  <input id="odm-src-title" name="odm_src_title" class="v-input" type="text" placeholder={titleName || 'Title.1080p.WEB-DL'} bind:value={newTitle} />
                </label>
              </div>
              <label class="v-field">
                <span class="v-field-label">{newProto === 'torrent' ? t('.torrent URL or Magnet Link') : t('NZB URL')}</span>
                <input id="odm-src-uri" name="odm_src_uri" class="v-input" type="text" placeholder={newProto === 'torrent' ? 'https://archive.org/download/.../movie.torrent or magnet:?xt=...' : 'https://indexer.example/getnzb/...'} bind:value={newURI} required />
              </label>
              <div class="odm-add-acts">
                <button type="button" class="v-btn-ghost xs-b" onclick={() => (showAdd = false)}>{t('Cancel')}</button>
                <button type="submit" class="v-btn xs-b" disabled={savingSrc}>
                  <Activity size={13} /> {savingSrc ? t('Probing & Saving…') : t('Save & Test Health')}
                </button>
              </div>
            </form>
          {/if}

          {#if discovering}
            <p class="odm-empty">{t('Searching your configured indexers for strictly matched streamable releases…')}</p>
          {:else if sources.length === 0}
            <div class="odm-empty-box">
              {t('No matching releases found yet. Click "Find Releases" to search your configured indexers, or "Attach Source" to paste a .torrent, magnet, or NZB URL.')}
            </div>
          {:else}
            <div class="odm-src-list">
              {#each sources as s (s.id)}
                <div class="odm-src-row" class:active-src={activeSourceId === s.id}>
                  <div class="odm-src-info">
                    <div class="odm-src-top">
                      <span class="v-pill" class:cyan={s.protocol === 'usenet'} class:indigo={s.protocol === 'torrent'}>{s.protocol.toUpperCase()}</span>
                      {#if s.quality_label}<span class="v-pill slate">{s.quality_label}</span>{/if}
                      <span
                        class="v-pill"
                        class:emerald={s.health_status === 'healthy'}
                        class:amber={s.health_status === 'degraded' || s.health_status === 'unknown'}
                        class:red={s.health_status === 'dead'}
                      >
                        {s.health_status}
                      </span>
                      <strong>{s.release_title || s.file_name || `Source #${s.id}`}</strong>
                    </div>
                    {#if s.health_summary}
                      <span class="odm-sub">{s.health_summary}</span>
                    {/if}
                  </div>
                  <div class="odm-src-acts">
                    <button type="button" class="v-btn-ghost xs-b" disabled={probingId === s.id} onclick={() => probeSource(s.id)}>
                      <Activity size={12} /> {probingId === s.id ? t('Testing…') : t('Test')}
                    </button>
                    <button type="button" class="v-btn xs-b" disabled={playingBusy || autoPlaying || s.health_status === 'dead'} onclick={() => startPlay(s.id, false)}>
                      <Play size={12} fill="currentColor" /> {playingBusy ? t('Loading…') : t('Stream')}
                    </button>
                    <button type="button" class="v-btn-ghost xs-b" aria-label={t('Delete source')} onclick={() => removeSource(s.id)}>
                      <Trash2 size={12} />
                    </button>
                  </div>
                </div>
              {/each}
            </div>
          {/if}
        </div>
      {/if}
    {/if}
{/snippet}

{#if inline}
  <section class="v-card player-stage odm-inline">
    {@render playerBody()}
  </section>
{:else}
  <div class="odm-backdrop" use:portal role="presentation" onclick={(e) => { if (e.target === e.currentTarget) handleClose(); }}>
    <div
      bind:this={dialogEl}
      class="odm-dialog"
      role="dialog"
      aria-modal="true"
      aria-labelledby="odm-title"
      tabindex="-1"
      use:trapFocus
    >
      {@render playerBody()}
    </div>
  </div>
{/if}

<style>
  .odm-inline {
    display: flex; flex-direction: column; gap: 12px;
  }
  .odm-loading-stage.inline-cinema {
    position: relative; aspect-ratio: 16 / 9; max-height: 70vh;
    border-radius: 12px; background: #040712;
    border: 1px solid rgba(148, 163, 184, 0.14);
    display: flex; flex-direction: column; align-items: center; justify-content: center;
    gap: 10px; padding: 24px;
  }
  .odm-inline-load-head {
    position: absolute; top: 14px; left: 16px; right: 16px;
    display: flex; align-items: center; justify-content: space-between; gap: 12px;
  }
  .odm-inline-load-title { font-weight: 700; font-size: 0.96rem; color: #f8fafc; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
  .odm-stage.inline-stage { display: flex; flex-direction: column; gap: 10px; }
  .odm-stage-bar.below {
    display: flex; align-items: center; justify-content: space-between; gap: 10px; flex-wrap: wrap;
    padding: 8px 12px; border-radius: 10px;
    background: rgba(15, 23, 42, 0.55); border: 1px solid rgba(148, 163, 184, 0.12);
  }
  .odm-backdrop {
    position: fixed; inset: 0; z-index: 220;
    background: rgba(5, 8, 18, 0.82); backdrop-filter: blur(10px);
    display: flex; align-items: center; justify-content: center; padding: 18px;
  }
  .odm-dialog {
    width: min(960px, 100%); max-height: 92vh; overflow-y: auto;
    background: var(--surface, #0f1629); border: 1px solid var(--stroke);
    border-radius: 16px; padding: 18px 20px; display: flex; flex-direction: column; gap: 14px;
    box-shadow: 0 24px 60px rgba(0, 0, 0, 0.6);
  }
  .odm-head { display: flex; justify-content: space-between; align-items: center; gap: 12px; flex-wrap: wrap; }
  .odm-head-l { display: flex; align-items: center; gap: 11px; min-width: 0; }
  .odm-head-l h3 { margin: 2px 0 0; font-size: 1.08rem; font-weight: 700; }
  .odm-ic {
    width: 34px; height: 34px; border-radius: 10px; flex-shrink: 0;
    display: grid; place-items: center; background: rgba(6, 182, 212, 0.16); color: #67e8f9;
  }
  .odm-head-r { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
  .active-pill { border-color: rgba(129, 140, 248, 0.65); color: #e0e7ff; background: rgba(99, 102, 241, 0.2); }
  .vpn-hud {
    display: inline-flex; align-items: center; gap: 6px; padding: 5px 11px; border-radius: 999px;
    font-size: 0.74rem; font-weight: 700; letter-spacing: 0.01em;
  }
  .vpn-hud.safe { background: rgba(16, 185, 129, 0.16); color: #6ee7b7; border: 1px solid rgba(16, 185, 129, 0.35); }
  .vpn-hud.exposed { background: rgba(245, 158, 11, 0.16); color: #fcd34d; border: 1px solid rgba(245, 158, 11, 0.42); }
  .odm-close {
    width: 32px; height: 32px; border-radius: 9px; border: 1px solid var(--stroke);
    background: var(--canvas); color: var(--ink); display: grid; place-items: center; cursor: pointer;
  }
  .odm-loading-stage {
    min-height: 280px; border-radius: 14px;
    background: radial-gradient(circle at 50% 40%, rgba(14, 116, 144, 0.18), rgba(7, 11, 22, 0.94));
    border: 1px solid rgba(148, 163, 184, 0.16);
    display: flex; flex-direction: column; align-items: center; justify-content: center;
    gap: 10px; padding: 32px; text-align: center;
  }
  .odm-loading-stage strong { font-size: 1.02rem; color: #f8fafc; }
  .odm-loading-stage span { font-size: 0.84rem; color: #94a3b8; max-width: 44ch; }
  :global(.odm-spin) { color: #38bdf8; animation: odm-rot 0.95s linear infinite; }
  @keyframes odm-rot { to { transform: rotate(360deg); } }

  .odm-err {
    display: flex; align-items: center; gap: 10px; flex-wrap: wrap;
    padding: 10px 13px; border-radius: 10px;
    background: var(--coral-soft); border: 1px solid rgba(235, 87, 87, 0.35); color: var(--coral);
    font-size: 0.83rem; font-weight: 600;
  }
  .odm-err-txt { flex: 1; min-width: 180px; }

  .vpn-warn-box {
    display: flex; flex-direction: column; gap: 12px; padding: 14px 16px; border-radius: 12px;
    background: rgba(245, 158, 11, 0.12); border: 1px solid rgba(245, 158, 11, 0.45);
  }
  .vpn-warn-head { display: flex; align-items: flex-start; gap: 11px; color: #fde68a; }
  .vpn-warn-head h4 { margin: 0 0 4px; font-size: 0.96rem; }
  .vpn-warn-head p { margin: 0; font-size: 0.83rem; line-height: 1.45; }
  .vpn-warn-chk { display: flex; align-items: center; gap: 8px; font-size: 0.81rem; color: var(--ink); cursor: pointer; }
  .vpn-warn-acts { display: flex; justify-content: flex-end; gap: 8px; }

  .odm-stage { display: flex; flex-direction: column; gap: 8px; }
  .odm-stage-bar {
    display: flex; justify-content: space-between; align-items: center; gap: 10px; flex-wrap: wrap;
    padding: 8px 10px; border-radius: 10px; background: var(--canvas); border: 1px solid var(--stroke);
  }
  .odm-stage-meta, .odm-stage-acts { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
  .odm-chip { display: inline-flex; align-items: center; gap: 4px; font-size: 0.76rem; color: var(--muted); }
  .odm-issue-box {
    display: flex; flex-direction: column; gap: 8px; padding: 10px 12px;
    border-radius: 10px; background: rgba(15, 23, 42, 0.78); border: 1px solid rgba(148, 163, 184, 0.22);
  }
  .odm-issue-chips { display: flex; align-items: center; gap: 6px; flex-wrap: wrap; }
  .odm-issue-lbl { font-size: 0.75rem; font-weight: 700; color: #94a3b8; }
  .odm-issue-row { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
  .odm-issue-row select { max-width: 230px; }
  .odm-issue-in { flex: 1; min-width: 200px; }

  .odm-body {
    display: flex; flex-direction: column; gap: 12px;
    padding-top: 12px; border-top: 1px solid var(--stroke);
  }
  .odm-sec-head { display: flex; justify-content: space-between; align-items: flex-start; gap: 12px; flex-wrap: wrap; }
  .odm-sec-acts { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
  .odm-info-note {
    font-size: 0.8rem; color: #a5b4fc; padding: 8px 12px; border-radius: 9px;
    background: rgba(99, 102, 241, 0.12); border: 1px solid rgba(129, 140, 248, 0.28);
  }
  .odm-sec-head strong { display: block; font-size: 0.92rem; }
  .odm-sub { display: block; font-size: 0.79rem; color: var(--muted); margin-top: 2px; }
  .odm-add-form {
    display: flex; flex-direction: column; gap: 10px; padding: 12px 14px;
    border-radius: 11px; background: var(--canvas); border: 1px solid var(--stroke);
  }
  .odm-add-grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(220px, 1fr)); gap: 10px; }
  .odm-add-acts { display: flex; justify-content: flex-end; gap: 8px; }
  .odm-src-list { display: flex; flex-direction: column; gap: 8px; }
  .odm-src-row {
    display: flex; justify-content: space-between; align-items: center; gap: 12px; flex-wrap: wrap;
    padding: 10px 12px; border-radius: 11px; background: var(--canvas); border: 1px solid var(--stroke);
  }
  .odm-src-row.active-src { border-color: rgba(34, 211, 238, 0.55); background: rgba(8, 47, 73, 0.22); }
  .odm-src-info { min-width: 0; flex: 1; }
  .odm-src-top { display: flex; align-items: center; gap: 7px; flex-wrap: wrap; }
  .odm-src-top strong { font-size: 0.85rem; word-break: break-word; }
  .odm-src-acts { display: flex; align-items: center; gap: 6px; }
  .odm-empty, .odm-empty-box { font-size: 0.83rem; color: var(--muted); padding: 14px; border-radius: 10px; background: var(--canvas); border: 1px dashed var(--stroke); }
  .odm-sheet-close { display: none; }

  @media (max-width: 820px) {
    .odm-backdrop {
      padding: 0;
    }
    .odm-dialog {
      width: 100vw;
      height: 100dvh;
      max-height: 100dvh;
      border-radius: 0;
      border: none;
      padding: max(14px, env(safe-area-inset-top)) 14px max(20px, env(safe-area-inset-bottom));
    }
    .odm-inline {
      padding: 0;
      border: none;
      background: transparent;
      box-shadow: none;
    }
    .odm-loading-stage.inline-cinema {
      position: fixed;
      inset: 0;
      z-index: 250;
      width: 100vw;
      height: 100dvh;
      max-height: 100dvh;
      border-radius: 0;
      border: none;
      aspect-ratio: auto;
      padding: max(20px, env(safe-area-inset-top)) 20px max(24px, env(safe-area-inset-bottom));
    }
    .odm-inline-load-head {
      top: max(14px, env(safe-area-inset-top));
      left: max(14px, env(safe-area-inset-left));
      right: max(14px, env(safe-area-inset-right));
    }
    .odm-stage-bar.below,
    .odm-stage-bar {
      display: none;
    }
    .odm-body.odm-mob-sheet,
    .odm-dialog .odm-body {
      position: fixed;
      inset: 0;
      z-index: 265;
      overflow-y: auto;
      background: rgba(9, 14, 26, 0.98);
      border-top: none;
      padding: max(16px, env(safe-area-inset-top)) max(14px, env(safe-area-inset-right)) max(24px, env(safe-area-inset-bottom)) max(14px, env(safe-area-inset-left));
    }
    .odm-body.odm-mob-sheet .odm-sheet-close,
    .odm-dialog .odm-body .odm-sheet-close {
      display: inline-flex;
    }
  }
</style>
