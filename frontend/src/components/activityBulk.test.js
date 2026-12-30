import { describe, it, expect } from 'vitest';
import fs from 'node:fs';
import { fileURLToPath } from 'node:url';
import { visibleSelection, pruneSelection, bulkMoveTargets } from './activityBulk.js';

const view = fs.readFileSync(fileURLToPath(new URL('./ActivityView.svelte', import.meta.url)), 'utf8');

const row = (id, pos = 0, client = 1) => ({ client_id: client, external_id: id, queue_position: pos });

describe('bulk selection in the download queue', () => {
  it('acts only on ticked rows that are on screen', () => {
    const pageOne = [row('a'), row('b')];
    const pageTwo = [row('c'), row('d')];
    const ticked = { '1:a': true, '1:b': true, '1:c': true };
    expect(visibleSelection(pageTwo, ticked).map((r) => r.external_id)).toEqual(['c']);
    expect(visibleSelection(pageOne, ticked).map((r) => r.external_id)).toEqual(['a', 'b']);
    expect(visibleSelection([], ticked)).toEqual([]);
  });

  it('drops ticks for rows that left the screen', () => {
    const ticked = { '1:a': true, '1:b': true, '1:c': true };
    expect(pruneSelection(ticked, [row('c'), row('d')])).toEqual({ '1:c': true });
    expect(pruneSelection(ticked, [])).toEqual({});
  });

  it('keeps the same selection object when every ticked row is still shown', () => {
    const ticked = { '1:a': true };
    expect(pruneSelection(ticked, [row('a'), row('b')])).toBe(ticked);
    const none = {};
    expect(pruneSelection(none, [])).toBe(none);
  });

  it('is what the queue screen uses for its bulk actions', () => {
    expect(view).toContain('const selectedItems = $derived(visibleSelection(');
    expect(view).toContain('pruneSelection(selectedKeys, shown)');
  });
});

// Replays one-place moves the way the queue applies them.
function replay(queue, action, targets) {
  const q = [...queue];
  for (const it of targets) {
    const i = q.indexOf(it.external_id);
    if (action === 'top') { q.splice(i, 1); q.unshift(it.external_id); continue; }
    if (action === 'bottom') { q.splice(i, 1); q.push(it.external_id); continue; }
    const j = action === 'up' ? i - 1 : i + 1;
    if (j < 0 || j >= q.length) continue;
    [q[i], q[j]] = [q[j], q[i]];
  }
  return q;
}

describe('bulk moves in the download queue', () => {
  const queue = ['a', 'b', 'c', 'd'];
  const rows = Object.fromEntries(queue.map((id, i) => [id, row(id, i)]));
  const counts = { 1: queue.length };
  const move = (action, ids) => replay(queue, action, bulkMoveTargets(action, ids.map((id) => rows[id]), counts));

  it('moves neighbouring rows down together', () => {
    expect(move('down', ['a', 'b'])).toEqual(['c', 'a', 'b', 'd']);
    expect(move('down', ['b', 'a'])).toEqual(['c', 'a', 'b', 'd']);
  });

  it('moves neighbouring rows up together', () => {
    expect(move('up', ['c', 'b'])).toEqual(['b', 'c', 'a', 'd']);
  });

  it('leaves rows already at the edge where they are', () => {
    expect(bulkMoveTargets('up', [rows.a, rows.b], counts)).toEqual([]);
    expect(move('up', ['a', 'b'])).toEqual(queue);
    expect(bulkMoveTargets('down', [rows.c, rows.d], counts)).toEqual([]);
    expect(move('up', ['a', 'c']).slice(0, 3)).toEqual(['a', 'c', 'b']);
    expect(move('down', ['b', 'd'])).toEqual(['a', 'c', 'b', 'd']);
  });

  it('keeps the chosen order for top and bottom whatever the screen sort is', () => {
    expect(move('top', ['b', 'd'])).toEqual(['b', 'd', 'a', 'c']);
    expect(move('top', ['d', 'b'])).toEqual(['b', 'd', 'a', 'c']);
    expect(move('bottom', ['c', 'a'])).toEqual(['b', 'd', 'a', 'c']);
  });

  it('tracks the edge for each download client on its own', () => {
    const other = row('x', 0, 2);
    const sent = bulkMoveTargets('up', [rows.b, other], { 1: 4, 2: 3 });
    expect(sent.map((r) => r.external_id)).toEqual(['b']);
  });

  it('leaves other actions in the order given', () => {
    const picked = [rows.c, rows.a];
    expect(bulkMoveTargets('pause', picked, counts)).toBe(picked);
  });

  it('is what the queue screen sends', () => {
    expect(view).toContain('bulkMoveTargets(action, selectedItems, clientQueueCounts)');
  });
});
