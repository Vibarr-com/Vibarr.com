import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import { describe, expect, it, vi } from 'vitest';

const source = readFileSync(fileURLToPath(new URL('./DesktopSystemSettingsModal.svelte', import.meta.url)), 'utf8');

function fn(name) {
  const m = source.match(new RegExp(`\\n  (async )?function ${name}\\([\\s\\S]*?\\n  }\\n`));
  if (!m) throw new Error(`missing ${name}`);
  return m[0];
}

// Runs the window's own switch code against a stand-in session.
function harness({ fetch, installing = false, onNotice = () => {} }) {
  const calls = { switched: 0, closed: 0 };
  const session = { profile: { ui_shell_mode: 'desktop' } };
  const body = `
    let browserErr = '', browserNotice = '', browserClearing = false, browserInstalled = true, browserProfileBytes = 0;
    let browserBuiltinReady = true, removeBrowserOnSwitch = true, confirmSwitchClassic = true, clearAfterSwitch = false;
    let browserRuntime = { state: installing ? 'downloading' : 'ready' }, browserInstalling = installing;
    const t = (s) => s, onClose = () => { calls.closed += 1; }, onSwitchToClassic = () => { calls.switched += 1; };
    ${fn('clearBrowserData')}${fn('executeSwitchClassic')}${fn('forgetClearAfterSwitch')}${fn('finishSwitchClear')}
    return { executeSwitchClassic, forgetClearAfterSwitch, finishSwitchClear, err: () => browserErr, confirming: () => confirmSwitchClassic };
  `;
  const h = new Function('calls', 'session', 'installing', 'onNotice', 'fetch', 'window', 'CustomEvent', body)(
    calls, session, installing, onNotice, fetch, { dispatchEvent() {} }, class {},
  );
  return { ...h, calls, session };
}

const okFetch = () => vi.fn(async () => ({ ok: true, json: async () => ({}) }));
const outside = { target: { closest: () => null } };
const inQuestion = { target: { closest: (sel) => (sel === '.dt-switch-card' ? {} : null) } };

describe('switching to Classic with the browser data box ticked', () => {
  it('keeps the browser data until Classic is saved, then removes it', async () => {
    const fetch = okFetch();
    const h = harness({ fetch });
    await h.executeSwitchClassic();
    expect(h.calls.switched).toBe(1);
    expect(fetch).not.toHaveBeenCalled();

    h.forgetClearAfterSwitch(inQuestion);
    h.session.profile.ui_shell_mode = 'classic';
    await h.finishSwitchClear();
    expect(fetch).toHaveBeenCalledTimes(1);
    expect(JSON.parse(fetch.mock.calls[0][1].body)).toEqual({ mode: 'all' });
  });

  it('reads the saved layout after the window is gone, when the new value is visible', async () => {
    const fetch = okFetch();
    const h = harness({ fetch });
    await h.executeSwitchClassic();
    const done = h.finishSwitchClear();
    h.session.profile.ui_shell_mode = 'classic';
    await done;
    expect(fetch).toHaveBeenCalledTimes(1);
  });

  it('keeps the browser data when the window goes away without switching', async () => {
    const fetch = okFetch();
    const h = harness({ fetch });
    await h.executeSwitchClassic();
    await h.finishSwitchClear();
    expect(fetch).not.toHaveBeenCalled();
  });

  it('forgets the request once the owner cancels and carries on', async () => {
    const fetch = okFetch();
    const h = harness({ fetch });
    await h.executeSwitchClassic();
    h.forgetClearAfterSwitch(outside);
    h.session.profile.ui_shell_mode = 'classic';
    await h.finishSwitchClear();
    expect(fetch).not.toHaveBeenCalled();
  });

  it('says why it cannot go ahead while the browser is installing', async () => {
    const fetch = okFetch();
    const h = harness({ fetch, installing: true });
    await h.executeSwitchClassic();
    expect(h.err()).toMatch(/install to finish/);
    expect(h.confirming()).toBe(true);
    expect(h.calls.switched).toBe(0);
    const box = source.slice(source.indexOf('class="dss-confirm-box"'), source.indexOf("t('Confirm Switch to Classic')"));
    expect(box).toContain('{browserErr}');
  });

  it('reports a failed removal after the switch', async () => {
    const onNotice = vi.fn();
    const h = harness({ fetch: vi.fn(async () => ({ ok: false, json: async () => ({ detail: 'Busy.' }) })), onNotice });
    await h.executeSwitchClassic();
    h.session.profile.ui_shell_mode = 'classic';
    await h.finishSwitchClear();
    expect(onNotice).toHaveBeenCalledWith('Busy.');
  });
});
