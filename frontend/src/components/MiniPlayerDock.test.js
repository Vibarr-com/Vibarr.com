import { describe, it, expect } from 'vitest';
import { render } from 'svelte/server';
import MiniPlayerDock, { dockSource, entersFullPlayer } from './MiniPlayerDock.svelte';
import { miniPlayer } from '../lib/stores/miniPlayer.svelte.js';

describe('floating player when the page changes', () => {
  it('stays docked while the watch page that docked it is still open', () => {
    expect(entersFullPlayer('media-player', 'media-player')).toBe(false);
  });

  it('stays docked on the page the watch page hands over to', () => {
    expect(entersFullPlayer('media-player', 'home')).toBe(false);
    expect(entersFullPlayer('home', 'discover')).toBe(false);
  });

  it('closes when the watch page is opened from another page', () => {
    expect(entersFullPlayer('home', 'media-player')).toBe(true);
  });
});

describe('floating player on the page', () => {
  it('waits while the watch page is open and shows on the next page', () => {
    miniPlayer.dock({ streamUrl: '/api/v1/player/stream?path=a.mp4', title: 'Night Train' });
    expect(render(MiniPlayerDock, { props: { route: 'media-player' } }).body).not.toContain('Night Train');
    expect(render(MiniPlayerDock, { props: { route: 'home' } }).body).toContain('Night Train');
    miniPlayer.close();
  });
});

describe('what the floating player loads', () => {
  const file = { relPath: 'Films/A & B.mkv', rootId: 'r2' };

  it('keeps a file that plays as it is, with its own clock', () => {
    const streamUrl = '/api/v1/player/stream?path=a.mp4';
    expect(dockSource({ ...file, streamUrl }, 600.7, false)).toEqual({ url: streamUrl, startSec: 0, live: false, hls: false });
  });

  it('starts a converted stream again at the same spot with the same quality', () => {
    const streamUrl = '/vibarr/api/v1/player/transcode?path=a.mkv&quality=720p&start=300&force=1';
    const next = dockSource({ ...file, streamUrl }, 600.7, false);
    expect(next).toMatchObject({ startSec: 600, live: true, hls: false });
    expect(Object.fromEntries(new URLSearchParams(next.url.split('?')[1]))).toEqual({ path: 'a.mkv', quality: '720p', force: '1', root_id: 'r2', start: '600' });
  });

  it('does not reuse a stream session the watch page has ended', () => {
    const streamUrl = '/api/v1/player/hls/abc123/index.m3u8';
    const next = dockSource({ ...file, streamUrl }, 42, false);
    expect(next.url).not.toContain('abc123');
    expect(new URLSearchParams(next.url.split('?')[1]).get('path')).toBe(file.relPath);
    expect(dockSource({ ...file, streamUrl }, 42, true)).toEqual({ url: '', startSec: 42, live: true, hls: true });
  });
});
