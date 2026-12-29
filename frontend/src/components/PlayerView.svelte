<script>
  import { onMount, onDestroy, tick } from 'svelte';
  import {
    Activity, ArrowLeft, Play, Subtitles, FolderOpen, Film, Tv,
    Search, LayoutGrid, List, Server, X, Zap, HardDrive,
    Radio, Sparkles, Users, Gauge, Eye, EyeOff, Moon, Share2,
    Minimize2, Maximize2, ChevronUp, ChevronDown, SkipForward, RotateCcw, AlertTriangle, Flag, Check, Loader2,
  } from '@lucide/svelte';
  import { apiUrl } from '../lib/base.js';
  import { subscribeEvents } from '../lib/events.js';
  import { session } from '../lib/stores/workspace.svelte.js';
  import { portal } from '../lib/portal.js';
  import { detectCastCapabilities, mintCastSession, attachCastListeners } from '../lib/casting.js';
  import { selectInitialPlayerFile } from '../lib/playerSelection.js';
  import { fileSubLang, pickRememberedAudio, pickRememberedSub } from '../lib/rememberedTracks.js';
  import { getLang, t, fmtNum } from '../lib/i18n.svelte.js';
  import { formatBytes } from '../lib/format.js';
  import { scrollMotion, trapFocus } from '../lib/a11y.js';
  import CinemaPlayer, { SUBTITLE_PRESETS } from './CinemaPlayer.svelte';
  import WatchToolbar from './watch/WatchToolbar.svelte';
  import AppShell from './appshell/AppShell.svelte';
  import { watchMenu } from '../lib/appMenus.js';
  import WatchSettingsPanel from './watch/WatchSettingsPanel.svelte';
  import WatchStatsPanel from './watch/WatchStatsPanel.svelte';
  import WatchTitleShowcase from './watch/WatchTitleShowcase.svelte';
  import OnDemandStreamModal from './watch/OnDemandStreamModal.svelte';
  import ShuffleTvPanel from './watch/ShuffleTvPanel.svelte';
  import PickTonightModal from './watch/PickTonightModal.svelte';
  import WatchPartyBar from './watch/WatchPartyBar.svelte';
  import LibraryExchangeView from './LibraryExchangeView.svelte';
  import ConnectDevicesView from './ConnectDevicesView.svelte';

  let {
    allowDevices = true,
    autoFullscreen = true,
    convertEnabled = false,
    initialPath = '',
    initialRootId = '',
    initialTime = 0,
    initialLiveChannel = false,
    initialTitleId = 0,
    initialMediaType = '',
    initialTab = '',
    isOwner = false,
    onBack,
    onOpenRoots,
    onOpenConvert,
    onOpenDiscover,
    onSettingsPatched,
    onProgressSaved,
    onNotice,
  } = $props();

  let tab = $state('library');
  let appliedInitialTab = '';
  $effect(() => {
    if (initialPath) {
      tab = 'library';
      return;
    }
    const wantedTab = initialTab || '';
    if (wantedTab !== appliedInitialTab) {
      appliedInitialTab = wantedTab;
      if (wantedTab) void setTab(wantedTab);
    }
  });

  async function setTab(next) {
    if (tab === next) return;
    if (next === 'exchange' && !isOwner) return;
    if (next === 'settings' && !isOwner) return;
    if (next === 'devices' && !allowDevices) return;
    if (!['library', 'shuffle-tv', 'devices', 'exchange', 'stats', 'settings'].includes(next)) return;
    if (tab === 'library' && selected && !miniDocked && next !== 'shuffle-tv') {
      await saveProgressNow();
      videoEl?.pause?.();
    }
    tab = next;
  }

  let mediaDir = $state('');
  let rootLabels = $state({});
  // Files with the same relative path can live in different library folders; key them by both.
  const fileKey = (f) => JSON.stringify([f?.peer_id || 0, f?.root_id || '', f?.rel_path || '', f?.item_id || '']);
  const sameFile = (a, b) => !!a && !!b && fileKey(a) === fileKey(b);
  const rootQS = (f) => (f?.root_id ? `&root_id=${encodeURIComponent(f.root_id)}` : '');
  let files = $state([]);
  let onDemandCatalog = $state([]);
  let deliveryMode = $state('both');
  let canStreamOnDemand = $state(false);
  let canDownload = $state(false);
  let peerDownloads = $state({});
  let onDemandTarget = $state(null); // { mediaType: 'movie' | 'tv', titleId: number, episodeId: number, titleName: string } | null
  let deliveryFilter = $state('all'); // all | downloaded | stream
  let peers = $state([]);
  let peerFilesMap = $state({});
  let peerLoadingMap = $state({});
  let activeSource = $state('all'); // all | local | peer:<id>
  let loading = $state(true);
  let loadError = $state('');
  let playbackError = $state('');
  let selected = $state(null);
  let activeSub = $state('');
  let embeddedTracks = $state([]);
  let subOffsetMs = $state(0);
  let videoEl = $state(null);
  let pendingSeek = $state(0);
  let lastSavedAt = 0;

  // Native AirPlay (Safari) & Chromecast (Chrome/Edge Remote Playback API) state
  let castSession = $state(null); // { streamURL, subtitleURL, remuxed, startS, kind }
  let castBusy = $state(false);
  let castStatus = $state('');
  let supportsAirPlay = $state(false);
  let supportsRemoteCast = $state(false);
  let airPlayAvailable = $state(false);
  let remoteCastAvailable = $state(false);
  let airPlayActive = $state(false);
  let remoteCastState = $state('disconnected'); // disconnected | connecting | connected

  // Report Media Issue inline form (never triggers auto-deletion; routes to owner's Issues Inbox)
  let showIssueForm = $state(false);
  let issueCategory = $state('playback');
  let issueDesc = $state('');
  let issueSending = $state(false);
  let issueFeedback = $state('');
  let autoFlaggedDecodeKeys = new Set();

  // Shuffle TV, Pick Tonight, Watch Party, Mini-Player, Speed Test, Anti-Spoiler, Sleep Timer & Per-Show Prefs
  let showPickTonight = $state(false);
  let showWatchPartyBar = $state(false);
  let partyRoom = $state(null);
  let partySheetOpen = $state(false);
  let shuffleChannels = $state([]);
  let activeShuffleChannel = $state(null);
  let miniDocked = $state(false);

  // User playback preferences & admin sleep policy
  let hideSpoilers = $state(false);
  let subtitlePreset = $state('default');
  let playerSpeed = $state(1);
  let playerAudioBoost = $state('off');
  let rememberedShowPrefs = $state(null);
  let suppressShowPrefSave = false;

  const SLEEP_TIMER_PRESETS = [15, 30, 45, 60, 90, 120];
  let sleepPolicy = $state({ enabled: false, min_minutes: 0, max_idle_minutes: 0 });
  let showSleepPanel = $state(false);
  let stopAfterEpisode = $state(false);
  let sleepTimerMinutes = $state(0);
  let sleepEndsAtMs = $state(0);
  let sleepRemainingSec = $state(0);
  let untouchedAutoPlays = $state(0);
  let lastUserInteractionAt = $state(Date.now());
  let stillWatchingPrompt = $state(null); // null | { reason: 'sleep' | 'idle' | 'binge' | 'episode_end' }
  let stillWatchingEl = $state(null);

  // Live owner stream termination modal
  let terminatedOwnerMessage = $state('');
  let terminatedDialogEl = $state(null);

  // 1-Tap Connection Speed Self-Test
  let showSpeedTest = $state(false);
  let speedTestRunning = $state(false);
  let speedTestResult = $state(null); // { mbps, ttfbMs, tier, guidance } | { error }

  const QUICK_ISSUE_CHIPS = [
    { cat: 'playback', label: 'Buffering / freezes' },
    { cat: 'missing_audio', label: 'Audio out of sync' },
    { cat: 'bad_subtitles', label: 'Broken subtitles' },
    { cat: 'corrupt_file', label: 'Video glitches' },
  ];

  // The spot in the film where the stream in the player begins; its own clock counts from there.
  function streamStartSec() {
    return castSession ? (castSession.startS || 0) : liveStartSec;
  }

  function currentAbsPositionSec() {
    const rel = Number.isFinite(videoEl?.currentTime) ? videoEl.currentTime : 0;
    return Math.max(0, streamStartSec() + rel);
  }

  function formatSceneClock(sec) {
    const total = Math.max(0, Math.floor(Number(sec) || 0));
    const h = Math.floor(total / 3600);
    const m = Math.floor((total % 3600) / 60);
    const s = total % 60;
    if (h > 0) return `${h}:${pad2(m)}:${pad2(s)}`;
    return `${m}:${pad2(s)}`;
  }

  function noteUserInteraction() {
    lastUserInteractionAt = Date.now();
    if (untouchedAutoPlays > 0) untouchedAutoPlays = 0;
  }

  async function loadPreferencesAndPolicy() {
    try {
      const [prefRes, pubRes] = await Promise.all([
        fetch('/api/v1/auth/preferences').catch(() => null),
        fetch('/api/v1/supporter/public').catch(() => null),
      ]);
      if (prefRes?.ok) {
        const pd = await prefRes.json().catch(() => ({}));
        const p = pd?.preferences && typeof pd.preferences === 'object'
          ? pd.preferences
          : (pd?.prefs && typeof pd.prefs === 'object' ? pd.prefs : pd);
        if (typeof p?.hide_spoilers === 'boolean') hideSpoilers = p.hide_spoilers;
        if (typeof p?.stop_after_episode === 'boolean') stopAfterEpisode = p.stop_after_episode;
        if (typeof p?.subtitle_preset === 'string' && p.subtitle_preset) subtitlePreset = p.subtitle_preset;
        const savedSleep = Number(p?.sleep_minutes ?? p?.default_sleep_minutes ?? 0);
        if (savedSleep > 0 && sleepEndsAtMs === 0) {
          startSleepTimerMinutes(savedSleep, false);
        }
      }
      if (pubRes?.ok) {
        const sd = await pubRes.json().catch(() => ({}));
        const sp = sd?.sleep_policy && typeof sd.sleep_policy === 'object' ? sd.sleep_policy : sd;
        sleepPolicy = {
          enabled: Boolean(sp?.enabled ?? sp?.sleep_policy_enabled),
          min_minutes: Math.max(0, Number(sp?.min_minutes ?? sp?.sleep_min_minutes ?? 0) || 0),
          max_idle_minutes: Math.max(0, Number(sp?.max_idle_minutes ?? sp?.sleep_max_idle_minutes ?? 0) || 0),
        };
        if (sleepPolicy.enabled && sleepPolicy.min_minutes > 0 && sleepTimerMinutes > 0 && sleepTimerMinutes < sleepPolicy.min_minutes) {
          startSleepTimerMinutes(sleepPolicy.min_minutes, false);
        }
      }
    } catch {}
  }

  function patchUserPreferences(patch) {
    fetch('/api/v1/auth/preferences', {
      method: 'PATCH',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(patch),
    }).catch(() => {});
  }

  function setHideSpoilers(next) {
    hideSpoilers = Boolean(next);
    patchUserPreferences({ hide_spoilers: hideSpoilers });
  }

  function handleSubtitlePresetChange(presetId) {
    subtitlePreset = presetId || 'default';
    patchUserPreferences({ subtitle_preset: subtitlePreset });
  }

  const allowedSleepPresets = $derived(
    SLEEP_TIMER_PRESETS.filter((m) => !(sleepPolicy.enabled && sleepPolicy.min_minutes > 0 && m < sleepPolicy.min_minutes))
  );

  const sleepTimerBadgeLabel = $derived.by(() => {
    if (sleepEndsAtMs > 0 && sleepRemainingSec > 0) {
      const m = Math.ceil(sleepRemainingSec / 60);
      return sleepRemainingSec < 90 ? `${sleepRemainingSec}s` : `${m}m`;
    }
    if (stopAfterEpisode) return t('End of Ep');
    return '';
  });

  function startSleepTimerMinutes(mins, persistDefault = true) {
    const num = Math.max(0, Number(mins) || 0);
    if (num <= 0) {
      sleepTimerMinutes = 0;
      sleepEndsAtMs = 0;
      sleepRemainingSec = 0;
      if (persistDefault) patchUserPreferences({ sleep_minutes: 0 });
      return;
    }
    const clamped = sleepPolicy.enabled && sleepPolicy.min_minutes > 0
      ? Math.max(sleepPolicy.min_minutes, num)
      : num;
    sleepTimerMinutes = clamped;
    sleepEndsAtMs = Date.now() + clamped * 60000;
    sleepRemainingSec = clamped * 60;
    noteUserInteraction();
    if (persistDefault) patchUserPreferences({ sleep_minutes: clamped });
  }

  async function loadShowPrefsFor(f) {
    const tid = Number(f?.title_id || 0);
    rememberedShowPrefs = null;
    if (!tid || f?.peer_id) return;
    try {
      const res = await fetch(`/api/v1/player/show-prefs?title_id=${encodeURIComponent(tid)}`);
      if (!res.ok || !selected || Number(selected.title_id) !== tid) return;
      const d = await res.json().catch(() => ({}));
      const p = d?.prefs && typeof d.prefs === 'object' ? d.prefs : d;
      if (!p || typeof p !== 'object' || p.exists === false) return;
      rememberedShowPrefs = p;
      suppressShowPrefSave = true;
      if (Number(p.playback_speed) > 0) {
        playerSpeed = Number(p.playback_speed);
        if (videoEl) {
          try { videoEl.playbackRate = playerSpeed; } catch {}
        }
      }
      if (typeof p.audio_boost === 'string' && ['off', 'dialogue', 'night'].includes(p.audio_boost)) {
        playerAudioBoost = p.audio_boost;
      }
      activeSub = pickRememberedSub(p, selected.subtitles || [], embeddedTracks) ?? activeSub;
    } catch {
    } finally {
      suppressShowPrefSave = false;
    }
  }

  function currentAudioLangCode() {
    const hit = audioTracks.find((a) => a.index === activeAudioStream);
    return String(hit?.language || '').trim();
  }

  function currentSubLangCode() {
    if (!activeSub) return '';
    const hit = embeddedTracks.find((x) => `emb:${x.index}` === activeSub);
    return hit ? String(hit.language || '') : fileSubLang(activeSub);
  }

  function persistShowPrefs(overrides = {}) {
    if (suppressShowPrefSave) return;
    const tid = Number(selected?.title_id || onDemandTarget?.titleId || 0);
    if (!tid) return;
    const payload = {
      title_id: tid,
      audio_lang: overrides.audio_lang ?? currentAudioLangCode(),
      audio_track: overrides.audio_track ?? activeAudioStream,
      subtitle_key: overrides.subtitle_key ?? (activeSub === '' ? 'off' : activeSub),
      subtitle_lang: overrides.subtitle_lang ?? currentSubLangCode(),
      playback_speed: Number(overrides.playback_speed ?? playerSpeed) || 1.0,
      audio_boost: overrides.audio_boost ?? (playerAudioBoost || 'off'),
    };
    fetch('/api/v1/player/show-prefs', {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(payload),
    }).catch(() => {});
  }

  function nudgeSubOffsetLive(deltaMs, reset = false) {
    const nextMs = reset ? 0 : Math.max(-10000, Math.min(10000, subOffsetMs + deltaMs));
    const diffSec = (nextMs - subOffsetMs) / 1000;
    if (videoEl && Math.abs(diffSec) > 0.001) {
      try {
        for (const tr of Array.from(videoEl.textTracks || [])) {
          for (const cue of Array.from(tr.cues || [])) {
            const ns = Math.max(0, cue.startTime + diffSec);
            const ne = Math.max(ns + 0.05, cue.endTime + diffSec);
            cue.startTime = ns;
            cue.endTime = ne;
          }
        }
      } catch {}
    }
    subOffsetMs = nextMs;
  }

  async function copySceneLink(posOverride = null) {
    if (!selected && !onDemandTarget) return;
    const sec = Math.max(0, Math.floor(posOverride !== null ? Number(posOverride) : currentAbsPositionSec()));
    const clock = formatSceneClock(sec);
    if (typeof window === 'undefined') return;
    const params = new URLSearchParams();
    if (selected?.rel_path) {
      params.set('path', selected.rel_path);
      if (selected.root_id) params.set('root_id', selected.root_id);
    } else if (onDemandTarget?.titleId) {
      params.set('title_id', String(onDemandTarget.titleId));
      params.set('media_type', onDemandTarget.mediaType || 'movie');
    }
    params.set('t', String(sec));
    const url = new URL(window.location.href);
    url.search = '';
    url.hash = `media-player?${params}`;
    try {
      await navigator.clipboard.writeText(url.toString());
      onNotice?.(`${t('Scene link copied')} (${clock})`);
    } catch {
      onNotice?.(`${t('Scene timestamp')}: ${clock}`);
    }
  }

  async function minimizeToMiniPlayer(posOverride = null) {
    if (!selected) return;
    const pos = Math.max(0, Number(posOverride !== null ? posOverride : currentAbsPositionSec()) || 0);
    const subtitle = selected.media_type === 'tv' && selected.season > 0
      ? `S${pad2(selected.season)}E${pad2(selected.episode)}`
      : '';
    const detail = {
      action: 'dock',
      // The floating player cannot tell where a stream converted for the TV begins, so it starts its own.
      streamUrl: castSession?.remuxed ? apiUrl(`/api/v1/player/transcode?${new URLSearchParams({ path: selected.rel_path, quality: 'auto' })}`) : streamURL,
      title: displayTitleFor(selected),
      subtitle,
      posterUrl: selected.poster_url || '',
      positionSec: pos,
      titleId: selected.title_id || 0,
      episodeId: selected.episode_id || 0,
      mediaType: selected.media_type === 'tv' ? 'tv' : 'movie',
      relPath: selected.rel_path || '',
      rootId: selected.root_id || '',
      liveChannel: onLiveChannel,
    };
    if (typeof window !== 'undefined') {
      const ev = new CustomEvent('vibarr:mini-player', { cancelable: true, detail });
      const notCancelled = window.dispatchEvent(ev);
      if (!notCancelled || onBack) {
        await saveProgressNow();
        try { videoEl?.pause?.(); } catch {}
        await closePlayer();
        onBack?.();
        return;
      }
    }
    miniDocked = true;
  }

  async function runConnectionSpeedTest() {
    if (speedTestRunning) return;
    showSpeedTest = true;
    speedTestRunning = true;
    speedTestResult = null;
    const testBytes = 2097152;
    const t0 = typeof performance !== 'undefined' ? performance.now() : Date.now();
    try {
      const res = await fetch(`/api/v1/player/speed-test?bytes=${testBytes}&ts=${Date.now()}`, {
        cache: 'no-store',
      });
      const tHeaders = typeof performance !== 'undefined' ? performance.now() : Date.now();
      const ttfbMs = Math.max(1, Math.round(tHeaders - t0));
      if (!res.ok) {
        const d = await res.json().catch(() => ({}));
        speedTestResult = { error: d.detail || `${t('Speed test failed')} (HTTP ${res.status}).` };
        return;
      }
      let receivedBytes = 0;
      if (res.body && typeof res.body.getReader === 'function') {
        const reader = res.body.getReader();
        while (true) {
          const { done, value } = await reader.read();
          if (done) break;
          receivedBytes += value?.byteLength || 0;
        }
      } else {
        const buf = await res.arrayBuffer();
        receivedBytes = buf.byteLength;
      }
      const tEnd = typeof performance !== 'undefined' ? performance.now() : Date.now();
      const transferSec = Math.max(0.015, (tEnd - tHeaders) / 1000);
      const totalSec = Math.max(0.02, (tEnd - t0) / 1000);
      const bytesUsed = receivedBytes > 0 ? receivedBytes : testBytes;
      const mbps = Math.round(((bytesUsed * 8) / ((transferSec > 0.03 ? transferSec : totalSec) * 1_000_000)) * 10) / 10;

      let tier = 'emerald';
      let guidance = t('Ready for 4K & 1080p Direct Play');
      if (mbps < 5) {
        tier = 'coral';
        guidance = t('Low bandwidth — switch to 480p/720p Transcode for smooth playback');
      } else if (mbps < 14) {
        tier = 'amber';
        guidance = t('Switch to 720p/1080p Transcode for smooth playback');
      } else if (mbps < 28) {
        tier = 'cyan';
        guidance = t('Ready for 1080p Direct Play & high-bitrate streams');
      }
      speedTestResult = { mbps, ttfbMs, tier, guidance };
    } catch {
      speedTestResult = { error: t('Network error testing connection speed to server.') };
    } finally {
      speedTestRunning = false;
    }
  }

  async function handleStreamTerminatedByOwner(rawMessage) {
    const msg = String(rawMessage || '').trim() || t('Your stream was stopped by the server owner.');
    activeShuffleChannel = null;
    miniDocked = false;
    onDemandTarget = null;
    try { videoEl?.pause?.(); } catch {}
    await closePlayer();
    terminatedOwnerMessage = msg;
  }

  async function handleStreamTerminatedResponse(res) {
    if (!res || res.status !== 403) return false;
    const d = await res.clone().json().catch(() => ({}));
    if (d?.code === 'stream_terminated') {
      await handleStreamTerminatedByOwner(d.message || d.detail || '');
      return true;
    }
    return false;
  }

  function buildPlayerDiagnosticsJson(extra = {}) {
    return JSON.stringify({
      playback_mode: playbackMode || 'direct_play',
      playback_badge: playbackBadge || '',
      quality: playbackQuality || 'auto',
      ext: selected?.ext || '',
      audio_stream: activeAudioStream,
      subtitle: activeSub || '',
      hls_session_id: activeHLSSessionId || '',
      video_error_code: videoEl?.error?.code || 0,
      user_agent: typeof navigator !== 'undefined' ? navigator.userAgent : '',
      ...extra,
    });
  }

  async function submitMediaIssue(e, quickPreset = null) {
    e?.preventDefault?.();
    if (!selected || issueSending) return;
    const cat = quickPreset?.cat || issueCategory;
    const desc = quickPreset ? quickPreset.label : issueDesc.trim();
    issueSending = true;
    issueFeedback = '';
    try {
      const res = await fetch('/api/v1/issues', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          media_type: selected.media_type === 'tv' ? 'tv' : 'movie',
          title_id: selected.title_id || 0,
          episode_id: selected.episode_id || 0,
          rel_path: selected.rel_path || '',
          title_name: displayTitleFor(selected),
          category: cat,
          description: desc,
          stream_mode: selected.peer_id ? 'peer' : (playbackMode || 'direct_play'),
          position_sec: Math.round(currentAbsPositionSec() * 10) / 10,
          diagnostics_json: buildPlayerDiagnosticsJson(),
        }),
      });
      if (res.ok) {
        issueDesc = '';
        showIssueForm = false;
        issueFeedback = t('Issue reported to the server owner.');
        onNotice?.(issueFeedback);
      } else {
        issueFeedback = (await res.json().catch(() => ({}))).detail || t('Could not submit issue.');
      }
    } catch {
      issueFeedback = t('Network error submitting issue.');
    } finally {
      issueSending = false;
    }
  }

  function autoFlagHardDecodeFailure(f, errObj) {
    if (!f || f.peer_id || !f.rel_path) return;
    const mediaErrCode = Number(videoEl?.error?.code || 0);
    const details = String(errObj?.details || '');
    const isDecodeErr = mediaErrCode === 3 || details === 'fragParsingError' || details === 'bufferAppendError';
    if (!isDecodeErr) return;
    const key = fileKey(f);
    if (autoFlaggedDecodeKeys.has(key)) return;
    autoFlaggedDecodeKeys.add(key);
    fetch('/api/v1/issues', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({
        media_type: f.media_type === 'tv' ? 'tv' : 'movie',
        title_id: f.title_id || 0,
        episode_id: f.episode_id || 0,
        rel_path: f.rel_path || '',
        title_name: displayTitleFor(f),
        category: 'corrupt_file',
        description: 'Automatic playback diagnostic: browser MEDIA_ERR_DECODE persisted after live transcode fallback.',
        stream_mode: playbackMode || 'transcode',
        position_sec: Math.round(currentAbsPositionSec() * 10) / 10,
        diagnostics_json: buildPlayerDiagnosticsJson({ auto_reason: 'MEDIA_ERR_DECODE', hls_details: details }),
      }),
    }).catch(() => {});
  }

  $effect(() => {
    const el = videoEl;
    if (!el) {
      supportsAirPlay = false;
      supportsRemoteCast = false;
      return;
    }
    const caps = detectCastCapabilities(el);
    supportsAirPlay = caps.airplay;
    supportsRemoteCast = caps.remote;
    return attachCastListeners(el, {
      onAirPlayAvailable: (avail) => { airPlayAvailable = avail; },
      onAirPlayState: (on) => {
        airPlayActive = on;
        if (!on && castSession?.kind === 'airplay') {
          stopCast();
        }
      },
      onRemoteAvailable: (avail) => { remoteCastAvailable = avail; },
      onRemoteState: (st) => {
        remoteCastState = st;
        if (st === 'disconnected' && castSession?.kind === 'chromecast') {
          stopCast();
        }
      },
    });
  });

  async function startCast(kind) {
    if (!selected || !videoEl || castBusy) return;
    if (selected.peer_id) {
      castStatus = t('Casting is currently supported for videos in your local library.');
      return;
    }
    castBusy = true;
    castStatus = '';
    playbackError = '';
    const target = selected;
    // A seek still waiting means the file has not loaded yet, so its clock is not the position.
    const resumeAt = pendingSeek > 0 ? pendingSeek : currentAbsPositionSec();
    try {
      const wasPlaying = !videoEl.paused;
      const sess = await mintCastSession({
        relPath: target.rel_path,
        rootId: target.root_id || '',
        activeSub,
        offsetMs: subOffsetMs,
        startS: resumeAt,
        audioStream: chosenAudioStream ?? activeAudioStream,
      });
      if (!selected || !sameFile(selected, target)) return;
      castSession = { ...sess, kind };
      pendingSeek = sess.remuxed ? 0 : resumeAt;
      await tick();
      try { videoEl.load(); } catch {}
      if (wasPlaying) {
        videoEl.play().catch(() => {});
      }
      if (kind === 'airplay' && typeof videoEl.webkitShowPlaybackTargetPicker === 'function') {
        videoEl.webkitShowPlaybackTargetPicker();
      } else if (kind === 'chromecast' && videoEl.remote && typeof videoEl.remote.prompt === 'function') {
        await videoEl.remote.prompt();
      }
    } catch (err) {
      if (err?.name === 'NotFoundError') {
        castStatus = t('No Chromecast or TV devices were found on your local network.');
      } else if (err?.name !== 'AbortError' && err?.name !== 'NotAllowedError') {
        castStatus = err?.message || t('Could not connect to a cast device.');
      }
      if (castSession && !airPlayActive && remoteCastState !== 'connected') {
        const note = castStatus;
        stopCast(resumeAt);
        castStatus = note;
      }
    } finally {
      castBusy = false;
    }
  }

  function stopCast(at = null) {
    // A seek still waiting means the cast stream has not loaded yet, so its clock is not the position.
    const absPos = Number.isFinite(at) ? at : (pendingSeek > 0 ? pendingSeek : currentAbsPositionSec());
    castSession = null;
    castStatus = '';
    pendingSeek = absPos;
    const choiceWaiting = !selected?.peer_id && (playbackQuality !== 'auto' || (chosenAudioStream !== null && chosenAudioStream !== activeAudioStream));
    if (selected && (liveStreamURL || playbackMode === 'direct_stream' || playbackMode === 'transcode' || choiceWaiting)) {
      stopActiveHLSSession();
      liveStreamURL = '';
      liveStartSec = absPos;
      playbackReady = false;
      void startLivePlaybackFor(selected, {
        quality: playbackQuality,
        startS: absPos,
        forceTranscode: fallbackTriedFor === fileKey(selected),
      });
    }
  }

  let mediaFilter = $state('all'); // all | movie | tv
  let viewMode = $state('posters'); // posters | files
  let searchQuery = $state('');
  let showSamples = $state(false);
  let openTitleKey = $state('');

  const watchablePeers = $derived(peers.filter((p) => p.can_watch_remote));
  const combinedFiles = $derived.by(() => {
    if (activeSource === 'local') return files;
    if (activeSource.startsWith('peer:')) {
      const pid = Number(activeSource.slice(5));
      return peerFilesMap[pid] || [];
    }
    let all = [...files];
    for (const p of watchablePeers) {
      const pf = peerFilesMap[p.id];
      if (pf?.length) all = all.concat(pf);
    }
    return all;
  });

  function subOptionValue(s) {
    if (typeof s === 'string') return s;
    if (s.embedded) return `emb:${s.index}`;
    return String(s.index);
  }
  function subOptionLabel(s) {
    return typeof s === 'string' ? s.split('/').pop() : (s.label || `Track ${s.index + 1}`);
  }
  const availableSubtitles = $derived.by(() => {
    const base = selected?.subtitles ? [...selected.subtitles] : [];
    for (const tr of embeddedTracks) {
      base.push({ embedded: true, index: tr.index, label: tr.label });
    }
    return base;
  });

  // Live playback transcoder state (Direct Play -> Direct Stream -> Hardware GPU / CPU fallback).
  let liveStreamURL = $state('');
  let activeHLSSessionId = $state('');
  let playbackQuality = $state('auto');
  let qualityOptions = $state([]);
  let audioTracks = $state([]);
  let activeAudioStream = $state(-1);
  let chosenAudioStream = null;
  let playbackBadge = $state('');
  let playbackReason = $state('');
  let transcodingBusy = $state(false);
  let playbackReady = $state(false);
  let playbackMode = $state(''); // '' | 'direct_play' | 'direct_stream' | 'transcode'
  let fallbackTriedFor = $state('');
  let liveStartSec = $state(0);
  let liveDurationSec = $state(0);
  let liveLeadSec = 0; // a copied stream begins at a keyframe, this long before the asked-for spot
  let playReqSeq = 0;

  function detectClientCaps() {
    if (typeof document === 'undefined' || typeof navigator === 'undefined') {
      return { container_mp4: true, supports_hevc: false, supports_av1: false, supports_hls: false, is_apple_safari: false, quality: playbackQuality };
    }
    const ua = navigator.userAgent || '';
    const low = ua.toLowerCase();
    const isIOS = /iphone|ipad|ipod/.test(low) || (navigator.platform === 'MacIntel' && navigator.maxTouchPoints > 1);
    const isChromium = /chrome\/|chromium\/|edg\/|crios\//.test(low);
    const isFirefox = /firefox\/|fxios\//.test(low);
    const isSafari = isIOS || (/safari\//.test(low) && !isChromium && !isFirefox && !/android/.test(low));
    const probe = document.createElement('video');
    const hasMSE = typeof window !== 'undefined' && (typeof window.MediaSource !== 'undefined' || typeof window.ManagedMediaSource !== 'undefined');
    const supportsHLS = Boolean(probe.canPlayType('application/vnd.apple.mpegurl')) || isIOS || hasMSE;
    const supportsHEVC = isIOS || Boolean(
      probe.canPlayType('video/mp4; codecs="hvc1.1.6.L93.B0"') ||
      probe.canPlayType('video/mp4; codecs="hev1.1.6.L93.B0"')
    );
    const supportsAV1 = !isIOS && Boolean(probe.canPlayType('video/mp4; codecs="av01.0.04M.08"'));
    return {
      container_mp4: true,
      container_webm: Boolean(probe.canPlayType('video/webm; codecs="vp9, opus"')),
      supports_hevc: supportsHEVC,
      supports_av1: supportsAV1,
      supports_hls: supportsHLS,
      is_apple_safari: isSafari,
      quality: playbackQuality,
      preferred_audio_lang: getLang() || (navigator.language || 'en').slice(0, 2),
    };
  }

  function stopActiveHLSSession(keepalive = false) {
    const id = activeHLSSessionId;
    activeHLSSessionId = '';
    if (!id) return;
    fetch(`/api/v1/player/hls/${encodeURIComponent(id)}`, { method: 'DELETE', keepalive }).catch(() => {});
  }

  function formatPlaybackBadge(mode, workerBackend, isAppleHLS) {
    if (mode === 'direct_play') return t('Direct Play');
    if (mode === 'direct_stream') return isAppleHLS ? `${t('Direct Stream')} · HLS` : t('Direct Stream');
    const b = String(workerBackend || '').toLowerCase();
    if (b === 'nvenc') return 'GPU · NVENC';
    if (b === 'qsv') return 'GPU · QSV';
    if (b === 'vaapi') return 'GPU · VA-API';
    if (b === 'videotoolbox') return 'GPU · VideoToolbox';
    if (b === 'software' || b === 'cpu') return t('CPU Transcode');
    if (mode === 'transcode') return isAppleHLS ? `${t('Live Transcode')} · HLS` : t('Live Transcode');
    return '';
  }

  async function startLivePlaybackFor(f, { quality = 'auto', startS = 0, forceTranscode = false } = {}) {
    if (!f || f.peer_id || !f.rel_path) return;
    const seq = ++playReqSeq;
    const caps = { ...detectClientCaps(), quality };
    if (chosenAudioStream !== null) caps.audio_stream = chosenAudioStream;
    transcodingBusy = true;
    playbackError = '';
    liveLeadSec = 0;
    try {
      const infoRes = await fetch('/api/v1/player/play-info', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ path: f.rel_path, root_id: f.root_id || '', quality, client: caps }),
      });
      if (seq !== playReqSeq || !sameFile(selected, f)) return;
      if (!infoRes.ok) {
        const d = await infoRes.json().catch(() => ({}));
        if (infoRes.status === 403 && d?.code === 'stream_terminated') {
          await handleStreamTerminatedByOwner(d.message || d.detail);
          return;
        }
        playbackReady = false;
        playbackError = d.detail || t('Live playback could not start for this file.');
        return;
      }
      const info = await infoRes.json();
      if (seq !== playReqSeq || !sameFile(selected, f)) return;
      qualityOptions = Array.isArray(info.quality_options) ? info.quality_options : [];
      audioTracks = caps.supports_hls && Array.isArray(info.media?.audio) ? info.media.audio : [];
      activeAudioStream = Number.isInteger(info.decision?.audio_stream) ? info.decision.audio_stream : -1;
      // Auto-apply remembered per-show audio preference if not manually overridden yet.
      if (chosenAudioStream === null && rememberedShowPrefs && audioTracks.length > 1) {
        const matchTrack = pickRememberedAudio(rememberedShowPrefs, audioTracks);
        if (matchTrack && matchTrack.index !== activeAudioStream) {
          chosenAudioStream = matchTrack.index;
          return startLivePlaybackFor(f, { quality, startS, forceTranscode });
        }
      }
      const mode = forceTranscode ? 'transcode' : (info.mode || 'direct_play');
      playbackReason = info.reason || '';

      if (mode === 'unavailable') {
        playbackBadge = '';
        playbackMode = '';
        playbackReady = false;
        playbackError = info.reason || t('This video cannot be played with the current live transcoding settings.');
        return;
      }
      if (mode === 'direct_play' && !forceTranscode) {
        stopActiveHLSSession();
        liveStreamURL = '';
        liveStartSec = 0;
        liveDurationSec = Number(info.duration_s || f.duration_s || 0);
        playbackError = '';
        playbackMode = 'direct_play';
        playbackReady = true;
        playbackBadge = formatPlaybackBadge('direct_play', '', false);
        await tick();
        if (videoEl) {
          videoEl.load();
          videoEl.play?.().catch(() => {});
        }
        return;
      }
      // Tier 2 (Direct Stream lossless remux) or Tier 3 (Live GPU/CPU Transcode).
      if (caps.supports_hls) {
        stopActiveHLSSession();
        const hlsRes = await fetch('/api/v1/player/hls/start', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({
            path: f.rel_path,
            root_id: f.root_id || '',
            quality,
            start_s: startS > 1 ? Math.floor(startS) : 0,
            force_transcode: forceTranscode,
            client: caps,
          }),
        });
        const hlsData = await hlsRes.json().catch(() => ({}));
        if (seq !== playReqSeq || !sameFile(selected, f)) {
          if (hlsData?.session?.id) {
            fetch(`/api/v1/player/hls/${encodeURIComponent(hlsData.session.id)}`, { method: 'DELETE', keepalive: true }).catch(() => {});
          }
          return;
        }
        if (!hlsRes.ok || !hlsData?.session?.playlist_url) {
          if (hlsRes.status === 403 && hlsData?.code === 'stream_terminated') {
            await handleStreamTerminatedByOwner(hlsData.message || hlsData.detail);
            return;
          }
          liveStreamURL = '';
          playbackReady = false;
          playbackMode = '';
          playbackError = hlsData.detail || t('Live HLS transcoding could not start for this file.');
          return;
        }
        activeHLSSessionId = hlsData.session.id || '';
        playbackError = '';
        liveStartSec = Number(hlsData.session.start_s ?? (startS > 1 ? Math.floor(startS) : 0));
        liveLeadSec = startS - liveStartSec > 1 ? startS - liveStartSec : 0;
        liveDurationSec = Number(hlsData.session.duration_s || info.duration_s || f.duration_s || 0);
        pendingSeek = 0;
        playbackMode = hlsData.session.mode || mode;
        playbackReady = true;
        liveStreamURL = apiUrl(hlsData.session.playlist_url);
        playbackBadge = formatPlaybackBadge(playbackMode, hlsData.session.worker_backend, true);
        playbackReason = hlsData.session.reason || playbackReason;
        return;
      }

      // Chrome / Firefox / Edge: progressive fragmented MP4 stream with optional start seek.
      stopActiveHLSSession();
      const qs = new URLSearchParams({ path: f.rel_path, quality });
      if (f.root_id) qs.set('root_id', f.root_id);
      if (startS > 1) qs.set('start', String(Math.floor(startS)));
      if (forceTranscode) qs.set('force', '1');
      liveStartSec = startS > 1 ? Math.floor(startS) : 0;
      liveDurationSec = Number(info.duration_s || f.duration_s || 0);
      pendingSeek = 0;
      playbackError = '';
      playbackMode = mode;
      playbackReady = true;
      liveStreamURL = apiUrl(`/api/v1/player/transcode?${qs.toString()}`);
      playbackBadge = formatPlaybackBadge(mode, '', false);
      await tick();
      if (videoEl) {
        videoEl.load();
        videoEl.play?.().catch(() => {});
      }
    } catch {
      if (seq === playReqSeq) {
        playbackReady = false;
        playbackError = t('Network error starting live playback stream.');
      }
    } finally {
      if (seq === playReqSeq) transcodingBusy = false;
    }
  }

  async function selectPlaybackQuality(nextQuality, resumeAt = 0) {
    const same = (nextQuality || 'auto') === playbackQuality;
    playbackQuality = nextQuality || 'auto';
    if (!selected || selected.peer_id) return;
    if (same && playbackReady && !playbackError) return;
    // The stream being cast is the whole file; the choice applies when casting stops.
    if (castSession) return;
    const targetSec = liveStartSec + (Number(resumeAt) || 0);
    pendingSeek = targetSec;
    await startLivePlaybackFor(selected, { quality: playbackQuality, startS: targetSec, forceTranscode: fallbackTriedFor === fileKey(selected) });
  }

  async function selectAudioTrack(streamIndex, resumeAt = 0) {
    if (!selected || selected.peer_id || streamIndex === activeAudioStream) return;
    chosenAudioStream = streamIndex;
    const hit = audioTracks.find((a) => a.index === streamIndex);
    persistShowPrefs({ audio_track: streamIndex, audio_lang: String(hit?.language || '') });
    if (castSession) return;
    const targetSec = liveStartSec + (Number(resumeAt) || 0);
    pendingSeek = targetSec;
    await startLivePlaybackFor(selected, { quality: playbackQuality, startS: targetSec, forceTranscode: fallbackTriedFor === fileKey(selected) });
  }

  function audioTrackLabel(a) {
    const lang = String(a?.language || '').trim();
    const title = String(a?.title || '').trim();
    let langName = '';
    if (lang && lang !== 'und') {
      try {
        langName = new Intl.DisplayNames([getLang() || 'en'], { type: 'language' }).of(lang) || '';
      } catch {}
      if (!langName || langName.toLowerCase() === lang.toLowerCase()) langName = lang.toUpperCase();
    }
    const extra = title && title.toLowerCase() !== langName.toLowerCase() ? title : '';
    const name = [langName, extra].filter(Boolean).join(' – ') || `${t('Track')} ${a.index}`;
    const ch = Number(a?.channels) || 0;
    const layout = ch === 6 ? '5.1' : ch === 8 ? '7.1' : ch === 2 ? t('Stereo') : ch === 1 ? t('Mono') : '';
    return [name, String(a?.codec || '').toUpperCase(), layout].filter(Boolean).join(' · ');
  }

  let sessionRestartedAt = 0;
  let errorRetry = { key: '', n: 0, at: 0 };

  function handleVideoError(err) {
    if (!selected || !playbackReady || transcodingBusy) return;
    if (castSession) {
      stopCast();
      castStatus = t('Could not connect to a cast device.');
      return;
    }
    const key = fileKey(selected);
    // pendingSeek still holds the saved place while the file has not loaded.
    const resumeAt = Math.max(pendingSeek, playTimeSec, liveStartSec + (Number.isFinite(videoEl?.currentTime) ? videoEl.currentTime : 0));
    // The server ended this session (a long pause, or another player took its slot): start again where it stopped.
    const sessionGone = [404, 410].includes(Number(err?.response?.code || 0));
    if (!selected.peer_id && activeHLSSessionId && sessionGone && Date.now() - sessionRestartedAt > 30000) {
      sessionRestartedAt = Date.now();
      startLivePlaybackFor(selected, { quality: playbackQuality, startS: resumeAt, forceTranscode: fallbackTriedFor === key });
      return;
    }
    // A dropped connection, or a converted stream that broke, is tried again at the same spot before giving up.
    const networkDrop = Number(videoEl?.error?.code || 0) === 2 || err?.type === 'networkError';
    const tries = errorRetry.key === key && Date.now() - errorRetry.at < 60000 ? errorRetry.n : 0;
    if (!selected.peer_id && !castSession && (networkDrop || playbackMode === 'transcode') && tries < 2) {
      errorRetry = { key, n: tries + 1, at: Date.now() };
      pendingSeek = resumeAt;
      startLivePlaybackFor(selected, { quality: playbackQuality, startS: resumeAt, forceTranscode: playbackMode === 'transcode' || fallbackTriedFor === key });
      return;
    }
    // If Direct Play OR Direct Stream remux failed (e.g. Safari MKV/codec quirk),
    // automatically fall back once to full GPU/CPU Live Transcode at the current position!
    if (!selected.peer_id && playbackMode !== 'transcode' && fallbackTriedFor !== key) {
      fallbackTriedFor = key;
      startLivePlaybackFor(selected, { quality: playbackQuality, startS: resumeAt, forceTranscode: true });
      return;
    }
    autoFlagHardDecodeFailure(selected, err);
    playbackError = `${t('Your browser cannot play this file format directly')} (${selected?.ext?.toUpperCase() || '?'}). ${t('Check Watch → Settings → Live Playback Transcoder or convert it under Media Convert.')}`;
  }

  let streamURL = $derived.by(() => {
    if (!selected) return '';
    if (castSession?.streamURL) return castSession.streamURL;
    if (liveStreamURL) return liveStreamURL;
    if (selected.peer_id && selected.item_id) {
      return apiUrl(`/api/v1/exchange/peers/${selected.peer_id}/stream?item=${encodeURIComponent(selected.item_id)}`);
    }
    if (!playbackReady) return '';
    return apiUrl(`/api/v1/player/stream?path=${encodeURIComponent(selected.rel_path)}${rootQS(selected)}`);
  });
  let subURL = $derived.by(() => {
    if (!selected || activeSub === '') return '';
    if (castSession?.subtitleURL) return castSession.subtitleURL;
    if (selected.peer_id && selected.item_id) {
      return apiUrl(`/api/v1/exchange/peers/${selected.peer_id}/subtitle?item=${encodeURIComponent(selected.item_id)}&sub=${encodeURIComponent(activeSub)}&offset_ms=${subOffsetMs}`);
    }
    // A live stream counts from the point it was started at, so the lines move back by that much.
    const offsetMs = subOffsetMs - (liveStreamURL && !castSession ? Math.round(liveStartSec * 1000) : 0);
    if (activeSub.startsWith('emb:')) {
      const idx = activeSub.slice(4);
      return apiUrl(`/api/v1/player/embedded-subtitle?path=${encodeURIComponent(selected.rel_path)}&stream=${encodeURIComponent(idx)}&offset_ms=${offsetMs}${rootQS(selected)}`);
    }
    return apiUrl(`/api/v1/player/subtitle?path=${encodeURIComponent(activeSub)}&offset_ms=${offsetMs}${rootQS(selected)}`);
  });

  // Lines that ended before a live stream started all land on 0:00, where browsers show them in one pile.
  function dropEndedLines(e) {
    const track = e.target?.track;
    for (const cue of Array.from(track?.cues || [])) {
      if (cue.endTime <= cue.startTime) track.removeCue(cue);
    }
  }

  // A track's load event does not bubble, so it is caught on the way down.
  $effect(() => {
    const el = videoEl;
    if (!el) return;
    el.addEventListener('load', dropEndedLines, true);
    return () => el.removeEventListener('load', dropEndedLines, true);
  });

  function pad2(n) {
    return String(n ?? 0).padStart(2, '0');
  }

  function progressPct(f) {
    if (!f || !f.duration_s || f.duration_s <= 0) return 0;
    if (f.completed) return 100;
    return Math.min(99, Math.max(0, Math.round((f.position_s / f.duration_s) * 100)));
  }

  // Prefer browser-native MP4/WebM/Optimized variants first when auto-picking a movie or episode file.
  function filePlayScore(f) {
    let score = 0;
    const ext = (f.ext || '').toLowerCase();
    if (ext === 'mp4' || ext === 'm4v') score += 40;
    else if (ext === 'webm') score += 30;
    else if (ext === 'mov') score += 20;
    if ((f.variant || '').toLowerCase() === 'optimized') score += 15;
    if (f.is_sample) score -= 100;
    return score;
  }

  function sortVariants(list) {
    return [...list].sort((a, b) => filePlayScore(b) - filePlayScore(a) || (b.size_bytes || 0) - (a.size_bytes || 0));
  }

  const sampleCount = $derived(combinedFiles.filter((f) => f.is_sample).length);
  const visibleFiles = $derived(combinedFiles.filter((f) => showSamples || !f.is_sample));

  // Group enriched local files AND Library-bound on-demand titles into unified Movie and TV cards
  // with clear Downloaded vs Stream indicators.
  const catalog = $derived.by(() => {
    const movieMap = new Map();
    const tvMap = new Map();
    const movieTitleLookup = new Map();
    const tvTitleLookup = new Map();

    for (const f of visibleFiles) {
      const mt = f.media_type === 'tv' ? 'tv' : 'movie';
      const srcPrefix = f.peer_id ? `peer:${f.peer_id}:` : 'local:';
      if (mt === 'tv') {
        const sKey = f.title_id > 0 ? `${srcPrefix}tv:${f.title_id}` : `${srcPrefix}tv:${(f.title || f.name).toLowerCase()}`;
        let sr = tvMap.get(sKey);
        if (!sr) {
          sr = {
            key: sKey,
            media_type: 'tv',
            title_id: f.title_id || 0,
            tmdb_id: f.tmdb_id || 0,
            peer_id: f.peer_id || 0,
            peer_name: f.peer_name || '',
            title: f.title || f.name,
            year: f.year || 0,
            poster_url: f.poster_url || '',
            overview: f.overview || '',
            hasLocal: true,
            canStream: false,
            source_count: 0,
            active_stream: false,
            epMap: new Map(),
          };
          tvMap.set(sKey, sr);
          if (!f.peer_id && !sr.title_id && sr.title) tvTitleLookup.set(sr.title.toLowerCase(), sKey);
        }
        if (!sr.poster_url && f.poster_url) sr.poster_url = f.poster_url;
        if (!sr.overview && f.overview) sr.overview = f.overview;
        // The server leaves season 0 out, so an episode number without a season is a special.
        const se = f.season || (f.episode > 0 ? 0 : 1);
        const ep = f.episode || 0;
        const epKey = `${se}:${ep}:${ep === 0 ? fileKey(f) : ''}`;
        let epEntry = sr.epMap.get(epKey);
        if (!epEntry) {
          epEntry = {
            key: epKey,
            episode_id: 0,
            season: se,
            episode: ep,
            name: f.episode_name || (ep > 0 ? `Episode ${ep}` : f.name),
            hasLocal: true,
            canStream: false,
            source_count: 0,
            active_stream: false,
            variants: [],
          };
          sr.epMap.set(epKey, epEntry);
        }
        epEntry.variants.push(f);
      } else {
        const mKey = f.title_id > 0 ? `${srcPrefix}movie:${f.title_id}` : `${srcPrefix}movie:${(f.title || f.name).toLowerCase()}:${f.year || 0}`;
        let mv = movieMap.get(mKey);
        if (!mv) {
          mv = {
            key: mKey,
            media_type: 'movie',
            title_id: f.title_id || 0,
            tmdb_id: f.tmdb_id || 0,
            peer_id: f.peer_id || 0,
            peer_name: f.peer_name || '',
            title: f.title || f.name,
            year: f.year || 0,
            poster_url: f.poster_url || '',
            overview: f.overview || '',
            hasLocal: true,
            canStream: false,
            source_count: 0,
            active_stream: false,
            variants: [],
          };
          movieMap.set(mKey, mv);
          if (!f.peer_id && !mv.title_id && mv.title) movieTitleLookup.set(mv.title.toLowerCase(), mKey);
        }
        if (!mv.poster_url && f.poster_url) mv.poster_url = f.poster_url;
        if (!mv.overview && f.overview) mv.overview = f.overview;
        mv.variants.push(f);
      }
    }

    // Only files the library could not identify are matched by name. Their year can be one off; a remake is further away.
    const cardByName = (lookup, cards, od) => {
      const key = lookup.get((od.title || '').toLowerCase());
      const card = key ? cards.get(key) : null;
      if (!card || card.title_id) return '';
      return !card.year || !od.year || Math.abs(card.year - od.year) <= 1 ? key : '';
    };

    // Merge Library-bound On-Demand Streaming movies and TV episodes when viewing local/all sources.
    if (canStreamOnDemand && (activeSource === 'all' || activeSource === 'local')) {
      for (const od of onDemandCatalog) {
        if (od.media_type === 'tv') {
          const idKey = `local:tv:${od.title_id}`;
          const existingKey = tvMap.has(idKey) ? idKey : (cardByName(tvTitleLookup, tvMap, od) || idKey);
          let sr = tvMap.get(existingKey);
          if (!sr) {
            sr = {
              key: idKey,
              media_type: 'tv',
              title_id: od.title_id,
              peer_id: 0,
              peer_name: '',
              title: od.title,
              year: od.year || 0,
              poster_url: od.poster_url || '',
              overview: od.overview || '',
              hasLocal: false,
              canStream: true,
              source_count: od.source_count || 0,
              active_stream: Boolean(od.active_stream),
              epMap: new Map(),
            };
            tvMap.set(idKey, sr);
          } else {
            sr.title_id = od.title_id;
            sr.canStream = true;
            sr.source_count = od.source_count || 0;
            sr.active_stream = Boolean(od.active_stream);
            if (!sr.poster_url && od.poster_url) sr.poster_url = od.poster_url;
            if (!sr.overview && od.overview) sr.overview = od.overview;
          }
          for (const odep of od.episodes || []) {
            const epKey = `${odep.season}:${odep.episode}:`;
            let epEntry = sr.epMap.get(epKey);
            if (!epEntry) {
              epEntry = {
                key: epKey,
                episode_id: odep.episode_id,
                season: odep.season,
                episode: odep.episode,
                name: odep.name || `Episode ${odep.episode}`,
                hasLocal: false,
                canStream: true,
                source_count: odep.source_count || 0,
                active_stream: Boolean(odep.active_stream),
                variants: [],
              };
              sr.epMap.set(epKey, epEntry);
            } else {
              epEntry.episode_id = odep.episode_id;
              epEntry.canStream = true;
              epEntry.source_count = odep.source_count || 0;
              epEntry.active_stream = Boolean(odep.active_stream);
              if ((!epEntry.name || epEntry.name.startsWith('Episode ')) && odep.name) {
                epEntry.name = odep.name;
              }
            }
          }
        } else if (od.media_type === 'movie') {
          const idKey = `local:movie:${od.title_id}`;
          const existingKey = movieMap.has(idKey) ? idKey : (cardByName(movieTitleLookup, movieMap, od) || idKey);
          let mv = movieMap.get(existingKey);
          if (!mv) {
            mv = {
              key: idKey,
              media_type: 'movie',
              title_id: od.title_id,
              peer_id: 0,
              peer_name: '',
              title: od.title,
              year: od.year || 0,
              poster_url: od.poster_url || '',
              overview: od.overview || '',
              hasLocal: false,
              canStream: true,
              source_count: od.source_count || 0,
              active_stream: Boolean(od.active_stream),
              variants: [],
            };
            movieMap.set(idKey, mv);
          } else {
            mv.title_id = od.title_id;
            mv.canStream = true;
            mv.source_count = od.source_count || 0;
            mv.active_stream = Boolean(od.active_stream);
            if (!mv.poster_url && od.poster_url) mv.poster_url = od.poster_url;
            if (!mv.overview && od.overview) mv.overview = od.overview;
          }
        }
      }
    }

    const movies = [...movieMap.values()]
      .map((mv) => {
        const variants = sortVariants(mv.variants);
        const primary = variants[0] || null;
        const resumeFile = variants.find((v) => v.position_s >= 30 && !v.completed) || primary;
        const deliveryKind = mv.hasLocal ? 'downloaded' : 'stream';
        return {
          ...mv,
          variants,
          primary,
          deliveryKind,
          progress: resumeFile ? progressPct(resumeFile) : 0,
          completed: variants.some((v) => v.completed),
        };
      })
      .sort((a, b) => a.title.localeCompare(b.title));

    const series = [...tvMap.values()]
      .map((sr) => {
        const episodes = [...sr.epMap.values()]
          .map((ep) => {
            const variants = sortVariants(ep.variants);
            const primary = variants[0] || null;
            const resumeFile = variants.find((v) => v.position_s >= 30 && !v.completed) || primary;
            return {
              ...ep,
              variants,
              primary,
              progress: resumeFile ? progressPct(resumeFile) : 0,
              completed: variants.some((v) => v.completed),
            };
          })
          .sort((a, b) => (a.season - b.season) || (a.episode - b.episode));

        const seasons = [];
        const seMap = new Map();
        let localEpisodeCount = 0;
        let streamEpisodeCount = 0;
        for (const ep of episodes) {
          if (ep.hasLocal) localEpisodeCount++;
          else if (ep.canStream) streamEpisodeCount++;
          if (!seMap.has(ep.season)) {
            const bucket = { season: ep.season, episodes: [] };
            seMap.set(ep.season, bucket);
            seasons.push(bucket);
          }
          seMap.get(ep.season).episodes.push(ep);
        }
        const deliveryKind =
          localEpisodeCount > 0 && streamEpisodeCount > 0
            ? 'hybrid'
            : localEpisodeCount > 0
              ? 'downloaded'
              : 'stream';
        return {
          key: sr.key,
          media_type: 'tv',
          title_id: sr.title_id || 0,
          tmdb_id: sr.tmdb_id || 0,
          peer_id: sr.peer_id || 0,
          peer_name: sr.peer_name || '',
          title: sr.title,
          year: sr.year,
          poster_url: sr.poster_url,
          overview: sr.overview,
          hasLocal: localEpisodeCount > 0,
          canStream: sr.canStream,
          source_count: sr.source_count || 0,
          active_stream: sr.active_stream || episodes.some((e) => e.active_stream),
          deliveryKind,
          localEpisodeCount,
          streamEpisodeCount,
          episodes,
          seasons,
          episodeCount: episodes.length,
        };
      })
      .sort((a, b) => a.title.localeCompare(b.title));

    return { movies, series };
  });

  let appliedInitialTitleKey = $state('');
  $effect(() => {
    if (loading || !initialTitleId) return;
    const targetKey = `${initialMediaType || ''}:${initialTitleId}`;
    if (appliedInitialTitleKey === targetKey) return;
    const pool = initialMediaType === 'movie'
      ? catalog.movies
      : initialMediaType === 'tv'
        ? catalog.series
        : [...catalog.movies, ...catalog.series];
    const hit = pool.find((it) => Number(it.title_id) === Number(initialTitleId));
    if (hit) {
      appliedInitialTitleKey = targetKey;
      tab = 'library';
      viewMode = 'posters';
      openTitleKey = hit.key;
      // A link to a file starts that file by itself.
      if (!initialPath && Number(initialTime) > 0 && hit.media_type === 'movie' && hit.primary) {
        void pickFile(hit.primary, Number(initialTime));
      }
    }
  });

  const hasStreamItems = $derived(
    catalog.movies.some((m) => m.deliveryKind === 'stream') ||
    catalog.series.some((s) => s.deliveryKind === 'stream' || s.deliveryKind === 'hybrid')
  );
  const hasDownloadedItems = $derived(
    catalog.movies.some((m) => m.deliveryKind === 'downloaded') ||
    catalog.series.some((s) => s.deliveryKind === 'downloaded' || s.deliveryKind === 'hybrid')
  );

  const filteredCards = $derived.by(() => {
    const q = searchQuery.trim().toLowerCase();
    let list = [];
    if (mediaFilter === 'all' || mediaFilter === 'movie') list = list.concat(catalog.movies);
    if (mediaFilter === 'all' || mediaFilter === 'tv') list = list.concat(catalog.series);
    if (deliveryFilter === 'downloaded') {
      list = list.filter((it) => it.deliveryKind === 'downloaded' || it.deliveryKind === 'hybrid');
    } else if (deliveryFilter === 'stream') {
      list = list.filter((it) => it.deliveryKind === 'stream' || it.deliveryKind === 'hybrid');
    }
    if (q) {
      list = list.filter((it) =>
        it.title.toLowerCase().includes(q) ||
        (it.episodes || []).some((e) => e.name.toLowerCase().includes(q))
      );
    }
    return list;
  });

  // Big libraries render the grid in steps as the user scrolls, so the page stays quick.
  const WATCH_STEP = 120;
  let shownLimit = $state(WATCH_STEP);
  let moreSentinel = $state(null);
  $effect(() => {
    void searchQuery; void mediaFilter; void deliveryFilter; void viewMode; void showSamples;
    shownLimit = WATCH_STEP;
  });
  $effect(() => {
    const el = moreSentinel;
    void shownLimit; void libraryTick;
    if (!el || typeof IntersectionObserver === 'undefined') return;
    const obs = new IntersectionObserver((entries) => {
      if (entries.some((e) => e.isIntersecting) && !drawnAllLoaded) shownLimit += WATCH_STEP;
    }, { rootMargin: '800px 0px' });
    obs.observe(el);
    return () => obs.disconnect();
  });
  const shownCards = $derived(filteredCards.slice(0, shownLimit));

  // Typing searches the whole library on the server, not only the pages already loaded.
  $effect(() => {
    const q = searchQuery.trim();
    if (loading || q === libraryQuery) return;
    const timer = setTimeout(() => { loadLibrary({ quiet: true }); }, 300);
    return () => clearTimeout(timer);
  });
  // Counts are a lower bound (shown with a plus) until the last page is in.
  // The file list only waits for pages that still hold files.
  const moreForView = $derived(libraryHasMore && (viewMode !== 'files' || libraryNextOffset < libraryFileTitles));
  const moreMark = $derived(moreForView && !activeSource.startsWith('peer:') ? '+' : '');
  const loadedTitleCount = $derived(catalog.movies.length + catalog.series.length);
  const allTitleCount = $derived(moreMark ? Math.max(loadedTitleCount, libraryTotal) : loadedTitleCount);
  // When everything loaded so far is drawn, fetch the next page.
  const drawnAllLoaded = $derived(viewMode === 'files' ? shownLimit >= filteredRawFiles.length : shownLimit >= filteredCards.length);
  $effect(() => {
    void libraryTick;
    if (searchQuery.trim() !== libraryQuery) return;
    if (moreForView && !loadingMore && !loading && drawnAllLoaded && !activeSource.startsWith('peer:')) {
      queueMicrotask(() => { loadMoreLibrary(); });
    }
  });

  const filteredRawFiles = $derived.by(() => {
    const q = searchQuery.trim().toLowerCase();
    return visibleFiles.filter((f) => {
      if (mediaFilter !== 'all' && (f.media_type === 'tv' ? 'tv' : 'movie') !== mediaFilter) return false;
      if (!q) return true;
      return (f.title || '').toLowerCase().includes(q) || (f.name || '').toLowerCase().includes(q) || (f.rel_path || '').toLowerCase().includes(q);
    });
  });

  const shownFiles = $derived(filteredRawFiles.slice(0, shownLimit));

  const activeTitle = $derived(
    catalog.series.find((s) => s.key === openTitleKey) ||
    catalog.movies.find((m) => m.key === openTitleKey) ||
    null
  );

  const activeTitleCanPeerDownload = $derived.by(() => {
    if (!isOwner || !activeTitle?.peer_id) return false;
    const peer = peers.find((p) => Number(p.id) === Number(activeTitle.peer_id));
    return Boolean(peer?.remote_allow_downloads);
  });

  function localDownloadURL(file) {
    if (!file?.rel_path) return '';
    return apiUrl(`/api/v1/player/download?path=${encodeURIComponent(file.rel_path)}${rootQS(file)}`);
  }

  function downloadLocalFile(file) {
    const url = localDownloadURL(file);
    if (!url || typeof document === 'undefined') return;
    const a = document.createElement('a');
    a.href = url;
    a.download = '';
    document.body.appendChild(a);
    a.click();
    a.remove();
  }

  async function downloadFromPeer(item, file) {
    const peerId = Number(file?.peer_id || item?.peer_id || 0);
    if (!isOwner || !peerId || !file?.item_id) return;
    const dlKey = fileKey(file);
    if (peerDownloads[dlKey] === 'downloading') return;
    peerDownloads = { ...peerDownloads, [dlKey]: 'downloading' };
    const mediaType = file.media_type === 'tv' || item?.media_type === 'tv' ? 'tv' : 'movie';
    try {
      const res = await fetch(`/api/v1/exchange/peers/${peerId}/download`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          item_id: file.item_id,
          media_type: mediaType,
          title: file.title || item?.title || file.name || '',
          year: Number(file.year || item?.year || 0),
          season: Number(file.season || 0),
          episode: Number(file.episode || 0),
          episode_name: file.episode_name || '',
          ext: file.ext || '',
          tmdb_id: Number(file.tmdb_id || item?.tmdb_id || 0),
          poster_url: file.poster_url || item?.poster_url || '',
          overview: file.overview || item?.overview || '',
          variant: file.variant || '',
        }),
      });
      const data = await res.json().catch(() => ({}));
      if (res.ok) {
        peerDownloads = { ...peerDownloads, [dlKey]: 'done' };
        onNotice?.(`${t('Downloaded to server:')} ${displayTitleFor(file)}`);
        await loadLibrary({ quiet: true });
      } else {
        const next = { ...peerDownloads };
        delete next[dlKey];
        peerDownloads = next;
        onNotice?.(data.detail || t('Could not download from peer server.'));
      }
    } catch {
      const next = { ...peerDownloads };
      delete next[dlKey];
      peerDownloads = next;
      onNotice?.(t('Network error downloading from peer server.'));
    }
  }

  // Sibling versions of the currently playing video (e.g. Original MKV vs Optimized AV1 MP4).
  const selectedSiblings = $derived.by(() => {
    if (!selected) return [];
    if (selected.media_type === 'tv') {
      const sr = catalog.series.find((s) =>
        s.episodes.some((e) => e.variants.some((v) => sameFile(v, selected)))
      );
      const ep = sr?.episodes.find((e) => e.variants.some((v) => sameFile(v, selected)));
      return ep ? ep.variants : [selected];
    }
    const mv = catalog.movies.find((m) => m.variants.some((v) => sameFile(v, selected)));
    return mv ? mv.variants : [selected];
  });

  const nextEpisodeItem = $derived.by(() => {
    let sr = null;
    let idx = -1;
    if (selected && selected.media_type === 'tv') {
      sr = catalog.series.find((s) =>
        s.episodes.some((e) => e.variants.some((v) => sameFile(v, selected)))
      );
      idx = sr ? sr.episodes.findIndex((e) => e.variants.some((v) => sameFile(v, selected))) : -1;
    } else if (onDemandTarget && onDemandTarget.mediaType === 'tv') {
      sr = catalog.series.find((s) => Number(s.title_id) === Number(onDemandTarget.titleId));
      idx = sr ? sr.episodes.findIndex((e) => Number(e.episode_id) === Number(onDemandTarget.episodeId)) : -1;
    }
    if (!sr || idx < 0) return null;
    for (let i = idx + 1; i < sr.episodes.length; i++) {
      const ep = sr.episodes[i];
      if (ep.primary) {
        return { kind: 'file', file: ep.primary, title: displayTitleFor(ep.primary) };
      }
      if (canStreamOnDemand && ep.canStream) {
        const code = `S${pad2(ep.season)}E${pad2(ep.episode)}`;
        return {
          kind: 'stream',
          series: sr,
          episode: ep,
          title: ep.name ? `${sr.title} · ${code} — ${ep.name}` : `${sr.title} · ${code}`,
        };
      }
    }
    return null;
  });

  function playNextEpisode() {
    noteUserInteraction();
    const next = nextEpisodeItem;
    if (!next) return;
    if (next.kind === 'file') {
      pickFile(next.file);
    } else if (next.kind === 'stream') {
      openOnDemandEpisode(next.series, next.episode);
    }
  }

  function continueWatching() {
    noteUserInteraction();
    stillWatchingPrompt = null;
    if (!videoEl?.ended) {
      videoEl?.play?.().catch(() => {});
    } else if (activeShuffleChannel) {
      void advanceShuffleProgram();
    } else {
      playNextEpisode();
    }
  }

  function resolvePlayableProgramFile(prog) {
    if (!prog) return null;
    if (prog.rel_path) {
      const existing = combinedFiles.find(
        (f) => f.rel_path === prog.rel_path && (!prog.root_id || (f.root_id || '') === prog.root_id)
      );
      if (existing) return existing;
      return {
        rel_path: prog.rel_path,
        root_id: prog.root_id || '',
        media_type: prog.media_type === 'tv' ? 'tv' : 'movie',
        title_id: Number(prog.title_id) || 0,
        episode_id: Number(prog.episode_id) || 0,
        tmdb_id: Number(prog.tmdb_id) || 0,
        title: prog.title || prog.name || t('Untitled'),
        name: prog.title || prog.name || t('Untitled'),
        episode_name: prog.episode_name || '',
        season: Number(prog.season) || 0,
        episode: Number(prog.episode) || 0,
        year: Number(prog.year) || 0,
        poster_url: prog.poster_url || '',
        overview: prog.overview || '',
        duration_s: Number(prog.duration_s) || 0,
        ext: prog.ext || (prog.rel_path.split('.').pop() || 'mp4'),
        size_bytes: Number(prog.size_bytes) || 0,
        subtitles: Array.isArray(prog.subtitles) ? prog.subtitles : [],
      };
    }
    if (Number(prog.title_id) > 0) {
      if (prog.media_type === 'tv') {
        const sr = catalog.series.find((s) => Number(s.title_id) === Number(prog.title_id));
        const ep = sr?.episodes?.find(
          (e) =>
            (Number(prog.episode_id) > 0 && Number(e.episode_id) === Number(prog.episode_id)) ||
            (Number(prog.episode) > 0 && e.season === (Number(prog.season) || 0) && e.episode === Number(prog.episode))
        ) || sr?.episodes?.find((e) => e.season > 0) || sr?.episodes?.[0];
        if (ep?.primary) return ep.primary;
      } else {
        const mv = catalog.movies.find((m) => Number(m.title_id) === Number(prog.title_id));
        if (mv?.primary) return mv.primary;
      }
    }
    return null;
  }

  // startSec null means the viewer's saved place, 0 the very beginning.
  async function launchProgramOrPick(prog, startSec = null, { keepShuffleChannel = false } = {}) {
    if (!prog) return;
    if (!keepShuffleChannel) activeShuffleChannel = null;
    miniDocked = false;
    tab = 'library';
    const localHit = resolvePlayableProgramFile(prog);
    if (localHit) {
      const at = startSec === null ? null : Math.max(0, Math.floor(Number(startSec) || 0));
      await pickFile(localHit, at, { live: keepShuffleChannel });
      return;
    }
    if (Number(prog.title_id) > 0) {
      if (selected) await closePlayer();
      const code = prog.media_type === 'tv' && prog.season > 0 && prog.episode > 0
        ? `S${pad2(prog.season)}E${pad2(prog.episode)}`
        : '';
      onDemandTarget = {
        mediaType: prog.media_type === 'tv' ? 'tv' : 'movie',
        titleId: Number(prog.title_id),
        episodeId: Number(prog.episode_id) || 0,
        titleName: code
          ? (prog.episode_name ? `${prog.title} · ${code} — ${prog.episode_name}` : `${prog.title} · ${code}`)
          : (prog.year ? `${prog.title} (${prog.year})` : prog.title),
      };
    }
  }

  function handleShuffleTuneIn(channel, program, startSec = 0, upNextList = []) {
    noteUserInteraction();
    activeShuffleChannel = {
      ...channel,
      now_playing: program,
      up_next: Array.isArray(upNextList) ? upNextList : (channel.up_next || []),
    };
    void launchProgramOrPick(program, startSec, { keepShuffleChannel: true });
  }

  function stepActiveShuffleChannel(delta) {
    if (!activeShuffleChannel || shuffleChannels.length < 2) return;
    noteUserInteraction();
    const idx = Math.max(0, shuffleChannels.findIndex((c) => c.id === activeShuffleChannel.id));
    const nextCh = shuffleChannels[(idx + delta + shuffleChannels.length) % shuffleChannels.length];
    if (nextCh?.now_playing) {
      handleShuffleTuneIn(nextCh, nextCh.now_playing, Number(nextCh.offset_sec) || 0, nextCh.up_next);
    }
  }

  async function advanceShuffleProgram({ fromAutoEnd = false } = {}) {
    const ch = activeShuffleChannel;
    if (!ch) return false;
    if (!fromAutoEnd) noteUserInteraction();
    let queue = Array.isArray(ch.up_next) ? [...ch.up_next] : [];
    if (queue.length <= 2) {
      fetch('/api/v1/player/shuffle-tv')
        .then((r) => (r.ok ? r.json() : null))
        .then((d) => {
          const fresh = (d?.channels || []).find((c) => String(c.id || c.slug) === ch.id);
          if (fresh && Array.isArray(fresh.up_next) && activeShuffleChannel?.id === ch.id) {
            activeShuffleChannel = { ...activeShuffleChannel, up_next: fresh.up_next };
          }
        })
        .catch(() => {});
    }
    if (queue.length === 0 && ch.now_playing) {
      queue = [ch.now_playing];
    }
    if (queue.length === 0) return false;
    const [nextProg, ...rest] = queue;
    const rotated = ch.now_playing ? [...rest, { ...ch.now_playing, offset_sec: 0 }] : rest;
    activeShuffleChannel = {
      ...ch,
      now_playing: nextProg,
      up_next: rotated,
    };
    await launchProgramOrPick(nextProg, 0, { keepShuffleChannel: true });
    return true;
  }

  async function handlePlaybackEnded() {
    void saveProgressNow();
    if (stopAfterEpisode) {
      stopAfterEpisode = false;
      try { videoEl?.pause?.(); } catch {}
      stillWatchingPrompt = { reason: 'episode_end' };
      return;
    }
    const idleLimitReached =
      sleepPolicy.enabled &&
      sleepPolicy.max_idle_minutes > 0 &&
      (Date.now() - lastUserInteractionAt) >= sleepPolicy.max_idle_minutes * 60000;
    if (untouchedAutoPlays + 1 >= 3 || idleLimitReached) {
      try { videoEl?.pause?.(); } catch {}
      stillWatchingPrompt = { reason: idleLimitReached ? 'idle' : 'binge' };
      return;
    }
    if (activeShuffleChannel) {
      untouchedAutoPlays += 1;
      await advanceShuffleProgram({ fromAutoEnd: true });
      return;
    }
    if (nextEpisodeItem) {
      untouchedAutoPlays += 1;
      if (nextEpisodeItem.kind === 'file') {
        void pickFile(nextEpisodeItem.file);
      } else if (nextEpisodeItem.kind === 'stream') {
        void openOnDemandEpisode(nextEpisodeItem.series, nextEpisodeItem.episode);
      }
    }
  }

  function handlePartySyncMedia(remoteMedia) {
    if (!remoteMedia) return;
    void launchProgramOrPick(remoteMedia, Number(remoteMedia.position_sec) || 0, { keepShuffleChannel: false });
  }

  const currentPartyMedia = $derived.by(() => {
    if (selected) {
      return {
        mediaType: selected.media_type === 'tv' ? 'tv' : 'movie',
        titleId: selected.title_id || 0,
        episodeId: selected.episode_id || 0,
        relPath: selected.rel_path || '',
        rootId: selected.root_id || '',
        title: displayTitleFor(selected),
        posterUrl: selected.poster_url || '',
      };
    }
    if (onDemandTarget) {
      return {
        mediaType: onDemandTarget.mediaType,
        titleId: onDemandTarget.titleId,
        episodeId: onDemandTarget.episodeId,
        relPath: '',
        rootId: '',
        title: onDemandTarget.titleName,
        posterUrl: '',
      };
    }
    return null;
  });

  async function openOnDemandMovie(item) {
    if (!item || !item.title_id) return;
    if (selected) await closePlayer();
    onDemandTarget = {
      mediaType: 'movie',
      titleId: item.title_id,
      episodeId: 0,
      titleName: item.year ? `${item.title} (${item.year})` : item.title,
    };
    if (typeof window !== 'undefined') {
      window.scrollTo({ top: 0, behavior: scrollMotion() });
    }
  }

  async function openOnDemandEpisode(sr, ep) {
    if (!sr || !sr.title_id || !ep) return;
    if (selected) await closePlayer();
    const code = `S${pad2(ep.season)}E${pad2(ep.episode)}`;
    onDemandTarget = {
      mediaType: 'tv',
      titleId: sr.title_id,
      episodeId: ep.episode_id || 0,
      titleName: ep.name ? `${sr.title} · ${code} — ${ep.name}` : `${sr.title} · ${code}`,
    };
    if (typeof window !== 'undefined') {
      window.scrollTo({ top: 0, behavior: scrollMotion() });
    }
  }

  function openTitle(item) {
    if (!item) return;
    openTitleKey = item.key;
  }

  function displayTitleFor(f) {
    if (!f) return '';
    if (f.media_type === 'tv' && f.season > 0 && f.episode > 0) {
      const code = `S${pad2(f.season)}E${pad2(f.episode)}`;
      return f.episode_name ? `${f.title} · ${code} — ${f.episode_name}` : `${f.title} · ${code}`;
    }
    return f.year ? `${f.title || f.name} (${f.year})` : (f.title || f.name);
  }

  let cinemaRef = $state(null);

  // Native full screen shows only the video, so on a phone the party controls would be out of reach.
  function partyNeedsPage() {
    return Boolean(showWatchPartyBar || partyRoom) && window.matchMedia?.('(max-width: 820px)').matches === true;
  }

  function requestAutoFullscreen() {
    if (!autoFullscreen || castSession || partyNeedsPage()) return;
    cinemaRef?.enterFullscreen?.();
  }

  async function closePlayer() {
    miniDocked = false;
    activeShuffleChannel = null;
    await cinemaRef?.exitFullscreen?.();
    if (selected) {
      await saveProgressNow();
      videoEl?.pause?.();
    }
    pickSeq++;
    playReqSeq++;
    stopActiveHLSSession();
    liveStreamURL = '';
    liveStartSec = 0;
    liveDurationSec = 0;
    playbackReady = false;
    playbackMode = '';
    playbackBadge = '';
    playbackReason = '';
    qualityOptions = [];
    audioTracks = [];
    activeAudioStream = -1;
    chosenAudioStream = null;
    transcodingBusy = false;
    selected = null;
    playbackError = '';
    castSession = null;
    castStatus = '';
  }

  async function loadPeerCatalog(peerId, refresh = false) {
    peerLoadingMap = { ...peerLoadingMap, [peerId]: true };
    try {
      const res = await fetch(`/api/v1/exchange/peers/${peerId}/catalog${refresh ? '?refresh=1' : ''}`);
      if (res.ok) {
        const d = await res.json();
        peerFilesMap = { ...peerFilesMap, [peerId]: d.files || [] };
      } else {
        peerFilesMap = { ...peerFilesMap, [peerId]: [] };
      }
    } catch {
      peerFilesMap = { ...peerFilesMap, [peerId]: [] };
    } finally {
      peerLoadingMap = { ...peerLoadingMap, [peerId]: false };
    }
  }

  async function loadExchangePeers(refreshCatalogs = false) {
    if (!isOwner) return;
    try {
      const res = await fetch('/api/v1/exchange/peers');
      if (!res.ok) return;
      const d = await res.json();
      peers = d.peers || [];
      const activeIds = new Set(peers.filter((p) => p.can_watch_remote).map((p) => p.id));
      for (const p of peers) {
        if (p.can_watch_remote) {
          loadPeerCatalog(p.id, refreshCatalogs);
        }
      }
      if (activeSource.startsWith('peer:')) {
        const pid = Number(activeSource.slice(5));
        if (!activeIds.has(pid)) activeSource = 'all';
      }
    } catch {}
  }

  function jumpToPeerLibrary(peer) {
    activeSource = `peer:${peer.id}`;
    tab = 'library';
    loadPeerCatalog(peer.id, true);
  }

  let appliedInitialPathKey = '';
  let libraryLoadSeq = 0;
  let libraryAbort = null;

  // The library arrives one page of titles at a time; the server searches the whole library.
  const LIBRARY_PAGE = 240;
  let libraryQuery = $state('');
  let libraryHasMore = $state(false);
  let libraryNextOffset = $state(0);
  let libraryFileTitles = $state(0);
  let loadingMore = $state(false);
  let firstPagePending = false;
  let libraryTick = $state(0);
  let libraryTotal = $state(0);

  function libraryPageURL(params) {
    const p = new URLSearchParams({ limit: String(LIBRARY_PAGE), ...params });
    return `/api/v1/player/library?${p}`;
  }

  function mergeLibraryPage(d) {
    const seenFiles = new Set(files.map((f) => `${f.root_id || ''}\n${f.rel_path}`));
    const moreFiles = (d.files || []).filter((f) => !seenFiles.has(`${f.root_id || ''}\n${f.rel_path}`));
    if (moreFiles.length) files = files.concat(moreFiles);
    const seenTitles = new Set(onDemandCatalog.map((o) => o.title_id));
    const moreTitles = (Array.isArray(d.ondemand_catalog) ? d.ondemand_catalog : []).filter((o) => !seenTitles.has(o.title_id));
    if (moreTitles.length) onDemandCatalog = onDemandCatalog.concat(moreTitles);
  }

  // Brings in one title or file a link points at when it is not on the pages loaded so far.
  async function loadLibraryExtra(params, mySeq) {
    try {
      const res = await fetch(libraryPageURL(params), { signal: libraryAbort?.signal });
      if (!res.ok || mySeq !== libraryLoadSeq) return;
      const d = await res.json();
      if (mySeq !== libraryLoadSeq) return;
      mergeLibraryPage(d);
    } catch {}
  }

  async function loadMoreLibrary() {
    if (!libraryHasMore || loadingMore || loading || firstPagePending) return;
    const mySeq = libraryLoadSeq;
    loadingMore = true;
    try {
      const params = { offset: String(libraryNextOffset) };
      if (libraryQuery) params.q = libraryQuery;
      const res = await fetch(libraryPageURL(params), { signal: libraryAbort?.signal });
      if (mySeq !== libraryLoadSeq) return;
      if (res.status === 429) {
        // The server is still busy with earlier listings, so the same page is asked for again after a while.
        for (let i = 0; i < 10 && mySeq === libraryLoadSeq; i++) await new Promise((r) => setTimeout(r, 500));
        return;
      }
      if (!res.ok) {
        libraryHasMore = false;
        return;
      }
      const d = await res.json();
      if (mySeq !== libraryLoadSeq) return;
      mergeLibraryPage(d);
      libraryNextOffset += LIBRARY_PAGE;
      libraryHasMore = Boolean(d.has_more);
      libraryTick += 1;
    } catch {
      if (mySeq === libraryLoadSeq) libraryHasMore = false;
    } finally {
      loadingMore = false;
    }
  }

  // quiet keeps the page (and the search box being typed in) on screen while the answer loads.
  async function loadLibrary(opts) {
    const mySeq = ++libraryLoadSeq;
    libraryAbort?.abort();
    libraryAbort = new AbortController();
    const q = searchQuery.trim();
    if (opts?.quiet !== true) loading = true;
    firstPagePending = true;
    libraryQuery = q;
    loadError = '';
    try {
      const res = await fetch(libraryPageURL(q ? { q } : {}), { signal: libraryAbort.signal });
      if (mySeq !== libraryLoadSeq) return;
      if (res.ok) {
        const d = await res.json();
        if (mySeq !== libraryLoadSeq) return;
        mediaDir = d.media_dir || '';
        rootLabels = d.root_labels || {};
        files = d.files || [];
        onDemandCatalog = Array.isArray(d.ondemand_catalog) ? d.ondemand_catalog : [];
        libraryNextOffset = LIBRARY_PAGE;
        libraryHasMore = Boolean(d.has_more);
        libraryFileTitles = Number(d.files_titles_total) || 0;
        libraryTotal = Math.max(libraryFileTitles, Number(d.ondemand_total) || 0);
        deliveryMode = d.delivery_mode || 'both';
        canStreamOnDemand = Boolean(d.can_stream_ondemand);
        canDownload = Boolean(d.can_download);
        const pathKey = initialPath ? `${initialRootId || ''}:${initialPath}` : '';
        if (pathKey && pathKey !== appliedInitialPathKey && !files.some((f) => f.rel_path === initialPath)) {
          await loadLibraryExtra({ q: String(initialPath).split('/').pop() || '' }, mySeq);
          if (mySeq !== libraryLoadSeq) return;
        }
        const wantTitle = Number(initialTitleId) || 0;
        if (wantTitle > 0 && appliedInitialTitleKey !== `${initialMediaType || ''}:${initialTitleId}` &&
            !files.some((f) => Number(f.title_id) === wantTitle) && !onDemandCatalog.some((o) => Number(o.title_id) === wantTitle)) {
          await loadLibraryExtra({ title_id: String(wantTitle) }, mySeq);
          if (mySeq !== libraryLoadSeq) return;
        }
        if (pathKey && pathKey !== appliedInitialPathKey) {
          const hit = selectInitialPlayerFile(files, initialPath, initialRootId);
          if (hit) {
            appliedInitialPathKey = pathKey;
            await pickFile(hit, Number(initialTime) || null, { live: initialLiveChannel });
          }
        }
      } else {
        const d = await res.json().catch(() => ({}));
        if (mySeq !== libraryLoadSeq) return;
        loadError = d.detail || `${t('Unable to scan Media Library')} (HTTP ${res.status}).`;
      }
    } catch {
      if (mySeq !== libraryLoadSeq) return;
      loadError = t('Network error loading playable media library.');
    } finally {
      if (mySeq === libraryLoadSeq) {
        loading = false;
        firstPagePending = false;
        libraryTick += 1;
      }
    }
  }

  // Picking a title from the library leaves the Shuffle TV channel.
  function playFromLibrary(f) {
    activeShuffleChannel = null;
    return pickFile(f);
  }

  let pickSeq = 0;
  let onLiveChannel = false; // a channel joins a title part-way, so the viewer's own saved place stays as it is
  // explicitSeek null means the viewer's saved place, 0 the very beginning.
  async function pickFile(f, explicitSeek = null, { live = false } = {}) {
    const seq = ++pickSeq;
    onDemandTarget = null;
    if (selected && !sameFile(selected, f)) void saveProgressNow();
    if (seq !== pickSeq) return;
    onLiveChannel = live;
    stopActiveHLSSession();
    liveStreamURL = '';
    liveStartSec = 0;
    liveDurationSec = 0;
    playbackReady = false;
    playbackMode = '';
    playbackBadge = '';
    playbackReason = '';
    qualityOptions = [];
    audioTracks = [];
    activeAudioStream = -1;
    chosenAudioStream = null;
    playbackQuality = 'auto';
    fallbackTriedFor = '';
    playbackError = '';
    castSession = null;
    castStatus = '';
    showIssueForm = false;
    issueFeedback = '';
    skipMarkers = null;
    playTimeSec = 0;
    selected = f;
    embeddedTracks = [];
    activeSub = '';
    subOffsetMs = 0;
    pendingSeek = explicitSeek ?? 0;
    void loadShowPrefsFor(f);
    if (typeof window !== 'undefined' && !miniDocked) {
      window.scrollTo({ top: 0, behavior: scrollMotion() });
    }
    // Enter fullscreen immediately within the Play click gesture (before any network await).
    await tick();
    if (videoEl) {
      if (f.peer_id || !f.rel_path) {
        videoEl.play?.().catch(() => {});
      }
      if (!miniDocked) requestAutoFullscreen();
    }
    // Resolve saved resume position before starting live/HLS playback so server-side streams
    // start directly at the saved timestamp instead of from 0.
    let initialSeek = explicitSeek ?? 0;
    if (explicitSeek === null && !f.peer_id && f.rel_path) {
      const target = f;
      try {
        const res = await fetch(`/api/v1/player/progress?path=${encodeURIComponent(f.rel_path)}${rootQS(f)}`);
        if (res.ok && sameFile(selected, target)) {
          const p = await res.json();
          if (!p.completed && p.position_s >= 30) {
            initialSeek = Math.floor(p.position_s);
            if (!liveStreamURL) {
              if (videoEl && Number.isFinite(videoEl.duration) && p.position_s < videoEl.duration - 5) {
                videoEl.currentTime = p.position_s;
                pendingSeek = 0;
              } else {
                pendingSeek = p.position_s;
              }
            }
          }
        }
      } catch {}
    }
    if (!sameFile(selected, f)) return;
    if (!f.peer_id && f.rel_path) {
      startLivePlaybackFor(f, { quality: 'auto', startS: initialSeek });
    }
    if (!f.peer_id && f.rel_path) {
      const target = f;
      fetch(`/api/v1/player/tracks?path=${encodeURIComponent(f.rel_path)}${rootQS(f)}`)
        .then((r) => (r.ok ? r.json() : null))
        .then((d) => {
          if (sameFile(selected, target) && d?.tracks?.length) {
            embeddedTracks = d.tracks;
            const remembered = pickRememberedSub(rememberedShowPrefs, target.subtitles || [], d.tracks);
            if (remembered !== null) {
              activeSub = remembered;
            } else if (!activeSub) {
              // Only the lines a film marks as needed by everyone (signs, foreign speech) show unasked.
              const needed = d.tracks.find((tr) => tr.forced && tr.default);
              if (needed) activeSub = `emb:${needed.index}`;
            }
          }
        })
        .catch(() => {});
    }
    if (!f.peer_id && f.rel_path) {
      const mTarget = f;
      fetch(`/api/v1/player/markers?path=${encodeURIComponent(f.rel_path)}${rootQS(f)}`)
        .then((r) => (r.ok ? r.json() : null))
        .then((d) => {
          if (!sameFile(selected, mTarget) || !d) return;
          const introStart = Number(d.intro?.start_s ?? d.intro_start_s ?? 0);
          const introEnd = Number(d.intro?.end_s ?? d.intro_end_s ?? 0);
          const creditsStart = Number(d.credits?.start_s ?? d.credits_start_s ?? 0);
          const creditsEnd = Number(d.credits?.end_s ?? d.credits_end_s ?? 0);
          if (introEnd > introStart || creditsEnd > creditsStart) {
            skipMarkers = {
              intro_start_s: introStart,
              intro_end_s: introEnd,
              credits_start_s: creditsStart,
              credits_end_s: creditsEnd,
              source: d.source || '',
            };
          }
        })
        .catch(() => {});
    }
    if (explicitSeek === null && f.peer_id) {
      const target = f;
      try {
        const res = await fetch(`/api/v1/player/progress?path=${encodeURIComponent(f.rel_path)}${rootQS(f)}`);
        if (res.ok && sameFile(selected, target)) {
          const p = await res.json();
          if (!p.completed && p.position_s >= 30) {
            if (videoEl && Number.isFinite(videoEl.duration) && p.position_s < videoEl.duration - 5) {
              videoEl.currentTime = p.position_s;
              pendingSeek = 0;
            } else {
              pendingSeek = p.position_s;
            }
          }
        }
      } catch {}
    }
  }

  let skipMarkers = $state(null);
  let playTimeSec = $state(0);
  const activeSkipPrompt = $derived.by(() => {
    const m = skipMarkers;
    if (!m) return null;
    if (m.intro_end_s > m.intro_start_s && playTimeSec >= m.intro_start_s && playTimeSec < m.intro_end_s - 1) {
      return { kind: 'intro', label: 'Skip Intro', target: m.intro_end_s };
    }
    if (m.credits_end_s > m.credits_start_s && playTimeSec >= m.credits_start_s && playTimeSec < m.credits_end_s - 1) {
      return { kind: 'credits', label: 'Skip Credits', target: m.credits_end_s };
    }
    return null;
  });

  function jumpSkipMarker() {
    if (!videoEl || !activeSkipPrompt) return;
    const target = activeSkipPrompt.target;
    playTimeSec = target;
    if (liveStreamURL && !castSession && selected && !selected.peer_id) {
      startLivePlaybackFor(selected, { quality: playbackQuality, startS: target, forceTranscode: fallbackTriedFor === fileKey(selected) });
      return;
    }
    videoEl.currentTime = castSession ? target - streamStartSec() : target;
  }

  function onMetaLoaded() {
    if (videoEl && liveStreamURL && !castSession && liveLeadSec > 0) {
      if (liveLeadSec < videoEl.duration) videoEl.currentTime = liveLeadSec;
      liveLeadSec = 0;
    }
    if (videoEl && pendingSeek > 0 && Number.isFinite(videoEl.duration) && pendingSeek < videoEl.duration - 5) {
      videoEl.currentTime = pendingSeek;
    }
    pendingSeek = 0;
  }

  function onTimeUpdate() {
    if (!videoEl || !selected) return;
    playTimeSec = streamStartSec() + (videoEl.currentTime || 0);
    if (Date.now() - lastSavedAt >= 15000) {
      saveProgressNow();
    }
  }

  async function saveProgressNow() {
    if (!videoEl || !selected) return;
    const pos = streamStartSec() + (videoEl.currentTime || 0);
    const rawDur = Number.isFinite(videoEl.duration) && videoEl.duration > 0 ? videoEl.duration : 0;
    const knownDur = liveDurationSec || Number(selected.duration_s || 0);
    // A live stream only reports the part made so far, so its own length is never the film's.
    const dur = liveStreamURL || castSession?.remuxed ? (knownDur || rawDur) : (rawDur || knownDur);
    if (pos < 5 || dur <= 0) return;
    lastSavedAt = Date.now();
    const playMode = typeof playbackMode !== 'undefined'
      ? (selected?.peer_id ? 'peer' : (playbackMode || 'direct_play'))
      : 'direct_play';
    try {
      const res = await fetch('/api/v1/player/progress', {
        method: 'PUT',
        headers: { 'Content-Type': 'application/json' },
        keepalive: true, // still sent when the tab is closing
        body: JSON.stringify({
          path: selected.rel_path,
          root_id: selected.root_id || '',
          position_s: pos,
          duration_s: dur,
          play_mode: playMode,
          paused: !!(videoEl && videoEl.paused),
          live_channel: onLiveChannel,
        }),
      });
      if (res.status === 403 && typeof handleStreamTerminatedResponse !== 'undefined') {
        void handleStreamTerminatedResponse(res);
        return;
      }
      if (res.ok) onProgressSaved?.();
    } catch {}
  }

  let sleepTickTimer = null;
  let unsubTerminatedEvents = null;

  onMount(() => {
    void loadPreferencesAndPolicy();
    loadLibrary();
    if (isOwner) loadExchangePeers(false);
    const startTab = initialTab || (typeof window !== 'undefined' ? (new URLSearchParams(window.location.search).get('tab') || '') : '');
    if (startTab && !initialPath) setTab(startTab);

    sleepTickTimer = setInterval(() => {
      const now = Date.now();
      if (sleepEndsAtMs > 0) {
        const rem = Math.max(0, Math.ceil((sleepEndsAtMs - now) / 1000));
        sleepRemainingSec = rem;
        if (rem <= 0) {
          sleepEndsAtMs = 0;
          sleepTimerMinutes = 0;
          try { videoEl?.pause?.(); } catch {}
          if (selected || onDemandTarget) {
            stillWatchingPrompt = { reason: 'sleep' };
          }
        }
      }
      if (
        (selected || onDemandTarget) &&
        !stillWatchingPrompt &&
        videoEl &&
        !videoEl.paused &&
        sleepPolicy.enabled &&
        sleepPolicy.max_idle_minutes > 0 &&
        now - lastUserInteractionAt >= sleepPolicy.max_idle_minutes * 60000
      ) {
        try { videoEl.pause(); } catch {}
        stillWatchingPrompt = { reason: 'idle' };
      }
    }, 1000);

    unsubTerminatedEvents = subscribeEvents(['message', 'player.stream_terminated'], (msg) => {
      if (!selected && !onDemandTarget) return;
      let payload = null;
      try { payload = JSON.parse(msg.data); } catch { return; }
      const evType = String(payload?.type || msg.type || '');
      if (evType !== 'player.stream_terminated') return;
      const data = payload?.data && typeof payload.data === 'object' ? payload.data : payload;
      const sid = String(data?.stream_id || data?.session_id || '');
      const matchesHls = Boolean(activeHLSSessionId && sid && sid.includes(activeHLSSessionId));
      const matchesPath = Boolean(selected?.rel_path && data?.rel_path && String(data.rel_path) === selected.rel_path);
      const myUid = Number(session.user?.id || 0);
      const evUid = Number(data?.user_id || 0);
      const matchesUser = myUid > 0 && evUid === myUid && (!data?.rel_path || !selected?.rel_path || matchesPath);
      if (matchesHls || matchesUser || (!evUid && !sid && matchesPath)) {
        void handleStreamTerminatedByOwner(data?.message || data?.reason || '');
      }
    });

    const onUnload = () => {
      void saveProgressNow();
      stopActiveHLSSession(true);
    };
    const onHidden = () => {
      if (document.visibilityState === 'hidden') void saveProgressNow();
    };
    window.addEventListener('pagehide', onUnload);
    document.addEventListener('visibilitychange', onHidden);
    return () => {
      window.removeEventListener('pagehide', onUnload);
      document.removeEventListener('visibilitychange', onHidden);
      if (sleepTickTimer) {
        clearInterval(sleepTickTimer);
        sleepTickTimer = null;
      }
      unsubTerminatedEvents?.();
      unsubTerminatedEvents = null;
    };
  });
  onDestroy(() => {
    pickSeq++;
    libraryLoadSeq++;
    libraryAbort?.abort();
    playReqSeq++;
    if (sleepTickTimer) {
      clearInterval(sleepTickTimer);
      sleepTickTimer = null;
    }
    unsubTerminatedEvents?.();
    unsubTerminatedEvents = null;
    saveProgressNow();
    selected = null;
    stopActiveHLSSession(true);
  });
</script>

<!-- A click or key anywhere on the page, such as picking a title, shows that somebody is there. -->
<svelte:window onpointerdown={noteUserInteraction} onkeydown={noteUserInteraction} />

<AppShell
  name={t('Watch')}
  icon={Play}
  accent="129, 140, 248"
  menu={watchMenu({ isOwner, allowDevices, titleCount: allTitleCount, peerCount: watchablePeers.length })}
  active={tab}
  title={tab === 'shuffle-tv' ? t('Shuffle TV') : (tab === 'stats' && !isOwner ? t('My Activity') : '')}
  onSelect={setTab}
  {onBack}
>
  {#snippet toolbar()}
    <div class="pl-header-nav" role="group" aria-label={t('Watch modes')}>
      <button
        type="button"
        class="pl-mode-pill"
        class:active={tab === 'library'}
        aria-pressed={tab === 'library'}
        onclick={() => setTab('library')}
      >
        <Film size={13} />
        <span>{t('Library')}</span>
      </button>

      <button
        type="button"
        class="pl-mode-pill"
        class:active={tab === 'shuffle-tv'}
        aria-pressed={tab === 'shuffle-tv'}
        onclick={() => setTab('shuffle-tv')}
      >
        <Radio size={13} />
        <span>{t('Shuffle TV')}</span>
      </button>

      <button
        type="button"
        class="pl-mode-pill"
        class:active={showPickTonight}
        aria-pressed={showPickTonight}
        onclick={() => { showPickTonight = true; }}
      >
        <Sparkles size={13} />
        <span>{t('Pick Tonight')}</span>
      </button>

      <button
        type="button"
        class="pl-mode-pill"
        class:active={showWatchPartyBar || Boolean(partyRoom)}
        aria-pressed={showWatchPartyBar || Boolean(partyRoom)}
        onclick={() => {
          showWatchPartyBar = !showWatchPartyBar;
          if (showWatchPartyBar && tab !== 'library') void setTab('library');
        }}
      >
        <Users size={13} />
        <span>{t('Watch Party')}</span>
        {#if partyRoom?.code}
          <span class="pl-party-dot"></span>
        {/if}
      </button>

      <button
        type="button"
        class="pl-mode-pill"
        class:active={tab === 'stats'}
        aria-pressed={tab === 'stats'}
        onclick={() => setTab('stats')}
      >
        <Activity size={13} />
        <span>{isOwner ? t('Statistics') : t('My Activity')}</span>
      </button>
    </div>

    <button
      type="button"
      class="pl-guest-act-pill"
      class:active={showSpeedTest}
      aria-pressed={showSpeedTest}
      onclick={() => {
        if (showSpeedTest && !speedTestRunning) showSpeedTest = false;
        else void runConnectionSpeedTest();
      }}
      title={t('Test streaming speed to your server')}
    >
      <Gauge size={13} />
      <span class="pl-hide-sm">{t('Test Connection')}</span>
    </button>

    {#if tab === 'library'}
      <WatchToolbar {isOwner} {loading} onRescan={() => { loadLibrary(); if (isOwner) loadExchangePeers(true); }} {onOpenRoots} />
    {/if}
  {/snippet}

  <div class="pl-body">
  {#if showSpeedTest}
    <section class="v-card pl-speed-card" role="status">
      <div class="pl-speed-left">
        <span class="pl-speed-ic"><Gauge size={16} /></span>
        <div>
          <strong>{t('Connection Speed Self-Test')}</strong>
          {#if speedTestRunning}
            <p><Loader2 size={13} class="pl-spin-ic" /> {t('Streaming 2 MB probe from your server…')}</p>
          {:else if speedTestResult?.error}
            <p class="coral">{speedTestResult.error}</p>
          {:else if speedTestResult}
            <p>
              <span class="v-pill {speedTestResult.tier} tnum">{fmtNum(speedTestResult.mbps, 1)} Mbps</span>
              <span class="v-pill slate tnum">{speedTestResult.ttfbMs} ms TTFB</span>
              <span>— {speedTestResult.guidance}</span>
            </p>
          {/if}
        </div>
      </div>
      <div class="pl-speed-acts">
        <button type="button" class="v-btn-ghost sm-p" disabled={speedTestRunning} onclick={runConnectionSpeedTest}>
          {speedTestRunning ? t('Testing…') : t('Retest')}
        </button>
        <button type="button" class="v-btn-ghost sm-p" aria-label={t('Close speed test')} onclick={() => { showSpeedTest = false; }}>
          <X size={14} />
        </button>
      </div>
    </section>
  {/if}

  {#if showWatchPartyBar || partyRoom}
    <div
      class="pl-party"
      class:over-player={tab === 'library' && Boolean((selected && !miniDocked) || onDemandTarget)}
      class:open={partySheetOpen}
      class:below-error={Boolean(playbackError)}
    >
      <button
        type="button"
        class="pl-party-toggle"
        aria-expanded={partySheetOpen}
        onclick={() => { partySheetOpen = !partySheetOpen; }}
      >
        <Users size={15} />
        <span>{t('Watch Party')}</span>
        {#if partySheetOpen}<ChevronUp size={14} />{:else}<ChevronDown size={14} />{/if}
      </button>
      <WatchPartyBar
        {videoEl}
        currentUser={session.user}
        currentMedia={currentPartyMedia}
        timeOffset={streamStartSec()}
        onLiveSeek={selected && !selected.peer_id && liveStreamURL && !castSession ? (targetSec) => startLivePlaybackFor(selected, { quality: playbackQuality, startS: targetSec, forceTranscode: playbackMode === 'transcode' }) : null}
        onSyncMedia={handlePartySyncMedia}
        onRoomChange={(r) => { partyRoom = r; }}
        onCloseBar={!partyRoom ? () => { showWatchPartyBar = false; } : null}
        {onNotice}
      />
    </div>
  {/if}

  {#if tab === 'shuffle-tv'}
    <ShuffleTvPanel
      activeChannelId={activeShuffleChannel?.id || ''}
      {hideSpoilers}
      onLineupLoaded={(list) => { shuffleChannels = list; }}
      onTuneIn={handleShuffleTuneIn}
      {onNotice}
    />
  {:else if tab === 'exchange' && isOwner}
    <LibraryExchangeView onWatchPeer={jumpToPeerLibrary} onPeersChanged={() => loadExchangePeers(true)} />
  {:else if tab === 'devices' && allowDevices}
    <ConnectDevicesView />
  {:else if tab === 'stats'}
    <WatchStatsPanel
      {isOwner}
      {onNotice}
      onBackToLibrary={!isOwner ? () => setTab('library') : null}
    />
  {:else if tab === 'settings' && isOwner}
    <WatchSettingsPanel
      {autoFullscreen}
      {mediaDir}
      {convertEnabled}
      {onSettingsPatched}
      {onOpenRoots}
      {onOpenConvert}
      onOpenDevices={() => setTab('devices')}
      onRescan={() => { loadLibrary(); if (isOwner) loadExchangePeers(true); }}
      {onNotice}
    />
  {/if}

  <div class="lib-pane" hidden={tab !== 'library' && !(miniDocked && selected)}>
    {#if selected}
      <section class="v-card player-stage" class:mini-docked={miniDocked}>
        {#if miniDocked}
          <div class="pl-mini-head">
            <strong title={displayTitleFor(selected)}>{displayTitleFor(selected)}</strong>
            <div class="pl-mini-acts">
              <button
                type="button"
                class="v-btn-ghost sm-p"
                aria-label={t('Expand Player')}
                title={t('Expand Player')}
                onclick={() => { miniDocked = false; void setTab('library'); }}
              >
                <Maximize2 size={13} />
              </button>
              <button
                type="button"
                class="v-btn-ghost sm-p"
                aria-label={t('Close Mini-Player')}
                onclick={closePlayer}
              >
                <X size={13} />
              </button>
            </div>
          </div>
        {:else if activeShuffleChannel}
          <div class="pl-shuffle-tuner">
            <div class="pl-st-left">
              <span class="pl-st-live"><Radio size={12} /> {t('LIVE')} · CH {activeShuffleChannel.number}</span>
              <strong>{activeShuffleChannel.name}</strong>
              {#if activeShuffleChannel.up_next?.[0]}
                <span class="pl-st-next">{t('Up Next')}: {activeShuffleChannel.up_next[0].title}</span>
              {/if}
            </div>
            <div class="pl-st-acts">
              <button type="button" class="v-btn-ghost sm-p" disabled={shuffleChannels.length < 2} onclick={() => stepActiveShuffleChannel(-1)} title={t('Channel Down')}>
                <ChevronUp size={13} /> {t('CH')}
              </button>
              <button type="button" class="v-btn-ghost sm-p" disabled={shuffleChannels.length < 2} onclick={() => stepActiveShuffleChannel(1)} title={t('Channel Up')}>
                <ChevronDown size={13} /> {t('CH')}
              </button>
              <button type="button" class="v-btn-ghost sm-p" onclick={() => pickFile(selected, 0)} title={t('Start from Beginning')}>
                <RotateCcw size={13} /> 0:00
              </button>
              <button type="button" class="v-btn-ghost sm-p" onclick={() => advanceShuffleProgram()} title={t('Skip to Next Program')}>
                <SkipForward size={13} /> {t('Next')}
              </button>
              <button type="button" class="v-btn-ghost sm-p" onclick={() => { miniDocked = true; void setTab('shuffle-tv'); }}>
                <Tv size={13} /> {t('Guide')}
              </button>
            </div>
          </div>
        {/if}

        <CinemaPlayer
          bind:this={cinemaRef}
          bind:videoEl
          src={streamURL}
          {subURL}
          title={displayTitleFor(selected)}
          ext={selected.ext}
          sizeLabel={formatBytes(selected.size_bytes)}
          variant={selected.variant || ''}
          peerName={selected.peer_name || ''}
          {playbackBadge}
          {playbackReason}
          errorMsg={playbackError}
          {transcodingBusy}
          knownDuration={liveDurationSec}
          timeOffset={streamStartSec()}
          onLiveSeek={!selected.peer_id && liveStreamURL && !castSession ? (targetSec) => startLivePlaybackFor(selected, { quality: playbackQuality, startS: targetSec, forceTranscode: playbackMode === 'transcode' }) : null}
          {qualityOptions}
          activeQuality={playbackQuality}
          onSelectQuality={selectPlaybackQuality}
          {audioTracks}
          {activeAudioStream}
          onSelectAudio={selectAudioTrack}
          {audioTrackLabel}
          {availableSubtitles}
          {activeSub}
          onSelectSub={(v) => {
            activeSub = v;
            persistShowPrefs({ subtitle_key: v === '' ? 'off' : v });
          }}
          {subOptionValue}
          {subOptionLabel}
          {subOffsetMs}
          onChangeSubOffset={(v) => (subOffsetMs = v)}
          bind:audioBoost={playerAudioBoost}
          onChangeAudioBoost={(mode) => {
            persistShowPrefs({ audio_boost: mode });
          }}
          bind:playbackRate={playerSpeed}
          onChangeSpeed={(rate) => persistShowPrefs({ playback_speed: rate })}
          bind:subtitlePreset
          onChangeSubtitlePreset={handleSubtitlePresetChange}
          onMinimizeMini={minimizeToMiniPlayer}
          onShareScene={copySceneLink}
          sleepTimerLabel={sleepTimerBadgeLabel}
          onOpenSleepTimer={() => { showSleepPanel = !showSleepPanel; }}
          onUserInteract={noteUserInteraction}
          versions={selectedSiblings}
          activeVersionKey={fileKey(selected)}
          versionKey={fileKey}
          versionLabel={(v) => `${v.variant || 'Original'} (${v.ext.toUpperCase()} · ${formatBytes(v.size_bytes)})`}
          onSelectVersion={(v, curTime) => pickFile(v, streamStartSec() + curTime, { live: onLiveChannel })}
          nextEpisodeTitle={activeShuffleChannel?.up_next?.[0]?.title || (nextEpisodeItem ? nextEpisodeItem.title : '')}
          onNextEpisode={activeShuffleChannel ? () => advanceShuffleProgram() : (nextEpisodeItem ? playNextEpisode : null)}
          supportsAirPlay={!selected.peer_id && supportsAirPlay}
          {airPlayActive}
          {airPlayAvailable}
          supportsRemoteCast={!selected.peer_id && supportsRemoteCast}
          {remoteCastState}
          {remoteCastAvailable}
          {castBusy}
          hasCastSession={Boolean(castSession)}
          onCast={startCast}
          onStopCast={stopCast}
          canReportIssue={!selected.peer_id}
          onToggleIssueForm={() => { showIssueForm = !showIssueForm; issueFeedback = ''; }}
          onClose={closePlayer}
          {onMetaLoaded}
          {onTimeUpdate}
          onPause={saveProgressNow}
          onEnded={handlePlaybackEnded}
          skipLabel={activeSkipPrompt && !miniDocked ? t(activeSkipPrompt.label) : ''}
          onSkip={jumpSkipMarker}
          onStall={() => {
            if (!selected || selected.peer_id || !selected.rel_path) return;
            const resumeAt = Math.max(0, Math.floor(streamStartSec() + (videoEl?.currentTime || 0)));
            startLivePlaybackFor(selected, { quality: playbackQuality, startS: resumeAt, forceTranscode: true });
          }}
          onRetry={() => {
            if (!selected) return;
            playbackError = '';
            const resumeAt = Math.max(0, Math.floor(streamStartSec() + (videoEl?.currentTime || 0)));
            if (!selected.peer_id && selected.rel_path) {
              startLivePlaybackFor(selected, { quality: playbackQuality, startS: resumeAt, forceTranscode: playbackMode === 'transcode' });
            } else {
              pickFile(selected, resumeAt, { live: onLiveChannel });
            }
          }}
          onError={handleVideoError}
        />

        {#if !miniDocked}
          <div class="pl-super-strip">
            <div class="pl-super-left">
              <button
                type="button"
                class="v-btn-ghost sm-p"
                class:active={playerAudioBoost !== 'off'}
                aria-pressed={playerAudioBoost !== 'off'}
                onclick={() => {
                  const order = ['off', 'dialogue', 'night'];
                  const next = order[(order.indexOf(playerAudioBoost) + 1) % order.length];
                  playerAudioBoost = next;
                  persistShowPrefs({ audio_boost: next });
                }}
              >
                <Sparkles size={13} />
                <span>
                  {playerAudioBoost === 'night'
                    ? t('Audio: Night Mode')
                    : playerAudioBoost === 'dialogue'
                      ? t('Audio: Clear Dialogue')
                      : t('Audio Boost: Off')}
                </span>
              </button>

              <button
                type="button"
                class="v-btn-ghost sm-p"
                class:active={showSleepPanel || Boolean(sleepTimerBadgeLabel)}
                aria-expanded={showSleepPanel}
                onclick={() => { showSleepPanel = !showSleepPanel; }}
              >
                <Moon size={13} />
                <span>{t('Sleep Timer')}{#if sleepTimerBadgeLabel} · {sleepTimerBadgeLabel}{/if}</span>
              </button>

              <button
                type="button"
                class="v-btn-ghost sm-p"
                onclick={() => copySceneLink()}
              >
                <Share2 size={13} />
                <span class="tnum">{t('Share Scene')} ({formatSceneClock(playTimeSec)})</span>
              </button>

              <button
                type="button"
                class="v-btn-ghost sm-p"
                onclick={() => minimizeToMiniPlayer()}
              >
                <Minimize2 size={13} />
                <span>{t('Mini-Player')}</span>
              </button>
            </div>

            <div class="pl-super-right">
              {#if !selected.peer_id}
                <button
                  type="button"
                  class="v-btn-ghost sm-p"
                  class:active={showIssueForm}
                  aria-expanded={showIssueForm}
                  onclick={() => { showIssueForm = !showIssueForm; issueFeedback = ''; }}
                >
                  <Flag size={13} />
                  <span>{t('Report Video')}</span>
                </button>
              {/if}
            </div>
          </div>

          {#if showSleepPanel}
            <div class="pl-sleep-bar">
              <div class="pl-sleep-left">
                <Moon size={14} />
                <strong>{t('Sleep Timer')}</strong>
                <button
                  type="button"
                  class="pl-sleep-chip"
                  class:active={stopAfterEpisode}
                  aria-pressed={stopAfterEpisode}
                  onclick={() => {
                    stopAfterEpisode = !stopAfterEpisode;
                    patchUserPreferences({ stop_after_episode: stopAfterEpisode });
                  }}
                >
                  {#if stopAfterEpisode}<Check size={12} />{/if}
                  <span>{t('Stop After Current Episode')}</span>
                </button>
              </div>
              <div class="pl-sleep-presets" role="group" aria-label={t('Sleep timer minutes')}>
                <button
                  type="button"
                  class="pl-sleep-chip"
                  class:active={sleepEndsAtMs === 0}
                  aria-pressed={sleepEndsAtMs === 0}
                  onclick={() => startSleepTimerMinutes(0)}
                >
                  {t('Off')}
                </button>
                {#each allowedSleepPresets as mins (mins)}
                  <button
                    type="button"
                    class="pl-sleep-chip tnum"
                    class:active={sleepTimerMinutes === mins && sleepEndsAtMs > 0}
                    aria-pressed={sleepTimerMinutes === mins && sleepEndsAtMs > 0}
                    onclick={() => startSleepTimerMinutes(mins)}
                  >
                    {mins}m
                  </button>
                {/each}
                {#if sleepPolicy.enabled && sleepPolicy.min_minutes > 0}
                  <span class="pl-sleep-policy-note tnum">{t('Server min')}: {sleepPolicy.min_minutes}m</span>
                {/if}
              </div>
            </div>
          {/if}

          {#if castStatus}
            <div class="pl-cast-note" role="status">{castStatus}</div>
          {/if}
          {#if castSession?.remuxed}
            <div class="pl-cast-note" role="status">{t('TV compatibility mode active: remuxing video container on the fly for AirPlay / Chromecast.')}</div>
          {/if}
          {#if issueFeedback}
            <div class="pl-cast-note" role="status">{issueFeedback}</div>
          {/if}
          {#if showIssueForm}
            <form class="pl-issue-form" onsubmit={submitMediaIssue}>
              <div class="pl-issue-quick">
                <span>{t('1-Click Report')}:</span>
                {#each QUICK_ISSUE_CHIPS as qc (qc.label)}
                  <button
                    type="button"
                    class="v-btn-ghost sm-p"
                    disabled={issueSending}
                    onclick={() => submitMediaIssue(null, qc)}
                  >
                    {t(qc.label)}
                  </button>
                {/each}
              </div>
              <select id="player-issue-cat" name="player_issue_cat" class="v-input" aria-label={t('Issue category')} bind:value={issueCategory}>
                <option value="playback">{t('Playback failure / buffering')}</option>
                <option value="bad_subtitles">{t('Incorrect or out-of-sync subtitles')}</option>
                <option value="missing_audio">{t('Missing or wrong audio track')}</option>
                <option value="wrong_media">{t('Wrong movie or episode')}</option>
                <option value="corrupt_file">{t('Corrupt or glitched video')}</option>
                <option value="wrong_metadata">{t('Wrong title or artwork')}</option>
                <option value="other">{t('Other issue')}</option>
              </select>
              <input
                id="player-issue-desc"
                name="player_issue_desc"
                class="v-input"
                type="text"
                maxlength="400"
                placeholder={t('Optional details (e.g. audio cuts out at 42:10)…')}
                bind:value={issueDesc}
              />
              <button type="submit" class="v-btn sm-p" disabled={issueSending}>{issueSending ? t('Sending…') : t('Submit Issue')}</button>
              <button type="button" class="v-btn-ghost sm-p" onclick={() => (showIssueForm = false)}>{t('Cancel')}</button>
            </form>
          {/if}

          {#if availableSubtitles.length > 0}
            <div class="sub-sync-bar">
              <div class="ss-left">
                <Subtitles size={15} class="c-ic" />
                <strong>{t('Live Subtitle Sync')}</strong>
                <select
                  id="playerview-select-1"
                  name="playerview_select_1"
                  class="v-input ss-sel"
                  aria-label={t('Subtitle track')}
                  bind:value={activeSub}
                  onchange={() => persistShowPrefs({ subtitle_key: activeSub === '' ? 'off' : activeSub })}
                >
                  <option value="">{t('Off')}</option>
                  {#each availableSubtitles as s}<option value={subOptionValue(s)}>{subOptionLabel(s)}</option>{/each}
                </select>
                <select
                  id="playerview-sub-preset"
                  name="playerview_sub_preset"
                  class="v-input ss-sel"
                  aria-label={t('Subtitle appearance preset')}
                  value={subtitlePreset}
                  onchange={(e) => handleSubtitlePresetChange(e.currentTarget.value)}
                >
                  {#each SUBTITLE_PRESETS as sp (sp.id)}
                    <option value={sp.id}>{t(sp.label)}</option>
                  {/each}
                </select>
              </div>
              {#if activeSub}
                <div class="ss-slider">
                  <span class="tnum ss-val">{subOffsetMs >= 0 ? '+' : ''}{fmtNum((subOffsetMs / 1000), 1)}s</span>
                  <div class="ss-nudge-group" role="group" aria-label={t('Subtitle offset nudge')}>
                    <button type="button" class="v-btn-ghost sm-p tnum" onclick={() => nudgeSubOffsetLive(-500)}>-0.5s</button>
                    <button type="button" class="v-btn-ghost sm-p tnum" onclick={() => nudgeSubOffsetLive(-100)}>-0.1s</button>
                    <button type="button" class="v-btn-ghost sm-p" onclick={() => nudgeSubOffsetLive(0, true)}>{t('Reset')}</button>
                    <button type="button" class="v-btn-ghost sm-p tnum" onclick={() => nudgeSubOffsetLive(100)}>+0.1s</button>
                    <button type="button" class="v-btn-ghost sm-p tnum" onclick={() => nudgeSubOffsetLive(500)}>+0.5s</button>
                  </div>
                  <input id="playerview-input-2" name="playerview_input_2" type="range" min="-5000" max="5000" step="100" aria-label={t('Subtitle timing offset')} bind:value={subOffsetMs} />
                </div>
              {/if}
            </div>
          {/if}
        {/if}
      </section>
    {:else if onDemandTarget && tab === 'library'}
      <OnDemandStreamModal
        inline={true}
        mediaType={onDemandTarget.mediaType}
        titleId={onDemandTarget.titleId}
        episodeId={onDemandTarget.episodeId}
        titleName={onDemandTarget.titleName}
        {isOwner}
        autoFullscreen={autoFullscreen && !partyNeedsPage()}
        bind:audioBoost={playerAudioBoost}
        onChangeAudioBoost={(mode) => {
          persistShowPrefs({ audio_boost: mode });
        }}
        bind:playbackRate={playerSpeed}
        onChangeSpeed={(rate) => persistShowPrefs({ playback_speed: rate })}
        bind:subtitlePreset
        onChangeSubtitlePreset={handleSubtitlePresetChange}
        onStreamTerminated={(msg) => handleStreamTerminatedByOwner(msg)}
        onUserInteract={noteUserInteraction}
        nextEpisodeTitle={nextEpisodeItem ? nextEpisodeItem.title : ''}
        onNextEpisode={nextEpisodeItem ? playNextEpisode : null}
        onClose={() => { onDemandTarget = null; loadLibrary(); }}
        {onNotice}
      />
    {/if}

    {#if tab === 'library'}

    {#if loading}
      <section class="v-card"><p class="empty-msg">{t('Scanning library folder…')}</p></section>
    {:else if loadError}
      <section class="v-card">
        <div class="pl-err-banner" style="margin-top: 0; justify-content: space-between;">
          <span>{t(loadError)}</span>
          <button type="button" class="v-btn-ghost sm-p" onclick={loadLibrary}>{t('Retry')}</button>
        </div>
      </section>
    {:else if combinedFiles.length === 0 && watchablePeers.length === 0 && onDemandCatalog.length === 0 && !libraryQuery && !searchQuery.trim()}
      <section class="v-card empty-pl">
        <Film size={34} />
        <h4>{isOwner ? t('No Playable Video Files Found') : t('Nothing Ready to Watch Yet')}</h4>
        <p>{!isOwner
          ? (canStreamOnDemand
            ? t('Request a movie or TV show from Discover — once approved, it appears right here ready to stream.')
            : t('Movies and shows approved in your household library will appear here as soon as they are ready to watch.'))
          : (canStreamOnDemand
            ? t('Add any movie or TV show from Discover to stream it on demand here, or set your media folder in Settings → Root Folders & Paths.')
            : t('Nothing to play yet. Set your media folder in Settings → Root Folders & Paths to a folder with .mp4, .mkv, .m4v or .webm videos and they will show up here.'))}</p>
        {#if isOwner && canStreamOnDemand && (onOpenDiscover || onOpenRoots)}
          <div class="empty-pl-acts">
            {#if onOpenDiscover}
              <button type="button" class="v-btn" onclick={onOpenDiscover}><Play size={15} /> {t('Browse Discover')}</button>
            {/if}
            {#if onOpenRoots}
              <button type="button" class="v-btn-ghost" onclick={onOpenRoots}><FolderOpen size={15} /> {t('Set Media Folder')}</button>
            {/if}
          </div>
        {:else if isOwner && onOpenRoots}
          <button type="button" class="v-btn" onclick={onOpenRoots}><FolderOpen size={15} /> {t('Set Media Folder')}</button>
        {:else if !isOwner && onOpenDiscover}
          <button type="button" class="v-btn" onclick={onOpenDiscover}><Play size={15} /> {t('Browse Discover')}</button>
        {/if}
      </section>
    {:else}
      {#if viewMode === 'posters' && activeTitle}
        <WatchTitleShowcase
          item={activeTitle}
          {selected}
          {canStreamOnDemand}
          {canDownload}
          canPeerDownload={activeTitleCanPeerDownload}
          {peerDownloads}
          {fileKey}
          {hideSpoilers}
          onToggleHideSpoilers={setHideSpoilers}
          onBack={() => (openTitleKey = '')}
          onPlayFile={playFromLibrary}
          onDownloadFile={downloadLocalFile}
          onDownloadFromPeer={downloadFromPeer}
          onStreamMovie={(mv) => openOnDemandMovie(mv)}
          onStreamEpisode={(sr, ep) => openOnDemandEpisode(sr, ep)}
        />
      {:else}
      <!-- Connected Server Source Switcher (shown whenever connected peer servers exist) -->
      {#if isOwner && watchablePeers.length > 0}
        <div class="server-switcher" role="tablist" aria-label={t('Library Source')}>
          <button type="button" role="tab" class="srv-pill" class:active={activeSource === 'all'} aria-selected={activeSource === 'all'} onclick={() => { activeSource = 'all'; openTitleKey = ''; }}>
            <Server size={13} /> {t('All Servers')}
          </button>
          <button type="button" role="tab" class="srv-pill" class:active={activeSource === 'local'} aria-selected={activeSource === 'local'} onclick={() => { activeSource = 'local'; openTitleKey = ''; }}>
            {t('My Library')} <span class="tab-n tnum">{files.length}</span>
          </button>
          {#each watchablePeers as p (p.id)}
            <button type="button" role="tab" class="srv-pill" class:active={activeSource === `peer:${p.id}`} aria-selected={activeSource === `peer:${p.id}`} onclick={() => { activeSource = `peer:${p.id}`; openTitleKey = ''; }}>
              <span class="srv-dot" class:on={p.last_status === 'online'} role="img" aria-label={p.last_status === 'online' ? t('Online') : t('Offline')} title={p.last_status === 'online' ? t('Online') : t('Offline')}></span>
              {p.name}
              <span class="tab-n tnum">{(peerFilesMap[p.id] || []).length}</span>
            </button>
          {/each}
        </div>
      {/if}

      <!-- Clean Filter & Search Toolbar -->
      <div class="watch-toolbar">
        <div class="wt-left">
          <div class="v-seg" role="tablist" aria-label={t('Watch Library')}>
            <button type="button" role="tab" aria-selected={mediaFilter === 'all'} class:active={mediaFilter === 'all'} onclick={() => (mediaFilter = 'all')}>
              {t('All')} <span class="tab-n tnum">{allTitleCount}{moreMark}</span>
            </button>
            <button type="button" role="tab" aria-selected={mediaFilter === 'movie'} class:active={mediaFilter === 'movie'} onclick={() => (mediaFilter = 'movie')}>
              <Film size={13} /> {t('Movies')} <span class="tab-n tnum">{catalog.movies.length}{moreMark}</span>
            </button>
            <button type="button" role="tab" aria-selected={mediaFilter === 'tv'} class:active={mediaFilter === 'tv'} onclick={() => (mediaFilter = 'tv')}>
              <Tv size={13} /> {t('TV Shows')} <span class="tab-n tnum">{catalog.series.length}{moreMark}</span>
            </button>
          </div>

          {#if hasStreamItems && hasDownloadedItems}
            <div class="v-seg" role="group" aria-label={t('Source Type')}>
              <button type="button" class:active={deliveryFilter === 'all'} aria-pressed={deliveryFilter === 'all'} onclick={() => (deliveryFilter = 'all')}>{t('All Sources')}</button>
              <button type="button" class:active={deliveryFilter === 'downloaded'} aria-pressed={deliveryFilter === 'downloaded'} onclick={() => (deliveryFilter = 'downloaded')}>
                <HardDrive size={12} /> {t('Downloaded')}
              </button>
              <button type="button" class:active={deliveryFilter === 'stream'} aria-pressed={deliveryFilter === 'stream'} onclick={() => (deliveryFilter = 'stream')}>
                <Zap size={12} /> {t('Stream')}
              </button>
            </div>
          {/if}
        </div>

        <div class="wt-right">
          <div class="wt-search">
            <Search size={14} class="wt-s-ic" />
            <input
              id="playerview-search"
              name="playerview_search"
              class="v-input wt-s-in"
              type="search"
              aria-label={t('Filter your library…')}
              placeholder={t('Filter your library…')}
              bind:value={searchQuery}
            />
            {#if searchQuery}
              <button type="button" class="wt-s-x" aria-label={t('Clear search')} onclick={() => (searchQuery = '')}><X size={13} /></button>
            {/if}
          </div>

          <div class="v-seg wt-view" role="group" aria-label={t('View mode')}>
            <button type="button" class:active={viewMode === 'posters'} aria-pressed={viewMode === 'posters'} onclick={() => (viewMode = 'posters')} title={t('Posters')} aria-label={t('Posters')}>
              <LayoutGrid size={14} /> <span class="wt-mob-lbl">{t('Posters')}</span>
            </button>
            <button type="button" class:active={viewMode === 'files'} aria-pressed={viewMode === 'files'} onclick={() => (viewMode = 'files')} title={t('Files')} aria-label={t('Files')}>
              <List size={14} /> <span class="wt-mob-lbl">{t('Files')}</span>
            </button>
          </div>

          <button
            type="button"
            class="pl-spoiler-pill"
            class:active={hideSpoilers}
            aria-pressed={hideSpoilers}
            onclick={() => setHideSpoilers(!hideSpoilers)}
            title={t('Blur unwatched episode thumbnails and mask synopses')}
          >
            {#if hideSpoilers}<EyeOff size={13} />{:else}<Eye size={13} />{/if}
            <span class="wt-mob-lbl">{t('Anti-Spoiler')}</span>
          </button>

          {#if isOwner && sampleCount > 0}
            <label class="sample-chk" for="playerview-show-samples">
              <input id="playerview-show-samples" name="playerview_show_samples" type="checkbox" bind:checked={showSamples} />
              <span>{t('Show test samples')} ({sampleCount})</span>
            </label>
          {/if}
        </div>
      </div>

      {#if viewMode === 'posters'}
        {#if filteredCards.length === 0}
          <section class="v-card"><p class="empty-msg">{moreMark ? t('Loading more titles…') : t('No matching titles in your library.')}</p></section>
        {:else}
          <div class="watch-grid">
            {#each shownCards as item (item.key)}
              {#if item.media_type === 'movie'}
                <button
                  type="button"
                  class="watch-card"
                  class:playing={(item.hasLocal && selected && item.variants.some((v) => sameFile(v, selected))) || item.active_stream}
                  onclick={() => openTitle(item)}
                >
                  <div class="wc-frame">
                    {#if item.poster_url}
                      <img src={item.poster_url} alt={item.title} loading="lazy" />
                    {:else}
                      <div class="wc-ph"><Film size={28} /><span>{item.title}</span></div>
                    {/if}
                    <span class="wc-type movie">{t('MOVIE')}</span>
                    {#if item.peer_name}
                      <span class="wc-peer"><Server size={10} /> {item.peer_name}</span>
                    {:else if item.active_stream}
                      <span class="wc-mode streaming"><Zap size={10} /> {t('Streaming')}</span>
                    {:else if item.hasLocal}
                      <span class="wc-mode downloaded"><HardDrive size={10} /> {t('Downloaded')}</span>
                    {:else}
                      <span class="wc-mode stream"><Zap size={10} /> {t('Stream')}</span>
                    {/if}
                    {#if item.variants.length > 1}
                      <span class="wc-ver tnum">{item.variants.length} {t('versions')}</span>
                    {:else if !item.hasLocal && item.source_count > 0}
                      <span class="wc-ver cyan tnum">{item.source_count} {item.source_count === 1 ? t('src') : t('srcs')}</span>
                    {/if}
                    <div class="wc-play-overlay">
                      <span class="wc-play-circle" class:stream={!item.hasLocal}>
                        {#if item.hasLocal}<Play size={22} fill="currentColor" />{:else}<Zap size={22} />{/if}
                      </span>
                      <span>{!item.hasLocal ? t('Open · Stream') : item.progress > 0 && !item.completed ? t('Resume') : t('Open')}</span>
                    </div>
                    {#if item.progress > 0 && !item.completed}
                      <div class="wc-prog"><span style="width: {item.progress}%"></span></div>
                    {/if}
                  </div>
                  <div class="wc-meta">
                    <strong title={item.title}>{item.title}</strong>
                    <div class="wc-sub tnum">
                      <span>{item.year || '—'}</span>
                      <span>
                        {#if item.hasLocal && item.primary}
                          {item.primary.ext.toUpperCase()} · {formatBytes(item.primary.size_bytes)}
                        {:else}
                          {t('On Demand')}
                        {/if}
                      </span>
                    </div>
                  </div>
                </button>
              {:else}
                <button
                  type="button"
                  class="watch-card"
                  class:playing={openTitleKey === item.key || item.active_stream}
                  onclick={() => openTitle(item)}
                >
                  <div class="wc-frame">
                    {#if item.poster_url}
                      <img src={item.poster_url} alt={item.title} loading="lazy" />
                    {:else}
                      <div class="wc-ph"><Tv size={28} /><span>{item.title}</span></div>
                    {/if}
                    <span class="wc-type tv">{t('TV')}</span>
                    {#if item.peer_name}
                      <span class="wc-peer"><Server size={10} /> {item.peer_name}</span>
                    {:else if item.active_stream}
                      <span class="wc-mode streaming"><Zap size={10} /> {t('Streaming')}</span>
                    {:else if item.deliveryKind === 'downloaded'}
                      <span class="wc-mode downloaded"><HardDrive size={10} /> {t('Downloaded')}</span>
                    {:else if item.deliveryKind === 'hybrid'}
                      <span class="wc-mode hybrid"><HardDrive size={10} /> {t('Local')} · <Zap size={10} /> {t('Stream')}</span>
                    {:else}
                      <span class="wc-mode stream"><Zap size={10} /> {t('Stream')}</span>
                    {/if}
                    {#if item.deliveryKind === 'stream'}
                      <span class="wc-ver cyan tnum">{item.episodeCount} {t('Eps')}</span>
                    {:else if item.deliveryKind === 'hybrid'}
                      <span class="wc-ver emerald tnum">{item.localEpisodeCount}/{item.episodeCount} {t('Local')}</span>
                    {:else}
                      <span class="wc-ver emerald tnum">{item.episodeCount} {t('Ready')}</span>
                    {/if}
                    <div class="wc-play-overlay">
                      <span class="wc-play-circle" class:stream={item.deliveryKind === 'stream'}>
                        {#if item.deliveryKind === 'stream'}<Zap size={22} />{:else}<Play size={22} fill="currentColor" />{/if}
                      </span>
                      <span>{item.deliveryKind === 'stream' ? t('Episodes · Stream') : t('View Show')}</span>
                    </div>
                  </div>
                  <div class="wc-meta">
                    <strong title={item.title}>{item.title}</strong>
                    <div class="wc-sub tnum">
                      <span>{item.year || '—'}</span>
                      <span>{item.seasons.length} {t(item.seasons.length === 1 ? 'Season' : 'Seasons')}</span>
                    </div>
                  </div>
                </button>
              {/if}
            {/each}
          </div>
          {#if shownCards.length < filteredCards.length || libraryHasMore}
            <div class="watch-more" bind:this={moreSentinel}>{t('Loading more titles…')}</div>
          {/if}
        {/if}
      {:else}
        <section class="v-card">
          <div class="lib-head">
            <div>
              <p class="v-kicker">{t('PLAYABLE MEDIA FILES')}</p>
              {#if isOwner && mediaDir}
                <h3 style="margin: 0;"><code>{mediaDir}</code></h3>
              {/if}
            </div>
            <span class="v-pill tnum">{filteredRawFiles.length}{moreMark} {t('Files')}</span>
          </div>
          {#if filteredRawFiles.length === 0}
            <p class="empty-msg">{moreMark ? t('Loading more titles…') : t('No matching titles in your library.')}</p>
          {:else}
            <div class="file-list">
              {#each shownFiles as f (fileKey(f))}
                <button type="button" class="file-row" class:active={sameFile(selected, f)} aria-pressed={sameFile(selected, f)} onclick={() => playFromLibrary(f)}>
                  <Play size={15} class="play-ic" />
                  <div class="f-meta">
                    <strong>{displayTitleFor(f)}</strong>
                    <span class="tnum">{f.rel_path} · {formatBytes(f.size_bytes)} {#if f.subtitles?.length > 0}· {f.subtitles.length} {t('subtitle file(s)')}{/if}</span>
                  </div>
                  {#if f.root_id && Object.keys(rootLabels).length > 1 && rootLabels[f.root_id]}<span class="v-pill slate">{rootLabels[f.root_id]}</span>{/if}
                  {#if f.variant}<span class="v-pill indigo">{f.variant}</span>{/if}
                  <span class="v-pill gold">{f.ext.toUpperCase()}</span>
                </button>
              {/each}
            </div>
            {#if shownFiles.length < filteredRawFiles.length || moreForView}
              <div class="watch-more" bind:this={moreSentinel}>{t('Loading more titles…')}</div>
            {/if}
          {/if}
        </section>
      {/if}
      {/if}
    {/if}
    {/if}
  </div>
  </div>
</AppShell>

{#if showPickTonight}
  <PickTonightModal
    {hideSpoilers}
    onPlayPick={(pick) => launchProgramOrPick(pick, null, { keepShuffleChannel: false })}
    onClose={() => { showPickTonight = false; }}
  />
{/if}

{#if stillWatchingPrompt}
  <div class="pl-modal-backdrop" use:portal role="presentation">
    <div
      bind:this={stillWatchingEl}
      class="pl-alert-dialog"
      role="alertdialog"
      aria-modal="true"
      aria-labelledby="still-watching-title"
      tabindex="-1"
      use:trapFocus
    >
      <div class="pl-alert-head">
        <span class="pl-alert-ic"><Moon size={18} /></span>
        <div>
          <p class="v-kicker">{t('PLAYBACK PAUSED')}</p>
          <h3 id="still-watching-title">{t('Are You Still Watching?')}</h3>
        </div>
      </div>
      <p class="pl-alert-copy">
        {#if stillWatchingPrompt.reason === 'sleep'}
          {t('Your sleep timer reached zero, so playback paused automatically to save your place.')}
        {:else if stillWatchingPrompt.reason === 'episode_end'}
          {t('Playback stopped cleanly at the end of the episode as requested.')}
        {:else}
          {t('Playback paused automatically after unattended continuous viewing so you never lose your spot.')}
        {/if}
      </p>
      <div class="pl-alert-actions">
        <button
          type="button"
          class="v-btn-ghost"
          onclick={() => {
            stillWatchingPrompt = null;
            void closePlayer();
          }}
        >
          {t('Stop')}
        </button>
        <button
          type="button"
          class="v-btn"
          onclick={continueWatching}
        >
          <Play size={14} fill="currentColor" />
          <span>{t('Continue')}</span>
        </button>
      </div>
    </div>
  </div>
{/if}

{#if terminatedOwnerMessage}
  <div class="pl-modal-backdrop" use:portal role="presentation">
    <div
      bind:this={terminatedDialogEl}
      class="pl-alert-dialog coral"
      role="alertdialog"
      aria-modal="true"
      aria-labelledby="stream-terminated-title"
      tabindex="-1"
      use:trapFocus
    >
      <div class="pl-alert-head">
        <span class="pl-alert-ic coral"><AlertTriangle size={18} /></span>
        <div>
          <p class="v-kicker">{t('SERVER NOTICE')}</p>
          <h3 id="stream-terminated-title">{t('Playback Stopped by Server Owner')}</h3>
        </div>
      </div>
      <p class="pl-alert-copy">{terminatedOwnerMessage}</p>
      <div class="pl-alert-actions">
        <button
          type="button"
          class="v-btn"
          onclick={() => { terminatedOwnerMessage = ''; }}
        >
          {t('OK')}
        </button>
      </div>
    </div>
  </div>
{/if}

<style>
  .watch-more { padding: 18px; text-align: center; color: var(--muted); font-size: 13px; }
  .pl-header-nav {
    display: inline-flex; align-items: center; gap: 4px; flex-wrap: wrap;
    padding: 3px; border-radius: 999px;
    background: rgba(15, 23, 42, 0.72); border: 1px solid rgba(148, 163, 184, 0.18);
  }
  .pl-mode-pill {
    display: inline-flex; align-items: center; gap: 5px; height: 28px; padding: 0 10px;
    border-radius: 999px; border: none; background: transparent;
    color: #cbd5e1; font-size: 0.76rem; font-weight: 650; cursor: pointer;
    transition: background 0.14s ease, color 0.14s ease;
    white-space: nowrap;
  }
  .pl-mode-pill:hover { color: #fff; background: rgba(148, 163, 184, 0.12); }
  .pl-mode-pill.active {
    background: linear-gradient(135deg, rgba(99, 102, 241, 0.48), rgba(59, 130, 246, 0.36));
    color: #fff; box-shadow: 0 2px 10px rgba(99, 102, 241, 0.3);
  }
  .pl-party-dot {
    width: 7px; height: 7px; border-radius: 50%; background: #34d399;
    box-shadow: 0 0 6px #34d399;
  }
  .pl-guest-act-pill.active {
    border-color: rgba(129, 140, 248, 0.75);
    background: rgba(99, 102, 241, 0.24);
    color: #fff;
  }

  .pl-speed-card {
    display: flex; align-items: center; justify-content: space-between; gap: 12px; flex-wrap: wrap;
    padding: 12px 16px;
    background: linear-gradient(135deg, rgba(14, 116, 144, 0.18), rgba(15, 23, 42, 0.88));
    border-color: rgba(56, 189, 248, 0.3);
  }
  .pl-speed-left { display: flex; align-items: center; gap: 11px; min-width: 0; }
  .pl-speed-ic {
    width: 34px; height: 34px; border-radius: 10px; flex-shrink: 0;
    display: grid; place-items: center; background: rgba(56, 189, 248, 0.18); color: #7dd3fc;
  }
  .pl-speed-left strong { display: block; font-size: 0.88rem; color: #f8fafc; }
  .pl-speed-left p {
    margin: 3px 0 0; font-size: 0.8rem; color: #cbd5e1;
    display: flex; align-items: center; gap: 7px; flex-wrap: wrap;
  }
  .pl-speed-left p.coral { color: #fca5a5; }
  .pl-speed-acts { display: flex; align-items: center; gap: 6px; }
  :global(.pl-spin-ic) { animation: plRot 0.85s linear infinite; }
  @keyframes plRot { to { transform: rotate(360deg); } }

  .player-stage.mini-docked {
    position: fixed; right: 18px; bottom: 18px; z-index: 190;
    width: min(360px, calc(100vw - 28px)); padding: 8px;
    border-radius: 14px; background: rgba(9, 14, 28, 0.96);
    border: 1px solid rgba(129, 140, 248, 0.45);
    box-shadow: 0 20px 48px rgba(0, 0, 0, 0.68);
  }
  .pl-mini-head {
    display: flex; align-items: center; justify-content: space-between; gap: 8px;
    margin-bottom: 6px; padding: 0 4px;
  }
  .pl-mini-head strong {
    font-size: 0.78rem; color: #f8fafc;
    overflow: hidden; text-overflow: ellipsis; white-space: nowrap;
  }
  .pl-mini-acts { display: flex; align-items: center; gap: 4px; }

  .pl-shuffle-tuner {
    display: flex; align-items: center; justify-content: space-between; gap: 10px; flex-wrap: wrap;
    margin-bottom: 10px; padding: 8px 12px; border-radius: 10px;
    background: linear-gradient(135deg, rgba(239, 68, 68, 0.14), rgba(30, 27, 75, 0.55));
    border: 1px solid rgba(248, 113, 113, 0.32);
  }
  .pl-st-left { display: flex; align-items: center; gap: 9px; flex-wrap: wrap; min-width: 0; }
  .pl-st-live {
    display: inline-flex; align-items: center; gap: 5px; padding: 2px 8px; border-radius: 999px;
    background: rgba(239, 68, 68, 0.24); color: #fecaca; font-size: 0.68rem; font-weight: 800;
  }
  .pl-st-left strong { font-size: 0.85rem; color: #f8fafc; }
  .pl-st-next { font-size: 0.76rem; color: #94a3b8; }
  .pl-st-acts { display: flex; align-items: center; gap: 6px; flex-wrap: wrap; }

  .pl-super-strip {
    display: flex; align-items: center; justify-content: space-between; gap: 8px; flex-wrap: wrap;
    margin-top: 10px;
  }
  .pl-super-left, .pl-super-right { display: flex; align-items: center; gap: 6px; flex-wrap: wrap; }

  .pl-sleep-bar {
    display: flex; align-items: center; justify-content: space-between; gap: 12px; flex-wrap: wrap;
    margin-top: 10px; padding: 10px 13px; border-radius: 10px;
    background: rgba(15, 23, 42, 0.78); border: 1px solid rgba(129, 140, 248, 0.28);
  }
  .pl-sleep-left, .pl-sleep-presets { display: flex; align-items: center; gap: 7px; flex-wrap: wrap; }
  .pl-sleep-left strong { font-size: 0.83rem; color: #e0e7ff; }
  .pl-sleep-chip {
    display: inline-flex; align-items: center; gap: 5px; height: 29px; padding: 0 11px;
    border-radius: 999px; border: 1px solid rgba(148, 163, 184, 0.24);
    background: rgba(30, 41, 59, 0.7); color: #cbd5e1; font-size: 0.76rem; font-weight: 650; cursor: pointer;
  }
  .pl-sleep-chip.active {
    background: rgba(99, 102, 241, 0.34); border-color: rgba(165, 180, 252, 0.75); color: #fff;
  }
  .pl-sleep-policy-note { font-size: 0.72rem; color: #94a3b8; }

  .pl-issue-quick {
    width: 100%; display: flex; align-items: center; gap: 6px; flex-wrap: wrap;
    font-size: 0.76rem; font-weight: 700; color: #94a3b8;
  }
  .ss-nudge-group { display: inline-flex; align-items: center; gap: 4px; flex-wrap: wrap; }

  .pl-spoiler-pill {
    display: inline-flex; align-items: center; gap: 6px; height: 34px; padding: 0 11px;
    border-radius: 9px; border: 1px solid rgba(148, 163, 184, 0.2);
    background: rgba(15, 23, 42, 0.68); color: #cbd5e1; font-size: 0.79rem; font-weight: 600; cursor: pointer;
  }
  .pl-spoiler-pill.active {
    border-color: rgba(129, 140, 248, 0.7); background: rgba(99, 102, 241, 0.22); color: #e0e7ff;
  }

  .pl-modal-backdrop {
    position: fixed; inset: 0; z-index: 255;
    background: rgba(4, 7, 16, 0.84); backdrop-filter: blur(10px);
    display: flex; align-items: center; justify-content: center; padding: 16px;
  }
  .pl-alert-dialog {
    width: min(440px, 100%); padding: 20px 22px; border-radius: 16px;
    background: linear-gradient(160deg, rgba(15, 23, 42, 0.98), rgba(9, 14, 28, 0.99));
    border: 1px solid rgba(129, 140, 248, 0.36);
    box-shadow: 0 24px 60px rgba(0, 0, 0, 0.65);
    display: flex; flex-direction: column; gap: 14px;
  }
  .pl-alert-dialog.coral { border-color: rgba(239, 68, 68, 0.45); }
  .pl-alert-head { display: flex; align-items: center; gap: 12px; }
  .pl-alert-head h3 { margin: 2px 0 0; font-size: 1.08rem; color: #f8fafc; }
  .pl-alert-ic {
    width: 38px; height: 38px; border-radius: 11px; flex-shrink: 0;
    display: grid; place-items: center; background: rgba(99, 102, 241, 0.22); color: #c7d2fe;
  }
  .pl-alert-ic.coral { background: rgba(239, 68, 68, 0.2); color: #fca5a5; }
  .pl-alert-copy { margin: 0; font-size: 0.86rem; color: #cbd5e1; line-height: 1.5; }
  .pl-alert-actions { display: flex; justify-content: flex-end; gap: 8px; }
  .pl-guest-act-pill {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    height: 32px;
    padding: 0 11px;
    border-radius: 999px;
    border: 1px solid rgba(129, 140, 248, 0.28);
    background: rgba(15, 23, 42, 0.68);
    color: #c7d2fe;
    font-size: 0.79rem;
    font-weight: 600;
    cursor: pointer;
    transition: border-color 0.15s ease, background 0.15s ease, color 0.15s ease;
  }
  .pl-guest-act-pill:hover {
    border-color: rgba(129, 140, 248, 0.6);
    background: rgba(99, 102, 241, 0.18);
    color: #f8fafc;
  }
  @media (pointer: coarse) {
    .pl-guest-act-pill { height: 40px; }
  }
  .pl-body { padding: 18px 22px 44px; display: flex; flex-direction: column; gap: 18px; width: 100%; min-width: 0; }
  .lib-pane { display: flex; flex-direction: column; gap: 18px; }
  .lib-pane[hidden] { display: none; }
  .server-switcher {
    display: flex; align-items: center; gap: 8px; flex-wrap: wrap;
    padding: 8px 12px; border-radius: 12px;
    background: rgba(15, 23, 42, 0.55); border: 1px solid rgba(148, 163, 184, 0.14);
  }
  .srv-pill {
    display: inline-flex; align-items: center; gap: 6px; padding: 6px 12px; border-radius: 999px;
    background: rgba(30, 41, 59, 0.7); color: var(--text-muted, #cbd5e1);
    border: 1px solid rgba(148, 163, 184, 0.18); font-size: 0.8rem; font-weight: 600; cursor: pointer;
    transition: all 0.15s ease;
  }
  .srv-pill:hover { border-color: rgba(99, 102, 241, 0.45); color: #fff; }
  .srv-pill.active { background: rgba(99, 102, 241, 0.24); color: #e0e7ff; border-color: rgba(99, 102, 241, 0.65); }
  .srv-dot { width: 7px; height: 7px; border-radius: 50%; background: #64748b; }
  .srv-dot.on { background: #22c55e; box-shadow: 0 0 6px rgba(34, 197, 94, 0.65); }
  .wc-peer {
    position: absolute; left: 8px; bottom: 10px; z-index: 2;
    display: inline-flex; align-items: center; gap: 4px; padding: 3px 7px; border-radius: 6px;
    background: rgba(2, 6, 23, 0.82); color: #86efac; border: 1px solid rgba(34, 197, 94, 0.4);
    font-size: 0.68rem; font-weight: 600; max-width: calc(100% - 16px); overflow: hidden; text-overflow: ellipsis; white-space: nowrap;
  }
  .sm-p { height: 32px; font-size: 0.78rem; padding: 0 11px; }
  .sub-sync-bar {
    margin-top: 12px; padding: 10px 14px; border-radius: 10px;
    background: rgba(15, 23, 42, 0.7); border: 1px solid var(--stroke);
    display: flex; justify-content: space-between; align-items: center; gap: 14px; flex-wrap: wrap;
  }
  .ss-left, .ss-slider { display: flex; align-items: center; gap: 10px; flex-wrap: wrap; }
  .ss-sel { height: 32px; width: auto; min-width: 170px; font-size: 0.8rem; }
  .ss-val { font-weight: 700; color: #fbbf24; min-width: 48px; font-size: 0.84rem; }

  .watch-toolbar {
    display: flex; justify-content: space-between; align-items: center; gap: 12px; flex-wrap: wrap;
  }
  .wt-left { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
  .tab-n { opacity: 0.85; font-size: 0.72rem; margin-left: 3px; }
  .wt-right { display: flex; align-items: center; gap: 10px; flex-wrap: wrap; }
  .wt-search { position: relative; display: flex; align-items: center; }
  :global(.wt-s-ic) { position: absolute; left: 10px; color: var(--muted); pointer-events: none; }
  .wt-s-in { height: 34px; width: 210px; padding: 0 28px 0 30px; font-size: 0.82rem; border-radius: 9px; }
  .wt-s-x { position: absolute; right: 7px; border: none; background: transparent; color: var(--muted); cursor: pointer; display: grid; place-items: center; }
  .sample-chk {
    display: inline-flex; align-items: center; gap: 6px; font-size: 0.78rem; color: var(--muted);
    cursor: pointer; user-select: none;
  }

  .watch-grid {
    display: grid;
    grid-template-columns: repeat(auto-fill, minmax(168px, 1fr));
    gap: 18px;
  }
  .watch-card {
    display: flex; flex-direction: column; text-align: left; padding: 0;
    border-radius: 12px; overflow: hidden; cursor: pointer;
    background: rgba(20, 30, 48, 0.58);
    border: 1px solid rgba(148, 163, 184, 0.1);
    color: var(--text);
    transition: transform 0.2s ease, border-color 0.2s ease, box-shadow 0.2s ease;
  }
  .watch-card:hover {
    transform: translateY(-5px);
    border-color: rgba(99, 102, 241, 0.5);
    box-shadow: 0 14px 32px rgba(0, 0, 0, 0.45);
  }
  .watch-card.playing {
    border-color: #34d399;
    box-shadow: 0 0 0 1px rgba(52, 211, 153, 0.45), 0 12px 28px rgba(0, 0, 0, 0.4);
  }
  .wc-frame { position: relative; width: 100%; aspect-ratio: 2 / 3; background: #1e293b; overflow: hidden; }
  .wc-frame img { width: 100%; height: 100%; object-fit: cover; display: block; transition: transform 0.35s ease; }
  .watch-card:hover .wc-frame img { transform: scale(1.04); }
  .wc-ph {
    width: 100%; height: 100%; display: flex; flex-direction: column; align-items: center; justify-content: center;
    gap: 8px; padding: 14px; text-align: center; color: var(--muted); font-size: 0.8rem; font-weight: 600;
    background: linear-gradient(160deg, rgba(30, 41, 59, 0.9), rgba(15, 23, 42, 0.95));
  }
  .wc-type {
    position: absolute; top: 8px; left: 8px; padding: 3px 7px; border-radius: 6px;
    font-size: 0.6rem; font-weight: 800; letter-spacing: 0.08em; text-transform: uppercase;
    background: rgba(15, 23, 42, 0.82); backdrop-filter: blur(8px); border: 1px solid rgba(148, 163, 184, 0.2);
  }
  .wc-type.movie { color: #fbbf24; border-color: rgba(245, 158, 11, 0.35); }
  .wc-type.tv { color: #a5b4fc; border-color: rgba(99, 102, 241, 0.4); }
  .wc-ver {
    position: absolute; top: 8px; right: 8px; padding: 3px 7px; border-radius: 6px;
    font-size: 0.62rem; font-weight: 700;
    background: rgba(15, 23, 42, 0.82); backdrop-filter: blur(8px);
    color: #cbd5e1; border: 1px solid rgba(148, 163, 184, 0.24);
  }
  .wc-ver.emerald { color: #6ee7b7; border-color: rgba(16, 185, 129, 0.4); }
  .wc-ver.cyan { color: #67e8f9; border-color: rgba(34, 211, 238, 0.4); }
  .wc-mode {
    position: absolute; left: 8px; bottom: 10px; z-index: 2;
    display: inline-flex; align-items: center; gap: 4px; padding: 3px 7px; border-radius: 6px;
    font-size: 0.65rem; font-weight: 750; letter-spacing: 0.02em;
    background: rgba(6, 10, 22, 0.86); backdrop-filter: blur(8px);
    max-width: calc(100% - 16px); overflow: hidden; text-overflow: ellipsis; white-space: nowrap;
  }
  .wc-mode.downloaded { color: #6ee7b7; border: 1px solid rgba(16, 185, 129, 0.48); }
  .wc-mode.stream { color: #67e8f9; border: 1px solid rgba(34, 211, 238, 0.48); }
  .wc-mode.hybrid { color: #c4b5fd; border: 1px solid rgba(139, 92, 246, 0.48); }
  .wc-mode.streaming {
    color: #fff; background: rgba(8, 145, 178, 0.9); border: 1px solid rgba(103, 232, 249, 0.75);
    box-shadow: 0 0 12px rgba(34, 211, 238, 0.45);
  }
  .wc-play-circle.stream {
    background: linear-gradient(135deg, #06b6d4 0%, #6366f1 100%);
    box-shadow: 0 6px 20px rgba(6, 182, 212, 0.48);
    padding-left: 0;
  }
  .wc-play-overlay {
    position: absolute; inset: 0; display: flex; flex-direction: column; align-items: center; justify-content: center;
    gap: 7px; background: rgba(6, 10, 20, 0.62); opacity: 0; transition: opacity 0.18s ease;
    color: #fff; font-size: 0.78rem; font-weight: 700; letter-spacing: 0.03em;
  }
  .watch-card:hover .wc-play-overlay,
  .watch-card:focus-visible .wc-play-overlay { opacity: 1; }
  .wc-play-circle {
    width: 48px; height: 48px; border-radius: 99px; display: grid; place-items: center;
    background: linear-gradient(135deg, #6366f1 0%, #3b82f6 100%);
    box-shadow: 0 6px 20px rgba(99, 102, 241, 0.48); color: #fff; padding-left: 2px;
  }
  .wc-prog { position: absolute; left: 0; right: 0; bottom: 0; height: 4px; background: rgba(15, 23, 42, 0.8); }
  .wc-prog span { display: block; height: 100%; background: #34d399; }
  .wc-meta { padding: 10px 11px 12px; display: flex; flex-direction: column; gap: 4px; }
  .wc-meta strong { font-size: 0.85rem; font-weight: 650; color: #f8fafc; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
  .wc-sub { display: flex; justify-content: space-between; align-items: center; font-size: 0.72rem; color: #94a3b8; gap: 6px; }

  .lib-head { display: flex; justify-content: space-between; align-items: center; margin-bottom: 16px; }
  .empty-msg { color: var(--muted); font-size: 0.86rem; margin: 0; }
  .empty-pl { padding: 44px 20px; text-align: center; color: var(--muted); display: flex; flex-direction: column; align-items: center; gap: 10px; }
  .empty-pl h4 { margin: 4px 0 0; color: var(--text); }
  .empty-pl p { margin: 0; font-size: 0.85rem; max-width: 52ch; line-height: 1.5; }
  .empty-pl-acts { display: flex; align-items: center; justify-content: center; gap: 10px; flex-wrap: wrap; margin-top: 4px; }

  .file-list { display: flex; flex-direction: column; gap: 8px; }
  .file-row {
    display: flex; align-items: center; gap: 12px; width: 100%; text-align: left;
    padding: 11px 14px; border-radius: 10px; background: rgba(15, 23, 42, 0.65);
    border: 1px solid var(--stroke); color: var(--text); cursor: pointer; transition: all 0.14s ease;
  }
  .file-row:hover { border-color: rgba(99, 102, 241, 0.45); }
  .file-row.active { border-color: #6366f1; background: rgba(99, 102, 241, 0.14); }
  :global(.play-ic) { color: #818cf8; flex-shrink: 0; }
  .f-meta { display: flex; flex-direction: column; flex: 1; min-width: 0; }
  .f-meta strong { font-size: 0.88rem; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
  .f-meta span { font-size: 0.76rem; color: var(--muted); margin-top: 2px; overflow-wrap: anywhere; }
  .lib-head h3, .lib-head code { overflow-wrap: anywhere; }
  .pl-err-banner {
    display: flex; align-items: center; gap: 10px; flex-wrap: wrap;
    margin-top: 10px; padding: 10px 14px; border-radius: 9px;
    background: rgba(239, 68, 68, 0.12); border: 1px solid rgba(239, 68, 68, 0.38);
    color: #fca5a5; font-size: 0.83rem;
  }
  .pl-cast-note {
    display: flex; align-items: center; gap: 8px; flex-wrap: wrap;
    margin-top: 8px; padding: 8px 12px; border-radius: 9px;
    background: rgba(99, 102, 241, 0.13); border: 1px solid rgba(129, 140, 248, 0.32);
    color: #c7d2fe; font-size: 0.8rem;
  }
  .pl-issue-form {
    display: flex; align-items: center; gap: 8px; flex-wrap: wrap;
    margin-top: 10px; padding: 10px 12px; border-radius: 10px;
    background: rgba(15, 23, 42, 0.72); border: 1px solid rgba(148, 163, 184, 0.22);
  }
  .pl-issue-form select { max-width: 240px; }
  .pl-issue-form input { flex: 1; min-width: 200px; }
  .pl-party-toggle { display: none; }
  @media (max-width: 820px) {
    /* Sits above the full-screen phone player (z-index 250) and below the dialogs (255). */
    .pl-party.over-player {
      position: fixed; z-index: 252;
      top: calc(max(12px, env(safe-area-inset-top)) + 52px);
      left: max(12px, env(safe-area-inset-left));
      right: max(12px, env(safe-area-inset-right));
      display: flex; flex-direction: column; align-items: flex-end; gap: 8px;
      pointer-events: none;
    }
    .pl-party.over-player.below-error { top: calc(max(12px, env(safe-area-inset-top)) + 124px); }
    .over-player .pl-party-toggle {
      display: inline-flex; align-items: center; gap: 6px; height: 40px; padding: 0 13px;
      border-radius: 999px; border: 1px solid rgba(129, 140, 248, 0.55);
      background: rgba(15, 23, 42, 0.78); color: #e0e7ff;
      font-size: 0.8rem; font-weight: 700; cursor: pointer; pointer-events: auto;
    }
    .over-player :global(.wpb-wrap > .v-card) {
      pointer-events: auto; max-height: calc(100dvh - 190px); overflow-y: auto;
    }
    /* Only the card is hidden: reactions still float over the video while the sheet is closed. */
    .over-player:not(.open) :global(.wpb-wrap > .v-card) { display: none; }
    .player-stage {
      padding: 0;
      border: none;
      background: transparent;
      box-shadow: none;
      /* a backdrop filter would trap the full-screen phone player inside this card */
      backdrop-filter: none;
      -webkit-backdrop-filter: none;
    }
  }
  @media (max-width: 720px) {
    .pl-hide-sm { display: none; }
    .pl-header-nav { overflow-x: auto; max-width: 62vw; flex-wrap: nowrap; scrollbar-width: none; }
    .pl-header-nav::-webkit-scrollbar { display: none; }
    .pl-body { padding: 10px 10px 28px; gap: 12px; }
    .lib-head, .watch-toolbar { flex-direction: column; align-items: stretch; gap: 8px; }
    .wt-left, .wt-right { width: 100%; }
    .wt-search { flex: 1; min-width: 0; }
    .wt-s-in { width: 100%; }
    .watch-grid {
      grid-template-columns: repeat(2, minmax(0, 1fr));
      gap: 12px;
    }
    .file-row { flex-wrap: wrap; }
  }
  @media (max-width: 540px) {
    .wt-mob-lbl { display: none; }
  }
</style>
