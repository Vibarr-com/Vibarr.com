import { readFileSync } from 'node:fs';
import { describe, it, expect } from 'vitest';
import { resolveHash } from '../../lib/stores/router.svelte.js';
import { DEFAULT_WORKSPACE_PROFILE, computeHiddenRoutes } from '../../lib/stores/workspace.svelte.js';

const source = readFileSync(new URL('./DesktopSystemSettingsModal.svelte', import.meta.url), 'utf8');
const list = source.match(/const ALL_SETTINGS_LINKS = \[([\s\S]*?)\n {2}\];/)?.[1] || '';
const routes = Object.fromEntries([...list.matchAll(/route: '([^']+)', label: '([^']+)'/g)].map((m) => [m[2], m[1]]));
const ctx = { role: 'owner', hiddenRoutes: new Set(), profileLoaded: true };

describe('desktop settings cards', () => {
  it('each open a real page, never the desktop home', () => {
    expect(Object.keys(routes).length).toBe((list.match(/route:/g) || []).length);
    expect(Object.keys(routes).length).toBeGreaterThan(0);
    const dead = Object.values(routes).filter((route) => resolveHash('#' + route, ctx).route === 'home');
    expect(dead).toEqual([]);
  });

  it('open the users and notifications pages', () => {
    expect(routes['Users, Invites & Quotas']).toBe('requests-users');
    expect(routes['Notifications & Alerts']).toBe('requests-notifications');
  });

  it('leave out a page that is switched off for this workspace', () => {
    const solo = { ...DEFAULT_WORKSPACE_PROFILE, module_requests: true, requests_for_members: false };
    const hiddenRoutes = computeHiddenRoutes(solo, 'owner');
    const dead = Object.values(routes).filter((route) => resolveHash('#' + route, { ...ctx, hiddenRoutes }).route === 'home');
    expect(dead).toEqual(['requests-users']);
    expect(source).toContain('{#each settingsLinks as item (item.route)}');
    expect(source).toMatch(/ALL_SETTINGS_LINKS\.filter\(\(item\) => resolveHash\('#' \+ item\.route, ctx\)\.route !== 'home'\)/);
  });
});
