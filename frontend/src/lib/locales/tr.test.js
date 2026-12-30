import { describe, it, expect } from 'vitest';
import tr from './tr.js';

const letters = (s) => s.replace(/\{[a-zA-Z0-9_]+\}/g, '').replace(/[^\p{L}]/gu, '');
const lowerCount = (s) => [...letters(s)].filter((c) => c !== c.toLocaleUpperCase('tr')).length;
const shouts = (s) => letters(s).length >= 5 && lowerCount(s) === 0;
const endsWithEllipsis = (s) => /(…|\.\.\.)$/.test(s.trim());

describe('Turkish locale', () => {
  it('keeps every text beside its own English key', () => {
    const wrong = [];
    for (const [k, v] of Object.entries(tr)) {
      if ((shouts(k) && lowerCount(v) > 3) || (shouts(v) && lowerCount(k) > 3)) wrong.push(k);
      else if (endsWithEllipsis(k) !== endsWithEllipsis(v)) wrong.push(k);
    }
    expect(wrong).toEqual([]);
  });

  it('translates the Smart Hunt and cleanup labels that sit next to each other', () => {
    expect(tr['Any']).toBe('Herhangi');
    expect(tr['Any Language']).toBe('Herhangi Bir Dil');
    expect(tr['Any profile']).toBe('Herhangi bir profil');
    expect(tr['DRY RUN']).toBe('DENEME MODU');
    expect(tr['Running…']).toBe('Çalışıyor…');
    expect(tr['Europe']).toBe('Avrupa');
    expect(tr['Focus Genres']).toBe('Odak Türleri');
    expect(tr['All Included']).toBe('Tümü Dahil');
    expect(tr['is blocked for safety']).toBe('güvenlik nedeniyle engellendi');
  });
});
