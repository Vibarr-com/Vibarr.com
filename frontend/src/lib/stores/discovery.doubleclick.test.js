import { describe, it, expect, vi } from 'vitest';

const posts = [];
vi.mock('../api/client.js', () => {
  class ApiError extends Error {
    constructor(status, message) { super(message); this.status = status; }
  }
  return {
    ApiError,
    apiErrorMessage: (_e, fallback) => fallback,
    // Answers nothing, like a hung server; gives up after timeoutMs the way the real client does.
    apiGet: vi.fn((_path, opts = {}) => new Promise((_resolve, reject) => {
      if (opts.timeoutMs > 0) setTimeout(() => reject(new Error('timed out')), opts.timeoutMs);
    })),
    apiDelete: vi.fn(async () => null),
    apiCollection: vi.fn(async () => ({ items: [], total: 0 })),
    apiPost: vi.fn((path) => {
      posts.push(path);
      return new Promise((resolve) => setTimeout(() => resolve({ id: 1 }), 20));
    }),
  };
});
vi.mock('./serverData.svelte.js', () => ({
  serverData: { mediaRequests: [], requestsVersion: 0, refreshAll: async () => {} },
}));

const { discovery } = await import('./discovery.svelte.js');
const { session } = await import('./workspace.svelte.js');
const { ui } = await import('./ui.svelte.js');

describe('Discover feeds from a server that never answers', () => {
  it('stop loading and offer a retry instead of an endless skeleton', async () => {
    vi.useFakeTimers();
    try {
      const done = discovery.load();
      expect(discovery.loading).toBe(true);
      await vi.advanceTimersByTimeAsync(60000);
      await done;
      expect(discovery.loading).toBe(false);
      expect(discovery.error).toBe(true);
    } finally {
      vi.useRealTimers();
    }
  });
});

describe('adding from Discover', () => {
  it('sends one add when the owner clicks Add twice quickly', async () => {
    session.user = { id: 1, role: 'owner' };
    const item = { tmdb_id: 603, title: 'The Matrix', year: 1999, media_type: 'movie' };
    await Promise.all([discovery.quickAdd(item), discovery.quickAdd(item)]);
    expect(posts.filter((p) => p === '/api/v1/movies')).toHaveLength(1);
  });

  it('drops stale request notices and marks after account reset', async () => {
    session.user = { id: 2, role: 'member' };
    ui.notice = '';
    const item = { tmdb_id: 604, title: 'The Matrix Reloaded', year: 2003, media_type: 'movie' };
    const pending = discovery.quickRequest(item);
    discovery.reset();
    await pending;
    expect(ui.notice).toBe('');
    expect(discovery.isRequested(item)).toBe(false);
  });
});
