import { describe, it, expect, vi } from 'vitest';
import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';

const source = readFileSync(fileURLToPath(new URL('./ReverseProxyCard.svelte', import.meta.url)), 'utf8');

const PEER = '192.0.2.5/32';
const PUBLIC = 'https://media.example.com';

const settle = () => new Promise((r) => setTimeout(r, 0));

// Runs the card's own script against a small fake server that, like the real one,
// keeps every field a save does not name.
async function openCard() {
  const server = {
    base_url: '', trusted_proxies: ['127.0.0.1/32'], trusted_origins: [],
    cookie_secure_mode: 'auto', proxy_auth_header: 'Remote-User', trust_cloudflare: false,
  };
  const listeners = [];
  const mounted = [];
  const reply = () => ({ ok: true, json: async () => ({ config: structuredClone(server) }) });
  const fetch = vi.fn(async (_url, opts) => {
    if (opts?.method === 'PATCH') Object.assign(server, JSON.parse(opts.body));
    return reply();
  });
  const deps = {
    $state: (v) => v,
    $derived: { by: () => false },
    $props: () => ({ onNotice: () => {} }),
    onMount: (fn) => mounted.push(fn),
    onDestroy: () => {},
    subscribeEvents: (types, fn) => {
      if ([types].flat().includes('settings.updated')) listeners.push(fn);
      return () => {};
    },
    t: (s) => s,
    tf: (s) => s,
    copyText: async () => true,
    passkeysLostByAddressChange: async () => 0,
    confirmAction: async () => true,
    fetch,
  };
  const script = source.match(/<script>([\s\S]*?)<\/script>/)[1].replace(/^\s*import .*$/gm, '');
  const card = new Function(...Object.keys(deps), `${script}
    return {
      save: saveHostingConfig,
      trustProxy: (peer) => { hostingMeta.proxy_peer = peer; return trustDetectedProxy(); },
      typeOrigins: (v) => { hostingOriginsText = v; },
      pickCookieMode: (v) => { hostingCookieMode = v; },
      shown: () => ({ proxies: hostingProxiesText, origins: hostingOriginsText, cookie: hostingCookieMode, cloudflare: hostingTrustCF }),
    };`)(...Object.values(deps));
  for (const fn of mounted) await fn();
  await settle();
  return {
    ...card,
    server,
    applyGuide: () => Object.assign(server, {
      trusted_proxies: ['127.0.0.1/32', PEER], trusted_origins: [PUBLIC], trust_cloudflare: true,
    }),
    announce: async () => {
      for (const fn of listeners) await fn({ data: JSON.stringify({ id: 1, type: 'settings.updated', data: { namespace: 'hosting' } }) });
      await settle();
    },
  };
}

describe('Reverse proxy card', () => {
  it('keeps what the Cloudflare guide saved when another field is saved afterwards', async () => {
    const card = await openCard();
    card.applyGuide();
    card.pickCookieMode('never');
    await card.save();
    expect(card.server).toMatchObject({
      cookie_secure_mode: 'never', trusted_proxies: ['127.0.0.1/32', PEER], trusted_origins: [PUBLIC], trust_cloudflare: true,
    });
    expect(card.shown().origins).toBe(PUBLIC);
  });

  it('adds a typed address to the one the guide saved', async () => {
    const card = await openCard();
    card.typeOrigins('https://home.example.com');
    card.applyGuide();
    await card.save();
    expect(card.server.trusted_origins).toEqual([PUBLIC, 'https://home.example.com']);
  });

  it('shows the new settings as soon as they change and keeps unsaved edits', async () => {
    const card = await openCard();
    card.pickCookieMode('never');
    card.applyGuide();
    await card.announce();
    expect(card.shown()).toEqual({ proxies: `127.0.0.1/32, ${PEER}`, origins: PUBLIC, cookie: 'never', cloudflare: true });
  });

  it('still removes an address the owner deletes from the list', async () => {
    const card = await openCard();
    card.applyGuide();
    await card.announce();
    card.typeOrigins('');
    await card.save();
    expect(card.server.trusted_origins).toEqual([]);
    expect(card.server.trusted_proxies).toEqual(['127.0.0.1/32', PEER]);
  });

  it('keeps the guide settings when the detected proxy is trusted', async () => {
    const card = await openCard();
    card.applyGuide();
    await card.trustProxy('192.0.2.9');
    await card.save();
    expect(card.server.trusted_proxies).toEqual(['127.0.0.1/32', PEER, '192.0.2.9/32']);
    expect(card.server.trusted_origins).toEqual([PUBLIC]);
  });
});
