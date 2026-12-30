import { describe, it, expect, vi } from 'vitest';
import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import vm from 'node:vm';
import { parse } from 'svelte/compiler';

// There is no DOM here, so each test runs the component's own functions against plain values.
const source = readFileSync(fileURLToPath(new URL('./IptvPlayerOverlay.svelte', import.meta.url)), 'utf8');
const ast = parse(source, { modern: true });

function functionSource(name) {
  const node = ast.instance.content.body.find((n) => n.type === 'FunctionDeclaration' && n.id.name === name);
  return source.slice(node.start, node.end);
}

// Every bind:this element, and whether a new stream address replaces it.
function boundElements(node, replaced = false, out = {}) {
  if (!node || typeof node !== 'object') return out;
  if (Array.isArray(node)) {
    for (const n of node) boundElements(n, replaced, out);
    return out;
  }
  const inside = replaced || node.type === 'KeyBlock';
  if (node.type === 'BindDirective' && node.name === 'this') out[node.expression.name] = { replaced };
  for (const [key, value] of Object.entries(node)) {
    if (key !== 'parent') boundElements(value, inside, out);
  }
  return out;
}

describe('Live TV full screen', () => {
  function press(extra) {
    const els = boundElements(ast.fragment);
    const asked = [];
    for (const [name, el] of Object.entries(els)) Object.assign(el, extra(name, asked));
    const ctx = vm.createContext({ document: { fullscreenElement: null }, ...els });
    vm.runInContext(`${functionSource('fullscreen')}\nfullscreen();`, ctx);
    return { els, asked };
  }

  it('stays on when the channel changes or the stream reconnects', () => {
    const { els, asked } = press((name, list) => ({ requestFullscreen: async () => { list.push(name); } }));
    expect(els.videoEl.replaced).toBe(true);
    expect(asked).toHaveLength(1);
    expect(els[asked[0]].replaced).toBe(false);
  });

  it('uses the video itself on phones that only allow that', () => {
    const { asked } = press((name, list) => (name === 'videoEl' ? { webkitEnterFullscreen: () => list.push(name) } : {}));
    expect(asked).toEqual(['videoEl']);
  });
});

describe('Live TV player keys', () => {
  function player() {
    const calls = { onPrev: vi.fn(), onNext: vi.fn(), onClose: vi.fn(), toggleMute: vi.fn(), fullscreen: vi.fn() };
    const ctx = vm.createContext({ document: { fullscreenElement: null }, typingIn: () => false, ...calls });
    vm.runInContext(functionSource('onKey'), ctx);
    const press = (key, repeat) => {
      const e = { key, repeat, defaultPrevented: false, preventDefault: vi.fn() };
      ctx.onKey(e);
      return e.preventDefault.mock.calls.length > 0;
    };
    return { calls, press };
  }

  it.each([
    ['ArrowDown', 'onNext'], ['PageDown', 'onNext'], ['ArrowUp', 'onPrev'], ['PageUp', 'onPrev'],
    ['m', 'toggleMute'], ['f', 'fullscreen'], ['Escape', 'onClose'],
  ])('acts once while %s is held down', (key, action) => {
    const { calls, press } = player();
    press(key, false);
    for (let i = 0; i < 10; i += 1) expect(press(key, true)).toBe(true);
    expect(calls[action]).toHaveBeenCalledTimes(1);
    press(key, false);
    expect(calls[action]).toHaveBeenCalledTimes(2);
  });

  it('does not press a focused button over and over while Enter is held', () => {
    const { press } = player();
    expect(press('Enter', false)).toBe(false);
    expect(press('Enter', true)).toBe(true);
  });
});

describe('Live TV internet playlists', () => {
  it('are played with the shared stream player, here and in the multiview grid', () => {
    const grid = readFileSync(fileURLToPath(new URL('../watch/IptvMultiviewModal.svelte', import.meta.url)), 'utf8');
    for (const text of [source, grid]) {
      const video = text.slice(text.lastIndexOf('<video'), text.lastIndexOf('</video>'));
      expect(video).toContain('use:playLiveStream={{ url:');
      expect(video).not.toContain('onerror');
    }
  });
});
