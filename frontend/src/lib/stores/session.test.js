import { describe, it, expect, vi } from 'vitest';

let failures = 0;
vi.mock('../api/client.js', () => {
  class ApiError extends Error {
    constructor(status, message, meta = {}) { super(message); this.status = status; this.body = meta.body ?? null; }
  }
  return {
    ApiError,
    apiErrorMessage: (_e, fallback) => fallback,
    apiPost: vi.fn(async () => null),
    apiGet: vi.fn(async (path) => {
      if (path !== '/api/v1/auth/status') return null;
      if (failures > 0) {
        failures--;
        throw new TypeError('Cannot reach the Vibarr server.');
      }
      return { authenticated: true, user: { id: 1, role: 'owner', username: 'owner' } };
    }),
  };
});

const { session } = await import('./workspace.svelte.js');

describe('reading the sign-in state', () => {
  it('tries again when one status request is lost instead of showing the sign-in screen', async () => {
    vi.useFakeTimers();
    try {
      failures = 1;
      const done = session.fetchStatus();
      await vi.advanceTimersByTimeAsync(5000);
      expect(await done).toBe(true);
      expect(session.authenticated).toBe(true);
    } finally {
      vi.useRealTimers();
    }
  });
});
