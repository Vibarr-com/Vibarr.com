import { readFileSync } from 'node:fs';
import { describe, it, expect } from 'vitest';

const source = readFileSync(new URL('./DesktopCommandPalette.svelte', import.meta.url), 'utf8');
const modules = import.meta.glob(['../../lib/locales/*.js', '!../../lib/locales/*.test.js'], { eager: true });
const locales = Object.entries(modules).map(([file, mod]) => ({
  code: file.split('/').pop().replace('.js', ''),
  keys: new Set(Object.keys(/** @type {any} */ (mod).default).map((k) => k.toLowerCase())),
}));

function visibleStrings() {
  const found = new Set();
  for (const m of source.matchAll(/\bt\(\s*'((?:[^'\\]|\\.)*)'/g)) found.add(m[1].replace(/\\'/g, "'"));
  for (const m of source.matchAll(/\blabel:\s*'((?:[^'\\]|\\.)*)'/g)) found.add(m[1].replace(/\\'/g, "'"));
  return [...found];
}

describe('quick launcher', () => {
  it('has every visible string in every language', () => {
    const strings = visibleStrings();
    expect(strings.length).toBeGreaterThan(30);
    expect(locales.length).toBeGreaterThan(10);
    const missing = [];
    for (const { code, keys } of locales) {
      for (const s of strings) {
        if (!keys.has(s.toLowerCase())) missing.push(`${code}: ${s}`);
      }
    }
    expect(missing).toEqual([]);
  });

  it('only opens Watch sections that exist', () => {
    const player = readFileSync(new URL('../PlayerView.svelte', import.meta.url), 'utf8');
    const known = [...player.match(/if \(!\[([^\]]*)\]\.includes\(next\)\) return;/)[1].matchAll(/'([^']+)'/g)].map((m) => m[1]);
    const wanted = [...source.matchAll(/route: 'media-player\?tab=([a-z-]+)/g)].map((m) => m[1]);
    expect(wanted.length).toBeGreaterThan(0);
    expect(wanted.filter((tab) => !known.includes(tab))).toEqual([]);
  });

  it('gives touch screens a close button and rows at least 40px tall', () => {
    const touch = source.match(/@media \(pointer: coarse\) \{([\s\S]*?)\n  \}/)?.[1] || '';
    expect(touch).toMatch(/\.dcp-item\s*\{[^}]*min-height: 40px/);
    expect(touch).toMatch(/\.dcp-x\s*\{[^}]*min-width: 40px;[^}]*min-height: 40px/);
  });

  it('keeps the highlighted row in view when moving with the arrow keys', () => {
    const keys = source.match(/function onKey\(e\) \{([\s\S]*?)\n  \}\n/)?.[1] || '';
    const down = keys.match(/e\.key === 'ArrowDown'[^{]*\{([\s\S]*?)\}/)?.[1] || '';
    const up = keys.match(/e\.key === 'ArrowUp'[^{]*\{([\s\S]*?)\}/)?.[1] || '';
    expect(down).toContain('revealActive()');
    expect(up).toContain('revealActive()');
    expect(source).toMatch(/class="dcp-body" bind:this=\{bodyEl\}/);
    expect(source).toMatch(/scrollIntoView\(\{ block: 'nearest' \}\)/);
  });
});
