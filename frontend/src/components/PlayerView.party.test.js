import { describe, it, expect, vi } from 'vitest';
import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import vm from 'node:vm';
import { parse } from 'svelte/compiler';

const read = (name) => readFileSync(fileURLToPath(new URL(name, import.meta.url)), 'utf8');
const source = read('./PlayerView.svelte');
const ast = parse(source, { modern: true });
const cut = (node) => source.slice(node.start, node.end);

function parentOf(name) {
  let found = null;
  const walk = (n, element) => {
    if (!n || typeof n !== 'object') return;
    if (Array.isArray(n)) return n.forEach((c) => walk(c, element));
    if (n.type === 'Component' && n.name === name) found = element;
    const next = n.type === 'RegularElement' ? n : element;
    for (const [k, v] of Object.entries(n)) if (k !== 'metadata') walk(v, next);
  };
  walk(ast.fragment, null);
  return found;
}

function rule(text, selector) {
  const at = text.indexOf(`${selector} {`);
  return at < 0 ? '' : text.slice(at, text.indexOf('}', at));
}
const zIndex = (css) => Number(/z-index: (\d+)/.exec(css)?.[1] || 0);

describe('watch party controls on a phone', () => {
  const overPlayer = (state) => {
    const directive = parentOf('WatchPartyBar').attributes.find((a) => a.type === 'ClassDirective' && a.name === 'over-player');
    if (!directive) return false;
    return vm.runInContext(cut(directive.expression), vm.createContext({
      Boolean, tab: 'library', selected: null, miniDocked: false, onDemandTarget: null, ...state,
    }));
  };

  it('sit above the full-screen player', () => {
    const phone = source.slice(source.lastIndexOf('@media (max-width: 820px)'));
    const css = rule(phone, '.pl-party.over-player');
    expect(css).toContain('position: fixed');
    expect(zIndex(css)).toBeGreaterThan(zIndex(rule(read('./CinemaPlayer.svelte'), '.cp-shell.cp-mobile-theater')));
  });

  it('move over the video only while one is open', () => {
    expect(overPlayer({ selected: { rel_path: 'film.mkv' } })).toBe(true);
    expect(overPlayer({ onDemandTarget: { titleId: 1 } })).toBe(true);
    expect(overPlayer({})).toBe(false);
    expect(overPlayer({ selected: { rel_path: 'film.mkv' }, miniDocked: true })).toBe(false);
  });

  it.each([
    ['a phone in a party', { partyRoom: { code: 'ABC123' } }, true, 0],
    ['a phone without a party', {}, true, 1],
    ['a computer in a party', { partyRoom: { code: 'ABC123' } }, false, 1],
  ])('native full screen on its own: %s', (_, state, matches, calls) => {
    const enterFullscreen = vi.fn();
    const ctx = vm.createContext({
      Boolean, window: { matchMedia: () => ({ matches }) }, autoFullscreen: true, castSession: null,
      showWatchPartyBar: false, partyRoom: null, cinemaRef: { enterFullscreen }, ...state,
    });
    const names = ['partyNeedsPage', 'requestAutoFullscreen'];
    const nodes = ast.instance.content.body.filter((n) => n.type === 'FunctionDeclaration' && names.includes(n.id.name));
    vm.runInContext(nodes.map(cut).join('\n'), ctx);
    ctx.requestAutoFullscreen();
    expect(enterFullscreen).toHaveBeenCalledTimes(calls);
  });
});
