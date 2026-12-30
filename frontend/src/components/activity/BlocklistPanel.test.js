import { describe, it, expect } from 'vitest';
import { render } from 'svelte/server';
import BlocklistPanel, { fetchBlocklistPage, BLOCKLIST_PAGE_SIZE } from './BlocklistPanel.svelte';

/** A server holding `total` blocked releases, newest first. @param {number} total @param {string[]} urls */
function server(total, urls) {
  return async (/** @type {string} */ url) => {
    urls.push(url);
    const q = new URL(url, 'http://localhost').searchParams;
    const limit = Number(q.get('limit') || 100);
    const offset = Number(q.get('offset') || 0);
    const all = Array.from({ length: total }, (_, i) => ({ id: total - i, release_title: `Release ${total - i}` }));
    return { ok: true, json: async () => ({ items: all.slice(offset, offset + limit), total, limit, offset }) };
  };
}

describe('blocklist paging', () => {
  it('reaches the oldest of 250 blocked releases', async () => {
    const out = await fetchBlocklistPage(Math.ceil(250 / BLOCKLIST_PAGE_SIZE), '', server(250, []));
    expect(out?.total).toBe(250);
    expect(out?.items.at(-1)?.id).toBe(1);
  });

  it('sends the search text to the server', async () => {
    /** @type {string[]} */
    const urls = [];
    await fetchBlocklistPage(1, ' Tom & Co ', server(3, urls));
    expect(new URL(urls[0], 'http://localhost').searchParams.get('q')).toBe('Tom & Co');
  });

  it('steps back when the last row of the last page was removed', async () => {
    const out = await fetchBlocklistPage(3, '', server(BLOCKLIST_PAGE_SIZE * 2, []));
    expect(out?.page).toBe(2);
    expect(out?.items).toHaveLength(BLOCKLIST_PAGE_SIZE);
  });

  it('reports a failed load instead of an empty list', async () => {
    expect(await fetchBlocklistPage(1, '', async () => ({ ok: false }))).toBe(null);
  });

  it('shows the search box and how much of the list is on screen', () => {
    const blocklist = Array.from({ length: 3 }, (_, i) => ({ id: i + 1, release_title: `Release ${i + 1}` }));
    const { body } = render(BlocklistPanel, { props: { blocklist, newBlockTitle: '', newBlockReason: '', loadBlocklist: async () => {}, onNotice: () => {} } });
    expect(body).toContain('id="blocklist-search"');
    expect(body).toContain('1–3 of 3');
  });
});
