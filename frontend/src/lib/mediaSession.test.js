import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest';
import { bindMediaSession } from './mediaSession.js';

function createMockVideo(overrides = {}) {
  const listeners = new Map();
  const video = {
    currentTime: 30,
    duration: 120,
    playbackRate: 1,
    paused: false,
    play: vi.fn(() => Promise.resolve()),
    pause: vi.fn(),
    fastSeek: undefined,
    addEventListener: vi.fn((type, fn) => {
      if (!listeners.has(type)) listeners.set(type, new Set());
      listeners.get(type).add(fn);
    }),
    removeEventListener: vi.fn((type, fn) => {
      listeners.get(type)?.delete(fn);
    }),
    emit(type) {
      for (const fn of listeners.get(type) || []) {
        fn();
      }
    },
    listenerCount(type) {
      return listeners.get(type)?.size || 0;
    },
    ...overrides,
  };
  return video;
}

function installMockMediaSession(opts = {}) {
  const handlers = new Map();
  const mediaSession = {
    metadata: null,
    playbackState: 'none',
    setActionHandler: vi.fn((action, fn) => {
      if (opts.unsupportedActions?.includes(action)) {
        throw new TypeError(`Unsupported action: ${action}`);
      }
      if (fn === null) {
        handlers.delete(action);
      } else {
        handlers.set(action, fn);
      }
    }),
    setPositionState: vi.fn((state) => {
      if (opts.throwOnPositionState) {
        throw new TypeError('setPositionState failed');
      }
      if (state && state.position > state.duration) {
        throw new TypeError('position cannot exceed duration');
      }
    }),
    handlers,
  };

  class MockMediaMetadata {
    constructor(init) {
      this.title = init.title;
      this.artist = init.artist;
      this.album = init.album;
      this.artwork = init.artwork;
    }
  }

  vi.stubGlobal('navigator', { mediaSession });
  vi.stubGlobal('MediaMetadata', MockMediaMetadata);
  return mediaSession;
}

describe('bindMediaSession', () => {
  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it('returns a safe no-op disposer when navigator.mediaSession is unavailable', () => {
    vi.stubGlobal('navigator', {});
    const video = createMockVideo();
    const dispose = bindMediaSession({
      title: 'Night Train',
      getVideo: () => video,
    });
    expect(typeof dispose).toBe('function');
    expect(() => dispose()).not.toThrow();
  });

  it('populates MediaMetadata and registers play, pause, seek, and track handlers', () => {
    const ms = installMockMediaSession();
    const video = createMockVideo({ currentTime: 45, duration: 300 });
    const onPrev = vi.fn();
    const onNext = vi.fn();

    const dispose = bindMediaSession({
      title: 'The Grand Harbor',
      subtitle: 'S01E04 — Low Tide',
      posterUrl: 'https://media.example.test/posters/harbor.jpg',
      getVideo: () => video,
      onPrev,
      onNext,
    });

    expect(ms.metadata).toBeTruthy();
    expect(ms.metadata.title).toBe('The Grand Harbor');
    expect(ms.metadata.artist).toBe('S01E04 — Low Tide');
    expect(ms.metadata.artwork).toEqual([{ src: 'https://media.example.test/posters/harbor.jpg' }]);
    expect(ms.playbackState).toBe('playing');

    // Play & Pause actions
    ms.handlers.get('pause')();
    expect(video.pause).toHaveBeenCalledTimes(1);
    expect(ms.playbackState).toBe('paused');

    ms.handlers.get('play')();
    expect(video.play).toHaveBeenCalledTimes(1);
    expect(ms.playbackState).toBe('playing');

    // Default 10s backward / forward seeks and clamping
    ms.handlers.get('seekbackward')({});
    expect(video.currentTime).toBe(35);

    ms.handlers.get('seekforward')({});
    expect(video.currentTime).toBe(45);

    // Custom seekOffset from OS transport controls
    ms.handlers.get('seekforward')({ seekOffset: 30 });
    expect(video.currentTime).toBe(75);

    // Clamp below 0 and above duration
    ms.handlers.get('seekbackward')({ seekOffset: 500 });
    expect(video.currentTime).toBe(0);

    ms.handlers.get('seekforward')({ seekOffset: 999 });
    expect(video.currentTime).toBe(300);

    // Direct seekto action
    ms.handlers.get('seekto')({ seekTime: 128.5 });
    expect(video.currentTime).toBe(128.5);

    // Track skip actions
    ms.handlers.get('previoustrack')();
    expect(onPrev).toHaveBeenCalledTimes(1);
    ms.handlers.get('nexttrack')();
    expect(onNext).toHaveBeenCalledTimes(1);

    dispose();
  });

  it('delegates seeking to onSeek callback when provided (e.g. live transcode streams)', () => {
    const ms = installMockMediaSession();
    const video = createMockVideo({ currentTime: 50, duration: 200 });
    const onSeek = vi.fn();

    const dispose = bindMediaSession({
      title: 'Live Remux Film',
      getVideo: () => video,
      onSeek,
    });

    ms.handlers.get('seekforward')({});
    expect(onSeek).toHaveBeenCalledWith(60, { fastSeek: false });

    ms.handlers.get('seekbackward')({});
    expect(onSeek).toHaveBeenCalledWith(40, { fastSeek: false });

    ms.handlers.get('seekto')({ seekTime: 185, fastSeek: true });
    expect(onSeek).toHaveBeenCalledWith(185, { fastSeek: true });

    // Clamps out-of-range seekto before calling onSeek
    ms.handlers.get('seekto')({ seekTime: 999 });
    expect(onSeek).toHaveBeenLastCalledWith(200, { fastSeek: false });

    // Clears previoustrack / nexttrack when callbacks are omitted
    expect(ms.handlers.has('previoustrack')).toBe(false);
    expect(ms.handlers.has('nexttrack')).toBe(false);

    dispose();
  });

  it('clamps position <= duration and catches Safari / unsupported errors safely', () => {
    const ms = installMockMediaSession({
      unsupportedActions: ['seekto', 'previoustrack'],
    });
    // Simulate floating-point drift where currentTime slightly exceeds duration, and playbackRate is 0
    const video = createMockVideo({
      currentTime: 120.42,
      duration: 120,
      playbackRate: 0,
    });

    const dispose = bindMediaSession({
      title: 'Drift Guard Test',
      getVideo: () => video,
    });

    expect(ms.setPositionState).toHaveBeenCalledWith({
      duration: 120,
      playbackRate: 1,
      position: 120,
    });

    // Infinite or zero duration (live stream / unloaded media) skips setPositionState rather than throwing
    ms.setPositionState.mockClear();
    video.duration = Infinity;
    video.emit('timeupdate');
    expect(ms.setPositionState).not.toHaveBeenCalled();

    // Browser throwing inside setPositionState never bubbles out of video listeners
    const throwingMs = installMockMediaSession({ throwOnPositionState: true });
    const v2 = createMockVideo({ currentTime: 10, duration: 100 });
    const dispose2 = bindMediaSession({
      title: 'Safari Guard',
      getVideo: () => v2,
    });
    expect(() => v2.emit('timeupdate')).not.toThrow();
    expect(throwingMs.setPositionState).toHaveBeenCalled();
    dispose2();
    dispose();
  });

  it('clears all handlers, metadata, position state, and video listeners on cleanup', () => {
    const ms = installMockMediaSession();
    const video = createMockVideo();

    const dispose = bindMediaSession({
      title: 'Cleanup Film',
      subtitle: '2026',
      getVideo: () => video,
      onPrev: () => {},
      onNext: () => {},
    });

    expect(ms.handlers.size).toBe(7);
    expect(video.listenerCount('timeupdate')).toBe(1);
    expect(video.listenerCount('play')).toBe(1);
    expect(video.listenerCount('pause')).toBe(1);

    dispose();
    // Second call is idempotent
    expect(() => dispose()).not.toThrow();

    expect(ms.handlers.size).toBe(0);
    expect(ms.metadata).toBeNull();
    expect(ms.playbackState).toBe('none');
    expect(video.listenerCount('timeupdate')).toBe(0);
    expect(video.listenerCount('play')).toBe(0);
    expect(video.listenerCount('pause')).toBe(0);
  });
});
