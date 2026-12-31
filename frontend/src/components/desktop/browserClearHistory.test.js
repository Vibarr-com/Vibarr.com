import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import { describe, expect, it, vi } from 'vitest';

const source = readFileSync(fileURLToPath(new URL('./DesktopBrowserWindow.svelte', import.meta.url)), 'utf8');

function fn(name) {
  const m = source.match(new RegExp(`\\n  (async )?function ${name}\\([\\s\\S]*?\\n  }\\n`));
  if (!m) throw new Error(`missing ${name}`);
  return m[0];
}

// Runs the window's own connection and clear-history code against a fake socket.
function harness(answer = true) {
  const body = `
    let ws = null, closingWS = false, wsConnected = false, wsConnecting = false, hasFirstFrame = true;
    let alive = true, open = true, builtinReady = true, clearing = false, errMsg = '', statusMsg = '', requiresPasswordSession = false;
    let canvasEl = null, addressFocused = false, addressInput = '', pageUrl = '', pageTitle = '', canBack = false, canForward = false;
    const asked = [], confirm = (m) => { asked.push(m); return ANSWER; };
    const t = (s) => s, onNotice = () => {}, sendResizeNow = () => {}, loadBrowserStatus = async () => connectWS(), apiUrl = (p) => p;
    ${fn('disconnectWS')}${fn('connectWS')}${fn('clearHistory')}${fn('reloadAfterClear')}
    return { connectWS, clearHistory, reloadAfterClear, state: () => ({ errMsg, statusMsg, ws, asked }) };
  `.replace('ANSWER', String(answer));
  return new Function('window', 'WebSocket', 'fetch', 'setTimeout', body);
}

describe('clearing history in the browser window', () => {
  it('reconnects and shows the success message when the server ends the session', async () => {
    const sockets = [];
    class FakeSocket {
      constructor() { sockets.push(this); }
      close() { this.closed = true; }
    }
    const fetchMock = vi.fn(async () => {
      // The server stops the running browser, which drops the open socket.
      sockets[0].onclose?.();
      return { ok: true, json: async () => ({}) };
    });
    const win = { location: { protocol: 'http:', host: 'localhost' } };
    const h = harness()(win, FakeSocket, fetchMock, () => 0);
    h.connectWS();
    expect(sockets.length).toBe(1);

    await h.clearHistory();

    expect(fetchMock).toHaveBeenCalledTimes(1);
    expect(h.state().errMsg).toBe('');
    expect(h.state().statusMsg).not.toBe('');
    expect(sockets.length).toBe(2);
    expect(h.state().ws).toBe(sockets[1]);
  });

  it('asks first, says that sign-ins are lost, and does nothing on No', async () => {
    const fetchMock = vi.fn(async () => ({ ok: true }));
    class FakeSocket { close() { this.closed = true; } }
    const h = harness(false)({ location: { protocol: 'http:', host: 'localhost' } }, FakeSocket, fetchMock, () => 0);
    h.connectWS();
    const socket = h.state().ws;

    await h.clearHistory();

    expect(h.state().asked).toHaveLength(1);
    expect(h.state().asked[0]).toContain('sign you out of websites');
    expect(fetchMock).not.toHaveBeenCalled();
    expect(h.state().ws).toBe(socket);
    expect(socket.closed).toBeUndefined();
  });

  it('reconnects when the history is cleared from System Settings', async () => {
    const sockets = [];
    class FakeSocket {
      constructor() { sockets.push(this); }
      close() {}
    }
    const win = { location: { protocol: 'http:', host: 'localhost' } };
    const h = harness()(win, FakeSocket, vi.fn(), () => 0);
    h.connectWS();
    sockets[0].onclose();
    expect(h.state().errMsg).not.toBe('');

    await h.reloadAfterClear();

    expect(h.state().errMsg).toBe('');
    expect(h.state().ws).toBe(sockets[1]);
    const settings = readFileSync(fileURLToPath(new URL('./DesktopSystemSettingsModal.svelte', import.meta.url)), 'utf8');
    expect(settings).toContain("new CustomEvent('vibarr:browser-cleared')");
    expect(source).toContain("addEventListener('vibarr:browser-cleared', reloadAfterClear)");
  });
});
