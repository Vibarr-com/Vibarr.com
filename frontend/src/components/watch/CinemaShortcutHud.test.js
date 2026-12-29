import { describe, it, expect } from 'vitest';
import fs from 'node:fs';
import { fileURLToPath } from 'node:url';

const read = (rel) => fs.readFileSync(fileURLToPath(new URL(rel, import.meta.url)), 'utf8');
const hud = read('./CinemaShortcutHud.svelte');
const player = read('../CinemaPlayer.svelte');

const rows = [...hud.matchAll(/\{ keys: \[([^\]]*)\], label: '([^']*)' \}/g)].map((m) => ({
  keys: [...m[1].matchAll(/'([^']*)'/g)].map((k) => k[1]),
  label: m[2],
}));
const eventKey = { Space: ' ', '←': 'ArrowLeft', '→': 'ArrowRight', '↑': 'ArrowUp', '↓': 'ArrowDown' };
const playerKeys = player.slice(player.indexOf('function onKeyDown(e)'), player.indexOf('function handleVideoMeta'));
const labelFor = (key) => rows.find((r) => r.keys.includes(key))?.label;

describe('player shortcut help', () => {
  it('lists only keys the player answers to', () => {
    expect(rows.length).toBeGreaterThan(5);
    for (const row of rows) {
      for (const key of row.keys) {
        if (key === '?') continue;
        expect(playerKeys.includes(`case '${eventKey[key] ?? key}':`), `${key} (${row.label})`).toBe(true);
      }
    }
  });

  it('describes each seek key by what the player does', () => {
    expect(labelFor('J')).toBe('Back 10s');
    expect(labelFor('←')).toBe('Back 10s');
    expect(labelFor('→')).toBe('Forward 10s');
    expect(labelFor('L')).toBe('Forward 30s');
  });

  it('covers volume and next episode', () => {
    expect(labelFor('↑')).toBe('Volume');
    expect(labelFor('↓')).toBe('Volume');
    expect(labelFor('N')).toBe('Next Episode');
  });
});

const rule = (selector) => {
  const at = hud.indexOf(`\n  ${selector} {`);
  return at < 0 ? '' : hud.slice(at, hud.indexOf('}', at));
};
const px = (block, prop) => Number((block.match(new RegExp(`(?:^|[\\s;{])${prop}: (\\d+)px`)) || [])[1] || 0);

describe('player shortcut help on a phone', () => {
  it('has a close button big enough for a thumb', () => {
    expect(px(rule('.csh-close'), 'width')).toBeGreaterThanOrEqual(40);
    expect(px(rule('.csh-close'), 'height')).toBeGreaterThanOrEqual(40);
  });

  it('scrolls inside a player that is shorter than the list', () => {
    expect(rule('.csh-card')).toMatch(/max-height: 100%/);
    expect(rule('.csh-card')).toMatch(/overflow-y: auto/);
  });
});
