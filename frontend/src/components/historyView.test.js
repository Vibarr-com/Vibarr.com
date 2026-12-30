import { afterAll, beforeAll, describe, it, expect } from 'vitest';
import fs from 'node:fs';
import { fileURLToPath } from 'node:url';
import de from '../lib/locales/de.js';

const source = fs.readFileSync(fileURLToPath(new URL('./HistoryView.svelte', import.meta.url)), 'utf8');

function between(from, to) {
  const start = source.indexOf(from);
  return source.slice(start, source.indexOf(to, start));
}

function filters(fromDate, toDate) {
  const state = { level: '', selectedType: '', entityKind: '', entityId: '', searchQ: '', fromDate, toDate };
  const code = (source.includes('  function dayBound(') ? between('  function dayBound(', '  function buildParams(') : '')
    + between('  function buildParams(', '  async function exportHistory(')
    + between('  function matchesActiveFilters(', '  async function loadTypes(');
  return new Function('state', `with (state) { ${code} return { buildParams, matchesActiveFilters }; }`)(state);
}

describe('activity date filters', () => {
  const zone = process.env.TZ;
  beforeAll(() => { process.env.TZ = 'America/New_York'; });
  afterAll(() => {
    if (zone === undefined) delete process.env.TZ;
    else process.env.TZ = zone;
  });

  it("ask the server for the viewer's own day", () => {
    const p = new URLSearchParams(filters('2026-01-15', '2026-01-15').buildParams());
    expect(p.get('from')).toBe('2026-01-15T05:00:00.000Z');
    expect(p.get('to')).toBe('2026-01-16T04:59:59.999Z');
  });

  it("match live events by the viewer's own day", () => {
    const { matchesActiveFilters } = filters('2026-01-15', '2026-01-15');
    expect(matchesActiveFilters({ type: 'x', ts: '2026-01-16T01:00:00.000Z' })).toBe(true);
    expect(matchesActiveFilters({ type: 'x', ts: '2026-01-15T01:00:00.000Z' })).toBe(false);
    expect(matchesActiveFilters({ type: 'x', ts: '2026-01-16T05:00:00.000Z' })).toBe(false);
    expect(matchesActiveFilters({ type: 'x', ts: '' })).toBe(false);
  });

  it('pass an impossible date on for the server to refuse', () => {
    expect(new URLSearchParams(filters('12026-01-15', '').buildParams()).get('from')).toBe('12026-01-15');
  });
});

it('the message after deleting old events is translated', () => {
  const key = between('  async function executePrune(', '  function connectSSE(').match(/onNotice\?\.\(tf\('([^']+)'/)?.[1];
  expect(de[key]).toContain('{days}');
});
