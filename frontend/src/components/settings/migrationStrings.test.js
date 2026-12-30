import { describe, it, expect } from 'vitest';
import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import de from '../../lib/locales/de.js';
import es from '../../lib/locales/es.js';
import fr from '../../lib/locales/fr.js';
import itLoc from '../../lib/locales/it.js';
import ja from '../../lib/locales/ja.js';
import nl from '../../lib/locales/nl.js';
import pt from '../../lib/locales/pt.js';

describe('Migration settings strings', () => {
  it('has every translated string in all 7 languages', () => {
    const source = readFileSync(fileURLToPath(new URL('./MigrationSettings.svelte', import.meta.url)), 'utf8');
    const keys = new Set();
    for (const m of source.matchAll(/\bt[f]?\('((?:[^'\\]|\\.)+)'/g)) keys.add(m[1].replace(/\\'/g, "'"));
    expect(keys.size).toBeGreaterThan(10);
    const locales = { de, es, fr, it: itLoc, ja, nl, pt };
    const missing = [];
    for (const [code, map] of Object.entries(locales)) {
      for (const key of keys) {
        if (typeof map[key] !== 'string' || !map[key]) missing.push(`${code}: ${key}`);
      }
    }
    expect(missing).toEqual([]);
  });
});
