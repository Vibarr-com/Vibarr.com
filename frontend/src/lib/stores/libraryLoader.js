// @ts-check
import { apiCollection } from '../api/client.js';

/** Rows per library request; the server accepts up to 1000. */
export const LIBRARY_PAGE_SIZE = 500;

/** @typedef {'movies' | 'tv'} LibraryKind */

/**
 * One kind of library title loaded so far. `offset` is the server offset of the next page; it moves by
 * the rows each page returned, so a page that only repeats known titles still advances.
 *
 * @typedef {{ items: any[], total: number, offset: number, hasMore: boolean }} LibraryList
 */

/**
 * @typedef {(path: string, options?: { signal?: AbortSignal }) => Promise<{ items: any[], total: number }>} CollectionFetcher
 */

/**
 * @typedef {{ query?: string, pageSize?: number, fetchCollection?: CollectionFetcher, signal?: AbortSignal }} PageOptions
 */

const ENDPOINTS = /** @type {const} */ ({
  movies: { path: '/api/v1/movies', params: { compact: '1' } },
  tv: { path: '/api/v1/tv', params: { summary: '1', compact: '1' } },
});

/** @returns {LibraryList} */
export function emptyLibraryList() {
  return { items: [], total: 0, offset: 0, hasMore: false };
}

/**
 * @param {LibraryKind} kind
 * @param {{ offset?: number, limit?: number, query?: string }} [opts]
 */
export function libraryPagePath(kind, { offset = 0, limit = LIBRARY_PAGE_SIZE, query = '' } = {}) {
  const ep = ENDPOINTS[kind];
  const params = new URLSearchParams(ep.params);
  const q = query.trim();
  if (q) params.set('q', q);
  params.set('limit', String(limit));
  params.set('offset', String(offset));
  return `${ep.path}?${params}`;
}

/**
 * Append one fetched page, skipping titles already present (the list can shift while it is paged).
 *
 * @param {LibraryList} list
 * @param {{ items: any[], total: number }} page
 * @returns {LibraryList}
 */
export function appendLibraryPage(list, page) {
  const seen = new Set(list.items.map((it) => it?.id));
  const items = list.items.slice();
  for (const it of page.items) {
    if (it && seen.has(it.id)) continue;
    seen.add(it?.id);
    items.push(it);
  }
  const offset = list.offset + page.items.length;
  const total = Math.max(Number(page.total) || 0, items.length);
  return { items, total, offset, hasMore: page.items.length > 0 && offset < total };
}

/** A page read that has not answered by then fails, so the screen offers a retry. */
export const LIBRARY_PAGE_TIMEOUT_MS = 30000;

/**
 * Fetch the page after `list` and return the extended list.
 *
 * @param {LibraryKind} kind
 * @param {LibraryList} list
 * @param {PageOptions} [opts]
 * @returns {Promise<LibraryList>}
 */
export async function loadNextLibraryPage(kind, list, opts = {}) {
  const { query = '', pageSize = LIBRARY_PAGE_SIZE, fetchCollection = apiCollection, signal } = opts;
  const path = libraryPagePath(kind, { offset: list.offset, limit: pageSize, query });
  const page = await fetchCollection(path, { signal, timeoutMs: LIBRARY_PAGE_TIMEOUT_MS });
  return appendLibraryPage(list, page);
}

/**
 * Load pages from the start until at least `minItems` titles are held or the server has no more.
 * The default loads every page.
 *
 * @param {LibraryKind} kind
 * @param {PageOptions & { minItems?: number }} [opts]
 * @returns {Promise<LibraryList>}
 */
export async function loadLibraryPages(kind, opts = {}) {
  const { minItems = Infinity, ...pageOpts } = opts;
  let list = await loadNextLibraryPage(kind, emptyLibraryList(), pageOpts);
  while (list.hasMore && list.items.length < minItems) {
    list = await loadNextLibraryPage(kind, list, pageOpts);
  }
  return list;
}

/**
 * Every title of one kind whose name matches `query`, searched on the server across all pages.
 *
 * @param {LibraryKind} kind
 * @param {string} query
 * @param {PageOptions} [opts]
 * @returns {Promise<LibraryList>}
 */
export function searchLibraryKind(kind, query, opts = {}) {
  return loadLibraryPages(kind, { ...opts, query });
}

/**
 * Local filter used by the library view: title or year contains the text, ignoring case.
 *
 * @param {any} item
 * @param {string} query already trimmed and lower-cased
 */
export function matchesLibraryQuery(item, query) {
  if (!query) return true;
  return String(item?.title || '').toLowerCase().includes(query) || String(item?.year || '').includes(query);
}

const titleCollator = new Intl.Collator(undefined, { numeric: true, sensitivity: 'base' });

/**
 * Sort order for library titles: "Show 2" before "Show 10", letter case ignored.
 *
 * @param {unknown} a
 * @param {unknown} b
 */
export function compareTitles(a, b) {
  return titleCollator.compare(String(a ?? ''), String(b ?? ''));
}

/**
 * Titles from `primary` followed by any from `extra` not already present.
 *
 * @param {any[]} primary
 * @param {any[]} extra
 */
export function mergeById(primary, extra) {
  if (!extra?.length) return primary;
  const seen = new Set(primary.map((it) => it.id));
  const out = primary.slice();
  for (const it of extra) {
    if (!seen.has(it.id)) {
      seen.add(it.id);
      out.push(it);
    }
  }
  return out;
}
