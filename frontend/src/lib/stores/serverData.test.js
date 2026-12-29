import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest';

const calls = [];
vi.mock('../api/client.js', () => {
  class ApiError extends Error {}
  return {
    ApiError,
    apiErrorMessage: () => '',
    apiGet: vi.fn(async (path) => {
      calls.push(path);
      return null;
    }),
    apiPost: vi.fn(async () => null),
    apiCollection: vi.fn(async (path) => {
      calls.push(path);
      return { items: [], total: 0 };
    }),
  };
});

const { serverData } = await import('./serverData.svelte.js');
const { session } = await import('./workspace.svelte.js');
const { router } = await import('./router.svelte.js');
const { library } = await import('./library.svelte.js');

describe('server data on a library page', () => {
  beforeEach(() => {
    calls.length = 0;
    serverData.reset();
    session.user = { id: 1, role: 'member' };
    router.route = 'media-collection';
  });

  it('reads each library list once when the shell and the page both ask for it', async () => {
    serverData.loadForRoute();
    await serverData.refreshAll();
    await library.ensureLoaded();
    const movies = calls.filter((p) => p.startsWith('/api/v1/movies'));
    const tv = calls.filter((p) => p.startsWith('/api/v1/tv'));
    expect(movies).toHaveLength(1);
    expect(tv).toHaveLength(1);
  });

  it('still re-reads the lists on a later refresh', async () => {
    await library.ensureLoaded();
    calls.length = 0;
    await serverData.refreshAll();
    expect(calls.filter((p) => p.startsWith('/api/v1/movies'))).toHaveLength(1);
  });
});

describe('server events with a library loaded', () => {
  const movieReads = () => calls.filter((p) => p.startsWith('/api/v1/movies')).length;

  beforeEach(async () => {
    vi.useFakeTimers();
    serverData.reset();
    session.user = { id: 1, role: 'owner' };
    router.route = 'media-collection';
    await library.ensureLoaded();
    calls.length = 0;
  });
  afterEach(() => {
    serverData.reset();
    vi.useRealTimers();
  });

  it('re-reads the lists at once for a single download event, so its status shows', async () => {
    await serverData.refreshScoped(new Set(['downloads']));
    expect(movieReads()).toBe(1);
    await vi.advanceTimersByTimeAsync(60000);
    expect(movieReads()).toBe(1);
  });

  it('answers a run of events with one read now and one later', async () => {
    for (let i = 0; i < 8; i++) await serverData.refreshScoped(new Set(['downloads']));
    expect(movieReads()).toBe(1);
    await vi.advanceTimersByTimeAsync(60000);
    expect(movieReads()).toBe(2);
  });

  it('drops the later read after sign-out', async () => {
    await serverData.refreshScoped(new Set(['library']));
    await serverData.refreshScoped(new Set(['library']));
    serverData.reset();
    session.user = null;
    calls.length = 0;
    await vi.advanceTimersByTimeAsync(60000);
    expect(calls).toEqual([]);
  });
});
