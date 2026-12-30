import { describe, it, expect } from 'vitest';
import { requestsMenu, downloadsMenu, liveTvMenu, watchMenu, convertMenu, menuItemActive, activeMenuLabel, appSettingsLinks, maySwitchSection } from './appMenus.js';

const ids = (menu) => menu.items.map((i) => i.id);

describe('app side menus', () => {
  it('gives app Settings to the owner only', () => {
    for (const build of [requestsMenu, downloadsMenu, liveTvMenu, watchMenu]) {
      expect(build({ isOwner: true }).settings, build.name).not.toBeNull();
      expect(build({ isOwner: false }).settings, build.name).toBeNull();
    }
  });

  it('shows members only the sections they may use', () => {
    expect(ids(requestsMenu({ isOwner: false }))).toEqual(['requests-discover', 'requests-movies', 'requests-tv', 'requests-queue', 'requests-personal-blacklist']);
    const member = requestsMenu({ isOwner: false }).items;
    expect(member.find((i) => i.id === 'requests-queue')?.label).toBe('My Requests');
    expect(member.find((i) => i.id === 'requests-personal-blacklist')).toMatchObject({ label: 'Hidden Titles' });
    expect(ids(liveTvMenu({ isOwner: false }))).toEqual(['channels', 'guide']);
    expect(ids(watchMenu({ isOwner: false, allowDevices: false }))).toEqual(['library']);
    expect(ids(watchMenu({ isOwner: false, allowDevices: true }))).toEqual(['library', 'devices']);
    expect(ids(watchMenu({ isOwner: false, allowDevices: true, canViewPhotos: true }))).toEqual(['library', 'photos', 'devices']);
    expect(ids(watchMenu({ isOwner: true }))).toContain('photos');
  });

  it('follows the owner workspace', () => {
    expect(ids(requestsMenu({ isOwner: true, mediaScope: 'movies' }))).toEqual(['requests-discover', 'requests-movies', 'requests-smarthunt', 'requests-personal-blacklist']);
    const household = requestsMenu({ isOwner: true, requestsForMembers: true });
    expect(ids(household)).toContain('requests-queue');
    expect(household.items.find((i) => i.id === 'requests-global-blacklist')?.children?.map((c) => c.id)).toEqual(['requests-global-blacklist', 'requests-personal-blacklist']);
    expect(household.settings?.children?.map((c) => c.id)).toEqual(['requests-options', 'requests-smarthunt-config']);
    expect(downloadsMenu({ isOwner: true }).settings?.children?.map((c) => c.id)).toEqual(['settings']);
    expect(downloadsMenu({ isOwner: true, torrentsEnabled: true }).settings?.children?.map((c) => c.id)).toEqual(['settings', 'settings-vpn']);
    expect(convertMenu({}).settings?.id).toBe('settings');
  });

  it('marks a parent active when one of its children is open and names the open section', () => {
    const m = requestsMenu({ isOwner: true, requestsForMembers: true });
    expect(menuItemActive(m.settings, 'requests-smarthunt-config')).toBe(true);
    expect(menuItemActive(m.settings, 'requests-discover')).toBe(false);
    expect(activeMenuLabel(m, 'requests-smarthunt-config')).toBe('Smart Hunt');
    expect(activeMenuLabel(m, 'requests-tv')).toBe('TV Shows');
    expect(activeMenuLabel(downloadsMenu({ isOwner: true, torrentsEnabled: true }), 'settings-vpn')).toBe('VPN');
  });

  it('links Settings to the settings of the apps that are switched on', () => {
    expect(appSettingsLinks({ media_scope: 'none', module_iptv: true }).map((l) => l.id)).toEqual(['livetv']);
    const all = appSettingsLinks({ media_scope: 'both', module_requests: true, module_iptv: true, module_web_player: true, module_media_convert: true });
    expect(all.map((l) => l.id)).toEqual(['requests', 'downloads', 'livetv', 'watch', 'convert']);
    expect(all.find((l) => l.id === 'downloads')).toMatchObject({ route: 'media-queue', query: { tab: 'settings' } });
  });
});

describe('menu names', () => {
  it('calls hidden titles by one name and keeps it apart from the download blocklist', () => {
    const owner = requestsMenu({ isOwner: true, requestsForMembers: true, mediaScope: 'both' });
    const hidden = owner.items.find((i) => i.id === 'requests-global-blacklist');
    expect(hidden.label).toBe('Hidden Titles');
    expect(hidden.children.map((c) => c.label)).toEqual(['Hidden for Everyone', 'My Hidden Titles']);
    const solo = requestsMenu({ isOwner: true, requestsForMembers: false, mediaScope: 'both' });
    expect(solo.items.find((i) => i.id === 'requests-personal-blacklist').label).toBe('Hidden Titles');
    const labels = JSON.stringify([owner, solo]);
    expect(labels).not.toMatch(/Blacklist"/);
  });

  it('asks before leaving a section with unsaved edits, once', () => {
    let asked = 0;
    const no = () => { asked += 1; return false; };
    const yes = () => { asked += 1; return true; };
    for (const menu of [downloadsMenu({ isOwner: true, torrentsEnabled: true }), liveTvMenu({ isOwner: true }), watchMenu({ isOwner: true }), convertMenu({})]) {
      asked = 0;
      expect(maySwitchSection(menu, 'settings', 'settings', no)).toBe(true);
      expect(asked).toBe(0);
      expect(maySwitchSection(menu, 'settings', menu.items[0].id, no)).toBe(false);
      expect(maySwitchSection(menu, 'settings', menu.items[0].id, yes)).toBe(true);
      expect(asked).toBe(2);
    }
    asked = 0;
    expect(maySwitchSection(requestsMenu({ isOwner: true }), 'requests-options', 'requests-discover', no)).toBe(true);
    expect(asked).toBe(0);
  });
});
