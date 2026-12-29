import { describe, it, expect, vi, beforeEach } from 'vitest';

let postResult = null;
let libraryMovies = [];
let libraryGate = null;
vi.mock('../api/client.js', () => {
  class ApiError extends Error {
    constructor(status, message, meta = {}) {
      super(message);
      this.status = status;
      this.body = meta.body;
    }
  }
  return {
    ApiError,
    apiErrorMessage: (err, fallback) => err?.body?.detail || fallback,
    apiGet: vi.fn(async () => null),
    apiDelete: vi.fn(async () => null),
    apiCollection: vi.fn(async (path) => {
      if (libraryGate) await libraryGate;
      const items = String(path).includes('/movies') ? libraryMovies : [];
      return { items, total: items.length };
    }),
    apiPost: vi.fn(async () => {
      if (postResult instanceof Error) throw postResult;
      return postResult;
    }),
  };
});

const { ApiError } = await import('../api/client.js');
const { discovery, buildOwnedKeys, buildRequestedKeys } = await import('./discovery.svelte.js');
const { library } = await import('./library.svelte.js');
const { session } = await import('./workspace.svelte.js');

const movie = (id) => ({ media_type: 'movie', tmdb_id: id, title: `Title ${id}`, year: 2024 });

describe('add and request results for the detail dialog', () => {
  beforeEach(() => {
    postResult = null;
  });

  it('returns the reason when a member request is refused, so the dialog can stay open', async () => {
    session.user = { id: 2, role: 'member' };
    postResult = new ApiError(429, 'quota', { body: { detail: 'weekly request quota reached (5/week)' } });
    expect(await discovery.quickRequest(movie(9101))).toBe('weekly request quota reached (5/week)');
  });

  it('returns true when a member request is sent', async () => {
    session.user = { id: 2, role: 'member' };
    postResult = { status: 'pending' };
    expect(await discovery.quickRequest(movie(9102))).toBe(true);
  });

  it('returns the reason when the owner cannot add a movie', async () => {
    session.user = { id: 1, role: 'owner' };
    postResult = new ApiError(400, 'bad', { body: { detail: 'no quality profile can be used' } });
    expect(await discovery.quickAdd(movie(9103))).toBe('no quality profile can be used');
  });

  it('returns true when the owner adds a movie', async () => {
    session.user = { id: 1, role: 'owner' };
    postResult = { id: 7 };
    expect(await discovery.quickAdd(movie(9104))).toBe(true);
  });
});

describe('titles the library already holds', () => {
  beforeEach(() => {
    postResult = null;
    discovery.reset();
    library.reset();
    session.user = { id: 1, role: 'owner' };
  });

  it('marks a title as in the library as soon as the owner adds it', async () => {
    const item = movie(9201);
    expect(discovery.inLibrary(item)).toBe(false);
    postResult = { id: 8 };
    expect(await discovery.quickAdd(item)).toBe(true);
    expect(discovery.requestedKeys['movie:9201']).toBe('in_library');
    expect(discovery.inLibrary(item)).toBe(true);
    expect(discovery.isRequested(item)).toBe(true);
  });

  it('marks a series the server says is already there', async () => {
    const show = { media_type: 'tv', tmdb_id: 9202, title: 'Show 9202' };
    postResult = new ApiError(409, 'dup', { body: { detail: 'series already exists' } });
    expect(await discovery.quickAdd(show)).not.toBe(true);
    expect(discovery.inLibrary(show)).toBe(true);
  });

  it('leaves a title unmarked when the add fails for another reason', async () => {
    const item = movie(9203);
    postResult = new ApiError(400, 'bad', { body: { detail: 'no quality profile can be used' } });
    await discovery.quickAdd(item);
    expect(discovery.inLibrary(item)).toBe(false);
  });

  it('reads the owner library with the feeds, so a title already there is marked after a reload', async () => {
    libraryMovies = [{ id: 5, tmdb_id: 9204, title: 'Title 9204' }];
    try {
      await discovery.load();
      await library.ensureLoaded();
      expect(discovery.inLibrary(movie(9204))).toBe(true);
      expect(discovery.inLibrary(movie(9205))).toBe(false);
    } finally {
      libraryMovies = [];
    }
  });

  it('keeps the mark of a just-added title while a fully read library is read again', async () => {
    libraryMovies = [{ id: 5, tmdb_id: 9210, title: 'Title 9210' }];
    try {
      await discovery.load();
      await library.ensureLoaded();
      expect(library.isComplete('movies')).toBe(true);
      const item = movie(9211);
      let open = () => {};
      libraryGate = new Promise((resolve) => { open = () => resolve(null); });
      postResult = { id: 9 };
      const adding = discovery.quickAdd(item);
      await new Promise((resolve) => setTimeout(resolve, 20));
      expect(discovery.inLibrary(item)).toBe(true);
      libraryGate = null;
      open();
      expect(await adding).toBe(true);
      expect(discovery.inLibrary(item)).toBe(false);
    } finally {
      libraryGate = null;
      libraryMovies = [];
    }
  });

  it('does not read the library list for a member, whose feeds already carry the mark', async () => {
    session.user = { id: 2, role: 'member' };
    const { apiCollection } = await import('../api/client.js');
    apiCollection.mockClear();
    await discovery.load();
    expect(apiCollection).not.toHaveBeenCalled();
    expect(discovery.inLibrary({ ...movie(9206), request_status: 'in_library' })).toBe(true);
  });

  it('reads the loaded library, and lets a library mark win over a request mark', () => {
    const owned = buildOwnedKeys([{ id: 1, tmdb_id: 11 }, { id: 2, tmdb_id: 0 }], [{ id: 3, tmdb_id: 22 }], {}, { movies: false, tv: false });
    expect(owned).toEqual({ 'movie:11': true, 'tv:22': true });
    const keys = buildRequestedKeys([{ status: 'pending', tmdb_id: 11, media_type: 'movie' }, { status: 'pending', tmdb_id: 33, media_type: 'movie' }], [], {}, owned);
    expect(keys).toEqual({ 'movie:11': 'in_library', 'movie:33': 'pending', 'tv:22': 'in_library' });
  });

  it('drops an added mark once the fully read library no longer has the title', () => {
    const added = { 'movie:44': /** @type {true} */ (true), 'tv:55': /** @type {true} */ (true) };
    expect(buildOwnedKeys([], [], added, { movies: false, tv: false })).toEqual({ 'movie:44': true, 'tv:55': true });
    expect(buildOwnedKeys([], [], added, { movies: true, tv: false })).toEqual({ 'tv:55': true });
    expect(buildOwnedKeys([{ id: 1, tmdb_id: 44 }], [], added, { movies: true, tv: true })).toEqual({ 'movie:44': true });
  });
});

describe('hiding a title', () => {
  beforeEach(() => {
    postResult = null;
    discovery.reset();
    session.user = { id: 2, role: 'member' };
  });

  it('returns false when the server refuses, so the poster can come back', async () => {
    postResult = new ApiError(500, 'down', { body: { detail: 'database is busy' } });
    expect(await discovery.addBlacklist(movie(9201), 'personal')).toBe(false);
    expect(discovery.lastHidden).toBe(null);
  });

  it('returns true once the title is hidden', async () => {
    postResult = { id: 3 };
    expect(await discovery.addBlacklist(movie(9202), 'personal')).toBe(true);
    expect(discovery.lastHidden.tmdb_id).toBe(9202);
  });
});
