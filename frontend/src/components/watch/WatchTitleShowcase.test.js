import { describe, it, expect } from 'vitest';
import { nextEpisode, openingSeason, themeAutoStarts } from './WatchTitleShowcase.svelte';

const theme = { available: true, audio_url: '/api/v1/player/theme?title_id=1' };

describe('theme song on a title page', () => {
  it('starts when the details arrive and the theme is on', () => {
    expect(themeAutoStarts({ theme, auto: true, muted: false, playRequested: false })).toBe(true);
  });

  it('stays silent when playback was started before the details arrived', () => {
    expect(themeAutoStarts({ theme, auto: true, muted: false, playRequested: true })).toBe(false);
  });

  it('stays silent when the theme is off, muted or missing', () => {
    expect(themeAutoStarts({ theme, auto: false, muted: false, playRequested: false })).toBe(false);
    expect(themeAutoStarts({ theme, auto: true, muted: true, playRequested: false })).toBe(false);
    expect(themeAutoStarts({ theme: { available: false, audio_url: '' }, auto: true, muted: false, playRequested: false })).toBe(false);
    expect(themeAutoStarts({ theme: undefined, auto: true, muted: false, playRequested: false })).toBe(false);
  });
});

describe('season tab a show opens on', () => {
  it('is the first numbered season when the show has Specials', () => {
    expect(openingSeason([{ season: 0 }, { season: 1 }, { season: 2 }])).toBe(1);
  });

  it('is Specials when there is nothing else', () => {
    expect(openingSeason([{ season: 0 }])).toBe(0);
  });

  it('is the first season on disk otherwise', () => {
    expect(openingSeason([{ season: 3 }, { season: 4 }])).toBe(3);
    expect(openingSeason([])).toBe(1);
  });
});

describe('the episode the big button plays', () => {
  const special = { season: 0, episode: 1 };
  const first = { season: 1, episode: 1 };

  it('is not a special while the show has numbered episodes', () => {
    expect(nextEpisode([special, first])).toBe(first);
    expect(nextEpisode([special, { ...first, completed: true }])).toMatchObject(first);
    expect(nextEpisode([special])).toBe(special);
    expect(nextEpisode([])).toBe(null);
  });

  it('is the one in progress, also when that is a special', () => {
    const started = { ...special, progress: 40 };
    expect(nextEpisode([started, first])).toBe(started);
  });
});
