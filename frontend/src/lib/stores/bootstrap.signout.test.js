import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest';

const state = vi.hoisted(() => ({
  serverUp: true,
  sessionOpen: true,
  lostSignOuts: 0,
  bypass: false,
  /** @type {string[]} */
  posts: [],
  /** @type {Function[]} */
  reconnect: [],
}));

vi.mock('../api/client.js', () => {
  class ApiError extends Error {
    constructor(status, message, meta = {}) { super(message); this.status = status; this.body = meta.body ?? null; }
  }
  const unreachable = () => new TypeError('Cannot reach the Vibarr server.');
  return {
    ApiError,
    apiErrorMessage: (_e, fallback) => fallback,
    apiPost: vi.fn(async (path) => {
      state.posts.push(path);
      if (!state.serverUp) throw unreachable();
      if (path === '/api/v1/auth/logout') {
        if (state.lostSignOuts > 0) {
          state.lostSignOuts--;
          throw unreachable();
        }
        state.sessionOpen = false;
      }
      if (path === '/api/v1/auth/login') state.sessionOpen = true;
      return null;
    }),
    apiGet: vi.fn(async (path) => {
      if (!state.serverUp) throw unreachable();
      if (path !== '/api/v1/auth/status') return null;
      if (state.bypass) {
        return { authenticated: true, auth_mode: 'local_bypass', bypass_active: true, user: { id: 1, role: 'owner', username: 'owner' } };
      }
      return state.sessionOpen
        ? { authenticated: true, auth_mode: 'login', user: { id: 1, role: 'owner', username: 'owner' } }
        : { authenticated: false, auth_mode: 'login' };
    }),
  };
});
vi.mock('./serverData.svelte.js', () => ({
  serverData: { refreshAll: async () => {}, refreshScoped: () => {}, reset: () => {} },
}));
vi.mock('./discovery.svelte.js', () => ({
  discovery: { loadedOnce: false, error: false, ensureLoaded: () => {}, load: () => {}, reset: () => {} },
}));
vi.mock('./events.svelte.js', () => ({ liveEvents: { connect: () => {}, close: () => {}, disconnect: () => {} } }));
vi.mock('../connection.svelte.js', () => ({
  connection: {
    resetSession: () => {},
    onReconnect: (fn) => {
      state.reconnect.push(fn);
      return () => { state.reconnect = state.reconnect.filter((f) => f !== fn); };
    },
  },
}));

vi.stubGlobal('window', { location: { hash: '#home' }, addEventListener: () => {}, removeEventListener: () => {} });
vi.stubGlobal('history', { replaceState: () => {} });

const { startShell, signOut } = await import('./bootstrap.js');
const { session } = await import('./workspace.svelte.js');

/** @param {Promise<any>} [work] */
async function settle(work) {
  await vi.advanceTimersByTimeAsync(10000);
  await work;
}

describe('signing out', () => {
  /** @type {() => void} */
  let stop;
  beforeEach(async () => {
    vi.useFakeTimers();
    state.serverUp = true;
    state.sessionOpen = true;
    state.lostSignOuts = 0;
    state.bypass = false;
    state.reconnect = [];
    stop = startShell();
    await settle();
    state.posts = [];
    expect(session.authenticated).toBe(true);
  });
  afterEach(() => {
    stop();
    vi.useRealTimers();
  });

  it('ends the session once the server answers again when it could not be reached', async () => {
    state.serverUp = false;
    await settle(signOut());
    expect(session.authenticated).toBe(false);
    expect(state.sessionOpen).toBe(true);

    state.serverUp = true;
    for (const fn of state.reconnect) fn();
    await settle();
    expect(state.sessionOpen).toBe(false);
    expect(session.authenticated).toBe(false);
    expect(session.signOutPending).toBe(false);
  });

  it('does not stay signed in when only the sign-out request was lost', async () => {
    state.lostSignOuts = 1;
    await settle(signOut());
    expect(state.sessionOpen).toBe(false);
    expect(session.authenticated).toBe(false);
  });

  it('shows the sign-in form on the home network once a delayed sign-out went through', async () => {
    state.bypass = true;
    state.serverUp = false;
    await settle(signOut());
    expect(session.forceLoginScreen).toBe(false);

    state.serverUp = true;
    for (const fn of state.reconnect) fn();
    await settle();
    expect(state.sessionOpen).toBe(false);
    expect(session.forceLoginScreen).toBe(true);
  });

  it('ends the old session before a new sign-in', async () => {
    state.serverUp = false;
    await settle(signOut());
    state.serverUp = true;
    state.posts = [];
    const res = await session.login({ username: 'kid', password: 'x', totp_code: '' });
    expect(res.ok).toBe(true);
    expect(state.posts).toEqual(['/api/v1/auth/logout', '/api/v1/auth/login']);
    expect(session.signOutPending).toBe(false);
  });
});
