import { describe, it, expect, vi } from 'vitest';
import { readFileSync } from 'node:fs';

const source = readFileSync(new URL('./MediaDetailModal.svelte', import.meta.url), 'utf8');

/** Runs the window's own hide handler with stand-ins for what it calls. */
async function hide(result) {
  const start = source.indexOf('async function doBlacklist(scope)');
  const body = source.slice(start, source.indexOf('\n  }\n', start) + 4);
  const close = vi.fn();
  const run = new Function('item', 'onBlacklist', 'handleClose', 't', `
    let busy = false; let actionError = '';
    ${body}
    return doBlacklist('personal').then(() => ({ busy, actionError }));
  `);
  const state = await run({ tmdb_id: 1 }, async () => result, close, (s) => s);
  return { ...state, closed: close.mock.calls.length > 0 };
}

describe('hiding a title from the detail window', () => {
  it('stays open with the reason when the title could not be hidden', async () => {
    expect(await hide(false)).toEqual({ busy: false, actionError: 'Could not update blacklist.', closed: false });
  });

  it('closes when the title was hidden', async () => {
    expect(await hide(true)).toEqual({ busy: false, actionError: '', closed: true });
  });
});

describe('quality choices for a movie', () => {
  const start = source.indexOf('    const cur = item;');
  const onItem = source.slice(start, source.indexOf('if (!cur ||', start));
  const defaults = { slotAny: true, slot4k: false, slot1080: false, slotDirectors: false };
  const ticked = { slotAny: false, slot4k: true, slot1080: true, slotDirectors: true };
  const slots = ({ slotAny, slot4k, slot1080, slotDirectors }) => ({ slotAny, slot4k, slot1080, slotDirectors });

  /** Runs the window's per-title reset against plain values. */
  function open(state, item) {
    state.item = item;
    new Function('state', `with (state) { ${onItem} }`)(new Proxy(state, { has: (_, k) => typeof k === 'string' }));
  }

  it('start at their defaults for every title opened', () => {
    const state = { ...defaults, slotsFor: '', stopThemeAudio: () => {} };
    open(state, { media_type: 'movie', tmdb_id: 1 });
    Object.assign(state, ticked);
    open(state, { media_type: 'movie', tmdb_id: 2 });
    expect(slots(state)).toEqual(defaults);
  });

  it('stay as ticked when the same title is refreshed', () => {
    const state = { ...defaults, slotsFor: '', stopThemeAudio: () => {} };
    open(state, { media_type: 'movie', tmdb_id: 1 });
    Object.assign(state, ticked);
    open(state, { media_type: 'movie', tmdb_id: 1, rating: 7 });
    expect(slots(state)).toEqual(ticked);
  });

  it('keeps a half-written report and the picked episodes when the same title is refreshed', () => {
    const state = { ...defaults, slotsFor: '', stopThemeAudio: () => {} };
    open(state, { media_type: 'tv', tmdb_id: 1 });
    const typed = { showIssueDrawer: true, issueDescription: 'No sound', pickedSeasons: [2], pickedEpisodes: [3, 4], tvMode: 'episode', expandedDetails: true };
    Object.assign(state, typed);
    open(state, { media_type: 'tv', tmdb_id: 1, rating: 7 });
    expect(state).toMatchObject(typed);
  });

  it('clears the report and the picked episodes for another title', () => {
    const state = { ...defaults, slotsFor: '', stopThemeAudio: () => {} };
    open(state, { media_type: 'tv', tmdb_id: 1 });
    Object.assign(state, { issueDescription: 'No sound', pickedEpisodes: [3, 4], tvMode: 'episode' });
    open(state, { media_type: 'tv', tmdb_id: 2 });
    expect(state).toMatchObject({ issueDescription: '', pickedEpisodes: [], tvMode: 'title' });
  });

  it('leaves the theme playing when the same title is refreshed', () => {
    let stops = 0;
    const state = { ...defaults, slotsFor: '', stopThemeAudio: () => { stops++; } };
    open(state, { media_type: 'movie', tmdb_id: 1 });
    open(state, { media_type: 'movie', tmdb_id: 1, rating: 7 });
    expect(stops).toBe(1);
  });
});

describe('ticking auto-request on a watchlist title', () => {
  /** Runs the window's own save with a stand-in for the server's answer. */
  async function save(answer) {
    const start = source.indexOf('async function saveWatchlistEntry(');
    const body = source.slice(start, source.indexOf('\n  }\n', start) + 4);
    const run = new Function('item', 'fetch', 'notifyWatchlistChanged', 't', `
      let watchlistBusy = false; let actionError = ''; let inWatchlist = false;
      let autoRequestWhenAvailable = true; const displayPoster = '';
      ${body}
      return saveWatchlistEntry(true).then(() => ({ watchlistBusy, actionError, inWatchlist, autoRequestWhenAvailable }));
    `);
    return run({ tmdb_id: 1, title: 'Sintel' }, async () => ({ ok: true, json: async () => answer }), () => {}, (s) => s);
  }

  it('shows why the request was refused and takes the tick away', async () => {
    expect(await save({ auto_request: false, auto_request_note: 'weekly request quota reached (1/week)' })).toEqual({
      watchlistBusy: false, actionError: 'weekly request quota reached (1/week)', inWatchlist: true, autoRequestWhenAvailable: false,
    });
  });

  it('keeps the tick when the request was made', async () => {
    expect(await save({ auto_request: true, auto_requested: true })).toEqual({
      watchlistBusy: false, actionError: '', inWatchlist: true, autoRequestWhenAvailable: true,
    });
  });
});
