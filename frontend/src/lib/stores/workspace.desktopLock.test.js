import { describe, it, expect, vi } from 'vitest';

vi.mock('../api/client.js', () => {
  class ApiError extends Error {
    constructor(status, message, meta = {}) { super(message); this.status = status; this.body = meta.body ?? null; }
  }
  return { ApiError, apiErrorMessage: (_e, fallback) => fallback, apiPost: vi.fn(async () => null), apiGet: vi.fn(async () => null) };
});

const { Session } = await import('./workspace.svelte.js');

/**
 * @param {string} authMode
 * @param {string} [authMethod]
 */
function lockAllowed(authMode, authMethod) {
  const s = new Session();
  s.authMode = authMode;
  s.user = authMethod === undefined ? null : { id: 1, role: 'owner', auth_method: authMethod };
  return s.desktopLockAllowed;
}

describe('desktop password lock', () => {
  it('is offered for a password sign-in', () => {
    expect(lockAllowed('login', 'session')).toBe(true);
    expect(lockAllowed('login')).toBe(true);
    expect(lockAllowed('login', '')).toBe(true);
  });

  it('is not offered when a reload signs the browser in again without a password', () => {
    expect(lockAllowed('local_bypass', 'local_bypass')).toBe(false);
    expect(lockAllowed('no_auth', 'no_auth')).toBe(false);
    expect(lockAllowed('proxy_auth', 'proxy')).toBe(false);
    expect(lockAllowed('proxy_auth', 'session')).toBe(false);
    expect(lockAllowed('login', 'cloudflare_access')).toBe(false);
  });
});
