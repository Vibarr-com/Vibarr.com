import { describe, it, expect } from 'vitest';
import { deleteClickStep, DELETE_CONFIRM_DELAY_MS, cleanupInChunks, CLEANUP_CHUNK } from './StagingHealthPanel.svelte';

describe('permanent delete in archive health', () => {
  it('arms on the first click', () => {
    expect(deleteClickStep({ armedID: '', armedAt: 0, id: 'a', now: 1000 })).toBe('arm');
    expect(deleteClickStep({ armedID: 'b', armedAt: 900, id: 'a', now: 1000 })).toBe('arm');
  });

  it('ignores the second half of a double-click', () => {
    expect(deleteClickStep({ armedID: 'a', armedAt: 1000, id: 'a', now: 1000 })).toBe('wait');
    expect(deleteClickStep({ armedID: 'a', armedAt: 1000, id: 'a', now: 1000 + DELETE_CONFIRM_DELAY_MS - 1 })).toBe('wait');
    expect(DELETE_CONFIRM_DELAY_MS).toBeGreaterThanOrEqual(500);
  });

  it('deletes on a separate confirming click', () => {
    expect(deleteClickStep({ armedID: 'a', armedAt: 1000, id: 'a', now: 1000 + DELETE_CONFIRM_DELAY_MS })).toBe('delete');
  });
});

describe('bulk staging cleanup', () => {
  it('sends a large selection in requests the server accepts and adds up the results', async () => {
    const ids = Array.from({ length: 120 }, (_, i) => `id-${i}`);
    /** @type {string[][]} */
    const sent = [];
    const post = async (/** @type {string} */ _url, /** @type {any} */ init) => {
      const body = JSON.parse(init.body);
      sent.push(body.ids);
      expect(body.mode).toBe('trash');
      expect(body.dry_run).toBe(false);
      return { ok: true, status: 200, json: async () => ({ acted_count: body.ids.length - 1, freed_bytes: 10, skipped: 1 }) };
    };
    const out = await cleanupInChunks(ids, 'trash', post);
    expect(sent).toHaveLength(3);
    expect(sent.every((batch) => batch.length <= CLEANUP_CHUNK)).toBe(true);
    expect(sent.flat()).toEqual(ids);
    expect(out).toEqual({ acted: 117, freed: 30, skipped: 3, error: '' });
  });

  it('stops at the first refused request and keeps what was already cleaned', async () => {
    const ids = Array.from({ length: 120 }, (_, i) => `id-${i}`);
    let calls = 0;
    const post = async () => {
      calls++;
      if (calls === 2) return { ok: false, status: 409, json: async () => ({ detail: 'cleanup is paused' }) };
      return { ok: true, status: 200, json: async () => ({ acted_count: 50, freed_bytes: 5, skipped: 0 }) };
    };
    const out = await cleanupInChunks(ids, 'trash', post);
    expect(calls).toBe(2);
    expect(out).toEqual({ acted: 50, freed: 5, skipped: 0, error: 'cleanup is paused' });
  });
});
