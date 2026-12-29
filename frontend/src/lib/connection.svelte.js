// @ts-check
import { getBasePath } from './base.js';

/** Waits between probes while the server cannot be reached; the last value repeats. */
export const PROBE_DELAYS_MS = [1000, 2000, 3000, 5000, 5000, 10000, 15000, 30000];

/** The server must stay reachable this long before the probe waits start short again. */
export const STABLE_MS = 60000;
/** Screens reload their data at most this often while the connection flaps. */
export const REFRESH_GAP_MS = 30000;
/** A drop shorter than this (one lost request) needs no reload once answers come back. */
export const BLIP_MS = 2000;

/** Sign-in calls answer 401 for a wrong password; that is not a lost session. */
const AUTH_PATHS = /\/api\/v1\/auth\/(login|setup|status|logout|2fa|passkeys|password|join|invite)/;

/** @param {string} path */
export function isOwnApiPath(path) {
  return /^\/(?:[^?#]*\/)?api\/v1\//.test(path) || /^\/(?:[^?#]*\/)?ping(?:$|\?)/.test(path);
}

/**
 * The entry bundle named in an index.html, e.g. "assets/index-AbC123.js".
 *
 * @param {string} html
 */
export function entryScriptOf(html) {
  const m = /<script[^>]+src="[^"]*?(assets\/index-[^"/]+\.js)"/.exec(html || '');
  return m ? m[1] : '';
}

/**
 * @typedef {{
 *   fetch: typeof fetch,
 *   setTimer: (fn: () => void, ms: number) => any,
 *   clearTimer: (id: any) => void,
 *   isHidden: () => boolean,
 *   isSignedIn: () => boolean,
 *   currentEntry: () => string,
 *   now: () => number,
 *   reload: () => void,
 * }} ConnectionDeps
 */

/**
 * Whether the browser can reach the Vibarr server, whether the session is still signed in, and whether
 * the server now runs a newer build than this tab. One probe loop with growing waits replaces the
 * retries of every screen, and it rests while the tab is hidden.
 */
export class Connection {
  online = $state(true);
  signedOut = $state(false);
  updateReady = $state(false);
  /** A sign-in proxy in front of Vibarr wants a new login; only a page load can show it. */
  proxySignIn = $state(false);
  /** Bumped every time the server is reachable again after an outage. */
  recoveries = $state(0);

  #deps;
  #attempt = 0;
  /** @type {any} */
  #timer = null;
  #probing = false;
  #checkingSession = false;
  #onlineSince = 0;
  #offlineSince = 0;
  #lastUpdateCheck = -Infinity;
  #lastRefresh = -Infinity;
  /** @type {any} */
  #refreshTimer = null;
  /** @type {Set<() => void>} */
  #onReconnect = new Set();

  /** @param {Partial<ConnectionDeps>} [deps] */
  constructor(deps = {}) {
    this.#deps = {
      fetch: (/** @type {RequestInfo | URL} */ input, /** @type {RequestInit | undefined} */ init) => fetch(input, init),
      setTimer: (/** @type {() => void} */ fn, /** @type {number} */ ms) => setTimeout(fn, ms),
      clearTimer: (/** @type {any} */ id) => clearTimeout(id),
      isHidden: () => typeof document !== 'undefined' && document.visibilityState === 'hidden',
      isSignedIn: () => false,
      currentEntry: () => '',
      now: () => Date.now(),
      reload: () => window.location.reload(),
      ...deps,
    };
  }

  /** @param {Partial<ConnectionDeps>} deps */
  configure(deps) {
    Object.assign(this.#deps, deps);
  }

  /**
   * Run `fn` each time the server comes back after an outage. Returns the function that removes it.
   *
   * @param {() => void} fn
   */
  onReconnect(fn) {
    this.#onReconnect.add(fn);
    return () => {
      this.#onReconnect.delete(fn);
    };
  }

  /**
   * @param {number} status
   * @param {string} [path]
   * @param {string} [contentType] a gateway error page (not JSON) means the proxy in front could not reach Vibarr
   */
  noteResponse(status, path = '', contentType = 'application/json') {
    if ((status === 502 || status === 503 || status === 504) && !/json/i.test(contentType)) {
      this.noteUnreachable();
      return;
    }
    if (!this.online) this.#recovered();
    if (status === 401 && !AUTH_PATHS.test(path) && this.#deps.isSignedIn()) this.#checkSession();
  }

  /** A request to the server failed before any answer came back (refused, reset, DNS, offline). */
  noteUnreachable() {
    if (this.online) {
      // One lost request is not an outage: ask the server once before telling the user.
      this.#confirm();
      return;
    }
    this.#schedule();
  }

  async #confirm() {
    if (this.#probing) return;
    this.#probing = true;
    const ok = await this.#ping();
    this.#probing = false;
    if (ok) {
      // The server answered after a lost request: it may have restarted with a new build.
      this.#maybeCheckForUpdate();
      return;
    }
    if (!this.online) return;
    this.online = false;
    this.#offlineSince = this.#deps.now();
    // A connection that keeps dropping keeps its longer waits, so a flaky link is not hammered.
    if (this.#offlineSince - this.#onlineSince >= STABLE_MS) this.#attempt = 0;
    this.#schedule();
  }

  async #ping() {
    try {
      // Vibarr never redirects /ping, so a redirect comes from a proxy sending us to its sign-in page.
      const res = await this.#deps.fetch(`${getBasePath()}/ping`, { cache: 'no-store', redirect: 'manual' });
      this.proxySignIn = res.type === 'opaqueredirect';
      return res.ok;
    } catch {
      this.proxySignIn = false;
      return false;
    }
  }

  /** The "Try now" button: probe at once, and load the page again when a proxy asks for a new sign-in. */
  async retryNow() {
    await this.networkBack();
    if (!this.online && this.proxySignIn) this.#deps.reload();
  }

  /** Probe now instead of waiting for the next try. */
  async networkBack() {
    if (this.online) return;
    this.#clear();
    await this.#probe();
  }

  /** The tab became visible again. */
  wake() {
    if (!this.online && !this.#timer && !this.#probing) this.#probe();
  }

  /** Signed in again in the dialog: the page keeps what it had and reloads its data. */
  signedIn() {
    this.signedOut = false;
    this.#runReconnect();
  }

  /** Sign-out from the menu or a fresh sign-in: no session warning is pending. */
  resetSession() {
    this.signedOut = false;
  }

  /** Ask the server which build it serves; flag `updateReady` when it differs from this tab's. */
  async checkForUpdate() {
    const mine = this.#deps.currentEntry();
    if (!mine) return false;
    try {
      const res = await this.#deps.fetch(`${getBasePath()}/`, { cache: 'no-store', credentials: 'same-origin' });
      if (!res.ok) return false;
      const served = entryScriptOf(await res.text());
      if (served && served !== mine) this.updateReady = true;
    } catch {}
    return this.updateReady;
  }

  #clear() {
    if (this.#timer) this.#deps.clearTimer(this.#timer);
    this.#timer = null;
  }

  #schedule() {
    if (this.online || this.#timer || this.#probing) return;
    if (this.#deps.isHidden()) return;
    const delay = PROBE_DELAYS_MS[Math.min(this.#attempt, PROBE_DELAYS_MS.length - 1)];
    this.#attempt++;
    this.#timer = this.#deps.setTimer(() => {
      this.#timer = null;
      this.#probe();
    }, delay);
  }

  async #probe() {
    if (this.online || this.#probing) return;
    this.#probing = true;
    const ok = await this.#ping();
    this.#probing = false;
    if (ok) this.#recovered();
    else this.#schedule();
  }

  #recovered() {
    if (this.online) return;
    this.#clear();
    this.online = true;
    this.proxySignIn = false;
    this.#onlineSince = this.#deps.now();
    this.recoveries++;
    if (this.#onlineSince - this.#offlineSince < BLIP_MS) {
      this.#maybeCheckForUpdate();
      return;
    }
    const wait = this.#lastRefresh + REFRESH_GAP_MS - this.#deps.now();
    if (wait <= 0) this.#runReconnect();
    else if (!this.#refreshTimer) {
      this.#refreshTimer = this.#deps.setTimer(() => {
        this.#refreshTimer = null;
        if (this.online) this.#runReconnect();
      }, wait);
    }
  }

  /** Ask whether a newer build is served, at most once per refresh gap. */
  #maybeCheckForUpdate() {
    const now = this.#deps.now();
    if (now - this.#lastUpdateCheck < REFRESH_GAP_MS) return;
    this.#lastUpdateCheck = now;
    this.checkForUpdate();
  }

  #runReconnect() {
    this.#lastRefresh = this.#deps.now();
    this.#lastUpdateCheck = this.#lastRefresh;
    this.checkForUpdate();
    if (this.#deps.isSignedIn()) this.#checkSession();
    for (const fn of this.#onReconnect) {
      try { fn(); } catch {}
    }
  }

  async #checkSession() {
    if (this.#checkingSession || this.signedOut) return;
    this.#checkingSession = true;
    try {
      const res = await this.#deps.fetch(`${getBasePath()}/api/v1/auth/status`, { cache: 'no-store', credentials: 'same-origin' });
      if (res.ok) {
        const st = await res.json().catch(() => null);
        if (st && st.authenticated === false && !st.setup_required) this.signedOut = true;
      }
    } catch {}
    this.#checkingSession = false;
  }
}

export const connection = new Connection();

/**
 * Watch every call the app makes to its own server: a refused connection or a gateway error starts the
 * reconnect loop and a 401 checks whether the session ended. Wraps the already-shimmed `window.fetch`.
 */
export function installConnectionWatch() {
  if (typeof window === 'undefined') return;
  const inner = window.fetch;
  connection.configure({ fetch: inner });
  window.fetch = function watchedFetch(input, init) {
    const raw = typeof input === 'string' ? input : input instanceof URL ? input.href : input?.url || '';
    let path = '';
    try {
      const u = new URL(raw, window.location.href);
      if (u.origin === window.location.origin) path = u.pathname;
    } catch {}
    if (!path || !isOwnApiPath(path)) return inner(input, init);
    return inner(input, init).then(
      (res) => {
        connection.noteResponse(res.status, path, res.headers.get('Content-Type') || '');
        return res;
      },
      (err) => {
        if (err?.name !== 'AbortError' && err?.name !== 'TimeoutError') {
          connection.noteUnreachable();
          throw new TypeError(CANNOT_REACH());
        }
        throw err;
      },
    );
  };
  document.addEventListener('visibilitychange', () => {
    if (document.visibilityState === 'visible') connection.wake();
  });
  window.addEventListener('online', () => connection.networkBack());
}

let cannotReach = () => 'Cannot reach the Vibarr server.';
/** @param {() => string} fn translated "cannot reach" text */
export function setCannotReachText(fn) {
  cannotReach = fn;
}
const CANNOT_REACH = () => cannotReach();
