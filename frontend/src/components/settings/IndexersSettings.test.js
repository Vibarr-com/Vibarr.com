import { readFileSync } from 'node:fs';
import { describe, it, expect, vi } from 'vitest';
import { render } from 'svelte/server';
import IndexersSettings from './IndexersSettings.svelte';

// The icons play no part here, and the full icon set is slow to load.
vi.mock('@lucide/svelte', () => {
  const icon = () => {};
  return { Search: icon, Plus: icon, Trash2: icon, CheckCircle2: icon, X: icon, AlertTriangle: icon, PlugZap: icon, Download: icon };
});

const source = readFileSync(new URL('./IndexersSettings.svelte', import.meta.url), 'utf8');
const row = (enabled) => render(IndexersSettings, {
  props: { indexers: [{ id: 7, name: 'Own', protocol: 'torznab', base_url: 'http://example.com', enabled, health_status: 'healthy' }] },
}).body;

describe('an indexer that is switched off', () => {
  it('says so and offers to turn it on', () => {
    expect(row(false)).toContain('Switched off');
    expect(row(false)).toMatch(/<button[^>]*aria-label="Turn on: Own"[^>]*>Turn on<\/button>/);
    expect(row(true)).not.toContain('Switched off');
    expect(row(true)).not.toContain('Turn on');
  });

  it('is turned on without changing anything else, and the list is read again', async () => {
    const start = source.indexOf('async function patchIndexer(');
    const body = source.slice(start, source.indexOf('  async function deleteIndexer('));
    const fetch = vi.fn(async () => ({ ok: true, json: async () => ({}) }));
    const onRefresh = vi.fn();
    const turnOn = new Function('fetch', 'onRefresh', 'onNotice', 't', 'tf', `let togglingIdxMap = {}; ${body} return turnOnIndexer;`)(
      fetch, onRefresh, () => {}, (s) => s, (s) => s,
    );
    await turnOn({ id: 7, name: 'Own', enabled: false, auto_hunt: false });
    expect(fetch).toHaveBeenCalledTimes(1);
    expect(fetch.mock.calls[0][0]).toBe('/api/v1/indexers/7');
    expect(fetch.mock.calls[0][1].method).toBe('PATCH');
    expect(JSON.parse(fetch.mock.calls[0][1].body)).toEqual({ enabled: true });
    expect(onRefresh).toHaveBeenCalledTimes(1);
  });
});
