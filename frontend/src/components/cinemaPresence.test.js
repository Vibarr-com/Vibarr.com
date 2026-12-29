import { describe, it, expect, vi } from 'vitest';
import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import vm from 'node:vm';
import { parse } from 'svelte/compiler';

const read = (name) => readFileSync(fileURLToPath(new URL(name, import.meta.url)), 'utf8');

function find(node, test) {
  if (!node || typeof node !== 'object') return null;
  if (!Array.isArray(node) && test(node)) return node;
  for (const [k, v] of Object.entries(node)) {
    const hit = k === 'metadata' ? null : find(v, test);
    if (hit) return hit;
  }
  return null;
}

describe('the sign that somebody is watching', () => {
  function player() {
    const source = read('./CinemaPlayer.svelte');
    const ast = parse(source, { modern: true });
    const cut = (n) => source.slice(n.start, n.end);
    const onUserInteract = vi.fn();
    const timers = [];
    const ctx = vm.createContext({
      Boolean, onUserInteract, hudVisible: false, idleTimer: null, playing: false, openMenu: '', scrubbing: false, videoEl: {}, shellEl: {},
      audioBoost: 'off', isFullscreen: false, document: { fullscreenElement: null }, keyboardFocusInHud: () => true,
      setTimeout: (fn) => { timers.push(fn); return 1; }, clearTimeout: () => {},
    });
    const functions = ast.instance.content.body.filter((n) => n.type === 'FunctionDeclaration' && ['wakeHud', 'showHud', 'syncFullscreenState'].includes(n.id.name));
    vm.runInContext(functions.map(cut).join('\n'), ctx);
    const video = find(ast.fragment, (n) => n.type === 'RegularElement' && n.name === 'video');
    const handler = video.attributes.find((a) => a.name === 'onplay').value;
    return { ctx, onUserInteract, timers, start: vm.runInContext(`(${cut([handler].flat()[0].expression)})`, ctx) };
  }

  it('is not an episode that started by itself', () => {
    const { ctx, onUserInteract, timers, start } = player();
    start();
    ctx.syncFullscreenState();
    timers.at(-1)();
    expect(ctx.hudVisible).toBe(true);
    expect(onUserInteract).not.toHaveBeenCalled();
  });

  it('is the mouse moving over the player', () => {
    const { ctx, onUserInteract } = player();
    ctx.wakeHud();
    expect(ctx.hudVisible).toBe(true);
    expect(onUserInteract).toHaveBeenCalledOnce();
  });

  it('is a click or key anywhere on the Watch page', () => {
    const win = find(parse(read('./PlayerView.svelte'), { modern: true }).fragment, (n) => n.type === 'SvelteWindow');
    expect(win?.attributes.map((a) => a.name)).toEqual(['onpointerdown', 'onkeydown']);
  });
});

describe('the length on the timeline', () => {
  it('is that of the film, also for a stream that begins part-way and cannot be seeked', () => {
    const source = read('./CinemaPlayer.svelte');
    const decl = find(parse(source, { modern: true }).instance, (n) => n.type === 'VariableDeclarator' && n.id.name === 'effectiveDuration');
    const length = (state) => vm.runInNewContext(source.slice(decl.init.start, decl.init.end), { Number, $derived: (v) => v, onLiveSeek: null, knownDuration: 7200, ...state });
    expect(length({ timeOffset: 3600, duration: 3600 })).toBe(7200);
    expect(length({ timeOffset: 0, duration: 7199 })).toBe(7199);
  });
});
