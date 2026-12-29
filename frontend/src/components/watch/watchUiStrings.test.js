import { describe, it, expect } from 'vitest';
import fs from 'node:fs';
import { fileURLToPath } from 'node:url';

const localeDir = fileURLToPath(new URL('../../lib/locales/', import.meta.url));
const codes = fs
  .readdirSync(localeDir)
  .filter((f) => f.endsWith('.js') && !f.endsWith('.test.js'))
  .map((f) => f.replace(/\.js$/, ''));
const locales = {};
for (const code of codes) {
  locales[code] = (await import(`../../lib/locales/${code}.js`)).default;
}

// Product and platform names read the same in every language.
const sameEverywhere = new Set(['iOS, Android, macOS, Windows, Linux', 'iPhone, iPad, Mac, Apple TV']);

function visibleStrings(name) {
  const src = fs.readFileSync(fileURLToPath(new URL(`./${name}.svelte`, import.meta.url)), 'utf8');
  const found = new Set();
  for (const m of src.matchAll(/\bt\(\s*'((?:[^'\\]|\\.)*)'\s*\)/g)) found.add(m[1]);
  for (const m of src.matchAll(/\b(?:heading|label): '([^']*)'/g)) found.add(m[1]);
  return [...found].filter((k) => !sameEverywhere.has(k));
}

describe('watch components are translated', () => {
  for (const name of ['ExternalPlayerModal', 'EditionPickerPill', 'CinemaShortcutHud']) {
    it(`${name} has every visible string in every language`, () => {
      const strings = visibleStrings(name);
      expect(strings.length).toBeGreaterThan(2);
      expect(Object.keys(locales).length).toBe(17);
      for (const [code, table] of Object.entries(locales)) {
        const lower = new Set(Object.keys(table).map((k) => k.toLowerCase()));
        const missing = strings.filter((k) => !lower.has(k.toLowerCase()));
        expect(missing, `locale ${code}`).toEqual([]);
      }
    });
  }

  it('the quick problem reports of both players have every label in every language', () => {
    for (const name of ['../PlayerView', 'OnDemandStreamModal']) {
      const src = fs.readFileSync(fileURLToPath(new URL(`./${name}.svelte`, import.meta.url)), 'utf8');
      const labels = [...src.matchAll(/\{ cat: '[^']+', label: '([^']+)' \}/g)].map((m) => m[1]);
      expect(labels).toHaveLength(4);
      for (const [code, table] of Object.entries(locales)) {
        expect(labels.filter((k) => !table[k]), `locale ${code}`).toEqual([]);
      }
    }
  });

  it('puts the expiry time where each language wants it', () => {
    const src = fs.readFileSync(fileURLToPath(new URL('./ExternalPlayerModal.svelte', import.meta.url)), 'utf8');
    expect(src).toContain("t('Valid until {time}').replace('{time}', timeText)");
    for (const [code, table] of Object.entries(locales)) {
      expect(table['Valid until {time}'], `locale ${code}`).toContain('{time}');
    }
  });
});
