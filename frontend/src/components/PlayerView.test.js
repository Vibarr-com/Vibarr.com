import { describe, it, expect, vi } from 'vitest';
import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import vm from 'node:vm';
import { parse } from 'svelte/compiler';
import { resolveHash } from '../lib/stores/router.svelte.js';
import { MiniPlayerStore } from '../lib/stores/miniPlayer.svelte.js';
import { fileSubLang, pickRememberedAudio, pickRememberedSub } from '../lib/rememberedTracks.js';

// There is no DOM here, so each test runs the component's own functions against plain values.
const source = readFileSync(fileURLToPath(new URL('./PlayerView.svelte', import.meta.url)), 'utf8');
const ast = parse(source, { modern: true });
const cut = (node) => source.slice(node.start, node.end);

const findFunction = (name) => ast.instance.content.body.find((n) => n.type === 'FunctionDeclaration' && n.id.name === name);
const functionSource = (name) => cut(findFunction(name));

function run(names, state) {
  const ctx = vm.createContext({ Number, Math, JSON, Date, ...state });
  // Small helpers that many functions share.
  const shared = ['streamStartSec', 'currentAbsPositionSec'].filter((n) => findFunction(n) && !names.includes(n) && !(n in state));
  vm.runInContext([...shared, ...names].map(functionSource).join('\n'), ctx);
  return ctx;
}

describe('saved playback progress', () => {
  function save(state) {
    const fetch = vi.fn(async () => ({ ok: true }));
    const ctx = run(['saveProgressNow'], { selected: { rel_path: 'film.mkv', duration_s: 7200 }, castSession: null, liveStreamURL: '', liveStartSec: 0, liveDurationSec: 7200, lastSavedAt: 0, onLiveChannel: false, onProgressSaved: undefined, fetch, ...state });
    ctx.saveProgressNow();
    return JSON.parse(fetch.mock.calls[0][1].body);
  }

  it('keeps the full film length while a stream from the start is still growing', () => {
    const sent = save({ liveStreamURL: '/hls/a.m3u8', videoEl: { currentTime: 1200, duration: 1290 } });
    expect(sent).toMatchObject({ position_s: 1200, duration_s: 7200 });
  });

  it('uses the length the browser read when the file plays directly', () => {
    expect(save({ videoEl: { currentTime: 1200, duration: 7100 } }).duration_s).toBe(7100);
  });

  it('does not add liveStartSec while casting the full file', () => {
    const sent = save({ liveStreamURL: '/hls/a.m3u8', liveStartSec: 3600, castSession: { kind: 'airplay' }, videoEl: { currentTime: 3650, duration: 7200 } });
    expect(sent.position_s).toBe(3650);
  });
});

describe('a saved place in a film', () => {
  const film = { rel_path: 'film.mkv', duration_s: 6600 };

  function open(names, state) {
    const sent = [];
    const started = [];
    const ctx = run([...names, 'pickFile', 'saveProgressNow'], {
      Array, String, encodeURIComponent, pickSeq: 0, selected: null, miniDocked: true, tab: '',
      liveStreamURL: '', liveStartSec: 0, liveDurationSec: 6600, castSession: null, onLiveChannel: false, activeSub: '', rememberedShowPrefs: null,
      pickRememberedSub, tick: async () => {}, sameFile: (a, b) => a === b, rootQS: () => '', loadShowPrefsFor: async () => {},
      videoEl: { currentTime: 6300, duration: 6600 }, resolvePlayableProgramFile: () => film, noteUserInteraction: () => {}, activeShuffleChannel: null,
      startLivePlaybackFor: (_f, { startS }) => { started.push(startS); }, stopActiveHLSSession: () => {}, requestAutoFullscreen: () => {},
      fetch: async (url, opts) => {
        if (opts?.method === 'PUT') sent.push(JSON.parse(opts.body));
        return { ok: true, json: async () => (url.includes('/progress') ? { position_s: 2400 } : {}) };
      },
      ...state,
    });
    return { ctx, sent, started };
  }

  it('is where a film opens, unless the viewer asks for the start', async () => {
    const { ctx, started } = open([]);
    await ctx.pickFile(film);
    await ctx.pickFile(film, 0);
    await ctx.pickFile(film, 900);
    expect(started).toEqual([2400, 0, 900]);
  });

  it('is left alone by a channel that joins the film part-way', async () => {
    const { ctx, sent, started } = open(['launchProgramOrPick', 'handleShuffleTuneIn']);
    ctx.handleShuffleTuneIn({ id: 'x' }, {}, 6300);
    await new Promise((r) => setTimeout(r, 5));
    await ctx.saveProgressNow();
    ctx.handleShuffleTuneIn({ id: 'x' }, {}, 0);
    await new Promise((r) => setTimeout(r, 5));
    expect(started).toEqual([6300, 0]);
    expect(sent.map((s) => s.live_channel)).toEqual([true]);
  });

  it('is used again once a film is picked from the library', async () => {
    const { ctx, sent, started } = open(['playFromLibrary'], { activeShuffleChannel: { id: 'x' }, onLiveChannel: true });
    await ctx.playFromLibrary(film);
    await ctx.saveProgressNow();
    expect(vm.runInContext('activeShuffleChannel', ctx)).toBe(null);
    expect(started).toEqual([2400]);
    expect(sent.at(-1).live_channel).toBe(false);
  });

  it('is left alone by the floating player too', async () => {
    const dispatched = [];
    const ctx = run(['minimizeToMiniPlayer'], {
      selected: film, streamURL: '/s', onLiveChannel: true, castSession: null, displayTitleFor: () => '', currentAbsPositionSec: () => 6300, onBack: null,
      CustomEvent: class { constructor(_n, init) { dispatched.push(init.detail); } }, window: { dispatchEvent: () => true }, setTab: () => {},
    });
    await ctx.minimizeToMiniPlayer();
    expect(dispatched[0].liveChannel).toBe(true);
    const store = new MiniPlayerStore();
    store.dock(dispatched[0]);
    expect(store.liveChannel).toBe(true);
    const dock = readFileSync(fileURLToPath(new URL('./MiniPlayerDock.svelte', import.meta.url)), 'utf8');
    expect(dock).toContain('live_channel: miniPlayer.liveChannel');
    expect(dock).toContain("if (miniPlayer.liveChannel) query.live = '1';");
  });
});

describe('a copied scene link', () => {
  async function copy(state) {
    let link = '';
    const ctx = run(['copySceneLink'], {
      String, URL, URLSearchParams, window: { location: { href: 'http://host/vibarr/?tab=stats#media-player?path=other.mkv&t=5' } }, onDemandTarget: null, selected: null,
      formatSceneClock: () => '', t: (s) => s, onNotice: () => {}, navigator: { clipboard: { writeText: async (text) => { link = text; } } }, ...state,
    });
    await ctx.copySceneLink(754.6);
    const url = new URL(link);
    expect(url.origin + url.pathname + url.search).toBe('http://host/vibarr/');
    return resolveHash(url.hash, { role: 'member', hiddenRoutes: new Set(), profileLoaded: true });
  }

  it('opens that file at that second', async () => {
    const { route, params } = await copy({ selected: { rel_path: 'Films/A & B?.mkv', root_id: 'r2' } });
    expect(route).toBe('media-player');
    expect(params).toEqual({ path: 'Films/A & B?.mkv', root_id: 'r2', t: '754' });
  });

  it('opens a streamed title', async () => {
    const { params } = await copy({ onDemandTarget: { titleId: 9, mediaType: 'tv' } });
    expect(params).toEqual({ title_id: '9', media_type: 'tv', t: '754' });
  });

  it('gives its time only to the title it names', () => {
    const effect = ast.instance.content.body.find((n) => n.type === 'ExpressionStatement' && n.expression.callee?.name === '$effect' && cut(n).includes('appliedInitialTitleKey === targetKey'));
    const open = (state) => {
      const pickFile = vi.fn();
      const movie = { title_id: 9, key: 'k', media_type: 'movie', primary: { rel_path: 'nine.mkv' } };
      const ctx = run([], {
        $effect: (fn) => fn(), loading: false, initialPath: '', initialTitleId: 9, initialEpisodeId: 0, initialMediaType: 'movie', initialTime: 754, appliedInitialTitleKey: '',
        catalog: { movies: [movie], series: [] }, tab: '', viewMode: '', openTitleKey: '', pickFile, ...state,
      });
      vm.runInContext(cut(effect), ctx);
      return pickFile.mock.calls;
    };
    expect(open({})).toEqual([[{ rel_path: 'nine.mkv' }, 754]]);
    expect(open({ initialTime: 0 })).toEqual([]);
    expect(open({ initialPath: 'nine.mkv' })).toEqual([]);
  });
});

describe('subtitle timing', () => {
  function subURL(state) {
    const decl = ast.instance.content.body
      .flatMap((n) => (n.type === 'VariableDeclaration' ? n.declarations : []))
      .find((d) => d.id.name === 'subURL');
    const ctx = vm.createContext({
      $derived: { by: (fn) => fn() }, encodeURIComponent, Math, apiUrl: (u) => u, rootQS: () => '',
      selected: { rel_path: 'film.mkv' }, castSession: null, activeSub: 'emb:2', subOffsetMs: 0, liveStreamURL: '', liveStartSec: 0, ...state,
    });
    return new URL(vm.runInContext(cut(decl.init), ctx), 'http://x').searchParams.get('offset_ms');
  }

  it('moves the lines back by the point the stream started at', () => {
    const live = { liveStreamURL: '/hls/a.m3u8', liveStartSec: 2400 };
    expect(subURL({ ...live, subOffsetMs: 500 })).toBe('-2399500');
    expect(subURL({ ...live, activeSub: 'film.en.srt' })).toBe('-2400000');
  });

  it('only applies the chosen offset when the file plays directly', () => {
    expect(subURL({ subOffsetMs: -300 })).toBe('-300');
  });

  it('leaves the lines alone while casting, where the whole file is playing', () => {
    expect(subURL({ liveStreamURL: '/hls/a.m3u8', liveStartSec: 2400, castSession: { streamURL: '/cast/a', subtitleURL: '' } })).toBe('0');
  });

  it('drops the lines that ended before the stream started', () => {
    const track = { cues: [{ startTime: 0, endTime: 0 }, { startTime: 0, endTime: 1.5 }, { startTime: 2, endTime: 4 }] };
    track.removeCue = (c) => track.cues.splice(track.cues.indexOf(c), 1);
    const ctx = run(['dropEndedLines'], { Array });
    ctx.dropEndedLines({ target: { track } });
    expect(track.cues.map((c) => c.endTime)).toEqual([1.5, 4]);
    expect(() => ctx.dropEndedLines({ target: {} })).not.toThrow();
  });
});

describe('changing the playback quality', () => {
  function pick(quality, state) {
    const startLivePlaybackFor = vi.fn(async () => {});
    const ctx = run(['selectPlaybackQuality'], { selected: { rel_path: 'film.mp4' }, castSession: null, playbackQuality: 'auto', playbackReady: true, playbackError: '', liveStartSec: 0, pendingSeek: 0, fallbackTriedFor: '', fileKey: (f) => f.rel_path, startLivePlaybackFor, ...state });
    ctx.selectPlaybackQuality(quality, 1500);
    return { ctx, startLivePlaybackFor };
  }

  it('remembers the position for every quality, as each of them can end in direct play', () => {
    const { ctx, startLivePlaybackFor } = pick('auto', { playbackQuality: '720p', liveStartSec: 600 });
    expect(ctx.pendingSeek).toBe(2100);
    expect(startLivePlaybackFor.mock.calls[0][1]).toMatchObject({ quality: 'auto', startS: 2100 });
  });

  it('leaves the film alone when the quality in use is picked again', () => {
    expect(pick('auto').startLivePlaybackFor).not.toHaveBeenCalled();
  });

  it('tries the same quality again after playback failed', () => {
    expect(pick('auto', { playbackError: 'failed' }).startLivePlaybackFor).toHaveBeenCalledOnce();
  });
});

describe('switching to another version of the film', () => {
  function switchAt(curTime, state) {
    const player = [];
    const walk = (n) => {
      if (!n || typeof n !== 'object') return;
      if (Array.isArray(n)) return n.forEach(walk);
      if (n.type === 'Component' && n.name === 'CinemaPlayer') player.push(n);
      for (const [k, v] of Object.entries(n)) if (k !== 'metadata') walk(v);
    };
    walk(ast.fragment);
    const handler = player[0].attributes.find((a) => a.name === 'onSelectVersion').value;
    const pickFile = vi.fn();
    const ctx = vm.createContext({ castSession: null, liveStartSec: 0, onLiveChannel: false, pickFile, ...state });
    if (findFunction('streamStartSec')) vm.runInContext(functionSource('streamStartSec'), ctx);
    vm.runInContext(cut((Array.isArray(handler) ? handler[0] : handler).expression), ctx)({ rel_path: 'other.mkv' }, curTime);
    return pickFile.mock.calls[0][1];
  }

  it('carries on at the place in the film, not at the time since the stream started', () => {
    expect(switchAt(120, { liveStartSec: 2400 })).toBe(2520);
  });

  it('uses the player time as it is when the whole file is playing', () => {
    expect(switchAt(120)).toBe(120);
    expect(switchAt(2520, { liveStartSec: 2400, castSession: { kind: 'airplay' } })).toBe(2520);
  });
});

describe('controls used while casting', () => {
  function casting(names, state) {
    const startLivePlaybackFor = vi.fn(async () => {});
    const ctx = run(names, {
      selected: { rel_path: 'film.mkv' }, castSession: { kind: 'chromecast', streamURL: '/cast/a' },
      liveStreamURL: '/hls/a.m3u8', liveStartSec: 600, playbackQuality: 'auto', playbackReady: true, playbackError: '',
      pendingSeek: 0, activeAudioStream: 1, chosenAudioStream: null, audioTracks: [{ index: 2, language: 'fr' }],
      persistShowPrefs: () => {}, startLivePlaybackFor, ...state,
    });
    return { ctx, startLivePlaybackFor };
  }

  it('remembers a new quality without restarting the stream being cast', async () => {
    const { ctx, startLivePlaybackFor } = casting(['selectPlaybackQuality']);
    await ctx.selectPlaybackQuality('720p', 1800);
    expect(startLivePlaybackFor).not.toHaveBeenCalled();
    expect(vm.runInContext('pendingSeek', ctx)).toBe(0);
    expect(vm.runInContext('playbackQuality', ctx)).toBe('720p');
  });

  it('remembers a new audio track without restarting the stream being cast', async () => {
    const { ctx, startLivePlaybackFor } = casting(['selectAudioTrack']);
    await ctx.selectAudioTrack(2, 1800);
    expect(startLivePlaybackFor).not.toHaveBeenCalled();
    expect(vm.runInContext('chosenAudioStream', ctx)).toBe(2);
  });

  it('skips the intro by moving the cast stream itself', () => {
    const videoEl = { currentTime: 30 };
    const { ctx, startLivePlaybackFor } = casting(['jumpSkipMarker'], { videoEl, activeSkipPrompt: { target: 95 }, playTimeSec: 30 });
    ctx.jumpSkipMarker();
    expect(startLivePlaybackFor).not.toHaveBeenCalled();
    expect(videoEl.currentTime).toBe(95);
  });

  it('seeks the cast stream directly instead of starting a new local stream', () => {
    const lines = source.split('\n').filter((l) => l.includes('onLiveSeek={'));
    expect(lines.length).toBeGreaterThan(0);
    for (const l of lines) expect(l).toContain('!castSession');
  });

  it('applies the remembered choice when casting stops', () => {
    const videoEl = { currentTime: 1800 };
    const { ctx, startLivePlaybackFor } = casting(['stopCast'], {
      videoEl, liveStreamURL: '', playbackMode: 'direct_play', playbackQuality: '720p', castStatus: '',
      stopActiveHLSSession: () => {}, fallbackTriedFor: '', fileKey: () => 'k',
    });
    ctx.stopCast();
    expect(startLivePlaybackFor).toHaveBeenCalledWith(expect.anything(), expect.objectContaining({ quality: '720p', startS: 1800 }));
  });
});

describe('auto-play at the end of an episode', () => {
  it('starts the next episode without waiting for the progress save to answer', async () => {
    const pickFile = vi.fn();
    const ctx = run(['handlePlaybackEnded'], {
      saveProgressNow: () => new Promise(() => {}), stopAfterEpisode: false, sleepPolicy: { enabled: false },
      lastUserInteractionAt: Date.now(), untouchedAutoPlays: 0, activeShuffleChannel: null, stillWatchingPrompt: null,
      nextEpisodeItem: { kind: 'file', file: { rel_path: 'show/e02.mkv' } }, pickFile, openOnDemandEpisode: vi.fn(), videoEl: {},
    });
    ctx.handlePlaybackEnded();
    await new Promise((r) => setTimeout(r, 20));
    expect(pickFile).toHaveBeenCalledWith({ rel_path: 'show/e02.mkv' });
  });
});

describe('Continue in "Are You Still Watching?"', () => {
  function press(state) {
    const calls = { play: vi.fn(async () => {}), playNextEpisode: vi.fn(), advanceShuffleProgram: vi.fn() };
    const button = [];
    const walk = (n) => {
      if (!n || typeof n !== 'object') return;
      if (Array.isArray(n)) return n.forEach(walk);
      if (n.type === 'RegularElement' && n.name === 'button' && cut(n).includes("t('Continue')")) button.push(n);
      for (const [k, v] of Object.entries(n)) if (k !== 'metadata') walk(v);
    };
    walk(ast.fragment);
    const ctx = run(findFunction('continueWatching') ? ['continueWatching'] : [], {
      noteUserInteraction: () => {}, stillWatchingPrompt: { reason: 'binge' }, activeShuffleChannel: null,
      videoEl: { ended: true, play: calls.play }, ...calls, ...state(calls),
    });
    vm.runInContext(`(${cut([button[0].attributes.find((a) => a.name === 'onclick').value].flat()[0].expression)})`, ctx)();
    expect(vm.runInContext('stillWatchingPrompt', ctx)).toBe(null);
    return Object.entries(calls).filter(([, fn]) => fn.mock.calls.length).map(([name]) => name);
  }

  it('goes on to the next episode once this one has ended', () => {
    expect(press(() => ({}))).toEqual(['playNextEpisode']);
    expect(press(() => ({ activeShuffleChannel: { id: 'x' } }))).toEqual(['advanceShuffleProgram']);
  });

  it('goes on with an episode that was paused part-way', () => {
    expect(press(({ play }) => ({ videoEl: { ended: false, play } }))).toEqual(['play']);
  });
});

describe('closing the device list without picking a device', () => {
  it('keeps the position on this screen', async () => {
    const state = {
      selected: { rel_path: 'film.mkv' }, castSession: null, castBusy: false, castStatus: '', playbackError: '',
      liveStartSec: 0, liveStreamURL: '', playbackMode: 'direct_play', playbackQuality: 'auto', playbackReady: true,
      chosenAudioStream: null, activeAudioStream: -1, fallbackTriedFor: '', pendingSeek: 0,
      activeSub: '', subOffsetMs: 0, airPlayActive: false, remoteCastState: 'disconnected',
      sameFile: () => true, fileKey: () => 'k', t: (s) => s, tick: async () => {}, stopActiveHLSSession: () => {},
      startLivePlaybackFor: vi.fn(async () => {}), mintCastSession: async () => ({ streamURL: '/cast/a' }),
    };
    const ctx = run(['startCast', 'stopCast'], state);
    const videoEl = {
      currentTime: 1500, paused: true, load() {},
      remote: {
        // By the time the list is closed the cast stream has loaded and moved to the position.
        prompt: async () => { vm.runInContext('pendingSeek = 0', ctx); throw { name: 'NotAllowedError' }; },
      },
    };
    ctx.videoEl = videoEl;
    await ctx.startCast('chromecast');
    expect(vm.runInContext('castSession', ctx)).toBe(null);
    expect(vm.runInContext('pendingSeek', ctx)).toBe(1500);
    expect(vm.runInContext('castBusy', ctx)).toBe(false);
  });

  it('keeps the position when the stream for the TV has its own clock', async () => {
    const state = {
      selected: { rel_path: 'film.mkv' }, castSession: null, castBusy: false, castStatus: '', playbackError: '',
      liveStartSec: 600, liveStreamURL: '/hls/a.m3u8', playbackMode: 'direct_stream', playbackQuality: 'auto', playbackReady: true,
      chosenAudioStream: null, activeAudioStream: 2, fallbackTriedFor: '', pendingSeek: 0,
      activeSub: '', subOffsetMs: 0, airPlayActive: false, remoteCastState: 'disconnected',
      sameFile: () => true, fileKey: () => 'k', t: (s) => s, tick: async () => {}, stopActiveHLSSession: () => {},
      startLivePlaybackFor: vi.fn(async () => {}), mintCastSession: vi.fn(async () => ({ streamURL: '/cast/a', remuxed: true, startS: 1495 })),
    };
    const ctx = run(['startCast', 'stopCast'], state);
    ctx.videoEl = { currentTime: 900, paused: true, load() {}, remote: { prompt: async () => { ctx.videoEl.currentTime = 4; throw { name: 'NotAllowedError' }; } } };
    await ctx.startCast('chromecast');
    expect(state.mintCastSession.mock.calls[0][0]).toMatchObject({ startS: 1500, audioStream: 2 });
    expect(state.startLivePlaybackFor.mock.calls[0][1]).toMatchObject({ startS: 1500 });
  });

  it('keeps the position when casting stops before the cast stream has loaded', () => {
    const ctx = run(['stopCast'], {
      selected: { rel_path: 'film.mkv' }, castSession: { kind: 'chromecast' }, castStatus: '', pendingSeek: 1500, videoEl: { currentTime: 0 },
      liveStreamURL: '', playbackMode: 'direct_play', playbackQuality: 'auto', chosenAudioStream: null, activeAudioStream: -1,
    });
    ctx.stopCast();
    expect(vm.runInContext('pendingSeek', ctx)).toBe(1500);
  });
});

describe('a film converted for the TV, joined part-way', () => {
  const converted = { selected: { rel_path: 'film.mkv', duration_s: 7200 }, liveStreamURL: '', liveStartSec: 0, liveDurationSec: 7200 };

  it('saves the place in the film, not the time since the cast began', () => {
    const sent = [];
    const ctx = run(['saveProgressNow'], {
      ...converted, castSession: { kind: 'chromecast', remuxed: true, startS: 3600 }, videoEl: { currentTime: 15, duration: 20 }, lastSavedAt: 0, onLiveChannel: false,
      fetch: async (_url, opts) => { sent.push(JSON.parse(opts.body)); return { ok: true }; },
    });
    ctx.saveProgressNow();
    expect(sent[0]).toMatchObject({ position_s: 3615, duration_s: 7200 });
  });

  it('goes on at that place when the TV ends the cast', () => {
    const effect = ast.instance.content.body.find((n) => n.type === 'ExpressionStatement' && n.expression.callee?.name === '$effect' && cut(n).includes('attachCastListeners'));
    for (const [kind, end] of [['chromecast', (on) => on.onRemoteState('disconnected')], ['airplay', (on) => on.onAirPlayState(false)]]) {
      let on = null;
      const startLivePlaybackFor = vi.fn();
      const ctx = run(['stopCast'], {
        ...converted, castSession: { kind, remuxed: true, startS: 3600 }, castStatus: '', pendingSeek: 0, playbackMode: 'direct_stream', playbackQuality: 'auto',
        chosenAudioStream: null, activeAudioStream: -1, fallbackTriedFor: '', fileKey: () => 'k', stopActiveHLSSession: () => {}, startLivePlaybackFor,
        videoEl: { currentTime: 1200 }, $effect: (fn) => fn(), detectCastCapabilities: () => ({}), attachCastListeners: (_el, callbacks) => { on = callbacks; },
      });
      vm.runInContext(cut(effect), ctx);
      end(on);
      expect(vm.runInContext('castSession', ctx)).toBe(null);
      expect(startLivePlaybackFor.mock.calls[0]?.[1]).toMatchObject({ startS: 4800 });
    }
  });
});

describe('starting a stream that is copied, not converted', () => {
  async function startAt(startS, session) {
    const answers = {
      '/api/v1/player/play-info': { mode: 'direct_stream', duration_s: 7200 },
      '/api/v1/player/hls/start': { session: { id: 'a', playlist_url: '/hls/a.m3u8', mode: 'direct_stream', ...session } },
    };
    const videoEl = { currentTime: 0, duration: 40 };
    const ctx = run(['startLivePlaybackFor', 'onMetaLoaded', 'onTimeUpdate'], {
      Array, selected: { rel_path: 'film.mkv' }, sameFile: () => true, playReqSeq: 0, playbackQuality: 'auto', chosenAudioStream: null, rememberedShowPrefs: null,
      castSession: null, liveStreamURL: '', liveStartSec: 0, liveLeadSec: 0, pendingSeek: 0, playTimeSec: 0, lastSavedAt: Date.now(), videoEl,
      detectClientCaps: () => ({ supports_hls: true }), stopActiveHLSSession: () => {}, formatPlaybackBadge: () => '', apiUrl: (u) => u, t: (s) => s,
      fetch: async (url) => ({ ok: true, json: async () => answers[url] }),
    });
    await ctx.startLivePlaybackFor(ctx.selected, { startS });
    ctx.onMetaLoaded();
    ctx.onTimeUpdate();
    return { videoEl, clock: vm.runInContext('playTimeSec', ctx), start: vm.runInContext('liveStartSec', ctx) };
  }

  it('goes on to the asked-for spot from the keyframe the stream begins at', async () => {
    expect(await startAt(1208, { start_s: 1200.5 })).toMatchObject({ start: 1200.5, clock: 1208, videoEl: { currentTime: 7.5 } });
  });

  it('believes a stream that begins at the very start of the film', async () => {
    expect(await startAt(8, { start_s: 0 })).toMatchObject({ start: 0, clock: 8 });
  });

  it('leaves a converted stream, which begins where it was asked to, alone', async () => {
    expect(await startAt(1208.4, { start_s: 1208 })).toMatchObject({ start: 1208, videoEl: { currentTime: 0 } });
  });
});

describe('subtitles when a film is opened', () => {
  async function open({ sidecars = [], tracks = [], prefs = null }) {
    const ctx = run(['pickFile'], {
      Array, String, encodeURIComponent, setTimeout,
      pickSeq: 0, selected: null, videoEl: null, miniDocked: true, liveStreamURL: '', activeSub: '', rememberedShowPrefs: prefs, pickRememberedSub,
      subOptionValue: (s) => s, tick: async () => {}, sameFile: () => true, rootQS: () => '', loadShowPrefsFor: async () => {},
      startLivePlaybackFor: async () => {}, stopActiveHLSSession: () => {}, saveProgressNow: async () => {}, noteUserInteraction: () => {},
      fileKey: (f) => f.rel_path, onDemandTarget: null, activeShuffleChannel: null, isOwner: true,
      fetch: async (url) => ({ ok: true, json: async () => (url.includes('/tracks') ? { tracks } : {}) }),
    });
    await ctx.pickFile({ rel_path: 'film.mkv', subtitles: sidecars });
    await new Promise((r) => setTimeout(r, 5));
    return vm.runInContext('activeSub', ctx);
  }
  const full = { index: 2, language: 'eng', label: 'ENG (Embedded)', default: true, forced: false };
  const signs = { index: 3, language: 'eng', label: 'ENG (Forced, Embedded)', default: true, forced: true };

  it('stay off until the viewer asks for them', async () => {
    expect(await open({ sidecars: ['film.en.srt'] })).toBe('');
    expect(await open({ tracks: [full] })).toBe('');
    expect(await open({ tracks: [{ ...full, default: false }] })).toBe('');
  });

  it('show the lines a film marks as needed for everyone', async () => {
    expect(await open({ tracks: [full, signs] })).toBe('emb:3');
    expect(await open({ tracks: [full, signs], prefs: { subtitle_key: 'off' } })).toBe('');
  });

  it('come back as the viewer left them', async () => {
    expect(await open({ tracks: [full, signs], prefs: { subtitle_key: 'emb:2' } })).toBe('emb:2');
    expect(await open({ tracks: [full, signs], prefs: { subtitle_lang: 'eng' } })).toBe('emb:2');
  });
});

describe('the next episode of a show', () => {
  it('keeps the subtitle language when its file has another name', async () => {
    const selected = { title_id: 5, rel_path: 'S01E02.mkv', subtitles: ['Show/S01E02.de.srt', 'Show/S01E02.fr.srt'] };
    const ctx = run(['loadShowPrefsFor'], {
      String, encodeURIComponent, selected, activeSub: '', embeddedTracks: [], availableSubtitles: selected.subtitles, videoEl: null, playerSpeed: 1, playerAudioBoost: 'off',
      subOptionValue: (s) => s, subOptionLabel: (s) => s, suppressShowPrefSave: false, rememberedShowPrefs: null, pickRememberedSub,
      fetch: async () => ({ ok: true, json: async () => ({ prefs: { subtitle_key: 'Show/S01E01.fr.srt', subtitle_lang: 'fr' } }) }),
    });
    await ctx.loadShowPrefsFor(selected);
    expect(vm.runInContext('activeSub', ctx)).toBe('Show/S01E02.fr.srt');
  });

  it('remembers the language of the chosen track, not a word from its label', () => {
    const lang = (activeSub, embeddedTracks) => run(['currentSubLangCode'], {
      String, activeSub, embeddedTracks, fileSubLang, subOptionValue: (s) => (typeof s === 'string' ? s : `emb:${s.index}`),
      subOptionLabel: (s) => (typeof s === 'string' ? s.split('/').pop() : s.label), availableSubtitles: [activeSub, ...embeddedTracks],
    }).currentSubLangCode();
    expect(lang('Show/The Office S01E01.fr.srt', [])).toBe('fr');
    expect(lang('emb:4', [{ index: 4, language: 'ger', label: 'Track 4 (SDH, Embedded)' }])).toBe('ger');
  });

  it('keeps the audio language when the tracks are in another order', async () => {
    const asked = [];
    const ctx = run(['startLivePlaybackFor'], {
      Array, String, selected: { rel_path: 'S01E02.mkv' }, sameFile: () => true, playReqSeq: 0, chosenAudioStream: null, pickRememberedAudio,
      rememberedShowPrefs: { audio_track: 2, audio_lang: 'jpn' }, liveStreamURL: '', videoEl: null, tick: async () => {},
      detectClientCaps: () => ({ supports_hls: true }), stopActiveHLSSession: () => {}, formatPlaybackBadge: () => '', t: (s) => s,
      fetch: async (_url, opts) => {
        asked.push(JSON.parse(opts.body).client.audio_stream);
        return { ok: true, json: async () => ({ mode: 'direct_play', decision: { audio_stream: 2 }, media: { audio: [{ index: 1, language: 'jpn' }, { index: 2, language: 'eng' }] } }) };
      },
    });
    await ctx.startLivePlaybackFor(ctx.selected, {});
    expect(asked.at(-1)).toBe(1);
  });
});

describe('closing the tab', () => {
  function leave() {
    const mount = ast.instance.content.body.find((n) => n.type === 'ExpressionStatement' && n.expression.callee?.name === 'onMount');
    const calls = [];
    const listeners = { window: {}, document: {} };
    const on = (where) => ({ addEventListener: (name, fn) => { listeners[where][name] = fn; }, removeEventListener: () => {} });
    const ctx = run(['saveProgressNow', 'stopActiveHLSSession'], {
      URLSearchParams, String, encodeURIComponent, setInterval: () => 0, clearInterval: () => {},
      window: { ...on('window'), location: { search: '' } }, document: { ...on('document'), visibilityState: 'visible' },
      onMount: (fn) => fn(), initialTime: 0, initialTab: '', initialPath: '', isOwner: false,
      loadPreferencesAndPolicy: () => {}, loadLibrary: () => {}, setTab: () => {}, subscribeEvents: () => () => {},
      selected: { rel_path: 'film.mkv', duration_s: 7200 }, castSession: null, liveStreamURL: '/hls/a.m3u8', liveStartSec: 600, liveDurationSec: 7200,
      lastSavedAt: 0, onLiveChannel: false, activeHLSSessionId: 'a', videoEl: { currentTime: 14, duration: 60, paused: false },
      fetch: async (url, opts) => { calls.push({ url, ...opts }); return { ok: true }; },
    });
    vm.runInContext(cut(mount), ctx);
    return { calls, listeners, ctx };
  }

  it('saves the position in a request that outlives the page, before the stream ends', () => {
    const { calls, listeners } = leave();
    listeners.window.pagehide();
    expect(calls.map((c) => c.method)).toEqual(['PUT', 'DELETE']);
    expect(calls[0].keepalive).toBe(true);
    expect(JSON.parse(calls[0].body).position_s).toBe(614);
  });

  it('saves when the phone is locked or another tab comes to the front', () => {
    const { calls, listeners, ctx } = leave();
    ctx.document.visibilityState = 'hidden';
    listeners.document.visibilitychange?.();
    expect(calls.map((c) => c.method)).toEqual(['PUT']);
    ctx.document.visibilityState = 'visible';
    listeners.document.visibilitychange?.();
    expect(calls).toHaveLength(1);
  });
});

describe('Skip Intro and Skip Credits', () => {
  it('are handed to the player, which is what fills the screen', () => {
    const player = [];
    const walk = (n) => {
      if (!n || typeof n !== 'object') return;
      if (Array.isArray(n)) return n.forEach(walk);
      if (n.type === 'Component' && n.name === 'CinemaPlayer') player.push(n);
      for (const [k, v] of Object.entries(n)) if (k !== 'metadata') walk(v);
    };
    walk(ast.fragment);
    const props = player[0].attributes.map((a) => a.name);
    expect(props).toContain('skipLabel');
    expect(props).toContain('onSkip');
  });
});

describe('the title cards', () => {
  function cards(files, onDemandCatalog = []) {
    const decl = ast.instance.content.body.flatMap((n) => (n.type === 'VariableDeclaration' ? n.declarations : [])).find((d) => d.id.name === 'catalog');
    const ctx = run(['fileKey', 'progressPct', 'sortVariants', 'filePlayScore'].filter(findFunction), {
      Map, Boolean, $derived: { by: (fn) => fn() }, visibleFiles: files, onDemandCatalog, canStreamOnDemand: true, activeSource: 'all', fileKey: (f) => f.rel_path,
    });
    return vm.runInContext(cut(decl.init), ctx);
  }
  const film = (title_id, year, extra) => ({ media_type: 'movie', title: 'Dune', year, title_id, ...extra });

  it('keep two films with one name apart', () => {
    const streams = [film(9, 1984), film(50, 2021)];
    for (const list of [streams, [...streams].reverse()]) {
      const { movies } = cards([film(9, 1984, { rel_path: 'dune84.mkv' })], list);
      expect(Object.fromEntries(movies.map((m) => [m.title_id, m.variants.length]))).toEqual({ 9: 1, 50: 0 });
    }
  });

  it('keep two shows with one name apart', () => {
    const show = (title_id, year, extra) => ({ media_type: 'tv', title: 'Battlestar', year, title_id, ...extra });
    const { series } = cards([show(3, 1978, { season: 1, episode: 1, rel_path: 'old.mkv' })], [show(4, 2004, { episodes: [{ season: 1, episode: 1, episode_id: 8 }] })]);
    expect(Object.fromEntries(series.map((s) => [s.title_id, s.localEpisodeCount]))).toEqual({ 3: 1, 4: 0 });
  });

  it('still join a file the library could not identify', () => {
    const { movies } = cards([film(0, 2020, { rel_path: 'dune.mkv' })], [film(50, 2021)]);
    expect(movies).toHaveLength(1);
    expect(movies[0]).toMatchObject({ title_id: 50, canStream: true });
    expect(cards([film(0, 1984, { rel_path: 'dune.mkv' })], [film(50, 2021)]).movies).toHaveLength(2);
  });

  it('list a special on its own, not as a version of season 1 episode 1', () => {
    const episode = { media_type: 'tv', title: 'Show', title_id: 5, episode: 1 };
    const [show] = cards([{ ...episode, rel_path: 's00e01.mkv', completed: true }, { ...episode, season: 1, rel_path: 's01e01.mkv' }]).series;
    expect(show.episodes.map((e) => [e.season, e.variants.length, e.completed])).toEqual([[0, 1, true], [1, 1, false]]);
    expect(cards([{ media_type: 'tv', title: 'Show', rel_path: 'show.mkv' }]).series[0].episodes[0].season).toBe(1);
  });
});

describe('a show picked by its title only', () => {
  const file = (name) => ({ rel_path: name });
  const episodes = [{ season: 0, episode: 1, primary: file('s00e01') }, { season: 1, episode: 1, primary: file('s01e01') }];
  const play = (prog, list = episodes) => run(['resolvePlayableProgramFile'], { catalog: { series: [{ title_id: 5, episodes: list }], movies: [] }, combinedFiles: [] })
    .resolvePlayableProgramFile({ media_type: 'tv', title_id: 5, ...prog })?.rel_path;

  it('starts with a numbered episode, and with a special only when that is asked for', () => {
    expect(play({})).toBe('s01e01');
    expect(play({ episode: 1 })).toBe('s00e01');
    expect(play({ season: 1, episode: 1 })).toBe('s01e01');
    expect(play({}, episodes.slice(0, 1))).toBe('s00e01');
  });
});

describe('searching a slow library', () => {
  function library(fetch) {
    return run(['loadLibrary', 'loadMoreLibrary', 'libraryPageURL', 'mergeLibraryPage'], {
      String, Boolean, Array, Set, URLSearchParams, AbortController, setTimeout: (fn) => setTimeout(fn, 0), LIBRARY_PAGE: 240, libraryLoadSeq: 0, libraryAbort: null, searchQuery: '',
      loading: false, firstPagePending: false, loadingMore: false, libraryHasMore: true, libraryNextOffset: 240, libraryTick: 0, libraryQuery: '', loadError: '',
      files: [], onDemandCatalog: [], initialPath: '', initialTitleId: 0, t: (s) => s, fetch,
    });
  }

  it('drops the request for what was typed before', () => {
    const signals = [];
    const ctx = library((_url, opts) => { signals.push(opts?.signal); return new Promise(() => {}); });
    ctx.loadLibrary({ quiet: true });
    ctx.loadLibrary({ quiet: true });
    expect(signals.map((s) => s?.aborted)).toEqual([true, false]);
  });

  it('asks for a page again when the server was busy, instead of ending the list', async () => {
    const answers = [{ ok: false, status: 429 }, { ok: true, status: 200, json: async () => ({ files: [], has_more: false }) }];
    const ctx = library(async () => answers.shift());
    await ctx.loadMoreLibrary();
    expect([ctx.libraryHasMore, ctx.loadingMore, ctx.libraryNextOffset]).toEqual([true, false, 240]);
    await ctx.loadMoreLibrary();
    expect([ctx.libraryHasMore, ctx.libraryNextOffset]).toEqual([false, 480]);
  });
});
