import { describe, it, expect, vi } from 'vitest';
import fs from 'node:fs';
import { fileURLToPath } from 'node:url';

const source = fs.readFileSync(fileURLToPath(new URL('./CloudflareGuide.svelte', import.meta.url)), 'utf8');

function between(from, to) {
  const start = source.indexOf(from);
  return source.slice(start, source.indexOf(to, start));
}

function guide(saved) {
  const server = { config: { identity_map: saved }, fail: false };
  const state = {
    status: null, setup: '', hostInput: '', team: '', audience: '', mapRows: [], savedRows: '[]', busy: '',
    onNotice: vi.fn(), t: (s) => s, cfg: {}, step: 0, runCheckInner: async () => {},
    api: async (method, path, body) => {
      if (server.fail) throw new Error('Request failed.');
      if (body?.identity_map) server.config.identity_map = body.identity_map;
      return { config: structuredClone(server.config) };
    },
  };
  const code = between('  function rowsKey(', '  async function api(')
    + between('  function adopt(', '  async function runCheckInner(')
    + between('  const patch = ', '  function useDetected(')
    + between('  const saveMap = ', '  async function copy(');
  const actions = new Function('state', `with (state) { ${code} return { load, patch, refreshRanges, saveMap }; }`)(state);
  return { state, server, ...actions };
}

const parent = { email: 'parent@example.com', user_id: 2 };

describe('e-mail address rows that are not saved yet', () => {
  it('stay when another control on the page is used', async () => {
    const g = guide([]);
    await g.load();
    g.state.mapRows = [{ ...parent }];
    await g.patch({ identity_login: true });
    expect(g.state.mapRows).toEqual([parent]);
    await g.refreshRanges();
    expect(g.state.mapRows).toEqual([parent]);
  });

  it('stay removed when another control on the page is used', async () => {
    const g = guide([parent]);
    await g.load();
    expect(g.state.mapRows).toEqual([parent]);
    g.state.mapRows = [];
    await g.patch({ identity_login: true });
    expect(g.state.mapRows).toEqual([]);
  });

  it('show the stored list after saving', async () => {
    const g = guide([]);
    await g.load();
    g.state.mapRows = [{ email: ' parent@example.com ', user_id: 2 }, { email: '', user_id: 2 }];
    await g.saveMap();
    expect(g.state.mapRows).toEqual([parent]);
  });

  it('stay when saving fails', async () => {
    const g = guide([]);
    await g.load();
    g.state.mapRows = [{ ...parent }];
    g.server.fail = true;
    await g.saveMap();
    g.server.fail = false;
    await g.patch({ identity_login: true });
    expect(g.state.mapRows).toEqual([parent]);
  });
});
