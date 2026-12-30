import { describe, it, expect } from 'vitest';
import { Connection, PROBE_DELAYS_MS, REFRESH_GAP_MS, entryScriptOf, isOwnApiPath } from './connection.svelte.js';

function harness({ hidden = false, signedIn = true, entry = 'assets/index-old.js', clock = null } = {}) {
  const timers = [];
  const calls = [];
  const env = { up: false, proxySignIn: false, reloads: 0, hidden, status: { authenticated: true }, index: '<script type="module" src="./assets/index-old.js"></script>' };
  const conn = new Connection({
    fetch: async (url, init) => {
      calls.push(url);
      if (env.proxySignIn && url.endsWith('/ping') && init?.redirect === 'manual') {
        return { type: 'opaqueredirect', ok: false, status: 0 };
      }
      if (!env.up) throw new TypeError('Failed to fetch');
      if (url.endsWith('/ping')) return new Response('{"status":"ok"}', { status: 200 });
      if (url.endsWith('/auth/status')) return new Response(JSON.stringify(env.status), { status: 200 });
      return new Response(env.index, { status: 200 });
    },
    setTimer: (fn, ms) => {
      const id = { fn, ms };
      timers.push(id);
      return id;
    },
    clearTimer: (id) => {
      const i = timers.indexOf(id);
      if (i >= 0) timers.splice(i, 1);
    },
    isHidden: () => env.hidden,
    isSignedIn: () => signedIn,
    currentEntry: () => entry,
    reload: () => { env.reloads++; },
    ...(clock ? { now: () => clock.t } : {}),
  });
  const fire = async () => {
    const tm = timers.shift();
    tm.fn();
    await new Promise((r) => setTimeout(r, 0));
    return tm.ms;
  };
  return { conn, env, timers, calls, fire };
}

const settle = () => new Promise((r) => setTimeout(r, 0));

describe('connection watch', () => {
  it('backs off between probes while the server is down and recovers once it answers', async () => {
    const clock = { t: 5_000_000 };
    const { conn, env, timers, fire } = harness({ clock });
    let reconnects = 0;
    conn.onReconnect(() => reconnects++);
    conn.noteUnreachable();
    conn.noteUnreachable();
    await settle();
    expect(conn.online).toBe(false);
    expect(timers).toHaveLength(1);
    const waits = [];
    for (let i = 0; i <= PROBE_DELAYS_MS.length; i++) {
      clock.t += timers[0].ms;
      waits.push(await fire());
    }
    expect(waits).toEqual([...PROBE_DELAYS_MS, PROBE_DELAYS_MS[PROBE_DELAYS_MS.length - 1]]);
    env.up = true;
    await fire();
    expect(conn.online).toBe(true);
    expect(conn.recoveries).toBe(1);
    expect(reconnects).toBe(1);
    expect(timers).toHaveLength(0);
  });

  it('reloads screens at most once per gap and keeps the longer waits while the link keeps dropping', async () => {
    const clock = { t: 1_000_000 };
    const { conn, env, timers } = harness({ clock });
    let reconnects = 0;
    conn.onReconnect(() => reconnects++);
    for (let i = 0; i < 5; i++) {
      env.up = false;
      conn.noteUnreachable();
      await settle();
      expect(conn.online).toBe(false);
      clock.t += 3000;
      env.up = true;
      conn.noteResponse(200, '/api/v1/settings');
      await settle();
    }
    expect(reconnects).toBe(1);
    const deferred = timers.find((tm) => tm.ms <= REFRESH_GAP_MS && tm.ms > 0 && !PROBE_DELAYS_MS.includes(tm.ms));
    expect(deferred).toBeTruthy();
    env.up = false;
    conn.noteUnreachable();
    await settle();
    const probe = timers[timers.length - 1];
    expect(probe.ms).toBeGreaterThan(PROBE_DELAYS_MS[0]);
  });

  it('stays online when one request is lost but the server still answers', async () => {
    const { conn, env, calls } = harness();
    env.up = true;
    let reconnects = 0;
    conn.onReconnect(() => reconnects++);
    conn.noteUnreachable();
    await settle();
    expect(conn.online).toBe(true);
    expect(reconnects).toBe(0);
    expect(calls).toEqual(['/ping', '/']);
    conn.noteUnreachable();
    await settle();
    expect(calls).toEqual(['/ping', '/', '/ping']);
  });

  it('notices a newer build after a restart too quick to show the reconnect notice', async () => {
    const clock = { t: 7_000_000 };
    const { conn, env } = harness({ clock });
    env.up = true;
    env.index = '<script type="module" crossorigin src="./assets/index-new123.js"></script>';
    conn.noteUnreachable();
    await settle();
    await settle();
    expect(conn.online).toBe(true);
    expect(conn.updateReady).toBe(true);
  });

  it('notices a newer build after an outage of a moment', async () => {
    const clock = { t: 8_000_000 };
    const { conn, env } = harness({ clock });
    conn.noteUnreachable();
    await settle();
    expect(conn.online).toBe(false);
    clock.t += 300;
    env.up = true;
    env.index = '<script type="module" crossorigin src="./assets/index-new123.js"></script>';
    conn.noteResponse(200, '/api/v1/downloads/live');
    await settle();
    await settle();
    expect(conn.updateReady).toBe(true);
  });

  it('does not reload screens after an outage of a moment', async () => {
    const clock = { t: 9_000_000 };
    const { conn, env } = harness({ clock });
    let reconnects = 0;
    conn.onReconnect(() => reconnects++);
    conn.noteUnreachable();
    await settle();
    expect(conn.online).toBe(false);
    clock.t += 300;
    env.up = true;
    conn.noteResponse(200, '/api/v1/downloads/live');
    await settle();
    expect(conn.online).toBe(true);
    expect(reconnects).toBe(0);
  });

  it('opens the sign-in page of a proxy on "Try now" once its session expired', async () => {
    const { conn, env } = harness();
    env.proxySignIn = true;
    conn.noteUnreachable();
    await settle();
    expect(conn.proxySignIn).toBe(true);
    conn.networkBack();
    await settle();
    expect(env.reloads).toBe(0);
    conn.retryNow();
    await settle();
    expect(env.reloads).toBe(1);
  });

  it('keeps the page on "Try now" when the server is down or the proxy lets requests through again', async () => {
    const { conn, env } = harness();
    conn.noteUnreachable();
    await settle();
    conn.retryNow();
    await settle();
    expect(conn.online).toBe(false);
    expect(conn.proxySignIn).toBe(false);
    env.proxySignIn = true;
    conn.networkBack();
    await settle();
    expect(conn.proxySignIn).toBe(true);
    env.proxySignIn = false;
    env.up = true;
    conn.retryNow();
    await settle();
    expect(conn.online).toBe(true);
    expect(conn.proxySignIn).toBe(false);
    expect(env.reloads).toBe(0);
  });

  it('does not probe from a hidden tab and probes at once when it is shown again', async () => {
    const { conn, env, timers, calls } = harness({ hidden: true });
    conn.noteUnreachable();
    await settle();
    expect(conn.online).toBe(false);
    expect(timers).toHaveLength(0);
    env.up = true;
    env.hidden = false;
    conn.wake();
    await settle();
    expect(calls.slice(0, 2)).toEqual(['/ping', '/ping']);
    expect(conn.online).toBe(true);
  });

  it('treats a gateway error page as unreachable but not a JSON error from Vibarr itself', async () => {
    const { conn } = harness();
    conn.noteResponse(502, '/api/v1/discover/trending', 'application/json');
    await settle();
    expect(conn.online).toBe(true);
    conn.noteResponse(502, '/api/v1/movies', 'text/html');
    await settle();
    expect(conn.online).toBe(false);
  });

  it('asks the server whether the session ended after a 401, but not after a wrong password', async () => {
    const { conn, env, calls } = harness();
    env.up = true;
    env.status = { authenticated: false, setup_required: false };
    conn.noteResponse(401, '/api/v1/auth/login');
    await settle();
    expect(calls).toHaveLength(0);
    expect(conn.signedOut).toBe(false);
    conn.noteResponse(401, '/api/v1/settings');
    await settle();
    await settle();
    expect(calls).toEqual(['/api/v1/auth/status']);
    expect(conn.signedOut).toBe(true);
  });

  it('does not report a lost session for a signed-out visitor', async () => {
    const { conn, env, calls } = harness({ signedIn: false });
    env.up = true;
    conn.noteResponse(401, '/api/v1/settings');
    await settle();
    expect(calls).toHaveLength(0);
    expect(conn.signedOut).toBe(false);
  });

  it('flags a newer build when the served page names another entry bundle', async () => {
    const { conn, env } = harness();
    env.up = true;
    expect(await conn.checkForUpdate()).toBe(false);
    env.index = '<script type="module" crossorigin src="./assets/index-new123.js"></script>';
    expect(await conn.checkForUpdate()).toBe(true);
    expect(conn.updateReady).toBe(true);
  });
});

describe('connection helpers', () => {
  it('finds the entry bundle in the served page', () => {
    expect(entryScriptOf('<script type="module" crossorigin src="./assets/index-AbC_12.js"></script>')).toBe('assets/index-AbC_12.js');
    expect(entryScriptOf('<script src="/vibarr/assets/index-x.js"></script>')).toBe('assets/index-x.js');
    expect(entryScriptOf('<html></html>')).toBe('');
  });

  it('recognises calls to the app server, also under a sub-path', () => {
    expect(isOwnApiPath('/api/v1/movies')).toBe(true);
    expect(isOwnApiPath('/vibarr/api/v1/movies')).toBe(true);
    expect(isOwnApiPath('/ping')).toBe(true);
    expect(isOwnApiPath('/assets/index-a.js')).toBe(false);
    expect(isOwnApiPath('/logo/32.png')).toBe(false);
  });
});
