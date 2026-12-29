import { describe, it, expect, vi, afterEach } from 'vitest';
import { resolveHash, Router } from './router.svelte.js';
import { normalizeWorkspaceSettings } from './workspace.svelte.js';
import { registerUnsaved } from '../unsavedGuard.js';

const ctx = { role: 'owner', hiddenRoutes: new Set(), profileLoaded: true };

describe('invite links', () => {
  it('reads the code from the address', () => {
    expect(resolveHash('#join/abc123', ctx)).toEqual({ joinCode: 'abc123' });
    expect(resolveHash('#join/a%20b?x=1', ctx)).toEqual({ joinCode: 'a b' });
  });

  it('keeps the raw text when the address has a broken percent sequence', () => {
    expect(resolveHash('#join/%', ctx)).toEqual({ joinCode: '%' });
    expect(resolveHash('#join/abc%2', ctx)).toEqual({ joinCode: 'abc%2' });
    expect(resolveHash('#join/%E0%A4%A', ctx)).toEqual({ joinCode: '%E0%A4%A' });
  });
});

describe('opening an invite link over a page with unsaved edits', () => {
  /** @param {{ confirm: () => boolean }} opts */
  function shell({ confirm }) {
    const location = { hash: '#system-security' };
    const history = { replaceState: (_s, _t, hash) => { location.hash = hash; } };
    vi.stubGlobal('window', { location, confirm });
    vi.stubGlobal('history', history);
    const session = { user: { role: 'owner' }, isOwner: true, hiddenRoutes: new Set(), profileLoaded: true, profile: normalizeWorkspaceSettings({}) };
    const router = new Router(/** @type {any} */ (session));
    router.sync();
    return { router, location };
  }

  /** @type {() => void} */
  let release = () => {};
  afterEach(() => {
    release();
    vi.unstubAllGlobals();
  });

  it('asks first and stays on the page when the user says no', () => {
    const confirm = vi.fn(() => false);
    const { router, location } = shell({ confirm });
    expect(router.route).toBe('system-security');
    release = registerUnsaved(() => true);
    location.hash = '#join/abc123';
    router.sync();
    expect(confirm).toHaveBeenCalledTimes(1);
    expect(router.joinInviteCode).toBe('');
    expect(router.route).toBe('system-security');
    expect(location.hash).toBe('#system-security');
  });

  it('shows the invite when the user agrees to drop the edits', () => {
    const confirm = vi.fn(() => true);
    const { router, location } = shell({ confirm });
    release = registerUnsaved(() => true);
    location.hash = '#join/abc123';
    router.sync();
    expect(confirm).toHaveBeenCalledTimes(1);
    expect(router.joinInviteCode).toBe('abc123');
  });

  it('does not ask when nothing is unsaved or the invite page is the first page shown', () => {
    const confirm = vi.fn(() => false);
    const { router, location } = shell({ confirm });
    location.hash = '#join/abc123';
    router.sync();
    expect(router.joinInviteCode).toBe('abc123');

    const location2 = { hash: '#join/first' };
    vi.stubGlobal('window', { location: location2, confirm });
    release = registerUnsaved(() => true);
    const fresh = new Router(/** @type {any} */ ({ user: null, isOwner: false, hiddenRoutes: new Set(), profileLoaded: false, profile: normalizeWorkspaceSettings({}) }));
    fresh.sync();
    expect(fresh.joinInviteCode).toBe('first');
    expect(confirm).not.toHaveBeenCalled();
  });
});

describe('addresses named after built-in object properties', () => {
  it('open Home instead of breaking the shell', () => {
    for (const hash of ['#constructor', '#__proto__', '#toString?x=1', '#valueOf', '#hasOwnProperty']) {
      const out = /** @type {any} */ (resolveHash(hash, ctx));
      expect(out.route).toBe('home');
    }
  });
});
