import { apiUrl } from './base.js';
import { tf } from './i18n.svelte.js';

// Detect native AirPlay (Safari on macOS / iOS / iPadOS) and W3C Remote Playback (Chrome / Edge Chromecast)
// without loading any third-party remote scripts so Vibarr keeps its strict script-src 'self' CSP.
export function detectCastCapabilities(videoEl) {
  if (!videoEl) {
    return { airplay: false, remote: false };
  }
  const airplay = typeof videoEl.webkitShowPlaybackTargetPicker === 'function';
  const remote = Boolean(videoEl.remote && typeof videoEl.remote.prompt === 'function');
  return { airplay, remote };
}

// Request a single-file, short-lived HMAC cast URL from Vibarr so Apple TV / Chromecast devices can
// stream directly without needing the browser's session cookie (and remux MKV to fMP4 automatically).
export async function mintCastSession({ relPath, rootId = '', activeSub = '', offsetMs = 0, startS = 0, audioStream = -1 }) {
  let subtitle = '';
  if (activeSub) {
    subtitle = activeSub.startsWith('emb:') ? `embedded:${activeSub.slice(4)}` : activeSub;
  }
  const payload = {
    path: relPath,
    subtitle,
    offset_ms: Number(offsetMs) || 0,
    start_s: Math.max(0, Number(startS) || 0),
    audio_stream: audioStream > 0 ? audioStream : 0,
  };
  if (rootId) {
    payload.root_id = rootId;
  }
  const res = await fetch(apiUrl('/api/v1/player/cast-token'), {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(payload),
  });
  const data = await res.json().catch(() => ({}));
  if (!res.ok) {
    throw new Error(data.detail || tf('Could not start cast stream (HTTP {status})', { status: res.status }));
  }
  return {
    streamURL: apiUrl(data.stream_url),
    subtitleURL: data.subtitle_url ? apiUrl(data.subtitle_url) : '',
    contentType: data.content_type || 'video/mp4',
    remuxed: Boolean(data.remuxed),
    startS: Number(data.start_s) || 0,
    expiresAt: data.expires_at || '',
  };
}

// Attach AirPlay & Remote Playback availability/connection listeners to a <video> element.
// Returns a cleanup function.
export function attachCastListeners(videoEl, callbacks = {}) {
  if (!videoEl) return () => {};
  const cleanups = [];

  if ('webkitPlaybackTargetAvailabilityChanged' in window || typeof videoEl.webkitShowPlaybackTargetPicker === 'function') {
    const onAvail = (e) => {
      callbacks.onAirPlayAvailable?.(e?.availability === 'available');
    };
    const onWireless = () => {
      callbacks.onAirPlayState?.(Boolean(videoEl.webkitCurrentPlaybackTargetIsWireless));
    };
    videoEl.addEventListener('webkitplaybacktargetavailabilitychanged', onAvail);
    videoEl.addEventListener('webkitcurrentplaybacktargetiswirelesschanged', onWireless);
    cleanups.push(() => {
      videoEl.removeEventListener('webkitplaybacktargetavailabilitychanged', onAvail);
      videoEl.removeEventListener('webkitcurrentplaybacktargetiswirelesschanged', onWireless);
    });
  }

  const remote = videoEl.remote;
  if (remote && typeof remote.addEventListener === 'function') {
    const onConnecting = () => callbacks.onRemoteState?.('connecting');
    const onConnect = () => callbacks.onRemoteState?.('connected');
    const onDisconnect = () => callbacks.onRemoteState?.('disconnected');
    remote.addEventListener('connecting', onConnecting);
    remote.addEventListener('connect', onConnect);
    remote.addEventListener('disconnect', onDisconnect);
    cleanups.push(() => {
      remote.removeEventListener('connecting', onConnecting);
      remote.removeEventListener('connect', onConnect);
      remote.removeEventListener('disconnect', onDisconnect);
    });

    if (typeof remote.watchAvailability === 'function') {
      let watchId = null;
      let cancelled = false;
      remote
        .watchAvailability((avail) => {
          if (!cancelled) callbacks.onRemoteAvailable?.(Boolean(avail));
        })
        .then((id) => {
          if (cancelled && typeof remote.cancelWatchAvailability === 'function') {
            remote.cancelWatchAvailability(id).catch(() => {});
          } else {
            watchId = id;
          }
        })
        .catch(() => {
          // Some browsers disable background availability polling; prompt() still works on user click.
          if (!cancelled) callbacks.onRemoteAvailable?.(true);
        });
      cleanups.push(() => {
        cancelled = true;
        if (watchId !== null && typeof remote.cancelWatchAvailability === 'function') {
          remote.cancelWatchAvailability(watchId).catch(() => {});
        }
      });
    }
  }

  return () => {
    for (const fn of cleanups) {
      try { fn(); } catch {}
    }
  };
}
