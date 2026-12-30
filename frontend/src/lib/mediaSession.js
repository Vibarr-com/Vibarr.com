// Lock-screen, CarPlay, Android Auto, and headphone transport controls via navigator.mediaSession.

const DEFAULT_SEEK_STEP_SEC = 10;

const MEDIA_SESSION_ACTIONS = [
  'play',
  'pause',
  'seekbackward',
  'seekforward',
  'seekto',
  'previoustrack',
  'nexttrack',
];

function safeSetActionHandler(ms, action, handler) {
  if (!ms || typeof ms.setActionHandler !== 'function') return;
  try {
    ms.setActionHandler(action, handler);
  } catch {
    // Unsupported actions on older Safari / WebView builds throw TypeError.
  }
}

function resolveArtworkList(posterUrl) {
  const raw = typeof posterUrl === 'string' ? posterUrl.trim() : '';
  if (!raw) return [];
  let resolved = raw;
  if (typeof window !== 'undefined' && window.location?.href) {
    try {
      resolved = new URL(raw, window.location.href).href;
    } catch {
      resolved = raw;
    }
  }
  return [{ src: resolved }];
}

/**
 * Binds hardware/OS media transport controls and lock-screen metadata to an active video player.
 * Returns an idempotent cleanup disposer that removes listeners and clears registered handlers.
 *
 * @param {{
 *   title?: string,
 *   subtitle?: string,
 *   posterUrl?: string,
 *   getVideo?: () => HTMLVideoElement | null | undefined,
 *   onPrev?: (() => void) | null,
 *   onNext?: (() => void) | null,
 *   onSeek?: ((targetSec: number, opts?: { fastSeek?: boolean }) => void) | null,
 * }} options
 * @returns {() => void}
 */
export function bindMediaSession({
  title = '',
  subtitle = '',
  posterUrl = '',
  getVideo = null,
  onPrev = null,
  onNext = null,
  onSeek = null,
} = {}) {
  const ms = typeof navigator !== 'undefined' ? navigator.mediaSession : null;
  if (!ms) {
    return () => {};
  }

  let disposed = false;

  const readVideo = () => (typeof getVideo === 'function' ? getVideo() : null);

  const setPlaybackState = (state) => {
    if (disposed) return;
    try {
      ms.playbackState = state;
    } catch {
      // Ignore read-only or unsupported playbackState implementations.
    }
  };

  const syncPositionState = (overridePosSec) => {
    if (disposed || typeof ms.setPositionState !== 'function') return;
    const video = readVideo();
    if (!video) return;
    const rawDuration = Number(video.duration);
    if (!Number.isFinite(rawDuration) || rawDuration <= 0) return;

    const rawPos = overridePosSec !== undefined ? Number(overridePosSec) : Number(video.currentTime);
    const clampedPos = Number.isFinite(rawPos)
      ? Math.min(Math.max(0, rawPos), rawDuration)
      : 0;

    const rawRate = Number(video.playbackRate);
    const playbackRate = Number.isFinite(rawRate) && rawRate !== 0 ? rawRate : 1;

    try {
      ms.setPositionState({
        duration: rawDuration,
        playbackRate,
        position: clampedPos,
      });
    } catch {
      // Safari / WebView can throw on transient media state updates; never interrupt playback.
    }
  };

  const performSeek = (targetSec, fastSeek = false) => {
    if (disposed) return;
    const video = readVideo();
    const rawDuration = Number(video?.duration);
    const maxSec = Number.isFinite(rawDuration) && rawDuration > 0 ? rawDuration : Infinity;
    const clamped = Math.max(0, Math.min(Number(targetSec) || 0, maxSec));

    if (typeof onSeek === 'function') {
      onSeek(clamped, { fastSeek: Boolean(fastSeek) });
      syncPositionState(clamped);
      return;
    }

    if (video) {
      try {
        if (fastSeek && typeof video.fastSeek === 'function') {
          video.fastSeek(clamped);
        } else {
          video.currentTime = clamped;
        }
      } catch {
        // Ignore seek errors before media is seekable.
      }
      syncPositionState(clamped);
    }
  };

  try {
    const cleanTitle = String(title || '').trim();
    const cleanSub = String(subtitle || '').trim();
    const artwork = resolveArtworkList(posterUrl);
    const metaInit = {
      title: cleanTitle,
      artist: cleanSub,
      album: 'Vibarr',
      artwork,
    };
    if (typeof globalThis.MediaMetadata === 'function') {
      ms.metadata = new globalThis.MediaMetadata(metaInit);
    } else {
      ms.metadata = metaInit;
    }
  } catch {
    // Ignore metadata constructor failures on non-standard browsers.
  }

  safeSetActionHandler(ms, 'play', () => {
    if (disposed) return;
    const video = readVideo();
    if (video && typeof video.play === 'function') {
      try {
        const p = video.play();
        if (p && typeof p.catch === 'function') p.catch(() => {});
      } catch {}
    }
    setPlaybackState('playing');
    syncPositionState();
  });

  safeSetActionHandler(ms, 'pause', () => {
    if (disposed) return;
    const video = readVideo();
    if (video && typeof video.pause === 'function') {
      try {
        video.pause();
      } catch {}
    }
    setPlaybackState('paused');
    syncPositionState();
  });

  safeSetActionHandler(ms, 'seekbackward', (details) => {
    const video = readVideo();
    const step = Number(details?.seekOffset) > 0 ? Number(details.seekOffset) : DEFAULT_SEEK_STEP_SEC;
    const cur = Number(video?.currentTime) || 0;
    performSeek(cur - step, false);
  });

  safeSetActionHandler(ms, 'seekforward', (details) => {
    const video = readVideo();
    const step = Number(details?.seekOffset) > 0 ? Number(details.seekOffset) : DEFAULT_SEEK_STEP_SEC;
    const cur = Number(video?.currentTime) || 0;
    performSeek(cur + step, false);
  });

  safeSetActionHandler(ms, 'seekto', (details) => {
    const target = Number(details?.seekTime);
    if (!Number.isFinite(target)) return;
    performSeek(target, Boolean(details?.fastSeek));
  });

  if (typeof onPrev === 'function') {
    safeSetActionHandler(ms, 'previoustrack', () => {
      if (!disposed) onPrev();
    });
  } else {
    safeSetActionHandler(ms, 'previoustrack', null);
  }

  if (typeof onNext === 'function') {
    safeSetActionHandler(ms, 'nexttrack', () => {
      if (!disposed) onNext();
    });
  } else {
    safeSetActionHandler(ms, 'nexttrack', null);
  }

  const listenerCleanups = [];
  const video = readVideo();
  if (video && typeof video.addEventListener === 'function') {
    const onPlayEvent = () => {
      setPlaybackState('playing');
      syncPositionState();
    };
    const onPauseEvent = () => {
      setPlaybackState('paused');
      syncPositionState();
    };
    const onPositionEvent = () => {
      syncPositionState();
    };

    for (const ev of ['play', 'playing']) {
      video.addEventListener(ev, onPlayEvent);
      listenerCleanups.push(() => video.removeEventListener(ev, onPlayEvent));
    }
    for (const ev of ['pause', 'ended']) {
      video.addEventListener(ev, onPauseEvent);
      listenerCleanups.push(() => video.removeEventListener(ev, onPauseEvent));
    }
    for (const ev of ['loadedmetadata', 'durationchange', 'ratechange', 'seeked', 'timeupdate']) {
      video.addEventListener(ev, onPositionEvent);
      listenerCleanups.push(() => video.removeEventListener(ev, onPositionEvent));
    }

    setPlaybackState(video.paused ? 'paused' : 'playing');
    syncPositionState();
  }

  return () => {
    if (disposed) return;
    disposed = true;

    for (const off of listenerCleanups) {
      try {
        off();
      } catch {}
    }
    listenerCleanups.length = 0;

    for (const action of MEDIA_SESSION_ACTIONS) {
      safeSetActionHandler(ms, action, null);
    }

    try {
      if (typeof ms.setPositionState === 'function') {
        ms.setPositionState();
      }
    } catch {}

    try {
      ms.metadata = null;
    } catch {}

    try {
      ms.playbackState = 'none';
    } catch {}
  };
}
