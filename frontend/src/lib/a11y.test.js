import { describe, it, expect, afterEach, vi } from 'vitest';
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { stepIndex, handleCompositeKey, scrollMotion, wrapTarget } from './a11y.js';

function fakeGroup(role, count) {
  const groupRole = role === 'tab' ? 'tablist' : 'radiogroup';
  const group = { role: groupRole, items: [] };
  let focused = null;
  for (let i = 0; i < count; i++) {
    const item = {
      i,
      clicks: 0,
      disabled: false,
      getAttribute: (a) => (a === 'role' ? role : null),
      getClientRects: () => [1],
      closest: (sel) => (sel.includes('"tab"') || sel.includes('"radio"') ? item : sel.includes(groupRole) ? group : null),
      focus: () => { focused = item; },
      click: () => { item.clicks += 1; },
    };
    group.items.push(item);
  }
  group.querySelectorAll = () => group.items;
  return { group, focused: () => focused };
}

function key(target, k) {
  const e = { key: k, target, defaultPrevented: false, preventDefault() { this.defaultPrevented = true; } };
  return { e, moved: handleCompositeKey(e) };
}

describe('tab strip and radio group keys', () => {
  it('steps and wraps with arrows, jumps with Home and End, ignores other keys', () => {
    expect(stepIndex(0, 3, 'ArrowRight')).toBe(1);
    expect(stepIndex(2, 3, 'ArrowDown')).toBe(0);
    expect(stepIndex(0, 3, 'ArrowLeft')).toBe(2);
    expect(stepIndex(1, 3, 'ArrowUp')).toBe(0);
    expect(stepIndex(1, 3, 'Home')).toBe(0);
    expect(stepIndex(0, 3, 'End')).toBe(2);
    expect(stepIndex(0, 3, 'Enter')).toBe(-1);
    expect(stepIndex(0, 0, 'ArrowRight')).toBe(-1);
  });

  it('moves focus between tabs without opening them', () => {
    const { group, focused } = fakeGroup('tab', 3);
    const { e, moved } = key(group.items[0], 'ArrowRight');
    expect(moved).toBe(true);
    expect(e.defaultPrevented).toBe(true);
    expect(focused()).toBe(group.items[1]);
    expect(group.items[1].clicks).toBe(0);
  });

  it('selects the radio it moves to and skips disabled ones', () => {
    const { group, focused } = fakeGroup('radio', 3);
    group.items[1].disabled = true;
    key(group.items[0], 'ArrowRight');
    expect(focused()).toBe(group.items[2]);
    expect(group.items[2].clicks).toBe(1);
  });

  it('leaves keys alone outside tab strips and radio groups', () => {
    const plain = { closest: () => null };
    expect(key(plain, 'ArrowRight').moved).toBe(false);
  });
});

describe('focus trap for overlays', () => {
  const [a, b, c] = ['close', 'mute', 'fullscreen'];

  it('wraps Tab from the last control to the first and Shift+Tab from the first to the last', () => {
    expect(wrapTarget([a, b, c], c, false, true)).toBe(a);
    expect(wrapTarget([a, b, c], a, true, true)).toBe(c);
  });

  it('lets Tab move normally in the middle and pulls stray focus back inside', () => {
    expect(wrapTarget([a, b, c], b, false, true)).toBeNull();
    expect(wrapTarget([a, b, c], 'page-link', false, false)).toBe(a);
    expect(wrapTarget([a, b, c], 'page-link', true, false)).toBe(c);
    expect(wrapTarget([], 'page-link', false, false)).toBeNull();
  });
});

describe('scroll motion', () => {
  afterEach(() => vi.unstubAllGlobals());

  it('scrolls instantly when the system asks for reduced motion', () => {
    vi.stubGlobal('window', { matchMedia: (q) => ({ matches: q.includes('reduce') }) });
    expect(scrollMotion()).toBe('auto');
    vi.stubGlobal('window', { matchMedia: () => ({ matches: false }) });
    expect(scrollMotion()).toBe('smooth');
  });
});

describe('selected state is not shown by colour alone', () => {
  const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '../components');
  const files = [];
  (function walk(dir) {
    for (const ent of fs.readdirSync(dir, { withFileTypes: true })) {
      const p = path.join(dir, ent.name);
      if (ent.isDirectory()) walk(p);
      else if (ent.name.endsWith('.svelte')) files.push(p);
    }
  })(root);

  function* buttonTags(src) {
    let at = src.indexOf('<button');
    while (at !== -1) {
      let depth = 0;
      let end = at;
      for (; end < src.length; end++) {
        const c = src[end];
        if (c === '{') depth++;
        else if (c === '}') depth--;
        else if (c === '>' && depth === 0) break;
      }
      yield { at, tag: src.slice(at, end) };
      at = src.indexOf('<button', end);
    }
  }
  const lineOf = (src, at) => src.slice(0, at).split('\n').length;

  it('every highlighted button also states it with aria-pressed, aria-selected, aria-current, aria-checked or aria-expanded', () => {
    const missing = [];
    for (const file of files) {
      const rel = path.relative(root, file);
      if (rel.startsWith('desktop') || rel.endsWith('AppHeader.svelte')) continue;
      const src = fs.readFileSync(file, 'utf8');
      for (const { at, tag } of buttonTags(src)) {
        if (tag.includes('class:active=') && !/aria-(pressed|selected|current|checked|expanded)/.test(tag)) {
          missing.push(`${rel}:${lineOf(src, at)}`);
        }
      }
    }
    expect(missing).toEqual([]);
  });

  it('buttons directly inside a tab strip are tabs', () => {
    const bad = [];
    for (const file of files) {
      const rel = path.relative(root, file);
      const src = fs.readFileSync(file, 'utf8');
      let at = src.indexOf('role="tablist"');
      while (at !== -1) {
        const first = buttonTags(src.slice(at)).next().value;
        if (first && !first.tag.includes('role="tab"')) bad.push(`${rel}:${lineOf(src, at)}`);
        at = src.indexOf('role="tablist"', at + 1);
      }
    }
    expect(bad).toEqual([]);
  });
});
