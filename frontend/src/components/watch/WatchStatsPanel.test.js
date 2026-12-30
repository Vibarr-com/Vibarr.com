import { describe, it, expect } from 'vitest';
import de from '../../lib/locales/de.js';
import { localHourFromUtc, mergeHistory, overviewParams, STOP_MESSAGE_CHIPS, hourLabel, weekdayLabel } from './WatchStatsPanel.svelte';

describe('activity hours follow the viewer clock', () => {
  it('moves a 02:00 UTC play to 21:00 five hours west', () => {
    expect(localHourFromUtc(2, -300)).toBe(21);
  });

  it('moves a 22:00 UTC play to 07:00 nine hours east', () => {
    expect(localHourFromUtc(22, 540)).toBe(7);
  });

  it('leaves the hour alone at UTC', () => {
    expect(localHourFromUtc(13, 0)).toBe(13);
  });
});

describe('watch history search', () => {
  const rows = Array.from({ length: 60 }, (_, i) => ({
    id: 60 - i,
    title: `Film ${i + 1}`,
    updated_at: new Date(Date.UTC(2026, 0, 31) - i * 3600000).toISOString(),
  }));

  it('asks the server for the searched title and its longest list', () => {
    const p = overviewParams({ days: 30, userId: '4', mediaType: 'movie', q: 'Film 55' });
    expect(p.get('q')).toBe('Film 55');
    expect(p.get('limit')).toBe('200');
    expect(p.get('user_id')).toBe('4');
    expect(overviewParams({ days: 30 }).has('q')).toBe(false);
  });

  it('shows a play that is older than the loaded rows', () => {
    expect(mergeHistory([], [rows[54]]).map((r) => r.title)).toEqual(['Film 55']);
  });

  it('lists each play once, newest first', () => {
    const merged = mergeHistory([rows[1], rows[9]], [rows[1], rows[5], rows[54]]);
    expect(merged.map((r) => r.title)).toEqual(['Film 2', 'Film 6', 'Film 10', 'Film 55']);
  });
});

describe('activity labels in the chosen language', () => {
  it('has a translation for every quick message', () => {
    expect(STOP_MESSAGE_CHIPS).toHaveLength(3);
    for (const chip of STOP_MESSAGE_CHIPS) expect(de[chip], chip).toBeTruthy();
  });

  it('names weekdays from Sunday on', () => {
    expect([0, 1, 6].map((d) => weekdayLabel(d, 'en-US'))).toEqual(['Sun', 'Mon', 'Sat']);
    expect([0, 1, 6].map((d) => weekdayLabel(d, 'de'))).toEqual(['So', 'Mo', 'Sa']);
  });

  it('writes hours the way the language does', () => {
    expect(hourLabel(15, 'en-US')).toMatch(/^3\sPM$/);
    expect(hourLabel(15, 'de')).toBe('15 Uhr');
  });
});
