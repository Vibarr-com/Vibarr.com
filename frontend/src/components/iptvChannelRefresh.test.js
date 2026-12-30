import { describe, it, expect } from 'vitest';
import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';

const source = readFileSync(fileURLToPath(new URL('./IptvPanel.svelte', import.meta.url)), 'utf8');

function fn(name) {
  return source.match(new RegExp(`\\n  (?:async )?function ${name}\\([\\s\\S]*?\\n  }\\n`))[0];
}

// The channel list of a panel whose server holds a 20,000 channel playlist.
function panel() {
  const all = Array.from({ length: 20000 }, (_, i) => ({ id: i + 1 }));
  const fetch = async (url) => {
    const q = new URL(url, 'http://localhost').searchParams;
    const offset = Number(q.get('offset'));
    return {
      ok: true,
      headers: new Headers({ 'X-Total-Count': String(all.length) }),
      json: async () => all.slice(offset, offset + Number(q.get('limit'))),
    };
  };
  return new Function('fetch', `
    let channels = [], current = null, channelReqSeq = 0, matchedTotal = 0, totalChannels = 20000;
    let loading = false, loadingMore = false, loadError = '', groupFilter = '', favOnly = false, query = '';
    const isOwner = false, showHidden = false, hasActiveFilters = false, t = (s) => s;
    const loadSummary = async () => {};
    const tune = (c) => { current = c; };
    ${source.match(/\n  const PAGE_STEP = .*\n/)[0]}
    ${fn('loadChannels')}
    ${fn('step')}
    return { loadChannels, step, tune, list: () => channels, playing: () => current };
  `)(fetch);
}

describe('Live TV channel list refresh', () => {
  it('keeps every channel the viewer has loaded, so Next stays next to the one playing', async () => {
    const tv = panel();
    await tv.loadChannels();
    while (tv.list().length < 720) await tv.loadChannels(true, { append: true, refreshSummary: false });
    tv.tune(tv.list()[699]);

    await tv.loadChannels(true);

    expect(tv.list()).toHaveLength(720);
    tv.step(1);
    expect(tv.playing().id).toBe(701);
  });

  it('starts at the first page again when the viewer reloads the list', async () => {
    const tv = panel();
    await tv.loadChannels();
    await tv.loadChannels(true, { append: true, refreshSummary: false });
    await tv.loadChannels();
    expect(tv.list()).toHaveLength(120);
  });
});
