import { describe, expect, it, vi } from 'vitest';
import { isDownloadRootUnresolved, progressDeleteURL, selectInitialPlayerFile } from './playerSelection.js';
import { mintCastSession } from './casting.js';

describe('selectInitialPlayerFile', () => {
  const mainID = '11111111111111111111111111111111';
  const nasID = '22222222222222222222222222222222';
  const rel = 'Movies/Echo (2021)/Echo (2021).mkv';
  const mainFile = { name: 'Echo (2021).mkv', rel_path: rel, root_id: mainID, title: 'Echo Main' };
  const nasFile = { name: 'Echo (2021).mkv', rel_path: rel, root_id: nasID, title: 'Echo NAS' };

  it('picks the exact matching root when both main and NAS copies are listed', () => {
    expect(selectInitialPlayerFile([mainFile, nasFile], rel, nasID)).toBe(nasFile);
    expect(selectInitialPlayerFile([mainFile, nasFile], rel, mainID)).toBe(mainFile);
  });

  it('refuses ambiguous automatic selection when initialRootId is empty across multiple roots in any order', () => {
    expect(selectInitialPlayerFile([mainFile, nasFile], rel, '')).toBeNull();
    expect(selectInitialPlayerFile([nasFile, mainFile], rel, '')).toBeNull();
    expect(selectInitialPlayerFile([mainFile], rel, '')).toBe(mainFile);
  });

  it('identifies unresolved imported downloads cleanly', () => {
    expect(isDownloadRootUnresolved({ state: 'imported', final_path: rel, root_id: '', root_unresolved: true })).toBe(true);
    expect(isDownloadRootUnresolved({ state: 'imported', final_path: rel, root_id: '' })).toBe(true);
    expect(isDownloadRootUnresolved({ state: 'imported', final_path: rel, root_id: mainID, root_unresolved: false })).toBe(false);
    expect(isDownloadRootUnresolved({ state: 'failed', final_path: '', root_id: '' })).toBe(false);
  });

  it('never falls back to main when an explicit NAS copy is absent from the bounded listing', () => {
    const picked = selectInitialPlayerFile([mainFile], rel, nasID);
    expect(picked).not.toBe(mainFile);
    expect(picked?.root_id).toBe(nasID);
    expect(picked?.rel_path).toBe(rel);
  });

  it('never falls back to NAS when an explicit main copy is absent from the bounded listing', () => {
    const picked = selectInitialPlayerFile([nasFile], rel, mainID);
    expect(picked).not.toBe(nasFile);
    expect(picked?.root_id).toBe(mainID);
    expect(picked?.rel_path).toBe(rel);
  });

  it('builds root-scoped progress deletion URLs for both main and secondary roots', () => {
    expect(progressDeleteURL({ rel_path: rel, root_id: mainID })).toBe(
      `/api/v1/player/progress?path=${encodeURIComponent(rel)}&root_id=${mainID}`,
    );
    expect(progressDeleteURL({ rel_path: rel, root_id: nasID })).toBe(
      `/api/v1/player/progress?path=${encodeURIComponent(rel)}&root_id=${nasID}`,
    );
  });

  it('includes distinct root_id values in cast-token requests for main vs NAS copies', async () => {
    const bodies = [];
    const origFetch = globalThis.fetch;
    globalThis.fetch = vi.fn(async (_url, init) => {
      bodies.push(JSON.parse(String(init?.body || '{}')));
      return new Response(JSON.stringify({ stream_url: '/api/v1/player/cast/stream?ct=ok' }), {
        status: 200,
        headers: { 'Content-Type': 'application/json' },
      });
    });
    try {
      await mintCastSession({ relPath: rel, rootId: mainID });
      await mintCastSession({ relPath: rel, rootId: nasID });
    } finally {
      globalThis.fetch = origFetch;
    }
    expect(bodies).toHaveLength(2);
    expect(bodies[0].root_id).toBe(mainID);
    expect(bodies[1].root_id).toBe(nasID);
  });
});
