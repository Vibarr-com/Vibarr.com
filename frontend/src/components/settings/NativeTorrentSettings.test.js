import { describe, it, expect, vi } from 'vitest';
import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import { mergeUntouched } from '../appshell/formSync.js';

const source = readFileSync(fileURLToPath(new URL('./NativeTorrentSettings.svelte', import.meta.url)), 'utf8');
const script = source.match(/<script>([\s\S]*?)<\/script>/)[1];
const template = source.slice(source.indexOf('</script>'));

// Runs the row's remove handler against a fake server and a fake confirmation dialog.
function openList(answer = true) {
  const prompts = [];
  const fetch = vi.fn(async () => ({ ok: true, json: async () => ({}) }));
  const body = script.slice(script.indexOf('async function removeTorrent'));
  const fn = body.slice(0, body.indexOf('\n  }\n') + 5);
  const remove = new Function('fetch', 't', 'confirmAction', 'onNotice', 'onRefresh', 'loadState', `
    let busyHashes = {}; let error = '';
    ${fn}
    return removeTorrent;`)(
    fetch, (s) => s, async (o) => { prompts.push(o); return answer; }, () => {}, async () => {}, async () => {},
  );
  return { remove, fetch, prompts };
}

const row = { info_hash: 'abc123', title: 'Big Buck Bunny' };

describe('built-in BitTorrent list', () => {
  it('offers a remove button on each row that keeps the downloaded files', () => {
    expect(template).toMatch(/onclick=\{\(\) => removeTorrent\(item, false\)\}/);
    expect(template).toMatch(/onclick=\{\(\) => removeTorrent\(item, true\)\}/);
  });

  it('removes a torrent without deleting its files once confirmed', async () => {
    const list = openList(true);
    await list.remove(row, false);
    expect(list.prompts).toHaveLength(1);
    expect(list.fetch).toHaveBeenCalledWith('/api/v1/downloads/torrent/abc123?delete_files=0', { method: 'DELETE' });
  });

  it('asks in the app before deleting files and does nothing when declined', async () => {
    const list = openList(false);
    await list.remove(row, true);
    expect(list.prompts).toHaveLength(1);
    expect(list.fetch).not.toHaveBeenCalled();
    expect(script).not.toMatch(/[^A-Za-z]confirm\(/);
  });
});

// Runs the page's own save function against a fake server that has the VPN requirement saved as `savedVPN`.
function openSettings({ savedVPN, formVPN }) {
  const loadedState = { enabled: false, listen_port: 51413, require_vpn: savedVPN };
  const puts = [];
  const fetch = vi.fn(async (_url, opts) => {
    if (opts?.method !== 'PUT') return { ok: true, json: async () => ({ config: { ...loadedState } }) };
    const body = JSON.parse(opts.body);
    puts.push(body);
    return { ok: true, json: async () => ({ config: { ...loadedState, enabled: body.enabled, require_vpn: body.require_vpn }, vpn: { required: body.require_vpn, ok: false, reason: '' } }) };
  });
  const start = script.indexOf('async function syncBeforeSave');
  const fns = script.slice(start, script.indexOf('function onFilePicked'));
  const page = new Function('fetch', 't', 'mergeUntouched', 'onNotice', 'onRefresh', 'saved', 'formVPN', `
    let loaded = true, saving = false, error = '', dirty = saved.require_vpn !== formVPN, stateSeq = 0;
    let stats = {}, torrents = [], vpn = { required: saved.require_vpn, ok: true, reason: '' };
    let savedConfig = { ...saved }, loadedConfig = { ...saved }, config = { ...saved, require_vpn: formVPN };
    function applyPayload() {}
    ${fns}
    return { saveConfig, state: () => ({ config, vpn, dirty }) };`)(
    fetch, (s) => s, mergeUntouched, () => {}, async () => {}, loadedState, formVPN,
  );
  return { ...page, puts };
}

describe('built-in BitTorrent VPN requirement', () => {
  it('describes the saved protection, not the unsaved switch', () => {
    const banner = template.slice(template.indexOf('<!-- VPN Guard status banner -->'), template.indexOf('<!-- Engine Settings Grid -->'));
    const active = banner.slice(0, banner.indexOf("t('VPN Guard Active')"));
    expect(active).toMatch(/\{#if vpn\.required\}/);
    expect(active).not.toMatch(/\{#if config\.require_vpn\}/);
    expect(banner).toMatch(/config\.require_vpn !== \(vpn\.required && !vpn\.forced\)/);
  });

  it('says the kill switch is the reason instead of claiming an unsaved change', () => {
    const forced = template.indexOf('{#if vpn.forced && !config.require_vpn}');
    const reason = template.indexOf("t('Built-in torrents need the VPN because the VPN kill switch is on.')");
    const unsaved = template.indexOf("t('Your VPN Guard change is not saved yet.')");
    expect(forced).toBeGreaterThan(-1);
    expect(reason).toBeGreaterThan(forced);
    expect(unsaved).toBeGreaterThan(reason);
  });

  it('turns the engine on with the VPN requirement shown on the page', async () => {
    const page = openSettings({ savedVPN: false, formVPN: true });
    expect(await page.saveConfig({ enabled: true }, true)).toBe(true);
    expect(page.puts).toHaveLength(1);
    expect(page.puts[0]).toMatchObject({ enabled: true, require_vpn: true });
    expect(page.state().vpn.required).toBe(true);
    expect(page.state().dirty).toBe(false);
  });

  it('keeps the saved VPN requirement when switching it off was not saved', async () => {
    const page = openSettings({ savedVPN: true, formVPN: false });
    await page.saveConfig({ enabled: true }, true);
    expect(page.puts[0].require_vpn).toBe(true);
    expect(page.state().config.require_vpn).toBe(false);
    expect(page.state().dirty).toBe(true);
  });

  it('leaves the VPN requirement alone when the engine is turned off', async () => {
    const page = openSettings({ savedVPN: false, formVPN: true });
    await page.saveConfig({ enabled: false }, true);
    expect(page.puts[0].require_vpn).toBe(false);
  });
});
