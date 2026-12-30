// @ts-check
import { apiGet, apiPost, apiErrorMessage, ApiError } from '../api/client.js';
import { t } from '../i18n.svelte.js';
import { session } from './workspace.svelte.js';
import { router, LIBRARY_ROUTES, HOOK_ROUTES, OPTIMIZER_ROUTES } from './router.svelte.js';
import { library } from './library.svelte.js';
import { liveEvents } from './events.svelte.js';
import { ui } from './ui.svelte.js';

/** @typedef {import('./events.svelte.js').RefreshScope} RefreshScope */

/** A read that has not answered by then counts as failed, so no screen waits on it forever. */
const READ_TIMEOUT_MS = 30000;

/** Server events re-read the library at most this often; a large one takes many requests. */
const LIBRARY_REREAD_GAP_MS = 10000;

/**
 * @template T
 * @param {string} path
 * @param {boolean} [when]
 * @returns {Promise<T | null>} null when skipped or failed
 */
function maybeGet(path, when = true) {
  return when ? apiGet(path, { timeoutMs: READ_TIMEOUT_MS }).catch(() => null) : Promise.resolve(null);
}


/** Server state shared by the shell and its views, and the rules for refreshing it. */
export class ServerData {
  /** @type {any} */
  summary = $state(null);
  /** @type {any[]} */ downloadClients = $state([]);
  /** @type {any[]} */ downloadQueue = $state([]);
  /** @type {any[]} */ indexers = $state([]);
  /** @type {any[]} */ mediaRequests = $state([]);
  /** @type {any[]} */ blacklistItems = $state([]);
  /** @type {any[]} */ externalApps = $state([]);
  /** @type {any[]} */ ledger = $state([]);
  /** @type {any[]} */ profiles = $state([]);
  /** @type {any[]} */ hooks = $state([]);
  /** @type {any} */
  doctor = $state(null);
  /** @type {any} */
  optimizerInfo = $state(null);
  /** Bumped when the request list is re-read, so optimistic "requested" marks can be dropped. */
  requestsVersion = $state(0);

  #hooksLoaded = false;
  #libraryEpoch = 0;
  #libraryPaced = false;
  #libraryStale = false;
  /** @type {ReturnType<typeof setTimeout> | undefined} */
  #libraryTimer;
  #summarySeq = 0;
  #downloadsSeq = 0;
  #allSeq = 0;
  /** @type {Set<string>} */
  #inflight = new Set();

  needsOptimizerInfo() {
    if (!session.isOwner) return false;
    return OPTIMIZER_ROUTES.has(router.route) || (router.route === 'home' && session.profile.module_media_convert === true);
  }

  /** @param {any} sum */
  #setSummary(sum) {
    if (!sum) return;
    this.summary = sum;
    liveEvents.setFromSummary(sum);
  }

  /**
   * Run a loader once at a time per key.
   *
   * @param {string} key
   * @param {() => Promise<void>} fn
   */
  async #once(key, fn) {
    if (this.#inflight.has(key)) return;
    this.#inflight.add(key);
    try {
      await fn();
    } finally {
      this.#inflight.delete(key);
    }
  }

  /** Load what the current page needs that has not been fetched yet. */
  loadForRoute() {
    const route = router.route;
    const seq = this.#allSeq;
    if (this.needsOptimizerInfo() && !this.optimizerInfo) {
      this.#once('optimizer', async () => {
        const opt = await maybeGet('/api/v1/media/optimizer/info');
        if (seq !== this.#allSeq) return;
        this.optimizerInfo = opt ?? this.optimizerInfo;
      });
    }
    if (session.user && LIBRARY_ROUTES.has(route) && !library.loaded) library.ensureLoaded();
    if (!session.isOwner) return;
    if (HOOK_ROUTES.has(route) && !this.#hooksLoaded) {
      this.#once('hooks', async () => {
        const hk = await maybeGet('/api/v1/webhooks');
        if (seq !== this.#allSeq) return;
        if (hk) { this.hooks = /** @type {any[]} */ (hk); this.#hooksLoaded = true; }
      });
    }
  }

  /** Re-read everything the shell shows; per-page data only when that page was used. */
  async refreshAll() {
    const isOwner = session.isOwner;
    const route = router.route;
    const wantLibrary = library.loaded || LIBRARY_ROUTES.has(route);
    const allSeq = ++this.#allSeq;
    const sumSeq = ++this.#summarySeq;
    const dlSeq = ++this.#downloadsSeq;
    const [sum, , dq, rq, bl, pr, opt, st] = await Promise.all([
      maybeGet('/api/v1/dashboard/summary'),
      wantLibrary ? (library.loaded ? library.reload() : library.ensureLoaded()) : null,
      maybeGet('/api/v1/downloads', isOwner),
      maybeGet('/api/v1/requests'),
      maybeGet('/api/v1/blacklist'),
      maybeGet('/api/v1/decision/profiles', isOwner),
      maybeGet('/api/v1/media/optimizer/info', isOwner && this.needsOptimizerInfo()),
      maybeGet('/api/v1/settings'),
    ]);
    if (allSeq !== this.#allSeq) return;
    if (sumSeq === this.#summarySeq) this.#setSummary(sum);
    if (dq && dlSeq === this.#downloadsSeq) this.downloadQueue = /** @type {any[]} */ (dq);
    if (rq) {
      this.mediaRequests = /** @type {any[]} */ (rq);
      this.requestsVersion++;
    }
    if (bl) this.blacklistItems = /** @type {any[]} */ (bl);
    if (pr) this.profiles = /** @type {any[]} */ (pr);
    if (opt) this.optimizerInfo = opt;
    if (st) {
      session.applySettings(st);
      router.sync();
    }
    if (!isOwner) return;
    const [dc, ix, ap, lg, doc, hk] = await Promise.all([
      maybeGet('/api/v1/download-clients'),
      maybeGet('/api/v1/indexers'),
      maybeGet('/api/v1/apps'),
      maybeGet('/api/v1/system/network-ledger'),
      maybeGet('/api/v1/system/doctor'),
      maybeGet('/api/v1/webhooks', this.#hooksLoaded || HOOK_ROUTES.has(route)),
    ]);
    if (allSeq !== this.#allSeq) return;
    if (dc) this.downloadClients = /** @type {any[]} */ (dc);
    if (ix) this.indexers = /** @type {any[]} */ (ix);
    if (ap) this.externalApps = /** @type {any[]} */ (ap);
    if (lg) this.ledger = /** @type {any} */ (lg).outbound_hosts || [];
    if (doc) this.doctor = doc;
    if (hk) { this.hooks = /** @type {any[]} */ (hk); this.#hooksLoaded = true; }
  }

  /**
   * Refresh only what a burst of server events made stale.
   *
   * @param {Set<RefreshScope>} scopes
   */
  async refreshScoped(scopes) {
    const seq = this.#allSeq;
    const downloads = scopes.has('downloads');
    const sumSeq = ++this.#summarySeq;
    const dlSeq = downloads ? ++this.#downloadsSeq : this.#downloadsSeq;
    const [sum, dq] = await Promise.all([
      maybeGet('/api/v1/dashboard/summary'),
      maybeGet('/api/v1/downloads', downloads && session.isOwner),
    ]);
    if (seq !== this.#allSeq || !session.user) return;
    if (sumSeq === this.#summarySeq) this.#setSummary(sum);
    if (dq && dlSeq === this.#downloadsSeq) this.downloadQueue = /** @type {any[]} */ (dq);
    const onLibraryPage = LIBRARY_ROUTES.has(router.route);
    if (onLibraryPage || (scopes.has('library') && library.loaded)) await this.#rereadLibrary();
  }

  /** Re-read the library now, or once after the gap when a read is running or has just finished. */
  async #rereadLibrary() {
    if (this.#libraryPaced) {
      this.#libraryStale = true;
      return;
    }
    const epoch = this.#libraryEpoch;
    this.#libraryPaced = true;
    this.#libraryStale = false;
    await library.reload();
    if (epoch !== this.#libraryEpoch) return;
    this.#libraryTimer = setTimeout(() => {
      this.#libraryPaced = false;
      if (this.#libraryStale) this.#rereadLibrary();
    }, LIBRARY_REREAD_GAP_MS);
  }

  reloadDoctor = async () => {
    const seq = this.#allSeq;
    const doc = await maybeGet('/api/v1/system/doctor?fresh=1');
    if (seq !== this.#allSeq) return;
    if (doc) this.doctor = doc;
  };

  /** Fetch TMDB episode data for every series that has none yet. */
  syncUnsyncedTV = async () => {
    if (!session.isOwner) return null;
    try {
      const body = await apiPost('/api/v1/tv/sync-unsynced') || {};
      const synced = body.synced || 0;
      if (body.stopped_offline) ui.setError(t('Synced {n} series before TMDB became unreachable.').replace('{n}', String(synced)));
      else if (synced === 0 && (body.failed || 0) === 0) ui.notice = t('All TV series are already synced with TMDB.');
      else {
        ui.notice = t(body.failed ? 'Synced {n} TV series from TMDB ({failed} needs manual TMDB ID).' : 'Synced {n} TV series from TMDB.')
          .replace('{n}', String(synced)).replace('{failed}', String(body.failed));
      }
      await this.refreshAll();
      return body;
    } catch (err) {
      ui.setError(err instanceof ApiError
        ? apiErrorMessage(err, t('Failed to sync TV episodes from TMDB.'))
        : t('Network error syncing TV episodes.'));
      return null;
    }
  };

  /** Sign-out: forget everything that belonged to the previous account. */
  reset() {
    this.#libraryEpoch++;
    clearTimeout(this.#libraryTimer);
    this.#libraryPaced = false;
    this.#libraryStale = false;
    this.#allSeq++;
    this.#summarySeq++;
    this.#downloadsSeq++;
    this.#hooksLoaded = false;
    this.#inflight.clear();
    this.summary = null;
    this.downloadClients = [];
    this.downloadQueue = [];
    this.indexers = [];
    this.mediaRequests = [];
    this.blacklistItems = [];
    this.externalApps = [];
    this.ledger = [];
    this.profiles = [];
    this.hooks = [];
    this.doctor = null;
    this.optimizerInfo = null;
    this.requestsVersion = 0;
    library.reset();
  }
}

export const serverData = new ServerData();
