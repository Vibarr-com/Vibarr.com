import { describe, it, expect } from 'vitest';
import { resolveHash } from './router.svelte.js';

const ctx = { role: 'owner', hiddenRoutes: new Set(), profileLoaded: true };

describe('old settings links', () => {
  it('open Downloads settings for downloaders and VPN', () => {
    expect(resolveHash('#config-clients', ctx)).toEqual({ joinCode: '', route: 'media-queue', params: { tab: 'settings' }, replaceHash: '#media-queue?tab=settings' });
    expect(resolveHash('#media-clients', ctx)).toMatchObject({ route: 'media-queue', params: { tab: 'settings' } });
    expect(resolveHash('#config-vpn', ctx)).toMatchObject({ route: 'media-queue', params: { tab: 'settings', sub: 'vpn' }, replaceHash: '#media-queue?tab=settings&sub=vpn' });
    expect(resolveHash('#system-vpn', ctx)).toMatchObject({ route: 'media-queue', params: { sub: 'vpn' } });
  });

  it('send the alerts page to Notifications when torrents are off', () => {
    expect(resolveHash('#config-vpn', { ...ctx, torrentsEnabled: false })).toMatchObject({ route: 'requests-notifications', replaceHash: '#requests-notifications' });
  });

  it('keep extra query values and the owner-only rule', () => {
    expect(resolveHash('#config-clients?x=1', ctx)).toMatchObject({ params: { tab: 'settings', x: '1' }, replaceHash: '#media-queue?tab=settings&x=1' });
    expect(resolveHash('#config-clients', { ...ctx, role: 'member' })).toMatchObject({ route: 'home' });
    expect(resolveHash('#config-vpn', { ...ctx, role: 'kid' })).toMatchObject({ route: 'home' });
    expect(resolveHash('#media-iptv?tab=settings', ctx)).toMatchObject({ route: 'media-iptv', params: { tab: 'settings' }, replaceHash: null });
    expect(resolveHash('#media-player?tab=settings', ctx)).toMatchObject({ route: 'media-player', params: { tab: 'settings' }, replaceHash: null });
  });
});
