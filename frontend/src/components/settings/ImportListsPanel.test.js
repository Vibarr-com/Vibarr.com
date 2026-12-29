import { readFileSync } from 'node:fs';
import { describe, it, expect } from 'vitest';

const source = readFileSync(new URL('./ImportListsPanel.svelte', import.meta.url), 'utf8');
const modules = import.meta.glob(['../../lib/locales/*.js', '!../../lib/locales/*.test.js'], { eager: true });
const locales = Object.entries(modules).map(([file, mod]) => ({
  code: file.split('/').pop().replace('.js', ''),
  table: /** @type {Record<string, string>} */ (/** @type {any} */ (mod).default),
}));

describe('import lists panel', () => {
  it('gives touch screens preset tabs and icon buttons at least 40px in size', () => {
    const touch = source.match(/@media \(pointer: coarse\) \{([\s\S]*?)\n  \}/)?.[1] || '';
    expect(touch).toMatch(/\.il-tab\s*\{[^}]*min-height: 40px/);
    expect(touch).toMatch(/\.il-act\s*\{[^}]*min-width: 40px;[^}]*min-height: 40px/);
  });

  it('has every visible string in every language with its placeholders', () => {
    const strings = new Set();
    for (const m of source.matchAll(/\b(?:t|tf)\(\s*'((?:[^'\\]|\\.)*)'/g)) strings.add(m[1]);
    for (const m of source.matchAll(/\b(?:label|helpText):\s*'((?:[^'\\]|\\.)*)'/g)) strings.add(m[1]);
    expect(strings.size).toBeGreaterThan(50);
    expect(locales.length).toBeGreaterThan(10);
    const problems = [];
    for (const { code, table } of locales) {
      const lower = new Map(Object.entries(table).map(([k, v]) => [k.toLowerCase(), v]));
      for (const s of strings) {
        const value = lower.get(s.toLowerCase());
        if (!value) problems.push(`${code}: ${s}`);
        else for (const ph of s.match(/\{\w+\}/g) || []) if (!value.includes(ph)) problems.push(`${code}: ${s} lost ${ph}`);
      }
    }
    expect(problems).toEqual([]);
  });
});
