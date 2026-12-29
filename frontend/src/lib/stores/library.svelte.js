// @ts-check
import { apiCollection } from '../api/client.js';
import {
  LIBRARY_PAGE_SIZE,
  emptyLibraryList,
  loadLibraryPages,
  loadNextLibraryPage,
  searchLibraryKind,
} from './libraryLoader.js';

/** @typedef {import('./libraryLoader.js').LibraryKind} LibraryKind */
/** @typedef {import('./libraryLoader.js').LibraryList} LibraryList */
/** @typedef {import('./libraryLoader.js').CollectionFetcher} CollectionFetcher */

/** @type {LibraryKind[]} */
const KINDS = ['movies', 'tv'];

const emptySearch = () => ({ query: '', movies: /** @type {any[]} */ ([]), tv: /** @type {any[]} */ ([]), loading: false });

/**
 * Paged movie and TV library. Each kind's list is changed by one task at a time, so a reload, a
 * "load more" and a "load all" never interleave their pages.
 */
export class LibraryStore {
  movies = $state(emptyLibraryList());
  tv = $state(emptyLibraryList());
  loaded = $state(false);
  busy = $state({ movies: false, tv: false });
  /** A kind's list has been read from the server at least once. */
  ready = $state({ movies: false, tv: false });
  /** The last read of a kind's list failed; its list may be empty only because of that. */
  failed = $state({ movies: false, tv: false });
  searchResults = $state(emptySearch());

  /** @type {CollectionFetcher} */
  #fetch;
  #pageSize;
  #generation = 0;
  #searchToken = 0;
  /** @type {Set<LibraryKind>} */
  #fetched = new Set();
  /** @type {Record<LibraryKind, Promise<any>>} */
  #queues = { movies: Promise.resolve(), tv: Promise.resolve() };
  /** @type {Promise<void> | null} */
  #firstLoad = null;

  /** @param {{ fetchCollection?: CollectionFetcher, pageSize?: number }} [opts] */
  constructor({ fetchCollection = apiCollection, pageSize = LIBRARY_PAGE_SIZE } = {}) {
    this.#fetch = fetchCollection;
    this.#pageSize = pageSize;
  }

  get moviesTotal() { return this.movies.total; }
  get tvTotal() { return this.tv.total; }
  get moviesHasMore() { return this.movies.hasMore; }
  get tvHasMore() { return this.tv.hasMore; }
  get moviesOffset() { return this.movies.offset; }
  get tvOffset() { return this.tv.offset; }

  /** @param {LibraryKind} kind */
  isComplete(kind) {
    return this.#fetched.has(kind) && !this[kind].hasMore;
  }

  get #pageOpts() {
    return { fetchCollection: this.#fetch, pageSize: this.#pageSize };
  }

  /**
   * Queue a task that may replace one kind's list. `commit` publishes an intermediate list so the
   * view fills in while later pages are still loading.
   *
   * @param {LibraryKind} kind
   * @param {(list: LibraryList, commit: (l: LibraryList) => void) => Promise<LibraryList | null>} task
   * @returns {Promise<boolean>}
   */
  #run(kind, task) {
    const gen = this.#generation;
    /** @param {LibraryList} list */
    const commit = (list) => {
      if (gen !== this.#generation) return;
      this[kind] = list;
      this.#fetched.add(kind);
      this.loaded = true;
      this.ready[kind] = true;
      this.failed[kind] = false;
    };
    const next = this.#queues[kind].then(async () => {
      if (gen !== this.#generation) return false;
      this.busy[kind] = true;
      try {
        const list = await task(this[kind], commit);
        if (!list) return false;
        commit(list);
        return gen === this.#generation;
      } catch {
        if (gen === this.#generation) this.failed[kind] = true;
        return false;
      } finally {
        if (gen === this.#generation) this.busy[kind] = false;
      }
    });
    this.#queues[kind] = next;
    return next;
  }

  /** Load the first page of both kinds once; later calls reuse it. */
  ensureLoaded() {
    if (this.loaded) return Promise.resolve();
    if (!this.#firstLoad) {
      const p = this.reload().finally(() => {
        if (this.#firstLoad === p) this.#firstLoad = null;
      });
      this.#firstLoad = p;
    }
    return this.#firstLoad;
  }

  /** Re-read every title already shown (at least one page per kind) and any active search. */
  async reload() {
    await Promise.all(KINDS.map((kind) => this.#run(kind, (list) => loadLibraryPages(kind, {
      ...this.#pageOpts,
      minItems: Math.max(list.items.length, 1),
    }))));
    if (this.searchResults.query) await this.searchLibrary(this.searchResults.query);
  }

  /** @param {LibraryKind} kind */
  loadMore(kind) {
    return this.#run(kind, async (list) => {
      if (!this.#fetched.has(kind)) return loadNextLibraryPage(kind, emptyLibraryList(), this.#pageOpts);
      return list.hasMore ? loadNextLibraryPage(kind, list, this.#pageOpts) : null;
    });
  }

  loadMoreMovies() { return this.loadMore('movies'); }
  loadMoreTv() { return this.loadMore('tv'); }

  /** @param {LibraryKind} kind */
  loadAll(kind) {
    return this.#run(kind, async (list, commit) => {
      let cur = this.#fetched.has(kind) ? list : emptyLibraryList();
      if (this.#fetched.has(kind) && !cur.hasMore) return null;
      do {
        cur = await loadNextLibraryPage(kind, cur, this.#pageOpts);
        if (cur.hasMore) commit(cur);
      } while (cur.hasMore);
      return cur;
    });
  }

  /**
   * Search titles on the server for every kind not fully loaded, so titles beyond the loaded pages
   * are found too. An empty query clears the search.
   *
   * @param {string} query
   */
  async searchLibrary(query) {
    const q = String(query || '').trim();
    const token = ++this.#searchToken;
    const gen = this.#generation;
    const pending = KINDS.filter((k) => !this.isComplete(k));
    if (!q || pending.length === 0) {
      this.searchResults = { ...emptySearch(), query: q };
      return;
    }
    this.searchResults = { ...this.searchResults, query: q, loading: true };
    const [movies, tv] = await Promise.all(KINDS.map((kind) => (pending.includes(kind)
      ? searchLibraryKind(kind, q, this.#pageOpts).then((l) => l.items, () => [])
      : Promise.resolve([]))));
    if (token !== this.#searchToken || gen !== this.#generation) return;
    this.searchResults = { query: q, movies, tv, loading: false };
  }

  /** Forget everything (sign-out); late answers from earlier requests are dropped. */
  reset() {
    this.#generation++;
    this.#searchToken++;
    this.#fetched.clear();
    this.#queues = { movies: Promise.resolve(), tv: Promise.resolve() };
    this.#firstLoad = null;
    this.movies = emptyLibraryList();
    this.tv = emptyLibraryList();
    this.busy = { movies: false, tv: false };
    this.ready = { movies: false, tv: false };
    this.failed = { movies: false, tv: false };
    this.searchResults = emptySearch();
    this.loaded = false;
  }
}

export const library = new LibraryStore();
