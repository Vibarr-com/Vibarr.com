import { describe, it, expect } from 'vitest';
import {
  LIBRARY_PAGE_SIZE,
  appendLibraryPage,
  compareTitles,
  emptyLibraryList,
  libraryPagePath,
  loadLibraryPages,
  loadNextLibraryPage,
  matchesLibraryQuery,
  mergeById,
  searchLibraryKind,
} from './libraryLoader.js';
import { LibraryStore } from './library.svelte.js';

const LIBRARY_SIZE = 1100;

// A server holding 1,100 movies and 1,100 series, newest first, that honours limit/offset/q the
// same way the list endpoints do.
function fakeServer({ movies = LIBRARY_SIZE, series = LIBRARY_SIZE } = {}) {
  const make = (n, label) => Array.from({ length: n }, (_, i) => {
    const id = n - i;
    return { id, title: id === 1 ? `The First ${label} Ever Added` : `${label} ${String(id).padStart(4, '0')}`, year: 1990 + (id % 30) };
  });
  const rows = { '/api/v1/movies': make(movies, 'Movie'), '/api/v1/tv': make(series, 'Series') };
  const calls = [];
  const fetchCollection = async (path) => {
    calls.push(path);
    const url = new URL(path, 'http://vibarr.test');
    const all = rows[url.pathname];
    if (!all) throw new Error(`unexpected path ${path}`);
    const q = (url.searchParams.get('q') || '').toLowerCase();
    const matched = q ? all.filter((r) => r.title.toLowerCase().includes(q)) : all;
    const limit = Math.min(Number(url.searchParams.get('limit')), 1000);
    const offset = Number(url.searchParams.get('offset'));
    return { items: matched.slice(offset, offset + limit), total: matched.length };
  };
  return { fetchCollection, calls };
}

const ids = (list) => new Set(list.items.map((it) => it.id));

describe('library pagination', () => {
  it('asks for compact pages with limit, offset and an optional search', () => {
    expect(libraryPagePath('movies')).toBe('/api/v1/movies?compact=1&limit=500&offset=0');
    expect(libraryPagePath('tv', { offset: 1000, limit: 250, query: '  office ' }))
      .toBe('/api/v1/tv?summary=1&compact=1&q=office&limit=250&offset=1000');
  });

  it('keeps the total and reports more pages after the first 500 titles', async () => {
    const { fetchCollection } = fakeServer();
    const first = await loadNextLibraryPage('movies', emptyLibraryList(), { fetchCollection });
    expect(first.items).toHaveLength(LIBRARY_PAGE_SIZE);
    expect(first.total).toBe(LIBRARY_SIZE);
    expect(first.offset).toBe(500);
    expect(first.hasMore).toBe(true);
  });

  it('reaches all 1,100 movies and all 1,100 series page by page', async () => {
    const { fetchCollection, calls } = fakeServer();
    for (const kind of ['movies', 'tv']) {
      let list = emptyLibraryList();
      let pages = 0;
      do {
        list = await loadNextLibraryPage(kind, list, { fetchCollection });
        pages++;
      } while (list.hasMore);
      expect(pages).toBe(3);
      expect(list.items).toHaveLength(LIBRARY_SIZE);
      expect(ids(list).size).toBe(LIBRARY_SIZE);
      expect(list.total).toBe(LIBRARY_SIZE);
      expect(list.offset).toBe(LIBRARY_SIZE);
      expect(list.items.some((it) => it.id === 1)).toBe(true);
    }
    expect(calls).toHaveLength(6);
  });

  it('loads every page in one call when asked for all of them', async () => {
    const { fetchCollection } = fakeServer();
    const [movies, tv] = await Promise.all([
      loadLibraryPages('movies', { fetchCollection }),
      loadLibraryPages('tv', { fetchCollection }),
    ]);
    expect(ids(movies).size).toBe(LIBRARY_SIZE);
    expect(ids(tv).size).toBe(LIBRARY_SIZE);
    expect(movies.hasMore || tv.hasMore).toBe(false);
  });

  it('stops after the window that is already shown when reloading', async () => {
    const { fetchCollection, calls } = fakeServer();
    const list = await loadLibraryPages('movies', { fetchCollection, minItems: 600 });
    expect(list.items).toHaveLength(1000);
    expect(list.hasMore).toBe(true);
    expect(calls).toHaveLength(2);
  });

  it('finds titles beyond the first 500 through the server search', async () => {
    const { fetchCollection, calls } = fakeServer();
    const oldestMovie = await searchLibraryKind('movies', 'first movie ever', { fetchCollection });
    expect(oldestMovie.items.map((m) => m.id)).toEqual([1]);
    const oldestSeries = await searchLibraryKind('tv', 'The First Series', { fetchCollection });
    expect(oldestSeries.items.map((s) => s.id)).toEqual([1]);
    expect(calls.every((p) => p.includes('q='))).toBe(true);

    // "Series 0" matches ids 1-999 except the renamed first one: two pages, every match returned.
    const broad = await searchLibraryKind('tv', 'Series 0', { fetchCollection });
    expect(broad.items).toHaveLength(998);
    expect(broad.hasMore).toBe(false);
  });

  it('advances past a page that only repeats known titles and stops on an empty page', () => {
    const start = { items: [{ id: 5 }, { id: 4 }], total: 4, offset: 2, hasMore: true };
    const repeated = appendLibraryPage(start, { items: [{ id: 4 }], total: 4 });
    expect(repeated.items).toHaveLength(2);
    expect(repeated.offset).toBe(3);
    expect(repeated.hasMore).toBe(true);
    const empty = appendLibraryPage(repeated, { items: [], total: 4 });
    expect(empty.hasMore).toBe(false);
  });

  it('matches title or year locally and merges search hits without duplicates', () => {
    expect(matchesLibraryQuery({ title: 'Heat', year: 1995 }, 'hea')).toBe(true);
    expect(matchesLibraryQuery({ title: 'Heat', year: 1995 }, '1995')).toBe(true);
    expect(matchesLibraryQuery({ title: 'Heat', year: 1995 }, 'ronin')).toBe(false);
    expect(mergeById([{ id: 1 }, { id: 2 }], [{ id: 2 }, { id: 3 }]).map((x) => x.id)).toEqual([1, 2, 3]);
  });
});

describe('library store with 1,100 movies and 1,100 series', () => {
  it('tracks totals and offsets, then loads more until every title is held', async () => {
    const { fetchCollection } = fakeServer();
    const store = new LibraryStore({ fetchCollection });
    await store.ensureLoaded();
    expect(store.loaded).toBe(true);
    expect(store.movies.items).toHaveLength(500);
    expect(store.tv.items).toHaveLength(500);
    expect(store.moviesTotal).toBe(LIBRARY_SIZE);
    expect(store.tvTotal).toBe(LIBRARY_SIZE);
    expect(store.moviesHasMore).toBe(true);
    expect(store.tvHasMore).toBe(true);
    expect(store.moviesOffset).toBe(500);

    await store.loadMoreMovies();
    await store.loadMoreMovies();
    expect(store.movies.items).toHaveLength(LIBRARY_SIZE);
    expect(store.moviesHasMore).toBe(false);
    expect(await store.loadMoreMovies()).toBe(false);

    await store.loadAll('tv');
    expect(ids(store.tv).size).toBe(LIBRARY_SIZE);
    expect(store.tvHasMore).toBe(false);
    expect(store.isComplete('movies') && store.isComplete('tv')).toBe(true);
  });

  it('searches the server while titles are still unloaded and keeps the loaded window on reload', async () => {
    const { fetchCollection, calls } = fakeServer();
    const store = new LibraryStore({ fetchCollection });
    await store.ensureLoaded();
    await store.searchLibrary('The First');
    expect(store.searchResults.query).toBe('The First');
    expect(store.searchResults.movies.map((m) => m.id)).toEqual([1]);
    expect(store.searchResults.tv.map((s) => s.id)).toEqual([1]);

    await store.loadAll('movies');
    calls.length = 0;
    await store.reload();
    expect(store.movies.items).toHaveLength(LIBRARY_SIZE);
    expect(store.tv.items).toHaveLength(500);
    // Movies are complete, so the repeated search only asks the server about TV.
    expect(calls.filter((p) => p.includes('q=')).every((p) => p.startsWith('/api/v1/tv'))).toBe(true);
    expect(store.searchResults.movies).toEqual([]);

    await store.searchLibrary('');
    expect(store.searchResults.query).toBe('');
  });

  it('drops pages that arrive after a reset', async () => {
    const { fetchCollection } = fakeServer();
    let release;
    const gate = new Promise((r) => { release = r; });
    const slow = async (path, opts) => { await gate; return fetchCollection(path, opts); };
    const store = new LibraryStore({ fetchCollection: slow });
    const pending = store.ensureLoaded();
    store.reset();
    release();
    await pending;
    expect(store.loaded).toBe(false);
    expect(store.movies.items).toHaveLength(0);
  });
});

describe('library store when the server cannot answer', () => {
  it('reports a failed first load instead of an empty library, and clears it once a retry works', async () => {
    const { fetchCollection: real } = fakeServer({ movies: 3, series: 2 });
    let down = true;
    const fetchCollection = async (path) => {
      if (down) throw new TypeError('Cannot reach the Vibarr server.');
      return real(path);
    };
    const store = new LibraryStore({ fetchCollection });
    expect(store.ready).toEqual({ movies: false, tv: false });
    await store.ensureLoaded();
    expect(store.failed).toEqual({ movies: true, tv: true });
    expect(store.ready).toEqual({ movies: false, tv: false });
    down = false;
    await store.ensureLoaded();
    expect(store.failed).toEqual({ movies: false, tv: false });
    expect(store.ready).toEqual({ movies: true, tv: true });
    expect(store.movies.items).toHaveLength(3);
  });
});

describe('library page reads', () => {
  it('give up after a time limit so a hung server ends in a retry, not an endless loading card', async () => {
    let seen = null;
    const fetchCollection = async (_path, opts) => { seen = opts; return { items: [], total: 0 }; };
    await loadNextLibraryPage('movies', emptyLibraryList(), { fetchCollection });
    expect(seen.timeoutMs).toBeGreaterThan(0);
    expect(seen.timeoutMs).toBeLessThanOrEqual(60000);
  });
});

describe('compareTitles', () => {
  it('orders numbers inside titles by value and ignores letter case', () => {
    const titles = ['Show 10', 'show 1', 'Show 2', 'Alien', 'alien 3', 'Aliens'];
    expect([...titles].sort(compareTitles)).toEqual(['Alien', 'alien 3', 'Aliens', 'show 1', 'Show 2', 'Show 10']);
  });

  it('treats a missing title as empty', () => {
    expect(compareTitles(undefined, 'A')).toBeLessThan(0);
  });
});
