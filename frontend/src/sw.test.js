import { describe, it, expect } from 'vitest';
import { readFileSync } from 'node:fs';
import vm from 'node:vm';

const source = readFileSync(new URL('../public/sw.js', import.meta.url), 'utf8');

function fakeResponse({ type = 'basic', status = 200, contentType = 'text/javascript', redirected = false } = {}) {
  const res = {
    type,
    status,
    ok: status >= 200 && status < 300,
    redirected,
    headers: { get: (name) => (name.toLowerCase() === 'content-type' ? contentType : null) },
    clone: () => res,
  };
  return res;
}

function fakeRequest(url, { method = 'GET', mode = 'cors', destination = 'script', headers = {} } = {}) {
  const lower = Object.fromEntries(Object.entries(headers).map(([k, v]) => [k.toLowerCase(), v]));
  return {
    url,
    method,
    mode,
    destination,
    headers: { has: (n) => n.toLowerCase() in lower, get: (n) => lower[n.toLowerCase()] ?? null },
  };
}

function loadWorker({ scope = 'https://media.example/', respond = () => fakeResponse(), cacheStore, existing = [] } = {}) {
  const stores = new Map(existing.map((name) => [name, new Map()]));
  const listeners = {};
  const fetched = [];
  const caches = {
    open: async (name) => {
      if (cacheStore) return cacheStore;
      if (!stores.has(name)) stores.set(name, new Map());
      const entries = stores.get(name);
      return {
        match: async (req) => entries.get(req.url),
        put: async (req, res) => void entries.set(req.url, res),
        keys: async () => [...entries.keys()].map((url) => ({ url })),
        delete: async (req) => entries.delete(req.url),
      };
    },
    keys: async () => [...stores.keys()],
    delete: async (name) => stores.delete(name),
  };
  const self = {
    registration: { scope },
    clients: { claim: async () => {} },
    skipWaiting: () => {},
    addEventListener: (type, fn) => { listeners[type] = fn; },
  };
  const fetch = async (req) => {
    fetched.push(req.url);
    return respond(req);
  };
  vm.runInNewContext(source, { self, caches, fetch, URL });

  async function request(url, init) {
    let answer;
    listeners.fetch({ request: fakeRequest(url, init), respondWith: (p) => { answer = p; } });
    return { handled: answer !== undefined, response: answer ? await answer : undefined };
  }
  async function activate() {
    let done;
    listeners.activate({ waitUntil: (p) => { done = p; } });
    await done;
  }
  const cachedUrls = () => [...stores.values()].flatMap((entries) => [...entries.keys()]);
  return { request, activate, cachedUrls, cacheNames: () => [...stores.keys()], fetched };
}

describe('service worker', () => {
  it('keeps a hashed bundle file and serves it again without the network', async () => {
    const sw = loadWorker();
    await sw.request('https://media.example/assets/index-Ab12Cd34.js');
    await sw.request('https://media.example/assets/index-Ab12Cd34.js');
    expect(sw.cachedUrls()).toEqual(['https://media.example/assets/index-Ab12Cd34.js']);
    expect(sw.fetched).toHaveLength(1);
  });

  it('leaves pages, API answers, posters and streams to the network', async () => {
    const sw = loadWorker({ scope: 'https://media.example/vibarr/' });
    const untouched = [
      ['https://media.example/vibarr/', { mode: 'navigate', destination: 'document' }],
      ['https://media.example/vibarr/index.html', {}],
      ['https://media.example/vibarr/api/v1/auth/me', {}],
      ['https://media.example/vibarr/api/v1/media/7/poster.jpg', { destination: 'image' }],
      ['https://media.example/api/v1/media/7/poster.jpg', { destination: 'image' }],
      ['https://media.example/vibarr/api/v1/stream/7/master.m3u8', {}],
      ['https://media.example/vibarr/assets/clip.mp4', { destination: 'video' }],
      ['https://media.example/assets/index-Ab12Cd34.js', {}],
      ['https://media.example/vibarr/manifest.webmanifest', {}],
      ['https://images.example/vibarr/assets/poster.jpg', { destination: 'image' }],
      ['https://media.example/vibarr/assets/index-Ab12Cd34.js', { method: 'POST' }],
      ['https://media.example/vibarr/assets/index-Ab12Cd34.js', { headers: { Range: 'bytes=0-9' } }],
    ];
    for (const [url, init] of untouched) {
      const { handled } = await sw.request(url, init);
      expect(handled, url).toBe(false);
    }
    expect(sw.cachedUrls()).toEqual([]);
  });

  it('keeps bundle files under a Base URL subpath', async () => {
    const sw = loadWorker({ scope: 'https://media.example/vibarr/', respond: () => fakeResponse({ contentType: 'text/css' }) });
    const { handled } = await sw.request('https://media.example/vibarr/assets/vendor-Zz99.css', { destination: 'style' });
    expect(handled).toBe(true);
    expect(sw.cachedUrls()).toEqual(['https://media.example/vibarr/assets/vendor-Zz99.css']);
  });

  it('does not keep a sign-in page or an error answered in place of a bundle file', async () => {
    const html = loadWorker({ respond: () => fakeResponse({ contentType: 'text/html; charset=utf-8' }) });
    await html.request('https://media.example/assets/index-Ab12Cd34.js');
    expect(html.cachedUrls()).toEqual([]);

    const missing = loadWorker({ respond: () => fakeResponse({ status: 404 }) });
    await missing.request('https://media.example/assets/index-Ab12Cd34.js');
    expect(missing.cachedUrls()).toEqual([]);
  });

  it('never holds more than its entry limit and drops the oldest first', async () => {
    const sw = loadWorker();
    for (let i = 0; i < 140; i += 1) {
      await sw.request(`https://media.example/assets/chunk-${i}.js`);
    }
    const urls = sw.cachedUrls();
    expect(urls).toHaveLength(128);
    expect(urls[0]).toBe('https://media.example/assets/chunk-12.js');
  });

  it('removes caches left by an older version when it takes over', async () => {
    const sw = loadWorker({ existing: ['vibarr-assets-v0', 'vibarr-assets-v1', 'someone-else'] });
    await sw.activate();
    expect(sw.cacheNames().sort()).toEqual(['someone-else', 'vibarr-assets-v1']);
  });

  it('does not keep an answer reached through an escaped, doubled or redirected path', async () => {
    const sw = loadWorker({ respond: () => fakeResponse({ contentType: 'image/png' }) });
    const odd = [
      'https://media.example/assets/%2E%2E%2Fapi/v1/media/7/poster.png',
      'https://media.example/assets/%2e%2e%2fapi/v1/users/1/avatar.png',
      'https://media.example/assets//api/v1/media/7/poster.png',
      'https://media.example/assets/a%5C..%5Capi/poster.png',
    ];
    for (const url of odd) {
      const { handled } = await sw.request(url, { destination: 'image' });
      expect(handled, url).toBe(false);
    }

    const moved = loadWorker({ respond: () => fakeResponse({ contentType: 'image/png', redirected: true }) });
    await moved.request('https://media.example/assets/logo-Ab12.png', { destination: 'image' });
    expect(moved.cachedUrls()).toEqual([]);
  });

  it('does not let query strings push real bundle files out of the cache', async () => {
    const sw = loadWorker();
    const { handled } = await sw.request('https://media.example/assets/index-Ab12Cd34.js?n=1');
    expect(handled).toBe(false);
  });

  it('still loads the app when browser storage is full or unavailable', async () => {
    const full = {
      match: async () => undefined,
      put: async () => { throw new Error('QuotaExceededError'); },
      keys: async () => [],
      delete: async () => false,
    };
    const sw = loadWorker({ cacheStore: full });
    const first = await sw.request('https://media.example/assets/index-Ab12Cd34.js');
    expect(first.response.status).toBe(200);

    const broken = {
      match: async () => { throw new Error('storage unavailable'); },
      put: async () => {},
      keys: async () => { throw new Error('storage unavailable'); },
      delete: async () => false,
    };
    const second = await loadWorker({ cacheStore: broken }).request('https://media.example/assets/index-Ab12Cd34.js');
    expect(second.response.status).toBe(200);
  });

  it('does not keep a script or stylesheet address answered with something else', async () => {
    const json = loadWorker({ respond: () => fakeResponse({ contentType: 'application/json' }) });
    await json.request('https://media.example/assets/index-Ab12Cd34.js');
    await json.request('https://media.example/assets/index-Ab12Cd34.css', { destination: 'style' });
    expect(json.cachedUrls()).toEqual([]);

    const plain = loadWorker({ respond: () => fakeResponse({ contentType: '' }) });
    await plain.request('https://media.example/assets/index-Ab12Cd34.js');
    expect(plain.cachedUrls()).toEqual([]);

    const good = loadWorker({
      respond: (req) => fakeResponse({ contentType: req.url.endsWith('.css') ? 'text/css; charset=utf-8' : 'font/woff2' }),
    });
    await good.request('https://media.example/assets/index-Ab12Cd34.css', { destination: 'style' });
    await good.request('https://media.example/assets/inter-Ab12.woff2', { destination: 'font' });
    expect(good.cachedUrls()).toHaveLength(2);
  });
});
