import { describe, it, expect } from 'vitest';
import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';

const source = readFileSync(fileURLToPath(new URL('./LibraryView.svelte', import.meta.url)), 'utf8');

function fn(name) {
  return source.match(new RegExp(`\\n  (?:async )?function ${name}\\([\\s\\S]*?\\n  }\\n`))?.[0] ?? '';
}

// The page's own window code over a server library of `total` titles, with 500 loaded and shown.
function page(total) {
  const observers = [];
  class FakeObserver {
    constructor(seen) { this.seen = seen; this.live = false; observers.push(this); }
    observe() { this.live = true; }
    disconnect() { this.live = false; }
  }
  const run = new Function('IntersectionObserver', 'total', `
    let movieLimit = 500, tvLimit = 500, growMovies = false, growTV = false;
    const filteredMovies = { length: 500 }, filteredTV = { length: 500 };
    const lists = { movies: filteredMovies, tv: filteredTV };
    const library = {
      loadAll: async (kind) => { lists[kind].length = total; },
      loadMore: async (kind) => { lists[kind].length = Math.min(total, lists[kind].length + 500); },
    };
    ${fn('loadFromServer')}
    ${fn('growInView')}
    return { loadFromServer, growInView: typeof growInView === 'function' ? growInView : null, limits: () => ({ movies: movieLimit, tv: tvLimit }) };
  `)(FakeObserver, total);
  return { ...run, observers };
}

describe('large library window', () => {
  it.each(['movies', 'tv'])('draws only a few more %s after Show all, however many were loaded', async (kind) => {
    const p = page(15000);
    await p.loadFromServer(kind, true);
    expect(p.limits()[kind]).toBe(560);
  });

  it('draws only a few more titles after Load More', async () => {
    const p = page(15000);
    await p.loadFromServer('movies', false);
    expect(p.limits()).toEqual({ movies: 560, tv: 500 });
  });

  it.each(['movies', 'tv'])('draws the next %s each time the end of the list comes into view', async (kind) => {
    const p = page(15000);
    expect(p.growInView(kind)({})).toBeUndefined();
    await p.loadFromServer(kind, true);
    const stop = p.growInView(kind)({});
    const [obs] = p.observers;
    expect(obs.live).toBe(true);
    obs.seen([{ isIntersecting: false }]);
    expect(p.limits()[kind]).toBe(560);
    obs.seen([{ isIntersecting: true }]);
    expect(p.limits()[kind]).toBe(620);
    stop();
    expect(obs.live).toBe(false);
  });

  it('watches the end of both lists', () => {
    expect(source).toContain("{@attach growInView('movies')}");
    expect(source).toContain("{@attach growInView('tv')}");
  });
});
