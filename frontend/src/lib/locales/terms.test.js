import { describe, it, expect } from 'vitest';
import cs from './cs.js';
import pl from './pl.js';
import ru from './ru.js';
import hu from './hu.js';
import sv from './sv.js';
import uk from './uk.js';

// "Grab" means sending a release to the downloader. These stems mean to seize or intercept.
const wrongStem = {
  cs: /převz|převezm|přebír/i,
  pl: /przechwy/i,
  ru: /захват|захвач/i,
  uk: /захоп/i,
};
const locales = { cs, pl, ru, uk };

describe('locale wording for grabbing a release', () => {
  for (const [code, map] of Object.entries(locales)) {
    it(`${code}: uses the download word, never "seize"`, () => {
      const bad = Object.entries(map)
        .filter(([k, v]) => /\bgrab/i.test(k) && wrongStem[code].test(v))
        .map(([k, v]) => `${k} => ${v}`);
      expect(bad).toEqual([]);
    });
  }
});

// Each language has one word for seeding and one for torrent peers; these are the strays.
const strayTorrentWord = {
  cs: /sdílen/i,
  hu: /megoszt|partner|társ/i,
  pl: /udostępn/i,
  sv: /delning|förhållande/i,
};
const torrentLocales = { cs, hu, pl, sv };

describe('locale wording for seeding and peers', () => {
  for (const [code, map] of Object.entries(torrentLocales)) {
    it(`${code}: one word for seeding, ratio and peers`, () => {
      const bad = Object.entries(map)
        .filter(([k, v]) => (/\bseed|zero-peer|swarm peers/i.test(k) || ['Ratio', 'peers', 'Peers'].includes(k)) && strayTorrentWord[code].test(v))
        .map(([k, v]) => `${k} => ${v}`);
      expect(bad).toEqual([]);
    });
  }
});

// In the library "Grabbed" is a title still on its way; it must not read like "Downloaded".
describe('locale wording for the grabbed status', () => {
  for (const [code, map] of Object.entries({ cs, hu, pl, ru, sv, uk })) {
    it(`${code}: "Grabbed" does not read the same as "Downloaded"`, () => {
      expect(map.Grabbed.toLowerCase()).not.toBe(map.Downloaded.toLowerCase());
      expect(map.grabbed.toLowerCase()).not.toBe(map.Downloaded.toLowerCase());
    });
  }
});

describe('locale labels read right where they are shown', () => {
  it('"Guide" on the player is the TV guide, not a manual', () => {
    expect(ru.Guide).toBe(ru['TV Guide']);
    expect(uk.Guide).toBe(uk['TV Guide']);
    expect(cs.Guide).toBe(cs['TV Guide']);
  });

  it('"Agenda" on the calendar is a schedule, not a meeting agenda', () => {
    expect(ru.Agenda).not.toMatch(/повестк/i);
    expect(uk.Agenda).not.toMatch(/порядок денний/i);
  });

  it('Ukrainian keeps one word for a release and for the recycle bin', () => {
    const bad = Object.entries(uk)
      .filter(
        ([k, v]) =>
          (/\brelease/i.test(k) && /strike|blocklist|grabbing|release (search )?quer/i.test(k) && /випуск/i.test(v)) ||
          (/recycle bin/i.test(k) && /смітник/i.test(v)),
      )
      .map(([k, v]) => `${k} => ${v}`);
    expect(bad).toEqual([]);
  });

  it('Hungarian "Hunt" is a search and "Server min" is a minimum', () => {
    const hunts = Object.entries(hu).filter(([k, v]) => /\bhunt\b/i.test(k) && /vadász/i.test(v));
    expect(hunts).toEqual([]);
    expect(hu['Server min']).not.toMatch(/perc/i);
  });
});
