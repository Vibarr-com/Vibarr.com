import { describe, it, expect, afterEach, vi } from 'vitest';
import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import { render } from 'svelte/server';
import IptvPlayerOverlay from './IptvPlayerOverlay.svelte';

function openAt(base, pathname) {
  vi.stubGlobal('window', { __VIBARR_BASE__: base, location: { pathname }, removeEventListener() {} });
  vi.stubGlobal('document', { removeEventListener() {} });
}

function playerLogo(logo) {
  const { body } = render(IptvPlayerOverlay, {
    props: { channel: { id: 7, name: 'News', logo_url: logo }, streamURL: '' },
  });
  return body.match(/<img[^>]*src="([^"]*)"/)?.[1];
}

describe('Live TV channel logos on a subpath install', () => {
  afterEach(() => vi.unstubAllGlobals());

  it('asks for a relayed logo under the subpath and leaves a provider address alone', () => {
    openAt('/vibarr', '/vibarr/live-tv');
    expect(playerLogo('/api/v1/player/iptv/logo/7')).toBe('/vibarr/api/v1/player/iptv/logo/7');
    expect(playerLogo('https://logos.example/7.png')).toBe('https://logos.example/7.png');
  });

  it('keeps the plain address when there is no subpath', () => {
    openAt('', '/live-tv');
    expect(playerLogo('/api/v1/player/iptv/logo/7')).toBe('/api/v1/player/iptv/logo/7');
  });

  it('sends every logo in the channel list and the guide through the same helper', () => {
    const panel = readFileSync(fileURLToPath(new URL('../IptvPanel.svelte', import.meta.url)), 'utf8');
    const sources = [...panel.matchAll(/<img src=\{([^}]*logo_url[^}]*)\}/g)].map((m) => m[1]);
    expect(sources).toEqual(['apiUrl(c.logo_url)', 'apiUrl(gc.logo_url)']);
  });
});
