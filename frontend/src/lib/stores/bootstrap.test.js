import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest';

const state = vi.hoisted(() => ({
  refreshAll: () => Promise.resolve(),
  loads: 0,
  route: 'home',
  closes: 0,
  serverResets: 0,
  discoveryResets: 0,
  fetchResult: true,
  nextUser: undefined,
  /** @type {boolean[]} */
  loadingDuringCheck: [],
  /** @type {Function[]} */
  reconnect: [],
}));

vi.mock('../setupProgress.js', () => ({ clearSetupStep: () => {} }));
vi.mock('./workspace.svelte.js', () => ({
  session: {
    loading: false,
    authenticated: true,
    setupRequired: false,
    setupResumeStep: 0,
    user: undefined,
    fetchStatus: async () => {
      state.loadingDuringCheck.push(session.loading);
      if (state.nextUser !== undefined) session.user = state.nextUser;
      return state.fetchResult;
    },
    logout: async () => {},
    applySettings: () => {},
  },
}));
vi.mock('./router.svelte.js', () => ({
  router: { sync: () => {}, get route() { return state.route; } },
}));
vi.mock('./serverData.svelte.js', () => ({
  serverData: { refreshAll: () => state.refreshAll(), refreshScoped: () => {}, reset: () => { state.serverResets++; } },
}));
vi.mock('./discovery.svelte.js', () => ({
  discovery: { loadedOnce: false, error: false, ensureLoaded: () => { state.loads++; }, load: () => { state.loads++; }, reset: () => { state.discoveryResets++; } },
}));
vi.mock('./events.svelte.js', () => ({ liveEvents: { connect: () => {}, close: () => { state.closes++; }, disconnect: () => {} } }));
vi.mock('../connection.svelte.js', () => ({
  connection: { resetSession: () => {}, onReconnect: (fn) => { state.reconnect.push(fn); return () => {}; } },
}));
vi.stubGlobal('window', { location: { hash: '' }, addEventListener: () => {}, removeEventListener: () => {} });

const { refreshAuth, forgetAccount, signOut, startShell, SHELL_WAIT_MS } = await import('./bootstrap.js');
const { session } = await import('./workspace.svelte.js');
const { miniPlayer } = await import('./miniPlayer.svelte.js');

describe('starting the shell', () => {
  beforeEach(() => {
    vi.useFakeTimers();
    state.loads = 0;
    state.route = 'home';
    state.closes = 0;
    state.serverResets = 0;
    state.discoveryResets = 0;
    state.fetchResult = true;
    state.nextUser = undefined;
    session.user = undefined;
    session.authenticated = true;
    state.loadingDuringCheck = [];
    state.reconnect = [];
    state.refreshAll = () => Promise.resolve();
  });
  afterEach(() => vi.useRealTimers());

  it('does not stay on the start screen when a startup request never answers', async () => {
    state.refreshAll = () => new Promise(() => {});
    let done = false;
    refreshAuth().then(() => { done = true; });
    await vi.advanceTimersByTimeAsync(SHELL_WAIT_MS + 50);
    expect(done).toBe(true);
    expect(session.loading).toBe(false);
  });

  it('reads the discovery feeds only on a page that shows them', async () => {
    state.route = 'media-queue';
    await refreshAuth();
    expect(state.loads).toBe(0);
    state.route = 'home';
    await refreshAuth();
    expect(state.loads).toBe(1);
  });

  it('clears cached account data when switching accounts or losing authentication', async () => {
    session.user = { id: 1, role: 'owner' };
    state.fetchResult = false;
    state.nextUser = null;
    await refreshAuth();
    expect(state.closes).toBe(1);
    expect(state.serverResets).toBe(1);
    expect(state.discoveryResets).toBe(1);

    session.user = { id: 1, role: 'owner' };
    state.fetchResult = true;
    state.nextUser = { id: 2, role: 'member' };
    await refreshAuth();
    expect(state.closes).toBe(2);
    expect(state.serverResets).toBe(2);
    expect(state.discoveryResets).toBe(2);

    forgetAccount();
    expect(state.closes).toBe(3);
    expect(state.serverResets).toBe(3);
    expect(state.discoveryResets).toBe(3);
  });

  it('closes the docked mini-player when another profile takes over or the user signs out', async () => {
    const film = { streamUrl: '/api/v1/watch/stream?title_id=7', title: 'Night Film', posterUrl: '/p.jpg', positionSec: 90, titleId: 7 };
    const docked = () => [miniPlayer.active, miniPlayer.streamUrl, miniPlayer.title, miniPlayer.posterUrl, miniPlayer.positionSec];

    session.user = { id: 1, role: 'owner' };
    miniPlayer.dock(film);
    state.nextUser = { id: 1, role: 'owner' };
    await refreshAuth();
    expect(miniPlayer.active).toBe(true);

    state.nextUser = { id: 2, role: 'kid' };
    await refreshAuth();
    expect(docked()).toEqual([false, '', '', '', 0]);

    miniPlayer.dock(film);
    await signOut();
    expect(docked()).toEqual([false, '', '', '', 0]);
  });

  it('keeps the setup or sign-in page on screen while re-checking after the server comes back', async () => {
    session.authenticated = false;
    state.fetchResult = false;
    const stop = startShell();
    await vi.advanceTimersByTimeAsync(0);
    expect(state.loadingDuringCheck).toEqual([true]);

    for (const fn of state.reconnect) fn();
    await vi.advanceTimersByTimeAsync(0);
    expect(state.loadingDuringCheck).toEqual([true, false]);
    expect(session.loading).toBe(false);
    stop();
  });

  it('shows the start screen when that re-check finds a signed-in user, but never over first-run setup', async () => {
    session.authenticated = false;
    state.fetchResult = false;
    const stop = startShell();
    await vi.advanceTimersByTimeAsync(0);

    state.fetchResult = true;
    let loadingAtRefresh = false;
    state.refreshAll = () => { loadingAtRefresh = session.loading; return Promise.resolve(); };
    for (const fn of state.reconnect) fn();
    await vi.advanceTimersByTimeAsync(0);
    expect(loadingAtRefresh).toBe(true);
    expect(session.loading).toBe(false);

    session.authenticated = false;
    session.setupResumeStep = 3;
    for (const fn of state.reconnect) fn();
    await vi.advanceTimersByTimeAsync(0);
    expect(loadingAtRefresh).toBe(false);
    session.setupResumeStep = 0;
    stop();
  });
});
