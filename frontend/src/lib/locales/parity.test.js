import fs from 'fs';
import path from 'path';
import { describe, it, expect } from 'vitest';
import cs from './cs.js';
import de from './de.js';
import es from './es.js';
import fr from './fr.js';
import hu from './hu.js';
import itLoc from './it.js';
import ja from './ja.js';
import ko from './ko.js';
import nl from './nl.js';
import pl from './pl.js';
import pt from './pt.js';
import ru from './ru.js';
import sv from './sv.js';
import tr from './tr.js';
import uk from './uk.js';
import zhCN from './zh-CN.js';
import zhTW from './zh-TW.js';

describe('i18n locale parity', () => {
  const locales = {
    cs,
    de,
    es,
    fr,
    hu,
    it: itLoc,
    ja,
    ko,
    nl,
    pl,
    pt,
    ru,
    sv,
    tr,
    uk,
    'zh-CN': zhCN,
    'zh-TW': zhTW,
  };
  const baseline = Object.keys(es).sort();

  it('keeps 100% key parity across all 17 non-English bundled locales', () => {
    expect(baseline.length).toBeGreaterThan(5000);
    for (const [code, map] of Object.entries(locales)) {
      const keys = Object.keys(map).sort();
      expect(keys, `locale ${code} key mismatch`).toEqual(baseline);
      for (const k of keys) {
        expect(typeof map[k], `${code}[${k}] must be a string`).toBe('string');
      }
    }
  });

  it('covers SetupWizard founder Welcome paragraphs so language switch updates Setup immediately', () => {
    const setupPath = path.resolve(import.meta.dirname, '../../components/SetupWizard.svelte');
    const src = fs.readFileSync(setupPath, 'utf8');
    const keyMatches = [...src.matchAll(/\{t\(\s*'([^']{40,})'\s*\)\}/g)].map((m) => m[1]);
    expect(keyMatches.length).toBeGreaterThan(0);
    const lowerSet = new Set(baseline.map((k) => k.toLowerCase()));
    const missing = keyMatches.filter((k) => !(k in es) && !lowerSet.has(k.toLowerCase()));
    expect(missing).toEqual([]);
  });
});
