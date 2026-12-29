import { describe, it, expect, vi, beforeEach } from 'vitest';
import { readFileSync } from 'node:fs';

const source = readFileSync(new URL('./DiscoverView.svelte', import.meta.url), 'utf8');

const titles = (...ids) => ids.map((id) => ({ media_type: 'movie', tmdb_id: id }));
const ids = (items) => items.map((it) => it.tmdb_id);

/** Runs the view's own quick-hide handler; `during` changes the screen while the request is out. */
async function quickHide(answer, during = '') {
  const start = source.indexOf('function itemKey(it)');
  const body = source.slice(start, source.indexOf('  const titles = {', start));
  const run = new Function('onQuickBlacklist', 'titles', `
    let locallyHidden = {}; let smartOverride = null;
    let pageItems = titles(1, 2, 3); let results = titles(1, 2);
    ${body}
    const done = quickHide(titles(2)[0]);
    ${during}
    return done.then(() => ({ wall: pageItems.filter((it) => !locallyHidden[itemKey(it)]), results }));
  `);
  const out = await run(async () => answer, titles);
  return { wall: ids(out.wall), results: ids(out.results) };
}

describe('hiding a poster on the Discover pages', () => {
  it('takes the poster off the screen', async () => {
    expect(await quickHide(true)).toEqual({ wall: [1, 3], results: [1] });
  });

  it('puts the poster back when the title could not be hidden', async () => {
    expect(await quickHide(false)).toEqual({ wall: [1, 2, 3], results: [1, 2] });
  });

  it('keeps what loaded meanwhile when the title could not be hidden', async () => {
    const during = 'pageItems = [...pageItems, ...titles(4)]; results = titles(8, 9);';
    expect(await quickHide(false, during)).toEqual({ wall: [1, 2, 3, 4], results: [8, 9] });
  });
});

describe('the wall when fresh feeds arrive', () => {
  const start = source.indexOf('    const m = mode;');
  const onChange = source.slice(start, source.indexOf('\n  });\n', start));
  let state;

  /** Runs the view's own wall reset against plain values. */
  const run = (change) => {
    Object.assign(state, change);
    new Function('state', `with (state) { (() => { ${onChange} })(); }`)(state);
  };

  beforeEach(() => {
    state = {
      mode: 'discover', sortBy: 'popular', genre: '', minRating: '', era: '', hideOwned: false, mediaScope: 'both',
      popularMovies: [], popularTV: [], trending: [], isKid: false, smartVariant: 0, smartOverride: null,
      pageItems: [], pageNum: 1, hasMore: true, loadingPage: false, loadMoreError: '', wallSeq: 0, wallAbort: null, wallKey: '',
      savePrefs: () => {}, getLang: () => 'en', untrack: (fn) => fn(), fetchWallPage: vi.fn(), shuffleSmartHunt: vi.fn(),
    };
  });

  it.each([['discover', 'trending'], ['movies', 'popularMovies'], ['tv', 'popularTV']])(
    'keeps every page scrolled through on %s', (mode, feed) => {
      run({ mode, [feed]: titles(1, 2) });
      expect(ids(state.pageItems)).toEqual([1, 2]);
      run({ pageItems: titles(1, 2, 3, 4), pageNum: 2, [feed]: titles(1, 9) });
      expect(ids(state.pageItems)).toEqual([1, 2, 3, 4]);
      expect(state.pageNum).toBe(2);
    });

  it('keeps a filtered wall instead of fetching it again', () => {
    run({ mode: 'movies', genre: '28', popularMovies: titles(1) });
    expect(state.fetchWallPage).toHaveBeenCalledTimes(1);
    run({ pageItems: titles(5, 6), pageNum: 1, loadingPage: false, popularMovies: titles(1, 2) });
    expect(ids(state.pageItems)).toEqual([5, 6]);
    expect(state.fetchWallPage).toHaveBeenCalledTimes(1);
  });

  it('starts over when a filter, the page or the signed-in person changes', () => {
    run({ mode: 'movies', popularMovies: titles(1, 2) });
    run({ pageItems: titles(1, 2, 3), pageNum: 2, genre: '28' });
    expect(state.pageItems).toEqual([]);
    run({ pageItems: titles(5), pageNum: 2, genre: '', mode: 'tv', popularTV: titles(7) });
    expect(ids(state.pageItems)).toEqual([7]);
    run({ pageItems: titles(7, 8), pageNum: 2, popularTV: [] });
    expect(state.pageItems).toEqual([]);
  });
});

describe('a child profile on a browser where filters were saved', () => {
  const saved = { sortBy: 'top_rated', genre: '28', minRating: '7', era: '1990s', hideOwned: true };

  it('keeps the picked titles on the wall', () => {
    const start = source.indexOf('    const m = mode;');
    const onChange = source.slice(start, source.indexOf('\n  });\n', start));
    const state = {
      mode: 'discover', ...saved, mediaScope: 'both',
      popularMovies: [], popularTV: [], trending: titles(1, 2), isKid: true, smartVariant: 0, smartOverride: null,
      pageItems: [], pageNum: 0, hasMore: true, loadingPage: false, loadMoreError: '', wallSeq: 0, wallAbort: null, wallKey: '',
      savePrefs: () => {}, getLang: () => 'en', untrack: (fn) => fn(), fetchWallPage: vi.fn(), shuffleSmartHunt: vi.fn(),
    };
    new Function('state', `with (state) { (() => { ${onChange} })(); }`)(state);
    expect(ids(state.pageItems)).toEqual([1, 2]);
    expect(state.fetchWallPage).not.toHaveBeenCalled();
    expect(state.shuffleSmartHunt).not.toHaveBeenCalled();
  });

  it('asks the server for the whole list', () => {
    const start = source.indexOf('  function wallEndpoint(');
    const body = source.slice(start, source.indexOf('  async function fetchWallPage(', start));
    const endpoint = (isKid, mode) => new Function('state', 'mode', `with (state) { ${body} return wallEndpoint(mode, 1); }`)(
      { ...saved, isKid, mediaScope: 'both', getLang: () => 'en' }, mode);
    expect(endpoint(true, 'discover')).toBe('/api/v1/discover/trending?page=1&lang=en');
    expect(endpoint(true, 'movies')).toBe('/api/v1/discover/movies?page=1&lang=en');
    expect(endpoint(false, 'movies')).toContain('hide_owned=1');
    expect(endpoint(false, 'movies')).toContain('genre=28');
  });

  it('does not shuffle with the saved filter', () => {
    const start = source.indexOf('  async function shuffleSmartHunt(');
    const body = source.slice(start, source.indexOf('  onDestroy(', start));
    expect(body).toContain("if (hideOwned && !isKid) params.set('hide_owned', '1');");
  });
});
