import { describe, it, expect, vi } from 'vitest';
import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import vm from 'node:vm';
import { parse } from 'svelte/compiler';

// There is no DOM here, so each test runs the panel's own functions against plain values.
const source = readFileSync(fileURLToPath(new URL('./ShuffleTvPanel.svelte', import.meta.url)), 'utf8');
const body = parse(source, { modern: true }).instance.content.body;
const cut = (node) => source.slice(node.start, node.end);
const functions = body
  .map((n) => (n.type === 'ExportNamedDeclaration' ? n.declaration : n))
  .filter((n) => n.type === 'FunctionDeclaration')
  .map(cut)
  .join('\n');
const onMountCall = cut(body.find((n) => n.type === 'ExpressionStatement' && n.expression.callee?.name === 'onMount'));

async function openGuide(channels, state = {}) {
  let clock = 1_000_000;
  let tick;
  const ctx = vm.createContext({
    channels: [], selectedId: '', activeChannelId: '', loading: true, reshuffling: false, errorMsg: '', seed: '',
    startFromBeginning: false, fetchedAtMs: 0, nowMs: 0, revealedKeys: {}, tickTimer: null, reqSeq: 0, destroyed: false, hideSpoilers: false,
    onTuneIn: vi.fn(), onLineupLoaded: vi.fn(), onNotice: vi.fn(), t: (s) => s,
    Date: { now: () => clock },
    setInterval: (fn) => { tick = fn; return 1; },
    onMount: (fn) => fn(),
    fetch: async () => ({ ok: true, json: async () => ({ channels }) }),
    ...state,
  });
  Object.defineProperty(ctx, 'elapsedSinceFetchSec', { get: () => Math.max(0, Math.floor((ctx.nowMs - ctx.fetchedAtMs) / 1000)) });
  vm.runInContext(functions, ctx);
  vm.runInContext(onMountCall, ctx);
  await new Promise((r) => setTimeout(r, 0));
  return { ctx, wait: (sec) => { clock += sec * 1000; tick(); } };
}

const program = (title, duration_sec, extra = {}) => ({ title, duration_sec, media_type: 'movie', rel_path: `${title}.mkv`, ...extra });

describe('a guide left open past the end of a program', () => {
  const lineup = () => [
    { id: 'a', now_playing: program('One', 60, { live_offset_sec: 10 }), up_next: [program('Two', 600, { starts_in_sec: 50 }), program('Three', 600, { starts_in_sec: 650 })] },
    { id: 'b', now_playing: program('Long', 7200, { live_offset_sec: 100 }), up_next: [program('Later', 600, { starts_in_sec: 7100 })] },
  ];

  it('moves on to the next program and tunes in at its live point', async () => {
    const { ctx, wait } = await openGuide(lineup());
    wait(80);
    ctx.tuneChannel(ctx.channels[0]);
    const [, playing, startSec, upNext] = ctx.onTuneIn.mock.calls[0];
    expect(playing.title).toBe('Two');
    expect(startSec).toBe(30);
    expect(upNext.map((p) => p.title)).toEqual(['Three', 'One']);
    expect(ctx.onLineupLoaded).toHaveBeenLastCalledWith(ctx.channels);
  });

  it('keeps every other channel at its own live point', async () => {
    const { ctx, wait } = await openGuide(lineup());
    wait(80);
    expect(ctx.channels[1].now_playing.title).toBe('Long');
    expect(ctx.liveOffsetFor(ctx.channels[1])).toBe(180);
    wait(5);
    expect(ctx.liveOffsetFor(ctx.channels[1])).toBe(185);
  });

  it('catches up after the computer was asleep for many programs', async () => {
    const { ctx, wait } = await openGuide(lineup());
    wait(50 + 600 + 600 + 60 + 25);
    expect(ctx.channels[0].now_playing.title).toBe('Two');
    expect(ctx.liveOffsetFor(ctx.channels[0])).toBe(25);
  });

  it('repeats a channel that has a single program', async () => {
    const { ctx, wait } = await openGuide([{ id: 'a', now_playing: program('Only', 60), up_next: [] }]);
    wait(75);
    expect(ctx.channels[0].now_playing.title).toBe('Only');
    expect(ctx.liveOffsetFor(ctx.channels[0])).toBe(15);
  });
});

it('keeps the channel the viewer is looking at when the guide moves on', () => {
  const effect = cut(body.find((n) => n.type === 'ExpressionStatement' && n.expression.callee?.name === '$effect'));
  let watching = true;
  let dependsOnGuide = false;
  const ctx = vm.createContext({
    activeChannelId: 'a',
    selectedId: 'b',
    $effect: (fn) => fn(),
    untrack: (fn) => { watching = false; try { return fn(); } finally { watching = true; } },
  });
  Object.defineProperty(ctx, 'channels', { get: () => { dependsOnGuide ||= watching; return [{ id: 'a' }, { id: 'b' }]; } });
  vm.runInContext(effect, ctx);
  expect(ctx.selectedId).toBe('a');
  expect(dependsOnGuide).toBe(false);
});

describe('episode titles with Anti-Spoiler Mode on', () => {
  const episode = { key: 'e1', media_type: 'tv', title: 'Show', season: 1, episode: 2, episode_name: 'The Twist', completed: false };

  it('hides the title of an unwatched episode until it is revealed', async () => {
    const { ctx } = await openGuide([], { hideSpoilers: true });
    expect(ctx.programHeadline(episode)).toBe('Show · S01E02');
    ctx.revealProgram('e1');
    expect(ctx.programHeadline(episode)).toContain('The Twist');
  });

  it('shows it for a watched episode and when the mode is off', async () => {
    const on = await openGuide([], { hideSpoilers: true });
    expect(on.ctx.programHeadline({ ...episode, completed: true })).toContain('The Twist');
    const off = await openGuide([]);
    expect(off.ctx.programHeadline(episode)).toContain('The Twist');
  });
});
