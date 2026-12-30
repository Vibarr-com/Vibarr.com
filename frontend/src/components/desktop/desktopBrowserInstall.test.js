import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import { describe, expect, it, vi } from 'vitest';

const source = readFileSync(fileURLToPath(new URL('./DesktopSystemSettingsModal.svelte', import.meta.url)), 'utf8');

function fn(name) {
  const m = source.match(new RegExp(`\\n  (async )?function ${name}\\([\\s\\S]*?\\n  }\\n`));
  if (!m) throw new Error(`missing ${name}`);
  return m[0];
}

function harness(fetch) {
  const body = `
    let browserLoading = false, browserErr = 'Earlier message', browserNotice = 'Installing', installPollBusy = false;
    let browserRuntime = { state: 'downloading', percent: 2 }, browserBuiltinReady = false, browserDataDir = '';
    let browserProfileBytes = 0, browserInstalled = false;
    const t = (s) => s;
    ${fn('loadBrowserConfig')}
    ${fn('pollInstall').replaceAll('browserInstalling', "['downloading', 'extracting'].includes(browserRuntime.state)")}
    return { pollInstall, state: () => ({ browserLoading, browserErr, browserNotice, browserRuntime, browserBuiltinReady }) };
  `;
  return new Function('fetch', body)(fetch);
}
const answer = (body) => async () => ({ ok: true, json: async () => body });

describe('installing the browser from System Settings', () => {
  it('follows the install until the browser is ready', async () => {
    const fetch = vi.fn()
      .mockImplementationOnce(answer({ runtime: { state: 'extracting', percent: 85 } }))
      .mockImplementationOnce(answer({ runtime: { state: 'ready', percent: 100 }, builtin_ready: true }));
    const h = harness(fetch);
    await h.pollInstall();
    expect(h.state().browserRuntime.percent).toBe(85);
    expect(h.state().browserErr).toBe('Earlier message');
    await h.pollInstall();
    expect(h.state().browserBuiltinReady).toBe(true);
    expect(h.state().browserNotice).toMatch(/installed and ready/);
  });

  it('shows why an install failed', async () => {
    const h = harness(answer({ runtime: { state: 'error', detail: 'Disk full.' } }));
    await h.pollInstall();
    expect(h.state().browserErr).toBe('Disk full.');
    expect(h.state().browserNotice).toBe('');
  });

  it('polls only while open and installing, with the button off', () => {
    expect(source).toMatch(/if \(!open \|\| !browserInstalling\) return;\s*const timer = setInterval\(pollInstall, 1000\);\s*return \(\) => clearInterval\(timer\);/);
    expect(source).toContain('disabled={browserLoading || browserInstalling} onclick={installBrowserFromSettings}');
  });
});
