<script module>
  // Memoize one Web Audio graph per HTMLMediaElement because createMediaElementSource can only be called once per element.
  const audioBoostGraphs = new WeakMap();

  // Browsers keep an open AudioContext alive after its video element is gone, so it has to be closed.
  export function releaseAudioBoostGraph(el, graphs = audioBoostGraphs) {
    const g = el && graphs.get(el);
    if (!g) return;
    graphs.delete(el);
    for (const node of [g.source, g.filter, g.compressor, g.makeup]) {
      try { node.disconnect(); } catch {}
    }
    try { g.ctx.close()?.catch?.(() => {}); } catch {}
  }

  export const SUBTITLE_PRESETS = [
    { id: 'default', label: 'Default' },
    { id: 'cinema_yellow', label: 'Cinema Yellow' },
    { id: 'high_contrast', label: 'High-Contrast Box' },
    { id: 'large_tv', label: 'Large Living-Room' },
    { id: 'clean_outline', label: 'Clean Outline' },
    { id: 'cyan_safe', label: 'Cyan Colorblind-Safe' },
  ];
</script>

<script>
  import { onMount, onDestroy } from 'svelte';
  import {
    Play, Pause, RotateCcw, RotateCw, Volume2, Volume1, VolumeX,
    Maximize, Minimize, Subtitles, Settings, SkipForward, X,
    Airplay, Cast, Flag, PictureInPicture2, Server, Check, Loader2,
    RefreshCw, Download, SlidersHorizontal, CheckCircle2,
    Share2, Minimize2, Moon, Sparkles,
  } from '@lucide/svelte';
  import { t } from '../lib/i18n.svelte.js';
  import { playerOnScreen } from './cinemaKeys.js';

  let {
    videoEl = $bindable(null),
    src = '',
    subURL = '',
    title = '',
    ext = '',
    sizeLabel = '',
    variant = '',
    peerName = '',
    playbackBadge = '',
    playbackReason = '',
    transcodingBusy = false,
    knownDuration = 0,
    timeOffset = 0,
    onLiveSeek = null,
    qualityOptions = [],
    activeQuality = 'auto',
    onSelectQuality = () => {},
    audioTracks = [],
    activeAudioStream = -1,
    onSelectAudio = () => {},
    audioTrackLabel = (a) => String(a?.index ?? ''),
    availableSubtitles = [],
    activeSub = '',
    onSelectSub = () => {},
    subOptionValue = (s) => s,
    subOptionLabel = (s) => String(s),
    subOffsetMs = 0,
    onChangeSubOffset = () => {},
    versions = [],
    activeVersionKey = '',
    versionKey = (v) => v,
    versionLabel = (v) => String(v),
    onSelectVersion = () => {},
    nextEpisodeTitle = '',
    onNextEpisode = null,
    skipLabel = '',
    onSkip = null,
    supportsAirPlay = false,
    airPlayActive = false,
    airPlayAvailable = false,
    supportsRemoteCast = false,
    remoteCastState = 'disconnected',
    remoteCastAvailable = false,
    castBusy = false,
    hasCastSession = false,
    onCast = () => {},
    onStopCast = () => {},
    canReportIssue = true,
    onToggleIssueForm = () => {},
    onClose = () => {},
    onMetaLoaded = () => {},
    onTimeUpdate = () => {},
    onPause = () => {},
    onEnded = () => {},
    onStall = null,
    onRetry = null,
    onError = () => {},
    autoPlay = true,
    // Optional on-demand stream controls tucked cleanly into Settings on mobile (zero HUD clutter)
    streamMeta = '',
    canSwitchSource = false,
    switchingSource = false,
    switchSourceLabel = '',
    onSwitchSource = null,
    canKeepInLibrary = false,
    keepingBusy = false,
    keptInLibrary = false,
    onKeepInLibrary = null,
    canToggleSources = false,
    sourceCount = 0,
    onToggleSources = null,
    errorMsg = '',
    // Playback superpowers: Web Audio dialogue/night boost, remembered speed, subtitle presets, mini-player, scene link, sleep timer
    audioBoost = $bindable('off'),
    onChangeAudioBoost = null,
    playbackRate = $bindable(1),
    onChangeSpeed = null,
    subtitlePreset = $bindable('default'),
    onChangeSubtitlePreset = null,
    onMinimizeMini = null,
    onShareScene = null,
    sleepTimerLabel = '',
    onOpenSleepTimer = null,
    onUserInteract = null,
  } = $props();

  let shellEl = $state(null);
  let timelineEl = $state(null);

  let playing = $state(false);
  let buffering = $state(false);
  let currentTime = $state(0);
  let duration = $state(0);
  let bufferedEnd = $state(0);
  let volume = $state(1);
  let muted = $state(false);
  let aspectMode = $state('fit'); // fit | fill
  let subSize = $state('md'); // sm | md | lg
  let isFullscreen = $state(false);
  let isMobileViewport = $state(
    typeof window !== 'undefined' && typeof window.matchMedia === 'function'
      ? window.matchMedia('(max-width: 820px)').matches
      : false,
  );
  let mobileTheater = $state(
    typeof window !== 'undefined' && typeof window.matchMedia === 'function'
      ? window.matchMedia('(max-width: 820px)').matches
      : false,
  );
  let hudVisible = $state(true);
  let openMenu = $state(''); // '' | 'subs' | 'settings'
  let upNextDismissed = $state(false);
  let hoverPct = $state(-1);
  let scrubbing = $state(false);
  let flashMsg = $state('');
  let snappedStart = false;

  let idleTimer = null;
  let flashTimer = null;
  let stallTimer = null;
  let lastProgressTime = 0;
  let hlsInstance = null;
  let attachSeq = 0;
  const SPEEDS = [0.5, 0.75, 1, 1.25, 1.5, 1.75, 2];

  const supportsPiP = $derived(
    typeof document !== 'undefined' && Boolean(document.pictureInPictureEnabled),
  );
  const isHLSSrc = $derived(Boolean(src && /\.m3u8(?:$|\?)/i.test(src)));
  const effectiveDuration = $derived(
    (onLiveSeek || Number(timeOffset) > 0) && knownDuration > 0 && Number.isFinite(knownDuration)
      ? knownDuration
      : (duration > 0 && Number.isFinite(duration) ? duration : (knownDuration > 0 && Number.isFinite(knownDuration) ? knownDuration : 0)),
  );
  const displayTime = $derived(
    scrubPreviewSec !== null
      ? Math.max(0, scrubPreviewSec)
      : Math.max(0, (Number(timeOffset) || 0) + (Number(currentTime) || 0)),
  );
  const progressPct = $derived(
    effectiveDuration > 0 ? Math.min(100, Math.max(0, (displayTime / effectiveDuration) * 100)) : 0,
  );
  const bufferedPct = $derived(
    effectiveDuration > 0 ? Math.min(100, Math.max(0, (((Number(timeOffset) || 0) + bufferedEnd) / effectiveDuration) * 100)) : 0,
  );
  const remainingSec = $derived(effectiveDuration > 0 ? Math.max(0, effectiveDuration - displayTime) : 0);
  const showUpNext = $derived(
    Boolean(onNextEpisode && nextEpisodeTitle && !upNextDismissed && effectiveDuration > 90 && remainingSec > 0 && remainingSec <= 45),
  );

  function isAppleNativeHLSBrowser() {
    if (typeof navigator === 'undefined' || typeof document === 'undefined') return false;
    const ua = (navigator.userAgent || '').toLowerCase();
    const isIOS = /iphone|ipad|ipod/.test(ua) || (navigator.platform === 'MacIntel' && navigator.maxTouchPoints > 1);
    const isChromium = /chrome\/|chromium\/|edg\/|crios\//.test(ua);
    const isFirefox = /firefox\/|fxios\//.test(ua);
    const isSafari = isIOS || (/safari\//.test(ua) && !isChromium && !isFirefox && !/android/.test(ua));
    if (!isSafari) return false;
    const v = document.createElement('video');
    return Boolean(v.canPlayType('application/vnd.apple.mpegurl')) || isIOS;
  }

  function clearStallWatchdog() {
    if (stallTimer) {
      clearTimeout(stallTimer);
      stallTimer = null;
    }
  }

  function armStallWatchdog() {
    clearStallWatchdog();
    if (!onStall || !videoEl || videoEl.paused || videoEl.ended || scrubbing || transcodingBusy) return;
    stallTimer = setTimeout(() => {
      stallTimer = null;
      if (!videoEl || videoEl.paused || videoEl.ended || scrubbing || transcodingBusy) return;
      if (buffering || videoEl.readyState < 3) {
        onStall({ currentTime: displayTime, readyState: videoEl.readyState });
      }
    }, 18000);
  }

  function destroyHLS() {
    if (hlsInstance) {
      try { hlsInstance.destroy(); } catch {}
      hlsInstance = null;
    }
  }

  function snapInitialHLSStart() {
    if (!videoEl || snappedStart || !isHLSSrc) return;
    if ((Number(timeOffset) || 0) > 0) {
      snappedStart = true;
      return;
    }
    const ct = Number(videoEl.currentTime) || 0;
    if (ct > 1.5) {
      snappedStart = true;
      try {
        videoEl.currentTime = 0;
        currentTime = 0;
      } catch {}
    }
  }

  function isWithinBuffered(el, relSec) {
    if (!el || !el.buffered || el.buffered.length === 0) return false;
    for (let i = 0; i < el.buffered.length; i++) {
      const s = el.buffered.start(i);
      const e = el.buffered.end(i);
      if (relSec >= s && relSec <= e) return true;
    }
    return false;
  }

  $effect(() => {
    // Attach media source cleanly via hls.js (Chrome/Edge/Firefox) or native <video> (Safari HLS / MP4).
    const url = src;
    const el = videoEl;
    const seq = ++attachSeq;

    clearStallWatchdog();
    destroyHLS();
    upNextDismissed = false;
    openMenu = '';
    playing = false;
    currentTime = 0;
    duration = 0;
    bufferedEnd = 0;
    lastProgressTime = 0;
    snappedStart = false;
    buffering = Boolean(url);

    if (!el) return;
    if (!url) {
      el.removeAttribute('src');
      try { el.load(); } catch {}
      buffering = false;
      return;
    }

    const wantHLS = /\.m3u8(?:$|\?)/i.test(url);
    const useNative = !wantHLS || isAppleNativeHLSBrowser();
    if (useNative) {
      el.src = url;
      try { el.load(); } catch {}
      if (autoPlay) {
        el.play?.().catch(() => {});
      }
      return;
    }

    // Non-Safari HLS: dynamically load hls.js (bundled under 'self', zero CDN) for MSE fMP4 HLS playback.
    let mediaRecoveries = 0;
    let netRecoveries = 0;
    el.removeAttribute('src');
    try { el.load(); } catch {}
    import('hls.js')
      .then(({ default: Hls }) => {
        if (seq !== attachSeq || !videoEl || videoEl !== el) return;
        if (!Hls || !Hls.isSupported()) {
          // Fallback to native src if MSE is unavailable in this environment.
          el.src = url;
          try { el.load(); } catch {}
          if (autoPlay) el.play?.().catch(() => {});
          return;
        }
        const hls = new Hls({
          startPosition: 0,
          enableWorker: true,
          lowLatencyMode: false,
          maxBufferLength: 30,
          maxMaxBufferLength: 60,
          backBufferLength: 60,
          fragLoadingTimeOut: 30000,
          manifestLoadingTimeOut: 20000,
          levelLoadingTimeOut: 20000,
          xhrSetup(xhr) {
            xhr.withCredentials = true;
          },
        });
        hlsInstance = hls;
        hls.on(Hls.Events.MANIFEST_PARSED, () => {
          if (seq !== attachSeq) return;
          if (autoPlay) {
            el.play?.().catch(() => {});
          }
        });
        hls.on(Hls.Events.ERROR, (_evt, data) => {
          if (seq !== attachSeq || !data?.fatal) return;
          const httpCode = Number(data?.response?.code || 0);
          if (data.type === Hls.ErrorTypes.MEDIA_ERROR && mediaRecoveries < 2) {
            mediaRecoveries++;
            hls.recoverMediaError();
            return;
          }
          if (data.type === Hls.ErrorTypes.NETWORK_ERROR && netRecoveries < 2 && httpCode !== 404 && httpCode !== 410 && httpCode !== 503) {
            netRecoveries++;
            hls.startLoad();
            return;
          }
          destroyHLS();
          buffering = false;
          onError(data);
        });
        hls.loadSource(url);
        hls.attachMedia(el);
      })
      .catch((e) => {
        if (seq !== attachSeq) return;
        onError(e);
      });
  });

  function fmtTime(sec) {
    if (!Number.isFinite(sec) || sec < 0) return '0:00';
    const total = Math.floor(sec);
    const h = Math.floor(total / 3600);
    const m = Math.floor((total % 3600) / 60);
    const s = total % 60;
    const ss = String(s).padStart(2, '0');
    if (h > 0) return `${h}:${String(m).padStart(2, '0')}:${ss}`;
    return `${m}:${ss}`;
  }

  function flash(msg) {
    flashMsg = msg;
    if (flashTimer) clearTimeout(flashTimer);
    flashTimer = setTimeout(() => { flashMsg = ''; }, 900);
  }

  // Controls stay up while a keyboard user is on one of them, so the focus ring never goes invisible.
  function keyboardFocusInHud() {
    const el = document.activeElement;
    return Boolean(shellEl && el && el !== shellEl && shellEl.contains(el) && el.matches?.(':focus-visible'));
  }

  function wakeHud() {
    onUserInteract?.();
    showHud();
  }

  // Shows the controls without counting as a sign that somebody is there.
  function showHud() {
    hudVisible = true;
    if (idleTimer) clearTimeout(idleTimer);
    if (playing && !openMenu && !scrubbing) {
      idleTimer = setTimeout(() => {
        if (keyboardFocusInHud()) { showHud(); return; }
        if (playing && !openMenu && !scrubbing) hudVisible = false;
      }, 3000);
    }
  }

  function togglePlay() {
    if (!videoEl) return;
    if (videoEl.paused || videoEl.ended) {
      videoEl.play().catch(() => {});
      flash(t('Play'));
    } else {
      videoEl.pause();
      flash(t('Paused'));
    }
    wakeHud();
  }

  // A seek the viewer made settles the start position, so the stream start snap never undoes it.
  function seekLocal(sec) {
    snappedStart = true;
    videoEl.currentTime = sec;
    currentTime = sec;
  }

  function seekBy(delta) {
    if (!videoEl) return;
    if (!onLiveSeek && Number.isFinite(videoEl.duration) && videoEl.duration > 0 && !timeOffset) {
      const next = Math.min(videoEl.duration, Math.max(0, videoEl.currentTime + delta));
      seekLocal(next);
      flash(delta > 0 ? `+${delta}s` : `${delta}s`);
      wakeHud();
      return;
    }
    const nextRel = (Number(videoEl.currentTime) || 0) + delta;
    if (nextRel >= 0 && isWithinBuffered(videoEl, nextRel)) {
      seekLocal(nextRel);
      flash(delta > 0 ? `+${delta}s` : `${delta}s`);
      wakeHud();
      return;
    }
    if (effectiveDuration > 0 && onLiveSeek) {
      const nextAbs = Math.min(effectiveDuration - 2, Math.max(0, displayTime + delta));
      flash(delta > 0 ? `+${delta}s` : `${delta}s`);
      onLiveSeek(nextAbs);
      wakeHud();
    }
  }

  function setVol(v) {
    const clamped = Math.min(1, Math.max(0, Number(v)));
    volume = clamped;
    muted = clamped === 0;
    if (videoEl) {
      videoEl.volume = clamped;
      videoEl.muted = muted;
    }
    wakeHud();
  }

  function toggleMute() {
    if (!videoEl) return;
    if (muted || volume === 0) {
      muted = false;
      if (volume === 0) volume = 0.8;
      videoEl.muted = false;
      videoEl.volume = volume;
      flash(`${Math.round(volume * 100)}%`);
    } else {
      muted = true;
      videoEl.muted = true;
      flash(t('Muted'));
    }
    wakeHud();
  }

  function setSpeed(rate) {
    const nextRate = Number(rate) || 1;
    playbackRate = nextRate;
    if (videoEl) videoEl.playbackRate = nextRate;
    onChangeSpeed?.(nextRate);
    flash(`${nextRate}×`);
    wakeHud();
  }

  function applyAudioBoostGraph(el, mode) {
    if (!el || typeof window === 'undefined') return;
    const normalized = mode === 'dialogue' || mode === 'night' ? mode : 'off';
    if (normalized === 'off' && !audioBoostGraphs.has(el)) return;
    try {
      let g = audioBoostGraphs.get(el);
      if (!g) {
        const AudioCtx = window.AudioContext || window['webkitAudioContext'];
        if (!AudioCtx) return;
        const ctx = new AudioCtx();
        const source = ctx.createMediaElementSource(el);
        const filter = ctx.createBiquadFilter();
        filter.type = 'peaking';
        filter.frequency.value = 2200;
        filter.Q.value = 1.0;
        const compressor = ctx.createDynamicsCompressor();
        compressor.threshold.value = -28;
        compressor.knee.value = 18;
        compressor.attack.value = 0.003;
        compressor.release.value = 0.25;
        const makeup = ctx.createGain();
        g = { ctx, source, filter, compressor, makeup, activeMode: '' };
        audioBoostGraphs.set(el, g);
      }
      try { g.source.disconnect(); } catch {}
      try { g.filter.disconnect(); } catch {}
      try { g.compressor.disconnect(); } catch {}
      try { g.makeup.disconnect(); } catch {}

      if (normalized === 'off') {
        g.source.connect(g.ctx.destination);
        g.activeMode = 'off';
        return;
      }

      if (g.ctx.state === 'suspended') {
        g.ctx.resume?.().catch(() => {});
      }
      const isNight = normalized === 'night';
      g.filter.type = 'peaking';
      g.filter.frequency.value = 2200;
      g.filter.Q.value = 1.0;
      g.filter.gain.value = isNight ? 5.5 : 4.5;

      g.compressor.threshold.value = -28;
      g.compressor.knee.value = 18;
      g.compressor.ratio.value = isNight ? 6 : 3.5;
      g.compressor.attack.value = 0.003;
      g.compressor.release.value = 0.25;

      g.makeup.gain.value = isNight ? 1.45 : 1.25;

      g.source.connect(g.filter);
      g.filter.connect(g.compressor);
      g.compressor.connect(g.makeup);
      g.makeup.connect(g.ctx.destination);
      g.activeMode = normalized;
    } catch {
      // Fail safe if browser blocks Web Audio or media element is restricted.
    }
  }

  function selectAudioBoost(nextMode) {
    const normalized = nextMode === 'dialogue' || nextMode === 'night' ? nextMode : 'off';
    audioBoost = normalized;
    if (videoEl) applyAudioBoostGraph(videoEl, normalized);
    onChangeAudioBoost?.(normalized);
    const lbl = normalized === 'night'
      ? t('Night Mode')
      : normalized === 'dialogue'
        ? t('Clear Dialogue')
        : t('Audio Boost Off');
    flash(lbl);
    wakeHud();
  }

  function cycleAudioBoost() {
    const order = ['off', 'dialogue', 'night'];
    const idx = order.indexOf(audioBoost);
    selectAudioBoost(order[(idx + 1) % order.length]);
  }

  function selectSubtitlePreset(presetId) {
    subtitlePreset = presetId || 'default';
    onChangeSubtitlePreset?.(subtitlePreset);
    wakeHud();
  }

  function nudgeSubtitleOffset(targetMs) {
    const clamped = Math.max(-10000, Math.min(10000, Math.round(targetMs)));
    const deltaSec = (clamped - (Number(subOffsetMs) || 0)) / 1000;
    if (videoEl && Math.abs(deltaSec) > 0.001) {
      try {
        for (const tr of Array.from(videoEl.textTracks || [])) {
          for (const cue of Array.from(tr.cues || [])) {
            const nextStart = Math.max(0, cue.startTime + deltaSec);
            const nextEnd = Math.max(nextStart + 0.05, cue.endTime + deltaSec);
            cue.startTime = nextStart;
            cue.endTime = nextEnd;
          }
        }
      } catch {}
    }
    onChangeSubOffset(clamped);
    wakeHud();
  }

  $effect(() => {
    const el = videoEl;
    const rate = Number(playbackRate) || 1;
    if (el && Math.abs((el.playbackRate || 1) - rate) > 0.01) {
      try { el.playbackRate = rate; } catch {}
    }
  });

  $effect(() => {
    const el = videoEl;
    const mode = audioBoost;
    if (el) applyAudioBoostGraph(el, mode);
  });

  $effect(() => {
    const el = videoEl;
    return () => releaseAudioBoostGraph(el);
  });

  function toggleAspect() {
    aspectMode = aspectMode === 'fit' ? 'fill' : 'fit';
    flash(aspectMode === 'fill' ? t('Fill Screen') : t('Original Fit'));
    wakeHud();
  }

  async function togglePiP() {
    if (!videoEl || !supportsPiP) return;
    try {
      if (document.pictureInPictureElement) {
        await document.exitPictureInPicture();
      } else {
        await videoEl.requestPictureInPicture();
      }
    } catch {}
    openMenu = '';
  }

  onMount(() => {
    if (typeof window === 'undefined' || typeof window.matchMedia !== 'function') return;
    const mq = window.matchMedia('(max-width: 820px)');
    const sync = () => {
      isMobileViewport = mq.matches;
      if (mq.matches) mobileTheater = true;
    };
    sync();
    mq.addEventListener?.('change', sync);
    return () => mq.removeEventListener?.('change', sync);
  });

  $effect(() => {
    if (typeof document === 'undefined') return;
    if (mobileTheater && isMobileViewport && !isFullscreen) {
      const prevOverflow = document.body.style.overflow;
      document.body.style.overflow = 'hidden';
      return () => {
        document.body.style.overflow = prevOverflow;
      };
    }
  });

  export function enterFullscreen() {
    if (typeof document === 'undefined') return;
    if (isMobileViewport) mobileTheater = true;
    if (document.fullscreenElement || document.webkitFullscreenElement) return;
    const target = shellEl || videoEl;
    if (!target) return;
    try {
      if (typeof target.requestFullscreen === 'function') {
        const lockLandscape = () => {
          if (isMobileViewport && typeof screen !== 'undefined' && screen.orientation?.lock) {
            screen.orientation.lock('landscape').catch(() => {});
          }
        };
        const p = target.requestFullscreen();
        if (p && typeof p.then === 'function') {
          p.then(lockLandscape).catch(() => {});
        } else {
          lockLandscape();
        }
      } else if (typeof target.webkitRequestFullscreen === 'function') {
        target.webkitRequestFullscreen();
      } else if (videoEl && typeof videoEl.webkitEnterFullscreen === 'function') {
        videoEl.webkitEnterFullscreen();
      }
    } catch {}
  }

  export async function exitFullscreen() {
    if (typeof document === 'undefined') return;
    if (typeof screen !== 'undefined' && screen.orientation?.unlock) {
      try { screen.orientation.unlock(); } catch {}
    }
    if (!document.fullscreenElement && !document.webkitFullscreenElement) return;
    try {
      if (typeof document.exitFullscreen === 'function') {
        await document.exitFullscreen().catch(() => {});
      } else if (typeof document.webkitExitFullscreen === 'function') {
        document.webkitExitFullscreen();
      }
    } catch {}
  }

  function toggleFullscreen() {
    if (isFullscreen) {
      exitFullscreen();
    } else {
      enterFullscreen();
    }
    wakeHud();
  }

  function handleVideoTap() {
    if (openMenu) {
      openMenu = '';
      wakeHud();
      return;
    }
    if (isMobileViewport) {
      if (hudVisible) {
        if (playing) hudVisible = false;
      } else {
        wakeHud();
      }
      return;
    }
    togglePlay();
  }

  function syncFullscreenState() {
    if (typeof document === 'undefined') return;
    const fsEl = document.fullscreenElement || document.webkitFullscreenElement;
    isFullscreen = Boolean(fsEl && (fsEl === shellEl || fsEl === videoEl));
    showHud();
  }

  let pendingLiveSeekSec = -1;
  let scrubPreviewSec = $state(null);

  function seekToClientX(clientX, commit = false) {
    if (!timelineEl || !videoEl || !effectiveDuration) return;
    const rect = timelineEl.getBoundingClientRect();
    const ratio = Math.min(1, Math.max(0, (clientX - rect.left) / rect.width));
    const tSec = ratio * effectiveDuration;
    if (!onLiveSeek && Number.isFinite(videoEl.duration) && videoEl.duration > 0 && !timeOffset) {
      scrubPreviewSec = null;
      seekLocal(tSec);
      return;
    }
    // Live HLS / fMP4 stream: seek locally only when target is genuinely inside an active buffered range.
    const rel = tSec - (Number(timeOffset) || 0);
    if (rel >= 0 && isWithinBuffered(videoEl, rel)) {
      scrubPreviewSec = null;
      seekLocal(rel);
      pendingLiveSeekSec = -1;
      return;
    }
    pendingLiveSeekSec = tSec;
    scrubPreviewSec = tSec;
    if (commit && onLiveSeek) {
      onLiveSeek(tSec);
      pendingLiveSeekSec = -1;
    }
  }

  function onTimelinePointerDown(e) {
    if (!effectiveDuration) return;
    scrubbing = true;
    timelineEl?.setPointerCapture?.(e.pointerId);
    seekToClientX(e.clientX, false);
    wakeHud();
  }

  function onTimelinePointerMove(e) {
    if (!timelineEl || !effectiveDuration) return;
    const rect = timelineEl.getBoundingClientRect();
    hoverPct = Math.min(1, Math.max(0, (e.clientX - rect.left) / rect.width));
    if (scrubbing) seekToClientX(e.clientX, false);
  }

  function onTimelinePointerUp(e) {
    if (!scrubbing) return;
    scrubbing = false;
    timelineEl?.releasePointerCapture?.(e.pointerId);
    if (pendingLiveSeekSec >= 0 && onLiveSeek) {
      const target = pendingLiveSeekSec;
      pendingLiveSeekSec = -1;
      scrubPreviewSec = target;
      onLiveSeek(target);
    } else if (pendingLiveSeekSec < 0) {
      scrubPreviewSec = null;
    }
    wakeHud();
  }

  function onKeyDown(e) {
    const target = e.target;
    const tag = target?.tagName;
    if (tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT' || target?.isContentEditable) return;
    if (e.metaKey || e.ctrlKey || e.altKey) return;
    if (!playerOnScreen(shellEl, isFullscreen)) return;
    if (!isFullscreen && shellEl && target instanceof Node && target !== document.body && target !== document.documentElement && !shellEl.contains(target) && !target.contains(shellEl)) {
      return;
    }
    if (!isFullscreen && (target === document.body || target === document.documentElement)) {
      const dialogs = document.querySelectorAll('[role="dialog"], [role="alertdialog"]');
      for (const dlg of dialogs) {
        if (!dlg.contains(shellEl) && !shellEl.contains(dlg)) return;
      }
    }
    if (e.key === ' ' && (tag === 'BUTTON' || tag === 'A' || tag === 'SUMMARY' || target?.closest?.('button, a, [role="button"]'))) {
      return;
    }
    switch (e.key) {
      case ' ':
      case 'k':
      case 'K':
        e.preventDefault();
        togglePlay();
        break;
      case 'ArrowLeft':
      case 'j':
      case 'J':
        e.preventDefault();
        seekBy(-10);
        break;
      case 'ArrowRight':
        e.preventDefault();
        seekBy(10);
        break;
      case 'l':
      case 'L':
        e.preventDefault();
        seekBy(30);
        break;
      case 'ArrowUp':
        e.preventDefault();
        setVol(volume + 0.1);
        flash(`${Math.round(Math.min(1, volume) * 100)}%`);
        break;
      case 'ArrowDown':
        e.preventDefault();
        setVol(volume - 0.1);
        flash(`${Math.round(Math.max(0, volume) * 100)}%`);
        break;
      case 'm':
      case 'M':
        e.preventDefault();
        toggleMute();
        break;
      case 'f':
      case 'F':
        e.preventDefault();
        toggleFullscreen();
        break;
      case 'c':
      case 'C':
        if (availableSubtitles.length > 0) {
          e.preventDefault();
          openMenu = openMenu === 'subs' ? '' : 'subs';
          wakeHud();
        }
        break;
      case 'n':
      case 'N':
        if (onNextEpisode) {
          e.preventDefault();
          onNextEpisode();
        }
        break;
      case 'Escape':
        if (openMenu) {
          e.preventDefault();
          openMenu = '';
        }
        break;
    }
  }

  function handleVideoMeta() {
    if (videoEl) {
      duration = Number.isFinite(videoEl.duration) ? videoEl.duration : 0;
      snapInitialHLSStart();
      videoEl.playbackRate = playbackRate;
      videoEl.volume = volume;
      videoEl.muted = muted;
    }
    const at = videoEl?.currentTime;
    onMetaLoaded();
    if (videoEl && videoEl.currentTime !== at) snappedStart = true; // the page picked the spot to start from
  }

  function handleCanPlay() {
    snapInitialHLSStart();
    // A blocked autoplay leaves the video paused without a pause event; show the play button.
    if (videoEl?.paused) buffering = false;
  }

  function handleVideoTime() {
    if (videoEl) {
      const ct = videoEl.currentTime || 0;
      currentTime = ct;
      if (scrubPreviewSec !== null && !scrubbing && !transcodingBusy && ct > 0.05) {
        scrubPreviewSec = null;
      }
      if (Math.abs(ct - lastProgressTime) > 0.05) {
        lastProgressTime = ct;
        buffering = false;
        clearStallWatchdog();
      }
      if (!snappedStart && isHLSSrc && ct > 0.1 && ct <= 1.5 && (Number(timeOffset) || 0) === 0) {
        snappedStart = true;
      }
      if (Number.isFinite(videoEl.duration)) duration = videoEl.duration;
      if (videoEl.buffered && videoEl.buffered.length > 0) {
        bufferedEnd = videoEl.buffered.end(videoEl.buffered.length - 1);
      }
    }
    onTimeUpdate();
  }

  // Drop focus from a control after a mouse click so Space plays or pauses instead of pressing it again.
  function releaseClickedControl(e) {
    if (e.detail === 0) return;
    const btn = e.target?.closest?.('button');
    if (btn && !btn.closest('.cp-popover')) btn.blur();
  }

  $effect(() => {
    const el = shellEl;
    if (!el) return;
    el.addEventListener('click', releaseClickedControl);
    return () => el.removeEventListener('click', releaseClickedControl);
  });

  function handleReportClick() {
    openMenu = '';
    if (isFullscreen) exitFullscreen();
    onToggleIssueForm();
  }

  onDestroy(() => {
    attachSeq++;
    destroyHLS();
    clearStallWatchdog();
    if (idleTimer) clearTimeout(idleTimer);
    if (flashTimer) clearTimeout(flashTimer);
  });
</script>

<svelte:window onkeydown={onKeyDown} />
<svelte:document
  onfullscreenchange={syncFullscreenState}
  onwebkitfullscreenchange={syncFullscreenState}
/>

<!-- svelte-ignore a11y_no_static_element_interactions -->
<div
  bind:this={shellEl}
  class="cp-shell sub-{subSize} sub-preset-{subtitlePreset || 'default'}"
  class:cp-fs={isFullscreen}
  class:cp-mobile-theater={mobileTheater && isMobileViewport && !isFullscreen}
  class:cp-idle={!hudVisible && playing}
  onmousemove={wakeHud}
  ontouchstart={wakeHud}
  onfocusin={wakeHud}
  onmouseleave={() => { if (playing && !openMenu && !scrubbing && !keyboardFocusInHud()) hudVisible = false; }}
>
  <!-- svelte-ignore a11y_media_has_caption -->
  <video
    bind:this={videoEl}
    class="cp-video"
    class:cp-fill={aspectMode === 'fill'}
    playsinline
    crossorigin="anonymous"
    x-webkit-airplay="allow"
    airplay="allow"
    onclick={handleVideoTap}
    ondblclick={toggleFullscreen}
    onloadedmetadata={handleVideoMeta}
    onloadeddata={snapInitialHLSStart}
    oncanplay={handleCanPlay}
    ontimeupdate={handleVideoTime}
    onplay={() => {
      playing = true;
      if (videoEl && audioBoost !== 'off') applyAudioBoostGraph(videoEl, audioBoost);
      showHud();
    }}
    onpause={() => { playing = false; buffering = false; clearStallWatchdog(); hudVisible = true; onPause(); }}
    onwaiting={() => { buffering = true; armStallWatchdog(); }}
    onstalled={() => { if (playing) { buffering = true; armStallWatchdog(); } }}
    onplaying={() => { snapInitialHLSStart(); playing = true; buffering = false; clearStallWatchdog(); }}
    onended={() => { playing = false; buffering = false; clearStallWatchdog(); hudVisible = true; onEnded(); }}
    onerror={(e) => { if (hlsInstance) return; onError(e); }}
  >
    {#if subURL}
      <track kind="subtitles" label={t('Subtitles')} src={subURL} default />
    {/if}
  </video>

  {#if transcodingBusy}
    <div class="cp-center-state cp-prep-state" aria-label={t('Preparing live stream…')}>
      <Loader2 size={40} class="cp-spin" />
      <span>{t('Preparing live stream…')}</span>
    </div>
  {:else if errorMsg}
    <!-- the error overlay below replaces the centre controls -->
  {:else if buffering}
    <div class="cp-center-state" aria-label={t('Buffering')}>
      <Loader2 size={44} class="cp-spin" />
    </div>
  {:else if isMobileViewport && hudVisible}
    <div class="cp-mobile-center" aria-label={t('Playback controls')}>
      <button type="button" class="cp-mob-skip" aria-label={t('Back 10s')} onclick={() => seekBy(-10)}>
        <RotateCcw size={22} />
        <span>10</span>
      </button>
      <button type="button" class="cp-mob-play" aria-label={playing ? t('Pause') : t('Play')} onclick={togglePlay}>
        {#if playing}<Pause size={30} />{:else}<Play size={30} />{/if}
      </button>
      <button type="button" class="cp-mob-skip" aria-label={t('Forward 30s')} onclick={() => seekBy(30)}>
        <RotateCw size={22} />
        <span>30</span>
      </button>
    </div>
  {:else if !playing && hudVisible}
    <button type="button" class="cp-big-play" aria-label={t('Play')} onclick={togglePlay}>
      <Play size={34} />
    </button>
  {/if}

  {#if flashMsg}
    <div class="cp-flash" role="status" aria-live="polite">{flashMsg}</div>
  {/if}

  {#if errorMsg}
    <div class="cp-err-overlay" role="alert">
      <span>{errorMsg.charAt(0).toUpperCase() + errorMsg.slice(1)}</span>
      {#if onRetry}
        <button type="button" class="cp-pill-btn" onclick={() => onRetry()}>
          <RefreshCw size={13} /> {t('Try Again')}
        </button>
      {/if}
      <button type="button" class="cp-pill-btn" onclick={() => { exitFullscreen(); onClose(); }}>
        <X size={13} /> {t('Close')}
      </button>
    </div>
  {/if}

  {#if showUpNext}
    <div class="cp-upnext">
      <div class="cp-upnext-meta">
        <span class="cp-upnext-kicker">{t('Up Next')}</span>
        <strong>{nextEpisodeTitle}</strong>
      </div>
      <div class="cp-upnext-actions">
        <button type="button" class="cp-btn-primary" onclick={() => onNextEpisode?.()}>
          <SkipForward size={14} /> {t('Play Next')}
        </button>
        <button type="button" class="cp-ic-btn" aria-label={t('Dismiss')} onclick={() => (upNextDismissed = true)}>
          <X size={14} />
        </button>
      </div>
    </div>
  {/if}

  {#if skipLabel && !showUpNext}
    <button type="button" class="cp-skip" onclick={() => onSkip?.()}>
      {skipLabel} <SkipForward size={14} />
    </button>
  {/if}

  <!-- Top Cinema Overlay Bar -->
  <div class="cp-top" class:cp-hidden={!hudVisible}>
    <div class="cp-top-left">
      <button type="button" class="cp-ic-btn" aria-label={t('Close Player')} title={t('Close Player')} onclick={() => { exitFullscreen(); onClose(); }}>
        <X size={18} />
      </button>
      <div class="cp-title-block">
        <strong class="cp-title">{title}</strong>
        <div class="cp-badges">
          {#if ext}<span class="cp-badge gold tnum">{ext.toUpperCase()}{sizeLabel ? ` · ${sizeLabel}` : ''}</span>{/if}
          {#if playbackBadge}<span class="cp-badge cyan" title={playbackReason || playbackBadge}>{playbackBadge}</span>{/if}
          {#if variant}<span class="cp-badge indigo">{variant}</span>{/if}
          {#if peerName}<span class="cp-badge emerald"><Server size={11} /> {peerName}</span>{/if}
        </div>
      </div>
    </div>
    <div class="cp-top-right">
      <button
        type="button"
        class="cp-pill-btn cp-desk-only"
        class:active={audioBoost !== 'off'}
        aria-pressed={audioBoost !== 'off'}
        title={t('Client-side Clear Dialogue & Night Mode audio boost')}
        onclick={cycleAudioBoost}
      >
        <Sparkles size={13} />
        <span>
          {audioBoost === 'night'
            ? t('Night Mode')
            : audioBoost === 'dialogue'
              ? t('Clear Dialogue')
              : t('Audio Boost')}
        </span>
      </button>
      {#if onOpenSleepTimer}
        <button
          type="button"
          class="cp-pill-btn cp-desk-only"
          class:active={Boolean(sleepTimerLabel)}
          aria-pressed={Boolean(sleepTimerLabel)}
          title={t('Sleep Timer')}
          onclick={() => { if (isFullscreen) exitFullscreen(); onOpenSleepTimer(); }}
        >
          <Moon size={13} />
          <span>{sleepTimerLabel || t('Sleep')}</span>
        </button>
      {/if}
      {#if onShareScene}
        <button
          type="button"
          class="cp-pill-btn cp-desk-only"
          title={t('Copy scene timestamp link')}
          onclick={() => onShareScene(displayTime)}
        >
          <Share2 size={13} />
          <span class="tnum">{fmtTime(displayTime)}</span>
        </button>
      {/if}
      {#if onMinimizeMini}
        <button
          type="button"
          class="cp-ic-btn"
          title={t('Minimize to Mini-Player')}
          aria-label={t('Minimize to Mini-Player')}
          onclick={() => { if (isFullscreen) exitFullscreen(); onMinimizeMini(displayTime); }}
        >
          <Minimize2 size={15} />
        </button>
      {/if}
      {#if supportsAirPlay}
        <button
          type="button"
          class="cp-pill-btn"
          class:active={airPlayActive} aria-pressed={airPlayActive}
          disabled={castBusy}
          title={airPlayAvailable ? t('Stream to Apple TV or AirPlay display') : t('Open AirPlay device picker')}
          onclick={() => onCast('airplay')}
        >
          <Airplay size={14} /> {airPlayActive ? t('AirPlay Active') : t('AirPlay')}
        </button>
      {/if}
      {#if supportsRemoteCast}
        <button
          type="button"
          class="cp-pill-btn"
          class:active={remoteCastState === 'connected'} aria-pressed={remoteCastState === 'connected'}
          disabled={castBusy}
          title={remoteCastAvailable ? t('Cast to Chromecast or Google TV') : t('Search for Chromecast devices on your network')}
          onclick={() => onCast('chromecast')}
        >
          <Cast size={14} /> {remoteCastState === 'connected' ? t('Casting') : t('Cast')}
        </button>
      {/if}
      {#if hasCastSession}
        <button type="button" class="cp-pill-btn" onclick={onStopCast}>{t('Local Playback')}</button>
      {/if}
      {#if canReportIssue}
        <button type="button" class="cp-ic-btn" title={t('Report Issue')} aria-label={t('Report Issue')} onclick={handleReportClick}>
          <Flag size={15} />
        </button>
      {/if}
    </div>
  </div>

  <!-- Glassmorphic In-Player Popovers (work seamlessly inside fullscreen!) -->
  {#if openMenu === 'subs'}
    <div class="cp-popover" role="dialog" aria-label={t('Subtitles')}>
      <div class="cp-pop-head">
        <strong><Subtitles size={14} /> {t('Subtitles')}</strong>
        <button type="button" class="cp-ic-btn sm" aria-label={t('Close')} onclick={() => (openMenu = '')}><X size={13} /></button>
      </div>
      <div class="cp-pop-list">
        <button type="button" class="cp-pop-item" class:selected={!activeSub} onclick={() => onSelectSub('')}>
          <span>{t('Off')}</span>
          {#if !activeSub}<Check size={14} />{/if}
        </button>
        {#each availableSubtitles as s (subOptionValue(s))}
          {@const val = subOptionValue(s)}
          <button type="button" class="cp-pop-item" class:selected={activeSub === val} onclick={() => onSelectSub(val)}>
            <span>{subOptionLabel(s)}</span>
            {#if activeSub === val}<Check size={14} />{/if}
          </button>
        {/each}
      </div>
      {#if activeSub}
        <div class="cp-pop-sep"></div>
        <div class="cp-pop-row">
          <span class="cp-pop-lbl">{t('Sync Offset')}</span>
          <span class="tnum cp-pop-val">{subOffsetMs >= 0 ? '+' : ''}{(subOffsetMs / 1000).toFixed(1)}s</span>
        </div>
        <div class="cp-chip-row">
          <button type="button" class="cp-chip" onclick={() => nudgeSubtitleOffset(subOffsetMs - 500)}>-0.5s</button>
          <button type="button" class="cp-chip" onclick={() => nudgeSubtitleOffset(subOffsetMs - 100)}>-0.1s</button>
          <button type="button" class="cp-chip" onclick={() => nudgeSubtitleOffset(0)}>{t('Reset')}</button>
          <button type="button" class="cp-chip" onclick={() => nudgeSubtitleOffset(subOffsetMs + 100)}>+0.1s</button>
          <button type="button" class="cp-chip" onclick={() => nudgeSubtitleOffset(subOffsetMs + 500)}>+0.5s</button>
        </div>
      {/if}
      <div class="cp-pop-sep"></div>
      <div class="cp-pop-lbl">{t('Subtitle Style')}</div>
      <div class="cp-chip-row wrap">
        {#each SUBTITLE_PRESETS as sp (sp.id)}
          <button
            type="button"
            class="cp-chip"
            class:active={subtitlePreset === sp.id}
            aria-pressed={subtitlePreset === sp.id}
            onclick={() => selectSubtitlePreset(sp.id)}
          >
            {t(sp.label)}
          </button>
        {/each}
      </div>
      <div class="cp-pop-sep"></div>
      <div class="cp-pop-row">
        <span class="cp-pop-lbl">{t('Subtitle Size')}</span>
        <div class="cp-chip-row">
          <button type="button" class="cp-chip" class:active={subSize === 'sm'} aria-pressed={subSize === 'sm'} onclick={() => (subSize = 'sm')}>{t('Small')}</button>
          <button type="button" class="cp-chip" class:active={subSize === 'md'} aria-pressed={subSize === 'md'} onclick={() => (subSize = 'md')}>{t('Medium')}</button>
          <button type="button" class="cp-chip" class:active={subSize === 'lg'} aria-pressed={subSize === 'lg'} onclick={() => (subSize = 'lg')}>{t('Large')}</button>
        </div>
      </div>
    </div>
  {:else if openMenu === 'settings'}
    <div class="cp-popover" role="dialog" aria-label={t('Playback Settings')}>
      <div class="cp-pop-head">
        <strong><Settings size={14} /> {t('Playback Settings')}</strong>
        <button type="button" class="cp-ic-btn sm" aria-label={t('Close')} onclick={() => (openMenu = '')}><X size={13} /></button>
      </div>
      {#if qualityOptions.length > 0}
        <div class="cp-pop-lbl">{t('Video Quality')}</div>
        <div class="cp-pop-list">
          {#each qualityOptions.filter((q) => q.available !== false) as q (q.id)}
            <button
              type="button"
              class="cp-pop-item"
              class:selected={activeQuality === q.id}
              onclick={() => { openMenu = ''; onSelectQuality(q.id, videoEl?.currentTime || 0); }}
            >
              <span>{t(q.label)}</span>
              {#if activeQuality === q.id}<Check size={14} />{/if}
            </button>
          {/each}
        </div>
        <div class="cp-pop-sep"></div>
      {/if}

      {#if audioTracks.length > 1}
        <div class="cp-pop-lbl">{t('Audio')}</div>
        <div class="cp-pop-list">
          {#each audioTracks as a (a.index)}
            <button
              type="button"
              class="cp-pop-item"
              class:selected={activeAudioStream === a.index}
              onclick={() => { openMenu = ''; onSelectAudio(a.index, videoEl?.currentTime || 0); }}
            >
              <span>{audioTrackLabel(a)}</span>
              {#if activeAudioStream === a.index}<Check size={14} />{/if}
            </button>
          {/each}
        </div>
        <div class="cp-pop-sep"></div>
      {/if}

      <div class="cp-pop-lbl">{t('Audio Boost')}</div>
      <div class="cp-chip-row wrap">
        <button
          type="button"
          class="cp-chip"
          class:active={audioBoost === 'off'}
          aria-pressed={audioBoost === 'off'}
          onclick={() => selectAudioBoost('off')}
        >
          {t('Off')}
        </button>
        <button
          type="button"
          class="cp-chip"
          class:active={audioBoost === 'dialogue'}
          aria-pressed={audioBoost === 'dialogue'}
          onclick={() => selectAudioBoost('dialogue')}
        >
          {t('Clear Dialogue')}
        </button>
        <button
          type="button"
          class="cp-chip"
          class:active={audioBoost === 'night'}
          aria-pressed={audioBoost === 'night'}
          onclick={() => selectAudioBoost('night')}
        >
          {t('Night Mode')}
        </button>
      </div>

      <div class="cp-pop-sep"></div>
      <div class="cp-pop-lbl">{t('Playback Speed')}</div>
      <div class="cp-chip-row wrap">
        {#each SPEEDS as sp (sp)}
          <button type="button" class="cp-chip" class:active={playbackRate === sp} aria-pressed={playbackRate === sp} onclick={() => setSpeed(sp)}>{sp}×</button>
        {/each}
      </div>

      {#if versions.length > 1}
        <div class="cp-pop-sep"></div>
        <div class="cp-pop-lbl">{t('Version')}</div>
        <div class="cp-pop-list">
          {#each versions as v (versionKey(v))}
            {@const k = versionKey(v)}
            <button
              type="button"
              class="cp-pop-item"
              class:selected={activeVersionKey === k}
              onclick={() => { openMenu = ''; onSelectVersion(v, videoEl?.currentTime || 0); }}
            >
              <span>{versionLabel(v)}</span>
              {#if activeVersionKey === k}<Check size={14} />{/if}
            </button>
          {/each}
        </div>
      {/if}

      <div class="cp-pop-sep"></div>
      <div class="cp-pop-row">
        <span class="cp-pop-lbl">{t('Screen Fit')}</span>
        <div class="cp-chip-row">
          <button type="button" class="cp-chip" class:active={aspectMode === 'fit'} aria-pressed={aspectMode === 'fit'} onclick={() => { aspectMode = 'fit'; }}>{t('Original Fit')}</button>
          <button type="button" class="cp-chip" class:active={aspectMode === 'fill'} aria-pressed={aspectMode === 'fill'} onclick={() => { aspectMode = 'fill'; }}>{t('Fill Screen')}</button>
        </div>
      </div>

      {#if supportsPiP}
        <div class="cp-pop-sep"></div>
        <button type="button" class="cp-pop-item" onclick={togglePiP}>
          <span class="cp-pop-ic-txt"><PictureInPicture2 size={14} /> {t('Picture-in-Picture')}</span>
        </button>
      {/if}
      {#if onShareScene}
        <button type="button" class="cp-pop-item" onclick={() => { openMenu = ''; onShareScene(displayTime); }}>
          <span class="cp-pop-ic-txt"><Share2 size={14} /> {t('Share Scene')} ({fmtTime(displayTime)})</span>
        </button>
      {/if}
      {#if onOpenSleepTimer}
        <button type="button" class="cp-pop-item" onclick={() => { openMenu = ''; if (isFullscreen) exitFullscreen(); onOpenSleepTimer(); }}>
          <span class="cp-pop-ic-txt"><Moon size={14} /> {t('Sleep Timer')}{#if sleepTimerLabel} · {sleepTimerLabel}{/if}</span>
        </button>
      {/if}

      {#if playbackBadge || streamMeta || canSwitchSource || canKeepInLibrary || canToggleSources}
        <div class="cp-pop-sep"></div>
        <div class="cp-pop-lbl">{t('Stream & Source')}</div>
        {#if playbackBadge || streamMeta}
          <div class="cp-pop-meta">
            {#if playbackBadge}<span class="cp-badge cyan">{playbackBadge}</span>{/if}
            {#if streamMeta}<span class="cp-pop-sub">{streamMeta}</span>{/if}
          </div>
        {/if}
        <div class="cp-pop-list">
          {#if canSwitchSource && onSwitchSource}
            <button
              type="button"
              class="cp-pop-item"
              disabled={switchingSource}
              onclick={() => { openMenu = ''; onSwitchSource(); }}
            >
              <span class="cp-pop-ic-txt">
                <RefreshCw size={14} /> {switchingSource ? t('Switching…') : (switchSourceLabel || t('Switch Source'))}
              </span>
            </button>
          {/if}
          {#if canKeepInLibrary && onKeepInLibrary}
            <button
              type="button"
              class="cp-pop-item"
              disabled={keepingBusy || keptInLibrary}
              onclick={() => { openMenu = ''; onKeepInLibrary(); }}
            >
              <span class="cp-pop-ic-txt">
                {#if keptInLibrary}
                  <CheckCircle2 size={14} /> {t('Saving to Library')}
                {:else}
                  <Download size={14} /> {keepingBusy ? t('Promoting…') : t('Download & Keep')}
                {/if}
              </span>
            </button>
          {/if}
          {#if canToggleSources && onToggleSources}
            <button
              type="button"
              class="cp-pop-item"
              onclick={() => { openMenu = ''; onToggleSources(); }}
            >
              <span class="cp-pop-ic-txt">
                <SlidersHorizontal size={14} /> {t('Sources')}{#if sourceCount > 0} ({sourceCount}){/if}
              </span>
            </button>
          {/if}
        </div>
      {/if}
    </div>
  {/if}

  <!-- Bottom Cinema Overlay Bar -->
  <div class="cp-bottom" class:cp-hidden={!hudVisible}>
    <!-- Scrubber -->
    <!-- svelte-ignore a11y_no_static_element_interactions -->
    <div
      bind:this={timelineEl}
      class="cp-timeline"
      role="slider"
      tabindex="0"
      aria-label={t('Seek timeline')}
      aria-valuemin={0}
      aria-valuemax={Math.floor(effectiveDuration)}
      aria-valuenow={Math.floor(displayTime)}
      aria-valuetext={`${fmtTime(displayTime)} / ${fmtTime(effectiveDuration)}`}
      onpointerdown={onTimelinePointerDown}
      onpointermove={onTimelinePointerMove}
      onpointerup={onTimelinePointerUp}
      onpointercancel={onTimelinePointerUp}
      onlostpointercapture={onTimelinePointerUp}
      onpointerleave={() => { if (!scrubbing) hoverPct = -1; }}
    >
      <div class="cp-rail">
        <div class="cp-buf" style={`width: ${bufferedPct}%`}></div>
        <div class="cp-prog" style={`width: ${progressPct}%`}>
          <span class="cp-thumb"></span>
        </div>
      </div>
      {#if hoverPct >= 0 && effectiveDuration > 0}
        <div class="cp-hover-tip tnum" style={`left: ${hoverPct * 100}%`}>
          {fmtTime(hoverPct * effectiveDuration)}
        </div>
      {/if}
    </div>

    <div class="cp-controls">
      <div class="cp-ctrl-left">
        <button type="button" class="cp-ic-btn cp-desk-only" aria-label={playing ? t('Pause') : t('Play')} title={playing ? t('Pause') : t('Play')} onclick={togglePlay}>
          {#if playing}<Pause size={19} />{:else}<Play size={19} />{/if}
        </button>
        <button type="button" class="cp-ic-btn cp-desk-only" aria-label={t('Back 10s')} title={t('Back 10s')} onclick={() => seekBy(-10)}>
          <RotateCcw size={17} />
        </button>
        <button type="button" class="cp-ic-btn cp-desk-only" aria-label={t('Forward 30s')} title={t('Forward 30s')} onclick={() => seekBy(30)}>
          <RotateCw size={17} />
        </button>

        <div class="cp-vol">
          <button type="button" class="cp-ic-btn" aria-label={muted ? t('Unmute') : t('Mute')} onclick={toggleMute}>
            {#if muted || volume === 0}
              <VolumeX size={17} />
            {:else if volume < 0.5}
              <Volume1 size={17} />
            {:else}
              <Volume2 size={17} />
            {/if}
          </button>
          <input
            id="cinemaplayer-volume"
            name="cinemaplayer_volume"
            class="cp-vol-range"
            type="range"
            min="0"
            max="1"
            step="0.05"
            aria-label={t('Volume')}
            value={muted ? 0 : volume}
            oninput={(e) => setVol(e.currentTarget.value)}
          />
        </div>

        <span class="cp-time tnum">
          {fmtTime(displayTime)} <span class="cp-dim">/ {fmtTime(effectiveDuration)}</span>
          {#if effectiveDuration > 0}<span class="cp-rem">(-{fmtTime(remainingSec)})</span>{/if}
        </span>
      </div>

      <div class="cp-ctrl-right">
        {#if onNextEpisode}
          <button type="button" class="cp-pill-btn cp-next-btn" aria-label={t('Next Episode')} title={nextEpisodeTitle || t('Next Episode')} onclick={() => onNextEpisode?.()}>
            <SkipForward size={15} /> <span class="cp-next-lbl">{t('Next Episode')}</span>
          </button>
        {/if}
        {#if availableSubtitles.length > 0}
          <button
            type="button"
            class="cp-ic-btn"
            class:active={Boolean(activeSub) || openMenu === 'subs'}
            aria-expanded={openMenu === 'subs'}
            aria-label={t('Subtitles')}
            title={t('Subtitles')}
            onclick={() => { openMenu = openMenu === 'subs' ? '' : 'subs'; wakeHud(); }}
          >
            <Subtitles size={18} />
          </button>
        {/if}
        <button
          type="button"
          class="cp-ic-btn"
          class:active={openMenu === 'settings' || playbackRate !== 1 || aspectMode === 'fill' || audioBoost !== 'off'}
          aria-expanded={openMenu === 'settings'}
          aria-label={t('Playback Settings')}
          title={t('Playback Settings')}
          onclick={() => { openMenu = openMenu === 'settings' ? '' : 'settings'; wakeHud(); }}
        >
          <Settings size={17} />
        </button>
        <button
          type="button"
          class="cp-ic-btn"
          aria-label={isFullscreen ? t('Exit Fullscreen') : t('Fullscreen')}
          title={isFullscreen ? t('Exit Fullscreen') : t('Fullscreen')}
          onclick={toggleFullscreen}
        >
          {#if isFullscreen}<Minimize size={18} />{:else}<Maximize size={18} />{/if}
        </button>
      </div>
    </div>
  </div>

  {#if onOpenSleepTimer}
    <button type="button" class="cp-sheet-back cp-back-sleep" aria-label={t('Close')} onclick={() => onOpenSleepTimer()}></button>
  {/if}
  <button type="button" class="cp-sheet-back cp-back-issue" aria-label={t('Close')} onclick={handleReportClick}></button>
</div>

<style>
  .cp-shell {
    position: relative;
    width: 100%;
    background: #000;
    border-radius: 14px;
    overflow: hidden;
    aspect-ratio: 16 / 9;
    max-height: 76vh;
    user-select: none;
    border: 1px solid rgba(148, 163, 184, 0.16);
  }
  .cp-shell.cp-fs {
    border-radius: 0;
    border: none;
    max-height: 100vh;
    height: 100vh;
    width: 100vw;
    aspect-ratio: auto;
  }
  .cp-shell.cp-mobile-theater {
    position: fixed;
    inset: 0;
    z-index: 250;
    width: 100vw;
    height: 100dvh;
    max-height: 100dvh;
    border-radius: 0;
    border: none;
    aspect-ratio: auto;
    background: #000;
  }
  .cp-shell.cp-idle { cursor: none; }

  /* The page renders these panels right after the player, where the full-screen phone player would cover them. */
  .cp-shell.cp-mobile-theater ~ :global(.pl-sleep-bar),
  .cp-shell.cp-mobile-theater ~ :global(.pl-issue-form),
  .cp-shell.cp-mobile-theater ~ :global(.odm-issue-box) {
    position: fixed;
    left: max(10px, env(safe-area-inset-left));
    right: max(10px, env(safe-area-inset-right));
    bottom: max(14px, env(safe-area-inset-bottom));
    z-index: 252;
    margin: 0;
    padding: 14px;
    max-height: 74dvh;
    overflow-y: auto;
    border-radius: 16px;
    background: rgb(15, 23, 42);
  }
  .cp-shell.cp-mobile-theater ~ :global(.pl-cast-note:has(+ .pl-issue-form)),
  .cp-shell.cp-mobile-theater ~ :global(.odm-info-note:has(+ .odm-issue-box)) {
    position: fixed;
    left: max(10px, env(safe-area-inset-left));
    right: max(10px, env(safe-area-inset-right));
    top: max(12px, env(safe-area-inset-top));
    z-index: 252;
    margin: 0;
    background: rgb(30, 27, 75);
  }
  .cp-sheet-back {
    display: none;
    position: absolute;
    inset: 0;
    z-index: 20;
    width: 100%;
    padding: 0;
    border: none;
    background: rgba(4, 7, 16, 0.5);
  }
  .cp-shell.cp-mobile-theater:has(~ :global(.pl-sleep-bar)) .cp-back-sleep,
  .cp-shell.cp-mobile-theater:has(~ :global(.pl-issue-form)) .cp-back-issue,
  .cp-shell.cp-mobile-theater:has(~ :global(.odm-issue-box)) .cp-back-issue { display: block; }

  .cp-video {
    width: 100%;
    height: 100%;
    object-fit: contain;
    display: block;
    background: #000;
  }
  .cp-video.cp-fill { object-fit: cover; }

  .cp-shell {
    --cue-bg: rgba(0, 0, 0, 0.65);
    --cue-color: #ffffff;
    --cue-shadow: 0 2px 6px rgba(0, 0, 0, 0.9);
    --cue-weight: 500;
  }
  .cp-shell.sub-sm video::cue { font-size: 0.9rem; }
  .cp-shell.sub-md video::cue { font-size: 1.15rem; }
  .cp-shell.sub-lg video::cue { font-size: 1.5rem; }
  .cp-shell.sub-preset-cinema_yellow {
    --cue-color: #fde047;
    --cue-bg: rgba(0, 0, 0, 0.48);
    --cue-shadow: 0 2px 8px rgba(0, 0, 0, 0.95);
    --cue-weight: 600;
  }
  .cp-shell.sub-preset-high_contrast {
    --cue-color: #ffffff;
    --cue-bg: rgba(0, 0, 0, 0.96);
    --cue-shadow: none;
    --cue-weight: 700;
  }
  .cp-shell.sub-preset-large_tv video::cue {
    font-size: 1.72rem;
  }
  .cp-shell.sub-preset-clean_outline {
    --cue-color: #ffffff;
    --cue-bg: transparent;
    --cue-shadow: -2px -2px 0 #000, 2px -2px 0 #000, -2px 2px 0 #000, 2px 2px 0 #000, 0 3px 8px rgba(0, 0, 0, 0.95);
    --cue-weight: 700;
  }
  .cp-shell.sub-preset-cyan_safe {
    --cue-color: #67e8f9;
    --cue-bg: rgba(2, 6, 23, 0.88);
    --cue-shadow: 0 2px 6px rgba(0, 0, 0, 0.95);
    --cue-weight: 700;
  }
  .cp-shell video::cue {
    background: var(--cue-bg);
    color: var(--cue-color);
    text-shadow: var(--cue-shadow);
    font-weight: var(--cue-weight);
  }

  .cp-center-state {
    position: absolute; inset: 0; display: grid; place-items: center;
    pointer-events: none; color: #f8fafc;
  }
  .cp-center-state :global(.cp-spin) { animation: cpSpin 0.9s linear infinite; }
  @keyframes cpSpin { to { transform: rotate(360deg); } }

  .cp-big-play {
    position: absolute; top: 50%; left: 50%; transform: translate(-50%, -50%);
    width: 72px; height: 72px; border-radius: 999px;
    border: 1px solid rgba(255, 255, 255, 0.28);
    background: rgba(15, 23, 42, 0.72); backdrop-filter: blur(10px);
    color: #fff; display: grid; place-items: center; cursor: pointer;
    box-shadow: 0 12px 40px rgba(0, 0, 0, 0.55);
    transition: transform 0.15s ease, background 0.15s ease;
  }
  .cp-big-play:hover { transform: translate(-50%, -50%) scale(1.08); background: rgba(99, 102, 241, 0.9); }

  .cp-mobile-center {
    position: absolute;
    top: 50%;
    left: 50%;
    transform: translate(-50%, -50%);
    z-index: 6;
    display: flex;
    align-items: center;
    gap: 28px;
  }
  .cp-mob-play {
    width: 68px;
    height: 68px;
    border-radius: 999px;
    border: 1px solid rgba(255, 255, 255, 0.28);
    background: rgba(15, 23, 42, 0.72);
    backdrop-filter: blur(10px);
    color: #fff;
    display: grid;
    place-items: center;
    cursor: pointer;
    box-shadow: 0 12px 34px rgba(0, 0, 0, 0.55);
  }
  .cp-mob-skip {
    position: relative;
    width: 50px;
    height: 50px;
    border-radius: 999px;
    border: 1px solid rgba(255, 255, 255, 0.18);
    background: rgba(15, 23, 42, 0.62);
    backdrop-filter: blur(8px);
    color: #f8fafc;
    display: flex;
    flex-direction: column;
    align-items: center;
    justify-content: center;
    gap: 1px;
    cursor: pointer;
  }
  .cp-mob-skip span {
    font-size: 0.62rem;
    font-weight: 800;
    line-height: 1;
    margin-top: -2px;
  }

  .cp-flash {
    position: absolute; top: 18%; left: 50%; transform: translateX(-50%);
    padding: 7px 16px; border-radius: 999px;
    background: rgba(15, 23, 42, 0.82); backdrop-filter: blur(8px);
    border: 1px solid rgba(255, 255, 255, 0.16);
    color: #fff; font-weight: 700; font-size: 0.9rem; pointer-events: none;
  }
  .cp-err-overlay {
    position: absolute; left: 14px; right: 14px; top: max(68px, calc(env(safe-area-inset-top) + 56px));
    z-index: 12; display: flex; align-items: center; justify-content: space-between; gap: 10px;
    padding: 10px 14px; border-radius: 12px;
    background: rgba(127, 29, 29, 0.92); backdrop-filter: blur(10px);
    border: 1px solid rgba(248, 113, 113, 0.55); color: #fecaca;
    font-size: 0.82rem; font-weight: 600;
  }

  .cp-skip {
    position: absolute; right: 20px; bottom: 92px; z-index: 6;
    display: inline-flex; align-items: center; gap: 8px; min-height: 44px; padding: 0 18px;
    border-radius: 12px; background: rgba(15, 23, 42, 0.88);
    border: 1px solid rgba(129, 140, 248, 0.55); color: #f8fafc;
    font-size: 0.88rem; font-weight: 700; cursor: pointer; box-shadow: 0 8px 20px rgba(0, 0, 0, 0.4);
  }
  .cp-skip:hover { background: rgba(30, 41, 59, 0.94); }
  .cp-upnext {
    position: absolute; right: 20px; bottom: 92px; z-index: 6;
    display: flex; align-items: center; gap: 14px; padding: 12px 14px;
    border-radius: 12px; background: rgba(15, 23, 42, 0.88);
    backdrop-filter: blur(14px); border: 1px solid rgba(148, 163, 184, 0.25);
    color: #f8fafc; box-shadow: 0 14px 36px rgba(0, 0, 0, 0.55);
    max-width: 380px;
  }
  .cp-upnext-meta { display: flex; flex-direction: column; gap: 2px; min-width: 0; }
  .cp-upnext-kicker { font-size: 0.7rem; text-transform: uppercase; letter-spacing: 0.08em; color: #a5b4fc; font-weight: 700; }
  .cp-upnext-meta strong { font-size: 0.88rem; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
  .cp-upnext-actions { display: flex; align-items: center; gap: 6px; flex-shrink: 0; }

  .cp-top, .cp-bottom {
    position: absolute; left: 0; right: 0; z-index: 5;
    transition: opacity 0.22s ease, transform 0.22s ease;
  }
  .cp-top {
    top: 0; padding: 14px 18px 28px;
    background: linear-gradient(180deg, rgba(2, 6, 23, 0.86) 0%, rgba(2, 6, 23, 0) 100%);
    display: flex; align-items: flex-start; justify-content: space-between; gap: 12px;
  }
  .cp-bottom {
    bottom: 0; padding: 28px 18px 14px;
    background: linear-gradient(0deg, rgba(2, 6, 23, 0.92) 0%, rgba(2, 6, 23, 0) 100%);
    display: flex; flex-direction: column; gap: 8px;
  }
  .cp-top.cp-hidden { opacity: 0; pointer-events: none; transform: translateY(-6px); }
  .cp-bottom.cp-hidden { opacity: 0; pointer-events: none; transform: translateY(6px); }

  .cp-top-left, .cp-top-right { display: flex; align-items: center; gap: 10px; min-width: 0; }
  .cp-top-right { flex-shrink: 0; }
  .cp-title-block { display: flex; flex-direction: column; gap: 4px; min-width: 0; }
  .cp-title { color: #fff; font-size: 0.98rem; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
  .cp-badges { display: flex; align-items: center; gap: 6px; flex-wrap: wrap; }
  .cp-badge {
    font-size: 0.68rem; font-weight: 700; padding: 2px 7px; border-radius: 999px;
    display: inline-flex; align-items: center; gap: 4px;
  }
  .cp-badge.gold { background: rgba(250, 204, 21, 0.2); color: #fde047; }
  .cp-badge.indigo { background: rgba(99, 102, 241, 0.25); color: #c7d2fe; }
  .cp-badge.emerald { background: rgba(16, 185, 129, 0.25); color: #6ee7b7; }
  .cp-badge.cyan { background: rgba(56, 189, 248, 0.22); color: #7dd3fc; }
  .cp-prep-state {
    flex-direction: column;
    gap: 10px;
    padding: 18px 24px;
    border-radius: 14px;
    background: rgba(9, 14, 26, 0.86);
    border: 1px solid rgba(129, 140, 248, 0.35);
    color: #e2e8f0;
    font-size: 0.86rem;
    font-weight: 600;
  }

  .cp-timeline {
    position: relative; padding: 8px 0; cursor: pointer; touch-action: none;
  }
  .cp-rail {
    position: relative; height: 5px; border-radius: 999px;
    background: rgba(255, 255, 255, 0.22); transition: height 0.12s ease;
  }
  .cp-timeline:hover .cp-rail { height: 7px; }
  .cp-buf {
    position: absolute; top: 0; left: 0; bottom: 0; border-radius: 999px;
    background: rgba(255, 255, 255, 0.34);
  }
  .cp-prog {
    position: absolute; top: 0; left: 0; bottom: 0; border-radius: 999px;
    background: linear-gradient(90deg, #6366f1, #a855f7);
  }
  .cp-thumb {
    position: absolute; right: -6px; top: 50%; transform: translateY(-50%) scale(0.85);
    width: 13px; height: 13px; border-radius: 999px; background: #fff;
    box-shadow: 0 0 8px rgba(99, 102, 241, 0.9); transition: transform 0.12s ease;
  }
  .cp-timeline:hover .cp-thumb { transform: translateY(-50%) scale(1.15); }
  .cp-hover-tip {
    position: absolute; bottom: 22px; transform: translateX(-50%);
    padding: 3px 7px; border-radius: 6px; font-size: 0.74rem; font-weight: 600;
    background: rgba(15, 23, 42, 0.92); color: #fff; pointer-events: none;
    border: 1px solid rgba(255, 255, 255, 0.14);
  }

  .cp-controls { display: flex; align-items: center; justify-content: space-between; gap: 10px; flex-wrap: wrap; }
  .cp-ctrl-left, .cp-ctrl-right { display: flex; align-items: center; gap: 6px; }

  .cp-ic-btn {
    border: none; background: rgba(255, 255, 255, 0.08); color: #f8fafc;
    width: 36px; height: 36px; border-radius: 999px;
    display: inline-grid; place-items: center; cursor: pointer;
    transition: background 0.14s ease, color 0.14s ease;
  }
  .cp-ic-btn.sm { width: 26px; height: 26px; }
  .cp-ic-btn:hover { background: rgba(255, 255, 255, 0.2); }
  .cp-ic-btn.active { background: rgba(99, 102, 241, 0.45); color: #fff; }

  .cp-pill-btn {
    border: 1px solid rgba(255, 255, 255, 0.18); background: rgba(15, 23, 42, 0.65);
    color: #f8fafc; padding: 6px 11px; border-radius: 999px; font-size: 0.78rem; font-weight: 600;
    display: inline-flex; align-items: center; gap: 5px; cursor: pointer;
    transition: background 0.14s ease, border-color 0.14s ease;
  }
  .cp-pill-btn:hover { background: rgba(255, 255, 255, 0.18); }
  .cp-pill-btn.active { background: rgba(99, 102, 241, 0.7); border-color: rgba(165, 180, 252, 0.6); }

  .cp-btn-primary {
    border: none; background: #6366f1; color: #fff; padding: 7px 12px;
    border-radius: 8px; font-size: 0.8rem; font-weight: 600;
    display: inline-flex; align-items: center; gap: 5px; cursor: pointer;
  }
  .cp-btn-primary:hover { background: #4f46e5; }

  .cp-vol { display: flex; align-items: center; gap: 6px; }
  .cp-vol-range { width: 76px; accent-color: #818cf8; cursor: pointer; }
  .cp-time { color: #f8fafc; font-size: 0.8rem; margin-left: 6px; white-space: nowrap; }
  .cp-dim { opacity: 0.65; }
  .cp-rem { opacity: 0.55; margin-left: 4px; font-size: 0.75rem; }

  .cp-popover {
    position: absolute; right: 18px; bottom: 82px; z-index: 10;
    width: 280px; max-width: calc(100% - 36px); max-height: 62%;
    overflow-y: auto; padding: 12px; border-radius: 13px;
    background: rgba(15, 23, 42, 0.94); backdrop-filter: blur(18px);
    border: 1px solid rgba(148, 163, 184, 0.24);
    box-shadow: 0 18px 46px rgba(0, 0, 0, 0.65); color: #f8fafc;
    display: flex; flex-direction: column; gap: 8px;
  }
  .cp-pop-head { display: flex; align-items: center; justify-content: space-between; gap: 8px; }
  .cp-pop-head strong { display: inline-flex; align-items: center; gap: 6px; font-size: 0.86rem; }
  .cp-pop-lbl { font-size: 0.72rem; text-transform: uppercase; letter-spacing: 0.05em; opacity: 0.7; font-weight: 700; }
  .cp-pop-val { font-size: 0.78rem; font-weight: 700; color: #a5b4fc; }
  .cp-pop-row { display: flex; align-items: center; justify-content: space-between; gap: 8px; }
  .cp-pop-sep { height: 1px; background: rgba(255, 255, 255, 0.1); margin: 2px 0; }
  .cp-pop-list { display: flex; flex-direction: column; gap: 3px; }
  .cp-pop-item {
    border: none; background: transparent; color: #e2e8f0;
    padding: 7px 9px; border-radius: 8px; font-size: 0.82rem;
    display: flex; align-items: center; justify-content: space-between; gap: 8px;
    text-align: left; cursor: pointer;
  }
  .cp-pop-item:hover { background: rgba(255, 255, 255, 0.1); }
  .cp-pop-item.selected { background: rgba(99, 102, 241, 0.28); color: #fff; font-weight: 600; }
  .cp-pop-ic-txt { display: inline-flex; align-items: center; gap: 7px; }
  .cp-pop-meta { display: flex; align-items: center; gap: 6px; flex-wrap: wrap; }
  .cp-pop-sub { font-size: 0.72rem; color: #94a3b8; }

  .cp-chip-row { display: flex; gap: 5px; align-items: center; }
  .cp-chip-row.wrap { flex-wrap: wrap; }
  .cp-chip {
    border: 1px solid rgba(255, 255, 255, 0.16); background: rgba(255, 255, 255, 0.06);
    color: #e2e8f0; padding: 4px 8px; border-radius: 7px; font-size: 0.74rem; font-weight: 600;
    cursor: pointer;
  }
  .cp-chip:hover { background: rgba(255, 255, 255, 0.16); }
  .cp-chip.active { background: rgba(99, 102, 241, 0.65); border-color: rgba(165, 180, 252, 0.7); color: #fff; }

  @media (max-width: 820px) {
    .cp-vol-range, .cp-rem, .cp-badges, .cp-desk-only, .cp-next-lbl { display: none; }
    .cp-top {
      padding: max(12px, env(safe-area-inset-top)) max(12px, env(safe-area-inset-right)) 24px max(12px, env(safe-area-inset-left));
      align-items: center;
    }
    .cp-bottom {
      padding: 20px max(12px, env(safe-area-inset-right)) max(14px, env(safe-area-inset-bottom)) max(12px, env(safe-area-inset-left));
      gap: 6px;
    }
    .cp-title { font-size: 0.92rem; }
    .cp-timeline { padding: 12px 0; }
    .cp-rail { height: 6px; }
    .cp-thumb { width: 15px; height: 15px; transform: translateY(-50%) scale(1); }
    .cp-controls { flex-wrap: nowrap; gap: 6px; }
    .cp-ctrl-left, .cp-ctrl-right { gap: 4px; }
    .cp-ic-btn { width: 40px; height: 40px; }
    .cp-next-btn { width: 40px; height: 40px; padding: 0; justify-content: center; }
    .cp-time { font-size: 0.76rem; margin-left: 2px; }
    .cp-popover {
      position: fixed;
      left: max(10px, env(safe-area-inset-left));
      right: max(10px, env(safe-area-inset-right));
      bottom: max(14px, env(safe-area-inset-bottom));
      width: auto;
      max-width: none;
      max-height: 74dvh;
      z-index: 260;
      padding: 14px 14px 16px;
      border-radius: 16px;
    }
    .cp-pop-item { min-height: 40px; font-size: 0.88rem; }
    .cp-chip { padding: 6px 10px; font-size: 0.78rem; }
    .cp-skip { right: 12px; bottom: max(92px, calc(env(safe-area-inset-bottom) + 84px)); }
    .cp-upnext {
      left: 12px;
      right: 12px;
      bottom: max(92px, calc(env(safe-area-inset-bottom) + 84px));
      max-width: none;
    }
  }
</style>
