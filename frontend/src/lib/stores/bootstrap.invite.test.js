import { describe, it, expect, vi, beforeEach } from 'vitest';

const state = vi.hoisted(() => ({ status: { authenticated: false, auth_mode: 'login', setup_required: false } }));

vi.mock('../api/client.js', () => {
  class ApiError extends Error {
    constructor(status, message, meta = {}) { super(message); this.status = status; this.body = meta.body ?? null; }
  }
  return {
    ApiError,
    apiErrorMessage: (_e, fallback) => fallback,
    apiPost: vi.fn(async () => null),
    apiGet: vi.fn(async (path) => (path === '/api/v1/auth/status' ? state.status : null)),
  };
});
vi.mock('./serverData.svelte.js', () => ({
  serverData: { refreshAll: async () => {}, refreshScoped: () => {}, reset: () => {} },
}));
vi.mock('./discovery.svelte.js', () => ({
  discovery: { loadedOnce: false, error: false, ensureLoaded: () => {}, load: () => {}, reset: () => {} },
}));
vi.mock('./events.svelte.js', () => ({ liveEvents: { connect: () => {}, close: () => {}, disconnect: () => {} } }));
vi.mock('../connection.svelte.js', () => ({ connection: { resetSession: () => {}, onReconnect: () => () => {} } }));

/** @type {Record<string, Function[]>} */
const listeners = {};
vi.stubGlobal('window', {
  location: { hash: '' },
  addEventListener: (type, fn) => { (listeners[type] ||= []).push(fn); },
  removeEventListener: (type, fn) => { listeners[type] = (listeners[type] || []).filter((f) => f !== fn); },
});
vi.stubGlobal('history', { replaceState: () => {} });

const { startShell } = await import('./bootstrap.js');
const { session } = await import('./workspace.svelte.js');
const { router } = await import('./router.svelte.js');

async function firstLoad(hash) {
  router.joinInviteCode = '';
  window.location.hash = hash;
  const stop = startShell();
  for (let i = 0; i < 40 && session.loading; i++) await new Promise((r) => setTimeout(r, 5));
  await new Promise((r) => setTimeout(r, 5));
  return stop;
}

describe('invite link on a fresh page load', () => {
  beforeEach(() => { for (const k of Object.keys(listeners)) delete listeners[k]; });

  it('opens the invite page for a signed-in browser', async () => {
    state.status = { authenticated: true, auth_mode: 'login', user: { id: 1, role: 'owner', username: 'owner' } };
    const stop = await firstLoad('#join/ABC123');
    expect(router.joinInviteCode).toBe('ABC123');
    stop();
  });

  it('opens the invite page for a browser that is not signed in', async () => {
    state.status = { authenticated: false, auth_mode: 'login', setup_required: false };
    const stop = await firstLoad('#join/ABC123');
    expect(session.loading).toBe(false);
    expect(session.authenticated).toBe(false);
    expect(router.joinInviteCode).toBe('ABC123');
    stop();
  });

  it('reads the invite code before the sign-in check answers', () => {
    state.status = { authenticated: false, auth_mode: 'login', setup_required: false };
    router.joinInviteCode = '';
    window.location.hash = '#join/EARLY1';
    const stop = startShell();
    expect(router.joinInviteCode).toBe('EARLY1');
    stop();
  });
});
