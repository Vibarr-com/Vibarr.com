import { describe, it, expect } from 'vitest';
import { createRawSnippet } from 'svelte';
import { render } from 'svelte/server';
import CompactTransferTable, { canReorder, canPrioritize, removeDisarmDelay, REMOVE_DISARM_MS } from './CompactTransferTable.svelte';

const usenet = { client_id: 1, external_id: 'u1', title: 'Usenet job', state: 'downloading', protocol: 'usenet', queue_position: 0, caps: { pause: true, reorder: true, priorities: ['force', 'high', 'normal', 'low'] } };
const torrent = { client_id: 2, external_id: 't1', title: 'Torrent job', state: 'downloading', protocol: 'torrent', queue_position: 1, caps: { pause: true, reorder: false } };

const empty = createRawSnippet(() => ({ render: () => '<span></span>' }));

/** @param {any[]} items @param {Record<string, any>} [extra] */
function html(items, extra = {}) {
  return render(CompactTransferTable, {
    props: {
      liveItems: items, filteredLiveItems: items, pageItems: items, selectedItems: [],
      liveStats: { active_count: items.length, unpacking_count: 0, paused_count: 0 },
      isOwner: true, canDragReorder: true, dlSearch: '', dlFilter: 'active', dlSortBy: 'queue', dlSortDir: 'asc',
      density: 'compact', selectedKeys: {}, bulkRemovePrompt: false, removePromptKey: '',
      controlItem: () => {}, runSelected: () => {}, clearSelection: () => {}, moveToPosition: () => {}, runImportSweep: () => {},
      pager: empty, noMatches: empty, ...extra,
    },
  }).body;
}

describe('compact queue controls follow what the download client supports', () => {
  it('knows which rows can be moved or given a priority', () => {
    expect(canReorder(usenet)).toBe(true);
    expect(canPrioritize(usenet)).toBe(true);
    expect(canReorder(torrent)).toBe(false);
    expect(canPrioritize(torrent)).toBe(false);
    expect(canReorder({})).toBe(false);
    expect(canPrioritize({ caps: { priorities: [] } })).toBe(false);
  });

  it('shows the drag grip only on rows that can be reordered', () => {
    expect(html([usenet]).includes('ct-grip')).toBe(true);
    expect(html([torrent]).includes('ct-grip')).toBe(false);
    expect(html([usenet, torrent]).match(/class="ct-grip/g)).toHaveLength(1);
  });

  it('leaves move and priority out of the bulk strip when no selected row supports them', () => {
    const withUsenet = html([usenet, torrent], { selectedItems: [usenet, torrent] });
    expect(withUsenet.includes('dl-compact-bulk-prio')).toBe(true);
    expect(withUsenet.includes('lucide-chevrons-up')).toBe(true);
    const torrentOnly = html([usenet, torrent], { selectedItems: [torrent] });
    expect(torrentOnly.includes('ct-bulk-count')).toBe(true);
    expect(torrentOnly.includes('dl-compact-bulk-prio')).toBe(false);
    expect(torrentOnly.includes('lucide-chevrons-up')).toBe(false);
  });
});

describe('quick remove icon in the compact queue', () => {
  const titleOf = (/** @type {string} */ body) => (body.match(/class="ct-act-ic danger[^"]*"[^>]*title="([^"]*)"/) || [])[1];

  it('says that files are deleted before it is armed', () => {
    expect(titleOf(html([usenet]))).toBe('Remove and delete files');
    expect(titleOf(html([usenet], { removePromptKey: '1:u1' }))).toBe('Click again to confirm delete');
  });

  it('stays armed for a few seconds only', () => {
    const now = 1_000_000;
    expect(REMOVE_DISARM_MS).toBeGreaterThanOrEqual(3000);
    expect(REMOVE_DISARM_MS).toBeLessThanOrEqual(10000);
    expect(removeDisarmDelay('1:u1', now, ['1:u1', '2:t1'], now)).toBe(REMOVE_DISARM_MS);
    expect(removeDisarmDelay('1:u1', now - 2000, ['1:u1'], now)).toBe(REMOVE_DISARM_MS - 2000);
    expect(removeDisarmDelay('1:u1', now - REMOVE_DISARM_MS - 1, ['1:u1'], now)).toBe(0);
  });

  it('disarms at once when the row left the page or the table was opened again', () => {
    const now = 1_000_000;
    expect(removeDisarmDelay('1:u1', now, ['2:t1'], now)).toBe(0);
    expect(removeDisarmDelay('1:u1', now, [], now)).toBe(0);
    expect(removeDisarmDelay('1:u1', 0, ['1:u1'], now)).toBe(0);
  });
});
