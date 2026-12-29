import { describe, it, expect } from 'vitest';
import fs from 'node:fs';
import { fileURLToPath } from 'node:url';
import { LANGUAGES } from '../lib/i18n.svelte.js';

const tables = import.meta.glob(['../lib/locales/*.js', '!../lib/locales/*.test.js'], { eager: true, import: 'default' });

const read = (name) => fs.readFileSync(fileURLToPath(new URL(`./${name}.svelte`, import.meta.url)), 'utf8');
const SCREENS = ['QueueGuardView', 'RootFoldersView', 'SchedulingView'];
// Sizes and rates that read the same in every language.
const UNITS_ONLY = /^\d+ (GB|MB\/s \(1024 KB\/s\))$/;

function shownStrings(src) {
  const found = new Set();
  for (const m of src.matchAll(/\bt[f]?\(\s*'([^'\n]+)'/g)) found.add(m[1]);
  for (const m of src.matchAll(/\b(?:label|desc): '([^'\n]+)'/g)) found.add(m[1]);
  const status = src.match(/function diagStatusLabel[\s\S]*?\};/)?.[0] || '';
  for (const m of status.matchAll(/: '([^'\n]+)'/g)) found.add(m[1]);
  return [...found].filter((s) => !UNITS_ONLY.test(s));
}

describe('Queue Guard, Root Folders and Scheduling in every language', () => {
  it.each(SCREENS)('%s sends every message through the translator', (name) => {
    const src = read(name);
    expect(src.match(/onNotice\?\.\(\s*['`][^\n]*/g) || []).toEqual([]);
    expect(src.match(/\b(?:mapError|loadError|testError) = ['`][^'`\n]+['`]/g) || []).toEqual([]);
    expect(src.match(/\|\| ['`][A-Z][a-z]+ [^\n]*['`]\)?;/g) || []).toEqual([]);
    expect(src.match(/\bdetail: [^\n]*(?<!t\()'[A-Z][a-z]+ [^\n]*/g) || []).toEqual([]);
  });

  it.each(LANGUAGES.filter((l) => l.code !== 'en').map((l) => l.code))('%s has every string of the three screens', (code) => {
    const table = tables[`../lib/locales/${code}.js`];
    const known = new Set(Object.keys(table).map((k) => k.toLowerCase()));
    const missing = SCREENS.flatMap((name) => shownStrings(read(name))).filter((s) => !known.has(s.toLowerCase()));
    expect(missing).toEqual([]);
  });
});
