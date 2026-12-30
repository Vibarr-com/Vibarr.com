import { describe, it, expect, vi } from 'vitest';
import { existsSync, readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';

const read = (name) => {
  const file = fileURLToPath(new URL(name, import.meta.url));
  return existsSync(file) ? readFileSync(file, 'utf8') : '';
};

const reply = (status, body) => ({ ok: status < 300, status, json: async () => body });

// Runs the card's own script against a stand-in for the server's app list.
async function openCard({ apps = [], reachable = true, confirmed = true, failDelete = false } = {}) {
  const server = { apps: structuredClone(apps) };
  const calls = [];
  const mounted = [];
  const notices = [];
  const refresh = vi.fn();
  const fetch = vi.fn(async (url, opts = {}) => {
    const method = opts.method || 'GET';
    const body = opts.body ? JSON.parse(opts.body) : undefined;
    calls.push(`${method} ${url}`);
    if (url === '/api/v1/bridge/test') return reply(200, reachable ? { ok: true } : { ok: false, detail: 'API key rejected' });
    if (url === '/api/v1/apps' && method === 'GET') return reply(200, structuredClone(server.apps));
    if (url === '/api/v1/apps' && method === 'POST') {
      const app = { id: server.apps.length + 1, app_type: body.app_type, name: body.name, base_url: body.base_url, status: 'untested', key: body.api_key };
      server.apps.push(app);
      return reply(201, app);
    }
    const id = Number(url.split('/')[4]);
    if (method === 'DELETE') {
      if (failDelete) return reply(500, { detail: 'busy' });
      server.apps = server.apps.filter((a) => a.id !== id);
      return reply(200, { deleted: true });
    }
    const app = server.apps.find((a) => a.id === id);
    app.status = reachable ? 'connected' : 'error';
    return reply(200, app);
  });
  const deps = {
    $state: (v) => v,
    $derived: (v) => v,
    $props: () => ({ companion: true, onRefresh: refresh, onNotice: (m) => notices.push(m) }),
    onMount: (fn) => mounted.push(fn),
    t: (s) => s,
    tf: (s, v = {}) => s.replace(/\{(\w+)\}/g, (all, k) => v[k] ?? all),
    confirmAction: async () => confirmed,
    fetch,
  };
  const script = read('./ConnectedAppsCard.svelte').match(/<script>([\s\S]*?)<\/script>/)[1].replace(/^\s*import .*$/gm, '');
  const card = new Function(...Object.keys(deps), `${script}
    return {
      connect: (kind, url, key) => { pick(kind); address = url; apiKey = key; return connect(); },
      test: (id) => testApp(apps.find((a) => a.id === id)),
      remove: (id) => removeApp(apps.find((a) => a.id === id)),
      shown: () => ({ apps, error, apiKey }),
    };`)(...Object.values(deps));
  for (const fn of mounted) await fn();
  return { ...card, server, calls, notices, refresh };
}

describe('connected apps', () => {
  it('are offered on the page every Connect Radarr / Sonarr button opens', () => {
    expect(read('../SettingsView.svelte')).toMatch(/tab === 'migration'\}\s*<ConnectedAppsCard /);
  });

  it('connects a Sonarr, checks it and lists it', async () => {
    const card = await openCard();
    await card.connect('sonarr', ' http://sonarr:8989/ ', ' secret ');
    expect(card.server.apps).toHaveLength(1);
    expect(card.server.apps[0]).toMatchObject({ app_type: 'sonarr', name: 'Sonarr', key: 'secret', status: 'connected' });
    expect(card.shown().apps).toHaveLength(1);
    expect(card.shown().apiKey).toBe('');
    expect(card.refresh).toHaveBeenCalled();
  });

  it('saves nothing when the address or key is wrong', async () => {
    const card = await openCard({ reachable: false });
    await card.connect('radarr', 'http://radarr:7878', 'wrong');
    expect(card.server.apps).toHaveLength(0);
    expect(card.shown()).toMatchObject({ error: 'API key rejected', apiKey: 'wrong' });
  });

  it('does not connect the same app twice, which would send every request twice', async () => {
    const card = await openCard({ apps: [{ id: 1, app_type: 'radarr', name: 'Radarr', base_url: 'http://radarr:7878', status: 'connected' }] });
    await card.connect('radarr', 'http://RADARR:7878/', 'k');
    expect(card.server.apps).toHaveLength(1);
    expect(card.shown().error).not.toBe('');
  });

  it('tests a connected app again and shows the new state', async () => {
    const card = await openCard({ apps: [{ id: 1, app_type: 'radarr', name: 'Radarr', base_url: 'http://radarr:7878', status: 'connected' }], reachable: false });
    await card.test(1);
    expect(card.shown().apps[0].status).toBe('error');
  });

  it('removes an app only after a yes, and says when that failed', async () => {
    const apps = [{ id: 1, app_type: 'radarr', name: 'Radarr', base_url: 'http://radarr:7878', status: 'connected' }];
    const kept = await openCard({ apps, confirmed: false });
    await kept.remove(1);
    expect(kept.server.apps).toHaveLength(1);

    const failed = await openCard({ apps, failDelete: true });
    await failed.remove(1);
    expect(failed.shown().apps).toHaveLength(1);
    expect(failed.shown().error).toBe('busy');

    const gone = await openCard({ apps });
    await gone.remove(1);
    expect(gone.shown().apps).toHaveLength(0);
    expect(gone.refresh).toHaveBeenCalled();
  });
});
