import { readFileSync } from 'node:fs';
import { describe, it, expect } from 'vitest';

const source = readFileSync(new URL('./LaunchReadinessCard.svelte', import.meta.url), 'utf8');
const modules = import.meta.glob(['../../lib/locales/*.js', '!../../lib/locales/*.test.js'], { eager: true });
const locales = Object.entries(modules).map(([file, mod]) => ({
  code: file.split('/').pop().replace('.js', ''),
  keys: new Set(Object.keys(/** @type {any} */ (mod).default).map((k) => k.toLowerCase())),
}));

describe('launch readiness card', () => {
  it('shows a failed re-check even when an earlier report is on screen', () => {
    expect(source).not.toMatch(/\{:else if fetchError\}/);
    expect(source).toMatch(/\{#if fetchError\}\s*<p class="lr-err" role="alert">/);
  });

  it('has every visible string in every language', () => {
    const strings = new Set();
    for (const m of source.matchAll(/\bt\(\s*'((?:[^'\\]|\\.)*)'/g)) strings.add(m[1]);
    for (const m of source.matchAll(/\blabel:\s*'((?:[^'\\]|\\.)*)'/g)) strings.add(m[1]);
    expect(strings.size).toBeGreaterThan(10);
    expect(locales.length).toBeGreaterThan(10);
    const missing = [];
    for (const { code, keys } of locales) {
      for (const s of strings) {
        if (!keys.has(s.toLowerCase())) missing.push(`${code}: ${s}`);
      }
    }
    expect(missing).toEqual([]);
  });
});
