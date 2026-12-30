import { describe, it, expect } from 'vitest';
import { settingsCategoriesFor } from './router.svelte.js';
import { normalizeWorkspaceSettings } from './workspace.svelte.js';

const routes = (list) => list.map((i) => i.route);

describe('settings tabs', () => {
  it('always offers Notifications, which covers every alert', () => {
    for (const s of [{ download_mode: 'usenet', module_requests: true }, { download_mode: 'usenet', module_requests: false }, { media_scope: 'none' }]) {
      const tabs = routes(settingsCategoriesFor(normalizeWorkspaceSettings(s)).automation);
      expect(tabs).toContain('requests-notifications');
      expect(tabs).not.toContain('config-vpn');
    }
  });

  it('leaves app settings to their apps', () => {
    const p = normalizeWorkspaceSettings({ download_mode: 'both', module_requests: true, requests_for_members: true });
    const all = Object.values(settingsCategoriesFor(p)).flatMap(routes);
    for (const r of ['config-clients', 'config-vpn', 'requests-options', 'requests-smarthunt-config']) expect(all, r).not.toContain(r);
    expect(all).toContain('requests-users');
    expect(all).toContain('config-indexers');
  });
});
