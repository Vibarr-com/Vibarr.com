// @ts-check
import { apiGet, apiPost, apiDelete, apiErrorMessage, ApiError } from '../api/client.js';
import { getLang, applyDomTranslation, t } from '../i18n.svelte.js';
import { progressDeleteURL } from '../playerSelection.js';
import { session } from './workspace.svelte.js';
import { serverData } from './serverData.svelte.js';
import { library } from './library.svelte.js';
import { ui } from './ui.svelte.js';

const ACTIVE_REQUEST = new Set(['pending', 'approved']);

/** @param {any} item */
export function mediaRequestKey(item) {
  if (!item || !(item.tmdb_id > 0)) return '';
  return `${item.media_type === 'tv' ? 'tv' : 'movie'}:${item.tmdb_id}`;
}

/**
 * Titles with an open request, keyed "movie:<tmdb>" / "tv:<tmdb>": the request list first, then
 * request marks carried by discovery feeds, then optimistic marks set after a request was sent.
 *
 * @param {any[]} requests
 * @param {any[][]} feeds
 * @param {Record<string, string>} overrides
 * @param {Record<string, true>} [owned] titles the library holds; these win over a request mark
 * @returns {Record<string, string>}
 */
export function buildRequestedKeys(requests, feeds, overrides, owned = {}) {
  /** @type {Record<string, string>} */
  const map = {};
  for (const r of requests || []) {
    if (ACTIVE_REQUEST.has(r.status) && r.tmdb_id > 0) map[mediaRequestKey(r)] = r.status;
  }
  for (const list of feeds) {
    for (const it of list || []) {
      const k = ACTIVE_REQUEST.has(it.request_status) ? mediaRequestKey(it) : '';
      if (k && !map[k]) map[k] = it.request_status;
    }
  }
  for (const [k, st] of Object.entries(overrides)) {
    if (st) map[k] = st;
  }
  for (const k of Object.keys(owned)) map[k] = 'in_library';
  return map;
}

/**
 * Titles known to be in the library: the library pages read so far, plus titles added in this
 * session. An added mark holds the list of its kind as it was at the add; it is dropped once that
 * list has been read again in full and no longer has the title.
 *
 * @param {any[]} movies
 * @param {any[]} tv
 * @param {Record<string, any>} added
 * @param {{ movies: boolean, tv: boolean }} complete
 * @returns {Record<string, true>}
 */
export function buildOwnedKeys(movies, tv, added, complete) {
  /** @type {Record<string, true>} */
  const map = {};
  for (const m of movies || []) if (m?.tmdb_id > 0) map[`movie:${m.tmdb_id}`] = true;
  for (const s of tv || []) if (s?.tmdb_id > 0) map[`tv:${s.tmdb_id}`] = true;
  for (const [k, listAtAdd] of Object.entries(added)) {
    const kind = k.startsWith('tv:') ? 'tv' : 'movies';
    if (!complete[kind] || listAtAdd === (kind === 'tv' ? tv : movies)) map[k] = true;
  }
  return map;
}

/** A feed that has not answered by then shows the "try again" state instead of an endless skeleton. */
const FEED_TIMEOUT_MS = 30000;

/** @param {string} path */
const feed = (path) => apiGet(`${path}?lang=${encodeURIComponent(getLang())}`, { timeoutMs: FEED_TIMEOUT_MS }).then((d) => d?.items || [], () => null);

/** Discovery feeds, continue-watching, the detail modal target and the request/add actions. */
export class Discovery {
  /** @type {any[]} */ smartHunt = $state([]);
  /** @type {any} */ smartPrefs = $state(null);
  smartShuffling = $state(false);
  /** @type {any[]} */ trending = $state([]);
  /** @type {any[]} */ popularMovies = $state([]);
  /** @type {any[]} */ popularTV = $state([]);
  /** @type {any[]} */ continueWatching = $state([]);
  loading = $state(false);
  error = $state(false);
  /** @type {any} */
  inspectItem = $state(null);
  /** @type {any} the title hidden last, so a long wall can drop it without starting over */
  lastHidden = $state.raw(null);
  // Optimistic marks belong to one version of the request list and vanish when it is re-read.
  #overrides = $state({ version: -1, map: /** @type {Record<string, string>} */ ({}) });
  #added = $state(/** @type {Record<string, any>} */ ({}));

  requestedKeys = $derived(buildRequestedKeys(
    serverData.mediaRequests,
    [this.smartHunt, this.trending, this.popularMovies, this.popularTV],
    this.#overrides.version === serverData.requestsVersion ? this.#overrides.map : {},
    buildOwnedKeys(library.movies.items, library.tv.items, this.#added, {
      movies: library.isComplete('movies'),
      tv: library.isComplete('tv'),
    }),
  ));

  /** @param {any} item */
  inLibrary = (item) => {
    if (!item) return false;
    if (item.request_status === 'in_library') return true;
    const k = mediaRequestKey(item);
    return Boolean(k && this.requestedKeys[k] === 'in_library');
  };

  /** @param {any} item */
  #markAdded(item) {
    const k = mediaRequestKey(item);
    if (k) this.#added = { ...this.#added, [k]: library[k.startsWith('tv:') ? 'tv' : 'movies'].items };
  }

  /** @param {any} item */
  isRequested = (item) => {
    if (!item) return false;
    if (ACTIVE_REQUEST.has(item.request_status) || item.request_status === 'in_library') return true;
    const k = mediaRequestKey(item);
    return Boolean(k && this.requestedKeys[k]);
  };

  /** @param {string} key @param {string} status */
  #markRequested(key, status) {
    const cur = this.#overrides.version === serverData.requestsVersion ? this.#overrides.map : {};
    this.#overrides = { version: serverData.requestsVersion, map: { ...cur, [key]: status } };
  }

  /** @type {number} */
  #continueSeq = 0;

  loadContinueWatching = async () => {
    const seq = ++this.#continueSeq;
    const data = await apiGet('/api/v1/player/continue-watching', { timeoutMs: FEED_TIMEOUT_MS }).catch(() => null);
    if (seq !== this.#continueSeq) return;
    this.continueWatching = data ? (data.items || []) : [];
  };

  /** The feeds were requested at least once since sign-in. */
  loadedOnce = false;

  /** Read the feeds on the first visit to a page that shows them; later visits keep them. */
  ensureLoaded = () => {
    if (this.loadedOnce) return;
    this.load();
  };

  reset = () => {
    this.loadedOnce = false;
    this.#epoch++;
    this.#loadSeq++;
    this.#smartSeq++;
    this.#continueSeq++;
    this.#requestInFlight.clear();
    this.#addInFlight.clear();
    this.smartHunt = [];
    this.smartPrefs = null;
    this.smartShuffling = false;
    this.trending = [];
    this.popularMovies = [];
    this.popularTV = [];
    this.continueWatching = [];
    this.loading = false;
    this.error = false;
    this.inspectItem = null;
    this.lastHidden = null;
    this.#overrides = { version: -1, map: {} };
    this.#added = {};
  };

  /** @type {number} */
  #epoch = 0;
  /** @type {number} */
  #smartSeq = 0;
  /** @type {number} */
  #loadSeq = 0;
  /** @type {Set<string>} */
  #requestInFlight = new Set();
  /** @type {Map<string, Promise<true | string>>} */
  #addInFlight = new Map();

  /** @param {any} item */
  removeContinueWatching = async (item) => {
    const epoch = this.#epoch;
    const rid = item.root_id || '';
    const prev = this.continueWatching;
    this.continueWatching = prev.filter((x) => !(x.rel_path === item.rel_path && (x.root_id || '') === rid));
    try {
      await apiDelete(progressDeleteURL(item));
    } catch (err) {
      if (epoch !== this.#epoch) return;
      this.continueWatching = prev;
      ui.notice = apiErrorMessage(err, t('Could not remove item from Continue Watching.'));
      await this.loadContinueWatching();
    }
  };

  /** @param {any} item */
  #pruneFromSmartHunt(item) {
    const k = mediaRequestKey(item);
    if (!k) return;
    this.smartHunt = this.smartHunt.filter((x) => mediaRequestKey(x) !== k);
  }

  refreshSmartHunt = async (shuffle = true) => {
    const seq = ++this.#smartSeq;
    this.smartShuffling = true;
    try {
      const qs = new URLSearchParams({ lang: getLang() });
      if (shuffle) qs.set('shuffle', '1');
      const d = await apiGet(`/api/v1/discover/smart-hunt?${qs.toString()}`, { timeoutMs: FEED_TIMEOUT_MS }).catch(() => null);
      if (seq !== this.#smartSeq) return;
      if (d) {
        this.smartHunt = d.items || [];
        if (d.prefs) this.smartPrefs = d.prefs;
      }
    } finally {
      if (seq === this.#smartSeq) this.smartShuffling = false;
    }
  };

  load = async () => {
    this.loadedOnce = true;
    // The feeds do not tell an owner which titles the library holds, so the library list does.
    if (session.isOwner) library.ensureLoaded().catch(() => {});
    const seq = ++this.#loadSeq;
    const smartSeq = ++this.#smartSeq;
    this.loading = true;
    try {
      const [shData, tr, pm, pt] = await Promise.all([
        apiGet(`/api/v1/discover/smart-hunt?lang=${encodeURIComponent(getLang())}`, { timeoutMs: FEED_TIMEOUT_MS }).catch(() => null),
        feed('/api/v1/discover/trending'),
        feed('/api/v1/discover/movies'),
        feed('/api/v1/discover/tv'),
        this.loadContinueWatching(),
      ]);
      if (seq !== this.#loadSeq) return;
      const sh = shData?.items || null;
      if (smartSeq === this.#smartSeq) {
        if (sh) this.smartHunt = sh;
        if (shData?.prefs) this.smartPrefs = shData.prefs;
      }
      if (tr) this.trending = tr;
      if (pm) this.popularMovies = pm;
      if (pt) this.popularTV = pt;
      this.error = !sh && !tr && !pm && !pt;
      const open = this.inspectItem;
      if (open) {
        const pool = [...this.smartHunt, ...this.trending, ...this.popularMovies, ...this.popularTV];
        const fresh = pool.find((x) => x.tmdb_id === open.tmdb_id && x.media_type === open.media_type);
        if (fresh) this.inspectItem = fresh;
      }
    } finally {
      if (seq === this.#loadSeq) {
        this.loading = false;
        if (typeof document !== 'undefined' && getLang() !== 'en') {
          requestAnimationFrame(() => applyDomTranslation(document.body, getLang()));
        }
      }
    }
  };

  /**
   * Owners add the title to the library; everyone else files a request.
   * Resolves to true when it worked, or to the error text so a dialog can stay open and show it.
   *
   * @param {any} item
   * @param {any[]} [customSlots]
   * @returns {Promise<true | string>}
   */
  quickAdd = async (item, customSlots) => {
    if (!session.isOwner) return this.quickRequest(item);
    const flightKey = `add:${mediaRequestKey(item) || item.title}`;
    const running = this.#addInFlight.get(flightKey);
    if (running) return running;
    const p = this.#add(item, customSlots).finally(() => this.#addInFlight.delete(flightKey));
    this.#addInFlight.set(flightKey, p);
    return p;
  };

  /**
   * @param {any} item
   * @param {any[]} [customSlots]
   * @returns {Promise<true | string>}
   */
  #add = async (item, customSlots) => {
    const epoch = this.#epoch;
    const base = {
      tmdb_id: item.tmdb_id || 0,
      title: item.title,
      year: item.year || 0,
      overview: item.overview || '',
      poster_url: item.poster_url || '',
    };
    if (item.media_type === 'tv') {
      try {
        await apiPost('/api/v1/tv', { ...base, initial_seasons: 1, eps_per_season: 10, search: true });
        if (epoch !== this.#epoch) return true;
        this.#markAdded(item);
        this.#pruneFromSmartHunt(item);
        ui.notice = t('Added “{title}”. Fetching the episodes, then looking for releases.').replace('{title}', item.title);
        await serverData.refreshAll();
        return true;
      } catch (err) {
        if (epoch !== this.#epoch) return '';
        if (err instanceof ApiError && err.status === 409) this.#markAdded(item);
        if (err instanceof ApiError && err.status === 409) ui.notice = t('“{title}” is already in your Library.').replace('{title}', item.title);
        else ui.setError(apiErrorMessage(err, t('Failed to add TV series.')));
        return ui.notice;
      }
    }
    const slots = customSlots?.length ? customSlots : [{ label: 'Best Available', profile: 'any', edition: 'Standard' }];
    try {
      await apiPost('/api/v1/movies', { ...base, slots, search: true });
      if (epoch !== this.#epoch) return true;
      this.#markAdded(item);
      this.#pruneFromSmartHunt(item);
      ui.notice = t('Added “{title}”. Looking for a release now.').replace('{title}', item.title);
      await serverData.refreshAll();
      return true;
    } catch (err) {
      if (epoch !== this.#epoch) return '';
      if (err instanceof ApiError && err.status === 409) this.#markAdded(item);
      ui.setError(apiErrorMessage(err, t('Failed to add movie.')));
      return ui.notice;
    }
  };

  /**
   * @param {any} item
   * @param {any[]} [targets] specific seasons or slots; a whole-title request when empty
   * @returns {Promise<true | string>} true when sent, otherwise the error text
   */
  quickRequest = async (item, targets = []) => {
    const epoch = this.#epoch;
    const key = mediaRequestKey(item);
    const granular = Array.isArray(targets) && targets.length > 0;
    if (!granular && this.isRequested(item)) {
      ui.notice = t('Already Requested');
      return ui.notice;
    }
    const flightKey = key ? `${key}:${granular ? 'g' : 'w'}` : '';
    if (flightKey && this.#requestInFlight.has(flightKey)) return true;
    if (flightKey) this.#requestInFlight.add(flightKey);
    /** @type {Record<string, any>} */
    const payload = {
      tmdb_id: item.tmdb_id || 0,
      title: item.title,
      media_type: item.media_type === 'tv' ? 'tv' : 'movie',
      year: item.year || 0,
    };
    if (granular) payload.targets = targets;
    try {
      const created = await apiPost('/api/v1/requests', payload) || {};
      if (epoch !== this.#epoch) return true;
      if (key && !granular) {
        this.#markRequested(key, created.status || 'pending');
        this.#pruneFromSmartHunt(item);
      }
      ui.notice = t(created.status === 'approved'
        ? 'Approved & added “{title}” — searching for releases in background.'
        : 'Submitted request for “{title}”.').replace('{title}', item.title);
      await serverData.refreshAll();
      return true;
    } catch (err) {
      if (epoch !== this.#epoch) return '';
      if (err instanceof ApiError && err.status === 409 && key && !granular) this.#markRequested(key, 'pending');
      let msg;
      if (err instanceof ApiError && err.status === 429 && /quota/i.test(String(err.body?.detail || '')) && Number(session.user?.weekly_quota) > 0) {
        const daily = session.user?.quota_period === 'daily';
        msg = t(daily
          ? 'You have used all {n} requests for today. Ask the owner if you need more.'
          : 'You have used all {n} requests for this week. Ask the owner if you need more.').replace('{n}', String(session.user.weekly_quota));
      } else {
        msg = t(apiErrorMessage(err, 'Request blocked.'));
      }
      ui.setError(msg);
      return msg;
    } finally {
      if (flightKey && epoch === this.#epoch) this.#requestInFlight.delete(flightKey);
    }
  };

  /**
   * @param {any} item
   * @param {'personal' | 'global'} scope
   * @returns {Promise<boolean | undefined>} false when the title could not be hidden
   */
  addBlacklist = async (item, scope) => {
    const epoch = this.#epoch;
    try {
      await apiPost('/api/v1/blacklist', {
        scope,
        tmdb_id: item.tmdb_id,
        media_type: item.media_type,
        title: item.title,
        year: item.year || 0,
        poster_url: item.poster_url || '',
      });
    } catch (err) {
      if (epoch !== this.#epoch) return;
      ui.setError(apiErrorMessage(err, t('Could not update blacklist.')));
      return false;
    }
    if (epoch !== this.#epoch) return;
    this.lastHidden = { ...item };
    ui.notice = t(scope === 'global'
      ? 'Globally blacklisted “{title}” — hidden for all users.'
      : 'Hidden “{title}” from your discovery feeds.').replace('{title}', item.title);
    await Promise.all([serverData.refreshAll(), this.load()]);
    return true;
  };
}

export const discovery = new Discovery();
