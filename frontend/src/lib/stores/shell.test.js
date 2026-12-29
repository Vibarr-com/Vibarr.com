import { describe, it, expect, vi } from 'vitest';
import { computeHiddenRoutes, normalizeWorkspaceSettings, setupActionFor } from './workspace.svelte.js';
import { resolveHash, lazyViewFor, sidebarGroupFor, settingsCategoriesFor } from './router.svelte.js';
import { LiveEvents, refreshScopeFor } from './events.svelte.js';
import { buildRequestedKeys, mediaRequestKey } from './discovery.svelte.js';

describe('workspace profile', () => {
  it('maps older stack modes and falls back from split module flags to the combined one', () => {
    const p = normalizeWorkspaceSettings({ stack_mode: 'companion', module_sports_creators: true, download_mode: 'torrent' });
    expect(p.stack_mode).toBe('apps_only');
    expect(p.module_queue_guard).toBe(false);
    expect(p.module_sports && p.module_creators).toBe(true);
    expect(p.torrents_enabled).toBe(true);
    expect(p.usenet_enabled).toBe(false);
    expect(p.downloader_mode).toBe('external');
    expect(normalizeWorkspaceSettings({ requests_for_members: true }).hosting_mode).toBe('household');
  });

  it('hides pages for modules that are switched off', () => {
    const p = normalizeWorkspaceSettings({ stack_mode: 'apps_only', module_requests: false, module_web_player: false });
    const hidden = computeHiddenRoutes(p, 'owner');
    for (const r of ['requests-discover', 'media-collection', 'config-indexers', 'media-player', 'guard-seeding']) {
      expect(hidden.has(r), r).toBe(true);
    }
    expect(hidden.has('config-migration')).toBe(false);
    expect(computeHiddenRoutes(normalizeWorkspaceSettings({}), 'owner').has('media-player')).toBe(false);
    const owner = computeHiddenRoutes(normalizeWorkspaceSettings({}), 'owner');
    expect(owner.has('requests-queue')).toBe(true);
    expect(computeHiddenRoutes(normalizeWorkspaceSettings({}), 'member').has('requests-queue')).toBe(false);
  });

  it('keeps the import from other apps reachable when Vibarr runs on its own', () => {
    const solo = normalizeWorkspaceSettings({ stack_mode: 'vibarr' });
    expect(computeHiddenRoutes(solo, 'owner').has('config-migration')).toBe(false);
    expect(settingsCategoriesFor(solo).sources.some((i) => i.route === 'config-migration')).toBe(true);
  });

  it('hides media routes cleanly for movies-only, tv-only, and none (watch/iptv-only) scopes', () => {
    const mov = normalizeWorkspaceSettings({ media_scope: 'movies' });
    expect(computeHiddenRoutes(mov, 'owner').has('requests-tv')).toBe(true);
    expect(computeHiddenRoutes(mov, 'owner').has('media-tv')).toBe(true);
    expect(computeHiddenRoutes(mov, 'owner').has('requests-movies')).toBe(false);

    const tv = normalizeWorkspaceSettings({ media_scope: 'tv' });
    expect(computeHiddenRoutes(tv, 'owner').has('requests-movies')).toBe(true);
    expect(computeHiddenRoutes(tv, 'owner').has('requests-tv')).toBe(false);

    const none = normalizeWorkspaceSettings({ media_scope: 'none', module_web_player: true, module_iptv: true });
    const hNone = computeHiddenRoutes(none, 'owner');
    for (const r of ['requests-discover', 'media-collection', 'media-queue', 'config-indexers', 'config-clients']) {
      expect(hNone.has(r), r).toBe(true);
    }
    expect(hNone.has('media-player')).toBe(false);
    expect(hNone.has('media-iptv')).toBe(false);
    expect(hNone.has('config-folders')).toBe(false);
    expect(setupActionFor({ role: 'owner', profile: none })).toBeNull();
  });

  it('asks owners to finish setup before titles can be added', () => {
    const profile = normalizeWorkspaceSettings({});
    expect(setupActionFor({ role: 'member', profile })).toBeNull();
    expect(setupActionFor({ role: 'owner', profile })?.route).toBe('config-indexers');
    expect(setupActionFor({ role: 'owner', profile, indexers: [{}] })?.label).toBe('Add Usenet Provider');
    expect(setupActionFor({ role: 'owner', profile, indexers: [{}], downloadClients: [{}] })).toBeNull();
  });
});

describe('hash routing', () => {
  const ctx = { role: 'owner', hiddenRoutes: new Set(['media-player']), profileLoaded: true };

  it('rewrites legacy routes and keeps query parameters', () => {
    expect(resolveHash('#media-roots?x=1', ctx)).toEqual({ joinCode: '', route: 'config-folders', params: { x: '1' }, replaceHash: '#config-folders?x=1' });
    expect(resolveHash('#join/AB%20C?z', ctx)).toEqual({ joinCode: 'AB C' });
    expect(resolveHash('', ctx)).toMatchObject({ route: 'home', replaceHash: null });
  });

  it('sends members away from owner pages and everyone away from hidden ones once settings are known', () => {
    expect(resolveHash('#system-logs', { ...ctx, role: 'member' })).toMatchObject({ route: 'home' });
    expect(resolveHash('#system-logs', { ...ctx, role: undefined })).toMatchObject({ route: 'system-logs' });
    expect(resolveHash('#media-player?path=a.mkv', ctx)).toMatchObject({ route: 'home', replaceHash: '#home' });
    expect(resolveHash('#media-player', { ...ctx, profileLoaded: false })).toMatchObject({ route: 'media-player' });
  });

  it('picks the on-demand bundle and sidebar group for a page', () => {
    expect(lazyViewFor('media-player')).toBe('player');
    expect(lazyViewFor('media-iptv')).toBe('iptv');
    expect(lazyViewFor('system-doctor')).toBe('tools');
    expect(lazyViewFor('media-collection')).toBeNull();
    expect(lazyViewFor('config-vpn')).toBe('settings');
    const p = normalizeWorkspaceSettings({ module_web_player: true, module_iptv: true });
    expect(sidebarGroupFor('media-player', p)).toEqual({ group: '', subGroup: '' });
    expect(sidebarGroupFor('media-iptv', p)).toEqual({ group: '', subGroup: '' });
    expect(sidebarGroupFor('requests-global-blacklist', p)).toEqual({ group: 'requests', subGroup: 'blacklist' });
    expect(sidebarGroupFor('media-history', p)).toEqual({ group: 'settings', subGroup: '' });
    expect(settingsCategoriesFor(p).maintenance.map((t) => t.route)).toContain('media-history');
    expect(sidebarGroupFor('media-logs', p)).toEqual({ group: 'activity', subGroup: '' });
    expect(sidebarGroupFor('config-clients', p)).toEqual({ group: 'settings', subGroup: '' });
  });
});

describe('live events', () => {
  it('refreshes downloads and library only for the events that change them', () => {
    expect(refreshScopeFor('download.imported')).toBe('downloads');
    expect(refreshScopeFor('tv.synced')).toBe('library');
    expect(refreshScopeFor('job.queued')).toBeNull();
  });

  it('keeps the newest events and asks for one refresh per burst', () => {
    vi.useFakeTimers();
    try {
      let handler;
      const unsubscribe = vi.fn();
      const stream = new LiveEvents({ subscribe: (_types, fn) => { handler = fn; return unsubscribe; }, close: () => {}, debounceMs: 600 });
      const refreshes = [];
      stream.connect((scopes) => refreshes.push([...scopes].sort()));
      const send = (data) => handler({ type: 'message', data: JSON.stringify(data) });
      send({ id: 1, type: 'download.grabbed' });
      send({ id: 2, type: 'movie.synced' });
      send({ type: 'download.progress' });
      send({ id: 3, type: 'job.queued' });
      expect(stream.items.map((e) => e.id)).toEqual([3, 2, 1]);
      vi.advanceTimersByTime(599);
      expect(refreshes).toEqual([]);
      vi.advanceTimersByTime(1);
      expect(refreshes).toEqual([['downloads', 'library']]);
      for (let i = 10; i < 50; i++) send({ id: i, type: 'job.queued' });
      expect(stream.items).toHaveLength(30);
      stream.disconnect();
      expect(unsubscribe).toHaveBeenCalledOnce();
    } finally {
      vi.useRealTimers();
    }
  });
});

describe('requested titles', () => {
  it('combines the request list, feed marks and optimistic marks', () => {
    expect(mediaRequestKey({ tmdb_id: 5, media_type: 'tv' })).toBe('tv:5');
    expect(mediaRequestKey({ tmdb_id: 0 })).toBe('');
    const keys = buildRequestedKeys(
      [{ tmdb_id: 1, media_type: 'movie', status: 'approved' }, { tmdb_id: 2, media_type: 'movie', status: 'declined' }],
      [[{ tmdb_id: 3, media_type: 'tv', request_status: 'pending' }, { tmdb_id: 1, media_type: 'movie', request_status: 'pending' }]],
      { 'movie:9': 'pending' },
    );
    expect(keys).toEqual({ 'movie:1': 'approved', 'tv:3': 'pending', 'movie:9': 'pending' });
  });
});
