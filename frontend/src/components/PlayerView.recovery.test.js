import { describe, it, expect, vi } from 'vitest';
import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import vm from 'node:vm';
import { parse } from 'svelte/compiler';

const source = readFileSync(fileURLToPath(new URL('./PlayerView.svelte', import.meta.url)), 'utf8');
const ast = parse(source, { modern: true });

function playerAfterError(state) {
  const node = ast.instance.content.body.find((n) => n.type === 'FunctionDeclaration' && n.id.name === 'handleVideoError');
  const startLivePlaybackFor = vi.fn(async () => {});
  const autoFlagHardDecodeFailure = vi.fn();
  const ctx = vm.createContext({
    Number, Math, Date,
    selected: { rel_path: 'film.mkv', ext: 'mkv' }, playbackReady: true, transcodingBusy: false,
    fileKey: (f) => f.rel_path, activeHLSSessionId: '', sessionRestartedAt: 0, playTimeSec: 0,
    castSession: null, liveStartSec: 600, videoEl: { currentTime: 120, error: { code: 2 } },
    playbackQuality: 'auto', playbackMode: 'transcode', fallbackTriedFor: '', playbackError: '', pendingSeek: 0,
    isOwner: true,
    errorRetry: { key: '', n: 0, at: 0 }, t: (s) => s, startLivePlaybackFor, autoFlagHardDecodeFailure, ...state,
  });
  vm.runInContext(source.slice(node.start, node.end), ctx);
  const get = (name) => vm.runInContext(name, ctx);
  return { ctx, get, startLivePlaybackFor, autoFlagHardDecodeFailure };
}

describe('recovery from a playback error', () => {
  it('starts a converted stream again where it stopped after a network drop', () => {
    const p = playerAfterError({});
    p.ctx.handleVideoError({});
    expect(p.startLivePlaybackFor).toHaveBeenCalledWith(expect.anything(), expect.objectContaining({ startS: 720, forceTranscode: true }));
    expect(p.get('playbackError')).toBe('');
    expect(p.autoFlagHardDecodeFailure).not.toHaveBeenCalled();
  });

  it('shows the error once two tries in a row have failed', () => {
    const p = playerAfterError({});
    p.ctx.handleVideoError({});
    p.ctx.handleVideoError({});
    p.ctx.handleVideoError({});
    expect(p.startLivePlaybackFor).toHaveBeenCalledTimes(2);
    expect(p.get('playbackError')).not.toBe('');
  });

  it('retries a directly played file as it is after a network drop', () => {
    const p = playerAfterError({ playbackMode: 'direct_play', liveStartSec: 0 });
    p.ctx.handleVideoError({});
    expect(p.startLivePlaybackFor).toHaveBeenCalledWith(expect.anything(), expect.objectContaining({ startS: 120, forceTranscode: false }));
    expect(p.get('pendingSeek')).toBe(120);
    expect(p.get('fallbackTriedFor')).toBe('');
  });

  it('retries a stream whose loader gave up on the network', () => {
    const p = playerAfterError({ playbackMode: 'direct_stream', videoEl: { currentTime: 120, error: null } });
    p.ctx.handleVideoError({ type: 'networkError' });
    expect(p.startLivePlaybackFor).toHaveBeenCalledWith(expect.anything(), expect.objectContaining({ forceTranscode: false }));
  });

  it('converts a file the browser cannot decode', () => {
    const p = playerAfterError({ playbackMode: 'direct_play', liveStartSec: 0, videoEl: { currentTime: 120, error: { code: 4 } } });
    p.ctx.handleVideoError({});
    expect(p.startLivePlaybackFor).toHaveBeenCalledWith(expect.anything(), expect.objectContaining({ startS: 120, forceTranscode: true }));
    expect(p.get('fallbackTriedFor')).toBe('film.mkv');
  });

  it('goes back to this screen at the same spot when the stream being cast fails', () => {
    const stopCast = vi.fn();
    const p = playerAfterError({ castSession: { kind: 'chromecast', streamURL: '/cast/a' }, castStatus: '', stopCast, playbackMode: 'direct_play', videoEl: { currentTime: 900, error: { code: 4 } } });
    p.ctx.handleVideoError({});
    expect(stopCast).toHaveBeenCalledTimes(1);
    expect(p.startLivePlaybackFor).not.toHaveBeenCalled();
    expect(p.get('castStatus')).not.toBe('');
    expect(p.get('fallbackTriedFor')).toBe('');
  });
});

describe('a file that only plays converted', () => {
  function player(name, state) {
    const node = ast.instance.content.body.find((n) => n.type === 'FunctionDeclaration' && n.id.name === name);
    const startLivePlaybackFor = vi.fn(async () => {});
    const ctx = vm.createContext({
      Number, selected: { rel_path: 'film.mkv' }, castSession: null, fileKey: (f) => f.rel_path, fallbackTriedFor: 'film.mkv',
      liveStreamURL: '/hls/a.m3u8', liveStartSec: 0, playbackQuality: 'auto', playbackReady: true, playbackError: '', pendingSeek: 0,
      activeAudioStream: 1, chosenAudioStream: null, audioTracks: [], persistShowPrefs: () => {}, startLivePlaybackFor, ...state,
    });
    vm.runInContext(source.slice(node.start, node.end), ctx);
    return { ctx, startLivePlaybackFor };
  }
  const converted = expect.objectContaining({ forceTranscode: true });

  it('stays converted after skipping the intro', () => {
    const p = player('jumpSkipMarker', { videoEl: { currentTime: 30 }, activeSkipPrompt: { target: 95 }, playTimeSec: 30 });
    p.ctx.jumpSkipMarker();
    expect(p.startLivePlaybackFor).toHaveBeenCalledWith(expect.anything(), converted);
  });

  it('stays converted after changing the audio track', async () => {
    const p = player('selectAudioTrack', {});
    await p.ctx.selectAudioTrack(2, 100);
    expect(p.startLivePlaybackFor).toHaveBeenCalledWith(expect.anything(), converted);
  });

  it('stays converted after changing the quality', async () => {
    const p = player('selectPlaybackQuality', {});
    await p.ctx.selectPlaybackQuality('720p', 100);
    expect(p.startLivePlaybackFor).toHaveBeenCalledWith(expect.anything(), converted);
  });

  it('is not converted when the file never needed it', async () => {
    const p = player('selectPlaybackQuality', { fallbackTriedFor: '' });
    await p.ctx.selectPlaybackQuality('720p', 100);
    expect(p.startLivePlaybackFor).toHaveBeenCalledWith(expect.anything(), expect.objectContaining({ forceTranscode: false }));
  });

  it('goes to the saved place when the file was refused before it loaded', () => {
    const refused = playerAfterError({ playbackMode: 'direct_play', liveStartSec: 0, pendingSeek: 4800, videoEl: { currentTime: 0, error: { code: 4 } } });
    refused.ctx.handleVideoError({});
    expect(refused.startLivePlaybackFor).toHaveBeenCalledWith(expect.anything(), expect.objectContaining({ startS: 4800, forceTranscode: true }));

    const dropped = playerAfterError({ playbackMode: 'direct_play', liveStartSec: 0, pendingSeek: 4800, videoEl: { currentTime: 0, error: { code: 2 } } });
    dropped.ctx.handleVideoError({});
    expect(dropped.startLivePlaybackFor).toHaveBeenCalledWith(expect.anything(), expect.objectContaining({ startS: 4800 }));
    expect(dropped.get('pendingSeek')).toBe(4800);
  });
});
