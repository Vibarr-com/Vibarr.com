import { describe, it, expect, vi } from 'vitest';
import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';

const source = readFileSync(fileURLToPath(new URL('./VpnSettings.svelte', import.meta.url)), 'utf8');

const PRESETS = [
  { id: 'protonvpn', port_forward: 'auto', region_var: 'SERVER_COUNTRIES' },
  { id: 'airvpn', port_forward: 'static', region_var: 'SERVER_COUNTRIES' },
  { id: 'mullvad', port_forward: 'none', region_var: 'SERVER_COUNTRIES' },
];

// Runs the page's own script with one provider picked and returns what each save sends.
async function savedBodies(provider, vpnPresets = PRESETS) {
  const bodies = [];
  const mounted = [];
  const deps = {
    $state: (v) => v,
    $derived: (v) => v,
    $props: () => ({ vpnPresets, onNotice: () => {} }),
    onMount: (fn) => mounted.push(fn),
    onDestroy: () => {},
    registerUnsaved: () => () => {},
    fetch: vi.fn(async (url, opts) => {
      if (url.endsWith('/presets')) return { ok: false };
      if (opts?.method === 'PATCH') bodies.push(JSON.parse(opts.body));
      return { ok: true, json: async () => ({ provider, port_forwarding: true }) };
    }),
  };
  const script = source.match(/<script>([\s\S]*?)<\/script>/)[1]
    .replace(/^\s*import .*$/gm, '')
    .replace("$state('protonvpn')", `$state('${provider}')`);
  const page = new Function(...Object.keys(deps), `${script}
    return { savePolicy: saveVpnConfig, saveProfile: saveVpnProviderProfile };`)(...Object.values(deps));
  for (const fn of mounted) fn();
  await new Promise((r) => setTimeout(r, 0));
  await page.savePolicy();
  await page.saveProfile();
  expect(bodies.map((b) => b.provider)).toEqual([provider, provider]);
  return bodies;
}

describe('VPN settings', () => {
  it.each(['protonvpn', 'mullvad'])('saves no static port for %s, which never shows that field', async (provider) => {
    const bodies = await savedBodies(provider);
    expect(bodies.map((b) => b.static_forwarded_port)).toEqual([0, 0]);
  });

  it('saves the port shown for a provider with a static port', async () => {
    const bodies = await savedBodies('airvpn');
    expect(bodies.map((b) => b.static_forwarded_port)).toEqual([51413, 51413]);
  });

  it('leaves the saved port alone when the provider list did not load', async () => {
    const bodies = await savedBodies('airvpn', []);
    for (const body of bodies) expect(body).not.toHaveProperty('static_forwarded_port');
  });
});

describe('quick country and region buttons', () => {
  const nord = { id: 'nordvpn', region_var: 'SERVER_COUNTRIES', default_region: 'Netherlands', quick_regions: ['Netherlands', 'United Kingdom'] };
  const mullvad = { id: 'mullvad', region_var: 'SERVER_COUNTRIES', default_region: 'Sweden', quick_regions: ['Netherlands', 'Sweden', 'UK'] };

  const pia = { id: 'pia', region_var: 'SERVER_REGIONS', default_region: 'Netherlands', quick_regions: ['Netherlands', 'SE Stockholm'] };

  // Picks each of `next` in turn while `country` is in the box, and returns what the box holds then.
  function switchProvider(next, country) {
    const script = source.match(/<script>([\s\S]*?)<\/script>/)[1];
    const start = script.indexOf('function regionFor');
    const fns = start < 0 ? script.slice(script.indexOf('function selectVpnProvider')) : script.slice(start);
    const body = fns.slice(0, fns.indexOf('async function loadVpnConfig'));
    return new Function('presets', 'next', 'vpnCountries', `
      let selectedVpn, composeResult, composeError, vpnProto, vpnPortForward, vpnRegions = '';
      ${body}
      next.forEach(selectVpnProvider);
      return vpnCountries;`)([nord, mullvad, pia], next, country);
  }

  it('come from the provider, never from one list for all', () => {
    expect(source).not.toMatch(/VPN_QUICK_COUNTRIES/);
    expect(source.match(/\{#each vpnQuickRegions as/g)).toHaveLength(2);
  });

  it('do not carry a name over to a provider that does not know it', () => {
    expect(switchProvider([mullvad], 'United Kingdom')).toBe('Sweden');
    expect(switchProvider([mullvad], 'Netherlands')).toBe('Netherlands');
    expect(switchProvider([mullvad], '')).toBe('Sweden');
  });

  it('do not carry it past a provider that uses regions instead of countries', () => {
    expect(switchProvider([pia, nord], 'UK')).toBe('Netherlands');
  });

  it('leave a typed name alone', () => {
    expect(switchProvider([mullvad], 'Norway,Finland')).toBe('Norway,Finland');
  });
});
