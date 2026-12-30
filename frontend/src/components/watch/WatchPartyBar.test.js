import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest';
import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import vm from 'node:vm';
import { parse } from 'svelte/compiler';

// There is no DOM here, so each test runs the bar's own functions against plain values.
const source = readFileSync(fileURLToPath(new URL('./WatchPartyBar.svelte', import.meta.url)), 'utf8');
const body = parse(source, { modern: true }).instance.content.body;
const functions = body
  .filter((n) => n.type === 'FunctionDeclaration')
  .map((n) => source.slice(n.start, n.end))
  .join('\n');

const ALEX = { user_id: 1, username: 'alex' };
const SAM = { user_id: 2, username: 'sam' };

function openBar(state = {}) {
  let deliver;
  let poll;
  const video = { paused: true, currentTime: 100, playbackRate: 1, play: vi.fn(async () => {}), pause: vi.fn() };
  const ctx = vm.createContext({
    room: { code: 'ABC123', playing: false, paused: true, host_user_id: 1, participants: [ALEX] },
    roomCode: 'ABC123', currentUser: { id: 1, username: 'alex' }, currentMedia: null, videoEl: video, timeOffset: 0,
    destroyed: false, syncBadge: '', chatDraft: '', sendingChat: false, errorMsg: '', chatOpen: false, messages: [], seenMsgKeys: new Set(),
    lastStateRev: -1, unsubEvents: null, pollTimer: null, remoteGuardTimer: null, applyingRemoteSync: false,
    appliedState: null, localChangeWaiting: false, postStateTimer: null, canControlPlayback: true,
    onLiveSeek: null, onSyncMedia: null, onRoomChange: vi.fn(), onNotice: vi.fn(),
    t: (s) => s, setTimeout: () => 0, clearTimeout: () => {}, clearInterval: () => {},
    setInterval: (fn) => { poll = fn; return 1; },
    subscribeEvents: (_types, fn) => { deliver = fn; return () => {}; },
    fetch: vi.fn(),
    ...state,
  });
  vm.runInContext(functions, ctx);
  ctx.connectRoomSubscriptions('ABC123');
  return { ctx, video, poll: () => poll(), deliver: (type, data) => deliver({ type, data: JSON.stringify({ type, data }) }) };
}

describe('someone joins or leaves the party', () => {
  it('leaves a paused video paused and updates who is there', () => {
    const { ctx, video, deliver } = openBar();
    deliver('watch_party.updated', { code: 'ABC123', action: 'joined', user_id: 2, host_user_id: 2, participants: [ALEX, SAM] });
    expect(video.play).not.toHaveBeenCalled();
    expect(ctx.room).toMatchObject({ paused: true, host_user_id: 2, participants: [ALEX, SAM] });
    expect(ctx.onRoomChange).toHaveBeenCalledWith(ctx.room);
  });

  it('still follows the host when playback starts', () => {
    const { video, deliver } = openBar();
    deliver('watch_party.state', { code: 'ABC123', playing: true, position_sec: 100, revision: 2 });
    expect(video.play).toHaveBeenCalledOnce();
  });
});

describe('a chat message the server refuses', () => {
  it('stays in the box with the reason shown', async () => {
    const { ctx } = openBar({ chatDraft: 'hello', fetch: vi.fn(async () => ({ ok: false, status: 429, json: async () => ({ detail: 'too fast' }) })) });
    await ctx.submitChat();
    expect(ctx).toMatchObject({ chatDraft: 'hello', errorMsg: 'too fast', messages: [] });
  });

  it('clears the reason once a message goes through', async () => {
    const { ctx } = openBar({ chatDraft: 'hello', errorMsg: 'too fast', fetch: vi.fn(async () => ({ ok: true, json: async () => ({}) })) });
    await ctx.submitChat();
    expect(ctx).toMatchObject({ chatDraft: '', errorMsg: '' });
    expect(ctx.messages).toHaveLength(1);
  });
});

describe('a viewer who was removed from the room', () => {
  it('sees the party close when the room refuses them', async () => {
    const { ctx, poll } = openBar({ fetch: vi.fn(async () => ({ ok: false, status: 403 })) });
    await poll();
    expect(ctx.room).toBeNull();
    expect(ctx.onNotice).toHaveBeenCalledOnce();
  });

  it('sees the party close when they are no longer on the list', async () => {
    const { ctx, poll } = openBar({ fetch: vi.fn(async () => ({ ok: true, json: async () => ({ code: 'ABC123', paused: true, participants: [SAM] }) })) });
    await poll();
    expect(ctx.room).toBeNull();
    expect(ctx.onNotice).toHaveBeenCalledOnce();
  });

  it('stays in the room after a short server error', async () => {
    const { ctx, poll } = openBar({ fetch: vi.fn(async () => ({ ok: false, status: 500 })) });
    await poll();
    expect(ctx.room).not.toBeNull();
  });
});

describe('the host acts right around a room update', () => {
  beforeEach(() => vi.useFakeTimers());
  afterEach(() => vi.useRealTimers());

  // The bar's own <video> listeners, attached to a stand-in that fires events like a real one.
  function openPlaying(roomState = {}) {
    const listeners = {};
    const video = {
      paused: false, currentTime: 100, playbackRate: 1, buffered: { length: 1, start: () => 0, end: () => 7200 },
      addEventListener: (type, fn) => { listeners[type] = fn; },
      removeEventListener: () => {},
      fire: (type) => listeners[type](),
      play: vi.fn(async () => { video.paused = false; video.fire('play'); }),
      pause: vi.fn(() => { video.paused = true; video.fire('pause'); }),
    };
    const server = { code: 'ABC123', playing: true, position_sec: 100, participants: [ALEX], ...roomState };
    const fetch = vi.fn(async (_url, opts) => ({ ok: true, json: async () => (opts?.method === 'POST' ? {} : { ...server }) }));
    const bar = openBar({ videoEl: video, fetch, Date, setTimeout, clearTimeout, $effect: (fn) => fn() });
    const attach = body.find((n) => n.type === 'ExpressionStatement' && source.slice(n.start, n.end).includes("addEventListener('seeked'"));
    vm.runInContext(source.slice(attach.start, attach.end), bar.ctx);
    const pushed = () => fetch.mock.calls.filter(([, o]) => o?.method === 'POST').map(([, o]) => JSON.parse(o.body));
    return { ...bar, video, server, pushed };
  }

  it('sends a pause made just after an update that changed nothing', async () => {
    const { video, poll, pushed } = openPlaying();
    await poll();
    await vi.advanceTimersByTimeAsync(100);
    video.pause();
    await vi.advanceTimersByTimeAsync(1000);
    expect(pushed()).toHaveLength(1);
    expect(pushed()[0]).toMatchObject({ paused: true });
    expect(video.play).not.toHaveBeenCalled();
  });

  it('sends a pause made while an update is still being applied', async () => {
    const { video, poll, pushed } = openPlaying({ position_sec: 200 });
    await poll();
    expect(video.currentTime).toBe(200);
    await vi.advanceTimersByTimeAsync(100);
    video.pause();
    await poll();
    expect(video.play).not.toHaveBeenCalled();
    await vi.advanceTimersByTimeAsync(1000);
    expect(pushed()).toHaveLength(1);
    expect(pushed()[0]).toMatchObject({ paused: true, position_sec: 200 });
  });

  it('keeps a seek that is about to be sent when an older update arrives', async () => {
    const { video, poll, pushed } = openPlaying();
    video.currentTime = 900;
    video.fire('seeked');
    await vi.advanceTimersByTimeAsync(100);
    await poll();
    await vi.advanceTimersByTimeAsync(1000);
    expect(video.currentTime).toBe(900);
    expect(pushed()).toHaveLength(1);
    expect(pushed()[0]).toMatchObject({ position_sec: 900 });
  });

  it('does not send back a change that came from the room', async () => {
    const { video, poll, pushed } = openPlaying({ playing: false, position_sec: 200 });
    await poll();
    video.fire('seeked');
    await vi.advanceTimersByTimeAsync(2000);
    expect(video.paused).toBe(true);
    expect(pushed()).toEqual([]);
  });

  it('does not pause the party when the browser refuses to start the video', async () => {
    const { video, poll, pushed } = openPlaying();
    video.paused = true;
    video.play = vi.fn(async () => {
      video.fire('play');
      video.fire('pause');
      throw Object.assign(new Error('blocked'), { name: 'NotAllowedError' });
    });
    await poll();
    await vi.advanceTimersByTimeAsync(2000);
    expect(video.play).toHaveBeenCalledOnce();
    expect(pushed()).toEqual([]);
  });
});

it('translates the sync badge shown before the first update', () => {
  const badge = body.flatMap((n) => n.declarations || []).find((d) => d.id.name === 'syncBadge');
  expect(source.slice(badge.init.start, badge.init.end)).toBe("$state(t('Synced'))");
});
