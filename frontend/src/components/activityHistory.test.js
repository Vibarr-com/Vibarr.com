import { describe, it, expect } from 'vitest';
import fs from 'node:fs';
import { fileURLToPath } from 'node:url';
import { coalescedLoader, refreshWithHistory } from './activityHistory.js';

const view = fs.readFileSync(fileURLToPath(new URL('./ActivityView.svelte', import.meta.url)), 'utf8');

function gate() {
  let open;
  const wait = new Promise((r) => { open = r; });
  return { wait, open };
}

describe('history list reloads', () => {
  it('reloads History after the shared refresh', async () => {
    const calls = [];
    const run = refreshWithHistory(async () => { calls.push('refresh'); }, async () => { calls.push('history'); });
    await run();
    expect(calls).toEqual(['refresh', 'history']);
  });

  it('reloads History with no shared refresh, and when that refresh fails', async () => {
    let loads = 0;
    await refreshWithHistory(undefined, async () => { loads++; })();
    expect(loads).toBe(1);
    const failing = refreshWithHistory(async () => { throw new Error('offline'); }, async () => { loads++; });
    await expect(failing()).rejects.toThrow('offline');
    expect(loads).toBe(2);
  });

  it('loads again when a change lands while a load is running', async () => {
    const first = gate();
    let loads = 0;
    const load = coalescedLoader(async () => {
      loads++;
      if (loads === 1) await first.wait;
    });
    const a = load();
    const b = load();
    const c = load();
    expect(loads).toBe(1);
    first.open();
    await Promise.all([a, b, c]);
    expect(loads).toBe(2);
    await load();
    expect(loads).toBe(3);
  });

  it('can load again after a load fails', async () => {
    let loads = 0;
    const load = coalescedLoader(async () => {
      loads++;
      if (loads === 1) throw new Error('offline');
    });
    await expect(load()).rejects.toThrow('offline');
    await load();
    expect(loads).toBe(2);
  });

  it('is used by the rows and dialog that change a History entry', () => {
    const uses = view.match(/onRefresh=\{refreshHistoryToo\}/g) || [];
    expect(uses.length).toBe(2);
    expect(view).toMatch(/<ImportModal .*onRefresh=\{refreshHistoryToo\}/);
  });
});
